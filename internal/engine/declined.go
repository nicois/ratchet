package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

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
	// Fallback: it was the fallback model that declined.
	Fallback bool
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
		r.standardModelWorked(role)
		return nil
	}
	text := readFile(src)
	dst := r.P.DeclinedFile(r.S.Milestone, r.S.Attempt, role)
	if r.lastFallback {
		dst = strings.TrimSuffix(dst, ".md") + "-fallback.md"
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := copyFile(src, dst); err != nil {
		return err
	}
	d := &Declined{Role: role, File: dst, What: spec.Section(text, "what"), Why: spec.Section(text, "why"), Fallback: r.lastFallback}
	if d.What == "" && d.Why == "" {
		d.What = text
	}
	if d.What == "" {
		d.What = "(not stated)"
	}
	d.What, d.Why = truncate(oneLine(d.What), 300), truncate(oneLine(d.Why), 400)
	return d
}

// usingFallback reports whether role is within a fallback hold.
func (r *Run) usingFallback(role string) bool {
	h := r.S.Fallback[role]
	return h != nil && r.S.Milestone <= h.Until && r.Cfg.FallbackFor(role) != nil
}

// standardModelWorked ends role's fallback streak once its standard model
// completes a task without declining.
func (r *Run) standardModelWorked(role string) {
	if r.lastFallback || r.S.Fallback[role] == nil {
		return
	}
	delete(r.S.Fallback, role)
	r.ledger("fallback-ended", fmt.Sprintf("the %s's standard model completed a task without declining; it stays on the standard model", role))
}

// onDecline re-submits the task, unchanged, to the role's fallback model if
// one is configured and it was the standard model that declined; otherwise
// it stops the run for a human. The task is never reworded or split: the
// fallback model sees the same prompt and is just as free to decline.
func (r *Run) onDecline(d *Declined) error {
	if d.Fallback || r.Cfg.FallbackFor(d.Role) == nil {
		return r.declined(d)
	}
	h := r.S.Fallback[d.Role]
	streak := 1
	if h != nil {
		streak = h.Streak + 1
	}
	hold := r.Cfg.Limits.FallbackHoldMax
	if streak-1 < 30 && 1<<(streak-1) < hold {
		hold = 1 << (streak - 1)
	}
	if hold < 1 {
		hold = 1
	}
	if r.S.Fallback == nil {
		r.S.Fallback = map[string]*FallbackHold{}
	}
	r.S.Fallback[d.Role] = &FallbackHold{Until: r.S.Milestone + hold - 1, Streak: streak}
	if err := r.discardDeclinedWork(d); err != nil {
		return err
	}
	r.ledger("declined", fmt.Sprintf("the %s (standard model) declined: %s. Why: %s", d.Role, d.What, orNone(d.Why)))
	r.ledger("fallback", fmt.Sprintf("the same task goes, unchanged, to the %s's fallback model, which it keeps through milestone %03d (consecutive declines: %d)", d.Role, r.S.Milestone+hold-1, streak))
	return r.save()
}

func (r *Run) discardDeclinedWork(d *Declined) error {
	if d.Role != config.RoleWorker {
		return nil
	}
	r.discardCandidate()
	if r.S.Git && !r.isAssetMilestone() {
		return gitx.ResetHard(r.S.Workdir, r.S.Notch)
	}
	return nil
}

// declined parks the run after a refusal. A worker's partial changes are
// discarded. On resume the planner is told about the refusal and must not
// re-plan the declined work in another form unless the human's guidance
// says it is in scope.
func (r *Run) declined(d *Declined) error {
	inFlight := r.S.Phase == PhaseWork || r.S.Phase == PhaseCheck || r.S.Phase == PhaseReview
	if err := r.discardDeclinedWork(d); err != nil {
		return err
	}
	// The trigger of a declined review or curation is consumed, so resuming
	// does not ask the same model again straight away.
	switch d.Role {
	case config.RoleDirection:
		r.S.PlansSinceDirection = 0
		_ = UpdateSettings(r.P, func(s *Settings) { s.DirectionRequested = false })
	case config.RoleCurator:
		r.S.CuratePending = false
		_ = UpdateSettings(r.P, func(s *Settings) { s.CurateRequested = false })
	}
	who := "the " + d.Role
	if d.Fallback {
		who += " (standard and fallback models)"
	}
	why := d.Why
	if why == "" {
		why = "(not stated)"
	}
	r.ledger("declined", fmt.Sprintf("%s declined: %s. Why: %s", who, d.What, why))
	r.S.Notice = fmt.Sprintf("Milestone %03d (%q): the %s DECLINED part of the work: %s (why: %s; full text: %s). A human reviewed this before the run resumed; their guidance, if any, follows. Do not re-plan the declined work in another form, or split it into smaller pieces, unless that guidance says it is in scope.",
		r.S.Milestone, r.S.MilestoneTitle, d.Role, d.What, why, d.File)
	msg := fmt.Sprintf("%s DECLINED part of the work: %s (why: %s; full text: %s). Ratchet never re-plans around a refusal. Decide whether this work is in scope: `ratchet resume --note \"...\"` re-plans with your guidance (e.g. context the agents lacked), a narrower goal needs a new run, or `ratchet abort`. `ratchet consult` can help you decide",
		who, d.What, why, d.File)
	if err := r.escalate(msg); err != nil {
		return err
	}
	r.S.Declined = true
	r.S.ResumeReplans = inFlight
	return r.save()
}
