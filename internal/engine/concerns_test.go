package engine

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestConcernsRaisedSurfacedAndClosed(t *testing.T) {
	r := newRun(t, "concern", true)
	every(r, 0)
	ctx := context.Background()
	must(t, r.Step(ctx))
	// Plan m1 (planner concern), work, check, review (reviewer concern).
	for i := 0; i < 4; i++ {
		must(t, r.Step(ctx))
	}
	open := r.openConcerns()
	if len(open) != 2 || open[0].Role != "planner" || open[0].Level != "low" || open[1].Role != "reviewer" || open[1].Level != "medium" {
		t.Fatalf("open concerns: %+v", open)
	}
	if r.S.Phase == PhaseEscalated {
		t.Fatalf("concerns below the threshold stopped the run: %s", r.S.EscalationReason)
	}
	st := r.Status()
	if len(st.Concerns) != 2 || !strings.Contains(st.Text(), "C2 [medium] (reviewer, m001)") {
		t.Fatalf("status:\n%s", st.Text())
	}
	// A direction review sees them and rules on each.
	must(t, UpdateSettings(r.P, func(s *Settings) { s.DirectionRequested = true }))
	must(t, r.Step(ctx))
	if p := readFile(r.P.DirectionPrompt(1)); !strings.Contains(p, "C1 [low] (planner, m001)") || !strings.Contains(p, "## Concerns reviewed") {
		t.Fatalf("direction prompt lacks the open concerns:\n%s", p)
	}
	open = r.openConcerns()
	if len(open) != 1 || open[0].ID != 2 {
		t.Fatalf("after review: %+v", open)
	}
	all, _ := r.Concerns()
	if all[0].Status != ConcernAddressed || all[0].ClosedBy != "direction review 1" || !strings.Contains(all[0].Note, "irrelevant") {
		t.Fatalf("C1 not closed: %+v", all[0])
	}
	// The curator runs next (it keeps C2), then the planner sees what is open.
	must(t, r.Step(ctx))
	if r.S.CuratePending || r.S.Curations != 1 {
		t.Fatalf("curator did not run: pending=%v n=%d", r.S.CuratePending, r.S.Curations)
	}
	must(t, r.Step(ctx))
	if p := readFile(r.P.PlannerPrompt(2)); !strings.Contains(p, "C2 [medium]") || strings.Contains(p, "C1 [low]") {
		t.Fatalf("planner 2 open concerns wrong:\n%s", p)
	}
	if len(events(t, r, "concern")) != 2 || len(events(t, r, "concern-closed")) != 1 {
		t.Fatal("ledger events")
	}
}

func TestBlockerConcernStopsAfterTheVerdict(t *testing.T) {
	r := newRun(t, "blockerconcern", true)
	every(r, 0)
	ctx := context.Background()
	must(t, r.Step(ctx))
	err := r.Loop(ctx, ctx, 5, time.Time{})
	if r.S.Phase != PhaseEscalated || !strings.Contains(r.S.EscalationReason, "concern C1 at risk blocker (threshold blocker)") {
		t.Fatalf("phase=%s reason=%s err=%v", r.S.Phase, r.S.EscalationReason, err)
	}
	// The reviewer's accept was applied first; resuming continues from there.
	if r.S.Accepted != 1 || r.S.ResumePhase != PhasePlan {
		t.Fatalf("accepted=%d resume=%s", r.S.Accepted, r.S.ResumePhase)
	}
	must(t, r.Resume("", ""))
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
}

func TestLowThresholdStopsOnMediumConcern(t *testing.T) {
	r := newRun(t, "concern", true)
	every(r, 0)
	ctx := context.Background()
	must(t, r.Step(ctx))
	must(t, UpdateSettings(r.P, func(s *Settings) { s.EscalateAt = "medium" }))
	_ = r.Loop(ctx, ctx, 5, time.Time{})
	if r.S.Phase != PhaseEscalated || !strings.Contains(r.S.EscalationReason, "C2 at risk medium") {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
}

func TestMalformedConcernsSentBack(t *testing.T) {
	r := newRun(t, "badconcern", true)
	every(r, 0)
	ctx := context.Background()
	must(t, r.Step(ctx))
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
	if !strings.Contains(readFile(retryPrompt(r.P.Prompt(1, 1, "reviewer"))), "CONCERNS.md item") {
		t.Fatal("reviewer not told its concerns were malformed")
	}
	if cs, _ := r.Concerns(); len(cs) != 1 || cs[0].Text != "fixed format. Evidence: none needed" {
		t.Fatalf("concerns: %+v", cs)
	}
}
