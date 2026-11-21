package trace

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

type msg struct {
	at      time.Duration
	think   string
	calls   []string // tool call commands
	ccStyle bool     // Claude Code shape: tool_use with input
}

func write(t *testing.T, ms []msg) string {
	t.Helper()
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fmt.Fprintf(f, `{"type":"session","timestamp":%q}`+"\n", t0.Format(time.RFC3339Nano))
	for _, m := range ms {
		content := []map[string]any{{"type": "thinking", "thinking": m.think}}
		for _, c := range m.calls {
			if m.ccStyle {
				content = append(content, map[string]any{"type": "tool_use", "name": "Bash", "input": map[string]string{"command": c}})
			} else {
				content = append(content, map[string]any{"type": "toolCall", "name": "bash", "arguments": map[string]string{"command": c}})
			}
		}
		b, _ := json.Marshal(map[string]any{"type": "message", "timestamp": t0.Add(m.at), "message": map[string]any{"role": "assistant", "content": content}})
		f.Write(append(b, '\n'))
	}
	return dir
}

func prose(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "step %d reads offset 0x%x and compares it with entry %d of the table. ", i, 0x1000+i*4, i*7)
	}
	return b.String()
}

func TestOrdinaryWorkIsNeither(t *testing.T) {
	s := Analyze(write(t, []msg{{at: time.Minute, think: prose(80), calls: []string{"ls"}}, {at: 3 * time.Minute, think: prose(60), calls: []string{"cat a"}}}), t0, t0.Add(4*time.Minute))
	if s == nil || s.Verdict != "" || s.MaxRepeat > 0.05 || s.ToolCalls != 2 {
		t.Fatalf("%+v", s)
	}
}

func TestRepetitionIsALoop(t *testing.T) {
	loop := prose(40) + strings.Repeat("wait, let me check the window boundary again before writing the file. ", 120)
	s := Analyze(write(t, []msg{{at: time.Minute, think: loop}}), t0, t0.Add(2*time.Minute))
	if s.Verdict != Loop || s.MaxRepeat < 0.9 {
		t.Fatalf("%+v", s)
	}
	if !strings.HasPrefix(s.Evidence(), "it looks LOOPED") {
		t.Fatal(s.Evidence())
	}
}

func TestRepeatedCallsAreALoop(t *testing.T) {
	ms := []msg{{at: time.Minute, think: "start", calls: []string{"ls"}}}
	for i := 0; i < 5; i++ {
		ms = append(ms, msg{at: time.Duration(2+i) * time.Minute, think: "again", calls: []string{"cat spec.md"}, ccStyle: true})
	}
	s := Analyze(write(t, ms), t0, t0.Add(8*time.Minute))
	if s.Verdict != Loop || s.RepeatedCalls != 5 || !strings.Contains(s.RepeatedCallSample, "cat spec.md") {
		t.Fatalf("%+v", s)
	}
}

// m015's shape: progress, then long silences ending in huge reasoning
// blocks, then a stop mid-message (the silent tail counts).
func TestLongSilentReasoningIsDeliberation(t *testing.T) {
	s := Analyze(write(t, []msg{
		{at: time.Minute, think: prose(20), calls: []string{"ls"}},
		{at: 6 * time.Minute, think: prose(30), calls: []string{"cat a"}},
		{at: 27 * time.Minute, think: prose(900), calls: []string{"objdump"}},
		{at: 43 * time.Minute, think: prose(1300)},
	}), t0, t0.Add(60*time.Minute))
	if s.Verdict != Deliberation || s.LongestSilence != 21*time.Minute || s.LongestThinkActed {
		t.Fatalf("%+v", s)
	}
	if s.SilentTime != 21*time.Minute+16*time.Minute+17*time.Minute+5*time.Minute {
		t.Fatalf("silent %s", s.SilentTime)
	}
	if !strings.Contains(s.Evidence(), "DELIBERATING, not looping") || !strings.Contains(s.Markdown(), "Verdict: deliberation") {
		t.Fatal(s.Evidence())
	}
}

func TestNoTranscript(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "fake-session.txt"), []byte("worker\n"), 0o644)
	if s := Analyze(dir, t0, t0.Add(time.Minute)); s != nil {
		t.Fatalf("%+v", s)
	}
}
