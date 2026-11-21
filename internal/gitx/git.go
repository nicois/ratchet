// Package gitx wraps the handful of git operations ratchet needs.
package gitx

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Git runs git in dir and returns trimmed stdout.
func Git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// TopLevel returns the repository (or worktree) root containing dir, or "" if
// dir is not inside a git work tree.
func TopLevel(dir string) string {
	s, err := Git(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return ""
	}
	return s
}

// CommonDir returns the absolute shared .git directory (the same for all
// worktrees of a repository), or "" if not in a repository.
func CommonDir(dir string) string {
	s, err := Git(dir, "rev-parse", "--git-common-dir")
	if err != nil {
		return ""
	}
	if !filepath.IsAbs(s) {
		s = filepath.Join(dir, s)
	}
	abs, err := filepath.Abs(s)
	if err != nil {
		return s
	}
	return abs
}

// Dirty reports whether the work tree has uncommitted changes (tracked or untracked).
func Dirty(dir string) (bool, error) {
	s, err := Git(dir, "status", "--porcelain")
	if err != nil {
		return false, err
	}
	return s != "", nil
}

func Head(dir string) (string, error) { return Git(dir, "rev-parse", "HEAD") }

// BaseCommit returns HEAD, or, in a repository with no commits yet, an empty
// root commit created as a loose object. No branch or ref is updated, so the
// user's unborn branch is left exactly as it was.
func BaseCommit(dir string) (sha string, synthesized bool, err error) {
	if sha, err := Git(dir, "rev-parse", "--verify", "-q", "HEAD^{commit}"); err == nil {
		return sha, false, nil
	}
	if _, err := Git(dir, "symbolic-ref", "-q", "HEAD"); err != nil {
		return "", false, fmt.Errorf("cannot resolve HEAD in %s (detached and invalid?)", dir)
	}
	tree, err := Git(dir, "hash-object", "-t", "tree", "-w", "--stdin")
	if err != nil {
		return "", false, err
	}
	args := append(identityArgs(dir), "commit-tree", tree, "-m", "ratchet: empty root (repository had no commits)")
	sha, err = Git(dir, args...)
	return sha, true, err
}

// AddWorktree creates branch at base and checks it out at path.
func AddWorktree(repo, path, branch, base string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	_, err := Git(repo, "worktree", "add", "-b", branch, path, base)
	return err
}

// identityArgs supplies a fallback committer identity if none is configured,
// so commits never fail in fresh environments.
func identityArgs(dir string) []string {
	if s, _ := Git(dir, "config", "user.email"); s != "" {
		return nil
	}
	return []string{"-c", "user.name=ratchet", "-c", "user.email=ratchet@localhost"}
}

// CommitAll stages everything and commits (allowing an empty commit).
func CommitAll(dir, msg string) (string, error) {
	if _, err := Git(dir, "add", "-A"); err != nil {
		return "", err
	}
	args := append(identityArgs(dir), "commit", "-q", "--allow-empty", "--no-verify", "-m", msg)
	if _, err := Git(dir, args...); err != nil {
		return "", err
	}
	return Head(dir)
}

// Squash replaces all commits after base with a single commit containing
// the current tree.
func Squash(dir, base, msg string) (string, error) {
	if _, err := Git(dir, "reset", "-q", "--soft", base); err != nil {
		return "", err
	}
	return CommitAll(dir, msg)
}

// CommitEmptyOnto adds a commit with parent's tree and the message in msgFile
// on top of parent, and moves HEAD's branch to it only if HEAD is still
// parent. The index and work tree are not touched, so an uncommitted change
// stays uncommitted.
func CommitEmptyOnto(dir, parent, msgFile string) (string, error) {
	args := append(identityArgs(dir), "commit-tree", parent+"^{tree}", "-p", parent, "-F", msgFile)
	sha, err := Git(dir, args...)
	if err != nil {
		return "", err
	}
	if _, err := Git(dir, "update-ref", "-m", "ratchet: round-up", "HEAD", sha, parent); err != nil {
		return "", err
	}
	return sha, nil
}

// ResetHard discards all changes, tracked and untracked (not ignored), back to rev.
func ResetHard(dir, rev string) error {
	if _, err := Git(dir, "reset", "-q", "--hard", rev); err != nil {
		return err
	}
	_, err := Git(dir, "clean", "-q", "-fd")
	return err
}

func UpdateRef(dir, ref, sha string) error {
	_, err := Git(dir, "update-ref", ref, sha)
	return err
}

// Diff returns the patch from base to the current work tree, including
// untracked files (via intent-to-add).
func Diff(dir, base string) (string, error) {
	if _, err := Git(dir, "add", "-A", "-N"); err != nil {
		return "", err
	}
	out, err := Git(dir, "diff", "--stat", "--patch", base)
	if _, rerr := Git(dir, "reset", "-q"); rerr != nil && err == nil {
		err = rerr
	}
	return out, err
}

// Log returns one-line log entries in base..head.
func Log(dir, base, head string) (string, error) {
	return Git(dir, "log", "--oneline", "--no-decorate", base+".."+head)
}

// Change is one file changed between two commits.
type Change struct {
	Status string // A, M, D, T
	Path   string
	Binary bool
}

// Changes lists files changed from base to head (renames shown as delete+add).
func Changes(dir, base, head string) ([]Change, error) {
	ns, err := Git(dir, "diff", "--no-renames", "--name-status", "-z", base, head)
	if err != nil {
		return nil, err
	}
	num, err := Git(dir, "diff", "--no-renames", "--numstat", "-z", base, head)
	if err != nil {
		return nil, err
	}
	binary := map[string]bool{}
	for _, rec := range strings.Split(num, "\x00") {
		f := strings.SplitN(rec, "\t", 3)
		if len(f) == 3 && f[0] == "-" && f[1] == "-" {
			binary[f[2]] = true
		}
	}
	var out []Change
	parts := strings.Split(ns, "\x00")
	for i := 0; i+1 < len(parts); i += 2 {
		st, p := parts[i], parts[i+1]
		if st == "" {
			continue
		}
		out = append(out, Change{Status: st[:1], Path: p, Binary: binary[p]})
	}
	return out, nil
}
