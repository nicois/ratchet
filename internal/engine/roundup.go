package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nicois/ratchet/internal/gitx"
	"github.com/nicois/ratchet/internal/spec"
)

func (p Paths) RoundUp() string { return filepath.Join(p.Dir, "ROUNDUP.md") }

// roundUp records, for a human, what the run was for and how it ended: on
// completion how the implementation meets the goal (with the goal checks
// just run), on an escalation why it stopped and what a human can do. It is
// written to ROUNDUP.md and, in a git run, committed as an empty commit on
// the notch, so the branch history itself says what the branch is for and
// where it stands. It is not committed while an unaccepted candidate is on
// HEAD: that would put unreviewed work in the branch's history.
//
// Failures are logged, never returned: a round-up must not mask the
// completion or escalation it describes.
func (r *Run) roundUp(goalChecks []CheckResult) {
	if r.S.GoalHash == "" {
		return // no confirmed goal yet: nothing to round up
	}
	if err := os.WriteFile(r.P.RoundUp(), []byte(r.roundUpMessage(goalChecks)), 0o644); err != nil {
		r.logf("round-up not written: %v", err)
		return
	}
	if !r.S.Git || r.S.Notch == "" {
		return
	}
	if head, err := gitx.Head(r.S.Workdir); err != nil || head != r.S.Notch {
		r.logf("round-up not committed (work in flight on HEAD); it is in %s", r.P.RoundUp())
		return
	}
	sha, err := gitx.CommitEmptyOnto(r.S.Workdir, r.S.Notch, r.P.RoundUp())
	if err != nil {
		r.logf("round-up not committed: %v; it is in %s", err, r.P.RoundUp())
		return
	}
	r.S.Notch = sha
}

const roundUpWidth = 72

func (r *Run) roundUpMessage(goalChecks []CheckResult) string {
	goal := readFile(r.P.Goal())
	complete := r.S.Phase == PhaseComplete
	var b strings.Builder
	section := func(title, body string) {
		if strings.TrimSpace(body) == "" {
			return
		}
		fmt.Fprintf(&b, "%s\n%s\n%s\n\n", title, strings.Repeat("-", len([]rune(title))), strings.TrimRight(body, "\n"))
	}

	if complete {
		fmt.Fprintf(&b, "ratchet: goal met: %s\n\n", goalTitle(goal))
		b.WriteString(wrap(fmt.Sprintf("The planner declared the definition of done met after %d accepted milestone(s), and ratchet re-ran the goal's %d check(s): all passed. The checks are what ratchet can verify; judge the planner's account below against the definition of done, then merge or discard the branch.",
			r.S.Accepted, len(goalChecks)), roundUpWidth) + "\n\n")
	} else {
		fmt.Fprintf(&b, "ratchet: handed back to a human: %s\n\n", goalTitle(goal))
		b.WriteString(wrap(fmt.Sprintf("The run stopped after %d accepted milestone(s) and needs a human before it continues. The branch holds only accepted work.",
			r.S.Accepted), roundUpWidth) + "\n\n")
	}

	section("Goal", indent(spec.Section(goal, "goal")))
	section("Definition of done", indent(withoutChecks(spec.Section(goal, "definition of done"))))
	if qs := r.OpenQuestions(); len(qs) > 0 {
		var ls []string
		for _, q := range qs {
			ls = append(ls, "- "+q)
		}
		section("Open questions (unanswered when the goal was confirmed: the run followed their stated defaults)", indent(strings.Join(ls, "\n")))
	}

	if complete {
		section("How the goal is met (the planner's account, DONE.md)", indent(readFile(r.P.Done())))
		section("Goal checks (re-run by ratchet; exit codes decide)", checkLines(goalChecks))
	} else {
		why := wrap(r.S.EscalationReason, roundUpWidth)
		if r.inFlight() {
			why += "\n\n" + wrap(fmt.Sprintf("Milestone m%03d %q was in flight (attempt %d, phase %s); its work is not on this branch.",
				r.S.Milestone, r.S.MilestoneTitle, r.S.Attempt, r.S.ResumePhase), roundUpWidth)
		}
		section("Why it stopped", indent(why))
		section("Where things stand (the planner's STATE.md)", indent(readFile(r.P.StateDoc())))
		section("To continue", indent(strings.Join([]string{
			"ratchet consult                  diagnose with an agent (read-only)",
			fmt.Sprintf("ratchet resume [--note \"...\"]   continue (in phase %s)", r.DefaultResumePhase()),
			"ratchet abort                    give up on the run",
		}, "\n")))
	}

	if cs := r.openConcerns(); len(cs) > 0 {
		section("Open concerns (raised by agents, never closed: weigh them)", indent(strings.Join(concernLines(cs), "\n")))
	}
	section("Milestones", indent(strings.Join(r.milestoneSummary(), "\n")))
	review := r.reviewCommands()
	review = append(review, "run state: "+r.P.Dir+" (GOAL.md, DONE.md, STATE.md, ledger.jsonl, milestones/)")
	section("Review", indent(strings.Join(review, "\n")))

	outcome := "complete"
	if !complete {
		outcome = "escalated"
	}
	fmt.Fprintf(&b, "Ratchet-Run: %s\nRatchet-Outcome: %s\n", r.S.ID, outcome)
	return b.String()
}

// inFlight reports whether an escalation interrupted a planned milestone.
func (r *Run) inFlight() bool {
	switch r.S.ResumePhase {
	case PhaseWork, PhaseCheck, PhaseReview:
		return r.S.MilestoneTitle != ""
	}
	return false
}

// goalTitle is GOAL.md's "# " heading, else the start of its goal.
func goalTitle(goal string) string {
	for _, l := range strings.Split(goal, "\n") {
		if strings.HasPrefix(l, "# ") {
			return truncate(strings.TrimSpace(l[2:]), 60)
		}
	}
	return truncate(oneLine(spec.Section(goal, "goal")), 60)
}

// withoutChecks drops ```checks blocks (the round-up lists them with results).
func withoutChecks(text string) string {
	var out []string
	in := false
	for _, l := range strings.Split(text, "\n") {
		t := strings.TrimSpace(l)
		switch {
		case !in && t == "```checks":
			in = true
		case in && strings.HasPrefix(t, "```"):
			in = false
		case !in:
			out = append(out, l)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func checkLines(rs []CheckResult) string {
	var ls []string
	for _, c := range rs {
		status := "pass"
		switch {
		case c.TimedOut:
			status = "FAIL (timed out)"
		case c.ExitCode != 0:
			status = fmt.Sprintf("FAIL (exit %d)", c.ExitCode)
		}
		ls = append(ls, fmt.Sprintf("  %-5s %s", status, c.Command))
	}
	return strings.Join(ls, "\n")
}

// indent nests a block under its heading. It also keeps embedded markdown
// headings off column 0, where git would treat them as comments on edit.
func indent(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	ls := strings.Split(text, "\n")
	for i, l := range ls {
		if strings.TrimSpace(l) != "" {
			ls[i] = "  " + strings.TrimRight(l, " \t")
		} else {
			ls[i] = ""
		}
	}
	return strings.Join(ls, "\n")
}

// wrap fills each paragraph of text to width columns.
func wrap(text string, width int) string {
	var paras []string
	for _, p := range strings.Split(strings.TrimSpace(text), "\n\n") {
		var ls []string
		line := ""
		for _, w := range strings.Fields(p) {
			if line != "" && len([]rune(line))+1+len([]rune(w)) > width {
				ls = append(ls, line)
				line = w
				continue
			}
			if line != "" {
				line += " "
			}
			line += w
		}
		if line != "" {
			ls = append(ls, line)
		}
		paras = append(paras, strings.Join(ls, "\n"))
	}
	return strings.Join(paras, "\n\n")
}
