package engine

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nicois/ratchet/internal/config"
)

// Activity is what the run is doing right now, as far as can be told from
// its files: whether a runner process is alive and, if so, which agent (or
// the checks) it is waiting on.
type Activity struct {
	Running  bool      `json:"running"`
	PID      int       `json:"pid,omitempty"`
	Role     string    `json:"role,omitempty"` // assessor, planner, worker, reviewer or checks
	Since    time.Time `json:"since,omitempty"`
	Deadline time.Time `json:"deadline,omitempty"` // when the agent's max_time runs out
	Log      string    `json:"log,omitempty"`
}

var phaseRole = map[Phase]string{
	PhaseAssess: config.RoleAssessor, PhasePlan: config.RolePlanner,
	PhaseWork: config.RoleWorker, PhaseReview: config.RoleReviewer,
	PhaseCheck: "checks",
}

// RunnerPID returns the pid of a live runner for this run, or 0.
func (p Paths) RunnerPID() int {
	b, err := os.ReadFile(p.Pid())
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return 0
	}
	// Signal 0 checks existence; EPERM still means the process exists.
	if err := syscall.Kill(pid, 0); err != nil && err != syscall.EPERM {
		return 0
	}
	return pid
}

func (r *Run) activity() Activity {
	a := Activity{PID: r.P.RunnerPID()}
	a.Running = a.PID != 0
	if !a.Running {
		return a
	}
	a.Role = phaseRole[r.S.Phase]
	if a.Role == "" || a.Role == "checks" {
		return a
	}
	// The newest agent log is the running agent's (logs are appended to, so
	// a retry's start is the last header in the file).
	log := newestAgentLog(r.P.Logs())
	if log == "" || !strings.HasSuffix(log, "-"+a.Role+".log") {
		return a
	}
	a.Log = log
	if t, ok := lastStart(log, a.Role); ok {
		a.Since = t
		if rc := r.Cfg.Roles[a.Role]; rc != nil && rc.MaxTime.Duration > 0 {
			a.Deadline = t.Add(rc.MaxTime.Duration)
		}
	}
	return a
}

func newestAgentLog(dir string) string {
	es, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var best string
	var bestT time.Time
	for _, e := range es {
		n := e.Name()
		if !strings.HasPrefix(n, "m") || !strings.HasSuffix(n, ".log") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		if fi.ModTime().After(bestT) {
			best, bestT = filepath.Join(dir, n), fi.ModTime()
		}
	}
	return best
}

// lastStart finds the last "### ratchet <role> <RFC3339>" header in a log.
func lastStart(path, role string) (time.Time, bool) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, false
	}
	defer f.Close()
	prefix := "### ratchet " + role + " "
	var t time.Time
	ok := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		if l := sc.Text(); strings.HasPrefix(l, prefix) {
			if p, err := time.Parse(time.RFC3339, strings.TrimSpace(l[len(prefix):])); err == nil {
				t, ok = p, true
			}
		}
	}
	return t, ok
}
