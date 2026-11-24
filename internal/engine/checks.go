package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

type CheckResult struct {
	Command  string
	ExitCode int
	TimedOut bool
	Duration time.Duration
	Output   string
	// Env, for a failed check, says why the failure looks environmental
	// (writes outside the working directory refused) rather than a fault in
	// the work; "" otherwise.
	Env string
}

const maxCheckOutput = 3000

// RunChecks executes each command with bash in dir. Ratchet runs checks
// itself so verdicts rest on exit codes, not on an agent's claims.
//
// wrap, if non-nil, transforms each argv (e.g. into a sandbox): checks run
// code the worker wrote, so they get the worker's confinement.
//
// env adds variables (KEY=VALUE) to the inherited environment.
func RunChecks(ctx context.Context, dir string, cmds []string, timeout time.Duration, wrap func([]string) ([]string, error), env ...string) ([]CheckResult, bool) {
	all := true
	var out []CheckResult
	for _, c := range cmds {
		r := runCheck(ctx, dir, c, timeout, wrap, env)
		if r.ExitCode != 0 {
			all = false
			if ps := refusedWrites(r.Output, dir); len(ps) > 0 {
				r.Env = envDiagnosis(ps, wrap != nil)
			}
		}
		out = append(out, r)
	}
	return out, all && len(cmds) > 0
}

func runCheck(ctx context.Context, dir, command string, timeout time.Duration, wrap func([]string) ([]string, error), env []string) CheckResult {
	argv := []string{"bash", "-c", command}
	if wrap != nil {
		w, err := wrap(argv)
		if err != nil {
			return CheckResult{Command: command, ExitCode: -1, Output: err.Error()}
		}
		argv = w
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	start := time.Now()
	err := cmd.Run()
	r := CheckResult{Command: command, Duration: time.Since(start)}
	var ee *exec.ExitError
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		r.TimedOut, r.ExitCode = true, -1
	case errors.As(err, &ee):
		r.ExitCode = ee.ExitCode()
	case err != nil:
		r.ExitCode = -1
		buf.WriteString("\n" + err.Error())
	}
	o := buf.String()
	if len(o) > maxCheckOutput {
		o = "…(truncated)…\n" + o[len(o)-maxCheckOutput:]
	}
	r.Output = o
	return r
}

// FormatChecks renders results as markdown for the reviewer and humans.
func FormatChecks(title string, rs []CheckResult, pass bool) string {
	var b strings.Builder
	overall := "FAIL"
	if pass {
		overall = "PASS"
	}
	fmt.Fprintf(&b, "# %s (run by ratchet)\n\nOverall: %s\n", title, overall)
	if len(rs) == 0 {
		b.WriteString("\nNo checks were defined.\n")
	}
	for i, r := range rs {
		status := "pass"
		if r.ExitCode != 0 {
			status = "FAIL"
		}
		if r.TimedOut {
			status = "FAIL (timed out)"
		}
		fmt.Fprintf(&b, "\n## %d. `%s`\n%s — exit %d in %s\n", i+1, r.Command, status, r.ExitCode, r.Duration.Round(time.Millisecond))
		if r.Env != "" {
			fmt.Fprintf(&b, "\n> **ratchet: %s**\n", r.Env)
		}
		fmt.Fprintf(&b, "\n```\n%s\n```\n", strings.TrimRight(r.Output, "\n"))
	}
	return b.String()
}

func failedSummary(rs []CheckResult) string {
	var f []string
	for _, r := range rs {
		if r.ExitCode != 0 {
			if r.Env != "" {
				f = append(f, fmt.Sprintf("`%s` (exit %d; %s)", r.Command, r.ExitCode, r.Env))
			} else {
				f = append(f, fmt.Sprintf("`%s` (exit %d)", r.Command, r.ExitCode))
			}
		}
	}
	return strings.Join(f, ", ")
}

// envFailures returns the environment diagnoses of the failed checks.
func envFailures(rs []CheckResult) []string {
	var out []string
	for _, r := range rs {
		if r.ExitCode != 0 && r.Env != "" {
			out = append(out, fmt.Sprintf("`%s`: %s", r.Command, r.Env))
		}
	}
	return out
}

var (
	refusedRE  = regexp.MustCompile(`(?i)read-only file system|permission denied|\bEROFS\b|\bEACCES\b`)
	absPathRE  = regexp.MustCompile(`(?:^|[\s'"(=:\x60])(/[^\s'"():,;\x60]+)`)
	maxRefused = 3
)

// refusedWrites finds paths outside dir that a check's output says could
// not be written ("read-only file system", "permission denied"). Under the
// sandbox everything outside the working directory is read-only, so such a
// failure is the environment's, and no change to the work can fix it.
// Paths under dir, /tmp, /dev and /proc are ignored.
func refusedWrites(output, dir string) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(output, "\n") {
		if !refusedRE.MatchString(line) {
			continue
		}
		for _, m := range absPathRE.FindAllStringSubmatch(line, -1) {
			p := filepath.Clean(m[1])
			if seen[p] || within(p, dir) || within(p, "/tmp") || within(p, "/dev") || within(p, "/proc") {
				continue
			}
			seen[p] = true
			out = append(out, p)
			if len(out) == maxRefused {
				return out
			}
		}
	}
	return out
}

func within(p, dir string) bool {
	if dir == "" {
		return false
	}
	dir = filepath.Clean(dir)
	return p == dir || strings.HasPrefix(p, dir+"/")
}

func envDiagnosis(paths []string, sandboxed bool) string {
	quoted := make([]string, len(paths))
	for i, p := range paths {
		quoted[i] = "`" + p + "`"
	}
	s := "this looks like an ENVIRONMENT failure, not a fault in the work: writing to " + strings.Join(quoted, ", ") + " was refused (outside the working directory)"
	if sandboxed {
		s += "; under ratchet's sandbox only the paths in sandbox.writable are writable there, and only a human can change that"
	}
	return s
}
