package lab

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVerify(t *testing.T) {
	wd := t.TempDir()
	l := &Lab{Workdir: wd, Milestone: 4, Attempt: 1, Role: "worker"}
	writeInstrument(t, wd, "greet", `echo "hello $1"`, `[ "$(./lab/instruments/greet/run x)" = "hello x" ]`)
	ctx := context.Background()

	report, ok := l.Verify(ctx, 4, 2, time.Minute)
	if ok || !strings.Contains(report, "no question is settled") {
		t.Fatalf("empty lab should fail (red before the work):\n%s", report)
	}

	h, err := l.Hypothesis("Q1", "greet greets", "prints hello world", "prints anything else")
	must(t, err)
	o, err := l.Observe(ctx, "greet", []string{"world"}, time.Minute, true)
	must(t, err)
	_, err = l.Conclude(h.ID, Confirmed, []string{o.ID}, "as predicted")
	must(t, err)
	_, err = l.Hypothesis("Q2", "greet shouts", "prints in capitals", "prints in lower case")
	must(t, err)

	report, ok = l.Verify(ctx, 4, 2, time.Minute)
	if !ok || !strings.Contains(report, "Q1: SETTLED by H1 confirmed") || !strings.Contains(report, "Q2: OPEN") || !strings.Contains(report, "reproduced: O1") || !strings.Contains(report, "1 of 2") {
		t.Fatalf("partly settled inquiry should pass:\n%s", report)
	}
	if qs := Questions(mustNotebook(t, l), 4, 2); len(qs[0].Settled) != 1 || len(qs[1].Open) != 1 {
		t.Errorf("questions = %+v", qs)
	}
	// Another milestone's questions are separate.
	if _, ok := l.Verify(ctx, 5, 1, time.Minute); ok {
		t.Error("milestone 5 has settled nothing")
	}

	// A hand-edited output fails.
	kept := filepath.Join(wd, o.OutputFile)
	must(t, os.WriteFile(kept, []byte("hello there\n"), 0o644))
	if report, ok := l.Verify(ctx, 4, 2, time.Minute); ok || !strings.Contains(report, "does not match its recorded hash") {
		t.Fatalf("edited output:\n%s", report)
	}
	must(t, os.WriteFile(kept, []byte("hello world\n"), 0o644))

	// Evidence that no longer reproduces fails.
	writeInstrument(t, wd, "greet", `echo "hi $1"`, "exit 0")
	if report, ok := l.Verify(ctx, 4, 2, time.Minute); ok || !strings.Contains(report, "gave different output (the instrument has changed since)") {
		t.Fatalf("non-reproducing evidence:\n%s", report)
	}
	writeInstrument(t, wd, "greet", `echo "hello $1"`, "exit 1")
	if report, ok := l.Verify(ctx, 4, 2, time.Minute); ok || !strings.Contains(report, "anchor FAILED") {
		t.Fatalf("failing anchor:\n%s", report)
	}
	writeInstrument(t, wd, "greet", `echo "hello $1"`, "exit 0")

	// A question beyond the spec's count, and a hand-added conclusion.
	_, err = l.Hypothesis("Q3", "extra", "a", "b")
	must(t, err)
	f, err := os.OpenFile(l.notebook(), os.O_APPEND|os.O_WRONLY, 0)
	must(t, err)
	f.WriteString(`{"type":"conclusion","hypothesis":"H2","verdict":"confirmed","observations":["O1"],"reasoning":"x","milestone":4}` + "\n")
	f.Close()
	report, ok = l.Verify(ctx, 4, 2, time.Minute)
	if ok || !strings.Contains(report, "tagged Q3, but the spec has 2") || !strings.Contains(report, "cites O1, observed before the hypothesis") {
		t.Fatalf("rule violations:\n%s", report)
	}
}

func mustNotebook(t *testing.T, l *Lab) []Entry {
	t.Helper()
	es, err := l.Notebook()
	must(t, err)
	return es
}
