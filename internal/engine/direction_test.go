package engine

import (
	"context"
	"strings"
	"testing"
	"time"
)

func every(r *Run, n int) { r.Cfg.Limits.DirectionEvery = &n }

func events(t *testing.T, r *Run, name string) []LedgerEntry {
	t.Helper()
	es, err := r.Ledger()
	must(t, err)
	var out []LedgerEntry
	for _, e := range es {
		if e.Event == name {
			out = append(out, e)
		}
	}
	return out
}

func TestDirectionRedirectReachesPlannerWithoutStopping(t *testing.T) {
	r := newRun(t, "redirect", true)
	every(r, 1)
	ctx := context.Background()
	must(t, r.Step(ctx))
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("a medium risk must not stop the run at the default threshold: phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
	ds := events(t, r, "direction")
	if len(ds) == 0 || !strings.Contains(ds[0].Detail, "redirect, risk medium (stops at blocker)") {
		t.Fatalf("direction events: %+v", ds)
	}
	// The reviewer saw outcomes, not details.
	if p := readFile(r.P.DirectionPrompt(1)); !strings.Contains(p, `m001 "`) || !strings.Contains(p, "accepted, 1 attempt(s)") {
		t.Fatalf("direction prompt lacks the milestone summary:\n%s", p)
	}
	// The next planner got the instruction and must respond to it.
	if p := readFile(r.P.PlannerPrompt(2)); !strings.Contains(p, "FOCUS-ON-HELLO") || !strings.Contains(p, "must say how you responded") {
		t.Fatalf("planner 2 did not get the redirect:\n%s", p)
	}
	if r.S.DirectionPending {
		t.Fatal("instruction still pending after a planner consumed it")
	}
	if !nonEmpty(r.P.Direction()) || !nonEmpty(r.P.DirectionHistory(1)) {
		t.Fatal("DIRECTION.md / history not kept")
	}
	st := r.Status()
	if st.Direction == nil || st.Direction.Risk != "medium" || st.Direction.Escalated {
		t.Fatalf("status direction: %+v", st.Direction)
	}
	if txt := st.Text(); !strings.Contains(txt, "direction:  review 1") || !strings.Contains(txt, "instruction: FOCUS-ON-HELLO") {
		t.Fatalf("status text:\n%s", txt)
	}
}

func TestDirectionEscalatesAtLiveThreshold(t *testing.T) {
	r := newRun(t, "redirect", true)
	every(r, 1)
	ctx := context.Background()
	must(t, r.Step(ctx))
	// A human lowers the bar while the run is live.
	must(t, UpdateSettings(r.P, func(s *Settings) { s.EscalateAt = "medium" }))
	err := r.Loop(ctx, ctx, 5, time.Time{})
	if r.S.Phase != PhaseEscalated || !strings.Contains(r.S.EscalationReason, "risk of continuing unattended as medium (threshold medium)") {
		t.Fatalf("phase=%s reason=%s err=%v", r.S.Phase, r.S.EscalationReason, err)
	}
	if !r.S.Direction.Escalated {
		t.Fatal("record not marked as having stopped the run")
	}
	// Resuming goes to planning (not another review) with the instruction.
	must(t, UpdateSettings(r.P, func(s *Settings) { s.EscalateAt = "never" }))
	must(t, r.Resume("", ""))
	if r.S.Phase != PhasePlan || r.directionDue() {
		t.Fatalf("after resume: phase=%s due=%v", r.S.Phase, r.directionDue())
	}
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
	if !strings.Contains(readFile(r.P.PlannerPrompt(2)), "FOCUS-ON-HELLO") {
		t.Fatal("planner after resume did not get the instruction")
	}
}

func TestDirectionFailureDoesNotStop(t *testing.T) {
	r := newRun(t, "baddirection", true)
	every(r, 1)
	ctx := context.Background()
	must(t, r.Step(ctx))
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
	if len(events(t, r, "direction-failed")) == 0 {
		t.Fatal("failed review not recorded")
	}
	if r.S.Direction != nil {
		t.Fatal("unusable review recorded as a result")
	}
}

func TestStepBackRequest(t *testing.T) {
	r := newRun(t, "happy", true)
	every(r, 0) // scheduled reviews off
	ctx := context.Background()
	must(t, r.Step(ctx))
	if r.DirectionDueIn() != -1 || r.directionDue() {
		t.Fatal("disabled reviews reported as due")
	}
	must(t, UpdateSettings(r.P, func(s *Settings) { s.DirectionRequested = true }))
	if r.Status().DirectionDueIn != 0 {
		t.Fatal("requested review not shown as due now")
	}
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
	if n := len(events(t, r, "direction")); n != 1 {
		t.Fatalf("want exactly one requested review, got %d", n)
	}
	if LoadSettings(r.P).DirectionRequested {
		t.Fatal("request not cleared")
	}
}

func TestDirectionNotCountedAsPlanningRound(t *testing.T) {
	r := newRun(t, "happy", true)
	every(r, 1)
	ctx := context.Background()
	must(t, r.Step(ctx))
	// Two planning rounds are needed (plan m1, then declare done); the
	// review between them must not use up the iteration budget.
	must(t, r.Loop(ctx, ctx, 2, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
}
