package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/nicois/ratchet/internal/config"
	"github.com/nicois/ratchet/internal/lab"
)

// labParams are every lab tool's parameters; each tool reads its own.
type labParams struct {
	Expressions  string   `json:"expressions"`
	Query        string   `json:"query"`
	Instrument   string   `json:"instrument"`
	Args         []string `json:"args"`
	Question     string   `json:"question"`
	Statement    string   `json:"statement"`
	Prediction   string   `json:"prediction"`
	Falsifier    string   `json:"falsifier"`
	Hypothesis   string   `json:"hypothesis"`
	Verdict      string   `json:"verdict"`
	Observations []string `json:"observations"`
	Reasoning    string   `json:"reasoning"`
}

// LabObserveTimeout bounds one instrument run (and its anchor test).
const labObserveTimeout = 10 * time.Minute

// cmdLabTool runs one of the lab tools (see internal/lab). Problems with
// the agent's request are printed for the agent and exit 1; the tool
// definition shows the agent whatever is printed either way.
func cmdLabTool(name string, args []string) (int, error) {
	fs := flag.NewFlagSet("tool "+name, flag.ContinueOnError)
	raw := fs.String("json", "{}", "the tool's parameters, as a JSON object")
	workdir := fs.String("workdir", os.Getenv("RATCHET_WORKDIR"), "the working directory (default: $RATCHET_WORKDIR)")
	role := fs.String("role", os.Getenv("RATCHET_ROLE"), "the calling role (default: $RATCHET_ROLE)")
	if err := fs.Parse(args); err != nil {
		return exitError, err
	}
	var p labParams
	if err := json.Unmarshal([]byte(*raw), &p); err != nil {
		return exitError, fmt.Errorf("--json: %w", err)
	}
	if name == "calc" {
		return labResult(lab.Calc(p.Expressions))
	}
	if *workdir == "" {
		return exitError, errors.New("--workdir is required outside a ratchet agent session")
	}
	l := &lab.Lab{
		Workdir:   *workdir,
		Role:      *role,
		Milestone: envInt("RATCHET_MILESTONE"),
		Attempt:   envInt("RATCHET_ATTEMPT"),
	}
	if out := os.Getenv("RATCHET_OUT_DIR"); out != "" {
		l.AnchorCache = filepath.Join(out, ".lab-anchors.json")
	}
	if run := os.Getenv("RATCHET_RUN_DIR"); run != "" {
		if b, err := os.ReadFile(filepath.Join(run, "GOAL.md")); err == nil {
			if c, ok, err := lab.ParseConvention(string(b)); ok && err == nil {
				l.Convention = &c
			}
		}
	}
	// Only a worker that can write the working directory records evidence:
	// the notebook is part of its change. Anyone else (a reviewer checking
	// a claim) observes without recording.
	records := *role == config.RoleWorker && syscall.Access(*workdir, 2 /* W_OK */) == nil
	switch name {
	case "lab-catalog":
		return labResult(l.Catalog(p.Query))
	case "lab-observe":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		o, err := l.Observe(ctx, p.Instrument, p.Args, labObserveTimeout, records)
		if err != nil {
			return labResult("", err)
		}
		return labResult(o.Show(), nil)
	case "lab-hypothesis", "lab-conclude":
		if !records {
			return labResult("", errors.New("only a worker in a milestone that may change the working directory records hypotheses and conclusions"))
		}
		if name == "lab-hypothesis" {
			e, err := l.Hypothesis(p.Question, p.Statement, p.Prediction, p.Falsifier)
			if err != nil {
				return labResult("", err)
			}
			return labResult(fmt.Sprintf("%s recorded. Now observe (lab_observe) what would tell the prediction from the falsifier, then lab_conclude %s citing those observations. Observations made before this point cannot be cited.", e.ID, e.ID), nil)
		}
		e, err := l.Conclude(p.Hypothesis, p.Verdict, p.Observations, p.Reasoning)
		if err != nil {
			return labResult("", err)
		}
		return labResult(fmt.Sprintf("%s concluded: %s (evidence: %v).", e.Hypothesis, e.Verdict, e.Observations), nil)
	}
	return exitError, fmt.Errorf("unknown tool %q\n%s", name, toolUsage)
}

func labResult(text string, err error) (int, error) {
	if err != nil {
		fmt.Println("ERROR: " + err.Error())
		return exitError, nil
	}
	fmt.Println(text)
	return exitOK, nil
}

func envInt(k string) int {
	n, _ := strconv.Atoi(os.Getenv(k))
	return n
}

// cmdLab runs `ratchet lab verify`, the check ratchet generates for an
// inquiry milestone (run from the working directory, like any check).
func cmdLab(args []string) (int, error) {
	if len(args) == 0 || args[0] != "verify" {
		return exitError, errors.New("usage: ratchet lab verify --milestone N --questions K [--workdir DIR]")
	}
	fs := flag.NewFlagSet("lab verify", flag.ContinueOnError)
	milestone := fs.Int("milestone", 0, "the inquiry milestone")
	questions := fs.Int("questions", 0, "how many questions its spec asks")
	workdir := fs.String("workdir", ".", "the working directory")
	if err := fs.Parse(args[1:]); err != nil {
		return exitError, err
	}
	if *milestone <= 0 || *questions <= 0 {
		return exitError, errors.New("--milestone and --questions are required")
	}
	wd, err := filepath.Abs(*workdir)
	if err != nil {
		return exitError, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	report, ok := (&lab.Lab{Workdir: wd}).Verify(ctx, *milestone, *questions, labObserveTimeout)
	fmt.Print(report)
	if !ok {
		return exitError, nil
	}
	return exitOK, nil
}
