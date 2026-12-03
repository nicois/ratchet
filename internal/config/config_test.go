package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLayering(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	repo := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(xdg, "ratchet"), 0o755))
	must(t, os.WriteFile(filepath.Join(xdg, "ratchet", "config.yaml"), []byte(`
roles:
  worker:
    extra_args: ["--model", "small"]
    max_time: 45m
limits:
  max_rejections: 5
`), 0o644))
	must(t, os.WriteFile(filepath.Join(repo, ".ratchet.yaml"), []byte(`
roles:
  worker:
    extra_args: ["--model", "smaller"]
  reviewer:
    command: ["other-harness", "{{.PromptFile}}"]
`), 0o644))
	c, loaded, err := Load(repo, "")
	must(t, err)
	if len(loaded) != 2 {
		t.Fatalf("loaded %v", loaded)
	}
	w := c.Roles[RoleWorker]
	if w.ExtraArgs[1] != "smaller" || w.MaxTime.Duration != 45*time.Minute {
		t.Fatalf("worker merged wrong: %+v", w)
	}
	if c.Limits.MaxRejections != 5 || c.Limits.MaxContinuations != 1 {
		t.Fatalf("limits: %+v", c.Limits)
	}
	if c.CommandFor(RoleReviewer)[0] != "other-harness" || c.CommandFor(RolePlanner)[0] != "omp" {
		t.Fatal("per-role command override wrong")
	}
	if c.Roles[RolePlanner].MaxTime.Duration != 10*time.Minute {
		t.Fatal("default max_time not filled")
	}
}

func TestUnknownKeysAndRoles(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	p := filepath.Join(t.TempDir(), "c.yaml")
	must(t, os.WriteFile(p, []byte("rolez: {}\n"), 0o644))
	if _, _, err := Load("", p); err == nil {
		t.Fatal("unknown key should fail")
	}
	must(t, os.WriteFile(p, []byte("roles: {coder: {max_time: 1m}}\n"), 0o644))
	if _, _, err := Load("", p); err == nil {
		t.Fatal("unknown role should fail")
	}
	if _, _, err := Load("", filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Fatal("missing explicit config should fail")
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestToolsDefaultsAndOverride(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	p := filepath.Join(dir, "c.yaml")
	os.WriteFile(p, []byte("harness:\n  validate_tool: {name: \"\"}\n  lab_tools: {args: []}\nroles:\n  planner:\n    tools: [read, bash]\n    extra_args: [--model, m]\n  reviewer:\n    tools: []\n"), 0o644)
	c, _, err := Load(dir, p)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string][]string{
		RolePlanner:  {"--tools=read,bash", "--model", "m"},
		RoleAssessor: {"--tools=read,grep,glob,write,edit"},
		RoleReviewer: nil, // explicit empty list: harness defaults
		RoleWorker:   nil, // workers are unrestricted by default
	}
	for role, want := range cases {
		if got := expandTools(c, role); strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s: got %q want %q", role, got, want)
		}
	}
}

// expandTools is ArgsFor with {{.Tools}} rendered as the harness renders it.
func expandTools(c *Config, role string) []string {
	a := c.ArgsFor(role)
	for i, el := range a {
		a[i] = strings.ReplaceAll(el, "{{.Tools}}", strings.Join(c.ToolsFor(role), ","))
	}
	return a
}

func TestToolsArgs(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	p := filepath.Join(dir, "c.yaml")
	// A flag whose value is a separate argument.
	os.WriteFile(p, []byte("harness:\n  tools_args: [--allowedTools, \"{{ .Tools }}\"]\n"), 0o644)
	c, _, err := Load(dir, p)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.ArgsFor(RoleConsult); strings.Join(got, " ") != "--allowedTools {{ .Tools }}" {
		t.Errorf("consult: %q", got)
	}
	if got := c.ArgsFor(RoleWorker); strings.Contains(strings.Join(got, " "), "allowedTools") {
		t.Errorf("worker has no tools list, got %q", got)
	}
	// [] disables it.
	os.WriteFile(p, []byte("harness:\n  tools_args: []\n"), 0o644)
	if c, _, err = Load(dir, p); err != nil {
		t.Fatal(err)
	}
	if got := c.ArgsFor(RoleConsult); len(got) != 0 {
		t.Errorf("disabled tools_args still given: %q", got)
	}
	// A template that never references the list is a config error.
	os.WriteFile(p, []byte("harness:\n  tools_args: [--tools=]\n"), 0o644)
	if _, _, err = Load(dir, p); err == nil || !strings.Contains(err.Error(), "{{.Tools}}") {
		t.Errorf("tools_args without {{.Tools}}: %v", err)
	}
	// The old key names its replacement.
	os.WriteFile(p, []byte("harness:\n  tools_flag: --tools=\n"), 0o644)
	if _, _, err = Load(dir, p); err == nil || !strings.Contains(err.Error(), "tools_args") {
		t.Errorf("tools_flag: %v", err)
	}
}

func TestValidateToolArgs(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	p := filepath.Join(dir, "c.yaml")
	os.WriteFile(p, []byte("harness:\n  lab_tools: {args: []}\nroles:\n  planner:\n    tools: [read, ratchet_validate]\n    extra_args: [--model, m]\n  reviewer:\n    tools: []\n"), 0o644)
	c, _, err := Load(dir, p)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string][]string{
		// already listed: not added twice
		RolePlanner:  {"--tools=read,ratchet_validate", "-e", "{{.ValidateToolFile}}", "--model", "m"},
		RoleAssessor: {"--tools=read,grep,glob,write,edit,ratchet_validate", "-e", "{{.ValidateToolFile}}"},
		// harness defaults: the tool is loaded, no tools flag
		RoleReviewer: {"-e", "{{.ValidateToolFile}}"},
		// ratchet does not validate worker or consult output
		RoleWorker:  nil,
		RoleConsult: {"--tools=read,grep,glob,bash"},
	}
	for role, want := range cases {
		if got := expandTools(c, role); strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s: got %q want %q", role, got, want)
		}
	}
	// Neither the role's list nor the shared default may be modified in place.
	if got := strings.Join(c.Roles[RoleAssessor].Tools, ","); strings.Contains(got, "ratchet_validate") {
		t.Errorf("assessor tools mutated: %s", got)
	}
	if got := strings.Join(readOnlyTools, ","); strings.Contains(got, "ratchet_validate") {
		t.Errorf("default tools mutated: %s", got)
	}
}

func TestLabToolArgs(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	p := filepath.Join(dir, "c.yaml")
	os.WriteFile(p, []byte("roles:\n  planner:\n    tools: [read, calc]\n"), 0o644)
	c, _, err := Load(dir, p)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string][]string{
		// listed tools are not added twice; validate's args come first
		RolePlanner: {"--tools=read,calc,ratchet_validate,lab_catalog", "-e", "{{.ValidateToolFile}}", "-e", "{{.LabToolFile}}"},
		// unrestricted roles just load the extension
		RoleWorker:   {"-e", "{{.LabToolFile}}"},
		RoleReviewer: {"--tools=read,grep,glob,write,edit,ratchet_validate,calc,lab_catalog,lab_observe", "-e", "{{.ValidateToolFile}}", "-e", "{{.LabToolFile}}"},
		// interactive roles get no lab tools
		RoleConsult: {"--tools=read,grep,glob,bash"},
	}
	for role, want := range cases {
		if got := expandTools(c, role); strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s: got %q want %q", role, got, want)
		}
	}
	if got := c.LabToolsFor(RoleWorker); strings.Join(got, ",") != "calc,lab_catalog,lab_observe,lab_hypothesis,lab_conclude" {
		t.Errorf("worker lab tools: %v", got)
	}
	if strings.Contains(strings.Join(readOnlyTools, ","), "calc") {
		t.Error("default tools mutated")
	}

	os.WriteFile(p, []byte("harness:\n  lab_tools: {args: []}\n"), 0o644)
	if c, _, err = Load(dir, p); err != nil {
		t.Fatal(err)
	}
	if c.LabToolsFor(RoleWorker) != nil || len(c.ArgsFor(RoleWorker)) != 0 {
		t.Errorf("disabled lab tools still given: %v", c.ArgsFor(RoleWorker))
	}
}

func TestInteractiveCommandDerivedFromHarness(t *testing.T) {
	c := Default()
	c.Harness.Command = []string{"omp", "-p", "--model", "m", "--max-time", "{{.MaxTimeSeconds}}", "--max-time=5", "--print", ExtraArgsMarker, "@{{.PromptFile}}"}
	got := strings.Join(c.InteractiveCommandFor(RoleConsult), " ")
	if got != "omp --model m "+ExtraArgsMarker+" @{{.PromptFile}}" {
		t.Fatalf("derived: %s", got)
	}
	c.Harness.InteractiveCommand = []string{"other"}
	if c.InteractiveCommandFor(RoleConsult)[0] != "other" {
		t.Fatal("explicit interactive_command ignored")
	}
}

func TestCuratorAndConsultDefaults(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	c, _, err := Load(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if !c.Limits.CurateEnabled() || c.Roles[RoleCurator].MaxTime.Duration == 0 {
		t.Fatal("curator defaults")
	}
	if got := strings.Join(expandTools(c, RoleConsult), " "); got != "--tools=read,grep,glob,bash" {
		t.Fatalf("consult args: %s", got)
	}
	if got := strings.Join(expandTools(c, RoleRefine), " "); got != "--tools=read,grep,glob,write,edit" || c.Roles[RoleRefine].MaxTime.Duration != 0 {
		t.Fatalf("refine args: %s", got)
	}
}

func TestWithFallback(t *testing.T) {
	c := Default()
	c.fill()
	c.Harness.LabTools = nil
	if c.FallbackFor(RoleWorker) != nil || c.WithFallback(RoleWorker) != c {
		t.Fatal("no fallback configured")
	}
	c.Roles[RoleWorker].ExtraArgs = []string{"--model", "std"}
	c.Roles[RoleWorker].Env = map[string]string{"A": "1"}
	c.Harness.Fallback = &Fallback{ExtraArgs: []string{"--model", "alt"}, Env: map[string]string{"B": "2"}}
	f := c.WithFallback(RoleWorker)
	if got := strings.Join(f.ArgsFor(RoleWorker), " "); got != "--model alt" || f.Roles[RoleWorker].Env["A"] != "1" || f.Roles[RoleWorker].Env["B"] != "2" {
		t.Fatalf("args %q env %v", got, f.Roles[RoleWorker].Env)
	}
	if strings.Join(c.ArgsFor(RoleWorker), " ") != "--model std" || c.Roles[RoleWorker].Env["B"] != "" {
		t.Fatal("WithFallback modified the original")
	}
	c.Roles[RoleReviewer].Fallback = &Fallback{Command: []string{"other"}}
	if c.WithFallback(RoleReviewer).CommandFor(RoleReviewer)[0] != "other" {
		t.Fatal("per-role fallback ignored")
	}
}
