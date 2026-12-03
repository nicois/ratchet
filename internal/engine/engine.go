// Package engine is ratchet's state machine. Each Step performs exactly one
// phase transition and persists the result, so a run can be interrupted and
// resumed at any point without relying on any agent's memory.
package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/nicois/ratchet/internal/config"
	"github.com/nicois/ratchet/internal/gitx"
	"github.com/nicois/ratchet/internal/harness"
	"github.com/nicois/ratchet/internal/lab"
	"github.com/nicois/ratchet/internal/prompts"
	"github.com/nicois/ratchet/internal/sandbox"
	"github.com/nicois/ratchet/internal/spec"
	"github.com/nicois/ratchet/internal/tools"
)

// Run is an open ratchet run.
type Run struct {
	P   Paths
	S   *State
	Cfg *config.Config
	// Log receives one-line progress messages (may be nil).
	Log func(format string, args ...any)
	// Verbose, if set, receives harness command lines, live agent output
	// and check results.
	Verbose io.Writer
	// raised are concerns raised during the current Step.
	raised []Concern
	// lastFallback records whether the latest invocation used the
	// fallback model.
	lastFallback bool
	// redReport holds the latest planned spec's before-work check results.
	redReport string
	// assessSkipped are the standing assessments the latest refresh left
	// unrun because the budget ran out.
	assessSkipped []int
	// Bin is the ratchet binary agents' tools and generated checks run
	// (default: this executable).
	Bin string
}

// ratchetBin is the ratchet binary for agents' tools and generated checks.
func (r *Run) ratchetBin() (string, error) {
	if r.Bin != "" {
		return r.Bin, nil
	}
	return os.Executable()
}

func (r *Run) isInquiry() bool { return r.S.MilestoneKind == spec.KindInquiry }

// labRecords reports whether workers get the tools that record evidence,
// which an inquiry needs.
func (r *Run) labRecords() bool {
	return slices.Contains(r.Cfg.LabToolsFor(config.RoleWorker), config.ToolHypothesis)
}

// parseMilestone parses milestone n's spec. An inquiry gets its check and
// allowed paths from ratchet: `ratchet lab verify`, which passes when the
// lab is sound and at least one question is settled, and only the lab.
func (r *Run) parseMilestone(text string, n int) (*spec.Milestone, error) {
	m, err := spec.ParseMilestone(text)
	if m == nil || m.Kind != spec.KindInquiry {
		return m, err
	}
	var errs []error
	if err != nil {
		errs = append(errs, err)
	}
	if !r.labRecords() {
		errs = append(errs, errors.New("an inquiry milestone needs the lab tools, which this run's configuration disables (harness.lab_tools): plan a code milestone instead"))
	}
	bin, berr := r.ratchetBin()
	if berr != nil {
		errs = append(errs, berr)
	}
	if k := len(m.Questions); k > 0 && berr == nil {
		m.Checks = []string{fmt.Sprintf("%s lab verify --milestone %d --questions %d", shellQuote(bin), n, k)}
	}
	m.AllowedPaths = []string{lab.Dir}
	return m, errors.Join(errs...)
}

// ErrStopped is returned by Loop when the run reaches a phase needing a human
// or a limit.
type Stopped struct {
	Phase  Phase
	Reason string
	Limit  bool
}

func (s *Stopped) Error() string { return fmt.Sprintf("stopped in phase %s: %s", s.Phase, s.Reason) }

// StateBase returns where runs are stored for dir: the shared git dir if dir
// is in a repository, else dir/.ratchet.
func StateBase(dir string) string {
	if c := gitx.CommonDir(dir); c != "" {
		return filepath.Join(c, "ratchet")
	}
	return filepath.Join(dir, ".ratchet")
}

// CurrentRunDir resolves the active run for dir.
func CurrentRunDir(dir string) (string, error) {
	base := StateBase(dir)
	b, err := os.ReadFile(filepath.Join(base, "current"))
	if err != nil {
		return "", fmt.Errorf("no current ratchet run found under %s (use --run-dir, or `ratchet init`)", base)
	}
	return strings.TrimSpace(string(b)), nil
}

// Open loads an existing run.
func Open(dir, explicitConfig string) (*Run, error) {
	p := Paths{Dir: dir}
	s, err := loadState(p)
	if err != nil {
		return nil, err
	}
	cfgPath := explicitConfig
	if cfgPath == "" {
		cfgPath = s.ConfigPath
	}
	cfg, _, err := config.Load(s.RepoRoot, cfgPath)
	if err != nil {
		return nil, err
	}
	if err := sandbox.Check(cfg.Sandbox); err != nil {
		return nil, err
	}
	return &Run{P: p, S: s, Cfg: cfg}, nil
}

type InitOptions struct {
	Dir          string // where ratchet was invoked
	Goal         string
	Slug         string
	ConfigPath   string
	SkipGitCheck bool
	AllowDirty   bool
	AutoConfirm  bool
	SkipAssessor bool
}

// Init creates a run (and, in a repository, a worktree on a new branch).
func Init(o InitOptions) (*Run, error) {
	dir, err := filepath.Abs(o.Dir)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(o.Goal) == "" {
		return nil, errors.New("goal is empty")
	}
	top := gitx.TopLevel(dir)
	if top == "" && !o.SkipGitCheck {
		return nil, fmt.Errorf("%s is not inside a git repository. Ratchet would edit files in place with no rollback on rejection; pass --skip-git-check to accept that", dir)
	}
	cfgPath := o.ConfigPath
	if cfgPath != "" {
		if cfgPath, err = filepath.Abs(cfgPath); err != nil {
			return nil, err
		}
	}
	cfg, _, err := config.Load(top, cfgPath)
	if err != nil {
		return nil, err
	}
	if err := sandbox.Check(cfg.Sandbox); err != nil {
		return nil, err
	}
	slug := o.Slug
	if slug == "" {
		slug = slugify(o.Goal)
	}
	id := slug + "-" + randomID()
	s := &State{
		ID: id, Slug: slug, Git: top != "", RepoRoot: top, Workdir: dir,
		ConfigPath: cfgPath, AutoConfirm: o.AutoConfirm, Phase: PhaseAssess,
		CreatedAt: time.Now().UTC(),
	}
	if s.Git {
		dirty, err := gitx.Dirty(top)
		if err != nil {
			return nil, err
		}
		if dirty && !o.AllowDirty {
			return nil, fmt.Errorf("%s has uncommitted changes; the ratchet worktree branches from HEAD and would not include them. Commit or stash first, or pass --allow-dirty", top)
		}
		head, synthesized, err := gitx.BaseCommit(top)
		if err != nil {
			return nil, err
		}
		if synthesized {
			fmt.Fprintf(os.Stderr, "ratchet: %s has no commits; branching from an empty root commit %.12s (your current branch is unchanged)\n", top, head)
		}
		root := cfg.WorktreeRoot
		if root == "" {
			root = filepath.Join(filepath.Dir(top), filepath.Base(top)+".ratchet")
		}
		s.Workdir = filepath.Join(root, id)
		s.Branch = "ratchet/" + id
		s.BaseCommit, s.Notch = head, head
		if err := gitx.AddWorktree(top, s.Workdir, s.Branch, head); err != nil {
			return nil, err
		}
		s.GitMarker = readFile(filepath.Join(s.Workdir, ".git"))
	}
	base := StateBase(dir)
	p := Paths{Dir: filepath.Join(base, "runs", id)}
	if err := os.MkdirAll(p.Logs(), 0o755); err != nil {
		return nil, err
	}
	goal := fmt.Sprintf("# Goal (draft)\n\n## Goal\n%s\n", strings.TrimSpace(o.Goal))
	files := map[string]string{
		p.Goal():      goal,
		p.StateDoc():  "# State\n\n## Done so far\n- nothing yet\n",
		p.DeadEnds():  "# Dead ends\n\nApproaches that were tried and rejected. Do not repeat them.\n\n",
		p.Resources(): "",
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return nil, err
		}
	}
	if err := os.WriteFile(filepath.Join(base, "current"), []byte(p.Dir+"\n"), 0o644); err != nil {
		return nil, err
	}
	if o.SkipAssessor {
		s.Phase = PhaseAwaitConfirm
	}
	r := &Run{P: p, S: s, Cfg: cfg}
	if err := appendLedger(p, LedgerEntry{Event: "init", Detail: fmt.Sprintf("workdir=%s branch=%s", s.Workdir, s.Branch)}); err != nil {
		return nil, err
	}
	return r, r.save()
}

func (r *Run) save() error { return saveState(r.P, r.S) }

func (r *Run) logf(format string, args ...any) {
	if r.Log != nil {
		r.Log(format, args...)
	}
}

func (r *Run) ledger(event, detail string) { r.ledgerHeadline(event, "", detail) }

// ledgerHeadline records an event with a headline for operators; without
// one, the start of the detail stands in (see LedgerEntry.Summary).
func (r *Run) ledgerHeadline(event, headline, detail string) {
	e := LedgerEntry{
		Event: event, Milestone: r.S.Milestone, Attempt: r.S.Attempt,
		Title: r.S.MilestoneTitle, Commit: r.S.Notch, Headline: headline, Detail: detail,
	}
	_ = appendLedger(r.P, e)
	r.logf("%s", e.liveLine())
}

// escalate parks the run until a human intervenes.
func (r *Run) escalate(reason string) error {
	r.S.ResumePhase = r.S.Phase
	r.S.Phase = PhaseEscalated
	r.S.EscalationReason = reason
	r.ledgerHeadline("escalated", "needs a human: "+brief(reason), reason)
	r.roundUp(nil)
	return r.save()
}

// Confirm locks the goal and starts planning.
func (r *Run) Confirm() error {
	if r.S.Phase != PhaseAwaitConfirm {
		return fmt.Errorf("run is in phase %s, not %s", r.S.Phase, PhaseAwaitConfirm)
	}
	if err := validateGoal(readFile(r.P.Goal())); err != nil {
		return fmt.Errorf("%s is not ready: %w", r.P.Goal(), err)
	}
	if err := copyFile(r.P.Goal(), r.P.GoalLocked()); err != nil {
		return err
	}
	r.S.GoalHash = fileHash(r.P.Goal())
	r.S.Phase = PhasePlan
	detail := "goal locked"
	if qs := r.OpenQuestions(); len(qs) > 0 {
		detail += fmt.Sprintf("; %d open question(s) left in it, so the run follows the goal's stated defaults", len(qs))
	}
	r.ledger("confirmed", detail)
	return r.save()
}

// OpenQuestions lists the items under GOAL.md's "## Open questions" that
// still read as questions (not "none"). Confirming a goal with open
// questions means the run proceeds on whatever defaults they state.
func (r *Run) OpenQuestions() []string {
	var out []string
	for _, l := range strings.Split(spec.Section(readFile(r.P.Goal()), "open questions"), "\n") {
		t := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "-*+ "))
		switch strings.ToLower(strings.TrimRight(t, ".")) {
		case "", "none", "n/a", "no", "nothing":
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(l), "-") || strings.HasPrefix(strings.TrimSpace(l), "*") || strings.HasPrefix(strings.TrimSpace(l), "+") {
			out = append(out, t)
		} else if len(out) > 0 {
			out[len(out)-1] += " " + t // continuation of the previous item
		} else {
			out = append(out, t)
		}
	}
	return out
}

func validateGoal(text string) error {
	var errs []string
	low := strings.ToLower(text)
	for _, h := range []string{"## goal", "## definition of done"} {
		if !strings.Contains(low, h) {
			errs = append(errs, "missing section "+h)
		}
	}
	checks := spec.ChecksBlock(text)
	if len(checks) == 0 {
		errs = append(errs, "no goal check commands in a ```checks block under ## Definition of done")
	}
	errs = append(errs, spec.GitProblems(checks, "")...)
	errs = append(errs, spec.CheckProblems(checks)...)
	if _, _, err := lab.ParseConvention(text); err != nil {
		errs = append(errs, err.Error())
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// Resume moves an escalated run back to the phase it stopped in (or to
// phase if non-empty) and passes note to the next planner.
func (r *Run) Resume(phase Phase, note string) error {
	if r.S.Phase != PhaseEscalated && phase == "" {
		return fmt.Errorf("run is in phase %s; nothing to resume", r.S.Phase)
	}
	// First, so a refused amendment leaves the run untouched.
	if err := r.amendGoal(); err != nil {
		return err
	}
	target := phase
	if target == "" {
		target = r.DefaultResumePhase()
	}
	if target == "" {
		target = PhasePlan
	}
	inFlight := r.S.MilestoneTitle != "" && !r.S.Declined && (r.S.ResumePhase == PhaseWork || r.S.ResumePhase == PhaseCheck || r.S.ResumePhase == PhaseReview)
	if target == PhasePlan && inFlight && r.S.Phase == PhaseEscalated {
		r.S.Notice = strings.TrimSpace(r.S.Notice + fmt.Sprintf("\nMilestone %03d (%q) was halted for a human and is superseded by this planning round: re-issue it (fixed) or plan something else. Its spec: %s. Why it stopped: %s",
			r.S.Milestone, r.S.MilestoneTitle, r.P.Spec(r.S.Milestone), truncate(oneLine(r.S.EscalationReason), 600)))
	}
	if err := r.ruleOnGoalConcerns(note); err != nil {
		return err
	}
	r.S.Phase = target
	r.S.EscalationReason = ""
	r.S.ResumeReplans, r.S.Declined = false, false
	r.S.ConsecutiveAbandoned = 0
	if target == PhasePlan && r.S.Git {
		// A fresh plan supersedes whatever milestone was in flight; the
		// planner will take the next milestone number.
		if err := gitx.ResetHard(r.S.Workdir, r.S.Notch); err != nil {
			return err
		}
	}
	if note != "" {
		r.S.Notice = strings.TrimSpace(r.S.Notice + "\nHuman guidance: " + note)
	}
	r.ledger("resumed", fmt.Sprintf("phase=%s note=%s", target, note))
	return r.save()
}

// amendGoal adopts a GOAL.md the human edited while the run was stopped.
// The guards restore the locked copy whenever GOAL.md differs from it, so
// without this an edit made before `resume` would be silently undone by the
// next role. The amended goal must validate like a fresh one; the locked copy
// it replaces is kept under amendments/, and the next planner is told what
// changed.
func (r *Run) amendGoal() error {
	if r.S.GoalHash == "" {
		return nil
	}
	h := fileHash(r.P.Goal())
	if h == r.S.GoalHash {
		return nil
	}
	text := readFile(r.P.Goal())
	if err := validateGoal(text); err != nil {
		return fmt.Errorf("%s was edited since it was locked, but the edit is not a valid goal (fix it, or restore it with `cp %s %s`): %w",
			r.P.Goal(), r.P.GoalLocked(), r.P.Goal(), err)
	}
	if err := os.MkdirAll(r.P.Amendments(), 0o755); err != nil {
		return err
	}
	before := filepath.Join(r.P.Amendments(), time.Now().Format("20060102-150405")+"-GOAL.before.md")
	old := readFile(r.P.GoalLocked())
	if err := os.WriteFile(before, []byte(old), 0o644); err != nil {
		return err
	}
	if err := copyFile(r.P.Goal(), r.P.GoalLocked()); err != nil {
		return err
	}
	r.S.GoalHash = h
	removed, added := lineChanges(old, text)
	r.ledger("goal-amended", fmt.Sprintf("the human edited the locked GOAL.md (%d line(s) removed, %d added); previous version: %s", len(removed), len(added), before))
	r.S.Notice = strings.TrimSpace(r.S.Notice + "\nA human AMENDED the locked GOAL.md while the run was stopped. The amended goal is the one to meet; goal-check results and escalations from before it (goal-checks.md, earlier notes) may be stale. Previous version: " + before + "." + describeLineChanges(removed, added))
	return nil
}

// lineChanges lists the lines only in old and only in new, in order.
func lineChanges(old, new string) (removed, added []string) {
	count := func(s string) map[string]int {
		m := map[string]int{}
		for _, l := range strings.Split(s, "\n") {
			m[l]++
		}
		return m
	}
	inOld, inNew := count(old), count(new)
	for _, l := range strings.Split(old, "\n") {
		if inNew[l] > 0 {
			inNew[l]--
		} else if strings.TrimSpace(l) != "" {
			removed = append(removed, l)
		}
	}
	for _, l := range strings.Split(new, "\n") {
		if inOld[l] > 0 {
			inOld[l]--
		} else if strings.TrimSpace(l) != "" {
			added = append(added, l)
		}
	}
	return removed, added
}

func describeLineChanges(removed, added []string) string {
	var b strings.Builder
	for _, c := range []struct {
		what  string
		lines []string
	}{{"Removed", removed}, {"Added", added}} {
		for i, l := range c.lines {
			if i == 6 {
				fmt.Fprintf(&b, "\n  (%d more)", len(c.lines)-i)
				break
			}
			fmt.Fprintf(&b, "\n%s: %s", c.what, truncate(l, 300))
		}
	}
	return b.String()
}

// DefaultResumePhase is where a plain `ratchet resume` continues.
func (r *Run) DefaultResumePhase() Phase {
	switch {
	case r.S.ResumeReplans:
		return PhasePlan
	case r.S.ResumePhase != "":
		return r.S.ResumePhase
	}
	return PhasePlan
}

func (r *Run) Abort(reason string) error {
	r.S.Phase = PhaseAborted
	r.ledger("aborted", reason)
	return r.save()
}

// Loop steps until the run stops, maxIter planning rounds have run, or the
// deadline passes. It returns *Stopped (or nil on completion).
//
// Two contexts give a graceful shutdown: when drain is cancelled the loop
// finishes the phase in progress (the agent session runs to completion) and
// stops before the next one. When ctx is cancelled the running agent is
// killed and the in-flight phase is rolled back so it reruns cleanly.
func (r *Run) Loop(ctx, drain context.Context, maxIter int, deadline time.Time) error {
	if maxIter <= 0 {
		maxIter = r.Cfg.Limits.MaxIterations
	}
	plans := 0
	r.logf("sandbox: %s", sandbox.Describe(r.Cfg.Sandbox))
	if !r.S.Phase.Stops() {
		if err := r.syncAssets(); err != nil {
			return r.stopWith(r.escalate(err.Error()))
		}
	}
	for {
		if r.S.Phase == PhaseComplete {
			return nil
		}
		if r.S.Phase.Stops() {
			return &Stopped{Phase: r.S.Phase, Reason: r.stopReason()}
		}
		if r.S.Phase == PhasePlan && !r.directionDue() && !r.curateDue() {
			if plans >= maxIter {
				return &Stopped{Phase: r.S.Phase, Reason: fmt.Sprintf("iteration limit (%d) reached", maxIter), Limit: true}
			}
			plans++
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return &Stopped{Phase: r.S.Phase, Reason: "wall-clock limit reached", Limit: true}
		}
		if ctx.Err() != nil || drain.Err() != nil {
			return &Stopped{Phase: r.S.Phase, Reason: fmt.Sprintf("stopped on request; state is consistent, next phase is %s. Run `ratchet run` to continue", r.S.Phase), Limit: true}
		}
		if err := r.Step(ctx); err != nil {
			return err
		}
	}
}

// stopWith converts an escalation into the Stopped the loop reports.
func (r *Run) stopWith(err error) error {
	if err != nil {
		return err
	}
	return &Stopped{Phase: r.S.Phase, Reason: r.stopReason()}
}

func (r *Run) stopReason() string {
	switch r.S.Phase {
	case PhaseAwaitConfirm:
		return fmt.Sprintf("review and edit %s, then run `ratchet confirm`", r.P.Goal())
	case PhaseEscalated:
		return r.S.EscalationReason
	case PhaseAborted:
		return "aborted"
	}
	return string(r.S.Phase)
}

// Step performs one phase transition.
func (r *Run) Step(ctx context.Context) error {
	var err error
	r.raised = nil
	switch r.S.Phase {
	case PhaseAssess:
		err = r.stepAssess(ctx)
	case PhasePlan:
		switch {
		case r.directionDue():
			err = r.stepDirection(ctx)
		case r.curateDue():
			err = r.stepCurate(ctx)
		default:
			err = r.stepPlan(ctx)
		}
	case PhaseWork:
		err = r.stepWork(ctx)
	case PhaseCheck:
		err = r.stepCheck(ctx)
	case PhaseReview:
		err = r.stepReview(ctx)
	default:
		return &Stopped{Phase: r.S.Phase, Reason: r.stopReason()}
	}
	if err != nil {
		if ctx.Err() != nil {
			// Hard interrupt: undo the partial phase; it reruns on the next run.
			r.rollbackInflight()
			return &Stopped{Phase: r.S.Phase, Reason: fmt.Sprintf("interrupted during %s; partial work was rolled back and the phase will rerun. Run `ratchet run` to continue", r.S.Phase), Limit: true}
		}
		var dec *Declined
		if errors.As(err, &dec) {
			return r.onDecline(dec)
		}
		if eerr := r.escalate(err.Error()); eerr != nil {
			return errors.Join(err, eerr)
		}
		return nil
	}
	return r.escalateOnConcerns()
}

func (r *Run) echoChecks(label string, rs []CheckResult) {
	if r.Verbose == nil {
		return
	}
	for _, c := range rs {
		status := "pass"
		if c.ExitCode != 0 {
			status = fmt.Sprintf("FAIL (exit %d)", c.ExitCode)
		}
		fmt.Fprintf(r.Verbose, "[%s] $ %s → %s\n", label, c.Command, status)
		if c.ExitCode != 0 && strings.TrimSpace(c.Output) != "" {
			pw := harness.NewPrefixWriter(r.Verbose, "["+label+"]   ")
			_, _ = io.WriteString(pw, c.Output)
			pw.Flush()
		}
	}
}

// rollbackInflight returns the run to the start of its current phase after a
// hard interrupt. Phase and counters are untouched (they only change when a
// phase completes), so only on-disk side effects need undoing.
func (r *Run) rollbackInflight() {
	n, a := r.S.Milestone, r.S.Attempt
	switch r.S.Phase {
	case PhaseWork:
		_ = os.Remove(r.P.Handoff(n, a))
	case PhaseReview:
		_ = os.Remove(r.P.Review(n, a))
	case PhaseCheck:
		r.discardCandidate()
	case PhasePlan:
		_ = os.Remove(r.P.Done())
	}
	if r.S.GoalHash != "" && fileHash(r.P.Goal()) != r.S.GoalHash {
		_ = copyFile(r.P.GoalLocked(), r.P.Goal())
		r.ledger("violation", "GOAL.md differed from the locked goal after an interrupted "+string(r.S.Phase)+"; restored the locked copy"+goalEditHint)
	}
	if r.S.Git {
		r.repairGitMarker("interrupted " + string(r.S.Phase))
		// HEAD is the notch, or the previous candidate when continuing.
		_ = gitx.ResetHard(r.S.Workdir, "HEAD")
	}
	r.ledger("interrupted", "rolled back partial "+string(r.S.Phase))
}

// promptData is what role prompt templates can reference.
type promptData struct {
	// Direction reviews. The planner gets the pending verdict; the direction
	// role gets the coarse run summary.
	DirectionFile, DirectionVerdict, DirectionRisk, DirectionInstruction string
	OutDirection, RiskThreshold, OutConcerns                             string
	OpenConcerns                                                         []string
	// ValidateTool names the harness tool that checks the role's output
	// files as ratchet will; "" when the role has none.
	ValidateTool string
	// Calc is set when the role has the calc tool; Lab when it can read the
	// lab; LabObserve and LabRecord when it may run instruments and record
	// evidence.
	Calc, Lab, LabObserve, LabRecord bool
	// LabDir is the lab's directory in the working directory.
	LabDir string
	// LabLanguage and LabNotes are the goal's "## Lab" agreement ("" when
	// it has none); LabGo is set when that language is Go; LabPreferred is
	// the configured language to propose when nothing calls for another.
	LabLanguage, LabNotes, LabPreferred string
	LabGo                               bool
	// Inquiry is set for an inquiry milestone; Questions are its questions,
	// labelled "Q1: ...". InquiryAvailable is set when planners may plan one.
	Inquiry, InquiryAvailable  bool
	Questions                  []string
	MaxQuestions               int
	MaxConcerns                int
	Milestones                 []string
	Delivered                  string
	DirectionEvery, DirectionN int
	// Curation.
	CurationN, MaxHygiene                                      int
	OutDeadEnds, OutCuration, OutDeclined                      string
	Hygiene                                                    []string
	GoalFile, ResourcesFile, StateFile, DeadEndsFile, DoneFile string
	Workdir, RunDir                                            string
	SpecFile, HandoffFile, ChecksFile, DiffFile, ReviewFile    string
	PrevHandoffFile, PrevReviewFile                            string
	// Output paths: the only files a role writes, all inside its OutDir.
	OutDir, OutGoal, OutResources, OutState, OutSpec, OutDone, OutHandoff, OutReview string
	MilestoneLabel                                                                   string
	Attempt, MaxStateLines, WorkerMinutes, RoleMinutes                               int
	ContinueAllowed                                                                  bool
	History                                                                          []string
	Notice, Feedback                                                                 string
	FilesystemNote                                                                   string
	// Assets.
	AssetsDir, AssetsList, CatalogFile string
	AssetName                          string // set for an asset milestone
	OutRecipe, OutPurpose, FlagsFile   string
	RedChecksFile                      string // the checks as run before the work
	OutBlocked, OutEscalate            string
	RecipeMinutes, MaxDeliverables     int
	RoadmapFile, OutRoadmap            string
	RoadmapMaxItems                    int
	Deadline                           string // local clock time the worker is stopped
	// WorkerExit says how the latest worker's session ended (exit code,
	// time used, the harness's last words when it stopped early).
	WorkerExit string
	// resume: continue this role's stopped session (see invokeValidated).
	resume bool
	// Assessments (planner): the briefing of results to weigh, the full
	// log, where to commission more and how many one-off rounds remain.
	Assessments, AssessmentsLog, OutAssessments   string
	AssessRoundsLeft, MaxAssessments, MaxStanding int
}

// fsNote tells an agent the filesystem contract ratchet imposes under the
// sandbox, so prompts (and the goals/checks agents write) never silently
// assume /tmp or paths outside the working directory persist.
func (r *Run) fsNote(role string) string {
	if !sandbox.Enabled(r.Cfg.Sandbox) {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Filesystem sandbox - read carefully\n")
	b.WriteString("You run in a sandbox. /tmp is PRIVATE to this single process and is DELETED the moment you exit: nothing you put in /tmp survives to the acceptance checks or to any later step, and files left in /tmp (or anywhere outside the working directory) by earlier sessions are NOT present here. Deliverables (code, reports, small scripts) live in the working directory. Reusable tools, downloads and large data become read-only ASSETS under $RATCHET_ASSETS, created only by planned asset milestones; run an asset through the wrapper scripts in its bin/, which provide any environment it needs. Your home directory and the rest of the filesystem are read-only, so a tool that wants to write its config or cache under your home must be pointed at a directory under /tmp.\n")
	switch role {
	case config.RoleWorker:
		if r.isAssetMilestone() {
			b.WriteString("Writable: your output directory only (this is an asset milestone; the working directory is read-only).\n")
		} else {
			b.WriteString("Writable: the working directory and your output directory only.\n")
		}
	case config.RoleAssessor, config.RolePlanner, config.RoleRefine:
		b.WriteString("Writable: your output directory only; the working directory is read-only to you. The acceptance checks you write will run later in a fresh private /tmp against the working directory, so a check must depend only on files in the working directory - never on anything in /tmp, the home directory, or a tool at a /tmp path.\n")
	case config.RoleReviewer, config.RoleDirection, config.RoleCurator:
		b.WriteString("Writable: your output directory only.\n")
	}
	return b.String()
}

func (r *Run) baseData() promptData {
	n, a := r.S.Milestone, r.S.Attempt
	d := promptData{
		GoalFile: r.P.Goal(), ResourcesFile: r.P.Resources(), StateFile: r.P.StateDoc(),
		DeadEndsFile: r.P.DeadEnds(), DoneFile: r.P.Done(),
		Workdir: r.S.Workdir, RunDir: r.P.Dir,
		SpecFile: r.P.Spec(n), HandoffFile: r.P.Handoff(n, a), ChecksFile: r.P.Checks(n, a),
		DiffFile: r.P.Diff(n, a), ReviewFile: r.P.Review(n, a),
		MilestoneLabel: fmt.Sprintf("%03d", n), Attempt: a,
		MaxStateLines:   r.Cfg.Limits.MaxStateLines,
		WorkerMinutes:   int(r.Cfg.Roles[config.RoleWorker].MaxTime.Minutes()),
		ContinueAllowed: r.S.Continuations < r.Cfg.Limits.MaxContinuations,
		Notice:          r.S.Notice,
		AssetsDir:       r.P.AssetsView(),
		AssetsList:      r.assetsList(),
		CatalogFile:     r.store().CatalogPath(),
		FlagsFile:       r.P.Flags(n, a),
		RedChecksFile:   r.P.RedChecks(n),
		RecipeMinutes:   int(r.Cfg.Limits.RecipeTimeout.Minutes()),
		MaxDeliverables: r.Cfg.Limits.MaxDeliverables,
		RoadmapFile:     r.P.Roadmap(),
		RoadmapMaxItems: roadmapMaxItems,
		OpenConcerns:    concernLines(r.openConcerns()),
		MaxConcerns:     maxConcerns,
		RiskThreshold:   r.EscalateAt(),
		Hygiene:         r.S.Hygiene,
		WorkerExit:      r.S.WorkerExit,
	}
	if r.isAssetMilestone() {
		d.AssetName = r.S.MilestoneAsset
	}
	if r.isInquiry() {
		d.Inquiry = true
		if m, _ := spec.ParseMilestone(readFile(r.P.Spec(n))); m != nil {
			for i, q := range m.Questions {
				d.Questions = append(d.Questions, fmt.Sprintf("Q%d: %s", i+1, q))
			}
		}
	}
	d.InquiryAvailable = r.labRecords()
	d.MaxQuestions = spec.MaxQuestions
	if dr := r.S.Direction; dr != nil {
		d.DirectionFile = dr.File
		if r.S.DirectionPending {
			d.DirectionVerdict, d.DirectionRisk, d.DirectionInstruction = dr.Verdict, dr.Risk, dr.Instruction
		}
	}
	if r.S.PrevAttempt > 0 {
		d.PrevHandoffFile = r.P.Handoff(n, r.S.PrevAttempt)
		d.PrevReviewFile = r.P.Review(n, r.S.PrevAttempt)
	}
	return d
}

// Output file names inside a role's OutDir.
const (
	outGoal      = "GOAL.md"
	outResources = "RESOURCES.md"
	outState     = "STATE.md"
	outSpec      = "spec.md"
	outDone      = "DONE.md"
	outHandoff   = "HANDOFF.md"
	outReview    = "review.md"
	outBlocked   = "BLOCKED.md"
	outEscalate  = "ESCALATE.md"
	outRoadmap   = "ROADMAP.md"
	outDirection = "DIRECTION.md"
	outConcerns  = "CONCERNS.md"
	outDeadEnds  = "DEAD_ENDS.md"
	outCuration  = "CURATION.md"
	// outAssessments is where a planner commissions assessments.
	outAssessments = "ASSESSMENTS.md"
)

// roadmapMaxItems caps the planner's advisory roadmap: step 1 is the
// milestone being planned, the rest are rough guesses.
const roadmapMaxItems = 8

// primaryOutput is the file a role must produce (exported to the harness).
var primaryOutput = map[string]string{
	config.RoleAssessor:  outResources,
	config.RolePlanner:   outSpec,
	config.RoleWorker:    outHandoff,
	config.RoleReviewer:  outReview,
	config.RoleDirection: outDirection,
	config.RoleCurator:   outCuration,
}

// prepareOut creates a fresh OutDir for role, seeds it with copies of files
// the role edits, and fills the Out* prompt fields.
func (r *Run) prepareOut(role string, d *promptData, seed map[string]string) (string, error) {
	return r.prepareOutKeep(role, d, seed, false)
}

// prepareOutKeep is prepareOut; keep=true leaves an earlier try's files in
// place (seeding only missing ones) so a retry can repair them rather than
// start over.
func (r *Run) prepareOutKeep(role string, d *promptData, seed map[string]string, keep bool) (string, error) {
	dir := r.P.OutDir(r.S.Milestone, r.S.Attempt, role)
	if !keep {
		if err := os.RemoveAll(dir); err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	for name, src := range seed {
		if _, err := os.Stat(filepath.Join(dir, name)); keep && err == nil {
			continue
		}
		if err := copyFile(src, filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	d.OutDir = dir
	d.OutGoal, d.OutResources, d.OutState = filepath.Join(dir, outGoal), filepath.Join(dir, outResources), filepath.Join(dir, outState)
	d.OutSpec, d.OutDone = filepath.Join(dir, outSpec), filepath.Join(dir, outDone)
	d.OutHandoff, d.OutReview = filepath.Join(dir, outHandoff), filepath.Join(dir, outReview)
	d.OutRecipe, d.OutPurpose = filepath.Join(dir, outRecipe), filepath.Join(dir, outPurpose)
	d.OutBlocked, d.OutEscalate = filepath.Join(dir, outBlocked), filepath.Join(dir, outEscalate)
	d.OutRoadmap = filepath.Join(dir, outRoadmap)
	d.OutDirection = filepath.Join(dir, outDirection)
	d.OutConcerns = filepath.Join(dir, outConcerns)
	d.OutDeadEnds, d.OutCuration = filepath.Join(dir, outDeadEnds), filepath.Join(dir, outCuration)
	d.OutDeclined = filepath.Join(dir, outDeclined)
	d.OutAssessments = filepath.Join(dir, outAssessments)
	return dir, nil
}

// sandboxSpec is the confinement profile for a role ("" = checks, "recipe" =
// an asset recipe). Only a code-milestone worker and checks may write the
// worktree; writable lists extra writable directories.
func (r *Run) sandboxSpec(role, outDir string, writable ...string) sandbox.Spec {
	common := ""
	if r.S.Git {
		common = gitx.CommonDir(r.S.Workdir)
	}
	return sandbox.Spec{
		Workdir:         r.S.Workdir,
		WorkdirWritable: (role == config.RoleWorker && !r.isAssetMilestone()) || role == "",
		GitCommonDir:    common,
		RunDir:          r.P.Dir,
		OutDir:          outDir,
		AssetsRoot:      r.P.AssetsRoot(),
		// Agents' transcripts are for humans; agents get only the handoff
		// documents (their own session dir is re-exposed via writable).
		Hide:     []string{filepath.Join(r.P.Dir, "sessions")},
		Writable: writable,
	}
}

// SandboxCommand wraps argv in role's sandbox profile for this run, with a
// scratch output directory, for debugging what a harness needs. role "check"
// uses the checks' profile.
func (r *Run) SandboxCommand(role string, argv []string) ([]string, error) {
	if !sandbox.Enabled(r.Cfg.Sandbox) {
		return nil, errors.New("sandbox.mode is none; set it to bwrap in the config first")
	}
	if role == "check" {
		role = ""
	} else if _, ok := r.Cfg.Roles[role]; !ok {
		return nil, fmt.Errorf("unknown role %q (valid: %v, check)", role, config.AllRoles)
	}
	out := filepath.Join(r.P.Dir, "out", "debug-"+role)
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, err
	}
	return sandbox.Wrap(r.Cfg.Sandbox, r.sandboxSpec(role, out), argv)
}

func (r *Run) checkWrapper() func([]string) ([]string, error) {
	if !sandbox.Enabled(r.Cfg.Sandbox) {
		return nil
	}
	return sandbox.Wrapper(r.Cfg.Sandbox, r.sandboxSpec("", ""))
}

// checkEnv is the environment for checks and goal checks.
func (r *Run) checkEnv() []string { return r.assetEnv() }

// invoke renders the role prompt and runs the harness once. d.OutDir must be
// prepared (see prepareOut).
func (r *Run) invoke(ctx context.Context, role, promptPath string, d promptData) (*harness.Result, error) {
	rc := r.Cfg.Roles[role]
	cfg, model := r.Cfg, ""
	if r.lastFallback = r.usingFallback(role); r.lastFallback {
		cfg, model = r.Cfg.WithFallback(role), ", fallback model"
	}
	d.RoleMinutes = int(rc.MaxTime.Minutes())
	d.Deadline = time.Now().Add(rc.MaxTime.Duration).Format("15:04 MST")
	if v := cfg.ValidateToolFor(role); v != nil {
		d.ValidateTool = v.Name
	}
	labTools := cfg.LabToolsFor(role)
	if role == config.RoleWorker && r.isAssetMilestone() {
		// The working directory is read-only: nothing to record, and an
		// asset recipe has no use for the lab.
		labTools = []string{config.ToolCalc}
	}
	if len(labTools) > 0 {
		d.Calc = slices.Contains(labTools, config.ToolCalc)
		d.Lab = slices.Contains(labTools, config.ToolCatalog)
		d.LabObserve = slices.Contains(labTools, config.ToolObserve)
		d.LabRecord = slices.Contains(labTools, config.ToolHypothesis)
		d.LabDir = filepath.Join(r.S.Workdir, lab.Dir)
		d.LabPreferred = r.Cfg.Lab.PreferredLanguage
		if c, ok, err := lab.ParseConvention(readFile(r.P.Goal())); ok && err == nil {
			d.LabLanguage, d.LabNotes, d.LabGo = c.Language, strings.Join(strings.Fields(c.Notes), " "), c.IsGo()
		}
	}
	name := role
	if d.resume {
		name = "resume"
	}
	tmpl, err := prompts.Load(r.Cfg.PromptsDir, name)
	if err != nil {
		return nil, err
	}
	t, err := template.New(role).Parse(tmpl)
	if err != nil {
		return nil, fmt.Errorf("prompt template %s: %w", role, err)
	}
	var b bytes.Buffer
	if err := t.Execute(&b, d); err != nil {
		return nil, fmt.Errorf("prompt template %s: %w", role, err)
	}
	if err := os.MkdirAll(filepath.Dir(promptPath), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(promptPath, b.Bytes(), 0o644); err != nil {
		return nil, err
	}
	td := harness.TemplateData{
		Role: role, Workdir: r.S.Workdir, RunDir: r.P.Dir, PromptFile: promptPath,
		OutDir: d.OutDir, OutputFile: filepath.Join(d.OutDir, primaryOutput[role]),
		AssetsDir:      r.P.AssetsView(),
		MaxTimeSeconds: int(rc.MaxTime.Seconds()),
		Milestone:      r.S.Milestone, Attempt: r.S.Attempt,
		SessionDir: r.P.Session(r.S.Milestone, r.S.Attempt, role),
		Resume:     d.resume,
	}
	if cfg.ValidateToolFor(role) != nil {
		if td.ValidateToolFile, td.RatchetBin, err = r.writeValidateTool(); err != nil {
			return nil, err
		}
	}
	if len(labTools) > 0 {
		if td.LabToolFile, td.RatchetBin, err = r.writeTool(r.P.LabTool(), tools.OmpLab); err != nil {
			return nil, err
		}
		td.LabTools = strings.Join(labTools, ",")
	}
	if err := os.MkdirAll(td.SessionDir, 0o755); err != nil {
		return nil, err
	}
	var wrap func([]string) ([]string, error)
	if sandbox.Enabled(r.Cfg.Sandbox) {
		wrap = sandbox.Wrapper(r.Cfg.Sandbox, r.sandboxSpec(role, d.OutDir, td.SessionDir))
	}
	log := r.logPath(role)
	if d.resume {
		model += ", resuming its stopped session"
	}
	r.logf("running %s (m%03d a%d, budget %s%s)", role, r.S.Milestone, r.S.Attempt, rc.MaxTime.Duration, model)
	var watch *harness.Watchdog
	if after := r.Cfg.Limits.StallAfter.Duration; after > 0 {
		watch = &harness.Watchdog{Arm: td.SessionDir, Paths: []string{log, d.OutDir}, After: after}
	}
	res, err := harness.Run(ctx, cfg, td, log, r.Verbose, wrap, watch)
	if err != nil {
		return nil, err
	}
	if res.Stalled {
		r.logf("%s stopped: nothing it writes changed for %s", role, r.Cfg.Limits.StallAfter.Duration)
	}
	if res.ExitCode != 0 || res.TimedOut {
		r.logf("%s exited %d (timed out: %v); see %s", role, res.ExitCode, res.TimedOut, log)
	}
	if failedToStart(res, td.SessionDir) {
		return nil, fmt.Errorf("the %s's harness failed to start: it exited with code %d after %s without writing a session transcript. "+
			"This is a fault in the harness or its environment, not in the task, so it was not retried. Fix it (`ratchet sandbox -- <harness command>` reproduces the sandbox), then `ratchet resume`. Its last output (%s):\n%s",
			role, res.ExitCode, res.Duration.Round(time.Millisecond), log, logTail(log, 12))
	}
	return res, nil
}

// retryPrompt is where a role's retry prompt is written, beside the first.
func retryPrompt(p string) string { return strings.TrimSuffix(p, ".md") + "-retry.md" }

// logPath is the harness log of role's invocations at the current
// milestone and attempt.
func (r *Run) logPath(role string) string {
	return filepath.Join(r.P.Logs(), fmt.Sprintf("m%03d-a%d-%s.log", r.S.Milestone, r.S.Attempt, role))
}

// startupWindow is how soon a failing harness must exit, having written no
// transcript, to count as having failed to start rather than at its task.
const startupWindow = 30 * time.Second

// failedToStart reports a harness that exited non-zero within moments and
// wrote nothing to its session directory: it never got to the task (a crash
// on startup, a bad flag, a missing binary). Retrying the same command
// would fail the same way, and calling it "invalid output" misleads.
func failedToStart(res *harness.Result, sessionDir string) bool {
	return res.ExitCode != 0 && !res.TimedOut && !res.Stalled && res.Duration < startupWindow && !writtenSince(sessionDir, res.Start)
}

// writtenSince reports whether any file under dir changed at or after t.
func writtenSince(dir string, t time.Time) bool {
	found := false
	_ = filepath.WalkDir(dir, func(_ string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return nil
		}
		if fi, err := e.Info(); err == nil && !fi.ModTime().Before(t.Add(-time.Second)) {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// logTail returns the last n output lines of the latest invocation in a
// harness log (ratchet's own "### " lines excluded), each line capped.
func logTail(path string, n int) string {
	text := readFile(path)
	if i := strings.LastIndex(text, "\n### argv: "); i >= 0 {
		text = text[i+1:]
	}
	var ls []string
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, "### ") || strings.TrimSpace(l) == "" {
			continue
		}
		ls = append(ls, truncate(l, 300))
	}
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	if len(ls) == 0 {
		return "(no output)"
	}
	return strings.Join(ls, "\n")
}

// writeValidateTool (re)writes the harness's validate tool into the run
// directory, where every role's sandbox can read it, and returns its path
// and the ratchet binary it runs.
func (r *Run) writeValidateTool() (file, bin string, err error) {
	return r.writeTool(r.P.ValidateTool(), tools.OmpValidate)
}

// writeTool (re)writes a harness tool definition into the run directory
// and returns its path and the ratchet binary it runs.
func (r *Run) writeTool(file string, content []byte) (string, string, error) {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(file, content, 0o644); err != nil {
		return "", "", err
	}
	bin, err := r.ratchetBin()
	if err != nil {
		return "", "", err
	}
	return file, bin, nil
}

// invokeValidated runs a role in a fresh OutDir (seeded from seed), checks
// its output with validate(outDir), and retries once with the validation
// error as feedback. On success it returns the OutDir for the caller to
// collect from.
func (r *Run) invokeValidated(ctx context.Context, role, promptPath string, d promptData, seed map[string]string, validate func(out string) error) (string, error) {
	var verr error
	resume := false
	for try := 0; try < 2; try++ {
		path := promptPath
		if try > 0 {
			d.Feedback = verr.Error()
			// Keep the first prompt for diagnosis; the retry gets its own.
			path = retryPrompt(promptPath)
		}
		out, err := r.prepareOutKeep(role, &d, seed, try > 0)
		if err != nil {
			return "", err
		}
		d.resume = resume
		res, err := r.invoke(ctx, role, path, d)
		if err != nil {
			return "", err
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		r.guardReadOnly(role)
		if err := r.checkDeclined(role, out); err != nil {
			return "", err // never retried: a refusal is not a format error
		}
		if verr = validate(out); verr == nil {
			return out, nil
		}
		how := ""
		if res.OutOfTime || res.TimedOut || res.Stalled {
			how = fmt.Sprintf(" after it was stopped (ran %s, out of time %v, stalled %v)", res.Duration.Round(time.Second), res.OutOfTime, res.Stalled)
			verr = fmt.Errorf("you were STOPPED for running out of time (or for making no progress) before your files were complete. "+
				"Whatever you wrote is still in %s. Complete and fix those files FIRST, within your first few minutes, "+
				"before any further reading or investigation. Problems found: %w", out, verr)
		}
		next := "retrying"
		// A role that ran out of time has done its research; continuing its
		// session keeps it, where a fresh agent would start over (and often
		// run out of time again). A stalled one starts afresh.
		resume = res.OutOfTime && !res.Stalled && len(r.Cfg.Harness.ResumeArgs) > 0 &&
			writtenSince(r.P.Session(r.S.Milestone, r.S.Attempt, role), res.Start)
		if resume {
			next = "resuming its session"
		}
		if try == 1 {
			next = "giving up"
		}
		r.ledger("invalid", fmt.Sprintf("%s output rejected by ratchet%s; %s: %v", role, how, next, verr))
	}
	return "", fmt.Errorf("%s produced invalid output twice: %w", role, verr)
}

// collect copies validated outputs into the run state. Missing sources are
// skipped.
func collect(out string, files map[string]string) error {
	for name, dst := range files {
		src := filepath.Join(out, name)
		if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := copyFile(src, dst); err != nil {
			return err
		}
	}
	return nil
}

// repairGitMarker restores the worktree's .git file if an agent changed or
// removed it (only possible without the sandbox); without it every git
// operation on the worktree would fail.
func (r *Run) repairGitMarker(who string) {
	if !r.S.Git || r.S.GitMarker == "" {
		return
	}
	p := filepath.Join(r.S.Workdir, ".git")
	if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() && readFile(p) == r.S.GitMarker {
		return
	}
	_ = os.RemoveAll(p)
	_ = os.WriteFile(p, []byte(r.S.GitMarker), 0o644)
	r.ledger("violation", who+" modified the worktree's .git marker; restored")
}

// goalEditHint tells whoever reads a goal violation how a human amends the
// locked goal.
const goalEditHint = " (a human amends it by editing GOAL.md while the run is stopped, then `ratchet resume`)"

// guardReadOnly undoes edits by roles that must not touch the work tree or
// the locked goal. In git mode the work tree is restored to HEAD.
func (r *Run) guardReadOnly(role string) {
	r.repairGitMarker(role)
	if r.S.GoalHash != "" && fileHash(r.P.Goal()) != r.S.GoalHash {
		_ = copyFile(r.P.GoalLocked(), r.P.Goal())
		r.ledger("violation", "GOAL.md differed from the locked goal after the "+role+" ran (an edit by the role, or by hand during its turn); restored the locked copy"+goalEditHint)
	}
	if (role == config.RoleWorker && !r.isAssetMilestone()) || !r.S.Git {
		return
	}
	if dirty, _ := gitx.Dirty(r.S.Workdir); dirty {
		_ = gitx.ResetHard(r.S.Workdir, "HEAD")
		r.ledger("violation", role+" modified the work tree; changes discarded")
	}
}

func (r *Run) stepAssess(ctx context.Context) error {
	d := r.baseData()
	d.FilesystemNote = r.fsNote(config.RoleAssessor)
	seed := map[string]string{outGoal: r.P.Goal()}
	out, err := r.invokeValidated(ctx, config.RoleAssessor, r.P.AssessPrompt(), d, seed, r.checkAssessorOut)
	if err != nil {
		return err
	}
	if err := collect(out, map[string]string{outGoal: r.P.Goal(), outResources: r.P.Resources()}); err != nil {
		return err
	}
	r.S.Phase = PhaseAwaitConfirm
	r.ledgerHeadline("assessed", "goal drafted", "")
	if err := r.save(); err != nil {
		return err
	}
	if r.S.AutoConfirm {
		return r.Confirm()
	}
	return nil
}

func (r *Run) history(n int) []string {
	es, _ := readLedger(r.P)
	var out []string
	for _, e := range es {
		switch e.Event {
		case "accepted", "rejected", "respec", "continued", "abandoned", "done-refuted", "violation", "resumed", "blocked", "escalated", "curated", "declined":
		default:
			continue
		}
		cost := ""
		if e.Event == "accepted" {
			cost = r.milestoneCost(es, e.Milestone, e.Attempt)
		}
		out = append(out, fmt.Sprintf("m%03d a%d %s %q%s: %s", e.Milestone, e.Attempt, e.Event, e.Title, cost, truncate(firstLine(e.Detail), 200)))
	}
	if len(out) > n {
		out = out[len(out)-n:]
	}
	return out
}

// milestoneCost summarises what an accepted milestone took, so planners can
// size the next one: worker attempts and time (against the budget) and the
// size of the accepted change.
func (r *Run) milestoneCost(es []LedgerEntry, n, accepted int) string {
	var total time.Duration
	attempts := 0
	for _, e := range es {
		if e.Event != "worked" || e.Milestone != n {
			continue
		}
		attempts++
		for _, f := range strings.Fields(e.Detail) {
			if v, ok := strings.CutPrefix(f, "duration="); ok {
				if d, err := time.ParseDuration(v); err == nil {
					total += d
				}
			}
		}
	}
	if attempts == 0 {
		return ""
	}
	s := fmt.Sprintf(" [cost: %d worker attempt(s), %s of worker time (budget %s each)", attempts, total.Round(time.Minute), r.Cfg.Roles[config.RoleWorker].MaxTime.Duration)
	if add, del := diffSize(readFile(r.P.Diff(n, accepted))); add+del > 0 {
		s += fmt.Sprintf(", change +%d/-%d lines", add, del)
	}
	return s + "]"
}

// diffSize counts added and removed lines in a unified diff.
func diffSize(diff string) (add, del int) {
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "+++ ") || strings.HasPrefix(l, "--- "):
		case strings.HasPrefix(l, "+"):
			add++
		case strings.HasPrefix(l, "-"):
			del++
		}
	}
	return add, del
}

func (r *Run) stepPlan(ctx context.Context) error {
	if r.S.MilestoneTitle != "" || r.S.Milestone == 0 {
		// Previous milestone finished (or none yet): plan a new number.
		r.S.Milestone++
		r.S.MilestoneTitle = ""
	}
	r.S.Attempt, r.S.PrevAttempt, r.S.Rejections, r.S.Continuations = 0, 0, 0, 0
	r.discardCandidate()
	r.S.MilestoneKind, r.S.MilestoneAsset = "", ""
	r.S.WorkerOutOfTime = false
	r.S.StuckRetries, r.S.WorkerNotice = 0, ""
	r.S.WorkerTrace, r.S.WorkerTraceVerdict = "", ""
	r.S.WorkerExit = ""
	_ = os.Remove(r.P.Done())
	_ = os.Remove(r.P.Spec(r.S.Milestone))
	// Observations the planner commissioned run first, so it plans on
	// measured facts; standing ones only on the milestone's first round.
	if err := r.refreshAssessments(ctx, r.S.AssessRounds == 0); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	d := r.baseData()
	d.FilesystemNote = r.fsNote(config.RolePlanner)
	d.History = r.history(8)
	d.Assessments, d.AssessmentsLog = r.assessmentBriefing(), r.P.AssessmentLog()
	d.AssessRoundsLeft = max(0, r.Cfg.Limits.AssessmentRounds-r.S.AssessRounds)
	d.MaxAssessments, d.MaxStanding = maxAssessments, maxStanding

	var parsed *spec.Milestone
	var asked *spec.AssessmentRequest
	seed := map[string]string{outState: r.P.StateDoc(), outRoadmap: r.P.Roadmap()}
	out, err := r.invokeValidated(ctx, config.RolePlanner, r.P.PlannerPrompt(r.S.Milestone), d, seed, func(out string) error {
		var errs []string
		parsed, asked, errs = r.checkPlannerOut(out)
		if len(errs) == 0 && parsed != nil {
			if err := r.redFirst(ctx, parsed); err != nil {
				errs = append(errs, err.Error())
			}
		}
		if len(errs) > 0 {
			return errors.New(strings.Join(errs, "; "))
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := r.raiseConcerns(config.RolePlanner, out); err != nil {
		return err
	}
	newIDs, err := r.registerAssessments("planner", asked.New)
	if err != nil {
		return err
	}
	if err := r.cancelAssessments(fmt.Sprintf("the planner (m%03d)", r.S.Milestone), asked.Cancel); err != nil {
		return err
	}
	if asked.Has(spec.AssessOneOff) {
		// Not a plan yet: run the questions and call the planner again.
		r.S.AssessRounds++
		if err := r.runCommissioned(ctx, newIDs); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		r.ledger("assessment-round", fmt.Sprintf("round %d of %d: the planner asked %d question(s) before committing", r.S.AssessRounds, r.Cfg.Limits.AssessmentRounds, len(newIDs)))
		return r.save()
	}
	r.S.AssessRounds = 0
	if err := r.closeWeighed(fmt.Sprintf("the planner (m%03d)", r.S.Milestone)); err != nil {
		return err
	}
	r.S.PlansSinceDirection++
	r.S.DirectionPending = false
	r.S.Hygiene = nil
	dst := map[string]string{outState: r.P.StateDoc()}
	// Keep only a valid roadmap: when the planner declares done or escalates
	// it is not required to write one, and the last good one must survive.
	if spec.ValidateRoadmap(readFile(filepath.Join(out, outRoadmap)), roadmapMaxItems) == nil {
		dst[outRoadmap] = r.P.Roadmap()
	}
	escalation := readFile(filepath.Join(out, outEscalate))
	if strings.TrimSpace(escalation) != "" {
		if err := collect(out, map[string]string{outState: r.P.StateDoc(), outEscalate: r.P.PlanEscalation(r.S.Milestone)}); err != nil {
			return err
		}
		r.S.Notice = ""
		return r.escalate(fmt.Sprintf("the planner needs a human: %s (full text: %s). Act on it, then `ratchet resume --note \"...\"`", truncate(oneLine(escalation), 400), r.P.PlanEscalation(r.S.Milestone)))
	}
	if parsed == nil {
		dst[outDone] = r.P.Done()
	} else {
		dst[outSpec] = r.P.Spec(r.S.Milestone)
	}
	if err := collect(out, dst); err != nil {
		return err
	}
	r.S.Notice = ""
	if parsed == nil {
		return r.verifyDone(ctx)
	}
	r.saveRedReport(r.S.Milestone)
	r.S.MilestoneTitle = parsed.Title
	r.S.MilestoneKind, r.S.MilestoneAsset = parsed.Kind, parsed.Asset
	r.S.Attempt = 1
	r.S.Phase = PhaseWork
	kind := parsed.Kind
	if parsed.Kind == spec.KindAsset {
		kind += ":" + parsed.Asset
	}
	r.ledgerHeadline("planned", fmt.Sprintf("%s (%s, %s)", quoteTitle(parsed.Title), kind, count(len(parsed.Checks), "check")), "["+kind+"] "+strings.Join(parsed.Checks, " && "))
	return r.save()
}

// verifyDone runs the goal's own checks when the planner claims completion.
func (r *Run) verifyDone(ctx context.Context) error {
	cmds := spec.ChecksBlock(readFile(r.P.Goal()))
	r.announceChecks("goal check", len(cmds))
	rs, pass := RunChecks(ctx, r.S.Workdir, cmds, r.Cfg.Limits.CheckTimeout.Duration, r.checkWrapper(), r.checkEnv()...)
	r.echoChecks("goal check", rs)
	_ = os.WriteFile(r.P.GoalChecks(), []byte(FormatChecks("Goal checks", rs, pass)), 0o644)
	if r.S.Git {
		_ = gitx.ResetHard(r.S.Workdir, "HEAD")
	}
	if !pass {
		r.S.Notice = fmt.Sprintf("You claimed the goal is done, but these goal checks failed: %s. Full output: %s", failedSummary(rs), r.P.GoalChecks())
		r.ledgerHeadline("done-refuted", "planner claimed done; goal checks: "+checksSummary(rs), r.S.Notice)
		if env := envFailures(rs); len(env) > 0 {
			// The goal's checks are locked and no milestone can change the
			// environment, so planning on would only spend time on it.
			return r.escalate(fmt.Sprintf("goal checks failed because the environment refused writes outside the working directory, which no milestone can fix: %s. "+
				"Make what they need writable or available (e.g. sandbox.writable in the ratchet config), then `ratchet resume --note \"...\"`. Full output: %s",
				strings.Join(env, "; "), r.P.GoalChecks()))
		}
		return r.save()
	}
	if held, err := r.holdCompletion(); held || err != nil {
		return err
	}
	r.S.Phase = PhaseComplete
	r.ledgerHeadline("complete", fmt.Sprintf("goal met: %s accepted, goal checks: %s", count(r.S.Accepted, "milestone"), checksSummary(rs)), readFile(r.P.Done()))
	r.roundUp(rs)
	return r.save()
}

func (r *Run) stepWork(ctx context.Context) error {
	n, a := r.S.Milestone, r.S.Attempt
	// Idempotent entry: discard leftovers from a crashed or killed earlier try.
	if r.S.Git {
		r.repairGitMarker("an earlier attempt")
		if err := gitx.ResetHard(r.S.Workdir, "HEAD"); err != nil {
			return err
		}
	}
	_ = os.Remove(r.P.Handoff(n, a))
	if err := os.MkdirAll(r.P.AttemptDir(n, a), 0o755); err != nil {
		return err
	}
	d := r.baseData()
	d.FilesystemNote = r.fsNote(config.RoleWorker)
	var seed map[string]string
	if r.isAssetMilestone() && r.S.PrevAttempt > 0 {
		seed = map[string]string{outRecipe: r.P.Recipe(n, r.S.PrevAttempt), outPurpose: r.P.Purpose(n, r.S.PrevAttempt)}
	}
	out, err := r.prepareOut(config.RoleWorker, &d, seed)
	if err != nil {
		return err
	}
	d.Feedback = r.S.WorkerNotice
	res, err := r.invoke(ctx, config.RoleWorker, r.P.Prompt(n, a, config.RoleWorker), d)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	r.S.WorkerNotice = ""
	r.guardReadOnly(config.RoleWorker)
	if err := r.checkDeclined(config.RoleWorker, out); err != nil {
		return err
	}
	if nonEmpty(filepath.Join(out, outBlocked)) {
		return r.block(out)
	}
	if retried, err := r.judgeUnfinished(res); retried || err != nil {
		return err
	}
	if err := collect(out, map[string]string{outHandoff: r.P.Handoff(n, a), outRecipe: r.P.Recipe(n, a), outPurpose: r.P.Purpose(n, a)}); err != nil {
		return err
	}
	if !nonEmpty(r.P.Handoff(n, a)) {
		why := fmt.Sprintf("It exited with code %d.", res.ExitCode)
		if res.OutOfTime {
			why = fmt.Sprintf("It used its whole %s time budget and was stopped before writing one, so the work is probably unfinished: judge what is in the working directory (or its recipe) on its merits; `continue` may be appropriate.", res.Duration.Round(time.Minute))
		}
		_ = os.WriteFile(r.P.Handoff(n, a), []byte("(ratchet) The worker wrote no handoff. "+why+"\n"), 0o644)
	}
	if r.S.Git && !r.isAssetMilestone() {
		if _, err := gitx.CommitAll(r.S.Workdir, fmt.Sprintf("ratchet: m%03d attempt %d (candidate)", n, a)); err != nil {
			return err
		}
	}
	r.S.Phase = PhaseCheck
	r.S.WorkerOutOfTime = res.OutOfTime
	r.S.WorkerExit = r.workerExit(res)
	detail := fmt.Sprintf("exit=%d out_of_time=%v killed=%v duration=%s", res.ExitCode, res.OutOfTime, res.TimedOut, res.Duration.Round(time.Second))
	if r.S.WorkerTraceVerdict != "" {
		detail += " trace=" + r.S.WorkerTraceVerdict
	}
	if r.lastFallback {
		detail += " model=fallback"
	}
	r.ledgerHeadline("worked", workedHeadline(res, r.S.WorkerTraceVerdict, r.lastFallback), detail)
	return r.save()
}

// workerExit describes how a worker's session ended, for the reviewer and a
// continuing worker, who otherwise tend to assume it ran out of time.
func (r *Run) workerExit(res *harness.Result) string {
	budget := r.Cfg.Roles[config.RoleWorker].MaxTime.Duration
	used := res.Duration.Round(time.Second)
	switch {
	case res.Stalled:
		return fmt.Sprintf("ratchet stopped it after %s of its %s budget: nothing it wrote changed for %s.", used, budget, r.Cfg.Limits.StallAfter.Duration)
	case res.OutOfTime:
		return fmt.Sprintf("it used its whole %s budget (ran %s) and was stopped.", budget, used)
	case res.ExitCode != 0:
		return fmt.Sprintf("it exited with code %d after %s of its %s budget, so it was NOT out of time: it ended for another reason, e.g. its harness gave up or crashed. The harness's last output:\n```\n%s\n```", res.ExitCode, used, budget, logTail(r.logPath(config.RoleWorker), 8))
	default:
		return fmt.Sprintf("it finished by itself (exit 0) after %s of its %s budget.", used, budget)
	}
}

func (r *Run) stepCheck(ctx context.Context) error {
	n, a := r.S.Milestone, r.S.Attempt
	m, err := r.parseMilestone(readFile(r.P.Spec(n)), n)
	if err != nil {
		return fmt.Errorf("spec became invalid: %w", err)
	}
	buildReport, built := "", true
	if r.isAssetMilestone() {
		if buildReport, built, err = r.buildAsset(ctx); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	var rs []CheckResult
	pass := false
	if built {
		r.announceChecks("check", len(m.Checks))
		rs, pass = RunChecks(ctx, r.S.Workdir, m.Checks, r.Cfg.Limits.CheckTimeout.Duration, r.checkWrapper(), r.checkEnv()...)
		r.echoChecks("check", rs)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	report := FormatChecks("Milestone checks", rs, pass)
	if buildReport != "" {
		report += "\n" + buildReport
	}
	if err := os.WriteFile(r.P.Checks(n, a), []byte(report), 0o644); err != nil {
		return err
	}
	flagsText, nflags := formatFlags(nil), 0
	diff := "(not a git run: no diff is available; inspect the files in the working directory)\n"
	if r.isAssetMilestone() {
		if r.S.Git {
			if err := gitx.ResetHard(r.S.Workdir, "HEAD"); err != nil {
				return err
			}
		}
		diff = r.assetReport()
	} else if r.S.Git {
		// Checks must leave no trace in what gets committed.
		if err := gitx.ResetHard(r.S.Workdir, "HEAD"); err != nil {
			return err
		}
		if diff, err = gitx.Diff(r.S.Workdir, r.S.Notch); err != nil {
			return err
		}
		if strings.TrimSpace(diff) == "" {
			diff = "(empty: the worker changed nothing)\n"
		}
		allowed := m.AllowedPaths
		if len(allowed) > 0 && slices.Contains(r.Cfg.LabToolsFor(config.RoleWorker), config.ToolHypothesis) {
			// The lab belongs to the whole run: a worker adds instruments and
			// evidence there whatever its milestone's paths.
			allowed = append(slices.Clip(allowed), lab.Dir)
		}
		fs, err := changeFlags(r.S.Workdir, r.S.Notch, allowed, m.NamedPaths, r.Cfg.Limits.MaxFileBytes)
		if err != nil {
			return err
		}
		flagsText, nflags = formatFlags(fs), len(fs)
		if r.Verbose != nil {
			for _, f := range fs {
				fmt.Fprintf(r.Verbose, "[flag] %s: %s\n", f.Path, f.Reason)
			}
		}
	}
	if err := r.runMilestoneAssessments(ctx); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := os.WriteFile(r.P.Diff(n, a), []byte(diff), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(r.P.Flags(n, a), []byte(flagsText), 0o644); err != nil {
		return err
	}
	r.S.ChecksPassed = pass
	r.S.Phase = PhaseReview
	r.ledgerHeadline("checked", checkedHeadline(rs, built, nflags), fmt.Sprintf("pass=%v flags=%d %s", pass, nflags, failedSummary(rs)))
	return r.save()
}

func (r *Run) stepReview(ctx context.Context) error {
	n, a := r.S.Milestone, r.S.Attempt
	d := r.baseData()
	d.FilesystemNote = r.fsNote(config.RoleReviewer)
	var rev *spec.Review
	out, err := r.invokeValidated(ctx, config.RoleReviewer, r.P.Prompt(n, a, config.RoleReviewer), d, nil, func(out string) error {
		var err error
		rev, err = checkReviewerOut(out)
		return err
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var dec *Declined
	if errors.As(err, &dec) {
		return err
	}
	if err == nil {
		if cerr := collect(out, map[string]string{outReview: r.P.Review(n, a)}); cerr != nil {
			return cerr
		}
		if cerr := r.raiseConcerns(config.RoleReviewer, out); cerr != nil {
			return cerr
		}
	}
	if err != nil {
		// Two unusable reviews: fail safe.
		rev = &spec.Review{Verdict: spec.Reject, Reason: "ratchet: no valid review was produced (" + err.Error() + ")", DeadEnd: "review could not be completed; work discarded"}
	}
	if rev.Verdict == spec.Accept && !r.S.ChecksPassed {
		rev.Verdict = spec.Reject
		rev.Reason = "ratchet override: reviewer accepted but checks failed. " + rev.Reason
	}
	if rev.Verdict == spec.Continue && r.S.Continuations >= r.Cfg.Limits.MaxContinuations {
		rev.Verdict = spec.Reject
		rev.Reason = "ratchet override: continuation limit reached. " + rev.Reason
	}
	if rev.Verdict == spec.Reject && rev.DeadEnd == "" {
		rev.DeadEnd = firstLine(rev.Reason)
	}
	switch rev.Verdict {
	case spec.Accept:
		return r.accept(rev)
	case spec.Respec:
		return r.respec(rev)
	case spec.Continue:
		r.discardCandidate()
		r.S.Continuations++
		r.S.PrevAttempt = a
		r.S.Attempt++
		r.S.Phase = PhaseWork
		r.ledgerHeadline("continued", fmt.Sprintf("unfinished → worker continues as attempt %d: %s", r.S.Attempt, brief(rev.Reason)), rev.Reason)
		return r.save()
	default:
		return r.reject(rev)
	}
}

func (r *Run) accept(rev *spec.Review) error {
	n := r.S.Milestone
	if r.isAssetMilestone() {
		detail, err := r.acceptAsset()
		if err != nil {
			return err
		}
		r.S.Accepted++
		r.S.ConsecutiveAbandoned, r.S.ConsecutiveBlocked = 0, 0
		r.S.Phase = PhasePlan
		r.ledgerHeadline("accepted", r.acceptedHeadline(), detail+": "+rev.Reason)
		return r.save()
	}
	if r.S.Git {
		msg := fmt.Sprintf("ratchet(m%03d): %s\n\n%s\n\nRatchet-Run: %s", n, r.S.MilestoneTitle, rev.Reason, r.S.ID)
		sha, err := gitx.Squash(r.S.Workdir, r.S.Notch, msg)
		if err != nil {
			return err
		}
		r.S.Notch = sha
		_ = gitx.UpdateRef(r.S.Workdir, fmt.Sprintf("refs/ratchet/%s/notch/%03d", r.S.ID, n), sha)
	}
	if r.isInquiry() {
		r.S.Notice = strings.TrimSpace(r.S.Notice + "\n" + r.inquiryNotice(n))
	}
	r.S.Accepted++
	r.S.ConsecutiveAbandoned, r.S.ConsecutiveBlocked = 0, 0
	r.S.Phase = PhasePlan
	r.ledgerHeadline("accepted", r.acceptedHeadline(), rev.Reason)
	return r.save()
}

// inquiryNotice tells the next planner which of an accepted inquiry's
// questions were settled, by what, and which are still open.
func (r *Run) inquiryNotice(n int) string {
	m, _ := spec.ParseMilestone(readFile(r.P.Spec(n)))
	if m == nil || len(m.Questions) == 0 {
		return ""
	}
	es, err := (&lab.Lab{Workdir: r.S.Workdir}).Notebook()
	if err != nil {
		return fmt.Sprintf("Inquiry m%03d (%q) was accepted, but its lab notebook cannot be read: %v", n, r.S.MilestoneTitle, err)
	}
	var settled, open []string
	for i, q := range lab.Questions(es, n, len(m.Questions)) {
		label := fmt.Sprintf("%s (%s)", q.ID, m.Questions[i])
		if len(q.Settled) > 0 {
			settled = append(settled, label+": "+strings.Join(q.Settled, "; "))
		} else {
			open = append(open, label)
		}
	}
	b := fmt.Sprintf("Inquiry m%03d (%q) was accepted. Settled: %s.", n, r.S.MilestoneTitle, strings.Join(settled, " | "))
	if len(open) > 0 {
		b += " Still open: " + strings.Join(open, " | ") + ". Ask an open question again (in a new inquiry) only if the goal still needs its answer."
	}
	return b + " Build on the settled answers, citing them as H<n>."
}

// block handles a worker that stopped because it needs something outside
// its milestone. This is a legitimate outcome, not a failure: the attempt's
// changes are discarded, but no dead end or rejection is recorded, and the
// next planner is told to meet the need first and then re-plan the work.
func (r *Run) block(out string) error {
	n, a := r.S.Milestone, r.S.Attempt
	if err := collect(out, map[string]string{outBlocked: r.P.Blocked(n, a), outHandoff: r.P.Handoff(n, a)}); err != nil {
		return err
	}
	if r.S.Git && !r.isAssetMilestone() {
		if err := gitx.ResetHard(r.S.Workdir, r.S.Notch); err != nil {
			return err
		}
	}
	r.discardCandidate()
	report := readFile(r.P.Blocked(n, a))
	need := spec.Section(report, "need")
	if need == "" {
		need = report
	}
	need = truncate(oneLine(need), 400)
	r.ledgerHeadline("blocked", quoteTitle(r.S.MilestoneTitle)+" paused; worker needs: "+brief(need), need)
	r.S.ConsecutiveBlocked++
	r.S.Rejections, r.S.Continuations, r.S.PrevAttempt = 0, 0, 0
	r.S.Phase = PhasePlan
	if r.S.ConsecutiveBlocked >= r.Cfg.Limits.MaxConsecutiveBlocked {
		return r.escalate(fmt.Sprintf("workers were blocked %d times in a row without an accepted milestone; latest need: %s (see %s). Provide it or guide the planner with `ratchet resume --note \"...\"`", r.S.ConsecutiveBlocked, need, r.P.Blocked(n, a)))
	}
	r.S.Notice = fmt.Sprintf("Milestone %03d (%q) was PAUSED by its worker, who needs: %s\nFull report: %s\nPaused spec, to reuse once the need is met: %s", n, r.S.MilestoneTitle, need, r.P.Blocked(n, a), r.P.Spec(n))
	return r.save()
}

// discardAttempt throws away the current attempt's change, keeping it
// reachable under refs/ratchet/<id>/rejected/ for a human.
func (r *Run) discardAttempt() error {
	n, a := r.S.Milestone, r.S.Attempt
	r.discardCandidate()
	if r.S.Git && !r.isAssetMilestone() {
		head, err := gitx.Head(r.S.Workdir)
		if err != nil {
			return err
		}
		_ = gitx.UpdateRef(r.S.Workdir, fmt.Sprintf("refs/ratchet/%s/rejected/%03d-%d", r.S.ID, n, a), head)
		if err := gitx.ResetHard(r.S.Workdir, r.S.Notch); err != nil {
			return err
		}
	}
	return nil
}

// respec handles a reviewer's finding that the spec itself is defective: a
// retry of the same spec cannot succeed, so the milestone goes straight
// back to the planner with the diagnosis. Nothing is added to the dead
// ends - the approach did not fail, the spec did. It counts towards the
// consecutive-abandon limit, so a planner that keeps writing broken specs
// still reaches a human.
func (r *Run) respec(rev *spec.Review) error {
	n, a := r.S.Milestone, r.S.Attempt
	if err := r.discardAttempt(); err != nil {
		return err
	}
	r.ledgerHeadline("respec", quoteTitle(r.S.MilestoneTitle)+" has a defective spec: "+brief(rev.Reason), rev.Reason)
	r.S.Rejections, r.S.Continuations, r.S.PrevAttempt = 0, 0, 0
	r.S.ConsecutiveAbandoned++
	r.S.Phase = PhasePlan
	if r.S.ConsecutiveAbandoned >= r.Cfg.Limits.MaxConsecutiveAbandon {
		return r.escalate(fmt.Sprintf("%d milestones in a row were abandoned or sent back for respec; the plan needs human guidance (latest: %s). Resume with `ratchet resume --note \"...\"`", r.S.ConsecutiveAbandoned, r.P.Review(n, a)))
	}
	r.S.Notice = fmt.Sprintf("Milestone %03d (%q) was sent back for RESPEC: its reviewer found the SPEC defective, not the work.\nReviewer: %s\nDefective spec: %s\nThe worker's notes: %s\nRe-issue it with the defect fixed, keeping its intent unless the reviewer shows the premise itself is wrong.",
		n, r.S.MilestoneTitle, truncate(oneLine(rev.Reason), 800), r.P.Spec(n), r.P.Handoff(n, a))
	return r.save()
}

func (r *Run) reject(rev *spec.Review) error {
	n, a := r.S.Milestone, r.S.Attempt
	if err := r.discardAttempt(); err != nil {
		return err
	}
	line := fmt.Sprintf("- m%03d a%d (%s): %s\n", n, a, r.S.MilestoneTitle, oneLine(rev.DeadEnd))
	if f, err := os.OpenFile(r.P.DeadEnds(), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644); err == nil {
		_, _ = f.WriteString(line)
		f.Close()
	}
	detail := rev.Reason
	if !r.S.Git && !r.isAssetMilestone() {
		detail += " (not a git run: changes were NOT rolled back)"
	}
	r.ledgerHeadline("rejected", fmt.Sprintf("%s (rejection %d of %d): %s", quoteTitle(r.S.MilestoneTitle), r.S.Rejections+1, r.Cfg.Limits.MaxRejections, brief(rev.Reason)), detail)
	r.S.Rejections++
	r.S.Continuations = 0
	r.S.PrevAttempt = 0
	// A worker that used its whole budget will not do better with the same
	// spec and the same budget: re-plan instead of retrying.
	tooBig := r.S.WorkerOutOfTime
	if !tooBig && r.S.Rejections < r.Cfg.Limits.MaxRejections {
		r.S.Attempt++
		r.S.Phase = PhaseWork
		return r.save()
	}
	r.S.ConsecutiveAbandoned++
	if tooBig {
		r.ledgerHeadline("abandoned", quoteTitle(r.S.MilestoneTitle)+": too big, the worker used its whole time budget", "the worker used its whole time budget: the milestone is too big to retry as-is")
	} else {
		r.ledgerHeadline("abandoned", quoteTitle(r.S.MilestoneTitle)+" after "+count(r.S.Rejections, "rejection"), fmt.Sprintf("after %d rejections", r.S.Rejections))
	}
	if r.S.ConsecutiveAbandoned >= r.Cfg.Limits.MaxConsecutiveAbandon {
		r.S.Phase = PhasePlan
		return r.escalate(fmt.Sprintf("%d milestones in a row were abandoned; the plan needs human guidance (see %s). Resume with `ratchet resume --note \"...\"`", r.S.ConsecutiveAbandoned, r.P.DeadEnds()))
	}
	r.S.Notice = fmt.Sprintf("Milestone %03d (%q) was abandoned after %d rejections. Plan a SMALLER or DIFFERENT milestone. Read the dead ends file first.", n, r.S.MilestoneTitle, r.S.Rejections)
	if tooBig {
		r.S.Notice = fmt.Sprintf("Milestone %03d (%q) was TOO BIG: its worker used the entire %d-minute budget without finishing, so it was not retried. Its spec: %s. Split it and plan only the first piece, with ONE deliverable. If a slow tool run (full analysis, large export) is what consumed the time, make that an asset milestone: the worker only writes the recipe, and ratchet runs it with its own, longer time limit.", n, r.S.MilestoneTitle, int(r.Cfg.Roles[config.RoleWorker].MaxTime.Minutes()), r.P.Spec(n))
		r.S.Notice += r.traceAdvice()
	}
	r.S.Phase = PhasePlan
	return r.save()
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// truncate cuts s to at most n runes (never mid-character).
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
