package engine

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nicois/ratchet/internal/config"
)

// refineRun is an assessed run whose goal has two open questions.
func refineRun(t *testing.T) *Run {
	t.Helper()
	r := newRun(t, "happy", false)
	must(t, r.Step(context.Background())) // assess
	g := readFile(r.P.Goal()) + "\n- Overwrite an existing hello.txt? Default: yes.\n- Trailing newline? Default: no.\n"
	g = strings.Replace(g, "- none\n", "", 1)
	must(t, os.WriteFile(r.P.Goal(), []byte(g), 0o644))
	r.Cfg.Harness.InteractiveCommand = []string{"agent", config.ExtraArgsMarker, "@{{.PromptFile}}"}
	return r
}

func TestRefineBriefing(t *testing.T) {
	r := refineRun(t)
	f, err := r.PrepareRefine()
	must(t, err)
	p := readFile(f.PromptFile)
	for _, want := range []string{"1. Overwrite an existing hello.txt? Default: yes.", "2. Trailing newline?", "ONE question at a time", f.Draft} {
		if !strings.Contains(p, want) {
			t.Errorf("briefing lacks %q:\n%s", want, p)
		}
	}
	if readFile(f.Draft) != readFile(r.P.Goal()) {
		t.Fatal("draft is not a copy of the goal")
	}
	if !slices.Contains(f.Argv, "--tools=read,grep,glob,write,edit") {
		t.Fatalf("argv %q", f.Argv)
	}
	// Untouched draft: nothing to apply.
	res, err := f.Finish()
	must(t, err)
	if res.Changed || len(res.After) != 2 {
		t.Fatalf("%+v", res)
	}
}

func TestRefineAppliesAValidDraft(t *testing.T) {
	r := refineRun(t)
	f, err := r.PrepareRefine()
	must(t, err)
	before := readFile(r.P.Goal())
	g := strings.Replace(before, "- Overwrite an existing hello.txt? Default: yes.\n", "", 1)
	g = strings.Replace(g, "## Definition of done\n", "## Definition of done\n- an existing hello.txt is overwritten\n", 1)
	must(t, os.WriteFile(f.Draft, []byte(g), 0o644))
	res, err := f.Finish()
	must(t, err)
	if !res.Changed || len(res.Before) != 2 || len(res.After) != 1 || res.GoalReworded {
		t.Fatalf("%+v", res)
	}
	if readFile(r.P.Goal()) != g || readFile(res.Backup) != before {
		t.Fatal("goal not replaced, or previous version not kept")
	}
	if !ledgerHas(t, r, "refined", "2 open question(s) before, 1 after") {
		t.Fatal("refinement not in the ledger")
	}
	must(t, r.Confirm())
}

func TestRefineRejectsABadDraft(t *testing.T) {
	r := refineRun(t)
	f, err := r.PrepareRefine()
	must(t, err)
	before := readFile(r.P.Goal())
	must(t, os.WriteFile(f.Draft, []byte("# t\n\n## Goal\nx\n"), 0o644))
	if _, err := f.Finish(); err == nil || !strings.Contains(err.Error(), "not a usable goal") {
		t.Fatalf("want a validation error, got %v", err)
	}
	if readFile(r.P.Goal()) != before {
		t.Fatal("an invalid draft replaced the goal")
	}
}

func TestRefineKeepsHandEdits(t *testing.T) {
	r := refineRun(t)
	f, err := r.PrepareRefine()
	must(t, err)
	must(t, os.WriteFile(f.Draft, []byte(readFile(f.Draft)+"\n"), 0o644))
	hand := readFile(r.P.Goal()) + "\n<!-- edited by hand -->\n"
	must(t, os.WriteFile(r.P.Goal(), []byte(hand), 0o644))
	if _, err := f.Finish(); err == nil || !strings.Contains(err.Error(), "changed during the session") {
		t.Fatalf("want a conflict, got %v", err)
	}
	if readFile(r.P.Goal()) != hand {
		t.Fatal("hand edits were overwritten")
	}
}

func TestRefineOnlyBeforeConfirm(t *testing.T) {
	r := refineRun(t)
	must(t, r.Confirm())
	if _, err := r.PrepareRefine(); err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("want a refusal, got %v", err)
	}
}
