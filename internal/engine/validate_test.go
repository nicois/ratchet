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
