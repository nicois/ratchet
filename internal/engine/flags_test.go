package engine

import "testing"

func TestPathAllowed(t *testing.T) {
	globs := []string{"probes/**", "REPORT.md", "docs/", "src/*.go", "**/testdata/*.bin"}
	for p, want := range map[string]bool{
		"probes/a.py":        true,
		"probes/sub/b.py":    true,
		"REPORT.md":          true,
		"REPORT.md.bak":      false,
		"docs/x/y.md":        true,
		"src/main.go":        true,
		"src/sub/main.go":    false,
		"a/b/testdata/x.bin": true,
		"testdata/x.bin":     true,
		"notes.md":           false,
		"probesx/a.py":       false,
	} {
		if got := pathAllowed(p, globs); got != want {
			t.Errorf("%s: got %v want %v", p, got, want)
		}
	}
}
