package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nicois/ratchet/internal/config"
)

func TestValidateOutput(t *testing.T) {
	r := newRun(t, "happy", false)
	out := filepath.Join(t.TempDir(), "out")
	must(t, os.MkdirAll(out, 0o755))
	write := func(name, text string) {
		t.Helper()
		must(t, os.WriteFile(filepath.Join(out, name), []byte(text), 0o644))
	}

	if _, err := r.ValidateOutput(config.RoleReviewer, out); err == nil {
		t.Fatal("a reviewer with no review.md must be invalid")
	}
	write(outReview, "VERDICT: accept\n\n## Reason\nhello.txt is correct.\n")
	if _, err := r.ValidateOutput(config.RoleReviewer, out); err != nil {
		t.Fatalf("a well-formed review should be valid: %v", err)
	}
	write(outConcerns, "- severe: not a level\n")
	if _, err := r.ValidateOutput(config.RoleReviewer, out); err == nil {
		t.Fatal("a malformed CONCERNS.md must be invalid")
	}

	// A planner's one-off assessment with an input outside the working
	// directory is reported, as ratchet would when the planner stops.
	pout := filepath.Join(t.TempDir(), "pout")
	must(t, os.MkdirAll(pout, 0o755))
	must(t, os.WriteFile(filepath.Join(pout, outState), []byte("# State\n- fact\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(pout, "ASSESSMENTS.md"), []byte("## Assessment: x?\nKind: oneoff\nInputs: /etc/passwd\n```assess\ntrue\n```\n"), 0o644))
	_, err := r.ValidateOutput(config.RolePlanner, pout)
	if err == nil || !strings.Contains(err.Error(), "inside the working directory") {
		t.Fatalf("planner: want the input error, got %v", err)
	}

	write("DECLINED.md", "## What\nall\n## Why\nno\n")
	if note, err := r.ValidateOutput(config.RoleReviewer, out); err != nil || !strings.Contains(note, "decline") {
		t.Fatalf("a decline is reported, not validated: %q %v", note, err)
	}
	if _, err := r.ValidateOutput(config.RoleWorker, out); err == nil {
		t.Fatal("the worker has no output validation")
	}
	if _, err := r.ValidateOutput(config.RoleReviewer, filepath.Join(out, "missing")); err == nil {
		t.Fatal("a missing output directory must be an error")
	}
}

func TestValidateToolWrittenForValidatedRoles(t *testing.T) {
	r := newRun(t, "happy", true)
	must(t, r.Step(t.Context())) // assess
	b, err := os.ReadFile(r.P.ValidateTool())
	if err != nil {
		t.Fatalf("the assessor run should have written the validate tool: %v", err)
	}
	if !strings.Contains(string(b), "ratchet_validate") {
		t.Fatal("tool file content")
	}
	prompt, err := os.ReadFile(r.P.AssessPrompt())
	must(t, err)
	if !strings.Contains(string(prompt), "`ratchet_validate`") {
		t.Fatal("the assessor prompt should tell it to call the tool")
	}
}

func TestLabToolsReachTheirRoles(t *testing.T) {
	r := newRun(t, "happy", true)
	ctx := t.Context()
	for i := 0; i < 8 && r.S.Phase != PhaseComplete; i++ {
		must(t, r.Step(ctx))
	}
	if r.S.Phase != PhaseComplete {
		t.Fatalf("phase = %s", r.S.Phase)
	}
	b, err := os.ReadFile(r.P.LabTool())
	if err != nil || !strings.Contains(string(b), "RATCHET_LAB_TOOLS") {
		t.Fatalf("lab tool file: %v", err)
	}
	read := func(p string) string {
		b, err := os.ReadFile(p)
		must(t, err)
		return string(b)
	}
	worker := read(r.P.Prompt(1, 1, config.RoleWorker))
	for _, want := range []string{"`calc`", "`lab_hypothesis`", "lab/instruments/<name>/", "ALWAYS within your allowed paths"} {
		if !strings.Contains(worker, want) {
			t.Errorf("worker prompt lacks %q", want)
		}
	}
	reviewer := read(r.P.Prompt(1, 1, config.RoleReviewer))
	if !strings.Contains(reviewer, "## The lab") || !strings.Contains(reviewer, "`lab_observe`") {
		t.Error("reviewer prompt lacks the lab section")
	}
	planner := read(r.P.PlannerPrompt(1))
	if !strings.Contains(planner, "`calc`") || !strings.Contains(planner, "concluded lab hypothesis (cite it as H<n>)") || strings.Contains(planner, "lab_hypothesis") {
		t.Error("planner prompt: wants calc and H<n> citations, and no recording tools")
	}
}

func TestLabToolsDisabled(t *testing.T) {
	r := newRun(t, "happy", true)
	r.Cfg.Harness.LabTools = &config.LabTools{}
	ctx := t.Context()
	for i := 0; i < 8 && r.S.Phase != PhaseComplete; i++ {
		must(t, r.Step(ctx))
	}
	if b, err := os.ReadFile(r.P.Prompt(1, 1, config.RoleWorker)); err != nil || strings.Contains(string(b), "calc") {
		t.Errorf("disabled lab tools still in the worker prompt (%v)", err)
	}
	if _, err := os.Stat(r.P.LabTool()); err == nil {
		t.Error("lab tool file written although disabled")
	}
}

func TestLabConventionReachesPrompts(t *testing.T) {
	r := newRun(t, "happy", false)
	ctx := t.Context()
	must(t, r.Step(ctx)) // assess
	assessor, err := os.ReadFile(r.P.AssessPrompt())
	must(t, err)
	if !strings.Contains(string(assessor), "## Lab\nLanguage:") || !strings.Contains(string(assessor), "otherwise go.") {
		t.Error("assessor prompt should ask for a ## Lab section, proposing go by default")
	}
	goal, err := os.ReadFile(r.P.Goal())
	must(t, err)
	if err := validateGoal(string(goal) + "\n## Lab\nno language here\n"); err == nil || !strings.Contains(err.Error(), "Language:") {
		t.Errorf("a ## Lab without Language: should be invalid, got %v", err)
	}
	must(t, os.WriteFile(r.P.Goal(), append(goal, []byte("\n## Lab\nLanguage: Go\nThe files themselves; stdlib parsing.\n")...), 0o644))
	must(t, r.Confirm())
	for i := 0; i < 8 && r.S.Phase != PhaseComplete; i++ {
		must(t, r.Step(ctx))
	}
	worker, err := os.ReadFile(r.P.Prompt(1, 1, config.RoleWorker))
	must(t, err)
	for _, want := range []string{"Write it in go, the lab's agreed language (GOAL.md ## Lab: The files themselves; stdlib parsing.)", "`main.go` (package main)", "`*_test.go`: its anchor", `import "lab/lib"`} {
		if !strings.Contains(string(worker), want) {
			t.Errorf("worker prompt lacks %q", want)
		}
	}
	if strings.Contains(string(worker), "- `run`: an executable") {
		t.Error("a Go lab's worker should not be told to write a run script")
	}
	reviewer, err := os.ReadFile(r.P.Prompt(1, 1, config.RoleReviewer))
	must(t, err)
	if !strings.Contains(string(reviewer), "agreed language, go") {
		t.Error("reviewer prompt should name the lab language")
	}
}
