package sandbox

import (
	"os"
	"os/exec"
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
	scratch := t.TempDir()
	cfg := config.Sandbox{Mode: config.SandboxBwrap, Writable: []string{"/cache"}, ReadOnly: []string{"/cache/cfg"}, Scratch: []string{scratch, "/does/not/exist"}, Hide: []string{hidden, "/does/not/exist"}}
	got, err := Wrap(cfg, Spec{Workdir: wt, WorkdirWritable: true, RunDir: run, OutDir: out, Hide: []string{sessions}, Writable: []string{own}}, []string{"agent"})
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(got, " ")
	order := []string{
		"--ro-bind / /", "--tmpfs /tmp", "--tmpfs " + hidden,
		"--bind-try /cache /cache", "--ro-bind-try /cache/cfg /cache/cfg",
		"--overlay-src " + scratch + " --tmp-overlay " + scratch,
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
		t.Fatal("missing hide and scratch paths should be skipped")
	}
}

func TestScratchWritesAreDiscarded(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap not installed")
	}
	wt, dir := t.TempDir(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, "addon"), []byte("real"), 0o644))
	// Scratch inside a read-only carve-out, as with ~/.omp/natives.
	cfg := config.Sandbox{Mode: config.SandboxBwrap, ReadOnly: []string{dir}, Scratch: []string{dir}}
	argv, err := Wrap(cfg, Spec{Workdir: wt}, []string{"sh", "-c",
		"touch " + dir + " && echo planted > " + dir + "/addon && echo x > " + dir + "/new && cat " + dir + "/addon"})
	must(err)
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
	if err != nil {
		t.Fatalf("writes inside a scratch dir should succeed: %v\n%s", err, out)
	}
	if strings.TrimSpace(string(out)) != "planted" {
		t.Fatalf("inside: %q", out)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "addon")); string(b) != "real" {
		t.Fatalf("a scratch write leaked out of the sandbox: %q", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "new")); err == nil {
		t.Fatal("a file created in a scratch dir leaked out of the sandbox")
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
