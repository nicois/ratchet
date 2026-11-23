package spec

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Assessment kinds.
const (
	// AssessOneOff settles a factual question before the planner commits a
	// milestone to it: ratchet runs it and calls the planner again.
	AssessOneOff = "oneoff"
	// AssessStanding is re-run before every planning round until cancelled
	// or made stale: CI for the planning loop.
	AssessStanding = "standing"
	// AssessMilestone is attached to the milestone being planned: ratchet
	// runs it against each attempt's handed-back tree, for the next planner.
	AssessMilestone = "milestone"
)

// AssessmentItem is one assessment a planner commissions in ASSESSMENTS.md.
type AssessmentItem struct {
	Question string
	Kind     string
	Command  string // a bash script, run read-only from the working directory
	// Selftest runs the probe's method on a case whose answer is already
	// known; it exits 0 only if the method is sound.
	Selftest string
	// Inputs are working-directory files whose exact content the probe
	// assumes (e.g. offsets into a binary); if one changes, the result goes
	// stale.
	Inputs []string
}

// AssessmentRequest is a parsed ASSESSMENTS.md.
type AssessmentRequest struct {
	New    []AssessmentItem
	Cancel map[int]string // assessment ID -> why
}

// Has reports whether the request commissions an assessment of kind.
func (q *AssessmentRequest) Has(kind string) bool {
	if q == nil {
		return false
	}
	for _, it := range q.New {
		if it.Kind == kind {
			return true
		}
	}
	return false
}

var (
	assessHeadRE = regexp.MustCompile(`(?i)^##\s+assess(?:ment)?\s*[:\-–—]\s*(\S.*)$`)
	cancelHeadRE = regexp.MustCompile(`(?i)^##\s+cancel\s*$`)
	kindLineRE   = regexp.MustCompile(`(?i)^\**\s*kind\s*\**\s*:\s*\**\s*([a-z-]+)\s*\**\s*$`)
	inputsLineRE = regexp.MustCompile(`(?i)^\**\s*inputs?\s*\**\s*:\s*(.*)$`)
	// parentheticalRE matches "(...)" asides, innermost first.
	parentheticalRE = regexp.MustCompile(`\([^()]*\)`)
	cancelLineRE    = regexp.MustCompile(`(?i)^\s*(?:[-*+]|\d+[.)])?\s*\**\s*A(\d+)\s*\**\s*[:\-–—]\s*(\S.*)$`)
	assessKindMap   = map[string]string{"oneoff": AssessOneOff, "one-off": AssessOneOff, "standing": AssessStanding, "milestone": AssessMilestone}
)

// ParseAssessments reads a planner's ASSESSMENTS.md:
//
//	## Assessment: <the question it settles>
//	Kind: oneoff | standing | milestone
//	Inputs: <optional, space- or comma-separated working-directory paths>
//	```assess
//	<bash run read-only from the working directory>
//	```
//	```selftest
//	<bash exercising the same method on a known answer; required unless oneoff>
//	```
//
//	## Cancel
//	- A<n>: <why>
//
// An empty file (or one saying "none") asks for nothing. More than max new
// assessments is an error.
func ParseAssessments(text string, max int) (*AssessmentRequest, error) {
	q := &AssessmentRequest{Cancel: map[int]string{}}
	var errs []string
	var cur *AssessmentItem
	section := "" // "assess", "cancel" or ""
	fence := ""   // the open fenced block's info string
	var body strings.Builder
	finish := func() {
		if cur != nil {
			q.New = append(q.New, *cur)
			cur = nil
		}
	}
	for _, line := range lines(text) {
		t := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(t, "```") {
				script := strings.TrimSpace(body.String())
				switch fence {
				case "assess":
					cur.Command = script
				case "selftest":
					cur.Selftest = script
				}
				fence = ""
				body.Reset()
				continue
			}
			body.WriteString(line)
			body.WriteByte('\n')
			continue
		}
		if m := assessHeadRE.FindStringSubmatch(t); m != nil {
			finish()
			cur, section = &AssessmentItem{Question: strings.TrimSpace(m[1])}, "assess"
			continue
		}
		if cancelHeadRE.MatchString(t) {
			finish()
			section = "cancel"
			continue
		}
		if strings.HasPrefix(t, "#") {
			finish()
			section = ""
			continue
		}
		switch section {
		case "assess":
			if strings.HasPrefix(t, "```") {
				info := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(t, "```")))
				if info != "assess" && info != "selftest" {
					errs = append(errs, fmt.Sprintf("assessment %q: a fenced block must be ```assess or ```selftest, not ```%s", truncateRunes(cur.Question, 60), info))
					info = "ignored"
				}
				fence = info
				continue
			}
			if m := kindLineRE.FindStringSubmatch(t); m != nil {
				k, ok := assessKindMap[strings.ToLower(m[1])]
				if !ok {
					errs = append(errs, fmt.Sprintf("assessment %q: kind %q must be oneoff, standing or milestone", truncateRunes(cur.Question, 60), m[1]))
				}
				cur.Kind = k
				continue
			}
			if m := inputsLineRE.FindStringSubmatch(t); m != nil {
				// A parenthetical is prose about the inputs, not more inputs.
				list := parentheticalRE.ReplaceAllString(m[1], " ")
				for _, p := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
					if p = strings.Trim(p, "`"); p != "" {
						cur.Inputs = append(cur.Inputs, p)
					}
				}
			}
		case "cancel":
			if t == "" || noneRE.MatchString(t) {
				continue
			}
			if m := cancelLineRE.FindStringSubmatch(t); m != nil {
				id, _ := strconv.Atoi(m[1])
				q.Cancel[id] = strings.TrimSpace(m[2])
			} else if listItemRE.MatchString(t) {
				errs = append(errs, fmt.Sprintf("## Cancel item %q must look like `- A<n>: <why>`", truncateRunes(t, 80)))
			}
		}
	}
	if fence != "" {
		errs = append(errs, fmt.Sprintf("assessment %q: a ```%s block is never closed", truncateRunes(cur.Question, 60), fence))
	}
	finish()
	for _, it := range q.New {
		name := truncateRunes(it.Question, 60)
		if it.Kind == "" {
			errs = append(errs, fmt.Sprintf("assessment %q has no `Kind: oneoff|standing|milestone` line", name))
		}
		if it.Command == "" {
			errs = append(errs, fmt.Sprintf("assessment %q has no ```assess block with the command to run", name))
		}
		if it.Selftest == "" && (it.Kind == AssessStanding || it.Kind == AssessMilestone) {
			errs = append(errs, fmt.Sprintf("assessment %q is %s, so it needs a ```selftest block: the same method run on a case whose answer is already known, exiting 0 only if the method is sound. A measurement nobody vetted must not be trusted round after round", name, it.Kind))
		}
		for _, p := range it.Inputs {
			if filepath.IsAbs(p) || p == ".." || strings.HasPrefix(filepath.Clean(p), "../") {
				errs = append(errs, fmt.Sprintf("assessment %q: input %q must be a path inside the working directory, relative to it", name, p))
			}
		}
		if len(GitProblems([]string{it.Command, it.Selftest}, "")) > 0 {
			errs = append(errs, fmt.Sprintf("assessment %q inspects or changes git state; assess files and behaviour instead", name))
		}
	}
	if len(q.New) > max {
		errs = append(errs, fmt.Sprintf("ASSESSMENTS.md commissions %d assessments; at most %d per planning round. Keep the ones your plan actually hinges on", len(q.New), max))
	}
	if len(errs) > 0 {
		return q, errors.New(strings.Join(errs, "; "))
	}
	return q, nil
}
