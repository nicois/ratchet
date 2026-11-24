package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runWithConfig starts an auto-confirmed run whose config is limits/roles
// YAML (the harness lines are added).
func runWithConfig(t *testing.T, mode, yaml string) *Run {
	t.Helper()
	repo, _ := setup(t, mode)
	script, _ := filepath.Abs("testdata/fake-harness.sh")
	cfg := filepath.Join(t.TempDir(), "cfg.yaml")
	must(t, os.WriteFile(cfg, []byte("harness:\n  command: [\"bash\", \""+script+"\"]\n  env: {FAKE_MODE: "+mode+"}\n"+yaml), 0o644))
	r, err := Init(InitOptions{Dir: repo, Goal: "x", ConfigPath: cfg, AutoConfirm: true})
	must(t, err)
	r.Log = t.Logf
	return r
}

func ledgerHas(t *testing.T, r *Run, event, substr string) bool {
	t.Helper()
	es, err := r.Ledger()
	must(t, err)
	for _, e := range es {
		if e.Event == event && strings.Contains(e.Detail, substr) {
			return true
		}
	}
	return false
}

// Red/green: a check that passes before the work sends the spec back; the
// planner may keep it by justifying it, and the reviewer sees the results.
func TestRedGreen(t *testing.T) {
	r := newRun(t, "alreadygreen", true)
	ctx := context.Background()
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase %s: %s", r.S.Phase, r.S.EscalationReason)
	}
	first := readFile(retryPrompt(r.P.PlannerPrompt(1)))
	if !strings.Contains(first, "already PASS before any work") || !strings.Contains(first, "`test -s README`") {
		t.Fatalf("the planner was not told which check is already green:\n%s", first)
	}
	before := readFile(r.P.RedChecks(1))
	if !strings.Contains(before, "red (failed, as it should)") || !strings.Contains(before, "green, justified: the base file must survive") {
		t.Fatalf("checks-before.md:\n%s", before)
	}
	if !strings.Contains(readFile(r.P.Prompt(1, 1, "reviewer")), r.P.RedChecks(1)) {
		t.Fatal("the reviewer is not pointed at the before-work results")
	}
}

func TestRedGreenCanBeDisabled(t *testing.T) {
	r := runWithConfig(t, "alreadygreen", "limits: {check_timeout: 10s, red_green: false}\n")
	ctx := context.Background()
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete || strings.Contains(readFile(r.P.PlannerPrompt(1)), "already PASS") {
		t.Fatalf("red_green: false still enforced (phase %s)", r.S.Phase)
	}
	if _, err := os.Stat(r.P.RedChecks(1)); err == nil {
		t.Fatal("checks-before.md written with red/green disabled")
	}
}

func TestUntouchedNamedPathIsFlagged(t *testing.T) {
	r := newRun(t, "untouched", true)
	ctx := context.Background()
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	flags := readFile(r.P.Flags(1, 1))
	if !strings.Contains(flags, "`NOTES.md`: named in the spec") || strings.Contains(flags, "`hello.txt`") {
		t.Fatalf("flags:\n%s", flags)
	}
}

// A worker that goes quiet is stopped by the watchdog and retried once.
func TestStalledWorkerIsRetried(t *testing.T) {
	r := runWithConfig(t, "stall", "limits: {check_timeout: 10s, stall_after: 400ms}\nroles:\n  worker: {max_time: 60s}\n")
	ctx := context.Background()
	start := time.Now()
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("the stalled worker was not stopped early (%s)", took)
	}
	if r.S.Phase != PhaseComplete || r.S.Accepted != 1 {
		t.Fatalf("phase %s accepted %d: %s", r.S.Phase, r.S.Accepted, r.S.EscalationReason)
	}
	if !ledgerHas(t, r, "stuck", "nothing it wrote changed for 400ms") {
		t.Fatal("no stuck event")
	}
	if !strings.Contains(readFile(r.P.Prompt(1, 2, "worker")), "seemed stuck") {
		t.Fatal("the retry's worker was not told why")
	}
	if _, err := os.Stat(filepath.Join(r.S.Workdir, "stalled.txt")); err == nil {
		t.Fatal("the stalled attempt's changes were kept")
	}
	if !strings.Contains(readFile(filepath.Join(r.P.Logs(), "m001-a1-worker.log")), "stalled=true") {
		t.Fatal("the log does not record the stall")
	}
}

// A worker whose transcript shows a loop is retried with the same spec
// instead of being sent back for re-planning as too big.
func TestLoopingWorkerIsRetried(t *testing.T) {
	r := runWithConfig(t, "loop", "limits: {check_timeout: 10s, kill_grace: 10s}\nroles:\n  worker: {max_time: 2s}\n")
	ctx := context.Background()
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete || r.S.Accepted != 1 {
		t.Fatalf("phase %s accepted %d: %s", r.S.Phase, r.S.Accepted, r.S.EscalationReason)
	}
	if !ledgerHas(t, r, "stuck", "it looks LOOPED") || !ledgerHas(t, r, "stuck", "6 identical tool calls") {
		t.Fatal("no loop diagnosis in the ledger")
	}
	if !strings.Contains(readFile(r.P.Trace(1, 1)), "Verdict: loop") {
		t.Fatalf("trace.md:\n%s", readFile(r.P.Trace(1, 1)))
	}
}

// Once the retry is spent, an unfinished worker goes back to the planner
// with what its session shows.
func TestStuckRetryIsLimited(t *testing.T) {
	r := runWithConfig(t, "loop", "limits: {check_timeout: 10s, kill_grace: 10s, max_stuck_retries: -1}\nroles:\n  worker: {max_time: 2s}\n")
	ctx := context.Background()
	for r.S.Phase != PhasePlan || r.S.Milestone == 0 || r.S.MilestoneTitle == "" || r.S.Attempt != 1 || !r.S.WorkerOutOfTime {
		must(t, r.Step(ctx))
		if r.S.Phase.Stops() {
			t.Fatalf("stopped: %s", r.S.EscalationReason)
		}
	}
	if ledgerHas(t, r, "stuck", "") {
		t.Fatal("retried despite max_stuck_retries: -1")
	}
	if !strings.Contains(r.S.Notice, "TOO BIG") || !strings.Contains(r.S.Notice, "It was looping, with no retry left") {
		t.Fatalf("notice: %s", r.S.Notice)
	}
}

func TestOpenQuestions(t *testing.T) {
	r := newRun(t, "happy", false)
	must(t, r.Step(context.Background())) // assess: the fake goal's open questions are "- none"
	if qs := r.OpenQuestions(); len(qs) != 0 {
		t.Fatalf("%q", qs)
	}
	g := readFile(r.P.Goal()) + "\n- Install Ghidra? Default if unanswered: no.\n  It is 450 MB.\n- Does done need the DSP?\n"
	must(t, os.WriteFile(r.P.Goal(), []byte(strings.Replace(g, "- none\n", "", 1)), 0o644))
	qs := r.OpenQuestions()
	if len(qs) != 2 || qs[0] != "Install Ghidra? Default if unanswered: no. It is 450 MB." {
		t.Fatalf("%q", qs)
	}
	must(t, r.Confirm())
	if !ledgerHas(t, r, "confirmed", "2 open question(s)") {
		t.Fatal("confirmation does not record the open questions")
	}
}

// A goal-level concern is a blocker: the run stops at once, and the
// human's resume note closes it as the ruling the next planner follows.
func TestGoalConcernStopsForARuling(t *testing.T) {
	r := newRun(t, "goalconcern", true)
	ctx := context.Background()
	var st *Stopped
	if err := r.Loop(ctx, ctx, 5, time.Time{}); !errors.As(err, &st) || st.Phase != PhaseEscalated {
		t.Fatalf("want a stop, got %v", err)
	}
	if !strings.Contains(r.S.EscalationReason, "goal-level concern C1") || r.S.Milestone != 1 {
		t.Fatalf("reason: %s", r.S.EscalationReason)
	}
	cs := r.openGoalConcerns()
	if len(cs) != 1 || cs[0].Level != "blocker" || !strings.Contains(cs[0].Line(), "[goal, blocker]") {
		t.Fatalf("%+v", cs)
	}
	must(t, r.Resume("", "a trailing newline is fine"))
	if len(r.openGoalConcerns()) != 0 || !strings.Contains(r.S.Notice, "A human ruled on goal-level concern(s) C1: a trailing newline is fine") {
		t.Fatalf("not ruled: notice %q", r.S.Notice)
	}
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase %s: %s", r.S.Phase, r.S.EscalationReason)
	}
	all, _ := r.Concerns()
	if all[0].ClosedBy != "the human (resume)" || !strings.Contains(all[0].Note, "human ruling: a trailing newline is fine") {
		t.Fatalf("%+v", all[0])
	}
}

// Declaring done while a goal-level concern is open stops instead of
// completing.
func TestGoalConcernHoldsCompletion(t *testing.T) {
	r := newRun(t, "goaldone", true)
	ctx := context.Background()
	var st *Stopped
	if err := r.Loop(ctx, ctx, 5, time.Time{}); !errors.As(err, &st) || st.Phase != PhaseEscalated {
		t.Fatalf("want a stop, got %v (phase %s)", err, r.S.Phase)
	}
	if !strings.Contains(r.S.EscalationReason, "declared the goal met") || r.S.Accepted != 1 {
		t.Fatalf("reason: %s", r.S.EscalationReason)
	}
	must(t, r.Resume("", "yes, the whole file"))
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase %s: %s", r.S.Phase, r.S.EscalationReason)
	}
}
