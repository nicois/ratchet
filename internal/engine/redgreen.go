package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nicois/ratchet/internal/gitx"
	"github.com/nicois/ratchet/internal/spec"
)

// RedChecks holds the milestone's checks as run before any work.
func (p Paths) RedChecks(n int) string { return filepath.Join(p.MilestoneDir(n), "checks-before.md") }

// redFirst runs a planned milestone's checks against the tree as it stands,
// before any worker touches it (red/green: each check must fail now and
// pass once the deliverable exists). A check that already passes cannot show
// the work was done, so it is refused unless its line ends with
// "# green: <why red is not feasible>". The results are written to the
// milestone's checks-before.md for the reviewer.
func (r *Run) redFirst(ctx context.Context, m *spec.Milestone) error {
	if !r.Cfg.Limits.RedGreenEnabled() {
		return nil
	}
	r.announceChecks("check", len(m.Checks))
	rs, _ := RunChecks(ctx, r.S.Workdir, m.Checks, r.Cfg.Limits.CheckTimeout.Duration, r.checkWrapper(), r.checkEnv()...)
	if r.S.Git {
		// Checks must leave no trace, as after the work.
		if err := gitx.ResetHard(r.S.Workdir, "HEAD"); err != nil {
			return err
		}
	}
	var green, falseGreen []string
	var b strings.Builder
	b.WriteString("# Checks before the work (run by ratchet when the spec was written)\n\n" +
		"Red/green: each check should FAIL here and pass after the work. A check that passed here does not show the work was done, unless the spec justified it with `# green: <why>`.\n")
	for i, c := range rs {
		state := "red (failed, as it should)"
		if why := spec.GreenReason(c.Command); c.ExitCode != 0 && why != "" {
			// The planner says this passes today. It does not, so the
			// premise is wrong; found now, it costs one re-plan rather
			// than a whole attempt and review.
			state = "RED although the spec says it passes before the work (" + why + ")"
			detail := "output ends: " + outputTail(c.Output, 2)
			if c.Env != "" {
				detail = c.Env
			}
			falseGreen = append(falseGreen, fmt.Sprintf("`%s` (exit %d; %s)", c.Command, c.ExitCode, detail))
		} else if c.ExitCode == 0 {
			if why := spec.GreenReason(c.Command); why != "" {
				state = "green, justified: " + why
			} else {
				state = "GREEN without justification"
				green = append(green, fmt.Sprintf("`%s`", c.Command))
			}
		}
		fmt.Fprintf(&b, "\n## %d. `%s`\n%s — exit %d\n", i+1, c.Command, state, c.ExitCode)
		if c.Env != "" {
			fmt.Fprintf(&b, "\n> **ratchet: %s**\n", c.Env)
		}
	}
	r.redReport = b.String()
	var errs []string
	if len(falseGreen) > 0 {
		errs = append(errs, fmt.Sprintf("these checks are marked `# green:` (passing before the work) but FAIL on the tree as it stands: %s. "+
			"So the premise behind each is wrong: the tree or the environment is not as you believe. Read the failure, then fix the check; "+
			"or drop `# green:` if it is in fact red until the work is done; or plan what is missing first (a prerequisite fix, an asset), "+
			"writing ESCALATE.md if only a human can provide it",
			strings.Join(falseGreen, ", ")))
	}
	if len(green) > 0 {
		errs = append(errs, fmt.Sprintf("these checks already PASS before any work, so they cannot show the deliverable was made: %s. Red/green: make each one fail until the deliverable exists (check for the new content or behaviour, not for something already true). If a check is deliberately green beforehand, e.g. a regression guard that must stay passing, end its line with `# green: <why red is not feasible>`",
			strings.Join(green, ", ")))
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// outputTail returns the last n non-empty lines of a check's output, on
// one line.
func outputTail(out string, n int) string {
	var ls []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			ls = append(ls, l)
		}
	}
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	if len(ls) == 0 {
		return "(no output)"
	}
	return truncate(strings.Join(ls, " | "), 300)
}

// saveRedReport keeps the accepted spec's before-work results.
func (r *Run) saveRedReport(n int) {
	if r.redReport == "" {
		_ = os.Remove(r.P.RedChecks(n))
		return
	}
	_ = os.WriteFile(r.P.RedChecks(n), []byte(r.redReport), 0o644)
	r.redReport = ""
}
