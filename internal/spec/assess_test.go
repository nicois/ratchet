package spec

import (
	"strings"
	"testing"
)

func TestParseAssessments(t *testing.T) {
	text := "# Assessments\n\n" +
		"## Assessment: what is md5(\"12345678\")?\nKind: one-off\n```assess\nprintf 12345678 | md5sum\n```\n\n" +
		"## Assessment: header length holds\n**Kind:** standing\nInputs: `fw.bin`, notes/a.txt\n```assess\nstat -c %s fw.bin\n```\n```selftest\nprintf abc | wc -c | grep -qx 3\n```\n\n" +
		"## Cancel\n- A4: superseded by m003\n"
	q, err := ParseAssessments(text, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(q.New) != 2 || q.Cancel[4] != "superseded by m003" {
		t.Fatalf("%+v", q)
	}
	a, b := q.New[0], q.New[1]
	if a.Kind != AssessOneOff || a.Command != "printf 12345678 | md5sum" || a.Selftest != "" || a.Question != `what is md5("12345678")?` {
		t.Fatalf("%+v", a)
	}
	if b.Kind != AssessStanding || b.Selftest == "" || strings.Join(b.Inputs, "|") != "fw.bin|notes/a.txt" {
		t.Fatalf("%+v", b)
	}
	if !q.Has(AssessOneOff) || q.Has(AssessMilestone) {
		t.Fatal("Has")
	}
	if q, err := ParseAssessments("none\n", 3); err != nil || len(q.New) != 0 {
		t.Fatalf("%+v %v", q, err)
	}
}

func TestParseAssessmentsErrors(t *testing.T) {
	for name, tc := range map[string]struct{ text, want string }{
		"no selftest": {"## Assessment: x\nKind: standing\n```assess\ntrue\n```\n", "needs a ```selftest"},
		"no kind":     {"## Assessment: x\n```assess\ntrue\n```\n", "no `Kind:"},
		"bad kind":    {"## Assessment: x\nKind: forever\n```assess\ntrue\n```\n", "must be oneoff"},
		"no command":  {"## Assessment: x\nKind: oneoff\n", "no ```assess"},
		"unclosed":    {"## Assessment: x\nKind: oneoff\n```assess\ntrue\n", "never closed"},
		"abs input":   {"## Assessment: x\nKind: oneoff\nInputs: /etc/passwd\n```assess\ntrue\n```\n", "inside the working directory"},
		"git":         {"## Assessment: x\nKind: oneoff\n```assess\ngit status\n```\n", "git state"},
		"bad cancel":  {"## Cancel\n- the old one\n", "A<n>"},
		"too many":    {strings.Repeat("## Assessment: x\nKind: oneoff\n```assess\ntrue\n```\n", 4), "at most 3"},
	} {
		if _, err := ParseAssessments(tc.text, 3); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAssessmentInputsIgnoreParentheticals(t *testing.T) {
	// From a real planner: the aside's "/tmp)" was taken as an input
	// outside the working directory, and the run stopped for a human.
	text := "## Assessment: lint clean?\nKind: oneoff\n" +
		"Inputs: go.mod, `go.sum`, .golangci.yml (lint target = current worktree; the probe only writes its caches under /tmp)\n" +
		"```assess\ngolangci-lint run\n```\n"
	q, err := ParseAssessments(text, 3)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(q.New[0].Inputs, "|"); got != "go.mod|go.sum|.golangci.yml" {
		t.Fatalf("inputs %q", got)
	}
}
