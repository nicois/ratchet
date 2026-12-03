// Package config loads ratchet configuration from built-in defaults, the
// user config file, a repo-local file and an explicit --config file, in that
// order. Later files override earlier ones field by field.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nicois/ratchet/internal/risk"
	"gopkg.in/yaml.v3"
)

// Roles ratchet dispatches. Each gets a fresh harness process.
const (
	RoleAssessor = "assessor"
	RolePlanner  = "planner"
	RoleWorker   = "worker"
	RoleReviewer = "reviewer"
	// RoleDirection periodically steps back and reviews the run's direction.
	RoleDirection = "direction"
	// RoleCurator tidies the run's shared files after each direction review.
	RoleCurator = "curator"
	// RoleConsult is the interactive session `ratchet consult` starts for a
	// human operator; ratchet never dispatches it.
	RoleConsult = "consult"
	// RoleRefine is the interactive session `ratchet refine` starts to work
	// through a draft goal's open questions with the human before confirm.
	RoleRefine = "refine"
)

var AllRoles = []string{RoleAssessor, RolePlanner, RoleWorker, RoleReviewer, RoleDirection, RoleCurator, RoleConsult, RoleRefine}

// ExtraArgsMarker, as a whole element of a command template, expands to the
// role's extra_args (zero or more elements).
const ExtraArgsMarker = "{{.ExtraArgs}}"

// Duration is a time.Duration that unmarshals from strings like "30m".
type Duration struct{ time.Duration }

// UnmarshalYAML accepts a Go duration, or "off" (stored as -1) where a
// limit can be disabled.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	if n.Value == "off" {
		d.Duration = -1
		return nil
	}
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: %w", n.Line, err)
	}
	d.Duration = v
	return nil
}

func (d Duration) MarshalYAML() (any, error) { return d.Duration.String(), nil }

// Harness is the default command template used for every role.
type Harness struct {
	// Command is an argv template. Each element is rendered with text/template
	// (see harness.TemplateData). The element "{{.ExtraArgs}}" expands to the
	// role's extra_args.
	Command []string `yaml:"command,omitempty"`
	// Env adds or overrides environment variables for the harness process.
	Env map[string]string `yaml:"env,omitempty"`
	// EnvUnset removes inherited environment variables (e.g. markers that make
	// a harness think it is nested inside another agent session).
	EnvUnset []string `yaml:"env_unset,omitempty"`
	// ToolsArgs is the argv template for a role's tools list: "{{.Tools}}"
	// renders the comma-joined list. Spliced in at the "{{.ExtraArgs}}"
	// marker, before extra_args, only for roles with a tools list. []
	// disables it: the harness's own tool defaults apply.
	ToolsArgs []string `yaml:"tools_args,omitempty"`
	// InteractiveCommand is the argv template for `ratchet consult` and
	// `ratchet refine`, which run a harness attached to the terminal. Unset:
	// harness.command (or the role's command) without its print-mode flags.
	InteractiveCommand []string `yaml:"interactive_command,omitempty"`
	// Fallback is the alternate model a task is re-submitted to, unchanged,
	// when the standard one declines it. Unset: a decline stops the run.
	Fallback *Fallback `yaml:"fallback,omitempty"`
	// ValidateTool is how the harness loads ratchet's validate tool, which
	// the roles whose output ratchet validates call to check their files
	// before they stop. Name "" disables it.
	ValidateTool *ValidateTool `yaml:"validate_tool,omitempty"`
	// LabTools is how the harness loads ratchet's lab tools (calc and the
	// lab_* tools: see LabToolNames). Empty args disables them.
	LabTools *LabTools `yaml:"lab_tools,omitempty"`
	// ResumeArgs are spliced in at the "{{.ExtraArgs}}" marker when a role
	// that ran out of time is retried, so the harness continues the
	// stopped session (kept in {{.SessionDir}}) instead of starting over
	// and repeating its research. [] disables resuming: every retry starts
	// fresh.
	ResumeArgs []string `yaml:"resume_args,omitempty"`
}

// ValidateTool describes how a harness loads ratchet's validate tool.
type ValidateTool struct {
	// Name is the tool's name, added to a role's tools list.
	Name string `yaml:"name"`
	// Args are spliced in at the "{{.ExtraArgs}}" marker for those roles,
	// rendered like the command ({{.ValidateToolFile}} is the tool
	// definition ratchet writes into the run directory).
	Args []string `yaml:"args"`
}

// LabTools describes how a harness loads ratchet's lab tools.
type LabTools struct {
	// Args are spliced in at the "{{.ExtraArgs}}" marker for every role
	// that gets lab tools, rendered like the command ({{.LabToolFile}} is
	// the tool definition ratchet writes into the run directory). Empty
	// disables the lab tools.
	Args []string `yaml:"args"`
}

// Lab tool names, as agents see them.
const (
	ToolCalc       = "calc"
	ToolCatalog    = "lab_catalog"
	ToolObserve    = "lab_observe"
	ToolHypothesis = "lab_hypothesis"
	ToolConclude   = "lab_conclude"
)

// LabToolNames are the lab tools each role gets. Every role that reasons
// about numbers gets calc and can read the lab; a worker builds the
// evidence (it alone records hypotheses, observations and conclusions); a
// reviewer may re-run an instrument to check a claim, without recording.
var LabToolNames = map[string][]string{
	RoleWorker:    {ToolCalc, ToolCatalog, ToolObserve, ToolHypothesis, ToolConclude},
	RoleReviewer:  {ToolCalc, ToolCatalog, ToolObserve},
	RolePlanner:   {ToolCalc, ToolCatalog},
	RoleAssessor:  {ToolCalc, ToolCatalog},
	RoleDirection: {ToolCalc, ToolCatalog},
	RoleCurator:   {ToolCalc, ToolCatalog},
}

// LabToolsFor returns the lab tools role gets, or nil if it gets none or
// they are disabled.
func (c *Config) LabToolsFor(role string) []string {
	if c.Harness.LabTools == nil || len(c.Harness.LabTools.Args) == 0 {
		return nil
	}
	return LabToolNames[role]
}

// ValidatedRoles are the roles whose output files ratchet validates when
// the agent stops, so they get the validate tool.
var ValidatedRoles = []string{RoleAssessor, RolePlanner, RoleReviewer, RoleDirection, RoleCurator}

// ValidateToolFor returns the validate tool for role, or nil if the role
// does not get it.
func (c *Config) ValidateToolFor(role string) *ValidateTool {
	v := c.Harness.ValidateTool
	if v == nil || v.Name == "" || !slices.Contains(ValidatedRoles, role) {
		return nil
	}
	return v
}

// Fallback overrides how a role is invoked while it uses the alternate
// model. Set Command (replacing the role's command) when the model is named
// in harness.command, or ExtraArgs (replacing the role's extra_args) when it
// is named there. Env is added on top of the role's.
type Fallback struct {
	Command   []string          `yaml:"command,omitempty"`
	ExtraArgs []string          `yaml:"extra_args,omitempty"`
	Env       map[string]string `yaml:"env,omitempty"`
}

func (f *Fallback) empty() bool {
	return f == nil || (f.Command == nil && f.ExtraArgs == nil && len(f.Env) == 0)
}

// Role holds per-role overrides.
type Role struct {
	// Command, if set, replaces harness.command entirely for this role.
	Command []string `yaml:"command,omitempty"`
	// ExtraArgs are spliced in at the "{{.ExtraArgs}}" marker, e.g.
	// ["--model", "qwen3-coder", "--thinking", "low"].
	ExtraArgs []string `yaml:"extra_args,omitempty"`
	// Tools limits the harness to these tools (harness.tools_args). Unset
	// takes ratchet's default for the role; an empty list passes no flag, so
	// the harness's own defaults apply.
	Tools []string `yaml:"tools"`
	// MaxTime is the role's wall-clock budget. Passed to the template as
	// .MaxTimeSeconds and enforced by ratchet (plus a grace period).
	MaxTime Duration `yaml:"max_time"`
	// Env adds variables on top of harness.env.
	Env map[string]string `yaml:"env,omitempty"`
	// Fallback overrides harness.fallback for this role.
	Fallback *Fallback `yaml:"fallback,omitempty"`
}

type Limits struct {
	MaxIterations         int      `yaml:"max_iterations"`          // planning rounds per `run`
	MaxRejections         int      `yaml:"max_rejections"`          // rejections before a milestone is abandoned
	MaxContinuations      int      `yaml:"max_continuations"`       // "continue" verdicts per attempt chain
	MaxConsecutiveAbandon int      `yaml:"max_consecutive_abandon"` // abandoned milestones in a row before escalating
	MaxStateLines         int      `yaml:"max_state_lines"`         // cap on STATE.md
	CheckTimeout          Duration `yaml:"check_timeout"`           // per check command
	KillGrace             Duration `yaml:"kill_grace"`              // added to role max_time before ratchet kills it
	RecipeTimeout         Duration `yaml:"recipe_timeout"`          // building one asset from its recipe
	MaxFileBytes          int64    `yaml:"max_file_bytes"`          // files above this in a code change are flagged
	MaxConsecutiveBlocked int      `yaml:"max_consecutive_blocked"` // blocked attempts with no acceptance before escalating
	MaxDeliverables       int      `yaml:"max_deliverables"`        // list items allowed under a spec's ## Deliverable
	// StallAfter stops an agent when nothing it writes (its session
	// transcript, log or output files) has changed for this long; "off"
	// disables it. A stopped worker is retried once (MaxStuckRetries), as is
	// one whose transcript shows a loop.
	StallAfter      Duration `yaml:"stall_after"`
	MaxStuckRetries int      `yaml:"max_stuck_retries"`
	// DirectionEvery is how many planning rounds pass between direction
	// reviews (a fresh-eyes check of the whole run); 0 disables them.
	DirectionEvery *int `yaml:"direction_every,omitempty"`
	// DirectionEscalateAt is the lowest risk a direction review must rate
	// for ratchet to stop for a human: low|medium|high|blocker|never.
	// A run's own setting (`ratchet threshold`) overrides it.
	DirectionEscalateAt string `yaml:"direction_escalate_at,omitempty"`
	// FallbackHoldMax caps how many milestones a role keeps the fallback
	// model after its standard model declines (the hold doubles with each
	// consecutive decline, starting at 1).
	FallbackHoldMax int `yaml:"fallback_hold_max"`
	// Curate runs the curator after each direction review (default true).
	Curate *bool `yaml:"curate,omitempty"`
	// RedGreen runs each planned milestone's checks before the work and
	// sends the spec back if one already passes without a `# green: <why>`
	// justification (default true).
	RedGreen *bool `yaml:"red_green,omitempty"`
	// AssessmentRounds is how many times one milestone's planner may stop
	// to have one-off assessments run before it must commit a plan (-1:
	// never).
	AssessmentRounds int `yaml:"assessment_rounds"`
	// AssessmentBudget caps the wall time spent running standing
	// assessments before each planning round; each command is also bounded
	// by check_timeout.
	AssessmentBudget Duration `yaml:"assessment_budget"`
}

// RedGreenEnabled is RedGreen with its default applied.
func (l Limits) RedGreenEnabled() bool { return l.RedGreen == nil || *l.RedGreen }

// CurateEnabled is Curate with its default applied.
func (l Limits) CurateEnabled() bool { return l.Curate == nil || *l.Curate }

// DirectionInterval is DirectionEvery with its default applied.
func (l Limits) DirectionInterval() int {
	if l.DirectionEvery == nil {
		return 5
	}
	return *l.DirectionEvery
}

// Sandbox modes.
const (
	SandboxNone  = "none"
	SandboxBwrap = "bwrap"
)

// Sandbox confines agents and checks with bubblewrap. Paths may start with ~/.
type Sandbox struct {
	Mode string `yaml:"mode"` // none | bwrap
	// Writable paths besides the worktree (worker/checks) and the role's
	// output directory: the harness's own state, toolchain caches.
	Writable []string `yaml:"writable,omitempty"`
	// ReadOnly paths re-protected inside Writable ones, e.g. the harness's
	// config, skills and plugins, so an agent cannot plant code that runs
	// later outside the sandbox.
	ReadOnly []string `yaml:"read_only,omitempty"`
	// Scratch directories look writable inside the sandbox, but every write
	// lands in a private overlay discarded when the process exits. They are
	// mounted after ReadOnly, so a scratch path inside a read-only one wins.
	// For a tool that insists on writing where an agent must not leave
	// anything behind, e.g. the harness's native-addon cache, which runs
	// later outside the sandbox. Needs bubblewrap 0.9+.
	Scratch []string `yaml:"scratch,omitempty"`
	// Hide replaces paths with empty ones (secrets the agent does not need).
	Hide []string `yaml:"hide,omitempty"`
	// UnshareNet removes network access entirely (breaks remote model APIs
	// and localhost model servers).
	UnshareNet bool `yaml:"unshare_net,omitempty"`
	// ExtraArgs are appended to the bwrap command line.
	ExtraArgs []string `yaml:"extra_args,omitempty"`
}

type Config struct {
	Harness Harness          `yaml:"harness"`
	Sandbox Sandbox          `yaml:"sandbox"`
	Roles   map[string]*Role `yaml:"roles"`
	Limits  Limits           `yaml:"limits"`
	// PromptsDir, if set, overrides built-in prompt templates. Files are named
	// <role>.md; missing files fall back to the built-in template.
	PromptsDir string `yaml:"prompts_dir,omitempty"`
	// WorktreeRoot is where worktrees are created. Default: "<repo>/../<repo-name>.ratchet".
	WorktreeRoot string `yaml:"worktree_root,omitempty"`
	// Lab configures the run's lab (see internal/lab).
	Lab Lab `yaml:"lab"`
}

// Lab configures the lab.
type Lab struct {
	// PreferredLanguage is the language the assessor proposes for a lab's
	// instruments when neither the project's own code nor a dominant
	// domain library calls for another. "go" also gets native support: an
	// instrument may be a Go main package instead of a `run` script.
	PreferredLanguage string `yaml:"preferred_language,omitempty"`
}

// Default returns the built-in configuration.
func Default() *Config {
	return &Config{
		Harness: Harness{
			Command: []string{
				"omp", "-p", "--session-dir", "{{.SessionDir}}", "--no-title",
				"--cwd", "{{.Workdir}}",
				"--add-dir", "{{.RunDir}}",
				"--max-time", "{{.MaxTimeSeconds}}",
				"--auto-approve",
				ExtraArgsMarker,
				"@{{.PromptFile}}",
			},
			EnvUnset:  []string{"CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT"},
			ToolsArgs: []string{"--tools={{.Tools}}"},
			ValidateTool: &ValidateTool{
				Name: "ratchet_validate",
				Args: []string{"-e", "{{.ValidateToolFile}}"},
			},
			LabTools:   &LabTools{Args: []string{"-e", "{{.LabToolFile}}"}},
			ResumeArgs: []string{"--continue"},
		},
		Roles: map[string]*Role{},
		Lab:   Lab{PreferredLanguage: "go"},
		Sandbox: Sandbox{
			Mode:     SandboxNone,
			Writable: []string{"~/.omp", "~/.cache"},
			ReadOnly: []string{
				"~/.omp/agent/config.yml", "~/.omp/agent/models.yml",
				"~/.omp/agent/AGENTS.md", "~/.omp/agent/RULES.md",
				"~/.omp/agent/skills", "~/.omp/agent/tools", "~/.omp/agent/memories",
				"~/.omp/plugins", "~/.omp/skills", "~/.omp/natives",
				"~/.omp/update", "~/.omp/profiles", "~/.omp/.git",
			},
			// omp touches (and may extract) its native addon here at
			// startup and fails if it cannot; what an agent writes must not
			// persist, since the addon is later loaded outside the sandbox.
			Scratch: []string{"~/.omp/natives"},
			Hide:    []string{"~/.ssh", "~/.gnupg", "~/.aws", "~/.config/gh"},
		},
		Limits: Limits{
			MaxIterations:         20,
			MaxRejections:         2,
			MaxContinuations:      1,
			MaxConsecutiveAbandon: 2,
			MaxStateLines:         80,
			CheckTimeout:          Duration{10 * time.Minute},
			KillGrace:             Duration{2 * time.Minute},
			RecipeTimeout:         Duration{30 * time.Minute},
			MaxFileBytes:          1 << 20,
			MaxConsecutiveBlocked: 3,
			MaxDeliverables:       3,
			StallAfter:            Duration{30 * time.Minute},
			MaxStuckRetries:       1,
			DirectionEscalateAt:   "blocker",
			FallbackHoldMax:       8,
			AssessmentRounds:      2,
			AssessmentBudget:      Duration{5 * time.Minute},
		},
	}
}

// readOnlyTools is enough to read, search and write the role's own output
// files, and nothing more: no shell, code execution, web search or
// subagents. A role that cannot run tools cannot drift into doing a
// worker's job. (The sandbox still decides where writes may land.)
var readOnlyTools = []string{"read", "grep", "glob", "write", "edit"}

// defaultTools is used when a role sets no tools; nil = harness defaults.
var defaultTools = map[string][]string{
	RoleAssessor:  readOnlyTools,
	RolePlanner:   readOnlyTools,
	RoleReviewer:  readOnlyTools,
	RoleDirection: readOnlyTools,
	RoleCurator:   readOnlyTools,
	// The operator's consultant may run commands (ratchet status, git log,
	// a check) but writes nothing: the sandbox keeps the run read-only.
	RoleConsult: {"read", "grep", "glob", "bash"},
	// The goal refiner reads the project and writes only its draft goal.
	RoleRefine: readOnlyTools,
}

// ToolsFor is role's full tools list: its own tools plus the validate tool
// and its lab tools. nil when the role has no tools list (the harness's
// defaults apply). The template's {{.Tools}} is this list, comma-joined.
func (c *Config) ToolsFor(role string) []string {
	r := c.Roles[role]
	if r == nil || len(r.Tools) == 0 {
		return nil
	}
	tools := slices.Clip(r.Tools)
	if v := c.ValidateToolFor(role); v != nil && !slices.Contains(tools, v.Name) {
		tools = append(tools, v.Name)
	}
	for _, t := range c.LabToolsFor(role) {
		if !slices.Contains(tools, t) {
			tools = append(tools, t)
		}
	}
	return tools
}

// ArgsFor is what the "{{.ExtraArgs}}" marker expands to for role:
// harness.tools_args (if the role has a tools list), the validate tool's
// args (validated roles only), the lab tools' args and its extra_args. The
// elements are unrendered templates: {{.Tools}} is expanded by the harness.
func (c *Config) ArgsFor(role string) []string {
	r := c.Roles[role]
	if r == nil {
		return nil
	}
	var a []string
	v := c.ValidateToolFor(role)
	lab := c.LabToolsFor(role)
	if len(c.ToolsFor(role)) > 0 {
		a = append(a, c.Harness.ToolsArgs...)
	}
	if v != nil {
		a = append(a, v.Args...)
	}
	if len(lab) > 0 {
		a = append(a, c.Harness.LabTools.Args...)
	}
	return append(a, r.ExtraArgs...)
}

var defaultMaxTime = map[string]time.Duration{
	RoleAssessor:  15 * time.Minute,
	RolePlanner:   10 * time.Minute,
	RoleWorker:    30 * time.Minute,
	RoleReviewer:  10 * time.Minute,
	RoleDirection: 10 * time.Minute,
	RoleCurator:   15 * time.Minute,
	RoleConsult:   0, // interactive: no time limit
	RoleRefine:    0, // interactive: no time limit
}

// Paths returns candidate config files in load order. Missing files are skipped.
func Paths(repoRoot, explicit string) []string {
	var ps []string
	cfgHome := os.Getenv("XDG_CONFIG_HOME")
	if cfgHome == "" {
		if h, err := os.UserHomeDir(); err == nil {
			cfgHome = filepath.Join(h, ".config")
		}
	}
	if cfgHome != "" {
		ps = append(ps, filepath.Join(cfgHome, "ratchet", "config.yaml"))
	}
	if repoRoot != "" {
		ps = append(ps, filepath.Join(repoRoot, ".ratchet.yaml"))
	}
	if explicit != "" {
		ps = append(ps, explicit)
	}
	return ps
}

// Load builds the effective config. explicit must exist if non-empty.
func Load(repoRoot, explicit string) (*Config, []string, error) {
	c := Default()
	var loaded []string
	for _, p := range Paths(repoRoot, explicit) {
		b, err := os.ReadFile(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && p != explicit {
				continue
			}
			return nil, nil, err
		}
		if err := c.merge(b); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", p, err)
		}
		loaded = append(loaded, p)
	}
	c.fill()
	return c, loaded, c.validate()
}

// merge overlays one YAML document. Roles merge per field, not per block.
func (c *Config) merge(b []byte) error {
	var over Config
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&over); err != nil && !errors.Is(err, io.EOF) {
		if strings.Contains(err.Error(), "field tools_flag not found") {
			return fmt.Errorf("%w (harness.tools_flag is now tools_args, an argv template: tools_flag: \"--tools=\" becomes tools_args: [\"--tools={{.Tools}}\"])", err)
		}
		return err
	}
	if over.Harness.Command != nil {
		c.Harness.Command = over.Harness.Command
	}
	c.Harness.Env = mergeMap(c.Harness.Env, over.Harness.Env)
	if over.Harness.EnvUnset != nil {
		c.Harness.EnvUnset = over.Harness.EnvUnset
	}
	if over.Harness.Fallback != nil {
		c.Harness.Fallback = over.Harness.Fallback
	}
	if over.Harness.InteractiveCommand != nil {
		c.Harness.InteractiveCommand = over.Harness.InteractiveCommand
	}
	if over.Harness.ToolsArgs != nil {
		c.Harness.ToolsArgs = over.Harness.ToolsArgs
	}
	if over.Harness.ValidateTool != nil {
		c.Harness.ValidateTool = over.Harness.ValidateTool
	}
	if over.Harness.LabTools != nil {
		c.Harness.LabTools = over.Harness.LabTools
	}
	if over.Harness.ResumeArgs != nil {
		c.Harness.ResumeArgs = over.Harness.ResumeArgs
	}
	for name, r := range over.Roles {
		if r == nil {
			continue
		}
		cur := c.Roles[name]
		if cur == nil {
			cur = &Role{}
			c.Roles[name] = cur
		}
		if r.Command != nil {
			cur.Command = r.Command
		}
		if r.ExtraArgs != nil {
			cur.ExtraArgs = r.ExtraArgs
		}
		if r.Tools != nil {
			cur.Tools = r.Tools
		}
		if r.MaxTime.Duration != 0 {
			cur.MaxTime = r.MaxTime
		}
		cur.Env = mergeMap(cur.Env, r.Env)
		if r.Fallback != nil {
			cur.Fallback = r.Fallback
		}
	}
	sb := over.Sandbox
	if sb.Mode != "" {
		c.Sandbox.Mode = sb.Mode
	}
	if sb.Writable != nil {
		c.Sandbox.Writable = sb.Writable
	}
	if sb.ReadOnly != nil {
		c.Sandbox.ReadOnly = sb.ReadOnly
	}
	if sb.Scratch != nil {
		c.Sandbox.Scratch = sb.Scratch
	}
	if sb.Hide != nil {
		c.Sandbox.Hide = sb.Hide
	}
	if sb.UnshareNet {
		c.Sandbox.UnshareNet = true
	}
	if sb.ExtraArgs != nil {
		c.Sandbox.ExtraArgs = sb.ExtraArgs
	}
	l := over.Limits
	setInt(&c.Limits.MaxIterations, l.MaxIterations)
	setInt(&c.Limits.MaxRejections, l.MaxRejections)
	setInt(&c.Limits.MaxContinuations, l.MaxContinuations)
	setInt(&c.Limits.MaxConsecutiveAbandon, l.MaxConsecutiveAbandon)
	setInt(&c.Limits.MaxStateLines, l.MaxStateLines)
	setInt(&c.Limits.MaxConsecutiveBlocked, l.MaxConsecutiveBlocked)
	setInt(&c.Limits.MaxDeliverables, l.MaxDeliverables)
	setInt(&c.Limits.FallbackHoldMax, l.FallbackHoldMax)
	setInt(&c.Limits.MaxStuckRetries, l.MaxStuckRetries)
	setInt(&c.Limits.AssessmentRounds, l.AssessmentRounds)
	if l.AssessmentBudget.Duration != 0 {
		c.Limits.AssessmentBudget = l.AssessmentBudget
	}
	if l.StallAfter.Duration != 0 {
		c.Limits.StallAfter = l.StallAfter
	}
	if l.DirectionEvery != nil {
		c.Limits.DirectionEvery = l.DirectionEvery
	}
	if l.DirectionEscalateAt != "" {
		c.Limits.DirectionEscalateAt = l.DirectionEscalateAt
	}
	if l.Curate != nil {
		c.Limits.Curate = l.Curate
	}
	if l.RedGreen != nil {
		c.Limits.RedGreen = l.RedGreen
	}
	if l.CheckTimeout.Duration != 0 {
		c.Limits.CheckTimeout = l.CheckTimeout
	}
	if l.KillGrace.Duration != 0 {
		c.Limits.KillGrace = l.KillGrace
	}
	if l.RecipeTimeout.Duration != 0 {
		c.Limits.RecipeTimeout = l.RecipeTimeout
	}
	if l.MaxFileBytes != 0 {
		c.Limits.MaxFileBytes = l.MaxFileBytes
	}
	if over.PromptsDir != "" {
		c.PromptsDir = over.PromptsDir
	}
	if over.Lab.PreferredLanguage != "" {
		c.Lab.PreferredLanguage = over.Lab.PreferredLanguage
	}
	if over.WorktreeRoot != "" {
		c.WorktreeRoot = over.WorktreeRoot
	}
	return nil
}

// ExpandHome replaces a leading ~ with the user's home directory.
func ExpandHome(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Join(home, strings.TrimPrefix(p, "~"))
}

func (c *Config) fill() {
	if c.Limits.DirectionEvery == nil {
		n := c.Limits.DirectionInterval()
		c.Limits.DirectionEvery = &n
	}
	if c.Limits.Curate == nil {
		on := true
		c.Limits.Curate = &on
	}
	c.PromptsDir = ExpandHome(c.PromptsDir)
	c.WorktreeRoot = ExpandHome(c.WorktreeRoot)
	for _, name := range AllRoles {
		r := c.Roles[name]
		if r == nil {
			r = &Role{}
			c.Roles[name] = r
		}
		if r.MaxTime.Duration == 0 {
			r.MaxTime = Duration{defaultMaxTime[name]}
		}
		if r.Tools == nil {
			r.Tools = defaultTools[name]
		}
	}
}

// toolsRef matches a reference to .Tools inside a template action.
var toolsRef = regexp.MustCompile(`\{\{-?\s*\.Tools\s*-?\}\}`)

func (c *Config) validate() error {
	for name := range c.Roles {
		if _, ok := defaultMaxTime[name]; !ok {
			return fmt.Errorf("unknown role %q in config (valid: %v)", name, AllRoles)
		}
	}
	if m := c.Sandbox.Mode; m != SandboxNone && m != SandboxBwrap {
		return fmt.Errorf("sandbox.mode %q: must be %q or %q", m, SandboxNone, SandboxBwrap)
	}
	if len(c.Harness.Command) == 0 {
		return errors.New("harness.command is empty")
	}
	if a := c.Harness.ToolsArgs; len(a) > 0 && !slices.ContainsFunc(a, toolsRef.MatchString) {
		return fmt.Errorf("harness.tools_args %q: no element contains {{.Tools}}, so the tools list would never reach the harness", a)
	}
	if err := risk.ValidThreshold(c.Limits.DirectionEscalateAt); err != nil {
		return fmt.Errorf("limits.direction_escalate_at %w", err)
	}
	if c.Limits.DirectionInterval() < 0 {
		return errors.New("limits.direction_every must be >= 0")
	}
	return nil
}

// CommandFor returns the unrendered argv template for a role.
func (c *Config) CommandFor(role string) []string {
	if r := c.Roles[role]; r != nil && len(r.Command) > 0 {
		return r.Command
	}
	return c.Harness.Command
}

// InteractiveCommandFor is the argv template an interactive role (consult,
// refine) uses: harness.interactive_command, else the role's (or harness)
// command with its non-interactive flags removed (-p/--print, and
// --max-time with its value).
func (c *Config) InteractiveCommandFor(role string) []string {
	if len(c.Harness.InteractiveCommand) > 0 {
		return c.Harness.InteractiveCommand
	}
	src := c.CommandFor(role)
	var out []string
	for i := 0; i < len(src); i++ {
		switch el := src[i]; {
		case el == "-p" || el == "--print":
		case el == "--max-time":
			i++ // and its value
		case strings.HasPrefix(el, "--max-time="):
		default:
			out = append(out, el)
		}
	}
	return out
}

// FallbackFor is the fallback for role (its own, else harness.fallback), or
// nil if none is configured.
func (c *Config) FallbackFor(role string) *Fallback {
	if r := c.Roles[role]; r != nil && !r.Fallback.empty() {
		return r.Fallback
	}
	if !c.Harness.Fallback.empty() {
		return c.Harness.Fallback
	}
	return nil
}

// WithFallback returns a copy of c in which role is invoked with its
// fallback (c itself if it has none). Tools and max_time are unchanged.
func (c *Config) WithFallback(role string) *Config {
	fb := c.FallbackFor(role)
	if fb == nil {
		return c
	}
	cp := *c
	cp.Roles = make(map[string]*Role, len(c.Roles))
	for k, v := range c.Roles {
		cp.Roles[k] = v
	}
	r := Role{}
	if cur := c.Roles[role]; cur != nil {
		r = *cur
	}
	if fb.Command != nil {
		r.Command = fb.Command
	}
	if fb.ExtraArgs != nil {
		r.ExtraArgs = fb.ExtraArgs
	}
	r.Env = mergeMap(mergeMap(nil, r.Env), fb.Env)
	cp.Roles[role] = &r
	return &cp
}

// Marshal renders the effective config as YAML.
func (c *Config) Marshal() ([]byte, error) { return yaml.Marshal(c) }

func mergeMap(a, b map[string]string) map[string]string {
	if len(b) == 0 {
		return a
	}
	if a == nil {
		a = map[string]string{}
	}
	for k, v := range b {
		a[k] = v
	}
	return a
}

func setInt(dst *int, v int) {
	if v != 0 {
		*dst = v
	}
}
