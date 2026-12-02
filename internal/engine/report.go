package engine

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nicois/ratchet/internal/gitx"
)

// Status is the machine-readable summary printed by `status --json`.
type Status struct {
	ID             string   `json:"id"`
	Phase          Phase    `json:"phase"`
	RunDir         string   `json:"run_dir"`
	Workdir        string   `json:"workdir"`
	Git            bool     `json:"git"`
	Branch         string   `json:"branch,omitempty"`
	BaseCommit     string   `json:"base_commit,omitempty"`
	Notch          string   `json:"notch,omitempty"`
	Milestone      int      `json:"milestone"`
	MilestoneTitle string   `json:"milestone_title,omitempty"`
	Attempt        int      `json:"attempt"`
	Accepted       int      `json:"accepted"`
	Activity       Activity `json:"activity"`
	// Direction is the latest direction review; Threshold the risk at which
	// one stops the run; DirectionDueIn the planning rounds until the next
	// (0 = due now, -1 = disabled).
	Direction      *DirectionRecord `json:"direction,omitempty"`
	Threshold      string           `json:"escalate_at"`
	DirectionDueIn int              `json:"direction_due_in"`
	// Curation: passes so far, whether one is due before the next plan, and
	// the deliverable clean-ups waiting for the next planner.
	Curations     int      `json:"curations"`
	CuratePending bool     `json:"curate_pending,omitempty"`
	Hygiene       []string `json:"hygiene,omitempty"`
	// Fallback lists the roles currently on their fallback model.
	Fallback map[string]*FallbackHold `json:"fallback,omitempty"`
	// Concerns are those still open (all of them: files.concerns).
	Concerns []Concern `json:"open_concerns,omitempty"`
	// Assessments are the live ones (all of them: files.assessments).
	Assessments      []Assessment `json:"assessments,omitempty"`
	Notches          []string     `json:"notches,omitempty"`
	EscalationReason string       `json:"escalation_reason,omitempty"`
	Roadmap          []string     `json:"roadmap,omitempty"`
	// Recent are the last ledger events, oldest first (`ratchet log` has all).
	Recent         []LedgerEntry `json:"recent,omitempty"`
	Assets         []string      `json:"assets,omitempty"`
	Next           string        `json:"next"`
	ReviewCommands []string      `json:"review_commands,omitempty"`
	Files          Files         `json:"files"`
}

type Files struct {
	Goal      string `json:"goal"`
	State     string `json:"state"`
	DeadEnds  string `json:"dead_ends"`
	Resources string `json:"resources"`
	Assets    string `json:"assets"`
	Roadmap   string `json:"roadmap"`
	Spec      string `json:"spec,omitempty"` // the current milestone's spec
	Concerns  string `json:"concerns"`
	// Assessments is the registry; AssessmentLog every run's output.
	Assessments   string `json:"assessments"`
	AssessmentLog string `json:"assessment_log"`
	// RoundUp is what the run was for and how it ended (complete or
	// escalated runs only; also the branch's last commit in a git run).
	RoundUp string `json:"round_up,omitempty"`
	Ledger  string `json:"ledger"`
	Logs    string `json:"logs"`
}

func (r *Run) Status() Status {
	s := Status{
		ID: r.S.ID, Phase: r.S.Phase, RunDir: r.P.Dir, Workdir: r.S.Workdir, Git: r.S.Git,
		Branch: r.S.Branch, BaseCommit: r.S.BaseCommit, Notch: r.S.Notch,
		Milestone: r.S.Milestone, MilestoneTitle: r.S.MilestoneTitle, Attempt: r.S.Attempt,
		Accepted: r.S.Accepted, EscalationReason: r.S.EscalationReason,
		Files: Files{
			Goal: r.P.Goal(), State: r.P.StateDoc(), DeadEnds: r.P.DeadEnds(),
			Resources: r.P.Resources(), Ledger: r.P.Ledger(), Logs: r.P.Logs(),
			Assets: r.P.AssetsDoc(), Roadmap: r.P.Roadmap(),
		},
	}
	s.Activity = r.activity()
	s.Direction, s.Threshold, s.DirectionDueIn = r.S.Direction, r.EscalateAt(), r.DirectionDueIn()
	s.Curations, s.CuratePending, s.Hygiene = r.S.Curations, r.curateDue(), r.S.Hygiene
	for role, h := range r.S.Fallback {
		if r.usingFallback(role) {
			if s.Fallback == nil {
				s.Fallback = map[string]*FallbackHold{}
			}
			s.Fallback[role] = h
		}
	}
	s.Concerns, s.Files.Concerns = r.openConcerns(), r.P.Concerns()
	s.Files.Assessments, s.Files.AssessmentLog = r.P.Assessments(), r.P.AssessmentLog()
	if as, err := r.Assessments(); err == nil {
		for _, a := range as {
			if a.live() {
				s.Assessments = append(s.Assessments, a)
			}
		}
	}
	if LoadSettings(r.P).DirectionRequested {
		s.DirectionDueIn = 0
	}
	if r.S.Milestone > 0 && nonEmpty(r.P.Spec(r.S.Milestone)) {
		s.Files.Spec = r.P.Spec(r.S.Milestone)
	}
	if es, err := r.Ledger(); err == nil {
		if len(es) > recentEvents {
			es = es[len(es)-recentEvents:]
		}
		s.Recent = es
	}
	for _, l := range strings.Split(readFile(r.P.Roadmap()), "\n") {
		if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "#") {
			s.Roadmap = append(s.Roadmap, t)
		}
	}
	if m, err := r.manifest(); err == nil {
		for _, e := range m.Assets {
			s.Assets = append(s.Assets, fmt.Sprintf("%s (%.12s) %s", e.Name, e.ContentHash, e.Dir))
		}
	}
	if r.S.Git && r.S.Notch != r.S.BaseCommit {
		if log, err := gitx.Log(r.S.Workdir, r.S.BaseCommit, r.S.Notch); err == nil && log != "" {
			s.Notches = strings.Split(log, "\n")
		}
	}
	s.ReviewCommands = r.reviewCommands()
	if (r.S.Phase == PhaseComplete || r.S.Phase == PhaseEscalated) && nonEmpty(r.P.RoundUp()) {
		s.Files.RoundUp = r.P.RoundUp()
	}
	switch r.S.Phase {
	case PhaseAwaitConfirm:
		s.Next = fmt.Sprintf("human: review/edit %s (or `ratchet refine` to settle its open questions with an agent), then `ratchet confirm`", r.P.Goal())
	case PhaseEscalated:
		s.Next = fmt.Sprintf("human: read the escalation reason (or run `ratchet consult`), then `ratchet resume [--note \"guidance\"]` (continues in phase %s) or `ratchet abort`", r.DefaultResumePhase())
	case PhaseComplete:
		s.Next = "human: review the branch (see review_commands), then merge or discard"
	case PhaseAborted:
		s.Next = "nothing; the run was aborted"
	default:
		s.Next = "`ratchet run` to continue"
	}
	return s
}

const recentEvents = 12

// reviewCommands show a human the branch's accepted history and its diff.
func (r *Run) reviewCommands() []string {
	if !r.S.Git {
		return nil
	}
	base := r.S.BaseCommit
	if len(base) > 12 {
		base = base[:12]
	}
	return []string{
		fmt.Sprintf("git -C %s log --reverse %s..%s", r.S.RepoRoot, base, r.S.Branch),
		fmt.Sprintf("git -C %s diff %s...%s", r.S.RepoRoot, base, r.S.Branch),
	}
}

// Ledger returns every ledger event, oldest first.
func (r *Run) Ledger() ([]LedgerEntry, error) { return readLedger(r.P) }

// FormatEntry renders one ledger event on one line: its headline or, lacking
// one, its title and the first line of its detail. The text is cut to width
// runes; width <= 0 keeps it whole.
func FormatEntry(e LedgerEntry, width int) string {
	title, d := "", e.Headline
	if d == "" {
		d = firstLine(e.Detail)
		if e.Title != "" {
			title = " \"" + e.Title + "\""
		}
	}
	if width > 0 {
		d = truncate(d, width)
	}
	if d != "" {
		d = ": " + d
	}
	return fmt.Sprintf("%s  %-8s  %-12s%s%s", e.Time.Local().Format("01-02 15:04"), e.milestoneLabel(), e.Event, title, d)
}

// Text renders a status for humans and calling agents.
func (s Status) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "ratchet run %s\n", s.ID)
	fmt.Fprintf(&b, "  phase:      %s\n", s.Phase)
	if s.Milestone > 0 {
		fmt.Fprintf(&b, "  milestone:  %03d attempt %d %s\n", s.Milestone, s.Attempt, s.MilestoneTitle)
	}
	fmt.Fprintf(&b, "  accepted:   %d milestone(s)\n", s.Accepted)
	b.WriteString("  now:        " + s.Activity.describe(s.Phase) + "\n")
	fmt.Fprintf(&b, "  workdir:    %s\n", s.Workdir)
	if s.Git {
		fmt.Fprintf(&b, "  branch:     %s\n", s.Branch)
	} else {
		b.WriteString("  git:        no (files edited in place, no rollback)\n")
	}
	fmt.Fprintf(&b, "  run dir:    %s\n", s.RunDir)
	if s.EscalationReason != "" {
		fmt.Fprintf(&b, "  escalated:  %s\n", s.EscalationReason)
	}
	b.WriteString("  direction:  " + s.directionLine() + "\n")
	if d := s.Direction; d != nil && d.Instruction != "" {
		fmt.Fprintf(&b, "              instruction: %s\n", truncate(oneLine(d.Instruction), 200))
	}
	roles := make([]string, 0, len(s.Fallback))
	for role := range s.Fallback {
		roles = append(roles, role)
	}
	sort.Strings(roles)
	for _, role := range roles {
		h := s.Fallback[role]
		fmt.Fprintf(&b, "  fallback:   %s on the fallback model through m%03d (its standard model declined %d time(s) in a row)\n", role, h.Until, h.Streak)
	}
	if s.Curations > 0 || s.CuratePending {
		fmt.Fprintf(&b, "  curation:   %d pass(es)", s.Curations)
		if s.CuratePending {
			b.WriteString("; next pass due before the next plan")
		}
		b.WriteString("\n")
		for _, h := range s.Hygiene {
			fmt.Fprintf(&b, "              clean-up for the planner: %s\n", truncate(oneLine(h), 180))
		}
	}
	if len(s.Concerns) > 0 {
		b.WriteString("  concerns (open; closed by direction reviews or the curator):\n")
		for _, c := range s.Concerns {
			fmt.Fprintf(&b, "    %s\n", truncate(oneLine(c.Line()), 200))
		}
	}
	if len(s.Assessments) > 0 {
		b.WriteString("  assessments (`ratchet assess` for results):\n")
		for _, a := range s.Assessments {
			fmt.Fprintf(&b, "    %s\n", truncate(oneLine(a.Line()), 200))
		}
	}
	if len(s.Roadmap) > 0 {
		b.WriteString("  roadmap (advisory):\n")
		for _, l := range s.Roadmap {
			fmt.Fprintf(&b, "    %s\n", l)
		}
	}
	if len(s.Recent) > 0 {
		b.WriteString("  recent (`ratchet log` for all):\n")
		for _, e := range s.Recent {
			fmt.Fprintf(&b, "    %s\n", FormatEntry(e, 100))
		}
	}
	if len(s.Assets) > 0 {
		b.WriteString("  assets:\n")
		for _, a := range s.Assets {
			fmt.Fprintf(&b, "    %s\n", a)
		}
	}
	if len(s.Notches) > 0 {
		b.WriteString("  notches:\n")
		for _, n := range s.Notches {
			fmt.Fprintf(&b, "    %s\n", n)
		}
	}
	if s.Files.RoundUp != "" {
		fmt.Fprintf(&b, "  round-up:   %s\n", s.Files.RoundUp)
	}
	for _, c := range s.ReviewCommands {
		fmt.Fprintf(&b, "  review:     %s\n", c)
	}
	fmt.Fprintf(&b, "  next:       %s\n", s.Next)
	return b.String()
}

func (a Activity) describe(phase Phase) string {
	if !a.Running {
		if phase.Stops() || phase == PhaseComplete {
			return "idle (" + string(phase) + ")"
		}
		return "idle: no runner (`ratchet run` to continue)"
	}
	out := fmt.Sprintf("runner pid %d", a.PID)
	switch {
	case a.Role == "checks":
		return out + ", running checks"
	case a.Role == "":
		return out
	}
	out += ", " + a.Role
	if !a.Since.IsZero() {
		out += fmt.Sprintf(" for %s", time.Since(a.Since).Round(time.Minute))
	}
	if !a.Deadline.IsZero() {
		out += fmt.Sprintf(" (stops by %s)", a.Deadline.Local().Format("15:04"))
	}
	if a.Log != "" {
		out += "; log " + a.Log
	}
	return out
}

func (s Status) directionLine() string {
	var b strings.Builder
	if d := s.Direction; d != nil {
		fmt.Fprintf(&b, "review %d at %s: %s, risk %s", d.N, d.At.Local().Format("01-02 15:04"), d.Verdict, d.Risk)
		if d.Escalated {
			b.WriteString(" (stopped the run)")
		}
		b.WriteString("; ")
	} else {
		b.WriteString("no review yet; ")
	}
	switch {
	case s.DirectionDueIn < 0:
		b.WriteString("scheduled reviews off")
	case s.DirectionDueIn == 0:
		b.WriteString("next review due now")
	default:
		fmt.Fprintf(&b, "next in %d planning round(s)", s.DirectionDueIn)
	}
	fmt.Fprintf(&b, "; stops at risk %s", s.Threshold)
	return b.String()
}
