package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nicois/ratchet/internal/gitx"
	"github.com/nicois/ratchet/internal/sandbox"
	"github.com/nicois/ratchet/internal/spec"
)

// An assessment is an observation the planner commissions but never makes
// itself: a read-only command ratchet runs, captures and records, so a fact
// the plan rests on (a hash, an offset, a byte count) is measured instead of
// recalled. The planner stays unable to execute anything; ratchet runs the
// probe with the checks' runner in a read-only profile.
//
// An assessment is not a check. A check gates acceptance; an assessment
// informs the next plan and may have no verdict at all. Its output never
// reaches the milestone reviewer.

// maxAssessments is how many assessments one planner output may commission;
// maxStanding caps the standing ones active at once.
const (
	maxAssessments = 3
	maxStanding    = 5
)

// Assessment statuses.
const (
	AssessPending   = "pending"   // one-off or milestone: not run yet
	AssessAnswered  = "answered"  // one-off or milestone: has a result for a planner to weigh
	AssessActive    = "active"    // standing: re-run before every planning round
	AssessStale     = "stale"     // standing: its premise changed; no longer run
	AssessClosed    = "closed"    // a planner committed a plan having seen it
	AssessCancelled = "cancelled" // by a planner or a human
)

// Assessment is one entry of assessments.json.
type Assessment struct {
	ID       int      `json:"id"`
	Kind     string   `json:"kind"` // spec.AssessOneOff|AssessStanding|AssessMilestone
	Question string   `json:"question"`
	Command  string   `json:"command"`
	Selftest string   `json:"selftest,omitempty"`
	Inputs   []string `json:"inputs,omitempty"`
	Origin   string   `json:"origin"` // "planner" or "human"
	// Milestone is the one being planned when it was commissioned (for a
	// milestone assessment, the one it is attached to).
	Milestone int       `json:"milestone"`
	Raised    time.Time `json:"raised"`
	Status    string    `json:"status"`
	// GoalHash and InputHashes are the goal and inputs it was commissioned
	// against: if either changes, its premise may no longer hold.
	GoalHash    string            `json:"goal_hash,omitempty"`
	InputHashes map[string]string `json:"input_hashes,omitempty"`
	StaleAt     int               `json:"stale_at,omitempty"` // milestone being planned when it went stale
	Runs        int               `json:"runs"`
	Last        *AssessmentResult `json:"last,omitempty"`
	ClosedBy    string            `json:"closed_by,omitempty"`
	Note        string            `json:"note,omitempty"`
}

// AssessmentResult is one run of an assessment.
type AssessmentResult struct {
	At        time.Time     `json:"at"`
	Milestone int           `json:"milestone"`
	Attempt   int           `json:"attempt"`
	ExitCode  int           `json:"exit_code"`
	TimedOut  bool          `json:"timed_out,omitempty"`
	Duration  time.Duration `json:"duration"`
	Output    string        `json:"output"`
	// SelftestExit is nil when the assessment has no selftest.
	SelftestExit   *int   `json:"selftest_exit,omitempty"`
	SelftestOutput string `json:"selftest_output,omitempty"`
	// Changed marks a standing assessment whose exit code differs from its
	// previous run.
	Changed bool `json:"changed,omitempty"`
	// Tainted says what the probe modified (and ratchet undid), if anything.
	Tainted string            `json:"tainted,omitempty"`
	Inputs  map[string]string `json:"inputs,omitempty"` // input hashes when it ran
}

func (p Paths) Assessments() string   { return filepath.Join(p.Dir, "assessments.json") }
func (p Paths) AssessmentLog() string { return filepath.Join(p.Dir, "assessments.log.md") }
func (p Paths) AttemptAssessments(n, a int) string {
	return filepath.Join(p.AttemptDir(n, a), "assessments.md")
}

// Assessments returns every assessment, in ID order.
func (r *Run) Assessments() ([]Assessment, error) {
	b, err := os.ReadFile(r.P.Assessments())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var as []Assessment
	return as, json.Unmarshal(b, &as)
}

func (r *Run) saveAssessments(as []Assessment) error {
	b, err := json.MarshalIndent(as, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(r.P.Assessments(), append(b, '\n'))
}

// live reports whether an assessment can still run or inform a planner.
func (a Assessment) live() bool {
	switch a.Status {
	case AssessPending, AssessAnswered, AssessActive:
		return true
	}
	return false
}

// Line is a one-line summary for status and ledgers.
func (a Assessment) Line() string {
	res := "not run yet"
	if l := a.Last; l != nil {
		res = fmt.Sprintf("exit %d at m%03d", l.ExitCode, l.Milestone)
		if l.SelftestExit != nil && *l.SelftestExit != 0 {
			res += ", selftest FAILED"
		}
	}
	return fmt.Sprintf("A%d [%s, %s] (%s, m%03d): %s — %s", a.ID, a.Kind, a.Status, a.Origin, a.Milestone, a.Question, res)
}

// parseAssessments reads a role's optional ASSESSMENTS.md.
func parseAssessments(out string) (*spec.AssessmentRequest, error) {
	return spec.ParseAssessments(readFile(filepath.Join(out, outAssessments)), maxAssessments)
}

// validateAssessments parses a planner's ASSESSMENTS.md and checks it
// against the registry: cancellations name live assessments, and the
// standing ones stay within maxStanding.
func (r *Run) validateAssessments(out string) (*spec.AssessmentRequest, error) {
	req, err := parseAssessments(out)
	var errs []string
	if err != nil {
		errs = append(errs, err.Error())
	}
	as, _ := r.Assessments()
	byID := map[int]Assessment{}
	standing := 0
	for _, a := range as {
		byID[a.ID] = a
		if a.Kind == spec.AssessStanding && a.Status == AssessActive {
			standing++
		}
	}
	ids := make([]int, 0, len(req.Cancel))
	for id := range req.Cancel {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	for _, id := range ids {
		a, ok := byID[id]
		switch {
		case !ok:
			errs = append(errs, fmt.Sprintf("## Cancel names A%d, which does not exist", id))
		case !a.live():
			errs = append(errs, fmt.Sprintf("## Cancel names A%d, which is already %s", id, a.Status))
		case a.Kind == spec.AssessStanding:
			standing--
		}
	}
	for _, it := range req.New {
		if it.Kind == spec.AssessStanding {
			standing++
		}
	}
	if standing > maxStanding {
		errs = append(errs, fmt.Sprintf("that would leave %d standing assessments active; at most %d. Cancel one that no longer earns its cost (## Cancel: - A<n>: <why>)", standing, maxStanding))
	}
	if len(errs) > 0 {
		return req, errors.New(strings.Join(errs, "; "))
	}
	return req, nil
}

// registerAssessments records new assessments and returns their IDs.
func (r *Run) registerAssessments(origin string, items []spec.AssessmentItem) ([]int, error) {
	if len(items) == 0 {
		return nil, nil
	}
	as, err := r.Assessments()
	if err != nil {
		return nil, err
	}
	next := 1
	for _, a := range as {
		if a.ID >= next {
			next = a.ID + 1
		}
	}
	var ids []int
	for _, it := range items {
		a := Assessment{ID: next, Kind: it.Kind, Question: it.Question, Command: it.Command, Selftest: it.Selftest,
			Inputs: it.Inputs, Origin: origin, Milestone: r.S.Milestone, Raised: time.Now().UTC(),
			Status: AssessPending, GoalHash: fileHash(r.P.Goal())}
		if a.Kind == spec.AssessStanding {
			a.Status = AssessActive
			a.InputHashes = r.inputHashes(a.Inputs)
		}
		next++
		as = append(as, a)
		ids = append(ids, a.ID)
		r.ledger("assessment", fmt.Sprintf("A%d [%s] from the %s: %s", a.ID, a.Kind, origin, a.Question))
	}
	return ids, r.saveAssessments(as)
}

// cancelAssessments cancels the live assessments in why (ID -> reason).
func (r *Run) cancelAssessments(by string, why map[int]string) error {
	if len(why) == 0 {
		return nil
	}
	as, err := r.Assessments()
	if err != nil {
		return err
	}
	for i := range as {
		note, ok := why[as[i].ID]
		if !ok || !as[i].live() {
			continue
		}
		as[i].Status, as[i].ClosedBy, as[i].Note = AssessCancelled, by, note
		r.ledger("assessment-cancelled", fmt.Sprintf("A%d cancelled by %s: %s", as[i].ID, by, note))
	}
	return r.saveAssessments(as)
}

// closeWeighed closes what a planner has now built a plan on: every
// answered one-off (each was in its briefing), and milestone assessments
// attached to earlier milestones.
func (r *Run) closeWeighed(by string) error {
	as, err := r.Assessments()
	if err != nil || len(as) == 0 {
		return err
	}
	changed := false
	for i := range as {
		a := &as[i]
		switch {
		case a.Kind == spec.AssessOneOff && a.Status == AssessAnswered,
			a.Kind == spec.AssessMilestone && a.live() && a.Milestone < r.S.Milestone:
			a.Status, a.ClosedBy = AssessClosed, by
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return r.saveAssessments(as)
}

func (r *Run) inputHashes(paths []string) map[string]string {
	if len(paths) == 0 {
		return nil
	}
	out := map[string]string{}
	for _, p := range paths {
		out[p] = fileHash(filepath.Join(r.S.Workdir, p))
	}
	return out
}

// staleness says why an assessment's premise may no longer hold: the goal
// changed since it was commissioned, or an input it assumes changed since
// it was commissioned (standing) or since it last ran (others).
func (r *Run) staleness(a Assessment) string {
	if a.GoalHash != "" && fileHash(r.P.Goal()) != a.GoalHash {
		return "the goal changed since it was commissioned"
	}
	base, since := a.InputHashes, "it was commissioned"
	if a.Kind != spec.AssessStanding {
		base, since = nil, "it ran"
		if a.Last != nil {
			base = a.Last.Inputs
		}
	}
	var changed []string
	for p, h := range base {
		if fileHash(filepath.Join(r.S.Workdir, p)) != h {
			changed = append(changed, p)
		}
	}
	if len(changed) > 0 {
		sort.Strings(changed)
		return fmt.Sprintf("input %s changed since %s", strings.Join(changed, ", "), since)
	}
	return ""
}

// assessWrapper confines a probe: the checks' runner and profile, with the
// working directory read-only. A probe that could write would let the
// planner do a worker's job by proxy.
func (r *Run) assessWrapper() func([]string) ([]string, error) {
	if !sandbox.Enabled(r.Cfg.Sandbox) {
		return nil
	}
	return sandbox.Wrapper(r.Cfg.Sandbox, r.sandboxSpec("assess", ""))
}

// AssessmentArgv is the command ratchet runs for an assessment.
func (r *Run) AssessmentArgv(a Assessment) ([]string, error) {
	argv := []string{"bash", "-c", a.Command}
	if w := r.assessWrapper(); w != nil {
		return w(argv)
	}
	return argv, nil
}

// probe runs one assessment (selftest first) within timeout.
func (r *Run) probe(ctx context.Context, a Assessment, timeout time.Duration) AssessmentResult {
	res := AssessmentResult{At: time.Now().UTC(), Milestone: r.S.Milestone, Attempt: r.S.Attempt}
	wrap, env := r.assessWrapper(), r.checkEnv()
	start := time.Now()
	if a.Selftest != "" {
		st := runCheck(ctx, r.S.Workdir, a.Selftest, timeout, wrap, env)
		code := st.ExitCode
		res.SelftestExit, res.SelftestOutput = &code, st.Output
		timeout -= st.Duration
		if timeout < time.Second {
			timeout = time.Second
		}
	}
	c := runCheck(ctx, r.S.Workdir, a.Command, timeout, wrap, env)
	res.ExitCode, res.TimedOut, res.Output = c.ExitCode, c.TimedOut, c.Output
	res.Duration = time.Since(start)
	if a.Last != nil && a.Kind == spec.AssessStanding && a.Last.ExitCode != res.ExitCode {
		res.Changed = true
	}
	// Under the sandbox a probe cannot write; without it, undo and say so.
	if r.S.Git {
		if dirty, _ := gitx.Dirty(r.S.Workdir); dirty {
			res.Tainted = "it modified the working tree (ratchet discarded the changes)"
		}
	}
	r.guardReadOnly(fmt.Sprintf("assessment A%d", a.ID))
	res.Inputs = r.inputHashes(a.Inputs)
	return res
}

// runAssessments runs the assessments pick selects, within budget (0 = no
// cap beyond check_timeout each), records the results and returns the IDs
// left unrun because the budget ran out.
func (r *Run) runAssessments(ctx context.Context, pick func(Assessment) bool, budget time.Duration) ([]int, error) {
	as, err := r.Assessments()
	if err != nil {
		return nil, err
	}
	var deadline time.Time
	if budget > 0 {
		deadline = time.Now().Add(budget)
	}
	var skipped []int
	ran := false
	for i := range as {
		a := &as[i]
		if !pick(*a) {
			continue
		}
		timeout := r.Cfg.Limits.CheckTimeout.Duration
		if !deadline.IsZero() {
			left := time.Until(deadline)
			if left < time.Second {
				skipped = append(skipped, a.ID)
				continue
			}
			if left < timeout {
				timeout = left
			}
		}
		if ctx.Err() != nil {
			break
		}
		res := r.probe(ctx, *a, timeout)
		if ctx.Err() != nil {
			break // interrupted: do not record a half-run probe
		}
		a.Last, ran = &res, true
		a.Runs++
		if a.Status == AssessPending {
			a.Status = AssessAnswered
		}
		r.appendAssessmentLog(*a)
		r.echoChecks("assess", []CheckResult{{Command: fmt.Sprintf("A%d: %s", a.ID, a.Command), ExitCode: res.ExitCode, Output: res.Output}})
		detail := fmt.Sprintf("A%d exit %d", a.ID, res.ExitCode)
		if res.SelftestExit != nil && *res.SelftestExit != 0 {
			detail += " (selftest FAILED)"
		}
		if res.Changed {
			detail += " (changed since the last run)"
		}
		if res.Tainted != "" {
			detail += "; " + res.Tainted
		}
		r.ledger("assessment-run", detail+": "+a.Question)
	}
	if !ran {
		return skipped, nil
	}
	return skipped, r.saveAssessments(as)
}

// refreshAssessments runs before each planner invocation: standing
// assessments whose premise changed go stale; pending one-offs (a human's,
// or a round an interrupt cut short) run; and, on the milestone's first
// planning round, the active standing ones run, all within the budget.
func (r *Run) refreshAssessments(ctx context.Context, standing bool) error {
	r.assessSkipped = nil
	as, err := r.Assessments()
	if err != nil || len(as) == 0 {
		return err
	}
	stale := false
	for i := range as {
		a := &as[i]
		if a.Kind != spec.AssessStanding || a.Status != AssessActive {
			continue
		}
		if why := r.staleness(*a); why != "" {
			a.Status, a.Note, a.StaleAt = AssessStale, why, r.S.Milestone
			stale = true
			r.ledger("assessment-stale", fmt.Sprintf("A%d no longer runs: %s", a.ID, why))
		}
	}
	if stale {
		if err := r.saveAssessments(as); err != nil {
			return err
		}
	}
	skipped, err := r.runAssessments(ctx, func(a Assessment) bool {
		return (a.Kind == spec.AssessOneOff && a.Status == AssessPending) ||
			(standing && a.Kind == spec.AssessStanding && a.Status == AssessActive)
	}, r.Cfg.Limits.AssessmentBudget.Duration)
	r.assessSkipped = skipped
	return err
}

// runCommissioned runs just-commissioned assessments now, so the planner's
// next round sees them (milestone ones wait for the milestone's attempts).
func (r *Run) runCommissioned(ctx context.Context, ids []int) error {
	want := map[int]bool{}
	for _, id := range ids {
		want[id] = true
	}
	_, err := r.runAssessments(ctx, func(a Assessment) bool { return want[a.ID] && a.Kind != spec.AssessMilestone }, 0)
	return err
}

// runMilestoneAssessments runs the current milestone's attached assessments
// against the attempt's handed-back tree (which a rejection would discard),
// for the next planner. The reviewer never sees them: they are not
// acceptance evidence.
func (r *Run) runMilestoneAssessments(ctx context.Context) error {
	n, a := r.S.Milestone, r.S.Attempt
	if _, err := r.runAssessments(ctx, func(x Assessment) bool {
		return x.Kind == spec.AssessMilestone && x.Milestone == n && x.live()
	}, 0); err != nil {
		return err
	}
	as, err := r.Assessments()
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, x := range as {
		if x.Kind == spec.AssessMilestone && x.Milestone == n && x.Last != nil && x.Last.Attempt == a {
			b.WriteString(r.formatAssessment(x, true))
		}
	}
	if b.Len() == 0 {
		return nil
	}
	return os.WriteFile(r.P.AttemptAssessments(n, a), []byte("# Milestone assessments (run by ratchet on the handed-back tree; informational, not acceptance evidence)\n\n"+b.String()), 0o644)
}

// assessmentBriefing renders what the planner should weigh: standing
// results, answered one-offs and milestone results, and what went stale.
func (r *Run) assessmentBriefing() string {
	as, _ := r.Assessments()
	skipped := map[int]bool{}
	for _, id := range r.assessSkipped {
		skipped[id] = true
	}
	var b strings.Builder
	for _, a := range as {
		switch {
		case a.Status == AssessStale && a.StaleAt == r.S.Milestone:
			fmt.Fprintf(&b, "### A%d [standing, STALE] %s\nNo longer run: %s. Its last result may not hold. Commission a corrected assessment if you still need it.\n\n", a.ID, a.Question, a.Note)
		case !a.live():
		case a.Last == nil:
			why := "not run yet"
			if skipped[a.ID] {
				why = "not run this round: the assessment budget (limits.assessment_budget) was spent"
			} else if a.Kind == spec.AssessMilestone {
				why = fmt.Sprintf("attached to m%03d; runs after each attempt's checks", a.Milestone)
			}
			fmt.Fprintf(&b, "### A%d [%s] %s\n%s.\n\n", a.ID, a.Kind, a.Question, why)
		default:
			if skipped[a.ID] {
				fmt.Fprintf(&b, "(A%d was not re-run this round: the assessment budget was spent. Its result below is from m%03d.)\n", a.ID, a.Last.Milestone)
			}
			b.WriteString(r.formatAssessment(a, false))
		}
	}
	return strings.TrimSpace(b.String())
}

// promptOutputCap bounds one assessment's output in a prompt; the log
// holds it whole.
const promptOutputCap = 1500

// formatAssessment renders an assessment and its latest result; full keeps
// the whole captured output.
func (r *Run) formatAssessment(a Assessment, full bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "### A%d [%s, from the %s at m%03d] %s\n", a.ID, a.Kind, a.Origin, a.Milestone, a.Question)
	fmt.Fprintf(&b, "Command:\n~~~bash\n%s\n~~~\n", a.Command)
	l := a.Last
	if l == nil {
		b.WriteString("Not run yet.\n\n")
		return b.String()
	}
	var tags []string
	switch {
	case l.SelftestExit == nil:
		tags = append(tags, "UNVETTED: it has no selftest, so nothing shows the method measures what the question asks")
	case *l.SelftestExit != 0:
		tags = append(tags, fmt.Sprintf("SELFTEST FAILED (exit %d): the method itself is wrong, or the known answer it was tested against is; do not trust the output below", *l.SelftestExit))
	default:
		tags = append(tags, "selftest passed")
	}
	if l.TimedOut {
		tags = append(tags, "TIMED OUT")
	}
	if l.Changed {
		tags = append(tags, "CHANGED since its previous run")
	}
	if l.Tainted != "" {
		tags = append(tags, "TAINTED: "+l.Tainted)
	}
	if why := r.staleness(a); why != "" && a.Status != AssessStale {
		tags = append(tags, "STALE: "+why)
	}
	fmt.Fprintf(&b, "Ran at m%03d attempt %d: exit %d in %s; %s.\n", l.Milestone, l.Attempt, l.ExitCode, l.Duration.Round(time.Millisecond), strings.Join(tags, "; "))
	out := strings.TrimRight(l.Output, "\n")
	if !full && len(out) > promptOutputCap {
		out = "…(truncated; whole output in " + r.P.AssessmentLog() + ")…\n" + out[len(out)-promptOutputCap:]
	}
	fmt.Fprintf(&b, "~~~\n%s\n~~~\n", out)
	if full && l.SelftestExit != nil && *l.SelftestExit != 0 {
		fmt.Fprintf(&b, "Selftest:\n~~~bash\n%s\n~~~\nSelftest output:\n~~~\n%s\n~~~\n", a.Selftest, strings.TrimRight(l.SelftestOutput, "\n"))
	}
	b.WriteString("\n")
	return b.String()
}

// appendAssessmentLog keeps every run, whole, in an append-only log.
func (r *Run) appendAssessmentLog(a Assessment) {
	f, err := os.OpenFile(r.P.AssessmentLog(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "## A%d run %d (%s)\n\n%s", a.ID, a.Runs, a.Last.At.Format(time.RFC3339), r.formatAssessment(a, true))
}

// AddAssessment registers a human's assessment. A one-off runs before the
// next planning round (or now, with RunAssessmentsNow).
func (r *Run) AddAssessment(it spec.AssessmentItem) (int, error) {
	switch it.Kind {
	case spec.AssessOneOff, spec.AssessStanding:
	default:
		return 0, fmt.Errorf("kind %q: a human may add a oneoff or standing assessment", it.Kind)
	}
	if strings.TrimSpace(it.Command) == "" {
		return 0, errors.New("an assessment needs a command")
	}
	if it.Question == "" {
		it.Question = it.Command
	}
	ids, err := r.registerAssessments("human", []spec.AssessmentItem{it})
	if err != nil {
		return 0, err
	}
	return ids[0], nil
}

// CancelAssessment cancels a live assessment on a human's behalf.
func (r *Run) CancelAssessment(id int, note string) error {
	as, err := r.Assessments()
	if err != nil {
		return err
	}
	for _, a := range as {
		if a.ID == id {
			if !a.live() {
				return fmt.Errorf("A%d is already %s", id, a.Status)
			}
			if note == "" {
				note = "cancelled by a human"
			}
			return r.cancelAssessments("the human", map[int]string{id: note})
		}
	}
	return fmt.Errorf("no assessment A%d", id)
}

// RunAssessmentsNow runs the given assessments (default: every pending
// one-off and active standing one) and returns them with their results.
func (r *Run) RunAssessmentsNow(ctx context.Context, ids []int) ([]Assessment, error) {
	want := map[int]bool{}
	for _, id := range ids {
		want[id] = true
	}
	pick := func(a Assessment) bool {
		if len(want) > 0 {
			return want[a.ID] && a.live()
		}
		return (a.Kind == spec.AssessOneOff && a.Status == AssessPending) || (a.Kind == spec.AssessStanding && a.Status == AssessActive)
	}
	as, err := r.Assessments()
	if err != nil {
		return nil, err
	}
	var sel []int
	for _, a := range as {
		if pick(a) {
			sel = append(sel, a.ID)
		}
	}
	for id := range want {
		found := false
		for _, s := range sel {
			found = found || s == id
		}
		if !found {
			return nil, fmt.Errorf("A%d does not exist or is no longer live", id)
		}
	}
	if _, err := r.runAssessments(ctx, pick, 0); err != nil {
		return nil, err
	}
	as, err = r.Assessments()
	var out []Assessment
	for _, a := range as {
		for _, id := range sel {
			if a.ID == id {
				out = append(out, a)
			}
		}
	}
	return out, err
}

// FormatAssessment renders a for a human, with its whole latest output.
func (r *Run) FormatAssessment(a Assessment) string {
	s := r.formatAssessment(a, true)
	return strings.Replace(s, "\n", fmt.Sprintf("\nStatus: %s%s\n", a.Status, closedNote(a)), 1)
}

func closedNote(a Assessment) string {
	if a.ClosedBy == "" && a.Note == "" {
		return ""
	}
	s := ""
	if a.ClosedBy != "" {
		s = " (by " + a.ClosedBy + ")"
	}
	if a.Note != "" {
		s += ": " + a.Note
	}
	return s
}
