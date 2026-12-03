package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nicois/ratchet/internal/config"
	"github.com/nicois/ratchet/internal/lab"
	"github.com/nicois/ratchet/internal/spec"
)

var (
	ratchetBinOnce sync.Once
	ratchetBinPath string
	ratchetBinErr  error
)

// builtRatchet builds the ratchet binary once per test process: inquiry
// checks and lab tools run it, and the test binary is not it.
func builtRatchet(t *testing.T) string {
	t.Helper()
	ratchetBinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "ratchet-bin-")
		if err != nil {
			ratchetBinErr = err
			return
		}
		ratchetBinPath = filepath.Join(dir, "ratchet")
		out, err := exec.Command("go", "build", "-o", ratchetBinPath, "../../cmd/ratchet").CombinedOutput()
		if err != nil {
			ratchetBinErr = err
			t.Logf("%s", out)
		}
	})
	if ratchetBinErr != nil {
		t.Skipf("cannot build ratchet: %v", ratchetBinErr)
	}
	return ratchetBinPath
}

func TestInquiryMilestone(t *testing.T) {
	bin := builtRatchet(t)
	r := newRun(t, "inquiry", true)
	r.Bin = bin
	ctx := t.Context()
	for i := 0; i < 12 && r.S.Phase != PhaseComplete; i++ {
		must(t, r.Step(ctx))
		if i == 1 && r.S.MilestoneKind != spec.KindInquiry {
			t.Fatalf("m1 should be an inquiry, got %q", r.S.MilestoneKind)
		}
	}
	if r.S.Phase != PhaseComplete || r.S.Accepted != 2 {
		t.Fatalf("phase %s, accepted %d, reason %s", r.S.Phase, r.S.Accepted, r.S.EscalationReason)
	}
	read := func(p string) string {
		b, err := os.ReadFile(p)
		must(t, err)
		return string(b)
	}

	// The check was generated, failed before the work and passed after it.
	if before := read(r.P.RedChecks(1)); !strings.Contains(before, "lab verify --milestone 1 --questions 2") || !strings.Contains(before, "red (failed, as it should)") {
		t.Errorf("checks before the work:\n%s", before)
	}
	checks := read(r.P.Checks(1, 1))
	for _, want := range []string{"Q1: SETTLED by H1 confirmed: greet prints hi", "Q2: OPEN", "reproduced: O1", "RESULT: PASS (1 of 2"} {
		if !strings.Contains(checks, want) {
			t.Errorf("checks after the work lack %q:\n%s", want, checks)
		}
	}

	worker := read(r.P.Prompt(1, 1, config.RoleWorker))
	for _, want := range []string{"You are the INVESTIGATOR", "- Q1: Does the greet instrument print hi?", "- Q2: Is the greeting always lower case?", "Change only `lab/`", "the best next hypothesis"} {
		if !strings.Contains(worker, want) {
			t.Errorf("investigator prompt lacks %q", want)
		}
	}
	if !strings.Contains(read(r.P.Prompt(1, 1, config.RoleReviewer)), "## This is an INQUIRY milestone") {
		t.Error("reviewer prompt lacks the inquiry section")
	}

	// The next planner hears what was settled and what is open.
	planner := read(r.P.PlannerPrompt(2))
	for _, want := range []string{"Inquiry m001 (\"Find the greeting\") was accepted. Settled: Q1 (Does the greet instrument print hi?): H1 confirmed: greet prints hi.", "Still open: Q2 (Is the greeting always lower case?)", "`inquiry`: settles 1 to 3 QUESTIONS"} {
		if !strings.Contains(planner, want) {
			t.Errorf("m2 planner prompt lacks %q", want)
		}
	}

	// The lab was committed with the inquiry's notch.
	es, err := (&lab.Lab{Workdir: r.S.Workdir}).Notebook()
	must(t, err)
	if len(es) != 3 || es[0].Question != "Q1" || es[0].Milestone != 1 {
		t.Fatalf("notebook = %+v", es)
	}
	if out, err := exec.Command("git", "-C", r.S.Workdir, "show", "--stat", "--format=%s", "refs/ratchet/"+r.S.ID+"/notch/001").CombinedOutput(); err != nil || !strings.Contains(string(out), "lab/notebook.jsonl") {
		t.Errorf("m1's notch should carry the lab: %s %v", out, err)
	}
}

func TestInquirySpecValidation(t *testing.T) {
	r := newRun(t, "happy", true)
	r.Bin = "/opt/ratchet bin/ratchet"
	text := "# Q\n\n## Kind\ninquiry\n\n## Objective\nknow\n\n## Questions\n1. a?\n2. b?\n\n## Out of scope\n- x\n"
	m, err := r.parseMilestone(text, 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Checks) != 1 || m.Checks[0] != "'/opt/ratchet bin/ratchet' lab verify --milestone 7 --questions 2" || strings.Join(m.AllowedPaths, ",") != "lab" {
		t.Errorf("m = %+v", m)
	}
	r.Cfg.Harness.LabTools = &config.LabTools{}
	if _, err := r.parseMilestone(text, 7); err == nil || !strings.Contains(err.Error(), "lab tools") {
		t.Errorf("inquiry without lab tools: %v", err)
	}
}
