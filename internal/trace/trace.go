// Package trace reads an agent's session transcript after it ran and
// estimates whether it was stuck in a loop or deliberating at length
// without acting. Ratchet uses the verdict to choose between retrying the
// same spec (a loop is often a one-off) and re-planning it smaller.
//
// Transcripts are JSON lines, one record per message, with a timestamp and a
// message {role, content[]}; content items are thinking, text and tool calls
// ("toolCall" with arguments, as omp writes, or "tool_use" with input). Other
// records are ignored, and a directory with no such transcript yields nil.
//
// Note that a record is written when a message ends: a model thinking for
// twenty minutes leaves no trace until it stops. Live, that is a silence;
// afterwards, the silence and the size of what ended it are both visible.
package trace

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Verdicts.
const (
	Loop         = "loop"         // repeating itself: a retry may well succeed
	Deliberation = "deliberation" // long silent reasoning: the task is too big to hold at once
)

// Thresholds. A literal loop repeats long word sequences; ordinary reasoning
// about the same addresses and files still repeats under 5% of its 8-word
// sequences (measured on real worker transcripts, successful and not).
const (
	ngram            = 8
	minLoopWords     = 300
	loopRepeat       = 0.30 // repeated 8-grams in the second half of a block
	loopCalls        = 4    // identical tool calls in a row
	longSilence      = 5 * time.Minute
	deliberateShare  = 1.0 / 3 // of the attempt spent in long silences
	maxTranscriptRec = 64 << 20
)

// Summary describes one agent session.
type Summary struct {
	Turns, ToolCalls, Compactions int
	Duration                      time.Duration
	// LongestSilence is the longest stretch with no record (including the
	// tail, if the session was stopped mid-message); SilentTime sums the
	// stretches of at least five minutes.
	LongestSilence, SilentTime time.Duration
	// LongestThink is the largest single reasoning block, in characters, and
	// whether a tool call followed it in the same message.
	LongestThink       int
	LongestThinkActed  bool
	MaxRepeat          float64 // highest repeated-8-gram share in any long block
	RepeatedCalls      int     // most identical tool calls in a row
	RepeatedCallSample string
	Verdict            string // Loop, Deliberation or ""
}

type record struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	Message   *struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type item struct {
	Type      string          `json:"type"`
	Thinking  string          `json:"thinking"`
	Text      string          `json:"text"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Input     json.RawMessage `json:"input"`
}

// Analyze reads every *.jsonl transcript under dir. start and end bound the
// session (end catches a silence at the tail); either may be zero.
func Analyze(dir string, start, end time.Time) *Summary {
	var files []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".jsonl") {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	s := &Summary{}
	var times []time.Time
	lastCall, run := "", 0
	seen := false
	for _, f := range files {
		fh, err := os.Open(f)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		sc.Buffer(make([]byte, 1<<20), maxTranscriptRec)
		for sc.Scan() {
			var rec record
			if json.Unmarshal(sc.Bytes(), &rec) != nil {
				continue
			}
			if !rec.Timestamp.IsZero() {
				times = append(times, rec.Timestamp)
			}
			if rec.Type == "compaction" {
				s.Compactions++
			}
			if rec.Message == nil || rec.Message.Role != "assistant" {
				continue
			}
			var items []item
			if json.Unmarshal(rec.Message.Content, &items) != nil {
				continue
			}
			seen = true
			s.Turns++
			acted := false
			for _, it := range items {
				switch it.Type {
				case "thinking", "text":
					body := it.Thinking + it.Text
					if r := repeatShare(body); r > s.MaxRepeat {
						s.MaxRepeat = r
					}
				case "toolCall", "tool_use":
					acted = true
					s.ToolCalls++
					args := it.Arguments
					if len(args) == 0 {
						args = it.Input
					}
					key := it.Name + " " + canonical(args)
					if key == lastCall {
						run++
					} else {
						lastCall, run = key, 1
					}
					if run > s.RepeatedCalls {
						s.RepeatedCalls, s.RepeatedCallSample = run, truncate(key, 160)
					}
				}
			}
			for _, it := range items {
				if it.Type == "thinking" && len(it.Thinking) > s.LongestThink {
					s.LongestThink, s.LongestThinkActed = len(it.Thinking), acted
				}
			}
		}
		fh.Close()
	}
	if !seen {
		return nil
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	if start.IsZero() && len(times) > 0 {
		start = times[0]
	}
	if end.IsZero() && len(times) > 0 {
		end = times[len(times)-1]
	}
	s.Duration = end.Sub(start)
	prev := start
	for _, t := range append(times, end) {
		if t.Before(prev) {
			continue
		}
		gap := t.Sub(prev)
		if gap > s.LongestSilence {
			s.LongestSilence = gap
		}
		if gap >= longSilence {
			s.SilentTime += gap
		}
		prev = t
	}
	switch {
	case s.MaxRepeat >= loopRepeat || s.RepeatedCalls >= loopCalls:
		s.Verdict = Loop
	case s.Duration > 0 && float64(s.SilentTime) >= deliberateShare*float64(s.Duration):
		s.Verdict = Deliberation
	}
	return s
}

// Evidence is a one-paragraph account for prompts and the ledger.
func (s *Summary) Evidence() string {
	acted := "with no tool call after it"
	if s.LongestThinkActed {
		acted = "followed by a tool call"
	}
	e := fmt.Sprintf("%d turns, %d tool calls, %d compaction(s) in %s; %s of it in silences of 5 minutes or more (longest %s); largest single reasoning block %d characters, %s; at most %.0f%% of a long block's 8-word sequences repeated; at most %d identical tool calls in a row",
		s.Turns, s.ToolCalls, s.Compactions, round(s.Duration), round(s.SilentTime), round(s.LongestSilence), s.LongestThink, acted, 100*s.MaxRepeat, s.RepeatedCalls)
	switch s.Verdict {
	case Loop:
		if s.RepeatedCalls >= loopCalls {
			e += fmt.Sprintf(" (repeated call: %s)", s.RepeatedCallSample)
		}
		e = "it looks LOOPED: " + e
	case Deliberation:
		e = "it was DELIBERATING, not looping (it reasoned at length without acting): " + e
	}
	return e
}

// Markdown renders the summary for the attempt directory.
func (s *Summary) Markdown() string {
	v := s.Verdict
	if v == "" {
		v = "neither looped nor mostly silent"
	}
	return fmt.Sprintf("# Session trace (computed by ratchet)\n\nVerdict: %s\n\n- turns: %d, tool calls: %d, compactions: %d\n- duration: %s\n- silent stretches >= 5m: %s in total; longest %s\n- largest reasoning block: %d characters (followed by a tool call: %v)\n- highest repeated 8-gram share in a long block: %.0f%% (a loop is >= %.0f%%; ordinary reasoning stays under 5%%)\n- most identical tool calls in a row: %d%s\n",
		v, s.Turns, s.ToolCalls, s.Compactions, round(s.Duration), round(s.SilentTime), round(s.LongestSilence), s.LongestThink, s.LongestThinkActed, 100*s.MaxRepeat, 100*loopRepeat, s.RepeatedCalls, sample(s))
}

func sample(s *Summary) string {
	if s.RepeatedCalls < 2 {
		return ""
	}
	return " (`" + s.RepeatedCallSample + "`)"
}

var wordRE = regexp.MustCompile(`\S+`)

// repeatShare is the share of 8-word sequences in the second half of a
// block that already appeared earlier in it. Loops develop: the second half
// is where they show, and the first half's novelty does not dilute them.
func repeatShare(text string) float64 {
	w := wordRE.FindAllString(strings.ToLower(text), -1)
	if len(w) < minLoopWords {
		return 0
	}
	seen := map[string]bool{}
	half := len(w) / 2
	rep, tot := 0, 0
	for i := 0; i+ngram <= len(w); i++ {
		g := strings.Join(w[i:i+ngram], " ")
		if i >= half {
			tot++
			if seen[g] {
				rep++
			}
		}
		seen[g] = true
	}
	if tot == 0 {
		return 0
	}
	return float64(rep) / float64(tot)
}

// canonical normalises tool arguments (a JSON object or a JSON string
// holding one) so identical calls compare equal.
func canonical(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	if s, ok := v.(string); ok {
		var inner any
		if json.Unmarshal([]byte(s), &inner) == nil {
			v = inner
		}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func round(d time.Duration) string { return d.Round(time.Second).String() }

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
