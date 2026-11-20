package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nicois/ratchet/internal/config"
	"github.com/nicois/ratchet/internal/spec"
)

// maxHygiene caps the deliverable clean-ups one curation pass may ask for.
const maxHygiene = 3

// curateDue reports whether a curation pass should run before the next plan.
func (r *Run) curateDue() bool {
	return r.S.CuratePending || LoadSettings(r.P).CurateRequested
}

// stepCurate tidies the files every agent reads: it rewrites the dead ends
// and the resources index, closes concerns that no longer apply, and lists
// deliverable clean-ups for the planner (it cannot edit deliverables: those
// change only through reviewed milestones). The previous versions are kept
// under curation/NNN/. Like a direction review it never stops the run: an
// unusable pass is logged and planning carries on.
func (r *Run) stepCurate(ctx context.Context) error {
	n := r.S.Curations + 1
	d := r.baseData()
	d.FilesystemNote = r.fsNote(config.RoleCurator)
	d.Milestones = r.milestoneSummary()
	d.Delivered = r.delivered()
	d.CurationN, d.MaxHygiene = n, maxHygiene

	openIDs := map[int]bool{}
	var ids []string
	for _, c := range r.openConcerns() {
		openIDs[c.ID] = true
		ids = append(ids, fmt.Sprintf("C%d", c.ID))
	}
	seed := map[string]string{outDeadEnds: r.P.DeadEnds(), outResources: r.P.Resources()}
	var parsed *spec.Curation
	out, err := r.invokeValidated(ctx, config.RoleCurator, filepath.Join(r.P.CurationDir(n), "prompt.md"), d, seed, func(out string) error {
		c, perr := spec.ParseCuration(readFile(filepath.Join(out, outCuration)), maxHygiene)
		errs := []error{perr}
		for id := range c.Close {
			if !openIDs[id] {
				errs = append(errs, fmt.Errorf("C%d is not an open concern (open: %s)", id, strings.Join(ids, ", ")))
			}
		}
		if de := strings.TrimSpace(readFile(filepath.Join(out, outDeadEnds))); !strings.HasPrefix(de, "# Dead ends") {
			errs = append(errs, fmt.Errorf("%s must keep its \"# Dead ends\" heading and first line", filepath.Join(out, outDeadEnds)))
		}
		if !nonEmpty(filepath.Join(out, outResources)) {
			errs = append(errs, fmt.Errorf("%s is missing or empty", filepath.Join(out, outResources)))
		}
		parsed = c
		return errors.Join(errs...)
	})
	if ctx.Err() != nil {
		return ctx.Err() // interrupted: the pass reruns next time
	}
	if dec := (*Declined)(nil); errors.As(err, &dec) {
		return err // the trigger is kept, so a fallback model reruns the pass
	}
	r.S.CuratePending = false
	_ = UpdateSettings(r.P, func(s *Settings) { s.CurateRequested = false })
	if err != nil {
		r.ledger("curate-failed", "the curator produced no usable output; nothing was changed and planning continues: "+err.Error())
		return r.save()
	}

	// Keep what is about to be replaced, then install the new versions.
	arch := r.P.CurationDir(n)
	if err := os.MkdirAll(arch, 0o755); err != nil {
		return err
	}
	for src, name := range map[string]string{
		r.P.DeadEnds(): "DEAD_ENDS.before.md", r.P.Resources(): "RESOURCES.before.md", r.P.Concerns(): "concerns.before.json",
	} {
		if err := copyFile(src, filepath.Join(arch, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	before := map[string]int{"dead ends": lineCount(r.P.DeadEnds()), "resources": lineCount(r.P.Resources())}
	if err := collect(out, map[string]string{
		outDeadEnds: r.P.DeadEnds(), outResources: r.P.Resources(), outCuration: filepath.Join(arch, outCuration),
	}); err != nil {
		return err
	}
	closed, err := r.closeConcerns(fmt.Sprintf("curator %d", n), parsed.Close)
	if err != nil {
		return err
	}
	r.S.Curations, r.S.Hygiene = n, parsed.Hygiene

	sort.Ints(closed)
	var cl []string
	for _, id := range closed {
		cl = append(cl, fmt.Sprintf("C%d", id))
	}
	detail := fmt.Sprintf("dead ends %d→%d lines, resources %d→%d lines; closed concerns: %s; clean-ups for the planner: %d",
		before["dead ends"], lineCount(r.P.DeadEnds()), before["resources"], lineCount(r.P.Resources()),
		orNone(strings.Join(cl, ", ")), len(parsed.Hygiene))
	if len(parsed.Hygiene) > 0 {
		detail += " (" + strings.Join(parsed.Hygiene, "; ") + ")"
	}
	r.ledger("curated", detail+". Previous versions: "+arch)
	return r.save()
}

func lineCount(path string) int {
	s := strings.TrimRight(readFile(path), "\n")
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
