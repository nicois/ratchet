package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func addConcern(t *testing.T, r *Run, text string) {
	t.Helper()
	cs, _ := r.Concerns()
	cs = append(cs, Concern{ID: len(cs) + 1, Role: "reviewer", Milestone: 1, Level: "low", Text: text, Raised: time.Now(), Status: ConcernOpen})
	must(t, r.saveConcerns(cs))
}

func TestCuratorRewritesClosesAndHandsOverHygiene(t *testing.T) {
	r := newRun(t, "curate", true)
	every(r, 0)
	ctx := context.Background()
	must(t, r.Step(ctx)) // assess + confirm
	addConcern(t, r, "stale worry. Evidence: x")
	oldDeadEnds := readFile(r.P.DeadEnds())
	must(t, UpdateSettings(r.P, func(s *Settings) { s.CurateRequested = true }))
	must(t, r.Step(ctx))

	if !strings.Contains(readFile(r.P.DeadEnds()), "CURATED-LESSON") || !strings.Contains(readFile(r.P.Resources()), "CURATED-POINTER") {
		t.Fatal("curated files not installed")
	}
	arch := r.P.CurationDir(1)
	if readFile(filepath.Join(arch, "DEAD_ENDS.before.md")) != oldDeadEnds || !nonEmpty(filepath.Join(arch, "CURATION.md")) || !nonEmpty(filepath.Join(arch, "prompt.md")) {
		t.Fatal("previous versions / report / prompt not archived")
	}
	all, _ := r.Concerns()
	if all[0].Status != ConcernAddressed || all[0].ClosedBy != "curator 1" {
		t.Fatalf("concern: %+v", all[0])
	}
	if LoadSettings(r.P).CurateRequested || r.S.Curations != 1 || len(r.S.Hygiene) != 1 {
		t.Fatalf("state: %+v", r.S)
	}
	if len(events(t, r, "curated")) != 1 {
		t.Fatal("no curated event")
	}
	// The next planner is handed the clean-up, once.
	must(t, r.Step(ctx))
	if p := readFile(r.P.PlannerPrompt(1)); !strings.Contains(p, "TIDY-ME") {
		t.Fatalf("planner prompt lacks the clean-up:\n%s", p)
	}
	if r.S.Hygiene != nil {
		t.Fatal("hygiene not cleared after planning")
	}
}

func TestBadCurationChangesNothing(t *testing.T) {
	r := newRun(t, "badcurate", true)
	every(r, 0)
	ctx := context.Background()
	must(t, r.Step(ctx))
	before := readFile(r.P.DeadEnds())
	must(t, UpdateSettings(r.P, func(s *Settings) { s.CurateRequested = true }))
	must(t, r.Step(ctx))
	if readFile(r.P.DeadEnds()) != before {
		t.Fatal("an invalid curation changed the dead ends")
	}
	if r.S.Phase != PhasePlan || LoadSettings(r.P).CurateRequested || len(events(t, r, "curate-failed")) != 1 {
		t.Fatalf("phase=%s", r.S.Phase)
	}
	if _, err := os.Stat(r.P.CurationDir(1)); err == nil && nonEmpty(filepath.Join(r.P.CurationDir(1), "CURATION.md")) {
		t.Fatal("failed pass archived as if applied")
	}
}

func TestCuratorFollowsEachDirectionReview(t *testing.T) {
	r := newRun(t, "happy", true)
	every(r, 1)
	ctx := context.Background()
	must(t, r.Step(ctx))
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	es, _ := r.Ledger()
	var seq []string
	for _, e := range es {
		switch e.Event {
		case "planned", "direction", "curated":
			seq = append(seq, e.Event)
		}
	}
	if got := strings.Join(seq, ","); got != "planned,direction,curated" {
		t.Fatalf("sequence %s", got)
	}

	r2 := newRun(t, "happy", true)
	every(r2, 1)
	off := false
	r2.Cfg.Limits.Curate = &off
	must(t, r2.Step(ctx))
	must(t, r2.Loop(ctx, ctx, 5, time.Time{}))
	if len(events(t, r2, "curated")) != 0 || len(events(t, r2, "direction")) != 1 {
		t.Fatal("curate: false did not disable the curator")
	}
}

func TestRespecReplansWithoutDeadEnd(t *testing.T) {
	r := newRun(t, "respec", true)
	every(r, 0)
	ctx := context.Background()
	must(t, r.Step(ctx))
	deadEnds := readFile(r.P.DeadEnds())
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
	if len(events(t, r, "respec")) != 1 || len(events(t, r, "rejected")) != 0 {
		t.Fatal("expected one respec and no rejection")
	}
	if readFile(r.P.DeadEnds()) != deadEnds {
		t.Fatal("respec recorded a dead end")
	}
	p := readFile(r.P.PlannerPrompt(2))
	if !strings.Contains(p, "RESPEC") || !strings.Contains(p, "BRE {4}") {
		t.Fatalf("planner 2 not told about the defect:\n%s", p)
	}
	if r.S.ConsecutiveAbandoned != 0 {
		t.Fatal("acceptance did not reset the abandon count")
	}
}

func TestRespecCountsTowardsAbandonLimit(t *testing.T) {
	r := newRun(t, "respec", true)
	every(r, 0)
	r.Cfg.Limits.MaxConsecutiveAbandon = 1
	ctx := context.Background()
	must(t, r.Step(ctx))
	_ = r.Loop(ctx, ctx, 5, time.Time{})
	if r.S.Phase != PhaseEscalated || !strings.Contains(r.S.EscalationReason, "respec") {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
}

func TestReviewerBlockerAfterRejectResumesByReplanning(t *testing.T) {
	r := newRun(t, "rejectblocker", true)
	every(r, 0)
	ctx := context.Background()
	must(t, r.Step(ctx))
	_ = r.Loop(ctx, ctx, 5, time.Time{})
	if r.S.Phase != PhaseEscalated || r.S.ResumePhase != PhaseWork || r.DefaultResumePhase() != PhasePlan {
		t.Fatalf("phase=%s resume=%s default=%s", r.S.Phase, r.S.ResumePhase, r.DefaultResumePhase())
	}
	if !strings.Contains(r.S.EscalationReason, "re-plans the milestone") || !strings.Contains(r.Status().Next, "continues in phase plan") {
		t.Fatalf("reason=%s next=%s", r.S.EscalationReason, r.Status().Next)
	}
	must(t, r.Resume("", "fix the check"))
	if r.S.Phase != PhasePlan || r.S.ResumeReplans || !strings.Contains(r.S.Notice, "superseded by this planning round") || !strings.Contains(r.S.Notice, "Human guidance: fix the check") {
		t.Fatalf("phase=%s notice=%s", r.S.Phase, r.S.Notice)
	}
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	pl := events(t, r, "planned")
	if r.S.Phase != PhaseComplete || len(pl) != 2 || pl[1].Milestone != 2 || len(events(t, r, "worked")) != 2 {
		t.Fatalf("phase=%s planned=%+v", r.S.Phase, pl)
	}
}

func TestExplicitResumePhaseStillWins(t *testing.T) {
	r := newRun(t, "rejectblocker", true)
	every(r, 0)
	ctx := context.Background()
	must(t, r.Step(ctx))
	_ = r.Loop(ctx, ctx, 5, time.Time{})
	must(t, r.Resume(PhaseWork, ""))
	if r.S.Phase != PhaseWork || r.S.Milestone != 1 || strings.Contains(r.S.Notice, "superseded") {
		t.Fatalf("phase=%s m=%d notice=%s", r.S.Phase, r.S.Milestone, r.S.Notice)
	}
}
