package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nicois/ratchet/internal/spec"
)

func assessmentByID(t *testing.T, r *Run, id int) Assessment {
	t.Helper()
	as, err := r.Assessments()
	must(t, err)
	for _, a := range as {
		if a.ID == id {
			return a
		}
	}
	t.Fatalf("no A%d in %+v", id, as)
	return Assessment{}
}

func TestOneOffAssessmentAnsweredBeforePlanning(t *testing.T) {
	r := newRun(t, "assess", true)
	every(r, 0)
	ctx := context.Background()
	must(t, r.Step(ctx)) // assess + confirm
	// Round 1: the planner asks instead of planning.
	must(t, r.Step(ctx))
	if r.S.Phase != PhasePlan || r.S.Milestone != 1 || r.S.AssessRounds != 1 || r.S.MilestoneTitle != "" {
		t.Fatalf("after the question: phase=%s m=%d rounds=%d title=%q", r.S.Phase, r.S.Milestone, r.S.AssessRounds, r.S.MilestoneTitle)
	}
	a1, a2 := assessmentByID(t, r, 1), assessmentByID(t, r, 2)
	if a1.Kind != spec.AssessOneOff || a1.Status != AssessAnswered || a1.Last == nil || !strings.Contains(a1.Last.Output, "25d55ad283aa400af464c76d713c07ad") {
		t.Fatalf("A1: %+v", a1)
	}
	if a2.Kind != spec.AssessStanding || a2.Status != AssessActive || a2.Last == nil || strings.TrimSpace(a2.Last.Output) != "2" || *a2.Last.SelftestExit != 0 {
		t.Fatalf("A2: %+v %+v", a2, a2.Last)
	}
	// Round 2: the same milestone, re-planned with the answers.
	must(t, r.Step(ctx))
	p := readFile(r.P.PlannerPrompt(1))
	if !strings.Contains(p, "## Assessment results") || !strings.Contains(p, "25d55ad283aa400af464c76d713c07ad") || !strings.Contains(p, "UNVETTED") {
		t.Fatalf("planner round 2 lacks the answer:\n%s", p)
	}
	if strings.Contains(p, "selftest FAILED") || !strings.Contains(p, "selftest passed") {
		t.Fatalf("selftest state wrong:\n%s", p)
	}
	if r.S.Phase != PhaseWork || r.S.Milestone != 1 || r.S.AssessRounds != 0 {
		t.Fatalf("after planning: phase=%s m=%d rounds=%d", r.S.Phase, r.S.Milestone, r.S.AssessRounds)
	}
	if a := assessmentByID(t, r, 1); a.Status != AssessClosed {
		t.Fatalf("A1 should be closed once a plan rests on it: %+v", a)
	}
	a3 := assessmentByID(t, r, 3)
	if a3.Kind != spec.AssessMilestone || a3.Milestone != 1 || a3.Status != AssessPending {
		t.Fatalf("A3: %+v", a3)
	}
	// Work, check (the milestone assessment runs on the handed-back tree), review.
	must(t, r.Step(ctx))
	must(t, r.Step(ctx))
	if got := readFile(r.P.AttemptAssessments(1, 1)); !strings.Contains(got, "A3") || !strings.Contains(got, "\nhi\n") {
		t.Fatalf("milestone assessment report:\n%s", got)
	}
	must(t, r.Step(ctx))
	if p := readFile(r.P.Prompt(1, 1, "reviewer")); strings.Contains(p, "assessments.md") || strings.Contains(p, "A3") {
		t.Fatalf("the reviewer must not see assessments:\n%s", p)
	}
	// m2: the standing one re-runs, the milestone result is shown, then closed.
	must(t, r.Step(ctx))
	p = readFile(r.P.PlannerPrompt(2))
	if !strings.Contains(p, "A3 [milestone") || !strings.Contains(p, "A2 [standing") {
		t.Fatalf("planner m2 briefing:\n%s", p)
	}
	if a := assessmentByID(t, r, 2); a.Runs != 2 {
		t.Fatalf("standing A2 should have re-run: %+v", a)
	}
	if a := assessmentByID(t, r, 3); a.Status != AssessClosed {
		t.Fatalf("A3 should close once m2 is planned: %+v", a)
	}
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
	if countEvents(t, r, "assessment") != 3 || countEvents(t, r, "assessment-round") != 1 || countEvents(t, r, "assessment-run") != 4 {
		t.Fatal("ledger events")
	}
	if log := readFile(r.P.AssessmentLog()); strings.Count(log, "## A2 run") != 2 {
		t.Fatalf("log:\n%s", log)
	}
	if st := r.Status().Text(); !strings.Contains(st, "A2 [standing, active]") {
		t.Fatalf("status:\n%s", st)
	}
}

func TestAssessmentRoundsAreCapped(t *testing.T) {
	r := newRun(t, "assessgreedy", true)
	every(r, 0)
	ctx := context.Background()
	must(t, r.Step(ctx))
	for i := 0; i < 3; i++ {
		must(t, r.Step(ctx))
	}
	if r.S.Phase != PhaseWork || r.S.Milestone != 1 {
		t.Fatalf("phase=%s m=%d reason=%s", r.S.Phase, r.S.Milestone, r.S.EscalationReason)
	}
	if n := countEvents(t, r, "assessment-round"); n != 2 {
		t.Fatalf("rounds: %d", n)
	}
	if p := readFile(r.P.PlannerPrompt(1)); !strings.Contains(p, "0 such round(s) left") {
		t.Fatalf("final round prompt:\n%s", p)
	}
}

func TestOneOffWithSpecIsRefused(t *testing.T) {
	r := newRun(t, "assessmixed", true)
	every(r, 0)
	ctx := context.Background()
	must(t, r.Step(ctx))
	must(t, r.Step(ctx))
	if r.S.Phase != PhaseWork || r.S.AssessRounds != 0 {
		t.Fatalf("phase=%s rounds=%d", r.S.Phase, r.S.AssessRounds)
	}
	if as, _ := r.Assessments(); len(as) != 0 {
		t.Fatalf("a refused one-off must not be registered: %+v", as)
	}
}

func TestStandingAssessmentGoesStale(t *testing.T) {
	r := newRun(t, "happy", true)
	ctx := context.Background()
	must(t, r.Step(ctx))
	id, err := r.AddAssessment(spec.AssessmentItem{Kind: spec.AssessStanding, Question: "README length", Command: "wc -c < README", Inputs: []string{"README"}})
	must(t, err)
	must(t, r.refreshAssessments(ctx, true))
	if a := assessmentByID(t, r, id); a.Status != AssessActive || a.Runs != 1 {
		t.Fatalf("%+v", a)
	}
	must(t, os.WriteFile(filepath.Join(r.S.Workdir, "README"), []byte("changed\n"), 0o644))
	must(t, r.refreshAssessments(ctx, true))
	a := assessmentByID(t, r, id)
	if a.Status != AssessStale || a.Runs != 1 || !strings.Contains(a.Note, "README changed") {
		t.Fatalf("%+v", a)
	}
	if b := r.assessmentBriefing(); !strings.Contains(b, "STALE") {
		t.Fatalf("briefing:\n%s", b)
	}
}

func TestAssessmentCannotWriteTheTree(t *testing.T) {
	r := newRun(t, "happy", true)
	ctx := context.Background()
	must(t, r.Step(ctx))
	id, err := r.AddAssessment(spec.AssessmentItem{Kind: spec.AssessOneOff, Command: "echo x > sneaky.txt; echo ok"})
	must(t, err)
	as, err := r.RunAssessmentsNow(ctx, nil)
	must(t, err)
	if len(as) != 1 || as[0].ID != id || as[0].Last.Tainted == "" || as[0].Status != AssessAnswered {
		t.Fatalf("%+v", as)
	}
	if _, err := os.Stat(filepath.Join(r.S.Workdir, "sneaky.txt")); !os.IsNotExist(err) {
		t.Fatal("the probe's write survived")
	}
	if !strings.Contains(r.FormatAssessment(as[0]), "TAINTED") {
		t.Fatal("taint not shown")
	}
	must(t, r.CancelAssessment(id, "done with it"))
	if err := r.CancelAssessment(id, ""); err == nil {
		t.Fatal("cancelled twice")
	}
}

func TestSandboxedAssessmentIsReadOnly(t *testing.T) {
	requireBwrap(t)
	r := newSandboxedRun(t, "happy")
	ctx := context.Background()
	must(t, r.Step(ctx))
	_, err := r.AddAssessment(spec.AssessmentItem{Kind: spec.AssessOneOff, Command: "echo x > sneaky.txt && echo WROTE || echo blocked"})
	must(t, err)
	as, err := r.RunAssessmentsNow(ctx, nil)
	must(t, err)
	if !strings.Contains(as[0].Last.Output, "blocked") || as[0].Last.Tainted != "" {
		t.Fatalf("%+v", as[0].Last)
	}
}
