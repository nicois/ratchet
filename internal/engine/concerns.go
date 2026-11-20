package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nicois/ratchet/internal/config"
	"github.com/nicois/ratchet/internal/risk"
	"github.com/nicois/ratchet/internal/spec"
)

// maxConcerns is how many concerns one role output may raise.
const maxConcerns = 2

// Concern statuses.
const (
	ConcernOpen      = "open"
	ConcernAddressed = "addressed"
)

// Concern is a risk a planner or reviewer flagged that its normal output
// cannot express. Concerns stay open until a direction review or the
// curator closes them; one at or above the run's threshold stops the run.
type Concern struct {
	ID          int       `json:"id"`
	Role        string    `json:"role"`
	Milestone   int       `json:"milestone"`
	Attempt     int       `json:"attempt"`
	Level       string    `json:"level"`
	Disposition string    `json:"disposition,omitempty"` // low concerns only: fix-now|fix-if-touched|note-only
	Text        string    `json:"text"`
	Raised      time.Time `json:"raised"`
	Status      string    `json:"status"`
	ClosedBy    string    `json:"closed_by,omitempty"` // e.g. "direction review 2", "curator 1"
	Note        string    `json:"note,omitempty"`      // the review's reason
}

func (c Concern) Line() string {
	tag := c.Level
	if c.Disposition != "" {
		tag += " " + c.Disposition
	}
	return fmt.Sprintf("C%d [%s] (%s, m%03d): %s", c.ID, tag, c.Role, c.Milestone, c.Text)
}

func (p Paths) Concerns() string { return filepath.Join(p.Dir, "concerns.json") }

func (r *Run) Concerns() ([]Concern, error) {
	b, err := os.ReadFile(r.P.Concerns())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cs []Concern
	return cs, json.Unmarshal(b, &cs)
}

func (r *Run) saveConcerns(cs []Concern) error {
	b, err := json.MarshalIndent(cs, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(r.P.Concerns(), append(b, '\n'))
}

func (r *Run) openConcerns() []Concern {
	cs, _ := r.Concerns()
	var out []Concern
	for _, c := range cs {
		if c.Status == ConcernOpen {
			out = append(out, c)
		}
	}
	return out
}

func concernLines(cs []Concern) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Line())
	}
	return out
}

// validateConcerns checks an optional CONCERNS.md in a role's output dir.
func validateConcerns(out string) error {
	_, err := spec.ParseConcerns(readFile(filepath.Join(out, outConcerns)), maxConcerns)
	return err
}

// raiseConcerns records the (already validated) concerns in a role's
// output, and remembers them so Step can stop the run if one reaches the
// threshold once the step's own transition is complete.
func (r *Run) raiseConcerns(role, out string) error {
	items, _ := spec.ParseConcerns(readFile(filepath.Join(out, outConcerns)), maxConcerns)
	if len(items) == 0 {
		return nil
	}
	cs, err := r.Concerns()
	if err != nil {
		return err
	}
	next := 1
	for _, c := range cs {
		if c.ID >= next {
			next = c.ID + 1
		}
	}
	for _, it := range items {
		c := Concern{ID: next, Role: role, Milestone: r.S.Milestone, Attempt: r.S.Attempt,
			Level: it.Level, Disposition: it.Disposition, Text: it.Text, Raised: time.Now().UTC(), Status: ConcernOpen}
		next++
		cs = append(cs, c)
		r.raised = append(r.raised, c)
		r.ledger("concern", fmt.Sprintf("C%d [%s] from the %s: %s", c.ID, c.Level, role, c.Text))
	}
	return r.saveConcerns(cs)
}

// escalateOnConcerns stops the run if a concern raised during this step
// reaches the threshold. It runs after the step's transition, so resuming
// carries on from where the step left the run.
func (r *Run) escalateOnConcerns() error {
	raised := r.raised
	r.raised = nil
	if r.S.Phase.Stops() || r.S.Phase == PhaseComplete {
		return nil
	}
	threshold := r.EscalateAt()
	for _, c := range raised {
		if !risk.Reaches(c.Level, threshold) {
			continue
		}
		// After a rejection the next step retries the very spec the
		// reviewer was worried about; resuming re-plans instead.
		replan, hint := false, "continues where it stopped"
		if c.Role == config.RoleReviewer && r.S.Phase == PhaseWork && r.S.PrevAttempt == 0 {
			replan, hint = true, "re-plans the milestone (`--phase work` would retry the same spec)"
		}
		if err := r.escalate(fmt.Sprintf("the %s raised concern C%d at risk %s (threshold %s): %s. Review it (`ratchet status`, or `ratchet consult`), then `ratchet resume [--note \"...\"]`, which %s, or change the bar with `ratchet threshold`",
			c.Role, c.ID, c.Level, threshold, truncate(oneLine(c.Text), 300), hint)); err != nil {
			return err
		}
		r.S.ResumeReplans = replan
		return r.save()
	}
	return nil
}

// closeConcerns closes the open concerns in rulings (ID -> why); by names
// who closed them. It returns the IDs closed.
func (r *Run) closeConcerns(by string, rulings map[int]string) ([]int, error) {
	if len(rulings) == 0 {
		return nil, nil
	}
	cs, err := r.Concerns()
	if err != nil {
		return nil, err
	}
	var closed []int
	for i := range cs {
		note, ok := rulings[cs[i].ID]
		if !ok || cs[i].Status != ConcernOpen {
			continue
		}
		cs[i].Status, cs[i].ClosedBy, cs[i].Note = ConcernAddressed, by, note
		r.ledger("concern-closed", fmt.Sprintf("C%d closed by %s: %s", cs[i].ID, by, note))
		closed = append(closed, cs[i].ID)
	}
	if len(closed) == 0 {
		return nil, nil
	}
	return closed, r.saveConcerns(cs)
}
