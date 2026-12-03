// Package harness renders a role's command template and runs it as an
// isolated child process with an enforced deadline.
package harness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"text/template"
	"time"

	"github.com/nicois/ratchet/internal/config"
)

// TemplateData is available to command templates as {{.Field}}. Every field
// is also exported to the child as RATCHET_<UPPER_SNAKE> (e.g. RATCHET_RUN_DIR).
type TemplateData struct {
	Role           string
	Workdir        string // where the agent works (worktree or cwd)
	RunDir         string // ratchet state directory for this run
	PromptFile     string // rendered prompt for this invocation
	OutDir         string // the only run-state directory this role may write
	OutputFile     string // the primary file this role must write (inside OutDir)
	AssetsDir      string // read-only view of this run's assets (RATCHET_ASSETS)
	SessionDir     string // where the harness should keep this invocation's transcript
	MaxTimeSeconds int
	Milestone      int
	Attempt        int
	// ValidateToolFile is ratchet's validate tool definition for the
	// harness (harness.validate_tool); RatchetBin is the ratchet binary it
	// runs.
	ValidateToolFile string
	RatchetBin       string
	// LabToolFile is ratchet's lab tools definition (harness.lab_tools);
	// LabTools are the lab tools this role gets, comma-separated, which the
	// definition registers.
	LabToolFile string
	LabTools    string
	// Tools is the role's full tools list, comma-separated (config.ToolsFor:
	// its tools, the validate tool and its lab tools); harness.tools_args
	// renders it. Filled in by Run and InteractiveArgv from the config.
	Tools string
	// Resume continues the session already in SessionDir: harness.resume_args
	// are spliced in at the "{{.ExtraArgs}}" marker.
	Resume bool
}

func (d TemplateData) env() []string {
	return []string{
		"RATCHET_ROLE=" + d.Role,
		"RATCHET_WORKDIR=" + d.Workdir,
		"RATCHET_RUN_DIR=" + d.RunDir,
		"RATCHET_PROMPT_FILE=" + d.PromptFile,
		"RATCHET_OUT_DIR=" + d.OutDir,
		"RATCHET_OUTPUT_FILE=" + d.OutputFile,
		"RATCHET_ASSETS=" + d.AssetsDir,
		"RATCHET_SESSION_DIR=" + d.SessionDir,
		"RATCHET_MAX_TIME_SECONDS=" + strconv.Itoa(d.MaxTimeSeconds),
		"RATCHET_MILESTONE=" + strconv.Itoa(d.Milestone),
		"RATCHET_ATTEMPT=" + strconv.Itoa(d.Attempt),
		"RATCHET_VALIDATE_TOOL_FILE=" + d.ValidateToolFile,
		"RATCHET_BIN=" + d.RatchetBin,
		"RATCHET_LAB_TOOL_FILE=" + d.LabToolFile,
		"RATCHET_LAB_TOOLS=" + d.LabTools,
		"RATCHET_TOOLS=" + d.Tools,
	}
}

// Render expands an argv template. The extra args spliced in at the
// marker are rendered the same way.
func Render(tmpl []string, extra []string, d TemplateData) ([]string, error) {
	var out []string
	for _, el := range tmpl {
		els := []string{el}
		if el == config.ExtraArgsMarker {
			els = extra
		}
		for _, el := range els {
			s, err := renderArg(el, d)
			if err != nil {
				return nil, err
			}
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("rendered command is empty")
	}
	return out, nil
}

func renderArg(el string, d TemplateData) (string, error) {
	if !strings.Contains(el, "{{") {
		return el, nil
	}
	t, err := template.New("arg").Option("missingkey=error").Parse(el)
	if err != nil {
		return "", fmt.Errorf("command template %q: %w", el, err)
	}
	var b bytes.Buffer
	if err := t.Execute(&b, d); err != nil {
		return "", fmt.Errorf("command template %q: %w", el, err)
	}
	return b.String(), nil
}

type Result struct {
	Argv     []string
	ExitCode int
	// TimedOut means ratchet killed the agent at max_time + kill_grace.
	TimedOut bool
	// OutOfTime means the agent ran for (almost) its whole max_time. A
	// harness that enforces the budget itself (omp --max-time) exits
	// cleanly at the limit, so a zero exit code does not mean it finished.
	OutOfTime bool
	// Stalled means the watchdog stopped the agent: nothing it writes (its
	// transcript, its log, its output files) changed for Watchdog.After.
	Stalled  bool
	Duration time.Duration
	Start    time.Time
}

// Watchdog stops an agent that has gone quiet. It arms only once something
// under Arm has been written - proof the harness records its session there -
// so a harness that writes nowhere ratchet can see is never killed for
// silence. Activity is any change under Arm or Paths.
type Watchdog struct {
	Arm   string
	Paths []string
	After time.Duration
}

// fingerprint summarises the size and modification time of everything
// under the given paths.
func fingerprint(paths ...string) (sum int64, any bool) {
	for _, root := range paths {
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if fi, err := d.Info(); err == nil && !d.IsDir() {
				sum += fi.Size()*1_000_003 + fi.ModTime().UnixNano()
				any = true
			}
			return nil
		})
	}
	return sum, any
}

// watch cancels when the watched paths stop changing for w.After.
func (w *Watchdog) watch(ctx context.Context, stalled *atomic.Bool, cancel func()) {
	poll := w.After / 6
	if poll > 30*time.Second {
		poll = 30 * time.Second
	}
	if poll < 50*time.Millisecond {
		poll = 50 * time.Millisecond
	}
	t := time.NewTicker(poll)
	defer t.Stop()
	all := append([]string{w.Arm}, w.Paths...)
	last, _ := fingerprint(all...)
	changed := time.Now()
	armed := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !armed {
			if _, any := fingerprint(w.Arm); !any {
				continue
			}
			armed = true
		}
		if fp, _ := fingerprint(all...); fp != last {
			last, changed = fp, time.Now()
			continue
		}
		if time.Since(changed) >= w.After {
			stalled.Store(true)
			cancel()
			return
		}
	}
}

// Run executes the role. stdout and stderr go to logPath. The process gets
// its own process group so the whole tree is killed at the deadline.
//
// If echo is non-nil, the command line and the child's output are also
// written to it, each output line prefixed with "[role] ".
//
// wrap, if non-nil, transforms the rendered argv (e.g. into a sandbox).
//
// watch, if non-nil, stops the agent early when it goes quiet.
func Run(ctx context.Context, cfg *config.Config, d TemplateData, logPath string, echo io.Writer, wrap func([]string) ([]string, error), watch *Watchdog) (*Result, error) {
	d = withTools(cfg, d)
	extra := cfg.ArgsFor(d.Role)
	if d.Resume {
		extra = append(slices.Clip(cfg.Harness.ResumeArgs), extra...)
	}
	argv, err := Render(cfg.CommandFor(d.Role), extra, d)
	if err != nil {
		return nil, err
	}
	if wrap != nil {
		if argv, err = wrap(argv); err != nil {
			return nil, err
		}
	}
	deadline := time.Duration(d.MaxTimeSeconds)*time.Second + cfg.Limits.KillGrace.Duration
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	// The watchdog's own cancel, so a stall is not mistaken for the
	// deadline or for ratchet being interrupted.
	ctx, cancelStall := context.WithCancel(ctx)
	defer cancelStall()

	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	defer logf.Close()
	fmt.Fprintf(logf, "### ratchet %s %s\n### argv: %q\n", d.Role, time.Now().Format(time.RFC3339), argv)

	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = d.Workdir
	cmd.Env = buildEnv(cfg, cfg.Roles[d.Role], d)
	cmd.Stdin = nil
	var out io.Writer = logf
	if echo != nil {
		fmt.Fprintf(echo, "[%s] $ (cd %s && %s)\n", d.Role, ShellQuote([]string{d.Workdir}), ShellQuote(argv))
		pw := NewPrefixWriter(echo, "["+d.Role+"] ")
		defer pw.Flush()
		out = io.MultiWriter(logf, pw)
	}
	cmd.Stdout, cmd.Stderr = out, out
	// Own process group: a terminal Ctrl-C reaches ratchet only, so ratchet
	// decides whether to let the session finish. Pdeathsig stops the agent
	// being orphaned if ratchet itself is killed.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 15 * time.Second

	var stalled atomic.Bool
	if watch != nil && watch.After > 0 {
		wctx, stop := context.WithCancel(ctx)
		defer stop()
		go watch.watch(wctx, &stalled, cancelStall)
	}
	start := time.Now()
	runErr := cmd.Run()
	res := &Result{Argv: argv, Duration: time.Since(start), Start: start, Stalled: stalled.Load()}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		res.TimedOut = true
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	var ee *exec.ExitError
	switch {
	case runErr == nil:
	case errors.As(runErr, &ee):
		res.ExitCode = ee.ExitCode()
	case res.TimedOut || res.Stalled:
		res.ExitCode = -1
	default:
		return res, fmt.Errorf("starting %s: %w", argv[0], runErr)
	}
	budget := time.Duration(d.MaxTimeSeconds) * time.Second
	res.OutOfTime = res.TimedOut || (budget > 0 && res.Duration >= budget-budget/50)
	if res.Stalled {
		fmt.Fprintf(logf, "### ratchet stopped the agent: nothing it writes changed for %s\n", watch.After)
	}
	fmt.Fprintf(logf, "### exit=%d timed_out=%v out_of_time=%v stalled=%v duration=%s\n", res.ExitCode, res.TimedOut, res.OutOfTime, res.Stalled, res.Duration.Round(time.Second))
	return res, nil
}

// RunInteractive runs the operator's consult session attached to the
// terminal, with the interactive command template. Ctrl-C goes to the
// harness, not to ratchet.
func RunInteractive(cfg *config.Config, d TemplateData, wrap func([]string) ([]string, error)) error {
	d = withTools(cfg, d)
	argv, err := InteractiveArgv(cfg, d, wrap)
	if err != nil {
		return err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = d.Workdir
	cmd.Env = buildEnv(cfg, cfg.Roles[d.Role], d)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	defer signal.Stop(sig)
	return cmd.Run()
}

// InteractiveArgv renders (and wraps) an interactive role's command line.
func InteractiveArgv(cfg *config.Config, d TemplateData, wrap func([]string) ([]string, error)) ([]string, error) {
	d = withTools(cfg, d)
	argv, err := Render(cfg.InteractiveCommandFor(d.Role), cfg.ArgsFor(d.Role), d)
	if err != nil {
		return nil, err
	}
	if wrap != nil {
		return wrap(argv)
	}
	return argv, nil
}

// withTools sets d.Tools from the same list config.ArgsFor splices
// harness.tools_args for, so the two cannot disagree.
func withTools(cfg *config.Config, d TemplateData) TemplateData {
	d.Tools = strings.Join(cfg.ToolsFor(d.Role), ",")
	return d
}

func buildEnv(cfg *config.Config, role *config.Role, d TemplateData) []string {
	drop := map[string]bool{}
	for _, k := range cfg.Harness.EnvUnset {
		drop[k] = true
	}
	set := map[string]string{}
	for k, v := range cfg.Harness.Env {
		set[k] = v
	}
	for k, v := range role.Env {
		set[k] = v
	}
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if drop[k] || strings.HasPrefix(k, "RATCHET_") {
			continue
		}
		if _, over := set[k]; over {
			continue
		}
		env = append(env, kv)
	}
	for k, v := range set {
		env = append(env, k+"="+v)
	}
	return append(env, d.env()...)
}
