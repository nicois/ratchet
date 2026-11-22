package engine

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"text/template"
	"time"

	"github.com/nicois/ratchet/internal/config"
	"github.com/nicois/ratchet/internal/harness"
	"github.com/nicois/ratchet/internal/prompts"
	"github.com/nicois/ratchet/internal/sandbox"
	"github.com/nicois/ratchet/internal/spec"
)

// refineData feeds the refine prompt.
type refineData struct {
	FilesystemNote            string
	Draft, Resources, Workdir string
	Questions                 []string
}

// Refinement is a prepared `ratchet refine` session: an interactive agent
// that works through the draft goal's open questions with the human,
// editing a copy of GOAL.md. Finish applies that copy once it validates.
type Refinement struct {
	PromptFile string
	Draft      string
	Argv       []string // for display; Run renders it again
	r          *Run
	goalHash   string // GOAL.md when the session started
	cfg        *config.Config
	data       harness.TemplateData
	wrap       func([]string) ([]string, error)
}

// RefineResult says what Finish did.
type RefineResult struct {
	Changed       bool
	Before, After []string // open questions
	GoalReworded  bool     // the ## Goal text itself changed
	Backup        string   // the previous GOAL.md, if replaced
}

// PrepareRefine copies GOAL.md to a draft, writes the refiner's briefing and
// renders the interactive command. Only a goal awaiting confirmation can be
// refined: once confirmed it is locked.
func (r *Run) PrepareRefine() (*Refinement, error) {
	if r.S.Phase != PhaseAwaitConfirm {
		return nil, fmt.Errorf("run is in phase %s: only a goal awaiting confirmation can be refined (a confirmed goal is locked; a new goal needs a new run)", r.S.Phase)
	}
	stamp := time.Now().Format("20060102-150405")
	dir := filepath.Join(r.P.Refine(), stamp)
	session := filepath.Join(r.P.Dir, "sessions", "refine-"+stamp)
	for _, d := range []string{dir, session} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	draft := filepath.Join(dir, outGoal)
	if err := copyFile(r.P.Goal(), draft); err != nil {
		return nil, err
	}
	d := refineData{
		FilesystemNote: r.fsNote(config.RoleRefine),
		Draft:          draft,
		Resources:      r.P.Resources(),
		Workdir:        r.S.Workdir,
		Questions:      r.OpenQuestions(),
	}
	tmpl, err := prompts.Load(r.Cfg.PromptsDir, config.RoleRefine)
	if err != nil {
		return nil, err
	}
	t, err := template.New("refine").Funcs(template.FuncMap{"add": func(a, b int) int { return a + b }}).Parse(tmpl)
	if err != nil {
		return nil, fmt.Errorf("prompt template refine: %w", err)
	}
	var b bytes.Buffer
	if err := t.Execute(&b, d); err != nil {
		return nil, fmt.Errorf("prompt template refine: %w", err)
	}
	prompt := filepath.Join(r.P.Refine(), stamp+"-prompt.md")
	if err := os.WriteFile(prompt, b.Bytes(), 0o644); err != nil {
		return nil, err
	}
	td := harness.TemplateData{
		Role: config.RoleRefine, Workdir: r.S.Workdir, RunDir: r.P.Dir, PromptFile: prompt,
		OutDir: dir, OutputFile: draft, AssetsDir: r.P.AssetsView(),
		SessionDir: session,
	}
	var wrap func([]string) ([]string, error)
	if sandbox.Enabled(r.Cfg.Sandbox) {
		spec := r.sandboxSpec(config.RoleRefine, dir, session)
		spec.Interactive = true
		wrap = sandbox.Wrapper(r.Cfg.Sandbox, spec)
	}
	argv, err := harness.InteractiveArgv(r.Cfg, td, wrap)
	if err != nil {
		return nil, err
	}
	return &Refinement{
		PromptFile: prompt, Draft: draft, Argv: argv, r: r,
		goalHash: fileHash(r.P.Goal()), cfg: r.Cfg, data: td, wrap: wrap,
	}, nil
}

// Run starts the prepared session attached to the terminal.
func (f *Refinement) Run() error { return harness.RunInteractive(f.cfg, f.data, f.wrap) }

// Finish makes the draft the run's GOAL.md if it changed and validates. The
// previous GOAL.md is kept beside the draft. An invalid draft, or a GOAL.md
// edited by hand during the session, leaves GOAL.md as it is.
func (f *Refinement) Finish() (RefineResult, error) {
	r := f.r
	res := RefineResult{Before: r.OpenQuestions()}
	draft, err := os.ReadFile(f.Draft)
	if err != nil {
		return res, fmt.Errorf("draft goal: %w", err)
	}
	cur, err := os.ReadFile(r.P.Goal())
	if err != nil {
		return res, err
	}
	if fileHash(r.P.Goal()) != f.goalHash {
		return res, fmt.Errorf("%s was changed during the session, so it was not replaced; the refined draft is %s: merge it by hand", r.P.Goal(), f.Draft)
	}
	if bytes.Equal(draft, cur) {
		res.After = res.Before
		return res, nil
	}
	if len(bytes.TrimSpace(draft)) == 0 {
		return res, errors.New("the draft goal is empty; " + r.P.Goal() + " is unchanged")
	}
	if err := validateGoal(string(draft)); err != nil {
		return res, fmt.Errorf("the refined draft %s is not a usable goal (%w); %s is unchanged: fix the draft and copy it over, or run `ratchet refine` again", f.Draft, err, r.P.Goal())
	}
	res.Backup = filepath.Join(filepath.Dir(f.Draft), "GOAL.before.md")
	if err := os.WriteFile(res.Backup, cur, 0o644); err != nil {
		return res, err
	}
	if err := copyFile(f.Draft, r.P.Goal()); err != nil {
		return res, err
	}
	res.Changed = true
	res.After = r.OpenQuestions()
	res.GoalReworded = spec.Section(string(cur), "goal") != spec.Section(string(draft), "goal")
	detail := fmt.Sprintf("goal refined with the human: %d open question(s) before, %d after", len(res.Before), len(res.After))
	if res.GoalReworded {
		detail += "; the ## Goal text was reworded"
	}
	r.ledger("refined", detail)
	return res, r.save()
}
