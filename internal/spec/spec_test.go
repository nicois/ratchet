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

func TestValidateRoadmap(t *testing.T) {
	good := "# Roadmap\nRevised because: m3 showed strings are UTF-16\n\n1. Reconstruct images\n2. Ghidra asset\n   - detail\n3. Validate sites\n"
	if err := ValidateRoadmap(good, 8); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRoadmap("**Unchanged because:** confirmed\n- one\n", 8); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRoadmap("1. a\n2. b\n", 8); err == nil || !strings.Contains(err.Error(), "Revised because") {
		t.Fatalf("missing reason not caught: %v", err)
	}
	if err := ValidateRoadmap("Revised because:\n1. a\n", 8); err == nil {
		t.Fatal("empty reason accepted")
	}
	if err := ValidateRoadmap("Revised because: x\n1. a\n2. b\n3. c\n", 2); err == nil || !strings.Contains(err.Error(), "at most 2") {
		t.Fatalf("too many steps not caught: %v", err)
	}
}

func TestParseDirection(t *testing.T) {
	d, err := ParseDirection("**VERDICT:** redirect\nRISK: `Medium`\n\n## Coverage\n- a: done\n\n## Assessment\nDrifting.\n\n## Instruction\nWrite the report.\n")
	if err != nil || d.Verdict != Redirect || d.Risk != "medium" || d.Instruction != "Write the report." {
		t.Fatalf("%+v %v", d, err)
	}
	if d, err := ParseDirection("VERDICT: on-track\nRISK: low\n## Coverage\nx\n## Assessment\ny\n"); err != nil || d.Verdict != OnTrack {
		t.Fatalf("on-track spelling: %+v %v", d, err)
	}
	_, err = ParseDirection("VERDICT: redirect\nRISK: urgent\n## Coverage\nx\n## Assessment\ny\n")
	if err == nil || !strings.Contains(err.Error(), "RISK") || !strings.Contains(err.Error(), "Instruction") {
		t.Fatalf("want risk and instruction errors, got %v", err)
	}
}

func TestParseConcerns(t *testing.T) {
	cs, err := ParseConcerns("# Concerns\n- **medium**: weak check. Evidence: checks.md\n1. [low] - loose end. evidence: notes.md\n", 2)
	if err != nil || len(cs) != 2 || cs[0].Level != "medium" || cs[1].Level != "low" || cs[1].Text != "loose end. evidence: notes.md" {
		t.Fatalf("%+v %v", cs, err)
	}
	for _, none := range []string{"", "- none\n", "None.\n", "(none)\n"} {
		if cs, err := ParseConcerns(none, 2); err != nil || len(cs) != 0 {
			t.Errorf("%q: %+v %v", none, cs, err)
		}
	}
	if _, err := ParseConcerns("- urgent: x. Evidence: y\n", 2); err == nil {
		t.Error("bad level accepted")
	}
	if _, err := ParseConcerns("- low: no evidence here\n", 2); err == nil || !strings.Contains(err.Error(), "Evidence") {
		t.Errorf("missing evidence: %v", err)
	}
	if _, err := ParseConcerns("- low: a. Evidence: x\n- low: b. Evidence: x\n- low: c. Evidence: x\n", 2); err == nil {
		t.Error("over the cap accepted")
	}
	// Dispositions: parsed for a low concern, each keyword, in any bracket form.
	dc, err := ParseConcerns("- low (fix-now): typo. Evidence: notes.md\n- [low] (note-only) - loose end. Evidence: x\n", 2)
	if err != nil || len(dc) != 2 || dc[0].Disposition != "fix-now" || dc[0].Text != "typo. Evidence: notes.md" || dc[1].Disposition != "note-only" {
		t.Fatalf("disposition parse: %+v %v", dc, err)
	}
	if _, err := ParseConcerns("- low (fix-if-touched): x. Evidence: y\n", 2); err != nil {
		t.Errorf("fix-if-touched rejected: %v", err)
	}
	// An untagged low concern is allowed (defaults to note-only semantics).
	if u, err := ParseConcerns("- low: x. Evidence: y\n", 2); err != nil || u[0].Disposition != "" {
		t.Errorf("untagged low: %+v %v", u, err)
	}
	// A disposition on a non-low concern is an error.
	if _, err := ParseConcerns("- medium (fix-now): x. Evidence: y\n", 2); err == nil || !strings.Contains(err.Error(), "only to a low") {
		t.Errorf("disposition on medium accepted: %v", err)
	}
}

func TestParseConcernReview(t *testing.T) {
	got := ParseConcernReview("VERDICT: on_track\n## Concerns reviewed\n- C1: addressed - moot now\n- **C12**: open — still true\nC3 addressed\n")
	if len(got) != 2 || !got[1].Addressed || got[1].Note != "moot now" || got[12].Addressed || got[12].Note != "still true" {
		t.Fatalf("%+v", got)
	}
}

func TestParseRespec(t *testing.T) {
	r, err := ParseReview("VERDICT: respec\n\n## Reason\ncheck 3 is literal BRE\n")
	if err != nil || r.Verdict != Respec {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestParseCuration(t *testing.T) {
	c, err := ParseCuration("## Concerns\n- C1: close - superseded by m009\n- **C3**: keep\n## Hygiene\n- notes.md: drop §3.4b\n- HANDOFF.md: mark historical\n## Changes\n- merged two dead ends\n", 3)
	if err != nil || c.Close[1] != "superseded by m009" || len(c.Close) != 1 || len(c.Hygiene) != 2 {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := ParseCuration("## Concerns\nnone\n## Hygiene\nnone\n## Changes\nnone\n", 3); err != nil {
		t.Fatal(err)
	}
	bad := []string{
		"## Concerns\n- C1: close\n## Changes\nx\n",       // no reason
		"## Concerns\n- drop C1\n## Changes\nx\n",         // unparseable
		"## Hygiene\n- a\n- b\n- c\n- d\n## Changes\nx\n", // too many
		"## Concerns\nnone\n",                             // no changes
	}
	for _, b := range bad {
		if _, err := ParseCuration(b, 3); err == nil {
			t.Errorf("accepted %q", b)
		}
	}
}

func TestAllowedPathsWithProse(t *testing.T) {
	// From a real spec: the annotation made the whole line one glob that
	// matched nothing, so every root test file was flagged.
	m, err := ParseMilestone(goodSpec + "\n## Allowed paths\n- `*_test.go` (root package)\n- `cmd/a.go`, `cmd/b.go` - both halves\n- docs/x.md - the summary\n- # a comment\n\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(m.AllowedPaths, "|"); got != "*_test.go|cmd/a.go|cmd/b.go|docs/x.md" {
		t.Fatalf("%q", m.AllowedPaths)
	}
}

func TestParseInquiry(t *testing.T) {
	good := "# Pin the literal-load formula\n\n## Kind\ninquiry\n\n## Objective\nKnow how 16-bit literal loads resolve.\n\n## Questions\n1. Which base does a 16-bit LDR-literal use in this image?\n2. Do all 0x3413 accesses go through the 0x587F0 pool entry?\n\n## Known\n- instrument `thumb_decode`\n\n## Out of scope\n- writing the report\n"
	m, err := ParseMilestone(good)
	if err != nil {
		t.Fatal(err)
	}
	if m.Kind != KindInquiry || len(m.Questions) != 2 || m.Questions[1] != "Do all 0x3413 accesses go through the 0x587F0 pool entry?" || len(m.Checks) != 0 {
		t.Fatalf("m = %+v", m)
	}
	for name, bad := range map[string]string{
		"checks":       good + "\n## Checks\n```checks\ntest -f x\n```\n",
		"deliverable":  good + "\n## Deliverable\n- report.md\n",
		"too many":     strings.Replace(good, "2. Do", "2. A?\n3. B?\n4. Do", 1),
		"no list":      strings.NewReplacer("1. Which", "Which", "2. Do", "Do").Replace(good),
		"no questions": strings.Replace(good, "## Questions", "## Puzzles", 1),
	} {
		if _, err := ParseMilestone(bad); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}
