package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nicois/ratchet/internal/config"
)

// declineRun runs until the declining role stops the run.
func declineRun(t *testing.T, role string) *Run {
	t.Helper()
	r := newRun(t, "decline"+role, true)
	ctx := context.Background()
	_ = r.Step(ctx)
	_ = r.Loop(ctx, ctx, 5, time.Time{})
	if r.S.Phase != PhaseEscalated || !r.S.Declined {
		t.Fatalf("%s: phase=%s declined=%v reason=%s", role, r.S.Phase, r.S.Declined, r.S.EscalationReason)
	}
	if !strings.Contains(r.S.EscalationReason, "the "+role+" DECLINED") || !strings.Contains(r.S.EscalationReason, "WRITING-THE-EXPLOIT") {
		t.Fatalf("reason: %s", r.S.EscalationReason)
	}
	if len(events(t, r, "declined")) != 1 {
		t.Fatal("no declined event")
	}
	return r
}

func TestWorkerDeclineStopsWithoutDeadEndAndReplansOnResume(t *testing.T) {
	r := declineRun(t, config.RoleWorker)
	if _, err := os.Stat(filepath.Join(r.S.Workdir, "partial-before-decline.txt")); err == nil {
		t.Fatal("the declining worker's partial changes were kept")
	}
	if strings.Contains(readFile(r.P.DeadEnds()), "WRITING-THE-EXPLOIT") || len(events(t, r, "rejected")) != 0 {
		t.Fatal("a decline was recorded as a failed approach")
	}
	if !nonEmpty(r.P.DeclinedFile(1, 1, config.RoleWorker)) || r.DefaultResumePhase() != PhasePlan {
		t.Fatalf("file kept? resume=%s", r.DefaultResumePhase())
	}
	must(t, r.Resume("", "this is my own device; it is in scope"))
	if !strings.Contains(r.S.Notice, "Do not re-plan the declined work") || !strings.Contains(r.S.Notice, "Human guidance: this is my own device") || strings.Contains(r.S.Notice, "superseded") {
		t.Fatalf("notice: %s", r.S.Notice)
	}
	ctx := context.Background()
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete || !strings.Contains(readFile(r.P.PlannerPrompt(2)), "DECLINED part of the work") {
		t.Fatalf("phase=%s", r.S.Phase)
	}
}

func TestPlannerDeclineIsNotRetried(t *testing.T) {
	r := declineRun(t, config.RolePlanner)
	if strings.Contains(readFile(r.P.PlannerPrompt(1)), "previous attempt was rejected") {
		t.Fatal("a decline was sent back as a format error")
	}
	if r.DefaultResumePhase() != PhasePlan {
		t.Fatalf("resume=%s", r.DefaultResumePhase())
	}
}

func TestReviewerDeclineIsNotAFailSafeReject(t *testing.T) {
	r := declineRun(t, config.RoleReviewer)
	if len(events(t, r, "rejected")) != 0 || strings.Contains(readFile(r.P.DeadEnds()), "review could not be completed") {
		t.Fatal("reviewer decline turned into a rejection")
	}
}

func TestDirectionAndCuratorDeclinesStopTheRun(t *testing.T) {
	failed := map[string]string{config.RoleDirection: "direction-failed", config.RoleCurator: "curate-failed"}
	for _, role := range []string{config.RoleDirection, config.RoleCurator} {
		r := newRun(t, "decline"+role, true)
		every(r, 1)
		ctx := context.Background()
		must(t, r.Step(ctx))
		_ = r.Loop(ctx, ctx, 5, time.Time{})
		if r.S.Phase != PhaseEscalated || !r.S.Declined || len(events(t, r, failed[role])) != 0 {
			t.Fatalf("%s: phase=%s reason=%s", role, r.S.Phase, r.S.EscalationReason)
		}
	}
}

func TestAssessorDeclineStopsBeforeConfirm(t *testing.T) {
	r := newRun(t, "declineassessor", true)
	_ = r.Step(context.Background())
	if r.S.Phase != PhaseEscalated || !r.S.Declined || r.DefaultResumePhase() != PhaseAssess {
		t.Fatalf("phase=%s resume=%s", r.S.Phase, r.DefaultResumePhase())
	}
}
