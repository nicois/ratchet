package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/nicois/ratchet/internal/assets"
	"github.com/nicois/ratchet/internal/gitx"
)

// Flag is something about a candidate change the reviewer must address.
// Flags never reject on their own: some binaries and out-of-scope edits are
// legitimate, so a human-like judgement is required.
type Flag struct {
	Path   string
	Reason string
}

// changeFlags inspects the candidate (notch..HEAD) of a code milestone.
// named are files the spec names as its output (spec.Milestone.NamedPaths).
func changeFlags(workdir, notch string, allowed, named []string, maxBytes int64) ([]Flag, error) {
	cs, err := gitx.Changes(workdir, notch, "HEAD")
	if err != nil {
		return nil, err
	}
	var fs []Flag
	for _, p := range named {
		touched := false
		for _, c := range cs {
			if c.Path == p || strings.HasPrefix(c.Path, p+"/") {
				touched = true
				break
			}
		}
		if !touched {
			fs = append(fs, Flag{p, "named in the spec (## Deliverable or ## Allowed paths) but not changed: confirm the deliverable really did not need it"})
		}
	}
	for _, c := range cs {
		if len(allowed) > 0 && !pathAllowed(c.Path, allowed) {
			fs = append(fs, Flag{c.Path, fmt.Sprintf("outside the spec's Allowed paths (%s)", strings.Join(allowed, ", "))})
		}
		if c.Status == "D" {
			continue
		}
		if c.Binary {
			fs = append(fs, Flag{c.Path, "binary file " + map[string]string{"A": "added", "M": "modified", "T": "type changed"}[c.Status]})
		}
		if fi, err := os.Lstat(filepath.Join(workdir, c.Path)); err == nil && fi.Mode().IsRegular() && maxBytes > 0 && fi.Size() > maxBytes {
			fs = append(fs, Flag{c.Path, fmt.Sprintf("large file (%s; limit %s) - tools and downloaded data belong in an asset, not the working directory", assets.HumanSize(fi.Size()), assets.HumanSize(maxBytes))})
		}
		if filepath.Base(c.Path) == ".gitignore" {
			fs = append(fs, Flag{c.Path, ".gitignore changed - check nothing is being hidden"})
		}
	}
	return fs, nil
}

func formatFlags(fs []Flag) string {
	var b strings.Builder
	b.WriteString("# Change flags (computed by ratchet)\n\n")
	if len(fs) == 0 {
		b.WriteString("None.\n")
		return b.String()
	}
	b.WriteString("Each flag must be addressed explicitly in the review's Reason. A flag is not an automatic rejection: accept only if the flagged change is clearly a legitimate part of the deliverable.\n\n")
	for _, f := range fs {
		fmt.Fprintf(&b, "- `%s`: %s\n", f.Path, f.Reason)
	}
	return b.String()
}

// pathAllowed matches a repo-relative path against glob patterns. Patterns
// support *, ? and ** (any number of directories). A pattern without glob
// characters matches that file or anything under that directory.
func pathAllowed(p string, globs []string) bool {
	for _, g := range globs {
		g = strings.TrimPrefix(strings.TrimSpace(g), "./")
		if g == "" {
			continue
		}
		if !strings.ContainsAny(g, "*?[") {
			g = strings.TrimSuffix(g, "/")
			if p == g || strings.HasPrefix(p, g+"/") {
				return true
			}
			continue
		}
		if globRE(g).MatchString(p) {
			return true
		}
	}
	return false
}

func globRE(g string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(g); i++ {
		switch c := g[i]; {
		case strings.HasPrefix(g[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(g[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}
