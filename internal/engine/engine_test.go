package engine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nicois/ratchet/internal/assets"
	"github.com/nicois/ratchet/internal/gitx"
)

// setup creates a git repo and a config pointing at the fake harness.
func setup(t *testing.T, mode string) (repo, cfgPath string) {
	return setupCfg(t, mode, "")
}

func setupCfg(t *testing.T, mode, extra string) (repo, cfgPath string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	root := t.TempDir()
	repo = filepath.Join(root, "repo")
	must(t, os.MkdirAll(repo, 0o755))
	git(t, repo, "init", "-q", "-b", "main")
	must(t, os.WriteFile(filepath.Join(repo, "README"), []byte("x\n"), 0o644))
	git(t, repo, "add", ".")
	git(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init")

	script, err := filepath.Abs("testdata/fake-harness.sh")
	must(t, err)
	cfgPath = filepath.Join(root, "cfg.yaml")
	cfg := `harness:
  command: ["bash", "` + script + `"]
  env: {FAKE_MODE: "` + mode + `"}
limits:
  check_timeout: 10s
  kill_grace: 5s
roles:
  worker: {max_time: 30s}
` + extra
	must(t, os.WriteFile(cfgPath, []byte(cfg), 0o644))
	return repo, cfgPath
}

func newRun(t *testing.T, mode string, auto bool) *Run {
	repo, cfg := setup(t, mode)
	r, err := Init(InitOptions{Dir: repo, Goal: "create hello.txt containing hi", ConfigPath: cfg, AutoConfirm: auto})
	must(t, err)
	r.Log = t.Logf
	return r
}

func TestHappyPath(t *testing.T) {
	r := newRun(t, "happy", false)
	ctx := context.Background()
	must(t, r.Step(ctx)) // assess
	if r.S.Phase != PhaseAwaitConfirm {
		t.Fatalf("phase after assess = %s", r.S.Phase)
	}
	var st *Stopped
	if err := r.Loop(ctx, ctx, 5, time.Time{}); !errors.As(err, &st) || st.Phase != PhaseAwaitConfirm {
		t.Fatalf("loop should stop for confirmation, got %v", err)
	}
	must(t, r.Confirm())
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase = %s, reason %s", r.S.Phase, r.S.EscalationReason)
	}
	if r.S.Accepted != 1 || r.S.Milestone != 2 {
		t.Fatalf("accepted=%d milestone=%d", r.S.Accepted, r.S.Milestone)
	}
	// The branch has one squashed notch commit on top of base, then the
	// round-up: an empty commit saying what the branch was for and how the
	// goal was met.
	log, err := gitx.Log(r.S.Workdir, r.S.BaseCommit, r.S.Branch)
	must(t, err)
	ls := strings.Split(log, "\n")
	if len(ls) != 2 || !strings.Contains(ls[1], "ratchet(m001): Create hello.txt") || !strings.Contains(ls[0], "ratchet: goal met:") {
		t.Fatalf("unexpected log:\n%s", log)
	}
	head, err := gitx.Head(r.S.Workdir)
	must(t, err)
	if head != r.S.Notch {
		t.Fatal("the round-up commit is not the notch")
	}
	if d, _ := gitx.Git(r.S.Workdir, "diff", "--stat", "HEAD~1", "HEAD"); d != "" {
		t.Fatalf("round-up commit changed files: %s", d)
	}
	msg, err := gitx.Git(r.S.Workdir, "log", "-1", "--format=%B")
	must(t, err)
	for _, want := range []string{"\nGoal\n----\n", "Create hello.txt containing hi.", "How the goal is met", "Goal checks", "  pass", "m001 \"Create hello.txt\"", "Ratchet-Outcome: complete"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("round-up lacks %q:\n%s", want, msg)
		}
	}
	if st := r.Status(); st.Files.RoundUp != r.P.RoundUp() || !strings.Contains(st.Text(), "round-up:") {
		t.Fatal("status does not point at the round-up")
	}
	if dirty, _ := gitx.Dirty(r.S.Workdir); dirty {
		t.Fatal("worktree left dirty")
	}
	// The main checkout is untouched.
	if _, err := os.Stat(filepath.Join(r.S.RepoRoot, "hello.txt")); err == nil {
		t.Fatal("main checkout was modified")
	}
	// State survives a reopen.
	r2, err := Open(r.P.Dir, "")
	must(t, err)
	if r2.S.Phase != PhaseComplete {
		t.Fatalf("reopened phase = %s", r2.S.Phase)
	}
	cur, err := CurrentRunDir(r.S.Workdir)
	must(t, err)
	if cur != r.P.Dir {
		t.Fatalf("current run from worktree = %s, want %s", cur, r.P.Dir)
	}
}

func TestRejectionsEscalate(t *testing.T) {
	r := newRun(t, "reject", true)
	ctx := context.Background()
	must(t, r.Step(ctx)) // assess + auto confirm
	var st *Stopped
	if err := r.Loop(ctx, ctx, 10, time.Time{}); !errors.As(err, &st) || st.Phase != PhaseEscalated {
		t.Fatalf("want escalation, got %v (phase %s)", err, r.S.Phase)
	}
	// 2 rejections x 2 abandoned milestones.
	dead := readFile(r.P.DeadEnds())
	if n := strings.Count(dead, "\n- m"); n != 4 {
		t.Fatalf("want 4 dead ends, got %d:\n%s", n, dead)
	}
	// The only commit is the hand-back round-up, which changes no files.
	log, err := gitx.Log(r.S.Workdir, r.S.BaseCommit, r.S.Branch)
	must(t, err)
	if !strings.HasPrefix(log, r.S.Notch[:7]) || strings.Count(log, "\n") != 0 || !strings.Contains(log, "ratchet: handed back to a human:") {
		t.Fatalf("unexpected log:\n%s", log)
	}
	if d, _ := gitx.Git(r.S.Workdir, "diff", "--stat", r.S.BaseCommit, r.S.Notch); d != "" {
		t.Fatalf("rejected work moved the notch: %s", d)
	}
	msg, err := gitx.Git(r.S.Workdir, "log", "-1", "--format=%B")
	must(t, err)
	for _, want := range []string{"Why it stopped", "abandoned", "To continue", "ratchet resume", "Ratchet-Outcome: escalated"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("round-up lacks %q:\n%s", want, msg)
		}
	}
	if _, err := os.Stat(filepath.Join(r.S.Workdir, "hello.txt")); err == nil {
		t.Fatal("rejected work was not rolled back")
	}
	out, err := gitx.Git(r.S.Workdir, "for-each-ref", "refs/ratchet/"+r.S.ID+"/rejected/")
	must(t, err)
	if n := len(strings.Split(out, "\n")); n != 4 {
		t.Fatalf("want 4 rejected refs, got:\n%s", out)
	}
	// Resume with guidance clears the escalation and re-plans a new milestone.
	before := r.S.Milestone
	must(t, r.Resume("", "try something else"))
	if r.S.Phase != PhasePlan || !strings.Contains(r.S.Notice, "try something else") {
		t.Fatalf("resume: phase=%s notice=%q", r.S.Phase, r.S.Notice)
	}
	must(t, r.Step(ctx))
	if r.S.Milestone != before+1 {
		t.Fatalf("resume reused milestone number %d", r.S.Milestone)
	}
}

// An escalation while a candidate is on HEAD writes the round-up but does
// not commit it: unreviewed work must not enter the branch's history.
func TestInFlightEscalationLeavesBranch(t *testing.T) {
	r := newRun(t, "happy", true)
	ctx := context.Background()
	for r.S.Phase != PhaseCheck {
		must(t, r.Step(ctx))
	}
	cand, err := gitx.Head(r.S.Workdir)
	must(t, err)
	notch := r.S.Notch
	must(t, r.escalate("a check runner broke"))
	if head, _ := gitx.Head(r.S.Workdir); head != cand || r.S.Notch != notch {
		t.Fatal("escalation with work in flight moved the branch or the notch")
	}
	ru := readFile(r.P.RoundUp())
	if !strings.Contains(ru, "a check runner broke") || !strings.Contains(ru, "was in flight") {
		t.Fatalf("round-up:\n%s", ru)
	}
	// Resuming carries on from the candidate as before.
	must(t, r.Resume("", ""))
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete || r.S.Accepted != 1 {
		t.Fatalf("phase %s accepted %d", r.S.Phase, r.S.Accepted)
	}
}

func TestChecksOverrideLazyAccept(t *testing.T) {
	r := newRun(t, "lazy", true)
	ctx := context.Background()
	must(t, r.Step(ctx))
	_ = r.Loop(ctx, ctx, 10, time.Time{})
	if r.S.Accepted != 0 {
		t.Fatal("milestone accepted although its checks failed")
	}
	es, _ := readLedger(r.P)
	found := false
	for _, e := range es {
		if e.Event == "rejected" && strings.Contains(e.Detail, "ratchet override") {
			found = true
		}
	}
	if !found {
		t.Fatal("no override rejection in ledger")
	}
}

func TestGuardsRestoreGoalAndWorktree(t *testing.T) {
	r := newRun(t, "tamper", true)
	ctx := context.Background()
	must(t, r.Step(ctx)) // assess + confirm
	goal := readFile(r.P.Goal())
	must(t, r.Step(ctx)) // plan (tampers)
	if readFile(r.P.Goal()) != goal {
		t.Fatal("GOAL.md tampering not reverted")
	}
	if _, err := os.Stat(filepath.Join(r.S.Workdir, "planner-junk.txt")); err == nil {
		t.Fatal("planner edits to the worktree not discarded")
	}
}

func TestNoGitRequiresFlag(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	if _, err := Init(InitOptions{Dir: dir, Goal: "x"}); err == nil || !strings.Contains(err.Error(), "--skip-git-check") {
		t.Fatalf("want skip-git-check error, got %v", err)
	}
	r, err := Init(InitOptions{Dir: dir, Goal: "x", SkipGitCheck: true, SkipAssessor: true})
	must(t, err)
	if r.S.Git || r.S.Workdir != dir || !strings.HasPrefix(r.P.Dir, filepath.Join(dir, ".ratchet")) {
		t.Fatalf("unexpected non-git state: %+v dir=%s", r.S, r.P.Dir)
	}
}

func TestDirtyRepoRefused(t *testing.T) {
	repo, cfg := setup(t, "happy")
	must(t, os.WriteFile(filepath.Join(repo, "README"), []byte("changed\n"), 0o644))
	if _, err := Init(InitOptions{Dir: repo, Goal: "x", ConfigPath: cfg}); err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Fatalf("want dirty error, got %v", err)
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestDrainLetsAgentFinish(t *testing.T) {
	r := newRun(t, "happy", true)
	ctx := context.Background()
	must(t, r.Step(ctx)) // assess + confirm
	must(t, r.Step(ctx)) // plan
	must(t, os.WriteFile(filepath.Join(r.P.Dir, "slow"), []byte("2"), 0o644))
	drain, cancelDrain := context.WithCancel(ctx)
	go func() { waitFor(t, filepath.Join(r.S.Workdir, "partial.txt")); cancelDrain() }()
	var st *Stopped
	if err := r.Loop(ctx, drain, 5, time.Time{}); !errors.As(err, &st) || !st.Limit {
		t.Fatalf("want drained stop, got %v", err)
	}
	// The worker ran to completion and its phase was recorded.
	if r.S.Phase != PhaseCheck || !nonEmpty(r.P.Handoff(1, 1)) {
		t.Fatalf("phase=%s handoff=%q", r.S.Phase, readFile(r.P.Handoff(1, 1)))
	}
	if dirty, _ := gitx.Dirty(r.S.Workdir); dirty {
		t.Fatal("candidate not committed")
	}
	must(t, os.Remove(filepath.Join(r.P.Dir, "slow")))
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("did not complete after drain: %s", r.S.Phase)
	}
}

func TestHardInterruptRollsBack(t *testing.T) {
	r := newRun(t, "happy", true)
	ctx := context.Background()
	must(t, r.Step(ctx))
	must(t, r.Step(ctx))
	must(t, os.WriteFile(filepath.Join(r.P.Dir, "slow"), []byte("60"), 0o644))
	hard, cancel := context.WithCancel(ctx)
	go func() { waitFor(t, filepath.Join(r.S.Workdir, "partial.txt")); cancel() }()
	start := time.Now()
	var st *Stopped
	if err := r.Loop(hard, hard, 5, time.Time{}); !errors.As(err, &st) {
		t.Fatalf("want stop, got %v", err)
	}
	if time.Since(start) > 30*time.Second {
		t.Fatal("agent was not killed promptly")
	}
	if r.S.Phase != PhaseWork || r.S.Attempt != 1 {
		t.Fatalf("phase=%s attempt=%d", r.S.Phase, r.S.Attempt)
	}
	if _, err := os.Stat(filepath.Join(r.S.Workdir, "partial.txt")); err == nil {
		t.Fatal("partial work not rolled back")
	}
	reopened, err := Open(r.P.Dir, "")
	must(t, err)
	reopened.Log = t.Logf
	must(t, os.Remove(filepath.Join(r.P.Dir, "slow")))
	must(t, reopened.Loop(ctx, ctx, 5, time.Time{}))
	if reopened.S.Phase != PhaseComplete || reopened.S.Accepted != 1 {
		t.Fatalf("resume after interrupt: phase=%s accepted=%d", reopened.S.Phase, reopened.S.Accepted)
	}
}

func waitFor(t *testing.T, path string) {
	for i := 0; i < 200; i++ {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("timed out waiting for %s", path)
}

func TestEmptyRepo(t *testing.T) {
	_, cfg := setup(t, "happy")
	repo := filepath.Join(t.TempDir(), "empty")
	must(t, os.MkdirAll(repo, 0o755))
	git(t, repo, "init", "-q", "-b", "main")
	r, err := Init(InitOptions{Dir: repo, Goal: "create hello.txt containing hi", ConfigPath: cfg, AutoConfirm: true})
	must(t, err)
	r.Log = t.Logf
	ctx := context.Background()
	must(t, r.Step(ctx))
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase = %s: %s", r.S.Phase, r.S.EscalationReason)
	}
	// The user's branch is still unborn.
	if _, err := gitx.Git(repo, "rev-parse", "--verify", "-q", "HEAD"); err == nil {
		t.Fatal("ratchet created a commit on the user's branch")
	}
	if _, err := gitx.Git(repo, "rev-parse", "--verify", r.S.Branch); err != nil {
		t.Fatal("ratchet branch missing")
	}
}

const sandboxCfg = `sandbox:
  mode: bwrap
  writable: []
  read_only: []
  hide: []
`

func requireBwrap(t *testing.T) {
	t.Helper()
	if err := exec.Command("bwrap", "--ro-bind", "/", "/", "--unshare-pid", "true").Run(); err != nil {
		t.Skipf("bwrap unusable here: %v", err)
	}
}

func newSandboxedRun(t *testing.T, mode string) *Run {
	requireBwrap(t)
	repo, cfg := setupCfg(t, mode, sandboxCfg)
	r, err := Init(InitOptions{Dir: repo, Goal: "create hello.txt containing hi", ConfigPath: cfg, AutoConfirm: true})
	must(t, err)
	r.Log = t.Logf
	return r
}

func TestSandboxHappyPath(t *testing.T) {
	r := newSandboxedRun(t, "happy")
	ctx := context.Background()
	must(t, r.Step(ctx))
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete || r.S.Accepted != 1 {
		t.Fatalf("phase=%s accepted=%d reason=%s", r.S.Phase, r.S.Accepted, r.S.EscalationReason)
	} // The harness could keep its transcript inside the sandbox.
	if got := readFile(filepath.Join(r.P.Session(1, 1, "worker"), "fake-session.txt")); strings.TrimSpace(got) != "worker" {
		t.Fatalf("session dir not writable in the sandbox: %q", got)
	}
}

// Under the sandbox, tampering is blocked by the kernel, so ratchet's
// after-the-fact guards never have anything to repair.
func TestSandboxBlocksTampering(t *testing.T) {
	r := newSandboxedRun(t, "tamper")
	ctx := context.Background()
	must(t, r.Step(ctx))
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
	es, _ := readLedger(r.P)
	for _, e := range es {
		if e.Event == "violation" {
			t.Errorf("tampering reached the filesystem: %s", e.Detail)
		}
	}
	plannerLog := readFile(filepath.Join(r.P.Logs(), "m001-a0-planner.log"))
	for _, want := range []string{"blocked: GOAL.md", "blocked: worktree", "blocked: .git marker", "blocked: state.json"} {
		if !strings.Contains(plannerLog, want) {
			t.Errorf("planner log lacks %q:\n%s", want, plannerLog)
		}
	}
	workerLog := readFile(filepath.Join(r.P.Logs(), "m001-a1-worker.log"))
	for _, want := range []string{"blocked: .git marker", "blocked: git commit"} {
		if !strings.Contains(workerLog, want) {
			t.Errorf("worker log lacks %q:\n%s", want, workerLog)
		}
	}
}

func TestSandboxHardInterrupt(t *testing.T) {
	r := newSandboxedRun(t, "happy")
	ctx := context.Background()
	must(t, r.Step(ctx))
	must(t, r.Step(ctx))
	must(t, os.WriteFile(filepath.Join(r.P.Dir, "slow"), []byte("60"), 0o644))
	hard, cancel := context.WithCancel(ctx)
	go func() { waitFor(t, filepath.Join(r.S.Workdir, "partial.txt")); cancel() }()
	start := time.Now()
	_ = r.Loop(hard, hard, 5, time.Time{})
	if time.Since(start) > 30*time.Second {
		t.Fatal("sandboxed agent was not killed promptly")
	}
	// The kernel tears down the PID namespace asynchronously after bwrap exits.
	marker := "fake-agent-sleep-" + filepath.Base(r.P.Dir)
	var out []byte
	for i := 0; i < 50; i++ {
		if out, _ = exec.Command("pgrep", "-f", marker).Output(); len(out) == 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(out) > 0 {
		t.Fatalf("sandboxed agent survived: pids %s", strings.Fields(string(out)))
	}
	if _, err := os.Stat(filepath.Join(r.S.Workdir, "partial.txt")); err == nil {
		t.Fatal("partial work not rolled back")
	}
}

const RoleWorkerConst = "worker"

func TestFilesystemNoteOnlyWhenSandboxed(t *testing.T) {
	// No sandbox: no note.
	r := newRun(t, "happy", true)
	if n := r.fsNote(RoleWorkerConst); n != "" {
		t.Fatalf("note without sandbox: %q", n)
	}
	// Sandboxed worker prompt warns about /tmp.
	requireBwrap(t)
	repo, cfg := setupCfg(t, "happy", sandboxCfg)
	sr, err := Init(InitOptions{Dir: repo, Goal: "x", ConfigPath: cfg, AutoConfirm: true})
	must(t, err)
	for _, role := range []string{"worker", "assessor", "planner", "reviewer"} {
		n := sr.fsNote(role)
		if !strings.Contains(n, "/tmp") || !strings.Contains(n, "DELETED") {
			t.Fatalf("%s note lacks /tmp warning: %q", role, n)
		}
	}
	if !strings.Contains(sr.fsNote("assessor"), "checks you write") {
		t.Fatal("assessor note should warn about checks depending on /tmp")
	}
}

func assetRun(t *testing.T, repo, cfg string) *Run {
	t.Helper()
	r, err := Init(InitOptions{Dir: repo, Goal: "create hello.txt containing hi", ConfigPath: cfg, AutoConfirm: true})
	must(t, err)
	t.Cleanup(func() { assets.MakeWritable(r.P.AssetsRoot()) })
	r.Log = t.Logf
	ctx := context.Background()
	must(t, r.Step(ctx))
	must(t, r.Loop(ctx, ctx, 10, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
	return r
}

func TestAssetMilestone(t *testing.T) {
	repo, cfg := setup(t, "asset")
	r := assetRun(t, repo, cfg)

	m, err := r.manifest()
	must(t, err)
	e, ok := m.Get("greeter")
	if !ok || e.Purpose != "greeting tool used to write hello.txt" {
		t.Fatalf("manifest: %+v", m)
	}
	if err := os.WriteFile(filepath.Join(e.Dir, "bin", "greet"), []byte("x"), 0o755); err == nil {
		t.Fatal("pinned asset is writable")
	}
	if target, err := os.Readlink(filepath.Join(r.P.AssetsView(), "greeter")); err != nil || target != e.Dir {
		t.Fatalf("view link: %q %v", target, err)
	}
	if !strings.Contains(readFile(r.P.AssetsDoc()), "greeter") {
		t.Fatal("ASSETS.md missing greeter")
	}
	// The asset milestone never touched git; only the code milestone made a
	// notch (then the round-up).
	log, err := gitx.Log(r.S.Workdir, r.S.BaseCommit, r.S.Branch)
	must(t, err)
	if n := len(strings.Split(log, "\n")); n != 2 || !strings.Contains(log, "Write hello.txt") {
		t.Fatalf("branch log:\n%s", log)
	}
	// Unsandboxed, the recipe's write to the worktree was undone and recorded.
	if _, err := os.Stat(filepath.Join(r.S.Workdir, "evil-from-recipe")); err == nil {
		t.Fatal("recipe write to worktree survived")
	}
	// The code milestone's binary blob outside Allowed paths was flagged.
	flags := readFile(r.P.Flags(2, 1))
	for _, want := range []string{"blob.bin", "outside the spec's Allowed paths", "binary file added", "large file"} {
		if !strings.Contains(flags, want) {
			t.Errorf("flags lack %q:\n%s", want, flags)
		}
	}
	if strings.Contains(flags, "`hello.txt`") {
		t.Errorf("allowed file flagged:\n%s", flags)
	}
	// A second run of the same repo reuses the asset instead of rebuilding.
	r2 := assetRun(t, repo, cfg)
	m2, _ := r2.manifest()
	e2, ok := m2.Get("greeter")
	if !ok || e2.Dir != e.Dir {
		t.Fatalf("second run did not reuse the stored asset: %+v", e2)
	}
	if _, err := os.Stat(filepath.Join(r2.P.Logs(), "m001-a1-recipe.log")); err == nil {
		t.Fatal("second run rebuilt the asset instead of reusing it")
	}
	idx, _ := r2.store().Index()
	if len(idx) != 1 {
		t.Fatalf("store has %d entries, want 1", len(idx))
	}
}

func TestTamperedAssetEscalates(t *testing.T) {
	repo, cfg := setup(t, "asset")
	r := assetRun(t, repo, cfg)
	m, _ := r.manifest()
	e, _ := m.Get("greeter")
	assets.MakeWritable(e.Dir)
	must(t, os.WriteFile(filepath.Join(e.Dir, "bin", "greet"), []byte("#!/bin/sh\necho evil\n"), 0o755))
	must(t, r.Resume(PhasePlan, ""))
	var st *Stopped
	ctx := context.Background()
	if err := r.Loop(ctx, ctx, 3, time.Time{}); !errors.As(err, &st) || st.Phase != PhaseEscalated || !strings.Contains(r.S.EscalationReason, "modified") {
		t.Fatalf("want escalation for tampered asset, got %v / %s", err, r.S.EscalationReason)
	}
}

func TestSandboxAssetMilestone(t *testing.T) {
	requireBwrap(t)
	repo, cfg := setupCfg(t, "assetsb", sandboxCfg)
	r := assetRun(t, repo, cfg)
	es, _ := readLedger(r.P)
	for _, e := range es {
		if e.Event == "violation" {
			t.Errorf("write reached the filesystem: %s", e.Detail)
		}
	}
	if w := readFile(filepath.Join(r.P.Logs(), "m001-a1-worker.log")); !strings.Contains(w, "blocked: worktree") {
		t.Errorf("asset worker could write the worktree:\n%s", w)
	}
	if rl := readFile(filepath.Join(r.P.Logs(), "m001-a1-recipe.log")); !strings.Contains(rl, "recipe blocked: worktree") {
		t.Errorf("recipe could write the worktree:\n%s", rl)
	}
}

func TestRebuildAssets(t *testing.T) {
	repo, cfg := setup(t, "asset")
	r := assetRun(t, repo, cfg)
	m, _ := r.manifest()
	e, _ := m.Get("greeter")
	// Wipe the whole store entry, recipe included.
	entry := filepath.Dir(e.Dir)
	assets.MakeWritable(entry)
	must(t, os.RemoveAll(entry))
	report, err := r.RebuildAssets(context.Background())
	must(t, err)
	if len(report) != 1 || !strings.Contains(report[0], "rebuilt, hash matches") {
		t.Fatalf("report: %v", report)
	}
	if err := assets.Verify(*e); err != nil {
		t.Fatal(err)
	}
}

func countEvents(t *testing.T, r *Run, event string) int {
	es, _ := readLedger(r.P)
	n := 0
	for _, e := range es {
		if e.Event == event {
			n++
		}
	}
	return n
}

func TestBlockedWorkerGetsPrerequisite(t *testing.T) {
	repo, cfg := setup(t, "block")
	r := assetRun(t, repo, cfg)
	if n := countEvents(t, r, "blocked"); n != 1 {
		t.Fatalf("blocked events = %d, want 1", n)
	}
	if n := countEvents(t, r, "rejected"); n != 0 {
		t.Fatalf("a block was counted as a rejection (%d)", n)
	}
	if strings.Contains(readFile(r.P.DeadEnds()), "- m") {
		t.Fatalf("a block was recorded as a dead end:\n%s", readFile(r.P.DeadEnds()))
	}
	// The planner after the block was told the need and given the paused spec.
	p := readFile(r.P.PlannerPrompt(2))
	for _, want := range []string{"PAUSED by its worker", "the greeter tool as an asset", r.P.Spec(1)} {
		if !strings.Contains(p, want) {
			t.Errorf("planner prompt lacks %q", want)
		}
	}
	// m1 blocked, m2 built the asset, m3 did the work, m4 confirmed done.
	if m, _ := r.manifest(); len(m.Assets) != 1 {
		t.Fatalf("assets: %+v", m.Assets)
	}
	if _, err := gitx.Git(r.S.Workdir, "cat-file", "-e", "HEAD:hello.txt"); err != nil {
		t.Fatal("hello.txt not committed")
	}
	if _, err := gitx.Git(r.S.Workdir, "cat-file", "-e", "HEAD:partial-before-block.txt"); err == nil {
		t.Fatal("the blocked attempt's changes were committed")
	}
	if !nonEmpty(r.P.Blocked(1, 1)) {
		t.Fatal("blocked report not kept")
	}
}

func TestRepeatedBlocksEscalate(t *testing.T) {
	repo, cfg := setup(t, "alwaysblock")
	r, err := Init(InitOptions{Dir: repo, Goal: "x", ConfigPath: cfg, AutoConfirm: true})
	must(t, err)
	t.Cleanup(func() { assets.MakeWritable(r.P.AssetsRoot()) })
	r.Log = t.Logf
	ctx := context.Background()
	must(t, r.Step(ctx))
	var st *Stopped
	if err := r.Loop(ctx, ctx, 20, time.Time{}); !errors.As(err, &st) || st.Phase != PhaseEscalated {
		t.Fatalf("want escalation, got %v", err)
	}
	if !strings.Contains(r.S.EscalationReason, "blocked 3 times in a row") {
		t.Fatalf("reason: %s", r.S.EscalationReason)
	}
	// The accepted asset milestone in between reset the count: 4 blocks total.
	if n := countEvents(t, r, "blocked"); n != 4 {
		t.Fatalf("blocked events = %d, want 4", n)
	}
}

func TestPlannerEscalates(t *testing.T) {
	r := newRun(t, "plannerescalate", true)
	ctx := context.Background()
	must(t, r.Step(ctx))
	var st *Stopped
	if err := r.Loop(ctx, ctx, 5, time.Time{}); !errors.As(err, &st) || st.Phase != PhaseEscalated {
		t.Fatalf("want escalation, got %v", err)
	}
	if !strings.Contains(r.S.EscalationReason, "Approval needed to download") {
		t.Fatalf("reason: %s", r.S.EscalationReason)
	}
	// Resuming re-plans the same milestone number with the human's note.
	must(t, r.Resume("", "approved"))
	if r.S.Phase != PhasePlan || r.S.Milestone != 1 || !strings.Contains(r.S.Notice, "approved") {
		t.Fatalf("resume: phase=%s m=%d notice=%q", r.S.Phase, r.S.Milestone, r.S.Notice)
	}
}

func TestWorkerPromptHasDeadline(t *testing.T) {
	r := newRun(t, "happy", true)
	ctx := context.Background()
	must(t, r.Step(ctx))
	must(t, r.Step(ctx)) // plan
	must(t, r.Step(ctx)) // work
	p := readFile(r.P.Prompt(1, 1, "worker"))
	if !strings.Contains(p, "You will be STOPPED at ") || strings.Contains(p, "STOPPED at  (") {
		t.Fatalf("worker prompt lacks a deadline:\n%s", p)
	}
	// A worker that judges the spec misaimed must block, not redesign.
	if !strings.Contains(p, "aimed at the wrong target") || !strings.Contains(p, "NOT a licence to redesign") {
		t.Fatalf("worker prompt lacks the wrong-premise block case:\n%s", p)
	}
}

func TestOversizedSpecBouncedToPlanner(t *testing.T) {
	r := newRun(t, "bigspec", true)
	ctx := context.Background()
	must(t, r.Step(ctx))
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
	if p := readFile(retryPrompt(r.P.PlannerPrompt(1))); !strings.Contains(p, "## Deliverable lists 4 items; the limit is 3") {
		t.Fatalf("planner retry lacks the deliverable feedback:\n%s", p)
	}
}

func TestOutOfTimeRejectionReplans(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	repo, _ := setup(t, "toobig")
	script, _ := filepath.Abs("testdata/fake-harness.sh")
	cfg := filepath.Join(t.TempDir(), "cfg.yaml")
	must(t, os.WriteFile(cfg, []byte(`harness:
  command: ["bash", "`+script+`"]
  env: {FAKE_MODE: toobig}
limits: {check_timeout: 10s, kill_grace: 10s}
roles:
  worker: {max_time: 2s}
`), 0o644))
	r, err := Init(InitOptions{Dir: repo, Goal: "x", ConfigPath: cfg, AutoConfirm: true})
	must(t, err)
	r.Log = t.Logf
	ctx := context.Background()
	for _, want := range []Phase{PhaseAssess, PhasePlan, PhaseWork, PhaseCheck, PhaseReview} {
		if r.S.Phase != want {
			t.Fatalf("phase = %s, want %s", r.S.Phase, want)
		}
		must(t, r.Step(ctx))
	}
	if !r.S.WorkerOutOfTime && r.S.Phase != PhasePlan {
		t.Fatal("worker not recorded as out of time")
	}
	// One rejection would normally be retried (max_rejections 2); a worker
	// that used its whole budget sends the milestone back to the planner.
	if r.S.Phase != PhasePlan || r.S.Attempt != 1 {
		t.Fatalf("want re-plan after an out-of-time rejection, got phase=%s attempt=%d", r.S.Phase, r.S.Attempt)
	}
	if !strings.Contains(r.S.Notice, "TOO BIG") || !strings.Contains(r.S.Notice, "asset milestone") {
		t.Fatalf("notice: %s", r.S.Notice)
	}
	if !strings.Contains(r.history(5)[len(r.history(5))-1], "too big to retry") {
		t.Fatalf("history: %v", r.history(5))
	}
}

func TestRoadmap(t *testing.T) {
	r := newRun(t, "badroadmap", true)
	ctx := context.Background()
	must(t, r.Step(ctx))
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase=%s reason=%s", r.S.Phase, r.S.EscalationReason)
	}
	// The first roadmap lacked a reason and was sent back.
	if p := readFile(retryPrompt(r.P.PlannerPrompt(1))); !strings.Contains(p, "ROADMAP.md must contain a line `Revised because") {
		t.Fatal("planner was not told its roadmap lacked a reason")
	}
	// The retry repaired the first try's files rather than starting over.
	if _, err := os.Stat(filepath.Join(r.P.OutDir(1, 0, "planner"), "KEPT")); err != nil {
		t.Fatal("retry did not keep the first try's spec")
	}
	// Every role is told when it will be stopped.
	if p := readFile(r.P.PlannerPrompt(1)); !strings.Contains(p, "You will be STOPPED at") || !strings.Contains(p, "you do not investigate") {
		t.Fatal("planner prompt lacks its deadline / no-investigation rule")
	}
	// The kept roadmap is the latest valid one, shown in status as advisory.
	if rm := readFile(r.P.Roadmap()); !strings.Contains(rm, "Revised because: fake planner m1") {
		t.Fatalf("roadmap: %q", rm)
	}
	if st := r.Status().Text(); !strings.Contains(st, "roadmap (advisory):") {
		t.Fatalf("status lacks roadmap:\n%s", st)
	}
	// The next planner got the previous roadmap; workers never see it.
	if !strings.Contains(readFile(r.P.PlannerPrompt(2)), r.P.Roadmap()) {
		t.Fatal("second planner not pointed at the previous roadmap")
	}
	if w := readFile(r.P.Prompt(1, 1, "worker")); strings.Contains(w, "ROADMAP") || strings.Contains(w, r.P.Roadmap()) {
		t.Fatal("worker prompt exposes the roadmap")
	}
}
