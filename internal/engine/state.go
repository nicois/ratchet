package engine

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

type Phase string

const (
	PhaseAssess       Phase = "assess"
	PhaseAwaitConfirm Phase = "awaiting_confirmation"
	PhasePlan         Phase = "plan"
	PhaseWork         Phase = "work"
	PhaseCheck        Phase = "check"
	PhaseReview       Phase = "review"
	PhaseEscalated    Phase = "escalated"
	PhaseComplete     Phase = "complete"
	PhaseAborted      Phase = "aborted"
)

// Terminal phases stop the run loop; only a human action moves them on.
func (p Phase) Stops() bool {
	switch p {
	case PhaseAwaitConfirm, PhaseEscalated, PhaseComplete, PhaseAborted:
		return true
	}
	return false
}

// State is persisted as state.json in the run directory. It is the only
// control-flow memory ratchet has.
type State struct {
	ID         string `json:"id"`
	Slug       string `json:"slug"`
	Phase      Phase  `json:"phase"`
	Git        bool   `json:"git"`
	RepoRoot   string `json:"repo_root,omitempty"`
	Workdir    string `json:"workdir"`
	Branch     string `json:"branch,omitempty"`
	BaseCommit string `json:"base_commit,omitempty"`
	Notch      string `json:"notch,omitempty"` // last accepted commit
	ConfigPath string `json:"config_path,omitempty"`
	GitMarker  string `json:"git_marker,omitempty"` // contents of the worktree's .git file

	Milestone      int    `json:"milestone"`
	MilestoneTitle string `json:"milestone_title,omitempty"`
	Attempt        int    `json:"attempt"`
	PrevAttempt    int    `json:"prev_attempt,omitempty"` // set while continuing
	Rejections     int    `json:"rejections"`
	Continuations  int    `json:"continuations"`
	ChecksPassed   bool   `json:"checks_passed"`
	// WorkerOutOfTime records that the latest worker used its whole budget.
	WorkerOutOfTime bool `json:"worker_out_of_time,omitempty"`
	// WorkerExit describes how the latest worker's session ended.
	WorkerExit string `json:"worker_exit,omitempty"`
	// StuckRetries counts this milestone's attempts retried because the
	// worker stalled or looped; WorkerNotice is the next worker's note
	// about it. WorkerTrace/WorkerTraceVerdict summarise the latest
	// unfinished worker's session for the planner (see package trace).
	StuckRetries       int    `json:"stuck_retries,omitempty"`
	WorkerNotice       string `json:"worker_notice,omitempty"`
	WorkerTrace        string `json:"worker_trace,omitempty"`
	WorkerTraceVerdict string `json:"worker_trace_verdict,omitempty"`
	// Asset milestones (MilestoneKind == "asset").
	MilestoneKind       string `json:"milestone_kind,omitempty"`
	MilestoneAsset      string `json:"milestone_asset,omitempty"`
	Candidate           string `json:"candidate,omitempty"` // built content dir awaiting review
	CandidateRecipeHash string `json:"candidate_recipe_hash,omitempty"`
	CandidateReused     bool   `json:"candidate_reused,omitempty"` // came from the shared store
	Accepted            int    `json:"accepted"`

	ConsecutiveAbandoned int    `json:"consecutive_abandoned"`
	ConsecutiveBlocked   int    `json:"consecutive_blocked"`
	AutoConfirm          bool   `json:"auto_confirm,omitempty"`
	GoalHash             string `json:"goal_hash,omitempty"`
	Notice               string `json:"notice,omitempty"` // message for the next planner
	EscalationReason     string `json:"escalation_reason,omitempty"`
	ResumePhase          Phase  `json:"resume_phase,omitempty"`
	// ResumeReplans makes a plain `resume` re-plan instead of returning to
	// ResumePhase (set when retrying the in-flight spec would be pointless).
	ResumeReplans bool `json:"resume_replans,omitempty"`
	// GoalRuling lists the goal-level concerns a stop asked the human to
	// settle; the next resume closes them with its note as the ruling.
	GoalRuling []int `json:"goal_ruling,omitempty"`
	// Declined marks a stop caused by an agent's refusal.
	Declined bool `json:"declined,omitempty"`
	// Fallback holds, per role, while it uses the fallback model.
	Fallback map[string]*FallbackHold `json:"fallback,omitempty"`

	// Direction reviews: planning rounds since the last one, how many have
	// run, the latest result, and whether the next planner still has to
	// see it.
	PlansSinceDirection int              `json:"plans_since_direction,omitempty"`
	DirectionReviews    int              `json:"direction_reviews,omitempty"`
	Direction           *DirectionRecord `json:"direction,omitempty"`
	DirectionPending    bool             `json:"direction_pending,omitempty"`

	// Curation: whether a pass is due before the next plan, how many have
	// run, and the deliverable clean-ups the next planner should schedule.
	CuratePending bool     `json:"curate_pending,omitempty"`
	Curations     int      `json:"curations,omitempty"`
	Hygiene       []string `json:"hygiene,omitempty"`

	// AssessRounds counts the current milestone's planning rounds that
	// stopped to have one-off assessments run (see assessments.go).
	AssessRounds int `json:"assess_rounds,omitempty"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Layout of a run directory.
type Paths struct{ Dir string }

func (p Paths) State() string      { return filepath.Join(p.Dir, "state.json") }
func (p Paths) Lock() string       { return filepath.Join(p.Dir, "lock") }
func (p Paths) Pid() string        { return filepath.Join(p.Dir, "runner.pid") }
func (p Paths) Ledger() string     { return filepath.Join(p.Dir, "ledger.jsonl") }
func (p Paths) Goal() string       { return filepath.Join(p.Dir, "GOAL.md") }
func (p Paths) GoalLocked() string { return filepath.Join(p.Dir, ".GOAL.confirmed.md") }
func (p Paths) Resources() string  { return filepath.Join(p.Dir, "RESOURCES.md") }
func (p Paths) StateDoc() string   { return filepath.Join(p.Dir, "STATE.md") }
func (p Paths) DeadEnds() string   { return filepath.Join(p.Dir, "DEAD_ENDS.md") }
func (p Paths) Roadmap() string    { return filepath.Join(p.Dir, "ROADMAP.md") }
func (p Paths) Direction() string  { return filepath.Join(p.Dir, "DIRECTION.md") }
func (p Paths) Settings() string   { return filepath.Join(p.Dir, "settings.json") }
func (p Paths) DirectionHistory(n int) string {
	return filepath.Join(p.Dir, "direction", fmt.Sprintf("%03d.md", n))
}
func (p Paths) CurationDir(n int) string {
	return filepath.Join(p.Dir, "curation", fmt.Sprintf("%03d", n))
}
func (p Paths) Consult() string { return filepath.Join(p.Dir, "consult") }
func (p Paths) Refine() string  { return filepath.Join(p.Dir, "refine") }

// Amendments keeps each locked goal a human replaced (see Run.amendGoal).
func (p Paths) Amendments() string { return filepath.Join(p.Dir, "amendments") }
func (p Paths) DirectionPrompt(n int) string {
	return filepath.Join(p.Dir, "direction", fmt.Sprintf("prompt-%03d.md", n))
}
func (p Paths) Done() string       { return filepath.Join(p.Dir, "DONE.md") }
func (p Paths) GoalChecks() string { return filepath.Join(p.Dir, "goal-checks.md") }
func (p Paths) Logs() string       { return filepath.Join(p.Dir, "logs") }

// ValidateTool is where ratchet writes the harness's validate tool.
func (p Paths) ValidateTool() string { return filepath.Join(p.Dir, "tools", "ratchet-validate.ts") }

// LabTool is where ratchet writes the harness's lab tools.
func (p Paths) LabTool() string      { return filepath.Join(p.Dir, "tools", "ratchet-lab.ts") }
func (p Paths) RunnerLog() string    { return filepath.Join(p.Dir, "logs", "runner.log") }
func (p Paths) AssessPrompt() string { return filepath.Join(p.Dir, "prompt-assessor.md") }

// AssetsRoot is the shared asset store for every run in this state base.
func (p Paths) AssetsRoot() string { return filepath.Join(filepath.Dir(filepath.Dir(p.Dir)), "assets") }

// AssetsView holds one symlink per asset available to this run.
func (p Paths) AssetsView() string { return filepath.Join(p.Dir, "assets") }
func (p Paths) Manifest() string   { return filepath.Join(p.Dir, "assets.json") }
func (p Paths) AssetsDoc() string  { return filepath.Join(p.Dir, "ASSETS.md") }

func (p Paths) MilestoneDir(n int) string {
	return filepath.Join(p.Dir, "milestones", fmt.Sprintf("%03d", n))
}
func (p Paths) Spec(n int) string { return filepath.Join(p.MilestoneDir(n), "spec.md") }
func (p Paths) PlannerPrompt(n int) string {
	return filepath.Join(p.MilestoneDir(n), "prompt-planner.md")
}
func (p Paths) AttemptDir(n, a int) string {
	return filepath.Join(p.MilestoneDir(n), fmt.Sprintf("attempt-%d", a))
}
func (p Paths) Handoff(n, a int) string { return filepath.Join(p.AttemptDir(n, a), "HANDOFF.md") }
func (p Paths) Checks(n, a int) string  { return filepath.Join(p.AttemptDir(n, a), "checks.md") }
func (p Paths) Diff(n, a int) string    { return filepath.Join(p.AttemptDir(n, a), "diff.patch") }
func (p Paths) Review(n, a int) string  { return filepath.Join(p.AttemptDir(n, a), "review.md") }
func (p Paths) Flags(n, a int) string   { return filepath.Join(p.AttemptDir(n, a), "flags.md") }
func (p Paths) Trace(n, a int) string   { return filepath.Join(p.AttemptDir(n, a), "trace.md") }
func (p Paths) Blocked(n, a int) string { return filepath.Join(p.AttemptDir(n, a), "BLOCKED.md") }
func (p Paths) PlanEscalation(n int) string {
	return filepath.Join(p.MilestoneDir(n), "ESCALATE.md")
}
func (p Paths) Recipe(n, a int) string  { return filepath.Join(p.AttemptDir(n, a), "recipe.sh") }
func (p Paths) Purpose(n, a int) string { return filepath.Join(p.AttemptDir(n, a), "PURPOSE") }

// OutDir is the fresh, writable directory for one role invocation. Roles
// write only here; ratchet validates and copies results into the run state.
func (p Paths) OutDir(n, a int, role string) string {
	return filepath.Join(p.Dir, "out", fmt.Sprintf("m%03d-a%d-%s", n, a, role))
}

// Session is where a role invocation's harness transcript is kept.
func (p Paths) Session(n, a int, role string) string {
	return filepath.Join(p.Dir, "sessions", fmt.Sprintf("m%03d-a%d-%s", n, a, role))
}
func (p Paths) Prompt(n, a int, role string) string {
	return filepath.Join(p.AttemptDir(n, a), "prompt-"+role+".md")
}

func loadState(p Paths) (*State, error) {
	b, err := os.ReadFile(p.State())
	if err != nil {
		return nil, err
	}
	var s State
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", p.State(), err)
	}
	return &s, nil
}

func saveState(p Paths, s *State) error {
	s.UpdatedAt = time.Now().UTC()
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(p.State(), append(b, '\n'))
}

// LedgerEntry is one append-only event.
type LedgerEntry struct {
	Time      time.Time `json:"time"`
	Event     string    `json:"event"`
	Milestone int       `json:"milestone,omitempty"`
	Attempt   int       `json:"attempt,omitempty"`
	Title     string    `json:"title,omitempty"`
	Commit    string    `json:"commit,omitempty"`
	Headline  string    `json:"headline,omitempty"` // one line for operators; see Summary
	Detail    string    `json:"detail,omitempty"`
}

func appendLedger(p Paths, e LedgerEntry) error {
	e.Time = time.Now().UTC()
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(p.Ledger(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

func readLedger(p Paths) ([]LedgerEntry, error) {
	b, err := os.ReadFile(p.Ledger())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []LedgerEntry
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line == "" {
			continue
		}
		var e LedgerEntry
		if json.Unmarshal([]byte(line), &e) == nil {
			out = append(out, e)
		}
	}
	return out, nil
}

// Lock takes an exclusive, non-blocking lock on the run directory.
func Lock(p Paths) (func(), error) {
	f, err := os.OpenFile(p.Lock(), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("run %s is in use by another ratchet process", p.Dir)
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

func writeAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readFile(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

func fileHash(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func nonEmpty(path string) bool {
	return strings.TrimSpace(readFile(path)) != ""
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return writeAtomic(dst, b)
}

func randomID() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(s string) string {
	words := strings.Fields(strings.ToLower(s))
	if len(words) > 5 {
		words = words[:5]
	}
	out := strings.Trim(nonSlug.ReplaceAllString(strings.Join(words, "-"), "-"), "-")
	if len(out) > 32 {
		out = strings.Trim(out[:32], "-")
	}
	if out == "" {
		out = "run"
	}
	return out
}

// FallbackHold is a role's switch to the fallback model after its standard
// model declined: it lasts through milestone Until, and Streak counts the
// consecutive declines that set it (the hold doubles with each).
type FallbackHold struct {
	Until  int `json:"until"`
	Streak int `json:"streak"`
}

// DirectionRecord is the latest direction review's outcome.
type DirectionRecord struct {
	N           int       `json:"n"`
	At          time.Time `json:"at"`
	Verdict     string    `json:"verdict"`
	Risk        string    `json:"risk"`
	Threshold   string    `json:"threshold"` // in force when it was made
	Escalated   bool      `json:"escalated,omitempty"`
	Instruction string    `json:"instruction,omitempty"`
	File        string    `json:"file"`
}

// Settings are run-level knobs a human may change while the run is live
// (written by the CLI, read fresh by the runner each time).
type Settings struct {
	// EscalateAt overrides limits.direction_escalate_at for this run.
	EscalateAt string `json:"direction_escalate_at,omitempty"`
	// DirectionRequested asks for a direction review at the next planning round.
	DirectionRequested bool `json:"direction_requested,omitempty"`
	// CurateRequested asks for a curation pass at the next planning round.
	CurateRequested bool `json:"curate_requested,omitempty"`
}

func LoadSettings(p Paths) Settings {
	var s Settings
	if b, err := os.ReadFile(p.Settings()); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

// UpdateSettings applies f to the stored settings (read-modify-write).
func UpdateSettings(p Paths, f func(*Settings)) error {
	s := LoadSettings(p)
	f(&s)
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(p.Settings(), append(b, '\n'))
}
