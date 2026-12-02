package engine

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nicois/ratchet/internal/harness"
)

// The live log shows each event's headline, not the agent's prose; the
// ledger keeps the detail whole.
func TestLiveLogShowsHeadlines(t *testing.T) {
	r := newRun(t, "happy", true)
	var lines []string
	r.Log = func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }
	ctx := context.Background()
	must(t, r.Step(ctx)) // assess + auto confirm
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))
	log := strings.Join(lines, "\n")
	for _, want := range []string{
		`m001 a1   planned       "Create hello.txt" (code, `,
		"finished by itself → checks",
		"running 1 check (m001 a1, limit 10s each)",
		"1 of 1 passed in ",
		`m001 a1   accepted      "Create hello.txt", 1 attempt, `,
		"goal met: 1 milestone accepted, goal checks: ",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("live log lacks %q:\n%s", want, log)
		}
	}
	es, err := r.Ledger()
	must(t, err)
	for _, e := range es {
		if e.Event == "worked" && !strings.Contains(e.Detail, "duration=") {
			t.Errorf("worked lost its detail: %+v", e)
		}
		if e.Event == "accepted" && (e.Detail == "" || e.Headline == e.Detail) {
			t.Errorf("accepted lost its detail: %+v", e)
		}
	}
}

func TestSummaryAndFormatEntry(t *testing.T) {
	long := strings.Repeat("x", 1000)
	e := LedgerEntry{Event: "accepted", Milestone: 8, Attempt: 2, Title: "T", Detail: long}
	// Ledgers written before headlines existed: the start of the detail.
	if got := e.Summary(); len([]rune(got)) != headlineWidth+1 {
		t.Errorf("summary is %d runes", len([]rune(got)))
	}
	e.Headline = `"T", 2 attempts`
	if e.Summary() != e.Headline {
		t.Errorf("summary = %q", e.Summary())
	}
	if got := FormatEntry(e, 100); !strings.HasSuffix(got, `accepted    : "T", 2 attempts`) {
		t.Errorf("FormatEntry = %q", got)
	}
	if got := brief(long); !strings.Contains(got, "ratchet log --full") || len([]rune(got)) > reasonWidth+30 {
		t.Errorf("brief = %q", got)
	}
	if got := brief("short\nreason"); got != "short reason" {
		t.Errorf("brief = %q", got)
	}
}

func TestHeadlines(t *testing.T) {
	for d, want := range map[time.Duration]string{
		40 * time.Second: "40s", 27*time.Minute + 33*time.Second: "28m", 59*time.Minute + 45*time.Second: "1h00m", 3*time.Hour + 5*time.Minute: "3h05m",
	} {
		if got := shortDur(d); got != want {
			t.Errorf("shortDur(%s) = %q, want %q", d, got, want)
		}
	}
	for _, c := range []struct {
		res  harness.Result
		want string
	}{
		{harness.Result{Duration: time.Minute}, "1m, finished by itself → checks"},
		{harness.Result{Duration: time.Minute, ExitCode: 1}, "1m, exited with code 1 → checks"},
		{harness.Result{Duration: time.Hour, ExitCode: 1, OutOfTime: true}, "1h00m, hit its time limit → checks"},
		{harness.Result{Duration: time.Hour, ExitCode: -1, OutOfTime: true, Stalled: true}, "1h00m, stopped: it went quiet → checks"},
	} {
		if got := workedHeadline(&c.res, "", false); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
	rs := []CheckResult{{Duration: time.Minute}, {ExitCode: 5, Duration: time.Minute}}
	if got := checkedHeadline(rs, true, 1); got != "1 of 2 failed in 2m, 1 flag → review" {
		t.Errorf("got %q", got)
	}
	if got := checkedHeadline(nil, false, 0); got != "recipe failed, checks not run → review" {
		t.Errorf("got %q", got)
	}
}
