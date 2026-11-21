package engine

import (
	"fmt"
	"os"

	"github.com/nicois/ratchet/internal/config"
	"github.com/nicois/ratchet/internal/gitx"
	"github.com/nicois/ratchet/internal/harness"
	"github.com/nicois/ratchet/internal/trace"
)

// judgeUnfinished looks at a worker that did not finish: one the watchdog
// stopped for making no progress, or one that used its whole budget. Its
// session transcript tells a loop (repeating itself: worth one more try of
// the same spec) from deliberation (reasoning at length without acting: the
// milestone is too big to hold at once, so the planner should split it).
//
// It reports whether it scheduled a retry, in which case the attempt is
// over. Otherwise a stalled worker is treated as out of time from here on.
func (r *Run) judgeUnfinished(res *harness.Result) (bool, error) {
	n, a := r.S.Milestone, r.S.Attempt
	r.S.WorkerTrace, r.S.WorkerTraceVerdict = "", ""
	tr := trace.Analyze(r.P.Session(n, a, config.RoleWorker), res.Start, res.Start.Add(res.Duration))
	if tr != nil {
		_ = os.WriteFile(r.P.Trace(n, a), []byte(tr.Markdown()), 0o644)
	}
	if !res.Stalled && !res.OutOfTime {
		return false, nil
	}
	if tr != nil {
		r.S.WorkerTrace, r.S.WorkerTraceVerdict = tr.Evidence(), tr.Verdict
	}
	looped := tr != nil && tr.Verdict == trace.Loop
	if (res.Stalled || looped) && r.S.StuckRetries < r.Cfg.Limits.MaxStuckRetries {
		why := "its session transcript shows it repeating itself"
		if res.Stalled {
			why = fmt.Sprintf("nothing it wrote changed for %s, so ratchet stopped it", r.Cfg.Limits.StallAfter.Duration)
		}
		if tr != nil {
			why += "; " + tr.Evidence()
		}
		if r.S.Git {
			if err := gitx.ResetHard(r.S.Workdir, "HEAD"); err != nil {
				return true, err
			}
		} else {
			why += " (not a git run: its changes were NOT rolled back)"
		}
		r.S.StuckRetries++
		r.S.WorkerNotice = fmt.Sprintf("The previous attempt (a%d) at this milestone was stopped because it seemed stuck: %s. Its changes were discarded. Start afresh: work in small steps and write files as you go, rather than working everything out before acting.", a, why)
		r.ledger("stuck", why+"; retrying the same spec")
		r.S.Attempt++
		return true, r.save()
	}
	if res.Stalled {
		res.OutOfTime = true
	}
	return false, nil
}

// traceAdvice explains, for the planner, how an unfinished worker spent its
// time, when its transcript says.
func (r *Run) traceAdvice() string {
	if r.S.WorkerTrace == "" {
		return ""
	}
	s := " What its session shows: " + r.S.WorkerTrace + "."
	switch r.S.WorkerTraceVerdict {
	case trace.Deliberation:
		s += " It was not looping: it spent its time reasoning through the work instead of doing it, so the milestone was more than it could hold at once. Make each step's output small enough to write to disk within a few minutes, and order the steps so that early output is saved before later analysis."
	case trace.Loop:
		s += " It was looping, with no retry left: change the approach or the wording of the spec, not only its size."
	}
	return s
}
