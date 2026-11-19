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
	os.WriteFile(p, []byte("roles:\n  planner:\n    tools: [read, bash]\n    extra_args: [--model, m]\n  reviewer:\n    tools: []\n"), 0o644)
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
		if got := c.ArgsFor(role); strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s: got %q want %q", role, got, want)
		}
	}
}
