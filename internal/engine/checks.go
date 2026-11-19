package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

type CheckResult struct {
	Command  string
	ExitCode int
	TimedOut bool
	Duration time.Duration
	Output   string
}

const maxCheckOutput = 3000

// RunChecks executes each command with bash in dir. Ratchet runs checks
// itself so verdicts rest on exit codes, not on an agent's claims.
//
// wrap, if non-nil, transforms each argv (e.g. into a sandbox): checks run
// code the worker wrote, so they get the worker's confinement.
//
// env adds variables (KEY=VALUE) to the inherited environment.
func RunChecks(ctx context.Context, dir string, cmds []string, timeout time.Duration, wrap func([]string) ([]string, error), env ...string) ([]CheckResult, bool) {
	all := true
	var out []CheckResult
	for _, c := range cmds {
		r := runCheck(ctx, dir, c, timeout, wrap, env)
		if r.ExitCode != 0 {
			all = false
		}
		out = append(out, r)
	}
	return out, all && len(cmds) > 0
}

func runCheck(ctx context.Context, dir, command string, timeout time.Duration, wrap func([]string) ([]string, error), env []string) CheckResult {
	argv := []string{"bash", "-c", command}
	if wrap != nil {
		w, err := wrap(argv)
		if err != nil {
			return CheckResult{Command: command, ExitCode: -1, Output: err.Error()}
		}
		argv = w
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	start := time.Now()
	err := cmd.Run()
	r := CheckResult{Command: command, Duration: time.Since(start)}
	var ee *exec.ExitError
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		r.TimedOut, r.ExitCode = true, -1
	case errors.As(err, &ee):
		r.ExitCode = ee.ExitCode()
	case err != nil:
		r.ExitCode = -1
		buf.WriteString("\n" + err.Error())
	}
	o := buf.String()
	if len(o) > maxCheckOutput {
		o = "…(truncated)…\n" + o[len(o)-maxCheckOutput:]
	}
	r.Output = o
	return r
}

// FormatChecks renders results as markdown for the reviewer and humans.
func FormatChecks(title string, rs []CheckResult, pass bool) string {
	var b strings.Builder
	overall := "FAIL"
	if pass {
		overall = "PASS"
	}
	fmt.Fprintf(&b, "# %s (run by ratchet)\n\nOverall: %s\n", title, overall)
	if len(rs) == 0 {
		b.WriteString("\nNo checks were defined.\n")
	}
	for i, r := range rs {
		status := "pass"
		if r.ExitCode != 0 {
			status = "FAIL"
		}
		if r.TimedOut {
			status = "FAIL (timed out)"
		}
		fmt.Fprintf(&b, "\n## %d. `%s`\n%s — exit %d in %s\n\n```\n%s\n```\n", i+1, r.Command, status, r.ExitCode, r.Duration.Round(time.Millisecond), strings.TrimRight(r.Output, "\n"))
	}
	return b.String()
}

func failedSummary(rs []CheckResult) string {
	var f []string
	for _, r := range rs {
		if r.ExitCode != 0 {
			f = append(f, fmt.Sprintf("`%s` (exit %d)", r.Command, r.ExitCode))
		}
	}
	return strings.Join(f, ", ")
}
