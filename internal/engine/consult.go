package engine

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"text/template"
	"time"

	"github.com/nicois/ratchet/internal/config"
	"github.com/nicois/ratchet/internal/harness"
	"github.com/nicois/ratchet/internal/prompts"
	"github.com/nicois/ratchet/internal/sandbox"
)

// consultData feeds the consult prompt: a briefing for an interactive
// session that helps a human operator understand the run and decide.
type consultData struct {
	Status, Reason     string
	Escalated, Running bool
	ResumePhase        Phase
	ResumeMeans        string
	Threshold          string
	Files              []string
	Sessions, Ratchet  string
	Milestone          string
}

// Consultation is a prepared consult session.
type Consultation struct {
	PromptFile string
	Argv       []string // for display; Run renders it again
	cfg        *config.Config
	data       harness.TemplateData
	wrap       func([]string) ([]string, error)
}

// PrepareConsult writes the operator briefing and renders the interactive
// command. The session is read-only: the sandbox keeps the run and the
// worktree read-only, and it may write only its own session directory.
func (r *Run) PrepareConsult() (*Consultation, error) {
	stamp := time.Now().Format("20060102-150405")
	dir := r.P.Consult()
	session := filepath.Join(r.P.Dir, "sessions", "consult-"+stamp)
	if err := os.MkdirAll(session, 0o755); err != nil {
		return nil, err
	}
	st := r.Status()
	exe, _ := os.Executable()
	d := consultData{
		Status:      st.Text(),
		Escalated:   r.S.Phase == PhaseEscalated,
		Running:     st.Activity.Running,
		Reason:      r.S.EscalationReason,
		ResumePhase: r.DefaultResumePhase(),
		Threshold:   r.EscalateAt(),
		Sessions:    filepath.Join(r.P.Dir, "sessions"),
		Ratchet:     exe,
		Milestone:   fmt.Sprintf("%03d", r.S.Milestone),
	}
	d.ResumeMeans = r.resumeMeans(d.ResumePhase)
	d.Files = r.consultFiles()

	tmpl, err := prompts.Load(r.Cfg.PromptsDir, config.RoleConsult)
	if err != nil {
		return nil, err
	}
	t, err := template.New("consult").Parse(tmpl)
	if err != nil {
		return nil, fmt.Errorf("prompt template consult: %w", err)
	}
	var b bytes.Buffer
	if err := t.Execute(&b, d); err != nil {
		return nil, fmt.Errorf("prompt template consult: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	prompt := filepath.Join(dir, stamp+"-prompt.md")
	if err := os.WriteFile(prompt, b.Bytes(), 0o644); err != nil {
		return nil, err
	}

	cfg := r.Cfg
	if !sandbox.Enabled(cfg.Sandbox) {
		// Unconfined, a shell could change the run behind the operator's
		// back; drop it unless the operator configured the tools.
		if rc := cfg.Roles[config.RoleConsult]; rc != nil && slices.Equal(rc.Tools, []string{"read", "grep", "glob", "bash"}) {
			c := *cfg
			c.Roles = map[string]*config.Role{}
			for k, v := range cfg.Roles {
				c.Roles[k] = v
			}
			rr := *rc
			rr.Tools = []string{"read", "grep", "glob"}
			c.Roles[config.RoleConsult] = &rr
			cfg = &c
		}
	}
	td := harness.TemplateData{
		Role: config.RoleConsult, Workdir: r.S.Workdir, RunDir: r.P.Dir, PromptFile: prompt,
		OutDir: session, OutputFile: "", AssetsDir: r.P.AssetsView(),
		Milestone: r.S.Milestone, Attempt: r.S.Attempt, SessionDir: session,
	}
	var wrap func([]string) ([]string, error)
	if sandbox.Enabled(cfg.Sandbox) {
		spec := r.sandboxSpec(config.RoleConsult, "", session)
		spec.Hide = nil // transcripts are evidence for the operator
		spec.Interactive = true
		wrap = sandbox.Wrapper(cfg.Sandbox, spec)
	}
	argv, err := harness.InteractiveArgv(cfg, td, wrap)
	if err != nil {
		return nil, err
	}
	return &Consultation{PromptFile: prompt, Argv: argv, cfg: cfg, data: td, wrap: wrap}, nil
}

// Run starts the prepared session attached to the terminal.
func (c *Consultation) Run() error { return harness.RunInteractive(c.cfg, c.data, c.wrap) }

// resumeMeans says in words what a plain `ratchet resume` would do.
func (r *Run) resumeMeans(p Phase) string {
	m := fmt.Sprintf("milestone %03d (%q)", r.S.Milestone, r.S.MilestoneTitle)
	switch p {
	case PhasePlan:
		if r.S.ResumeReplans || r.S.ResumePhase == PhaseWork || r.S.ResumePhase == PhaseCheck || r.S.ResumePhase == PhaseReview {
			return "starts a new planning round: " + m + " is abandoned (the worktree goes back to the last accepted milestone) and the planner is told why."
		}
		return "starts the next planning round."
	case PhaseWork:
		if r.S.PrevAttempt > 0 {
			return fmt.Sprintf("gives %s to a new worker to finish (attempt %d), starting from the previous attempt's changes.", m, r.S.Attempt)
		}
		return fmt.Sprintf("gives %s to a new worker, unchanged (attempt %d): the SAME spec is retried.", m, r.S.Attempt)
	case PhaseCheck:
		return "re-runs the checks on " + m + "'s current attempt."
	case PhaseReview:
		return "re-runs the review of " + m + "'s current attempt."
	}
	return "continues in phase " + string(p) + "."
}

// consultFiles lists the evidence most relevant now, existing files only.
func (r *Run) consultFiles() []string {
	n, a := r.S.Milestone, r.S.Attempt
	cands := [][2]string{
		{"Goal and Definition of done", r.P.Goal()},
		{"What the planner believes is established", r.P.StateDoc()},
		{"Planner's roadmap", r.P.Roadmap()},
		{"Dead ends", r.P.DeadEnds()},
		{"Resources index", r.P.Resources()},
		{"Concerns (all, with status)", r.P.Concerns()},
		{"Assessments the planner commissioned (registry)", r.P.Assessments()},
		{"Every assessment run, with its output", r.P.AssessmentLog()},
		{"Latest direction review", r.P.Direction()},
		{"Event history (JSON lines)", r.P.Ledger()},
		{fmt.Sprintf("Milestone %03d spec", n), r.P.Spec(n)},
		{"Planner escalation", r.P.PlanEscalation(n)},
	}
	for i := a; i >= 1 && i >= a-1; i-- {
		cands = append(cands,
			[2]string{fmt.Sprintf("Attempt %d check results", i), r.P.Checks(n, i)},
			[2]string{fmt.Sprintf("Attempt %d review", i), r.P.Review(n, i)},
			[2]string{fmt.Sprintf("Attempt %d worker handoff", i), r.P.Handoff(n, i)},
			[2]string{fmt.Sprintf("Attempt %d worker block report", i), r.P.Blocked(n, i)},
			[2]string{fmt.Sprintf("Attempt %d change flags", i), r.P.Flags(n, i)},
			[2]string{fmt.Sprintf("Attempt %d milestone assessments", i), r.P.AttemptAssessments(n, i)},
		)
	}
	cands = append(cands, [2]string{"Agent logs (one per role invocation)", r.P.Logs()})
	var out []string
	for _, c := range cands {
		if _, err := os.Stat(c[1]); err == nil {
			out = append(out, c[0]+": "+c[1])
		}
	}
	return out
}
