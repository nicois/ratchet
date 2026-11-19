// Package spec parses and validates the files roles hand to each other.
// Validation is strict on purpose: weak models drift from formats, and a
// precise error message fed back on retry is cheaper than a confused next role.
package spec

import (
	"bufio"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Milestone is a planner-written spec.
type Milestone struct {
	Title  string
	Checks []string
}

// Required sections of a milestone spec, in no particular order.
var MilestoneSections = []string{"Objective", "Deliverable", "Out of scope", "Checks"}

// ParseMilestone validates a milestone spec and extracts its title and checks.
func ParseMilestone(text string) (*Milestone, error) {
	var errs []string
	m := &Milestone{}
	for _, line := range lines(text) {
		if strings.HasPrefix(line, "# ") {
			m.Title = strings.TrimSpace(strings.TrimPrefix(line, "# "))
			break
		}
	}
	if m.Title == "" {
		errs = append(errs, `missing title line starting with "# "`)
	}
	secs := sections(text)
	for _, s := range MilestoneSections {
		body, ok := secs[strings.ToLower(s)]
		if !ok {
			errs = append(errs, fmt.Sprintf("missing section %q", "## "+s))
		} else if strings.TrimSpace(body) == "" {
			errs = append(errs, fmt.Sprintf("section %q is empty", "## "+s))
		}
	}
	m.Checks = ChecksBlock(text)
	if len(m.Checks) == 0 {
		errs = append(errs, "no check commands: put at least one shell command in a ```checks fenced block under ## Checks")
	}
	errs = append(errs, GitProblems(m.Checks, secs["steps"])...)
	if len(errs) > 0 {
		return m, errors.New(strings.Join(errs, "; "))
	}
	return m, nil
}

// ChecksBlock returns the commands inside all ```checks fenced blocks.
// Blank lines and lines starting with # are ignored.
func ChecksBlock(text string) []string {
	var out []string
	in := false
	for _, line := range lines(text) {
		t := strings.TrimSpace(line)
		switch {
		case !in && strings.HasPrefix(t, "```") && strings.TrimSpace(strings.TrimPrefix(t, "```")) == "checks":
			in = true
		case in && strings.HasPrefix(t, "```"):
			in = false
		case in && t != "" && !strings.HasPrefix(t, "#"):
			out = append(out, t)
		}
	}
	return out
}

var gitStateRE = regexp.MustCompile(`\bgit\s+(-C\s+\S+\s+)?(commit|push|add|status|stash|reset|checkout|switch|rebase|merge|tag)\b`)

// GitProblems flags git operations in checks or steps. Ratchet owns git: it
// commits the candidate before running checks and squashes accepted work, so
// commit steps conflict with it and git-state checks are always true.
func GitProblems(checks []string, steps string) []string {
	var errs []string
	for _, c := range checks {
		if gitStateRE.MatchString(c) {
			errs = append(errs, fmt.Sprintf("check %q inspects or changes git state; ratchet commits accepted work itself, so test files and behaviour instead", c))
		}
	}
	for _, line := range lines(steps) {
		if gitStateRE.MatchString(line) {
			errs = append(errs, fmt.Sprintf("step %q runs git; remove it, ratchet commits accepted work itself", strings.TrimSpace(line)))
		}
	}
	return errs
}

// Verdict values a reviewer may return.
const (
	Accept   = "accept"
	Reject   = "reject"
	Continue = "continue"
)

type Review struct {
	Verdict string
	Reason  string
	DeadEnd string
}

var verdictRE = regexp.MustCompile(`(?i)^\s*\**\s*VERDICT\s*\**\s*:\s*\**\s*(accept|reject|continue)\b`)

// ParseReview extracts the verdict line and the Reason / Dead end sections.
func ParseReview(text string) (*Review, error) {
	r := &Review{}
	for _, line := range lines(text) {
		if m := verdictRE.FindStringSubmatch(line); m != nil {
			r.Verdict = strings.ToLower(m[1])
			break
		}
	}
	secs := sections(text)
	r.Reason = strings.TrimSpace(secs["reason"])
	r.DeadEnd = strings.TrimSpace(secs["dead end"])
	var errs []string
	if r.Verdict == "" {
		errs = append(errs, "missing line `VERDICT: accept|reject|continue`")
	}
	if r.Reason == "" {
		errs = append(errs, "missing or empty section \"## Reason\"")
	}
	if r.Verdict == Reject && r.DeadEnd == "" {
		errs = append(errs, "verdict is reject but section \"## Dead end\" is missing or empty")
	}
	if len(errs) > 0 {
		return r, errors.New(strings.Join(errs, "; "))
	}
	return r, nil
}

// ValidateState checks STATE.md is present and within the line cap.
func ValidateState(text string, maxLines int) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("STATE.md is empty")
	}
	if n := len(lines(strings.TrimRight(text, "\n"))); n > maxLines {
		return fmt.Errorf("STATE.md has %d lines; the limit is %d. Summarise harder: keep only what the next planner needs", n, maxLines)
	}
	return nil
}

// sections maps lower-cased "## " headings to their bodies.
func sections(text string) map[string]string {
	out := map[string]string{}
	cur := ""
	var b strings.Builder
	flush := func() {
		if cur != "" {
			out[cur] = b.String()
		}
		b.Reset()
	}
	for _, line := range lines(text) {
		if strings.HasPrefix(line, "## ") {
			flush()
			cur = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(line, "## ")))
			continue
		}
		if cur != "" {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	flush()
	return out
}

func lines(text string) []string {
	var out []string
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	return out
}
