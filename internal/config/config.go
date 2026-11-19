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
	"time"

	"gopkg.in/yaml.v3"
)

// Roles ratchet dispatches. Each gets a fresh harness process.
const (
	RoleAssessor = "assessor"
	RolePlanner  = "planner"
	RoleWorker   = "worker"
	RoleReviewer = "reviewer"
)

var AllRoles = []string{RoleAssessor, RolePlanner, RoleWorker, RoleReviewer}

// ExtraArgsMarker, as a whole element of a command template, expands to the
// role's extra_args (zero or more elements).
const ExtraArgsMarker = "{{.ExtraArgs}}"

// Duration is a time.Duration that unmarshals from strings like "30m".
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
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
}

// Role holds per-role overrides.
type Role struct {
	// Command, if set, replaces harness.command entirely for this role.
	Command []string `yaml:"command,omitempty"`
	// ExtraArgs are spliced in at the "{{.ExtraArgs}}" marker, e.g.
	// ["--model", "qwen3-coder", "--thinking", "low"].
	ExtraArgs []string `yaml:"extra_args,omitempty"`
	// MaxTime is the role's wall-clock budget. Passed to the template as
	// .MaxTimeSeconds and enforced by ratchet (plus a grace period).
	MaxTime Duration `yaml:"max_time"`
	// Env adds variables on top of harness.env.
	Env map[string]string `yaml:"env,omitempty"`
}

type Limits struct {
	MaxIterations         int      `yaml:"max_iterations"`          // planning rounds per `run`
	MaxRejections         int      `yaml:"max_rejections"`          // rejections before a milestone is abandoned
	MaxContinuations      int      `yaml:"max_continuations"`       // "continue" verdicts per attempt chain
	MaxConsecutiveAbandon int      `yaml:"max_consecutive_abandon"` // abandoned milestones in a row before escalating
	MaxStateLines         int      `yaml:"max_state_lines"`         // cap on STATE.md
	CheckTimeout          Duration `yaml:"check_timeout"`           // per check command
	KillGrace             Duration `yaml:"kill_grace"`              // added to role max_time before ratchet kills it
}

type Config struct {
	Harness Harness          `yaml:"harness"`
	Roles   map[string]*Role `yaml:"roles"`
	Limits  Limits           `yaml:"limits"`
	// PromptsDir, if set, overrides built-in prompt templates. Files are named
	// <role>.md; missing files fall back to the built-in template.
	PromptsDir string `yaml:"prompts_dir,omitempty"`
	// WorktreeRoot is where worktrees are created. Default: "<repo>/../<repo-name>.ratchet".
	WorktreeRoot string `yaml:"worktree_root,omitempty"`
}

// Default returns the built-in configuration.
func Default() *Config {
	return &Config{
		Harness: Harness{
			Command: []string{
				"omp", "-p", "--no-session", "--no-title",
				"--cwd", "{{.Workdir}}",
				"--add-dir", "{{.RunDir}}",
				"--max-time", "{{.MaxTimeSeconds}}",
				"--auto-approve",
				ExtraArgsMarker,
				"@{{.PromptFile}}",
			},
			EnvUnset: []string{"CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT"},
		},
		Roles: map[string]*Role{},
		Limits: Limits{
			MaxIterations:         20,
			MaxRejections:         2,
			MaxContinuations:      1,
			MaxConsecutiveAbandon: 2,
			MaxStateLines:         80,
			CheckTimeout:          Duration{10 * time.Minute},
			KillGrace:             Duration{2 * time.Minute},
		},
	}
}

var defaultMaxTime = map[string]time.Duration{
	RoleAssessor: 15 * time.Minute,
	RolePlanner:  10 * time.Minute,
	RoleWorker:   30 * time.Minute,
	RoleReviewer: 10 * time.Minute,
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
		return err
	}
	if over.Harness.Command != nil {
		c.Harness.Command = over.Harness.Command
	}
	c.Harness.Env = mergeMap(c.Harness.Env, over.Harness.Env)
	if over.Harness.EnvUnset != nil {
		c.Harness.EnvUnset = over.Harness.EnvUnset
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
		if r.MaxTime.Duration != 0 {
			cur.MaxTime = r.MaxTime
		}
		cur.Env = mergeMap(cur.Env, r.Env)
	}
	l := over.Limits
	setInt(&c.Limits.MaxIterations, l.MaxIterations)
	setInt(&c.Limits.MaxRejections, l.MaxRejections)
	setInt(&c.Limits.MaxContinuations, l.MaxContinuations)
	setInt(&c.Limits.MaxConsecutiveAbandon, l.MaxConsecutiveAbandon)
	setInt(&c.Limits.MaxStateLines, l.MaxStateLines)
	if l.CheckTimeout.Duration != 0 {
		c.Limits.CheckTimeout = l.CheckTimeout
	}
	if l.KillGrace.Duration != 0 {
		c.Limits.KillGrace = l.KillGrace
	}
	if over.PromptsDir != "" {
		c.PromptsDir = over.PromptsDir
	}
	if over.WorktreeRoot != "" {
		c.WorktreeRoot = over.WorktreeRoot
	}
	return nil
}

func (c *Config) fill() {
	for _, name := range AllRoles {
		r := c.Roles[name]
		if r == nil {
			r = &Role{}
			c.Roles[name] = r
		}
		if r.MaxTime.Duration == 0 {
			r.MaxTime = Duration{defaultMaxTime[name]}
		}
	}
}

func (c *Config) validate() error {
	for name := range c.Roles {
		if _, ok := defaultMaxTime[name]; !ok {
			return fmt.Errorf("unknown role %q in config (valid: %v)", name, AllRoles)
		}
	}
	if len(c.Harness.Command) == 0 {
		return errors.New("harness.command is empty")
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
