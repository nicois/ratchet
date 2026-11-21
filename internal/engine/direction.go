package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/nicois/ratchet/internal/config"
	"github.com/nicois/ratchet/internal/gitx"
	"github.com/nicois/ratchet/internal/risk"
	"github.com/nicois/ratchet/internal/spec"
)

// EscalateAt is the risk threshold in force: the run's setting, else config.
func (r *Run) EscalateAt() string {
	if t := LoadSettings(r.P).EscalateAt; t != "" && risk.ValidThreshold(t) == nil {
		return t
	}
	return r.Cfg.Limits.DirectionEscalateAt
}

// directionDue reports whether the next planning round should be preceded
// by a direction review.
func (r *Run) directionDue() bool {
	if LoadSettings(r.P).DirectionRequested {
		return true
	}
	n := r.Cfg.Limits.DirectionInterval()
	return n > 0 && r.S.PlansSinceDirection >= n
}

// DirectionDueIn is how many planning rounds remain before the next
// scheduled review (0 = due now, -1 = disabled).
func (r *Run) DirectionDueIn() int {
	n := r.Cfg.Limits.DirectionInterval()
	if n <= 0 {
		return -1
	}
	if left := n - r.S.PlansSinceDirection; left > 0 {
		return left
	}
	return 0
}

// stepDirection runs a fresh-eyes review of the whole run. It never makes
// the run fail: an unusable review is logged and planning carries on.
// Ratchet, not the agent, decides whether to stop: only a rated risk at or
// above the threshold escalates.
func (r *Run) stepDirection(ctx context.Context) error {
	n := r.S.DirectionReviews + 1
	threshold := r.EscalateAt()

	d := r.baseData()
	d.FilesystemNote = r.fsNote(config.RoleDirection)
	d.Milestones = r.milestoneSummary()
	d.Delivered = r.delivered()
	d.DirectionEvery = r.Cfg.Limits.DirectionInterval()
	d.DirectionN = n
	d.RiskThreshold = threshold

	var parsed *spec.Direction
	out, err := r.invokeValidated(ctx, config.RoleDirection, r.P.DirectionPrompt(n), d, nil, func(out string) error {
		var perr error
		text := readFile(filepath.Join(out, outDirection))
		parsed, perr = spec.ParseDirection(text)
		if len(d.OpenConcerns) > 0 && spec.Section(text, "Concerns reviewed") == "" {
			perr = errors.Join(perr, errors.New("there are open concerns but section \"## Concerns reviewed\" is missing: give one line per concern, `- C<n>: addressed|open - <why>`"))
		}
		return perr
	})
	if ctx.Err() != nil {
		return ctx.Err() // interrupted: the review reruns next time
	}
	if dec := (*Declined)(nil); errors.As(err, &dec) {
		return err // the trigger is kept, so a fallback model reruns the review
	}
	// Done (usable or not): restart the count, drop any manual request, and
	// have the curator tidy up before the next plan.
	r.S.PlansSinceDirection = 0
	if r.Cfg.Limits.CurateEnabled() {
		r.S.CuratePending = true
	}
	_ = UpdateSettings(r.P, func(s *Settings) { s.DirectionRequested = false })
	if err != nil {
		r.ledger("direction-failed", "the direction review produced no usable verdict; planning continues: "+err.Error())
		return r.save()
	}
	src := filepath.Join(out, outDirection)
	if err := copyFile(src, r.P.DirectionHistory(n)); err != nil {
		return err
	}
	if err := copyFile(src, r.P.Direction()); err != nil {
		return err
	}
	rec := &DirectionRecord{
		N: n, At: time.Now().UTC(), Verdict: parsed.Verdict, Risk: parsed.Risk,
		Threshold: threshold, Instruction: parsed.Instruction, File: r.P.DirectionHistory(n),
	}
	rec.Escalated = risk.Reaches(parsed.Risk, threshold)
	r.S.Direction, r.S.DirectionReviews = rec, n
	rulings := map[int]string{}
	for id, ru := range spec.ParseConcernReview(readFile(src)) {
		if ru.Addressed {
			rulings[id] = ru.Note
		}
	}
	if _, err := r.closeConcerns(fmt.Sprintf("direction review %d", n), rulings); err != nil {
		return err
	}
	r.S.DirectionPending = parsed.Verdict == spec.Redirect || parsed.Instruction != ""

	detail := fmt.Sprintf("%s, risk %s (stops at %s)", parsed.Verdict, parsed.Risk, threshold)
	if parsed.Instruction != "" {
		detail += ": " + oneLine(parsed.Instruction)
	}
	r.ledger("direction", detail)
	if rec.Escalated {
		return r.escalate(fmt.Sprintf("direction review %d rated the risk of continuing unattended as %s (threshold %s): %s. See %s; then `ratchet resume [--note \"...\"]` (the next planner will also see the review), or lower the bar with `ratchet threshold`",
			n, parsed.Risk, threshold, truncate(oneLine(parsed.Assessment), 300), rec.File))
	}
	return r.save()
}

// milestoneSummary is one line per milestone: title, kind, attempts,
// outcome and time spent - outcomes only, no details, so a reviewer sees
// the shape of the run rather than its weeds.
func (r *Run) milestoneSummary() []string {
	es, _ := readLedger(r.P)
	type ms struct {
		title, kind, outcome string
		attempts             int
		start, end           time.Time
	}
	var order []int
	byN := map[int]*ms{}
	for _, e := range es {
		if e.Milestone == 0 {
			continue
		}
		m := byN[e.Milestone]
		if m == nil {
			m = &ms{start: e.Time}
			byN[e.Milestone] = m
			order = append(order, e.Milestone)
		}
		if e.Title != "" {
			m.title = e.Title
		}
		m.end = e.Time
		switch e.Event {
		case "planned":
			if i := strings.Index(e.Detail, "]"); strings.HasPrefix(e.Detail, "[") && i > 0 {
				m.kind = e.Detail[1:i]
			}
		case "worked", "stuck":
			m.attempts++
		case "accepted", "rejected", "respec", "declined", "abandoned", "blocked", "continued", "escalated", "complete", "done-refuted":
			m.outcome = e.Event
		}
	}
	var out []string
	for _, n := range order {
		m := byN[n]
		if m.title == "" {
			continue
		}
		outcome := m.outcome
		if outcome == "" {
			outcome = "in progress"
		}
		out = append(out, fmt.Sprintf("m%03d %q [%s]: %s, %d attempt(s), %s", n, m.title, m.kind, outcome, m.attempts, m.end.Sub(m.start).Round(time.Minute)))
	}
	return out
}

// delivered is a file-level summary of everything accepted so far.
func (r *Run) delivered() string {
	if !r.S.Git || r.S.Notch == "" || r.S.Notch == r.S.BaseCommit {
		return ""
	}
	s, err := gitx.Git(r.S.Workdir, "diff", "--stat=120", r.S.BaseCommit, r.S.Notch)
	if err != nil {
		return ""
	}
	ls := strings.Split(s, "\n")
	if len(ls) > 60 {
		ls = append(ls[:59], fmt.Sprintf("... (%d more lines)", len(ls)-59))
	}
	return strings.Join(ls, "\n")
}
