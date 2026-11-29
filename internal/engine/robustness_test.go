package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runWithArgs is runWithConfig with a command that splices in extra args,
// so tests can see what ratchet passed (the fake records them).
func runWithArgs(t *testing.T, mode, yaml string) *Run {
	t.Helper()
	repo, _ := setup(t, mode)
	script, _ := filepath.Abs("testdata/fake-harness.sh")
	cfg := filepath.Join(t.TempDir(), "cfg.yaml")
	must(t, os.WriteFile(cfg, []byte("harness:\n  command: [\"bash\", \""+script+"\", \"{{.ExtraArgs}}\"]\n  env: {FAKE_MODE: "+mode+"}\n"+yaml), 0o644))
	r, err := Init(InitOptions{Dir: repo, Goal: "x", ConfigPath: cfg, AutoConfirm: true})
	must(t, err)
	r.Log = t.Logf
	return r
}

// fakeArgs lists the extra args of each invocation of role at milestone n
// (attempt 0: a planner), as the fake harness recorded them.
func fakeArgs(r *Run, n int, role string) []string {
	text := strings.TrimRight(readFile(filepath.Join(r.P.Session(n, 0, role), "fake-args")), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// A role that ran out of time is resumed in its own session, with a short
// prompt that tells it to write its files from what it already knows.
func TestOutOfTimeRoleIsResumed(t *testing.T) {
	r := runWithArgs(t, "slowplanner", "limits: {check_timeout: 10s, kill_grace: 10s}\nroles:\n  planner: {max_time: 2s}\n")
	ctx := context.Background()
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
	if !ledgerHas(t, r, "invalid", "resuming its session") {
		t.Fatal("no invalid event saying the planner is resumed")
	}
	args := fakeArgs(r, 1, "planner")
	if len(args) < 2 || strings.Contains(args[0], "--continue") || !strings.HasPrefix(args[1], "--continue") {
		t.Fatalf("planner args (first try fresh, retry --continue): %q", args)
	}
	retry := readFile(retryPrompt(r.P.PlannerPrompt(1)))
	if !strings.Contains(retry, "Ratchet stopped you before") || strings.Contains(retry, "You are the PLANNER") {
		t.Fatalf("resume prompt should be the short one:\n%s", retry)
	}
	if !strings.Contains(readFile(r.P.PlannerPrompt(1)), "You are the PLANNER") {
		t.Fatal("the first prompt was not kept")
	}
}

// resume_args: [] turns resuming off: the retry starts a fresh session with
// the full prompt.
func TestResumeCanBeDisabled(t *testing.T) {
	r := runWithArgs(t, "slowplanner", "  resume_args: []\nlimits: {check_timeout: 10s, kill_grace: 10s}\nroles:\n  planner: {max_time: 2s}\n")
	ctx := context.Background()
	_ = r.Loop(ctx, ctx, 5, time.Time{})
	for _, a := range fakeArgs(r, 1, "planner") {
		if strings.Contains(a, "--continue") {
			t.Fatalf("resumed although resume_args is []: %q", a)
		}
	}
	if !ledgerHas(t, r, "invalid", "retrying") {
		t.Fatal("no invalid event for the fresh retry")
	}
}

// A harness that dies on startup is reported as such, once, not retried
// and not blamed on the role's output.
func TestHarnessStartFailure(t *testing.T) {
	r := newRun(t, "startfail", true)
	ctx := context.Background()
	_ = r.Loop(ctx, ctx, 5, time.Time{})
	if r.S.Phase != PhaseEscalated {
		t.Fatalf("phase=%s", r.S.Phase)
	}
	why := r.S.EscalationReason
	if !strings.Contains(why, "harness failed to start") || !strings.Contains(why, "Failed to load native addon") || strings.Contains(why, "invalid output") {
		t.Fatalf("reason: %s", why)
	}
	if n := strings.Count(readFile(filepath.Join(r.P.Logs(), "m000-a0-assessor.log")), "### exit="); n != 1 {
		t.Fatalf("assessor ran %d times, want 1", n)
	}
}

// A check marked green that fails before the work sends the spec back.
func TestFalseGreenSentBack(t *testing.T) {
	r := newRun(t, "falsegreen", true)
	ctx := context.Background()
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
	p := readFile(retryPrompt(r.P.PlannerPrompt(1)))
	if !strings.Contains(p, "FAIL on the tree as it stands") || !strings.Contains(p, "`test -s NOPE") {
		t.Fatalf("planner not told about the false green:\n%s", p)
	}
	if !ledgerHas(t, r, "invalid", "marked `# green:`") {
		t.Fatal("no invalid event")
	}
}

// Goal checks that fail because the environment refused a write go to a
// human instead of back to a planner.
func TestEnvironmentalGoalFailureEscalates(t *testing.T) {
	r := newRun(t, "envgoal", true)
	ctx := context.Background()
	_ = r.Loop(ctx, ctx, 5, time.Time{})
	if r.S.Phase != PhaseEscalated {
		t.Fatalf("phase=%s", r.S.Phase)
	}
	if why := r.S.EscalationReason; !strings.Contains(why, "environment refused writes") || !strings.Contains(why, "/nonexistent/cache/x") {
		t.Fatalf("reason: %s", why)
	}
	if !strings.Contains(readFile(r.P.GoalChecks()), "ENVIRONMENT failure") {
		t.Fatal("goal-checks.md lacks the diagnosis")
	}
}

// The reviewer learns how the worker's session really ended.
func TestReviewerToldWorkerExit(t *testing.T) {
	r := newRun(t, "workercrash", true)
	ctx := context.Background()
	_ = r.Loop(ctx, ctx, 3, time.Time{})
	p := readFile(r.P.Prompt(1, 1, "reviewer"))
	if !strings.Contains(p, "exited with code 1") || !strings.Contains(p, "NOT out of time") || !strings.Contains(p, "Soft tool requirement") {
		t.Fatalf("reviewer prompt lacks the worker's exit:\n%s", p)
	}
}

// Planners see what each accepted milestone cost.
func TestHistoryShowsCost(t *testing.T) {
	r := newRun(t, "happy", true)
	ctx := context.Background()
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	p := readFile(r.P.PlannerPrompt(2))
	if !strings.Contains(p, "[cost: 1 worker attempt(s)") || !strings.Contains(p, "change +1/-0 lines]") {
		t.Fatalf("history lacks the cost:\n%s", p)
	}
}

func TestRefusedWrites(t *testing.T) {
	out := `go: downloading golang.org/x/text v0.44.0
go: writing /home/u/go/pkg/mod/cache/download/x.zip: open /home/u/go/pkg/mod/cache/download/x.zip: read-only file system
bash: /work/run.sh: Permission denied
mkdir /tmp/foo: read-only file system
touch: cannot touch '/home/u/.npm/_cacache': Permission denied`
	got := refusedWrites(out, "/work")
	want := []string{"/home/u/go/pkg/mod/cache/download/x.zip", "/home/u/.npm/_cacache"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %q want %q", got, want)
	}
	if ps := refusedWrites("FAIL: expected 3, got 4\n", "/work"); ps != nil {
		t.Fatalf("ordinary failure flagged: %q", ps)
	}
}

// A human who edits the locked GOAL.md while the run is stopped amends it on
// resume: the guards would otherwise restore the locked copy at the next
// role, silently undoing the fix.
func TestResumeAdoptsHumanGoalAmendment(t *testing.T) {
	r := newRun(t, "envgoal", true)
	ctx := context.Background()
	_ = r.Loop(ctx, ctx, 5, time.Time{})
	if r.S.Phase != PhaseEscalated {
		t.Fatalf("phase=%s", r.S.Phase)
	}
	before := readFile(r.P.Goal())
	broken := `echo "mkdir /nonexistent/cache/x: read-only file system" >&2; exit 1`
	fixed := strings.Replace(before, broken+"\n", "", 1)
	if fixed == before {
		t.Fatal("test goal lacks the failing check")
	}
	must(t, os.WriteFile(r.P.Goal(), []byte(fixed), 0o644))
	must(t, r.Resume("", "dropped the environment-bound check"))
	if readFile(r.P.GoalLocked()) != fixed || r.S.GoalHash != fileHash(r.P.Goal()) {
		t.Fatal("the amendment was not locked in")
	}
	if !ledgerHas(t, r, "goal-amended", "1 line(s) removed, 0 added") {
		t.Fatal("no goal-amended event")
	}
	if !strings.Contains(r.S.Notice, "AMENDED the locked GOAL.md") || !strings.Contains(r.S.Notice, "Removed: "+broken) {
		t.Fatalf("planner not told: %s", r.S.Notice)
	}
	ms, _ := filepath.Glob(filepath.Join(r.P.Amendments(), "*-GOAL.before.md"))
	if len(ms) != 1 || readFile(ms[0]) != before {
		t.Fatalf("previous goal not kept: %v", ms)
	}
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
	if ledgerHas(t, r, "violation", "GOAL.md") {
		t.Fatal("the amended goal was reverted")
	}
}

// An edit that breaks the goal is refused, and the run stays stopped.
func TestResumeRefusesInvalidGoalAmendment(t *testing.T) {
	r := newRun(t, "envgoal", true)
	ctx := context.Background()
	_ = r.Loop(ctx, ctx, 5, time.Time{})
	locked := readFile(r.P.GoalLocked())
	must(t, os.WriteFile(r.P.Goal(), []byte("# just a title\n"), 0o644))
	err := r.Resume("", "")
	if err == nil || !strings.Contains(err.Error(), "not a valid goal") {
		t.Fatalf("want refusal, got %v", err)
	}
	if r.S.Phase != PhaseEscalated || readFile(r.P.GoalLocked()) != locked {
		t.Fatalf("state changed: phase=%s", r.S.Phase)
	}
}
