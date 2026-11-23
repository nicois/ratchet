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
