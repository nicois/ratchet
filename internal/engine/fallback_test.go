package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nicois/ratchet/internal/config"
)

func withFallback(r *Run) {
	r.Cfg.Harness.Fallback = &config.Fallback{Env: map[string]string{"FAKE_MODEL": "fallback"}}
}

func TestStandardDeclineGoesToFallbackUnchanged(t *testing.T) {
	r := newRun(t, "stddeclineworker", true)
	withFallback(r)
	every(r, 0)
	ctx := context.Background()
	must(t, r.Step(ctx))
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
	if len(events(t, r, "declined")) != 1 || len(events(t, r, "fallback")) != 1 {
		t.Fatal("expected one decline and one switch")
	}
	w := events(t, r, "worked")
	if len(w) != 1 || !strings.Contains(w[0].Detail, "model=fallback") {
		t.Fatalf("worked: %+v", w)
	}
	// The same task: one planning round, same milestone and attempt.
	if len(events(t, r, "planned")) != 1 || w[0].Milestone != 1 || w[0].Attempt != 1 {
		t.Fatal("the declined task was re-planned instead of re-submitted")
	}
	if strings.Contains(readFile(r.P.DeadEnds()), "THE-SENSITIVE-PART") {
		t.Fatal("decline recorded as a dead end")
	}
}

func TestFallbackAlsoDecliningStopsForAHuman(t *testing.T) {
	r := newRun(t, "bothdeclineworker", true)
	withFallback(r)
	every(r, 0)
	ctx := context.Background()
	must(t, r.Step(ctx))
	_ = r.Loop(ctx, ctx, 5, time.Time{})
	if r.S.Phase != PhaseEscalated || !strings.Contains(r.S.EscalationReason, "standard and fallback models") {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
	if !nonEmpty(r.P.DeclinedFile(1, 1, config.RoleWorker)) || !nonEmpty(strings.TrimSuffix(r.P.DeclinedFile(1, 1, config.RoleWorker), ".md")+"-fallback.md") {
		t.Fatal("both refusals should be kept")
	}
}

func TestFallbackReviewRerunsTheSameReview(t *testing.T) {
	r := newRun(t, "stddeclinedirection", true)
	withFallback(r)
	every(r, 1)
	ctx := context.Background()
	must(t, r.Step(ctx))
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete || len(events(t, r, "direction")) != 1 || len(events(t, r, "fallback")) != 1 {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
}

func TestFallbackHoldDoublesAndEnds(t *testing.T) {
	r := newRun(t, "happy", true)
	withFallback(r)
	r.Cfg.Limits.FallbackHoldMax = 4
	decline := func(m int) *FallbackHold {
		r.S.Milestone = m
		must(t, r.onDecline(&Declined{Role: config.RoleWorker, What: "x"}))
		return r.S.Fallback[config.RoleWorker]
	}
	if h := decline(3); h.Until != 3 || h.Streak != 1 {
		t.Fatalf("first: %+v", h)
	}
	r.S.Milestone = 4
	if r.usingFallback(config.RoleWorker) {
		t.Fatal("hold should have ended after milestone 3")
	}
	if h := decline(4); h.Until != 5 || h.Streak != 2 {
		t.Fatalf("second: %+v", h)
	}
	if h := decline(6); h.Until != 9 || h.Streak != 3 {
		t.Fatalf("third: %+v", h)
	}
	if h := decline(10); h.Until != 13 || h.Streak != 4 { // capped at 4
		t.Fatalf("capped: %+v", h)
	}
	r.S.Milestone = 14
	r.lastFallback = false
	r.standardModelWorked(config.RoleWorker)
	if r.S.Fallback[config.RoleWorker] != nil || len(events(t, r, "fallback-ended")) != 1 {
		t.Fatal("standard model success did not end the streak")
	}
	if h := decline(15); h.Streak != 1 || h.Until != 15 {
		t.Fatalf("after reset: %+v", h)
	}
}
