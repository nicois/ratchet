package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nicois/ratchet/internal/config"
	"github.com/nicois/ratchet/internal/spec"
)

// The checks below are what ratchet applies to a role's output directory
// once the agent stops. They are shared with `ratchet tool validate`, which
// an agent calls while it still has its context, so a format problem costs
// it seconds instead of a fresh retry. None of them writes anything.

// checkAssessorOut validates an assessor's GOAL.md and RESOURCES.md.
func (r *Run) checkAssessorOut(out string) error {
	var errs []string
	res, goal := filepath.Join(out, outResources), filepath.Join(out, outGoal)
	if !nonEmpty(res) {
		errs = append(errs, res+" is missing or empty")
	}
	if err := validateGoal(readFile(goal)); err != nil {
		errs = append(errs, goal+": "+err.Error())
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// checkPlannerOut validates a planner's files. parsed is the milestone spec
// when the planner committed to one; asked is what ASSESSMENTS.md
// commissions. It does not run the spec's checks (see redFirst).
func (r *Run) checkPlannerOut(out string) (parsed *spec.Milestone, asked *spec.AssessmentRequest, errs []string) {
	roundsLeft := max(0, r.Cfg.Limits.AssessmentRounds-r.S.AssessRounds)
	if err := spec.ValidateState(readFile(filepath.Join(out, outState)), r.Cfg.Limits.MaxStateLines); err != nil {
		errs = append(errs, err.Error())
	}
	if err := validateConcerns(out); err != nil {
		errs = append(errs, err.Error())
	}
	var aerr error
	if asked, aerr = r.validateAssessments(out); aerr != nil {
		errs = append(errs, aerr.Error())
	}
	committed := nonEmpty(filepath.Join(out, outSpec)) || nonEmpty(filepath.Join(out, outDone)) || nonEmpty(filepath.Join(out, outEscalate))
	switch {
	case asked.Has(spec.AssessOneOff):
		// A one-off is a question to settle BEFORE committing.
		if roundsLeft == 0 {
			errs = append(errs, fmt.Sprintf("ASSESSMENTS.md commissions a one-off assessment, but this milestone has used its %d assessment round(s): remove the one-offs and plan with what is established (if a fact is still unknown, establishing it is the milestone)", r.Cfg.Limits.AssessmentRounds))
		}
		if committed {
			errs = append(errs, "ASSESSMENTS.md commissions a one-off assessment, which settles a question BEFORE you commit, but you also wrote a spec, DONE.md or ESCALATE.md. Either empty those (ratchet runs the one-offs and calls you again with the results) or drop the one-offs")
		}
		if asked.Has(spec.AssessMilestone) {
			errs = append(errs, "a milestone assessment attaches to the spec you write; commission it in the round that writes the spec, not alongside one-off questions")
		}
	case nonEmpty(filepath.Join(out, outDone)) || nonEmpty(filepath.Join(out, outEscalate)):
		if asked.Has(spec.AssessMilestone) {
			errs = append(errs, "a milestone assessment attaches to a milestone spec; you wrote DONE.md or ESCALATE.md instead, so remove it")
		}
	default:
		p := filepath.Join(out, outSpec)
		m, err := r.parseMilestone(readFile(p), r.S.Milestone)
		if err != nil {
			errs = append(errs, p+": "+err.Error())
		}
		if err := spec.ValidateRoadmap(readFile(filepath.Join(out, outRoadmap)), roadmapMaxItems); err != nil {
			errs = append(errs, err.Error())
		}
		if m != nil && m.Deliverables > r.Cfg.Limits.MaxDeliverables {
			errs = append(errs, fmt.Sprintf("## Deliverable lists %d items; the limit is %d. A milestone must be small enough for one worker in %d minutes: split it and plan only the first piece now", m.Deliverables, r.Cfg.Limits.MaxDeliverables, int(r.Cfg.Roles[config.RoleWorker].MaxTime.Minutes())))
		}
		if m != nil && m.Kind == spec.KindAsset {
			if man, merr := r.manifest(); merr == nil {
				if _, exists := man.Get(m.Asset); exists {
					errs = append(errs, fmt.Sprintf("asset %q already exists in this run and assets are immutable; choose a new name (e.g. %s-v2)", m.Asset, m.Asset))
				}
			}
		}
		parsed = m
	}
	return parsed, asked, errs
}

// checkReviewerOut validates a reviewer's review.md and CONCERNS.md.
func checkReviewerOut(out string) (*spec.Review, error) {
	rev, err := spec.ParseReview(readFile(filepath.Join(out, outReview)))
	if cerr := validateConcerns(out); cerr != nil {
		err = errors.Join(err, cerr)
	}
	return rev, err
}

// checkDirectionOut validates a direction review's DIRECTION.md.
func (r *Run) checkDirectionOut(out string) (*spec.Direction, error) {
	text := readFile(filepath.Join(out, outDirection))
	parsed, err := spec.ParseDirection(text)
	if len(r.openConcerns()) > 0 && spec.Section(text, "Concerns reviewed") == "" {
		err = errors.Join(err, errors.New("there are open concerns but section \"## Concerns reviewed\" is missing: give one line per concern, `- C<n>: addressed|open - <why>`"))
	}
	return parsed, err
}

// checkCuratorOut validates a curator's CURATION.md, DEAD_ENDS.md and
// RESOURCES.md.
func (r *Run) checkCuratorOut(out string) (*spec.Curation, error) {
	openIDs := map[int]bool{}
	var ids []string
	for _, c := range r.openConcerns() {
		openIDs[c.ID] = true
		ids = append(ids, fmt.Sprintf("C%d", c.ID))
	}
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
	return c, errors.Join(errs...)
}

// ValidatedRoles are the roles whose output `ratchet tool validate` checks.
var ValidatedRoles = config.ValidatedRoles

// ValidateOutput applies the checks ratchet will apply to role's output
// directory out when the agent stops, and returns the problems found (nil
// if none). It never writes. note describes what is checked only later,
// e.g. the planner's checks being run before the work.
func (r *Run) ValidateOutput(role, out string) (note string, err error) {
	if !slices.Contains(ValidatedRoles, role) {
		return "", fmt.Errorf("role %q has no output validation (validated roles: %s)", role, strings.Join(ValidatedRoles, ", "))
	}
	if fi, serr := os.Stat(out); serr != nil || !fi.IsDir() {
		return "", fmt.Errorf("output directory %s does not exist", out)
	}
	if nonEmpty(filepath.Join(out, "DECLINED.md")) {
		return "DECLINED.md is present: ratchet will treat this as a decline and stop for a human, whatever the other files say.", nil
	}
	switch role {
	case config.RoleAssessor:
		return "", r.checkAssessorOut(out)
	case config.RolePlanner:
		parsed, _, errs := r.checkPlannerOut(out)
		if parsed != nil {
			note = "When you stop, ratchet also runs the spec's checks once before any work: each must FAIL then, unless its line ends with `# green: <why>`."
		}
		if len(errs) > 0 {
			return note, errors.New(strings.Join(errs, "; "))
		}
		return note, nil
	case config.RoleReviewer:
		_, err := checkReviewerOut(out)
		return "", err
	case config.RoleDirection:
		_, err := r.checkDirectionOut(out)
		return "", err
	case config.RoleCurator:
		_, err := r.checkCuratorOut(out)
		return "", err
	}
	return "", fmt.Errorf("role %q has no output validation (validated roles: %s)", role, strings.Join(ValidatedRoles, ", "))
}
