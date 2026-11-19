// Package prompts holds the built-in role prompt templates.
package prompts

import (
	"embed"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

//go:embed *.md
var builtin embed.FS

// Load returns the template for role, preferring <dir>/<role>.md if dir is set.
func Load(dir, role string) (string, error) {
	if dir != "" {
		b, err := os.ReadFile(filepath.Join(dir, role+".md"))
		if err == nil {
			return string(b), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	b, err := builtin.ReadFile(role + ".md")
	return string(b), err
}
