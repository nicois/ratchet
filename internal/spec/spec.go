// Package spec parses and validates the files roles hand to each other.
// Validation is strict on purpose: weak models drift from formats, and a
// precise error message fed back on retry is cheaper than a confused next role.
package spec

import (
	"bufio"
	"errors"
	"fmt"
	"github.com/nicois/ratchet/internal/risk"
	"regexp"
	"strings"
)

// Milestone kinds.
const (
	KindCode  = "code"
	KindAsset = "asset"
	// KindInquiry settles questions with the lab instead of producing a
	// deliverable; ratchet generates its checks.
	KindInquiry = "inquiry"
)

// MaxQuestions caps an inquiry milestone's questions.
const MaxQuestions = 3

// Milestone is a planner-written spec.
type Milestone struct {
	Title  string
	Checks []string
	// Kind is KindCode (changes the working directory) or KindAsset
	// (produces a reusable asset via a recipe; the working directory is
	// read-only).
	Kind string
	// Asset is the asset's name for KindAsset.
	Asset string
	// AllowedPaths are globs the change is expected to stay within (code
	// milestones). Changes outside them are flagged to the reviewer.
	AllowedPaths []string
	// Deliverables is the number of list items under ## Deliverable (0 if
	// it is prose), used to enforce "one deliverable per milestone".
	Deliverables int
	// NamedPaths are the specific files the spec names as its output:
	// backticked paths under ## Deliverable and glob-free Allowed paths.
	// One the change leaves untouched is flagged to the reviewer.
	NamedPaths []string
	// Questions are an inquiry's numbered questions (Q1 is the first).
	Questions []string
}

var listItemRE = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+\S`)

// listMarkerRE is a list item's marker ("- ", "2. ", "3) ").
var listMarkerRE = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+`)

var assetNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// Required sections of a milestone spec, in no particular order.
var MilestoneSections = []string{"Objective", "Deliverable", "Out of scope", "Checks"}

// InquirySections are those of an inquiry milestone, which has questions
// instead of a deliverable, and no checks of its own.
var InquirySections = []string{"Objective", "Questions", "Out of scope"}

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
	inquiry := strings.ToLower(firstNonEmpty(secs["kind"])) == KindInquiry
	required := MilestoneSections
	if inquiry {
		required = InquirySections
	}
	for _, s := range required {
		body, ok := secs[strings.ToLower(s)]
		if !ok {
			errs = append(errs, fmt.Sprintf("missing section %q", "## "+s))
		} else if strings.TrimSpace(body) == "" {
			errs = append(errs, fmt.Sprintf("section %q is empty", "## "+s))
		}
	}
	m.Checks = ChecksBlock(text)
	switch {
	case inquiry && len(m.Checks) > 0:
		errs = append(errs, "an inquiry milestone has no checks of its own: ratchet checks that the lab is sound and at least one question is settled. Remove the ```checks block")
	case inquiry && strings.TrimSpace(secs["deliverable"]) != "":
		errs = append(errs, "an inquiry milestone settles questions instead of producing a deliverable: remove ## Deliverable (plan a code milestone afterwards to turn the answers into the deliverable)")
	case !inquiry && len(m.Checks) == 0:
		errs = append(errs, "no check commands: put at least one shell command in a ```checks fenced block under ## Checks")
	}
	if inquiry {
		for _, l := range lines(secs["questions"]) {
			if listItemRE.MatchString(l) && !strings.HasPrefix(l, " ") && !strings.HasPrefix(l, "\t") {
				m.Questions = append(m.Questions, strings.TrimSpace(listMarkerRE.ReplaceAllString(l, "")))
			}
		}
		switch {
		case len(m.Questions) == 0 && strings.TrimSpace(secs["questions"]) != "":
			errs = append(errs, "## Questions must be a numbered list: `1. <question>`")
		case len(m.Questions) > MaxQuestions:
			errs = append(errs, fmt.Sprintf("## Questions lists %d; the limit is %d. Ask the most important ones now and the rest in a later inquiry", len(m.Questions), MaxQuestions))
		}
	}
	errs = append(errs, GitProblems(m.Checks, secs["steps"])...)
	errs = append(errs, CheckProblems(m.Checks)...)
	m.Kind = KindCode
	if kind, ok := secs["kind"]; ok {
		k := strings.ToLower(firstNonEmpty(kind))
		switch {
		case k == "" || k == KindCode:
		case k == KindInquiry:
			m.Kind = KindInquiry
		case strings.HasPrefix(k, KindAsset):
			name := strings.Trim(strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(k, KindAsset), ":")), "`")
			if !assetNameRE.MatchString(name) {
				errs = append(errs, fmt.Sprintf("## Kind: asset name %q must match %s, e.g. `asset: xtensa-objdump`", name, assetNameRE))
			}
			m.Kind, m.Asset = KindAsset, name
		default:
			errs = append(errs, fmt.Sprintf("## Kind must be `code`, `inquiry` or `asset: <name>`, got %q", k))
		}
	}
	for _, l := range lines(secs["deliverable"]) {
		if listItemRE.MatchString(l) && !strings.HasPrefix(l, " ") && !strings.HasPrefix(l, "\t") {
			m.Deliverables++
		}
	}
	for _, l := range lines(secs["allowed paths"]) {
		m.AllowedPaths = append(m.AllowedPaths, allowedPathsIn(l)...)
	}
	m.NamedPaths = namedPaths(secs["deliverable"], m.AllowedPaths)
	if len(errs) > 0 {
		return m, errors.New(strings.Join(errs, "; "))
	}
	return m, nil
}

var backtickRE = regexp.MustCompile("`([^`\\s]+)`")

// pathLikeRE is a relative path with a directory or a file extension.
var pathLikeRE = regexp.MustCompile(`^(?:[\w.-]+/)*[\w-][\w.-]*(?:/|\.[A-Za-z][A-Za-z0-9]{0,5})$`)

func namedPaths(deliverable string, allowed []string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		p = strings.TrimPrefix(p, "./")
		if p == "" || seen[p] || strings.ContainsAny(p, "*?[$") || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "-") || !pathLikeRE.MatchString(p) {
			return
		}
		seen[p] = true
		out = append(out, strings.TrimSuffix(p, "/"))
	}
	for _, m := range backtickRE.FindAllStringSubmatch(deliverable, -1) {
		add(strings.TrimRight(m[1], ":,;"))
	}
	for _, a := range allowed {
		if !strings.HasSuffix(a, "/") {
			add(a)
		}
	}
	return out
}

var greenRE = regexp.MustCompile(`\s#\s*green:\s*(\S.*)$`)

// GreenReason returns the justification on a check line ending
// "# green: <why>", which marks a check that is meant to pass before the
// work too (e.g. a regression guard), or "".
func GreenReason(check string) string {
	if m := greenRE.FindStringSubmatch(check); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// Section returns the body of a "## name" section (case-insensitive), or "".
func Section(text, name string) string {
	return strings.TrimSpace(sections(text)[strings.ToLower(name)])
}

func firstNonEmpty(text string) string {
	for _, l := range lines(text) {
		if t := strings.TrimSpace(l); t != "" {
			return t
		}
	}
	return ""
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
	// Respec: the spec itself is defective (a check no correct work could
	// pass, a premise the evidence contradicts). Retrying is pointless; the
	// milestone goes back to the planner.
	Respec = "respec"
)

type Review struct {
	Verdict string
	Reason  string
	DeadEnd string
}

var verdictRE = regexp.MustCompile(`(?i)^\s*\**\s*VERDICT\s*\**\s*:\s*\**\s*(accept|reject|continue|respec)\b`)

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
		errs = append(errs, "missing line `VERDICT: accept|reject|continue|respec`")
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

var roadmapReasonRE = regexp.MustCompile(`(?im)^[ \t]*\**[ \t]*(revised|unchanged) because[ \t]*\**[ \t]*:[ \t]*\**[ \t]*[^\s*]`)

// ValidateRoadmap checks a planner's ROADMAP.md: it must say why it was
// revised or kept (so a stale plan is not copied forward unexamined) and
// list between 1 and maxItems steps.
func ValidateRoadmap(text string, maxItems int) error {
	var errs []string
	if !roadmapReasonRE.MatchString(text) {
		errs = append(errs, "ROADMAP.md must contain a line `Revised because: <what the latest outcome taught>` or `Unchanged because: <why the latest outcome confirms it>`")
	}
	n := 0
	for _, l := range lines(text) {
		if listItemRE.MatchString(l) && !strings.HasPrefix(l, " ") && !strings.HasPrefix(l, "\t") {
			n++
		}
	}
	switch {
	case n == 0:
		errs = append(errs, "ROADMAP.md lists no steps: give a numbered list whose first item is the milestone you are planning now")
	case n > maxItems:
		errs = append(errs, fmt.Sprintf("ROADMAP.md lists %d steps; keep at most %d one-line steps (later steps are rough guesses, not detailed plans)", n, maxItems))
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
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

// allowedPathsIn returns the globs on one "## Allowed paths" line. A line
// that quotes paths in backticks names exactly those, and the rest is prose
// (e.g. "- `*_test.go` (root package)"); otherwise the glob is the line's
// first word ("- REPORT.md - the summary").
func allowedPathsIn(l string) []string {
	l = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "- "))
	if l == "" || strings.HasPrefix(l, "#") {
		return nil
	}
	if q := backtickedRE.FindAllStringSubmatch(l, -1); len(q) > 0 {
		var ps []string
		for _, m := range q {
			if p := strings.TrimSpace(m[1]); p != "" {
				ps = append(ps, p)
			}
		}
		return ps
	}
	return strings.Fields(l)[:1]
}

var backtickedRE = regexp.MustCompile("`([^`]+)`")

func lines(text string) []string {
	var out []string
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	return out
}

// Direction verdicts.
const (
	OnTrack  = "on_track"
	Redirect = "redirect"
)

// Direction is a parsed DIRECTION.md: a fresh-eyes review of the run.
type Direction struct {
	Verdict     string // on_track | redirect
	Risk        string // a risk.Levels entry
	Coverage    string
	Assessment  string
	Instruction string // redirect only
}

var (
	directionVerdictRE = regexp.MustCompile(`(?i)^\s*\**\s*VERDICT\s*\**\s*:\s*\**\s*` + "`?" + `(on[_ -]track|redirect)\b`)
	directionRiskRE    = regexp.MustCompile(`(?i)^\s*\**\s*RISK\s*\**\s*:\s*\**\s*` + "`?" + `([a-z]+)`)
)

// ParseDirection extracts a direction review's verdict, risk and sections.
func ParseDirection(text string) (*Direction, error) {
	d := &Direction{}
	for _, line := range lines(text) {
		if d.Verdict == "" {
			if m := directionVerdictRE.FindStringSubmatch(line); m != nil {
				d.Verdict = OnTrack
				if strings.EqualFold(m[1], Redirect) {
					d.Verdict = Redirect
				}
			}
		}
		if d.Risk == "" {
			if m := directionRiskRE.FindStringSubmatch(line); m != nil {
				d.Risk = strings.ToLower(m[1])
			}
		}
	}
	secs := sections(text)
	d.Coverage = strings.TrimSpace(secs["coverage"])
	d.Assessment = strings.TrimSpace(secs["assessment"])
	d.Instruction = strings.TrimSpace(secs["instruction"])
	var errs []string
	if d.Verdict == "" {
		errs = append(errs, "missing line `VERDICT: on_track|redirect`")
	}
	if risk.Rank(d.Risk) < 0 {
		errs = append(errs, fmt.Sprintf("missing or invalid line `RISK: %s`", strings.Join(risk.Levels, "|")))
	}
	if d.Coverage == "" {
		errs = append(errs, "missing or empty section \"## Coverage\"")
	}
	if d.Assessment == "" {
		errs = append(errs, "missing or empty section \"## Assessment\"")
	}
	if d.Verdict == Redirect && d.Instruction == "" {
		errs = append(errs, "verdict is redirect but section \"## Instruction\" is missing or empty")
	}
	if len(errs) > 0 {
		return d, errors.New(strings.Join(errs, "; "))
	}
	return d, nil
}

// ConcernItem is one concern a role raised in its CONCERNS.md.
type ConcernItem struct {
	Level string // a risk.Levels entry
	// Goal marks a concern about the goal itself (written `- goal: ...`):
	// its Level is always blocker, because only a human can settle it.
	Goal        bool
	Disposition string // for a low concern only: fix-now|fix-if-touched|note-only (empty = note-only)
	Text        string // the concern and its evidence
}

// Dispositions are how a reviewer marks what should happen to a low concern
// (a nit). Only the planner acts on them; ratchet never fixes a nit itself.
const (
	DispFixNow       = "fix-now"        // mechanical, in a persistent artifact: batch into the next spec
	DispFixIfTouched = "fix-if-touched" // fix only if a milestone edits that file anyway
	DispNoteOnly     = "note-only"      // tracking only; leave it flagged
)

var evidenceRE = regexp.MustCompile(`(?i)\bevidence\s*:\s*\S`)

var noneRE = regexp.MustCompile(`(?i)^(?:[-*+]\s*)?\(?\s*none\b`)

var concernRE = regexp.MustCompile(`(?i)^\s*(?:[-*+]|\d+[.)])\s*\**\s*\[?\s*(low|medium|high|blocker|goal)\s*\]?\s*(?:\(\s*(fix-now|fix-if-touched|note-only)\s*\))?\s*\**\s*[:\-–—]\s*(\S.*)$`)

// ParseConcerns reads a CONCERNS.md: list items of the form
// "- <level>: <concern>. Evidence: <...>". A file that only says "none"
// (or is empty) has no concerns. More than max is an error.
func ParseConcerns(text string, max int) ([]ConcernItem, error) {
	var out []ConcernItem
	var bad []string
	for _, l := range lines(text) {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "#") || noneRE.MatchString(t) {
			continue
		}
		if m := concernRE.FindStringSubmatch(t); m != nil {
			it := ConcernItem{Level: strings.ToLower(m[1]), Disposition: strings.ToLower(m[2]), Text: strings.TrimSpace(m[3])}
			if it.Level == "goal" {
				it.Level, it.Goal = "blocker", true
			}
			out = append(out, it)
			continue
		}
		if listItemRE.MatchString(t) {
			bad = append(bad, t)
		}
	}
	if len(out) == 0 && len(bad) == 0 {
		return nil, nil
	}
	var errs []string
	for _, b := range bad {
		errs = append(errs, fmt.Sprintf("CONCERNS.md item %q must look like `- <%s|goal>: <concern>. Evidence: <...>`", truncateRunes(b, 80), strings.Join(risk.Levels, "|")))
	}
	if len(out) > max {
		errs = append(errs, fmt.Sprintf("CONCERNS.md lists %d concerns; at most %d. Keep only the most important", len(out), max))
	}
	for _, c := range out {
		if !evidenceRE.MatchString(c.Text) {
			errs = append(errs, fmt.Sprintf("concern %q gives no evidence: add `Evidence: <what you saw, where>`", truncateRunes(c.Text, 80)))
		}
		if c.Disposition != "" && c.Level != "low" {
			errs = append(errs, fmt.Sprintf("concern %q carries a (%s) disposition, but dispositions apply only to a low concern", truncateRunes(c.Text, 80), c.Disposition))
		}
	}
	if len(errs) > 0 {
		return out, errors.New(strings.Join(errs, "; "))
	}
	return out, nil
}

// ConcernClosure is a direction review's ruling on one open concern.
type ConcernClosure struct {
	Addressed bool
	Note      string
}

var concernReviewRE = regexp.MustCompile(`(?i)^\s*(?:[-*+]|\d+[.)])?\s*\**\s*C(\d+)\s*\**\s*[:\-–—]\s*\**\s*(addressed|open)\b\**\s*[:\-–—,.]?\s*(.*)$`)

// ParseConcernReview reads a direction review's "## Concerns reviewed"
// section: lines "- C<n>: addressed|open - <why>".
func ParseConcernReview(text string) map[int]ConcernClosure {
	out := map[int]ConcernClosure{}
	for _, l := range lines(Section(text, "Concerns reviewed")) {
		m := concernReviewRE.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		var id int
		fmt.Sscanf(m[1], "%d", &id)
		out[id] = ConcernClosure{Addressed: strings.EqualFold(m[2], "addressed"), Note: strings.TrimSpace(m[3])}
	}
	return out
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// Curation is a curator's report: concerns to close, clean-ups for the
// planner, and what it changed.
type Curation struct {
	Close   map[int]string // concern ID -> reason
	Hygiene []string
	Changes string
}

var (
	curateCloseRE = regexp.MustCompile(`(?i)^\s*(?:[-*+]|\d+[.)])?\s*\**\s*C(\d+)\s*\**\s*[:\-–—]\s*\**\s*(close|closed|keep|open)\b\**\s*[:\-–—,.]?\s*(.*)$`)
	listTextRE    = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+(.*\S)\s*$`)
)

// ParseCuration reads CURATION.md: "## Concerns" lines `- C<n>: close - <why>`
// (or keep), "## Hygiene" list items (at most maxHygiene) and a non-empty
// "## Changes".
func ParseCuration(text string, maxHygiene int) (*Curation, error) {
	c := &Curation{Close: map[int]string{}}
	var errs []string
	for _, l := range lines(Section(text, "Concerns")) {
		if strings.TrimSpace(l) == "" || noneRE.MatchString(l) {
			continue
		}
		m := curateCloseRE.FindStringSubmatch(l)
		if m == nil {
			errs = append(errs, fmt.Sprintf("## Concerns line %q: use `- C<n>: close - <why>` or `- C<n>: keep`", truncateRunes(strings.TrimSpace(l), 80)))
			continue
		}
		var id int
		fmt.Sscanf(m[1], "%d", &id)
		verb := strings.ToLower(m[2])
		if verb != "close" && verb != "closed" {
			continue
		}
		why := strings.TrimSpace(m[3])
		if why == "" {
			errs = append(errs, fmt.Sprintf("C%d: say why it can be closed", id))
			continue
		}
		c.Close[id] = why
	}
	for _, l := range lines(Section(text, "Hygiene")) {
		m := listTextRE.FindStringSubmatch(l)
		if m == nil || noneRE.MatchString(l) {
			continue
		}
		c.Hygiene = append(c.Hygiene, strings.TrimSpace(m[1]))
	}
	if len(c.Hygiene) > maxHygiene {
		errs = append(errs, fmt.Sprintf("## Hygiene lists %d items; at most %d: keep the ones that matter most", len(c.Hygiene), maxHygiene))
	}
	c.Changes = strings.TrimSpace(Section(text, "Changes"))
	if c.Changes == "" {
		errs = append(errs, "missing or empty section \"## Changes\" (write \"none\" if you changed nothing)")
	}
	if len(errs) > 0 {
		return c, errors.New(strings.Join(errs, "; "))
	}
	return c, nil
}
