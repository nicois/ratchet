package harness

import (
	"strings"
	"testing"

	"github.com/nicois/ratchet/internal/config"
)

func TestRenderExpandsExtraArgs(t *testing.T) {
	d := TemplateData{Role: "planner", ValidateToolFile: "/run/tools/v.ts"}
	got, err := Render([]string{"omp", config.ExtraArgsMarker, "--role={{.Role}}"}, []string{"--tools=read", "-e", "{{.ValidateToolFile}}"}, d)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, " ") != "omp --tools=read -e /run/tools/v.ts --role=planner" {
		t.Fatalf("%q", got)
	}
	if _, err := Render([]string{config.ExtraArgsMarker}, []string{"{{.Nope}}"}, d); err == nil {
		t.Fatal("an unknown field in an extra arg must be an error")
	}
}

func TestToolsRenderedAndExported(t *testing.T) {
	cfg := config.Default()
	cfg.Harness.LabTools = nil
	cfg.Harness.ToolsArgs = []string{"--allowedTools", "{{.Tools}}"}
	cfg.Roles = map[string]*config.Role{config.RoleConsult: {Tools: []string{"read", "grep"}}}
	cfg.Harness.InteractiveCommand = []string{"h", config.ExtraArgsMarker}
	got, err := InteractiveArgv(cfg, TemplateData{Role: config.RoleConsult}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, " ") != "h --allowedTools read,grep" {
		t.Fatalf("%q", got)
	}
	d := withTools(cfg, TemplateData{Role: config.RoleConsult})
	if !strings.Contains(strings.Join(d.env(), "\n"), "RATCHET_TOOLS=read,grep") {
		t.Fatal("RATCHET_TOOLS not exported")
	}
}
