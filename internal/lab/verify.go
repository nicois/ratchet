package lab

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// QuestionStatus is how far one of an inquiry milestone's questions got.
type QuestionStatus struct {
	ID string // Q1, Q2, ...
	// Settled lists the hypotheses tagged with this question that reached
	// a confirmed or falsified verdict, as "H3 confirmed: <statement>".
	Settled []string
	// Open lists tagged hypotheses not concluded or inconclusive.
	Open []string
}

// Questions reports the status of questions Q1..Qn of a milestone, from
// the notebook alone.
func Questions(es []Entry, milestone, n int) []QuestionStatus {
	concl := map[string]Entry{}
	for _, e := range es {
		if e.Type == "conclusion" {
			concl[e.Hypothesis] = e
		}
	}
	out := make([]QuestionStatus, n)
	for i := range out {
		out[i].ID = fmt.Sprintf("Q%d", i+1)
	}
	for _, e := range es {
		if e.Type != "hypothesis" || e.Milestone != milestone || e.Question == "" {
			continue
		}
		var q int
		if _, err := fmt.Sscanf(e.Question, "Q%d", &q); err != nil || q < 1 || q > n {
			continue
		}
		c, done := concl[e.ID]
		switch {
		case done && (c.Verdict == Confirmed || c.Verdict == Falsified):
			out[q-1].Settled = append(out[q-1].Settled, fmt.Sprintf("%s %s: %s", e.ID, c.Verdict, e.Statement))
		case done:
			out[q-1].Open = append(out[q-1].Open, fmt.Sprintf("%s inconclusive: %s", e.ID, e.Statement))
		default:
			out[q-1].Open = append(out[q-1].Open, fmt.Sprintf("%s untested: %s", e.ID, e.Statement))
		}
	}
	return out
}

// Verify is an inquiry milestone's acceptance check. It passes when the lab
// is sound and at least one of the milestone's n questions is settled:
//   - the notebook parses, and every conclusion obeys the rules the tools
//     enforce (so a hand-edited notebook fails);
//   - every kept observation output matches its recorded hash;
//   - every instrument is runnable and every anchor passes now;
//   - every observation cited by a confirmed or falsified conclusion of
//     this milestone gives the same output when its instrument is run
//     again.
//
// The report lists every problem and each question's status.
func (l *Lab) Verify(ctx context.Context, milestone, n int, timeout time.Duration) (report string, ok bool) {
	var b strings.Builder
	var problems []string
	fail := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }
	fmt.Fprintf(&b, "Lab verification for milestone %d (%s questions)\n", milestone, fmt.Sprint(n))

	es, err := l.Notebook()
	if err != nil {
		fmt.Fprintf(&b, "FAIL: %v\n", err)
		return b.String(), false
	}

	// The notebook's own rules, re-checked.
	pos := map[string]int{}
	byID := map[string]Entry{}
	concluded := map[string]bool{}
	for i, e := range es {
		switch e.Type {
		case "hypothesis", "observation":
			if _, dup := pos[e.ID]; dup || e.ID == "" {
				fail("notebook line %d: missing or duplicate id %q", i+1, e.ID)
			}
			pos[e.ID], byID[e.ID] = i, e
		case "conclusion":
			hp, ok := pos[e.Hypothesis]
			switch {
			case !ok || byID[e.Hypothesis].Type != "hypothesis":
				fail("notebook line %d: conclusion of unknown hypothesis %s", i+1, e.Hypothesis)
			case concluded[e.Hypothesis]:
				fail("notebook line %d: %s concluded twice", i+1, e.Hypothesis)
			}
			concluded[e.Hypothesis] = true
			for _, o := range e.Observations {
				op, ok := pos[o]
				switch {
				case !ok || byID[o].Type != "observation":
					fail("notebook line %d: %s cites unknown observation %s", i+1, e.Hypothesis, o)
				case op < hp:
					fail("notebook line %d: %s cites %s, observed before the hypothesis", i+1, e.Hypothesis, o)
				case op > i:
					fail("notebook line %d: %s cites %s, observed after the conclusion", i+1, e.Hypothesis, o)
				case byID[o].Anchor == AnchorFail && e.Verdict != Inconclusive:
					fail("notebook line %d: %s rests on %s, made while its instrument's anchor failed", i+1, e.Hypothesis, o)
				}
			}
			if e.Verdict != Inconclusive && len(e.Observations) == 0 {
				fail("notebook line %d: %s is %s without evidence", i+1, e.Hypothesis, e.Verdict)
			}
		default:
			fail("notebook line %d: unknown entry type %q", i+1, e.Type)
		}
	}

	// Kept outputs match their hashes.
	for _, e := range es {
		if e.Type != "observation" || e.OutputFile == "" {
			continue
		}
		kept, err := os.ReadFile(filepath.Join(l.Workdir, e.OutputFile))
		if err != nil {
			fail("%s: its kept output %s is missing", e.ID, e.OutputFile)
			continue
		}
		if e.OutputBytes > MaxStoredOutput {
			continue // truncated: only re-running can check it
		}
		if sum := sha256.Sum256(kept); hex.EncodeToString(sum[:]) != e.OutputSHA256 {
			fail("%s: %s does not match its recorded hash (edited by hand?)", e.ID, e.OutputFile)
		}
	}

	// Instruments run and anchors hold.
	ins, err := l.Instruments()
	if err != nil {
		fail("listing instruments: %v", err)
	}
	anchored := 0
	for _, in := range ins {
		if in.Problem != "" {
			fail("instrument %s cannot be run: %s", in.Name, in.Problem)
			continue
		}
		if !in.HasAnchor {
			continue
		}
		prog, args := filepath.Join(l.instrumentDir(in.Name), anchorFile), []string(nil)
		if in.Go {
			prog, args = "go", []string{"-C", l.dir(), "test", "./" + instrumentsDir + "/" + in.Name}
		}
		stdout, stderr, code, err := l.run(ctx, prog, args, timeout)
		switch {
		case err != nil:
			fail("instrument %s: anchor: %v", in.Name, err)
		case code != 0:
			fail("instrument %s: anchor FAILED (exit %d):\n%s", in.Name, code, indent(tail(string(stdout)+string(stderr), 15)))
		default:
			anchored++
		}
	}
	fmt.Fprintf(&b, "- instruments: %d, anchors passing: %d\n", len(ins), anchored)

	// This milestone's evidence reproduces.
	var reproduced []string
	seen := map[string]bool{}
	for _, e := range es {
		if e.Type != "conclusion" || e.Milestone != milestone || e.Verdict == Inconclusive {
			continue
		}
		for _, id := range e.Observations {
			o, ok := byID[id]
			if !ok || seen[id] {
				continue
			}
			seen[id] = true
			again, err := l.Observe(ctx, o.Instrument, o.Args, timeout, false)
			switch {
			case err != nil:
				fail("re-running %s (instrument %s): %v", id, o.Instrument, err)
			case again.OutputSHA256 != o.OutputSHA256:
				note := ""
				if again.InstrumentSHA256 != o.InstrumentSHA256 {
					note = " (the instrument has changed since)"
				}
				fail("re-running %s (instrument %s) gave different output%s: an observation that does not reproduce cannot settle anything", id, o.Instrument, note)
			default:
				reproduced = append(reproduced, id)
			}
		}
	}
	if len(reproduced) > 0 {
		fmt.Fprintf(&b, "- reproduced: %s\n", strings.Join(reproduced, ", "))
	}

	// Questions.
	for _, e := range es {
		if e.Type == "hypothesis" && e.Milestone == milestone && e.Question != "" {
			var q int
			if _, err := fmt.Sscanf(e.Question, "Q%d", &q); err != nil || q < 1 || q > n {
				fail("%s is tagged %s, but the spec has %d question(s)", e.ID, e.Question, n)
			}
		}
	}
	settled := 0
	for _, q := range Questions(es, milestone, n) {
		if len(q.Settled) > 0 {
			settled++
			fmt.Fprintf(&b, "- %s: SETTLED by %s\n", q.ID, strings.Join(q.Settled, "; "))
		} else {
			state := "OPEN: no hypothesis tagged " + q.ID + " has been confirmed or falsified"
			if len(q.Open) > 0 {
				state += " (" + strings.Join(q.Open, "; ") + ")"
			}
			fmt.Fprintf(&b, "- %s: %s\n", q.ID, state)
		}
	}
	if settled == 0 {
		fail("no question is settled yet: settle at least one (lab_hypothesis with its question id, lab_observe, lab_conclude)")
	}

	for _, p := range problems {
		fmt.Fprintf(&b, "PROBLEM: %s\n", p)
	}
	if len(problems) > 0 {
		fmt.Fprintf(&b, "RESULT: FAIL (%d problem(s))\n", len(problems))
		return b.String(), false
	}
	fmt.Fprintf(&b, "RESULT: PASS (%d of %d question(s) settled)\n", settled, n)
	return b.String(), true
}

func indent(s string) string {
	var b bytes.Buffer
	for _, l := range strings.Split(s, "\n") {
		b.WriteString("    " + l + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}
