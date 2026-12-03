// Command ratchet drives a goal forward one small, verified milestone at a
// time by invoking a fresh agent harness process for each role.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nicois/ratchet/internal/config"
	"github.com/nicois/ratchet/internal/engine"
	"github.com/nicois/ratchet/internal/gitx"
	"github.com/nicois/ratchet/internal/harness"
	"github.com/nicois/ratchet/internal/risk"
	"github.com/nicois/ratchet/internal/spec"
)

var version = "dev"

// Exit codes, documented in the README for calling agents.
const (
	exitOK        = 0
	exitError     = 1
	exitNeedHuman = 2 // awaiting confirmation, escalated or aborted
	exitLimit     = 3 // iteration/wall-clock limit or interrupted; `ratchet run` continues
)

const usage = `ratchet: drive a goal forward in small, verified, committed milestones.

Usage:
  ratchet init (--goal TEXT | --goal-file FILE) [-v] [--yes] [--no-assess] [--skip-git-check] [--allow-dirty] [--slug S]
  ratchet refine [--print]  before confirm: an interactive agent session that
                            works through the goal's open questions with you,
                            one at a time, and writes your rulings into GOAL.md
  ratchet confirm
  ratchet run [-v] [--max-iterations N] [--max-wall DURATION] [--detach]
  ratchet step [-v]
  ratchet status [--json]
  ratchet wait [--json]
  ratchet log [--json] [-n N] [--milestone N] [--event E,...] [--full]
                            the run's event history (plans, attempts, checks,
                            verdicts, blocks), oldest first
  ratchet stop [--now]      stop a running (e.g. detached) run gracefully
  ratchet resume [--note TEXT] [--phase PHASE]
  ratchet threshold [low|medium|high|blocker|never]
                            show or set the risk at which a direction review
                            stops this run for a human (takes effect live)
  ratchet step-back         ask for a direction review before the next plan
  ratchet curate            ask for a curation pass (tidy dead ends, resources
                            and concerns) before the next plan
  ratchet consult [--print] start an interactive, read-only agent session that
                            explains the run's state and what to run next;
                            --print shows the briefing and command instead
  ratchet assess [list] [--all] [--json]
  ratchet assess add --kind oneoff|standing [--question Q] [--selftest CMD] [--input PATH]... -- CMD
  ratchet assess run [--print] [ID...]
  ratchet assess cancel ID [--note TEXT]
                            read-only observations the planner commissions (or
                            you add) instead of computing facts in its head:
                            list them with their latest output, add one, run
                            them now (--print shows the sandboxed command), or
                            cancel one
  ratchet abort [--reason TEXT]
  ratchet assets [list|rebuild]
                            list the run's assets and the shared catalog, or
                            rebuild missing ones from their recipes
  ratchet config            print the effective configuration
  ratchet sandbox [--role ROLE] [--print] -- CMD...
                            run CMD in a role's sandbox for the current run
                            (default role: worker), to debug what a harness needs
  ratchet tool validate [--role ROLE] [--out DIR]
                            for agents: check a role's output files as ratchet
                            will when the agent stops (defaults from the
                            agent's RATCHET_* environment); exit 0 if valid
  ratchet lab verify --milestone N --questions K [--workdir DIR]
                            an inquiry milestone's check (ratchet writes it):
                            the lab is sound and at least one of the K
                            questions is settled; exit 0 if so
  ratchet version

Common flags: --run-dir DIR (default: the current run for this repo/dir), --config FILE
-v/--verbose: print each harness command, stream agent output prefixed with
[role], and show check results. With --detach this goes to logs/runner.log.

Signals: the first SIGINT/SIGTERM lets the running agent finish, records its
result and stops; a second one kills the agent and rolls the partial phase back.
Either way ` + "`ratchet run`" + ` continues from a consistent state.

Exit codes: 0 ok/complete, 1 error, 2 needs a human, 3 limit reached (run again to continue).
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(exitError)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var code int
	var err error
	switch cmd {
	case "init":
		code, err = cmdInit(args)
	case "confirm":
		code, err = cmdSimple(args, func(r *engine.Run, _ *flag.FlagSet) error {
			if qs := r.OpenQuestions(); len(qs) > 0 {
				fmt.Fprintf(os.Stderr, "warning: %s still has %d open question(s). Confirming means agents will not ask: the run follows whatever default each one states, and judges \"done\" against that reading. Answer them in the goal (or with `ratchet refine`) first if a default is not what you want:\n", r.P.Goal(), len(qs))
				for _, q := range qs {
					fmt.Fprintf(os.Stderr, "  - %s\n", q)
				}
			}
			return r.Confirm()
		})
	case "run":
		code, err = cmdRun(args, false)
	case "step":
		code, err = cmdRun(args, true)
	case "status":
		code, err = cmdStatus(args, false)
	case "wait":
		code, err = cmdStatus(args, true)
	case "log":
		code, err = cmdLog(args)
	case "threshold":
		code, err = cmdThreshold(args)
	case "step-back":
		code, err = cmdStepBack(args)
	case "curate":
		code, err = cmdCurate(args)
	case "consult":
		code, err = cmdConsult(args)
	case "refine":
		code, err = cmdRefine(args)
	case "resume":
		code, err = cmdResume(args)
	case "stop":
		code, err = cmdStop(args)
	case "abort":
		code, err = cmdAbort(args)
	case "config":
		code, err = cmdConfig(args)
	case "sandbox":
		code, err = cmdSandbox(args)
	case "assets":
		code, err = cmdAssets(args)
	case "assess":
		code, err = cmdAssess(args)
	case "tool":
		code, err = cmdTool(args)
	case "lab":
		code, err = cmdLab(args)
	case "version", "--version":
		fmt.Println("ratchet", version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		code = exitError
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "ratchet:", err)
		if code == exitOK {
			code = exitError
		}
	}
	os.Exit(code)
}

type common struct {
	runDir, config string
	json, verbose  bool
}

func newFlags(name string, c *common) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.StringVar(&c.runDir, "run-dir", "", "run directory (default: current run)")
	fs.StringVar(&c.config, "config", "", "extra config file")
	return fs
}

// addVerbose registers -v/--verbose on commands that run agents.
func addVerbose(fs *flag.FlagSet, c *common) {
	const help = "show harness commands, live agent output and check results on stderr"
	fs.BoolVar(&c.verbose, "verbose", false, help)
	fs.BoolVar(&c.verbose, "v", false, help)
}

func setVerbose(r *engine.Run, c *common) {
	if c.verbose {
		r.Verbose = os.Stderr
	}
}

func openRun(c *common) (*engine.Run, error) {
	dir := c.runDir
	if dir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		if dir, err = engine.CurrentRunDir(cwd); err != nil {
			return nil, err
		}
	}
	r, err := engine.Open(dir, c.config)
	if err != nil {
		return nil, err
	}
	r.Log = func(f string, a ...any) {
		fmt.Fprintf(os.Stderr, "%s ratchet: %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(f, a...))
	}
	return r, nil
}

func cmdInit(args []string) (int, error) {
	var c common
	fs := newFlags("init", &c)
	goal := fs.String("goal", "", "the goal, as text")
	goalFile := fs.String("goal-file", "", "read the goal from a file")
	yes := fs.Bool("yes", false, "confirm the assessed goal automatically (skips the human gate)")
	noAssess := fs.Bool("no-assess", false, "skip the assessor; write GOAL.md yourself before `confirm`")
	skipGit := fs.Bool("skip-git-check", false, "allow running outside git (edits in place, no rollback)")
	dirty := fs.Bool("allow-dirty", false, "allow uncommitted changes in the repo (they are NOT included)")
	slug := fs.String("slug", "", "short name for the run/branch")
	addVerbose(fs, &c)
	if err := fs.Parse(args); err != nil {
		return exitError, err
	}
	text := *goal
	if *goalFile != "" {
		b, err := os.ReadFile(*goalFile)
		if err != nil {
			return exitError, err
		}
		text = string(b)
	}
	if text == "" && fs.NArg() > 0 {
		text = strings.Join(fs.Args(), " ")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return exitError, err
	}
	r, err := engine.Init(engine.InitOptions{
		Dir: cwd, Goal: text, Slug: *slug, ConfigPath: c.config,
		SkipGitCheck: *skipGit, AllowDirty: *dirty, AutoConfirm: *yes, SkipAssessor: *noAssess,
	})
	if err != nil {
		return exitError, err
	}
	r.Log = func(f string, a ...any) { fmt.Fprintf(os.Stderr, "ratchet: %s\n", fmt.Sprintf(f, a...)) }
	setVerbose(r, &c)
	ctx, _, stop := signalContexts()
	defer stop()
	if r.S.Phase == engine.PhaseAssess {
		unlock, err := engine.Lock(r.P)
		if err != nil {
			return exitError, err
		}
		err = r.Step(ctx)
		unlock()
		var st *engine.Stopped
		if errors.As(err, &st) {
			fmt.Print(r.Status().Text())
			return exitLimit, nil
		}
		if err != nil {
			return exitError, err
		}
	}
	fmt.Print(r.Status().Text())
	if r.S.Phase == engine.PhasePlan {
		return exitOK, nil // confirmed (--yes) and ready for `ratchet run`
	}
	return phaseCode(r.S.Phase), nil
}

func cmdSimple(args []string, f func(*engine.Run, *flag.FlagSet) error) (int, error) {
	var c common
	fs := newFlags("cmd", &c)
	if err := fs.Parse(args); err != nil {
		return exitError, err
	}
	r, err := openRun(&c)
	if err != nil {
		return exitError, err
	}
	unlock, err := engine.Lock(r.P)
	if err != nil {
		return exitError, err
	}
	defer unlock()
	if err := f(r, fs); err != nil {
		return exitError, err
	}
	fmt.Print(r.Status().Text())
	return exitOK, nil
}

func cmdResume(args []string) (int, error) {
	var c common
	fs := newFlags("resume", &c)
	note := fs.String("note", "", "guidance passed to the next planner")
	phase := fs.String("phase", "", "phase to resume in (default: where it stopped)")
	if err := fs.Parse(args); err != nil {
		return exitError, err
	}
	r, err := openRun(&c)
	if err != nil {
		return exitError, err
	}
	unlock, err := engine.Lock(r.P)
	if err != nil {
		return exitError, err
	}
	defer unlock()
	if err := r.Resume(engine.Phase(*phase), *note); err != nil {
		return exitError, err
	}
	fmt.Print(r.Status().Text())
	return exitOK, nil
}

func cmdAbort(args []string) (int, error) {
	var c common
	fs := newFlags("abort", &c)
	reason := fs.String("reason", "aborted by user", "why")
	if err := fs.Parse(args); err != nil {
		return exitError, err
	}
	r, err := openRun(&c)
	if err != nil {
		return exitError, err
	}
	unlock, err := engine.Lock(r.P)
	if err != nil {
		return exitError, err
	}
	defer unlock()
	if err := r.Abort(*reason); err != nil {
		return exitError, err
	}
	fmt.Print(r.Status().Text())
	return exitOK, nil
}

func cmdRun(args []string, single bool) (int, error) {
	var c common
	fs := newFlags("run", &c)
	maxIter := fs.Int("max-iterations", 0, "planning rounds before stopping (default from config)")
	maxWall := fs.Duration("max-wall", 0, "stop after this long (e.g. 4h); 0 = no limit")
	detach := fs.Bool("detach", false, "run in the background; use `ratchet wait` / `status`")
	addVerbose(fs, &c)
	if err := fs.Parse(args); err != nil {
		return exitError, err
	}
	r, err := openRun(&c)
	if err != nil {
		return exitError, err
	}
	setVerbose(r, &c)
	if *detach && !single {
		return detachRun(r, args)
	}
	unlock, err := engine.Lock(r.P)
	if err != nil {
		return exitError, err
	}
	defer unlock()
	_ = os.WriteFile(r.P.Pid(), []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o644)
	defer os.Remove(r.P.Pid())

	ctx, drain, stop := signalContexts()
	defer stop()
	if single {
		err = r.Step(ctx)
	} else {
		var deadline time.Time
		if *maxWall > 0 {
			deadline = time.Now().Add(*maxWall)
		}
		err = r.Loop(ctx, drain, *maxIter, deadline)
	}
	fmt.Print(r.Status().Text())
	var st *engine.Stopped
	if errors.As(err, &st) {
		fmt.Fprintf(os.Stderr, "ratchet: %s\n", st.Reason)
		if st.Limit {
			return exitLimit, nil
		}
		return exitNeedHuman, nil
	}
	if err != nil {
		return exitError, err
	}
	if single {
		return exitOK, nil
	}
	return phaseCode(r.S.Phase), nil
}

// signalContexts implements two-stage shutdown. The first SIGINT/SIGTERM
// cancels drain: the agent session in progress runs to completion, its phase
// is recorded, and ratchet stops before the next phase. A second signal
// cancels hard: the agent is killed and the partial phase is rolled back.
func signalContexts() (hard, drain context.Context, stop func()) {
	hard, cancelHard := context.WithCancel(context.Background())
	drain, cancelDrain := context.WithCancel(context.Background())
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	go func() {
		n := 0
		for range ch {
			n++
			if n == 1 {
				fmt.Fprintln(os.Stderr, "ratchet: stopping after the current phase finishes (the running agent is allowed to complete). Signal again to stop immediately and roll back the partial phase.")
				cancelDrain()
				continue
			}
			fmt.Fprintln(os.Stderr, "ratchet: stopping now; killing the agent and rolling back the partial phase.")
			cancelHard()
		}
	}()
	return hard, drain, func() { signal.Stop(ch); cancelDrain(); cancelHard() }
}

func cmdStop(args []string) (int, error) {
	var c common
	fs := newFlags("stop", &c)
	now := fs.Bool("now", false, "kill the running agent and roll back the partial phase instead of letting it finish")
	if err := fs.Parse(args); err != nil {
		return exitError, err
	}
	r, err := openRun(&c)
	if err != nil {
		return exitError, err
	}
	b, err := os.ReadFile(r.P.Pid())
	if err != nil {
		return exitError, fmt.Errorf("no running ratchet for %s", r.P.Dir)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return exitError, fmt.Errorf("bad pid file %s", r.P.Pid())
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		return exitError, fmt.Errorf("signalling pid %d: %w", pid, err)
	}
	if *now {
		time.Sleep(500 * time.Millisecond)
		_ = syscall.Kill(pid, syscall.SIGTERM)
		fmt.Printf("ratchet: asked pid %d to stop immediately\n", pid)
	} else {
		fmt.Printf("ratchet: asked pid %d to stop after the current phase; `ratchet wait` to block until it has\n", pid)
	}
	return exitOK, nil
}

// detachRun re-executes ratchet in a new session with output to the runner log.
func detachRun(r *engine.Run, args []string) (int, error) {
	self, err := os.Executable()
	if err != nil {
		return exitError, err
	}
	var child []string
	for _, a := range args {
		if a != "--detach" && a != "-detach" {
			child = append(child, a)
		}
	}
	child = append([]string{"run", "--run-dir", r.P.Dir}, child...)
	logf, err := os.OpenFile(r.P.RunnerLog(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return exitError, err
	}
	defer logf.Close()
	cmd := exec.Command(self, child...)
	cmd.Dir = r.S.Workdir
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return exitError, err
	}
	fmt.Printf("ratchet: running in background (pid %d)\n  log:    %s\n  status: ratchet status --run-dir %s\n  wait:   ratchet wait --run-dir %s\n",
		cmd.Process.Pid, r.P.RunnerLog(), r.P.Dir, r.P.Dir)
	return exitOK, cmd.Process.Release()
}

func cmdStatus(args []string, wait bool) (int, error) {
	var c common
	fs := newFlags("status", &c)
	fs.BoolVar(&c.json, "json", false, "machine-readable output")
	if err := fs.Parse(args); err != nil {
		return exitError, err
	}
	r, err := openRun(&c)
	if err != nil {
		return exitError, err
	}
	if wait {
		for {
			unlock, err := engine.Lock(r.P)
			if err == nil {
				unlock()
				break
			}
			time.Sleep(3 * time.Second)
		}
		if r, err = openRun(&c); err != nil {
			return exitError, err
		}
	}
	s := r.Status()
	if c.json {
		b, _ := json.MarshalIndent(s, "", "  ")
		fmt.Println(string(b))
	} else {
		fmt.Print(s.Text())
	}
	if wait {
		return phaseCode(s.Phase), nil
	}
	return exitOK, nil
}

func cmdSandbox(args []string) (int, error) {
	var c common
	fs := newFlags("sandbox", &c)
	role := fs.String("role", config.RoleWorker, "role profile: assessor, planner, worker, reviewer or check")
	printOnly := fs.Bool("print", false, "print the bwrap command instead of running it")
	if err := fs.Parse(args); err != nil {
		return exitError, err
	}
	argv := fs.Args()
	if len(argv) == 0 {
		argv = []string{"bash"}
	}
	r, err := openRun(&c)
	if err != nil {
		return exitError, err
	}
	full, err := r.SandboxCommand(*role, argv)
	if err != nil {
		return exitError, err
	}
	if *printOnly {
		fmt.Println(harness.ShellQuote(full))
		return exitOK, nil
	}
	cmd := exec.Command(full[0], full[1:]...)
	cmd.Dir = r.S.Workdir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), nil
		}
		return exitError, err
	}
	return exitOK, nil
}

func cmdAssets(args []string) (int, error) {
	var c common
	fs := newFlags("assets", &c)
	if err := fs.Parse(args); err != nil {
		return exitError, err
	}
	action := "list"
	if fs.NArg() > 0 {
		action = fs.Arg(0)
	}
	r, err := openRun(&c)
	if err != nil {
		return exitError, err
	}
	switch action {
	case "list":
		fmt.Print(readOr(r.P.AssetsDoc(), "# Assets available to this run\n\n(none yet)\n"))
		fmt.Println()
		fmt.Print(readOr(filepath.Join(r.P.AssetsRoot(), "CATALOG.md"), "# Asset catalog\n\n(empty)\n"))
		return exitOK, nil
	case "rebuild":
		unlock, err := engine.Lock(r.P)
		if err != nil {
			return exitError, err
		}
		defer unlock()
		ctx, _, stop := signalContexts()
		defer stop()
		report, err := r.RebuildAssets(ctx)
		for _, line := range report {
			fmt.Println(line)
		}
		if err != nil {
			return exitNeedHuman, err
		}
		return exitOK, nil
	}
	return exitError, fmt.Errorf("unknown assets action %q (list, rebuild)", action)
}

func readOr(p, fallback string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return fallback
	}
	return string(b)
}

func cmdConfig(args []string) (int, error) {
	var c common
	fs := newFlags("config", &c)
	if err := fs.Parse(args); err != nil {
		return exitError, err
	}
	cwd, _ := os.Getwd()
	cfg, loaded, err := config.Load(gitx.TopLevel(cwd), c.config)
	if err != nil {
		return exitError, err
	}
	fmt.Println("# searched:", strings.Join(config.Paths(gitx.TopLevel(cwd), c.config), ", "))
	fmt.Println("# loaded:  ", strings.Join(loaded, ", "))
	b, err := cfg.Marshal()
	if err != nil {
		return exitError, err
	}
	fmt.Print(string(b))
	return exitOK, nil
}

func phaseCode(p engine.Phase) int {
	switch p {
	case engine.PhaseComplete:
		return exitOK
	case engine.PhaseAwaitConfirm, engine.PhaseEscalated, engine.PhaseAborted:
		return exitNeedHuman
	}
	return exitLimit
}

func cmdLog(args []string) (int, error) {
	var c common
	fs := newFlags("log", &c)
	fs.BoolVar(&c.json, "json", false, "one JSON object per line")
	last := fs.Int("n", 0, "only the last N events (after filtering)")
	milestone := fs.Int("milestone", 0, "only this milestone")
	events := fs.String("event", "", "only these events, comma-separated (e.g. rejected,blocked)")
	full := fs.Bool("full", false, "show each event's headline and whole detail")
	if err := fs.Parse(args); err != nil {
		return exitError, err
	}
	r, err := openRun(&c)
	if err != nil {
		return exitError, err
	}
	es, err := r.Ledger()
	if err != nil {
		return exitError, err
	}
	want := map[string]bool{}
	for _, e := range strings.Split(*events, ",") {
		if e = strings.TrimSpace(e); e != "" {
			want[e] = true
		}
	}
	var out []engine.LedgerEntry
	for _, e := range es {
		if *milestone > 0 && e.Milestone != *milestone {
			continue
		}
		if len(want) > 0 && !want[e.Event] {
			continue
		}
		out = append(out, e)
	}
	if *last > 0 && len(out) > *last {
		out = out[len(out)-*last:]
	}
	enc := json.NewEncoder(os.Stdout)
	for _, e := range out {
		switch {
		case c.json:
			if err := enc.Encode(e); err != nil {
				return exitError, err
			}
		case *full:
			fmt.Println(engine.FormatEntry(engine.LedgerEntry{Time: e.Time, Event: e.Event, Milestone: e.Milestone, Attempt: e.Attempt, Title: e.Title}, 0))
			if e.Headline != "" {
				fmt.Println("    " + e.Headline)
			}
			if d := strings.TrimSpace(e.Detail); d != "" {
				for _, l := range strings.Split(d, "\n") {
					fmt.Println("    " + l)
				}
			}
		default:
			width := 160
			if e.Headline != "" {
				width = 0 // already short
			}
			fmt.Println(engine.FormatEntry(e, width))
		}
	}
	return exitOK, nil
}

func cmdThreshold(args []string) (int, error) {
	var c common
	fs := newFlags("threshold", &c)
	if err := fs.Parse(args); err != nil {
		return exitError, err
	}
	r, err := openRun(&c)
	if err != nil {
		return exitError, err
	}
	switch fs.NArg() {
	case 0:
	case 1:
		level := strings.ToLower(fs.Arg(0))
		if err := risk.ValidThreshold(level); err != nil {
			return exitError, err
		}
		if err := engine.UpdateSettings(r.P, func(s *engine.Settings) { s.EscalateAt = level }); err != nil {
			return exitError, err
		}
	default:
		return exitError, errors.New("usage: ratchet threshold [low|medium|high|blocker|never]")
	}
	fmt.Printf("direction reviews stop this run at risk: %s (config default: %s)\n", r.EscalateAt(), r.Cfg.Limits.DirectionEscalateAt)
	return exitOK, nil
}

// cmdStepBack only writes the run's settings file, so it works (without the
// run lock) while a runner is live.
func cmdStepBack(args []string) (int, error) {
	var c common
	fs := newFlags("step-back", &c)
	if err := fs.Parse(args); err != nil {
		return exitError, err
	}
	r, err := openRun(&c)
	if err != nil {
		return exitError, err
	}
	if err := engine.UpdateSettings(r.P, func(s *engine.Settings) { s.DirectionRequested = true }); err != nil {
		return exitError, err
	}
	fmt.Println("a direction review will run before the next planning round")
	return exitOK, nil
}

func cmdCurate(args []string) (int, error) {
	var c common
	fs := newFlags("curate", &c)
	if err := fs.Parse(args); err != nil {
		return exitError, err
	}
	r, err := openRun(&c)
	if err != nil {
		return exitError, err
	}
	if err := engine.UpdateSettings(r.P, func(s *engine.Settings) { s.CurateRequested = true }); err != nil {
		return exitError, err
	}
	fmt.Println("a curation pass will run before the next planning round")
	return exitOK, nil
}

// cmdConsult needs no lock: the session only reads the run.
func cmdConsult(args []string) (int, error) {
	var c common
	fs := newFlags("consult", &c)
	print := fs.Bool("print", false, "print the briefing path and command instead of starting the session")
	if err := fs.Parse(args); err != nil {
		return exitError, err
	}
	r, err := openRun(&c)
	if err != nil {
		return exitError, err
	}
	cons, err := r.PrepareConsult()
	if err != nil {
		return exitError, err
	}
	if *print {
		fmt.Printf("briefing: %s\ncommand:  %s\n", cons.PromptFile, harness.ShellQuote(cons.Argv))
		return exitOK, nil
	}
	fmt.Fprintf(os.Stderr, "ratchet: briefing %s\n", cons.PromptFile)
	if err := cons.Run(); err != nil {
		return exitError, err
	}
	return exitOK, nil
}

// cmdRefine holds the lock for the whole session, so the goal cannot be
// confirmed while it is being refined.
func cmdRefine(args []string) (int, error) {
	var c common
	fs := newFlags("refine", &c)
	print := fs.Bool("print", false, "print the briefing, draft and command instead of starting the session")
	if err := fs.Parse(args); err != nil {
		return exitError, err
	}
	r, err := openRun(&c)
	if err != nil {
		return exitError, err
	}
	unlock, err := engine.Lock(r.P)
	if err != nil {
		return exitError, err
	}
	defer unlock()
	ref, err := r.PrepareRefine()
	if err != nil {
		return exitError, err
	}
	if *print {
		fmt.Printf("briefing: %s\ndraft:    %s\ncommand:  %s\n", ref.PromptFile, ref.Draft, harness.ShellQuote(ref.Argv))
		return exitOK, nil
	}
	fmt.Fprintf(os.Stderr, "ratchet: briefing %s\nratchet: the session edits %s; when it ends, ratchet validates it and makes it %s\n", ref.PromptFile, ref.Draft, r.P.Goal())
	if err := ref.Run(); err != nil {
		// The harness exiting non-zero (e.g. Ctrl-C to leave) still leaves a
		// usable draft; apply it if it validates.
		fmt.Fprintf(os.Stderr, "ratchet: session ended: %v\n", err)
	}
	res, err := ref.Finish()
	if err != nil {
		return exitError, err
	}
	switch {
	case !res.Changed:
		fmt.Printf("%s is unchanged.\n", r.P.Goal())
	default:
		fmt.Printf("%s updated (previous version: %s).\n", r.P.Goal(), res.Backup)
		if res.GoalReworded {
			fmt.Println("note: the ## Goal text itself was reworded; check it says what you mean.")
		}
	}
	if len(res.After) > 0 {
		fmt.Printf("%d open question(s) remain; confirming means the run follows their stated defaults:\n", len(res.After))
		for _, q := range res.After {
			fmt.Printf("  - %s\n", q)
		}
	} else {
		fmt.Println("No open questions remain.")
	}
	fmt.Printf("Next: review %s, then `ratchet confirm` (or `ratchet refine` again).\n", r.P.Goal())
	return exitNeedHuman, nil
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func cmdAssess(args []string) (int, error) {
	action := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action, args = args[0], args[1:]
	}
	var c common
	fs := newFlags("assess "+action, &c)
	fs.BoolVar(&c.json, "json", false, "print JSON")
	all := fs.Bool("all", false, "list closed, cancelled and stale assessments too")
	kind := fs.String("kind", "", "add: oneoff or standing")
	question := fs.String("question", "", "add: the question it settles (default: the command)")
	selftest := fs.String("selftest", "", "add: the same method on a known answer, exiting 0 only if it is sound")
	var inputs multiFlag
	fs.Var(&inputs, "input", "add: a working-directory file the probe assumes unchanged (repeatable)")
	note := fs.String("note", "", "cancel: why")
	print := fs.Bool("print", false, "run: print the sandboxed command instead of running it")
	addVerbose(fs, &c)
	// Flags may follow IDs (`cancel A2 --note ...`); for add, everything
	// after the flags is the command.
	var pos []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			return exitError, err
		}
		if fs.NArg() == 0 {
			break
		}
		if action == "add" {
			pos = fs.Args()
			break
		}
		pos, rest = append(pos, fs.Arg(0)), fs.Args()[1:]
	}
	r, err := openRun(&c)
	if err != nil {
		return exitError, err
	}
	setVerbose(r, &c)
	ids := func() ([]int, error) {
		var out []int
		for _, a := range pos {
			id, err := strconv.Atoi(strings.TrimPrefix(strings.ToUpper(a), "A"))
			if err != nil {
				return nil, fmt.Errorf("%q is not an assessment ID (e.g. A3 or 3)", a)
			}
			out = append(out, id)
		}
		return out, nil
	}
	show := func(as []engine.Assessment) (int, error) {
		if c.json {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if as == nil {
				as = []engine.Assessment{}
			}
			return exitOK, enc.Encode(as)
		}
		if len(as) == 0 {
			fmt.Println("no assessments")
		}
		for _, a := range as {
			fmt.Print(r.FormatAssessment(a))
		}
		return exitOK, nil
	}
	switch action {
	case "list":
		as, err := r.Assessments()
		if err != nil {
			return exitError, err
		}
		var out []engine.Assessment
		for _, a := range as {
			switch a.Status {
			case engine.AssessPending, engine.AssessAnswered, engine.AssessActive:
				out = append(out, a)
			default:
				if *all {
					out = append(out, a)
				}
			}
		}
		return show(out)
	case "add":
		if len(pos) == 0 {
			return exitError, errors.New("usage: ratchet assess add --kind oneoff|standing [--question Q] [--selftest CMD] [--input PATH]... -- CMD")
		}
		unlock, err := engine.Lock(r.P)
		if err != nil {
			return exitError, err
		}
		defer unlock()
		// One argument is a script as written; several are argv words.
		command := pos[0]
		if len(pos) > 1 {
			command = harness.ShellQuote(pos)
		}
		id, err := r.AddAssessment(spec.AssessmentItem{Kind: *kind, Question: *question, Command: command, Selftest: *selftest, Inputs: inputs})
		if err != nil {
			return exitError, err
		}
		fmt.Printf("added A%d; it runs before the next planning round (or now: `ratchet assess run A%d`)\n", id, id)
		return exitOK, nil
	case "run":
		want, err := ids()
		if err != nil {
			return exitError, err
		}
		if *print {
			if len(want) == 0 {
				return exitError, errors.New("--print needs the IDs to show")
			}
			as, err := r.Assessments()
			if err != nil {
				return exitError, err
			}
			for _, a := range as {
				for _, id := range want {
					if a.ID == id {
						argv, err := r.AssessmentArgv(a)
						if err != nil {
							return exitError, err
						}
						fmt.Printf("A%d: %s\n", a.ID, harness.ShellQuote(argv))
					}
				}
			}
			return exitOK, nil
		}
		unlock, err := engine.Lock(r.P)
		if err != nil {
			return exitError, err
		}
		defer unlock()
		ctx, _, stop := signalContexts()
		defer stop()
		as, err := r.RunAssessmentsNow(ctx, want)
		if err != nil {
			return exitError, err
		}
		return show(as)
	case "cancel":
		want, err := ids()
		if err != nil {
			return exitError, err
		}
		if len(want) != 1 {
			return exitError, errors.New("usage: ratchet assess cancel ID [--note TEXT]")
		}
		unlock, err := engine.Lock(r.P)
		if err != nil {
			return exitError, err
		}
		defer unlock()
		if err := r.CancelAssessment(want[0], *note); err != nil {
			return exitError, err
		}
		fmt.Printf("cancelled A%d\n", want[0])
		return exitOK, nil
	}
	return exitError, fmt.Errorf("unknown assess action %q (list, add, run, cancel)", action)
}
