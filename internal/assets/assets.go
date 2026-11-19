// Package assets is ratchet's shared, content-addressed store of reusable
// assets (tools, downloaded references, derived data). An asset is produced
// only by a reviewed recipe in an asset milestone; once committed its content
// is immutable and mounted read-only for every later role and check.
//
// Layout under Root (shared by every run of a repository):
//
//	store/<name>-<hash12>/content/   the asset (read-only)
//	store/<name>-<hash12>/recipe.sh  the recipe that produced it
//	staging/                         candidates being built
//	index.json                       recipe hash -> entry (cache across runs)
//	CATALOG.md                       human/agent-readable index
package assets

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Entry describes one committed asset.
type Entry struct {
	Name        string    `json:"name"`
	Purpose     string    `json:"purpose"`
	RecipeHash  string    `json:"recipe_hash"`
	ContentHash string    `json:"content_hash"`
	Size        int64     `json:"size"`
	Dir         string    `json:"dir"` // the content directory
	CreatedAt   time.Time `json:"created_at"`
	Run         string    `json:"run,omitempty"`
	Milestone   int       `json:"milestone,omitempty"`
}

// Store is the shared asset store rooted at Root.
type Store struct{ Root string }

func (s Store) indexPath() string   { return filepath.Join(s.Root, "index.json") }
func (s Store) CatalogPath() string { return filepath.Join(s.Root, "CATALOG.md") }
func (s Store) StagingDir() string  { return filepath.Join(s.Root, "staging") }

// Index returns all committed entries keyed by recipe hash.
func (s Store) Index() (map[string]Entry, error) {
	b, err := os.ReadFile(s.indexPath())
	if errors.Is(err, os.ErrNotExist) {
		return map[string]Entry{}, nil
	}
	if err != nil {
		return nil, err
	}
	idx := map[string]Entry{}
	if err := json.Unmarshal(b, &idx); err != nil {
		return nil, fmt.Errorf("%s: %w", s.indexPath(), err)
	}
	return idx, nil
}

// Lookup returns the committed entry for a recipe, if its content is intact.
func (s Store) Lookup(recipeHash string) (*Entry, bool) {
	idx, err := s.Index()
	if err != nil {
		return nil, false
	}
	e, ok := idx[recipeHash]
	if !ok {
		return nil, false
	}
	if _, err := os.Stat(e.Dir); err != nil {
		return nil, false
	}
	return &e, true
}

// NewStaging creates a fresh, empty directory for a candidate's content.
func (s Store) NewStaging(label string) (string, error) {
	if err := os.MkdirAll(s.StagingDir(), 0o755); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(s.StagingDir(), label+"-")
	if err != nil {
		return "", err
	}
	out := filepath.Join(dir, "content")
	return out, os.Mkdir(out, 0o755)
}

// DiscardStaging removes a staging candidate (the parent of its content dir).
func (s Store) DiscardStaging(contentDir string) error {
	parent := filepath.Dir(contentDir)
	if !within(parent, s.StagingDir()) {
		return fmt.Errorf("refusing to remove %s: not a staging directory", parent)
	}
	makeWritable(parent)
	return os.RemoveAll(parent)
}

// Commit moves a staged candidate into the store, makes it read-only, and
// records it in the index and catalog. If identical content is already
// stored, the candidate is discarded and the existing entry returned.
func (s Store) Commit(e Entry, contentDir, recipeFile string) (*Entry, error) {
	hash, size, err := HashDir(contentDir)
	if err != nil {
		return nil, err
	}
	e.ContentHash, e.Size, e.CreatedAt = hash, size, time.Now().UTC()
	dest := filepath.Join(s.Root, "store", fmt.Sprintf("%s-%s", e.Name, hash[:12]))
	e.Dir = filepath.Join(dest, "content")
	if _, err := os.Stat(e.Dir); err == nil {
		_ = s.DiscardStaging(contentDir)
	} else {
		makeWritable(dest) // a rebuild restores content into an existing entry
		if err := os.MkdirAll(dest, 0o755); err != nil {
			return nil, err
		}
		if err := os.Rename(contentDir, e.Dir); err != nil {
			return nil, err
		}
		_ = s.DiscardStaging(contentDir)
		if err := copyFile(recipeFile, filepath.Join(dest, "recipe.sh")); err != nil {
			return nil, err
		}
		makeReadOnly(dest)
	}
	idx, err := s.Index()
	if err != nil {
		return nil, err
	}
	idx[e.RecipeHash] = e
	if err := writeJSON(s.indexPath(), idx); err != nil {
		return nil, err
	}
	return &e, s.writeCatalog(idx)
}

// Verify re-hashes an entry's content and reports a mismatch.
func Verify(e Entry) error {
	hash, _, err := HashDir(e.Dir)
	if err != nil {
		return fmt.Errorf("asset %s: %w", e.Name, err)
	}
	if hash != e.ContentHash {
		return fmt.Errorf("asset %s at %s was modified (content hash %.12s, expected %.12s)", e.Name, e.Dir, hash, e.ContentHash)
	}
	return nil
}

func (s Store) writeCatalog(idx map[string]Entry) error {
	var es []Entry
	for _, e := range idx {
		es = append(es, e)
	}
	sort.Slice(es, func(i, j int) bool {
		if es[i].Name != es[j].Name {
			return es[i].Name < es[j].Name
		}
		return es[i].CreatedAt.Before(es[j].CreatedAt)
	})
	var b strings.Builder
	b.WriteString("# Asset catalog\n\nAssets built by earlier ratchet runs of this repository. To reuse one in an asset milestone, copy its recipe.sh VERBATIM: an identical recipe is reused instantly instead of being rebuilt.\n\n")
	for _, e := range es {
		fmt.Fprintf(&b, "- **%s** (%s, %.12s): %s\n  recipe: %s\n", e.Name, humanSize(e.Size), e.ContentHash, e.Purpose, filepath.Join(filepath.Dir(e.Dir), "recipe.sh"))
	}
	return writeAtomic(s.CatalogPath(), []byte(b.String()))
}

// HashDir hashes a directory tree: relative paths, types, executable bits,
// file contents and symlink targets. It returns the hash and total file size.
func HashDir(dir string) (string, int64, error) {
	h := sha256.New()
	var size int64
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			t, err := os.Readlink(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(h, "L %s %s\n", rel, t)
		case d.IsDir():
			fmt.Fprintf(h, "D %s\n", rel)
		case info.Mode().IsRegular():
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			fh := sha256.New()
			n, err := io.Copy(fh, f)
			f.Close()
			if err != nil {
				return err
			}
			size += n
			fmt.Fprintf(h, "F %s %v %x\n", rel, info.Mode()&0o111 != 0, fh.Sum(nil))
		default:
			return fmt.Errorf("%s: unsupported file type %s", p, info.Mode().Type())
		}
		return nil
	})
	return hex.EncodeToString(h.Sum(nil)), size, err
}

// HashFile returns the sha256 of a file.
func HashFile(p string) (string, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func makeReadOnly(root string) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if info, err := d.Info(); err == nil {
			_ = os.Chmod(p, info.Mode().Perm()&^0o222)
		}
		return nil
	})
}

// MakeWritable restores owner write permission under root, so a store (or a
// test's temporary directory) can be deleted.
func MakeWritable(root string) { makeWritable(root) }

func makeWritable(root string) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if info, err := d.Info(); err == nil {
			_ = os.Chmod(p, info.Mode().Perm()|0o200)
		}
		return nil
	})
}

func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..")
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// HumanSize formats a byte count.
func HumanSize(n int64) string { return humanSize(n) }

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o644)
}

func writeJSON(p string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(p, append(b, '\n'))
}

func writeAtomic(p string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Manifest is the per-run list of assets a run uses, pinned by content hash.
type Manifest struct {
	Assets []Entry `json:"assets"`
}

// LoadManifest reads a manifest; a missing file is an empty manifest.
func LoadManifest(p string) (*Manifest, error) {
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return &Manifest{}, nil
	}
	if err != nil {
		return nil, err
	}
	var m Manifest
	return &m, json.Unmarshal(b, &m)
}

// Save writes the manifest as JSON and a markdown summary next to it.
func (m *Manifest) Save(jsonPath, mdPath, viewDir string) error {
	if err := writeJSON(jsonPath, m); err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("# Assets available to this run\n\nRead-only. Use them at the paths below; never copy them into the working directory.\n\n")
	if len(m.Assets) == 0 {
		b.WriteString("(none yet)\n")
	}
	for _, e := range m.Assets {
		fmt.Fprintf(&b, "- **%s** at `%s` (%s): %s\n", e.Name, filepath.Join(viewDir, e.Name), humanSize(e.Size), e.Purpose)
	}
	return writeAtomic(mdPath, []byte(b.String()))
}

// Get returns the named asset.
func (m *Manifest) Get(name string) (*Entry, bool) {
	for i := range m.Assets {
		if m.Assets[i].Name == name {
			return &m.Assets[i], true
		}
	}
	return nil, false
}
