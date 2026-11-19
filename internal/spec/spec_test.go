package spec

import (
	"strings"
	"testing"
)

const goodSpec = "# Add parser\n\n## Objective\nParse.\n\n## Deliverable\nparser.go\n\n## Out of scope\n- cli\n\n## Checks\n```checks\n# comment\ngo test ./parser/...\n\ngo vet ./...\n```\n"

func TestParseMilestone(t *testing.T) {
	m, err := ParseMilestone(goodSpec)
	if err != nil {
		t.Fatal(err)
	}
	if m.Title != "Add parser" || len(m.Checks) != 2 || m.Checks[0] != "go test ./parser/..." {
		t.Fatalf("%+v", m)
	}
}

func TestParseMilestoneErrors(t *testing.T) {
	_, err := ParseMilestone("## Objective\nx\n")
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"title", "Deliverable", "Out of scope", "check commands"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

func TestParseReview(t *testing.T) {
	r, err := ParseReview("**VERDICT:** Accept\n\n## Reason\nfine\n")
	if err != nil || r.Verdict != Accept || r.Reason != "fine" {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := ParseReview("VERDICT: reject\n\n## Reason\nbad\n"); err == nil || !strings.Contains(err.Error(), "Dead end") {
		t.Fatalf("reject without dead end should fail: %v", err)
	}
	if _, err := ParseReview("looks good to me"); err == nil {
		t.Fatal("missing verdict should fail")
	}
}

func TestValidateState(t *testing.T) {
	if err := ValidateState(strings.Repeat("x\n", 5), 4); err == nil {
		t.Fatal("over cap should fail")
	}
	if err := ValidateState("a\nb\n", 4); err != nil {
		t.Fatal(err)
	}
}

func TestGitProblems(t *testing.T) {
	bad := strings.Replace(goodSpec, "go vet ./...", `test "$(git status --porcelain)" = ""`, 1) + "\n## Steps\n1. Write it.\n2. git add . && git commit -m x\n"
	_, err := ParseMilestone(bad)
	if err == nil || !strings.Contains(err.Error(), "git state") || !strings.Contains(err.Error(), "step") {
		t.Fatalf("want git problems for check and step, got %v", err)
	}
	if errs := GitProblems([]string{"git diff --quiet HEAD -- docs", "grep -q gitignore .gitignore"}, "1. read the git log"); len(errs) != 0 {
		t.Fatalf("false positives: %v", errs)
	}
}

func TestMilestoneKinds(t *testing.T) {
	m, err := ParseMilestone(goodSpec)
	if err != nil || m.Kind != KindCode || m.Asset != "" {
		t.Fatalf("default kind: %+v %v", m, err)
	}
	asset := goodSpec + "\n## Kind\nasset: xtensa-objdump\n"
	m, err = ParseMilestone(asset)
	if err != nil || m.Kind != KindAsset || m.Asset != "xtensa-objdump" {
		t.Fatalf("asset kind: %+v %v", m, err)
	}
	for _, bad := range []string{"asset: Bad Name", "library", "asset:"} {
		if _, err := ParseMilestone(goodSpec + "\n## Kind\n" + bad + "\n"); err == nil {
			t.Errorf("kind %q should be rejected", bad)
		}
	}
}

func TestAllowedPaths(t *testing.T) {
	m, err := ParseMilestone(goodSpec + "\n## Allowed paths\n- `probes/**`\n- REPORT.md\n\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.AllowedPaths) != 2 || m.AllowedPaths[0] != "probes/**" || m.AllowedPaths[1] != "REPORT.md" {
		t.Fatalf("%q", m.AllowedPaths)
	}
}

func TestDeliverableCount(t *testing.T) {
	s := strings.Replace(goodSpec, "## Deliverable\nparser.go\n", "## Deliverable\n- a.go\n  - detail\n* b.go\n1. c.go\nprose\n", 1)
	m, err := ParseMilestone(s)
	if err != nil {
		t.Fatal(err)
	}
	if m.Deliverables != 3 {
		t.Fatalf("deliverables = %d, want 3", m.Deliverables)
	}
	if m, _ := ParseMilestone(goodSpec); m.Deliverables != 0 {
		t.Fatalf("prose deliverable counted as %d items", m.Deliverables)
	}
}
