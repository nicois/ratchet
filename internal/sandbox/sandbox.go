// Package sandbox confines agent and check processes with bubblewrap so they
// can only write where their role needs to.
//
// Mount order matters; later mounts shadow earlier ones:
//
//  1. the whole filesystem read-only, fresh /dev, /proc and a private /tmp
//  2. hidden paths (empty tmpfs, or /dev/null for files)
//  3. ratchet's own paths re-exposed read-only (they may live under /tmp)
//  4. configured writable paths (e.g. the harness's state and caches)
//  5. configured read-only carve-outs inside those (config, skills, plugins)
//     5b. scratch directories: writable through a private overlay whose
//     writes are discarded on exit
//  6. the worktree: writable for the worker and checks, else read-only
//  7. the worktree's .git marker and the run directory: read-only
//  8. the role's output directory: writable
package sandbox

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/nicois/ratchet/internal/config"
)

// Spec describes what one invocation may touch.
type Spec struct {
	Workdir         string
	WorkdirWritable bool
	GitCommonDir    string // shared .git of the repository ("" outside git)
	RunDir          string
	OutDir          string // "" for none
	// AssetsRoot is the shared asset store: always read-only (it may sit
	// inside the working directory outside git).
	AssetsRoot string
	// Hide are directories (typically inside RunDir) replaced by an empty
	// tmpfs; Writable entries inside them are still mounted afterwards.
	Hide []string
	// Writable are extra writable directories, mounted last (e.g. the
	// staging directory a recipe builds an asset into).
	Writable []string
	// Interactive keeps the terminal usable (no --new-session), for a
	// session a human drives. Kernels since 6.2 refuse TIOCSTI input
	// injection by default, which --new-session otherwise guards against.
	Interactive bool
}

// Enabled reports whether cfg asks for sandboxing.
func Enabled(cfg config.Sandbox) bool { return cfg.Mode == config.SandboxBwrap }

// Check verifies the sandbox can be used.
func Check(cfg config.Sandbox) error {
	if !Enabled(cfg) {
		return nil
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		return errors.New("sandbox.mode is bwrap but bwrap is not installed (install bubblewrap, or set sandbox.mode: none)")
	}
	return nil
}

// Wrap returns argv run inside bubblewrap per s, or argv unchanged if the
// sandbox is disabled.
func Wrap(cfg config.Sandbox, s Spec, argv []string) ([]string, error) {
	if !Enabled(cfg) {
		return argv, nil
	}
	if err := Check(cfg); err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	a := []string{"bwrap", "--die-with-parent", "--unshare-pid"}
	if !s.Interactive {
		a = append(a, "--new-session")
	}
	a = append(a, "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--tmpfs", "/tmp")
	if cfg.UnshareNet {
		a = append(a, "--unshare-net")
	}
	for _, p := range cfg.Hide {
		p = expand(p, home)
		fi, err := os.Stat(p)
		switch {
		case err != nil:
		case fi.IsDir():
			a = append(a, "--tmpfs", p, "--remount-ro", p)
		default:
			a = append(a, "--ro-bind", "/dev/null", p)
		}
	}
	for _, p := range []string{s.GitCommonDir, s.RunDir, s.Workdir} {
		if p != "" {
			a = append(a, "--ro-bind", p, p)
		}
	}
	for _, p := range cfg.Writable {
		p = expand(p, home)
		a = append(a, "--bind-try", p, p)
	}
	for _, p := range cfg.ReadOnly {
		p = expand(p, home)
		a = append(a, "--ro-bind-try", p, p)
	}
	for _, p := range cfg.Scratch {
		p = expand(p, home)
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			a = append(a, "--overlay-src", p, "--tmp-overlay", p)
		}
	}
	if s.WorkdirWritable {
		a = append(a, "--bind", s.Workdir, s.Workdir)
	}
	if marker := filepath.Join(s.Workdir, ".git"); exists(marker) {
		a = append(a, "--ro-bind", marker, marker)
	}
	if s.RunDir != "" && within(s.RunDir, s.Workdir) {
		a = append(a, "--ro-bind", s.RunDir, s.RunDir)
	}
	if s.AssetsRoot != "" && exists(s.AssetsRoot) {
		a = append(a, "--ro-bind", s.AssetsRoot, s.AssetsRoot)
	}
	for _, p := range s.Hide {
		if exists(p) {
			a = append(a, "--tmpfs", p)
		}
	}
	for _, p := range s.Writable {
		a = append(a, "--bind", p, p)
	}
	if s.OutDir != "" {
		a = append(a, "--bind", s.OutDir, s.OutDir)
	}
	a = append(a, cfg.ExtraArgs...)
	a = append(a, "--chdir", s.Workdir, "--")
	return append(a, argv...), nil
}

// Wrapper returns a function wrapping argv for spec s, for callers that
// build several commands with the same profile.
func Wrapper(cfg config.Sandbox, s Spec) func([]string) ([]string, error) {
	return func(argv []string) ([]string, error) { return Wrap(cfg, s, argv) }
}

func expand(p, home string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		p = filepath.Join(home, p[2:])
	}
	return filepath.Clean(p)
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..")
}

// Describe summarises the active policy for logs.
func Describe(cfg config.Sandbox) string {
	if !Enabled(cfg) {
		return "none (agents can write anywhere your user can)"
	}
	net := "shared"
	if cfg.UnshareNet {
		net = "none"
	}
	w := append([]string{"worktree (worker and checks only)", "role output dir"}, cfg.Writable...)
	d := fmt.Sprintf("bwrap (writable: %s", strings.Join(w, ", "))
	if len(cfg.Scratch) > 0 {
		d += fmt.Sprintf("; writable, discarded on exit: %s", strings.Join(cfg.Scratch, ", "))
	}
	return d + fmt.Sprintf("; network: %s)", net)
}
