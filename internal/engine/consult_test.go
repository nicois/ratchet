package engine

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nicois/ratchet/internal/config"
)

func TestConsultBriefing(t *testing.T) {
	r := newRun(t, "rejectblocker", true)
	every(r, 0)
	ctx := context.Background()
	must(t, r.Step(ctx))
	_ = r.Loop(ctx, ctx, 5, time.Time{})
	r.Cfg.Harness.InteractiveCommand = []string{"agent", config.ExtraArgsMarker, "@{{.PromptFile}}"}
	c, err := r.PrepareConsult()
	must(t, err)
	p := readFile(c.PromptFile)
	for _, want := range []string{"has STOPPED", "concern C1 at risk blocker", "starts a new planning round", "Milestone 001 spec:", "Attempt 1 review:", "now: blocker"} {
		if !strings.Contains(p, want) {
			t.Errorf("briefing lacks %q:\n%s", want, p)
		}
	}
	// With no sandbox the default consult tools lose the shell.
	if !slices.Contains(c.Argv, "--tools=read,grep,glob") || !strings.HasSuffix(c.Argv[len(c.Argv)-1], "-prompt.md") {
		t.Fatalf("argv %q", c.Argv)
	}
}
