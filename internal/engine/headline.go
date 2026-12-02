package engine

import (
	"fmt"
	"strings"
	"time"

	"github.com/nicois/ratchet/internal/harness"
)

// Headlines are what an operator reads: one short line per event, built from
// facts ratchet holds (counts, durations, what happens next), with an
// agent's own words only where the why matters, and then capped. An entry's
// Detail is separate and stays whole: agents and reports read it.

const (
	headlineWidth = 160 // a headline made from an entry's detail
	reasonWidth   = 140 // an agent's reason quoted in a headline
	titleWidth    = 60
)

// Summary is the event's one-line account: its headline or, for events (and
// older ledgers) without one, the start of its detail.
func (e LedgerEntry) Summary() string {
	if e.Headline != "" {
		return e.Headline
	}
	return truncate(firstLine(e.Detail), headlineWidth)
}

// brief caps an agent's reason, and says where the rest is if it was cut.
func brief(s string) string {
	s = oneLine(s)
	if t := truncate(s, reasonWidth); t != s {
		return t + " (`ratchet log --full`)"
	}
	return s
}

func quoteTitle(t string) string { return "\"" + truncate(oneLine(t), titleWidth) + "\"" }

func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// shortDur renders a duration to the precision an operator needs: 40s, 27m,
// 3h05m.
func shortDur(d time.Duration) string {
	if d < time.Minute {
		return d.Round(time.Second).String()
	}
	m := int(d.Round(time.Minute) / time.Minute)
	if m < 60 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dh%02dm", m/60, m%60)
}

// workedHeadline says how a worker's session ended. A stall also sets
// OutOfTime, so it is tested first.
func workedHeadline(res *harness.Result, trace string, fallback bool) string {
	s := shortDur(res.Duration)
	switch {
	case res.Stalled:
		s += ", stopped: it went quiet"
	case res.OutOfTime || res.TimedOut:
		s += ", hit its time limit"
	case res.ExitCode != 0:
		s += fmt.Sprintf(", exited with code %d", res.ExitCode)
	default:
		s += ", finished by itself"
	}
	if trace != "" {
		s += ", transcript suggests " + trace
	}
	if fallback {
		s += ", on the fallback model"
	}
	return s + " → checks"
}

// checksSummary counts results: "3 of 6 failed in 2m".
func checksSummary(rs []CheckResult) string {
	if len(rs) == 0 {
		return "no checks ran"
	}
	failed := 0
	var took time.Duration
	for _, c := range rs {
		took += c.Duration
		if c.ExitCode != 0 {
			failed++
		}
	}
	s := fmt.Sprintf("%d of %d passed", len(rs), len(rs))
	if failed > 0 {
		s = fmt.Sprintf("%d of %d failed", failed, len(rs))
	}
	s += " in " + shortDur(took)
	if len(envFailures(rs)) > 0 {
		s += ", the environment refused writes"
	}
	return s
}

func checkedHeadline(rs []CheckResult, built bool, flags int) string {
	s := "recipe failed, checks not run"
	if built {
		s = checksSummary(rs)
	}
	if flags > 0 {
		s += ", " + count(flags, "flag")
	}
	return s + " → review"
}

// acceptedHeadline gives the milestone's attempts and time since its plan.
func (r *Run) acceptedHeadline() string {
	s := quoteTitle(r.S.MilestoneTitle) + ", " + count(r.S.Attempt, "attempt")
	es, _ := readLedger(r.P)
	for i := len(es) - 1; i >= 0; i-- {
		if es[i].Event == "planned" && es[i].Milestone == r.S.Milestone {
			s += ", " + shortDur(time.Since(es[i].Time)) + " since planned"
			break
		}
	}
	return s + " → next plan"
}

// announceChecks marks the start of checks, which can run for a long time
// with nothing else to show for it.
func (r *Run) announceChecks(what string, n int) {
	if n > 0 {
		r.logf("running %s (m%03d a%d, limit %s each)", count(n, what), r.S.Milestone, r.S.Attempt, shortDur(r.Cfg.Limits.CheckTimeout.Duration))
	}
}

// milestoneLabel is "m008 a2", or "" before any milestone.
func (e LedgerEntry) milestoneLabel() string {
	if e.Milestone == 0 {
		return ""
	}
	return fmt.Sprintf("m%03d a%d", e.Milestone, e.Attempt)
}

// liveLine renders an event for the live log.
func (e LedgerEntry) liveLine() string {
	return strings.TrimRight(fmt.Sprintf("%-8s  %-12s  %s", e.milestoneLabel(), e.Event, e.Summary()), " ")
}
