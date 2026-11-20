package engine

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/nicois/ratchet/internal/config"
	"github.com/nicois/ratchet/internal/gitx"
	"github.com/nicois/ratchet/internal/spec"
)

const outDeclined = "DECLINED.md"

// Declined is an agent's refusal to do all or part of its task. It is a
// respected outcome, not a failure, and never something ratchet works
// around: re-planning automatically would re-cut the work into pieces until
// some agent complied. So a decline always stops the run for a human,
// whatever the risk threshold, and records no dead end or rejection.
type Declined struct {
	Role, File, What, Why string
}

func (d *Declined) Error() string {
	return fmt.Sprintf("the %s declined: %s", d.Role, d.What)
}

func (p Paths) DeclinedFile(n, a int, role string) string {
	return filepath.Join(p.Dir, "declined", fmt.Sprintf("m%03d-a%d-%s.md", n, a, role))
}

// checkDeclined returns a *Declined if role wrote DECLINED.md in out. Its
// format is never validated: a refusal is not sent back for rewording.
func (r *Run) checkDeclined(role, out string) error {
	src := filepath.Join(out, outDeclined)
	if !nonEmpty(src) {
		return nil
	}
	text := readFile(src)
	dst := r.P.DeclinedFile(r.S.Milestone, r.S.Attempt, role)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := copyFile(src, dst); err != nil {
		return err
	}
	d := &Declined{Role: role, File: dst, What: spec.Section(text, "what"), Why: spec.Section(text, "why")}
	if d.What == "" && d.Why == "" {
		d.What = text
	}
	if d.What == "" {
		d.What = "(not stated)"
	}
	d.What, d.Why = truncate(oneLine(d.What), 300), truncate(oneLine(d.Why), 400)
	return d
}

// declined parks the run after a refusal. A worker's partial changes are
// discarded. On resume the planner is told about the refusal and must not
// re-plan the declined work in another form unless the human's guidance
// says it is in scope.
func (r *Run) declined(d *Declined) error {
	inFlight := r.S.Phase == PhaseWork || r.S.Phase == PhaseCheck || r.S.Phase == PhaseReview
	if d.Role == config.RoleWorker {
		r.discardCandidate()
		if r.S.Git && !r.isAssetMilestone() {
			if err := gitx.ResetHard(r.S.Workdir, r.S.Notch); err != nil {
				return err
			}
		}
	}
	why := d.Why
	if why == "" {
		why = "(not stated)"
	}
	r.ledger("declined", fmt.Sprintf("the %s declined: %s. Why: %s", d.Role, d.What, why))
	r.S.Notice = fmt.Sprintf("Milestone %03d (%q): the %s DECLINED part of the work: %s (why: %s; full text: %s). A human reviewed this before the run resumed; their guidance, if any, follows. Do not re-plan the declined work in another form, or split it into smaller pieces, unless that guidance says it is in scope.",
		r.S.Milestone, r.S.MilestoneTitle, d.Role, d.What, why, d.File)
	msg := fmt.Sprintf("the %s DECLINED part of the work: %s (why: %s; full text: %s). Ratchet never re-plans around a refusal. Decide whether this work is in scope: `ratchet resume --note \"...\"` re-plans with your guidance (e.g. context the agents lacked), a narrower goal needs a new run, or `ratchet abort`. `ratchet consult` can help you decide",
		d.Role, d.What, why, d.File)
	if err := r.escalate(msg); err != nil {
		return err
	}
	r.S.Declined = true
	r.S.ResumeReplans = inFlight
	return r.save()
}
