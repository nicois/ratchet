package assets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func stage(t *testing.T, s Store, files map[string]string) string {
	t.Helper()
	dir, err := s.NewStaging("t")
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func newStore(t *testing.T) Store {
	root := t.TempDir()
	t.Cleanup(func() { MakeWritable(root) })
	return Store{Root: root}
}

func TestCommitLookupVerify(t *testing.T) {
	s := newStore(t)
	recipe := filepath.Join(t.TempDir(), "recipe.sh")
	os.WriteFile(recipe, []byte("echo hi > $OUT/x\n"), 0o644)
	rh, _ := HashFile(recipe)

	content := stage(t, s, map[string]string{"bin/tool": "#!/bin/sh\n", "README": "x"})
	e, err := s.Commit(Entry{Name: "tool", Purpose: "a tool", RecipeHash: rh}, content, recipe)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(content); err == nil {
		t.Fatal("staging not consumed")
	}
	got, ok := s.Lookup(rh)
	if !ok || got.ContentHash != e.ContentHash || got.Dir != e.Dir {
		t.Fatalf("lookup: %+v %v", got, ok)
	}
	if err := Verify(*e); err != nil {
		t.Fatal(err)
	}
	// Content is read-only.
	if err := os.WriteFile(filepath.Join(e.Dir, "README"), []byte("tamper"), 0o644); err == nil {
		t.Fatal("committed asset is writable")
	}
	cat, _ := os.ReadFile(s.CatalogPath())
	if !strings.Contains(string(cat), "**tool**") || !strings.Contains(string(cat), "recipe.sh") {
		t.Fatalf("catalog:\n%s", cat)
	}

	// Identical content from another recipe dedupes onto the same directory.
	content2 := stage(t, s, map[string]string{"bin/tool": "#!/bin/sh\n", "README": "x"})
	e2, err := s.Commit(Entry{Name: "tool", RecipeHash: "other"}, content2, recipe)
	if err != nil || e2.Dir != e.Dir {
		t.Fatalf("dedupe: %+v %v", e2, err)
	}
}

func TestHashDetectsChanges(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "a"), []byte("1"), 0o644)
	h1, _, _ := HashDir(d)
	os.Chmod(filepath.Join(d, "a"), 0o755)
	h2, _, _ := HashDir(d)
	os.WriteFile(filepath.Join(d, "a"), []byte("2"), 0o755)
	h3, _, _ := HashDir(d)
	if h1 == h2 || h2 == h3 {
		t.Fatal("hash ignores mode or content changes")
	}
}

func TestDiscardStagingRefusesOutside(t *testing.T) {
	s := Store{Root: t.TempDir()}
	if err := s.DiscardStaging(filepath.Join(t.TempDir(), "content")); err == nil {
		t.Fatal("discarded a non-staging directory")
	}
}
