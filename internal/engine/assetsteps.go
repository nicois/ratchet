package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nicois/ratchet/internal/assets"
	"github.com/nicois/ratchet/internal/gitx"
	"github.com/nicois/ratchet/internal/sandbox"
	"github.com/nicois/ratchet/internal/spec"
)

// Output file names an asset-milestone worker writes into its OutDir.
const (
	outRecipe  = "recipe.sh"
	outPurpose = "PURPOSE"
)

func (r *Run) store() assets.Store { return assets.Store{Root: r.P.AssetsRoot()} }

func (r *Run) isAssetMilestone() bool { return r.S.MilestoneKind == spec.KindAsset }

func (r *Run) manifest() (*assets.Manifest, error) { return assets.LoadManifest(r.P.Manifest()) }

func (r *Run) saveManifest(m *assets.Manifest) error {
	return m.Save(r.P.Manifest(), r.P.AssetsDoc(), r.P.AssetsView())
}

// assetEnv is exported to agents, checks and recipes.
func (r *Run) assetEnv() []string { return []string{"RATCHET_ASSETS=" + r.P.AssetsView()} }

// setView points $RATCHET_ASSETS/<name> at dir ("" removes it).
func (r *Run) setView(name, dir string) error {
	if err := os.MkdirAll(r.P.AssetsView(), 0o755); err != nil {
		return err
	}
	link := filepath.Join(r.P.AssetsView(), name)
	if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if dir == "" {
		return nil
	}
	return os.Symlink(dir, link)
}

// syncAssets verifies every pinned asset is intact and rebuilds the view.
// Called before a run continues, so tampering or a wiped store is caught
// before any agent relies on it.
func (r *Run) syncAssets() error {
	m, err := r.manifest()
	if err != nil {
		return err
	}
	if err := r.saveManifest(m); err != nil {
		return err
	}
	for _, e := range m.Assets {
		if err := assets.Verify(e); err != nil {
			return fmt.Errorf("%w; rebuild it with `ratchet assets rebuild`", err)
		}
		if err := r.setView(e.Name, e.Dir); err != nil {
			return err
		}
	}
	return nil
}

// assetsList renders the run's assets for prompts.
func (r *Run) assetsList() string {
	m, err := r.manifest()
	if err != nil || len(m.Assets) == 0 {
		return "(none yet)"
	}
	var b strings.Builder
	for _, e := range m.Assets {
		fmt.Fprintf(&b, "- %s at %s (%s): %s\n", e.Name, filepath.Join(r.P.AssetsView(), e.Name), assets.HumanSize(e.Size), e.Purpose)
	}
	return strings.TrimRight(b.String(), "\n")
}

// discardCandidate drops an unaccepted asset candidate and its view link.
func (r *Run) discardCandidate() {
	if r.S.Candidate == "" {
		return
	}
	if !r.S.CandidateReused {
		_ = r.store().DiscardStaging(r.S.Candidate)
	}
	if m, err := r.manifest(); err == nil {
		if _, pinned := m.Get(r.S.MilestoneAsset); !pinned {
			_ = r.setView(r.S.MilestoneAsset, "")
		}
	}
	r.S.Candidate, r.S.CandidateRecipeHash, r.S.CandidateReused = "", "", false
}

// buildAsset produces the candidate for an asset milestone from the worker's
// recipe: reused from the shared store if an identical recipe was built
// before, otherwise run by ratchet in a sandbox whose only writable path is
// $OUT. It returns a markdown report for the checks file, and whether the
// build succeeded.
func (r *Run) buildAsset(ctx context.Context) (string, bool, error) {
	n, a := r.S.Milestone, r.S.Attempt
	r.discardCandidate()
	recipe := r.P.Recipe(n, a)
	if !nonEmpty(recipe) {
		return "## Recipe\nFAIL: the worker wrote no recipe.sh\n", false, nil
	}
	rh, err := assets.HashFile(recipe)
	if err != nil {
		return "", false, err
	}
	st := r.store()
	if e, ok := st.Lookup(rh); ok {
		if err := assets.Verify(*e); err == nil {
			r.S.Candidate, r.S.CandidateRecipeHash, r.S.CandidateReused = e.Dir, rh, true
			r.logf("asset %s: identical recipe already built; reusing %s", r.S.MilestoneAsset, e.Dir)
			return fmt.Sprintf("## Recipe\npass: identical recipe already in the shared store; reused %s (content %.12s)\n", e.Dir, e.ContentHash), true, r.setView(r.S.MilestoneAsset, e.Dir)
		}
	}
	staging, err := st.NewStaging(r.S.MilestoneAsset)
	if err != nil {
		return "", false, err
	}
	var wrap func([]string) ([]string, error)
	if sandbox.Enabled(r.Cfg.Sandbox) {
		spec := r.sandboxSpec("recipe", "", staging)
		wrap = sandbox.Wrapper(r.Cfg.Sandbox, spec)
	}
	r.logf("building asset %s from its recipe (limit %s)", r.S.MilestoneAsset, r.Cfg.Limits.RecipeTimeout.Duration)
	env := append(r.assetEnv(), "OUT="+staging)
	rs, pass := RunChecks(ctx, r.S.Workdir, []string{"bash " + shellQuote(recipe)}, r.Cfg.Limits.RecipeTimeout.Duration, wrap, env...)
	r.echoChecks("recipe", rs)
	_ = os.WriteFile(filepath.Join(r.P.Logs(), fmt.Sprintf("m%03d-a%d-recipe.log", n, a)), []byte(rs[0].Output), 0o644)
	if r.S.Git {
		r.repairGitMarker("recipe")
		if dirty, _ := gitx.Dirty(r.S.Workdir); dirty {
			_ = gitx.ResetHard(r.S.Workdir, "HEAD")
			r.ledger("violation", "the recipe modified the work tree; changes discarded")
		}
	}
	if !pass {
		_ = st.DiscardStaging(staging)
		return fmt.Sprintf("## Recipe\nFAIL: recipe exited %d\n\n```\n%s\n```\n", rs[0].ExitCode, strings.TrimRight(rs[0].Output, "\n")), false, nil
	}
	if empty, _ := isEmptyDir(staging); empty {
		_ = st.DiscardStaging(staging)
		return "## Recipe\nFAIL: the recipe succeeded but put nothing in $OUT\n", false, nil
	}
	r.S.Candidate, r.S.CandidateRecipeHash = staging, rh
	return fmt.Sprintf("## Recipe\npass: built into %s\n", staging), true, r.setView(r.S.MilestoneAsset, staging)
}

// assetReport describes a candidate for the reviewer (in place of a diff).
func (r *Run) assetReport() string {
	n, a := r.S.Milestone, r.S.Attempt
	var b strings.Builder
	fmt.Fprintf(&b, "# Asset candidate: %s\n\nPurpose: %s\n\nVisible to checks and later roles at: %s\n\n", r.S.MilestoneAsset, strings.TrimSpace(readFile(r.P.Purpose(n, a))), filepath.Join(r.P.AssetsView(), r.S.MilestoneAsset))
	fmt.Fprintf(&b, "## recipe.sh\n```bash\n%s\n```\n\n", strings.TrimRight(readFile(r.P.Recipe(n, a)), "\n"))
	if r.S.Candidate == "" {
		b.WriteString("## Content\n(no content: the build failed; see the checks file)\n")
		return b.String()
	}
	if r.S.CandidateReused {
		b.WriteString("This content was reused from the shared store (an identical recipe was built and reviewed before).\n\n")
	}
	hash, size, _ := assets.HashDir(r.S.Candidate)
	fmt.Fprintf(&b, "## Content (%s, hash %.12s)\n", assets.HumanSize(size), hash)
	var files []string
	_ = filepath.WalkDir(r.S.Candidate, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(r.S.Candidate, p)
		info, _ := d.Info()
		files = append(files, fmt.Sprintf("- %s (%s)", rel, assets.HumanSize(info.Size())))
		return nil
	})
	sort.Strings(files)
	if len(files) > 200 {
		files = append(files[:200], fmt.Sprintf("- … and %d more", len(files)-200))
	}
	b.WriteString(strings.Join(files, "\n") + "\n")
	return b.String()
}

// acceptAsset commits the candidate to the shared store and pins it.
func (r *Run) acceptAsset() (string, error) {
	n, a := r.S.Milestone, r.S.Attempt
	st := r.store()
	var e *assets.Entry
	if r.S.CandidateReused {
		got, ok := st.Lookup(r.S.CandidateRecipeHash)
		if !ok {
			return "", fmt.Errorf("reused asset for %s vanished from the store", r.S.MilestoneAsset)
		}
		e = got
	} else {
		var err error
		e, err = st.Commit(assets.Entry{
			Name: r.S.MilestoneAsset, Purpose: strings.TrimSpace(readFile(r.P.Purpose(n, a))),
			RecipeHash: r.S.CandidateRecipeHash, Run: r.S.ID, Milestone: n,
		}, r.S.Candidate, r.P.Recipe(n, a))
		if err != nil {
			return "", err
		}
	}
	pinned := *e
	pinned.Name = r.S.MilestoneAsset // a reused entry may carry another run's name
	if p := strings.TrimSpace(readFile(r.P.Purpose(n, a))); p != "" {
		pinned.Purpose = p
	}
	m, err := r.manifest()
	if err != nil {
		return "", err
	}
	m.Assets = append(m.Assets, pinned)
	if err := r.saveManifest(m); err != nil {
		return "", err
	}
	if err := r.setView(pinned.Name, pinned.Dir); err != nil {
		return "", err
	}
	r.S.Candidate, r.S.CandidateRecipeHash, r.S.CandidateReused = "", "", false
	return fmt.Sprintf("asset %s pinned (content %.12s, %s)", pinned.Name, pinned.ContentHash, assets.HumanSize(pinned.Size)), nil
}

// RebuildAssets re-runs the recipes of pinned assets whose content is
// missing, installing them only if the rebuilt content hashes identically.
func (r *Run) RebuildAssets(ctx context.Context) ([]string, error) {
	m, err := r.manifest()
	if err != nil {
		return nil, err
	}
	var report []string
	st := r.store()
	for _, e := range m.Assets {
		if assets.Verify(e) == nil {
			report = append(report, e.Name+": intact")
			continue
		}
		recipe := filepath.Join(filepath.Dir(e.Dir), "recipe.sh")
		if _, err := os.Stat(recipe); err != nil {
			// The store copy went with the content; use the run's own copy.
			recipe = r.P.Recipe(e.Milestone, 1)
			for a := 1; a < 20; a++ {
				if h, _ := assets.HashFile(r.P.Recipe(e.Milestone, a)); h == e.RecipeHash {
					recipe = r.P.Recipe(e.Milestone, a)
					break
				}
			}
		}
		if h, _ := assets.HashFile(recipe); h != e.RecipeHash {
			return report, fmt.Errorf("asset %s: its recipe is no longer available; cannot rebuild", e.Name)
		}
		staging, err := st.NewStaging(e.Name)
		if err != nil {
			return report, err
		}
		var wrap func([]string) ([]string, error)
		if sandbox.Enabled(r.Cfg.Sandbox) {
			wrap = sandbox.Wrapper(r.Cfg.Sandbox, r.sandboxSpec("recipe", "", staging))
		}
		rs, pass := RunChecks(ctx, r.S.Workdir, []string{"bash " + shellQuote(recipe)}, r.Cfg.Limits.RecipeTimeout.Duration, wrap, append(r.assetEnv(), "OUT="+staging)...)
		if !pass {
			_ = st.DiscardStaging(staging)
			return report, fmt.Errorf("asset %s: recipe failed (exit %d): %s", e.Name, rs[0].ExitCode, rs[0].Output)
		}
		hash, _, err := assets.HashDir(staging)
		if err != nil {
			return report, err
		}
		if hash != e.ContentHash {
			_ = st.DiscardStaging(staging)
			return report, fmt.Errorf("asset %s: rebuilt content differs (hash %.12s, pinned %.12s); the recipe is not reproducible, so a human must decide", e.Name, hash, e.ContentHash)
		}
		if _, err := st.Commit(e, staging, recipe); err != nil {
			return report, err
		}
		report = append(report, e.Name+": rebuilt, hash matches")
	}
	return report, r.syncAssets()
}

func isEmptyDir(d string) (bool, error) {
	es, err := os.ReadDir(d)
	return len(es) == 0, err
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
