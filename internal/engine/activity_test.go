package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStatusActivityAndRecent(t *testing.T) {
	r := newRun(t, "happy", true)
	ctx := context.Background()
	must(t, r.Step(ctx))
	must(t, r.Loop(ctx, ctx, 5, time.Time{}))

	s := r.Status()
	if s.Activity.Running {
		t.Fatal("no runner, but status says running")
	}
	if len(s.Recent) == 0 || s.Recent[len(s.Recent)-1].Event != "complete" {
		t.Fatalf("recent events: %+v", s.Recent)
	}
	all, _ := r.Ledger()
	if len(all) > recentEvents && len(s.Recent) != recentEvents {
		t.Fatalf("recent not capped: %d", len(s.Recent))
	}
	if txt := s.Text(); !strings.Contains(txt, "recent (`ratchet log` for all):") || !strings.Contains(txt, "now:        idle") {
		t.Fatalf("text:\n%s", txt)
	}

	// A live runner in the work phase is reported with the worker's log.
	must(t, os.WriteFile(r.P.Pid(), []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o644))
	r.S.Phase = PhaseWork
	log := filepath.Join(r.P.Logs(), "m009-a1-worker.log")
	start := time.Now().Add(-5 * time.Minute).Truncate(time.Second)
	must(t, os.WriteFile(log, []byte("### ratchet worker "+start.Format(time.RFC3339)+"\nworking\n"), 0o644))
	a := r.Status().Activity
	if !a.Running || a.Role != "worker" || a.Log != log || !a.Since.Equal(start) {
		t.Fatalf("activity: %+v", a)
	}
	if want := start.Add(r.Cfg.Roles["worker"].MaxTime.Duration); !a.Deadline.Equal(want) {
		t.Fatalf("deadline %v, want %v", a.Deadline, want)
	}
}

func TestStalePidNotRunning(t *testing.T) {
	r := newRun(t, "happy", true)
	// A pid that cannot exist (beyond pid_max).
	must(t, os.WriteFile(r.P.Pid(), []byte("2147483646\n"), 0o644))
	if r.Status().Activity.Running {
		t.Fatal("stale pid file reported as running")
	}
}

func TestTruncateRuneSafe(t *testing.T) {
	if got := truncate("ab—cd", 3); got != "ab—…" {
		t.Fatalf("got %q", got)
	}
	if got := FormatEntry(LedgerEntry{Time: time.Now(), Event: "rejected", Milestone: 5, Attempt: 1, Title: "T", Detail: "line one\nline two"}, 0); !strings.Contains(got, `m005 a1`) || !strings.Contains(got, `"T": line one`) || strings.Contains(got, "line two") {
		t.Fatalf("FormatEntry: %q", got)
	}
}
