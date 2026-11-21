package harness

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/nicois/ratchet/internal/config"
)

func runScript(t *testing.T, script string, w *Watchdog) *Result {
	t.Helper()
	cfg := config.Default()
	cfg.Harness.Command = []string{"bash", "-c", script}
	if cfg.Roles == nil {
		cfg.Roles = map[string]*config.Role{}
	}
	cfg.Roles[config.RoleWorker] = &config.Role{}
	dir := t.TempDir()
	res, err := Run(context.Background(), cfg, TemplateData{Role: config.RoleWorker, Workdir: dir, SessionDir: w.Arm, MaxTimeSeconds: 30}, filepath.Join(dir, "log"), nil, nil, w)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestWatchdogStopsAQuietAgent(t *testing.T) {
	w := &Watchdog{Arm: t.TempDir(), After: 300 * time.Millisecond}
	res := runScript(t, `echo x > "$RATCHET_SESSION_DIR/s.jsonl"; sleep 20`, w)
	if !res.Stalled || res.Duration > 10*time.Second || res.TimedOut {
		t.Fatalf("%+v", res)
	}
}

func TestWatchdogSparesAnActiveAgent(t *testing.T) {
	w := &Watchdog{Arm: t.TempDir(), After: 400 * time.Millisecond}
	res := runScript(t, `for i in 1 2 3 4 5 6; do echo $i >> "$RATCHET_SESSION_DIR/s.jsonl"; sleep 0.2; done`, w)
	if res.Stalled || res.ExitCode != 0 {
		t.Fatalf("%+v", res)
	}
}

// A harness that keeps its transcript elsewhere never arms the watchdog,
// however quiet it is.
func TestWatchdogNeedsATranscriptToArm(t *testing.T) {
	w := &Watchdog{Arm: t.TempDir(), After: 200 * time.Millisecond}
	res := runScript(t, `sleep 1.5`, w)
	if res.Stalled || res.ExitCode != 0 {
		t.Fatalf("%+v", res)
	}
}
