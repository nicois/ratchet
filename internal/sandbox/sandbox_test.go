package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nicois/ratchet/internal/config"
)

func TestDisabledIsIdentity(t *testing.T) {
	argv := []string{"omp", "-p"}
	got, err := Wrap(config.Sandbox{Mode: config.SandboxNone}, Spec{Workdir: "/w"}, argv)
	if err != nil || !slices.Equal(got, argv) {
		t.Fatalf("%v %v", got, err)
	}
}

func TestMountOrder(t *testing.T) {
	wt := t.TempDir()
	os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: x"), 0o644)
	hidden := t.TempDir()
	run := filepath.Join(wt, ".ratchet", "runs", "r") // non-git layout: run dir inside workdir
	out := filepath.Join(run, "out", "w")
	sessions := filepath.Join(run, "sessions")
	own := filepath.Join(sessions, "m001")
	os.MkdirAll(own, 0o755)
	cfg := config.Sandbox{Mode: config.SandboxBwrap, Writable: []string{"/cache"}, ReadOnly: []string{"/cache/cfg"}, Hide: []string{hidden, "/does/not/exist"}}
	got, err := Wrap(cfg, Spec{Workdir: wt, WorkdirWritable: true, RunDir: run, OutDir: out, Hide: []string{sessions}, Writable: []string{own}}, []string{"agent"})
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(got, " ")
	order := []string{
		"--ro-bind / /", "--tmpfs /tmp", "--tmpfs " + hidden,
		"--bind-try /cache /cache", "--ro-bind-try /cache/cfg /cache/cfg",
		"--bind " + wt + " " + wt, "--ro-bind " + wt + "/.git", "--ro-bind " + run + " " + run,
		"--tmpfs " + sessions, "--bind " + own + " " + own, "--bind " + out + " " + out, "--chdir " + wt + " -- agent",
	}
	pos := 0
	for _, o := range order {
		i := strings.Index(s[pos:], o)
		if i < 0 {
			t.Fatalf("%q missing or out of order in:\n%s", o, s)
		}
		pos += i + len(o)
	}
	if strings.Contains(s, "/does/not/exist") {
		t.Fatal("missing hide path should be skipped")
	}
}

func TestReadOnlyRoleWorktree(t *testing.T) {
	wt := t.TempDir()
	got, _ := Wrap(config.Sandbox{Mode: config.SandboxBwrap}, Spec{Workdir: wt}, []string{"x"})
	if strings.Contains(strings.Join(got, " "), "--bind "+wt) {
		t.Fatal("read-only role got a writable worktree")
	}
}

func TestInteractiveKeepsTerminal(t *testing.T) {
	if _, err := os.Stat("/usr/bin/bwrap"); err != nil {
		t.Skip("bwrap not installed")
	}
	cfg := config.Sandbox{Mode: config.SandboxBwrap}
	got, _ := Wrap(cfg, Spec{Workdir: t.TempDir()}, []string{"omp"})
	if !slices.Contains(got, "--new-session") {
		t.Fatal("batch sessions must use --new-session")
	}
	got, _ = Wrap(cfg, Spec{Workdir: t.TempDir(), Interactive: true}, []string{"omp"})
	if slices.Contains(got, "--new-session") {
		t.Fatal("an interactive session needs the terminal")
	}
}
