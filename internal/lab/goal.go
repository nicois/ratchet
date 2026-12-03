package lab

import (
	"errors"
	"regexp"
	"strings"

	"github.com/nicois/ratchet/internal/spec"
)

// Convention is the lab's agreed way of working, from the goal's "## Lab"
// section: the one language its instruments are written in (so they can
// share helpers in lab/lib), and why.
type Convention struct {
	Language string
	// Notes is the rest of the section: the reason, and any other
	// agreement (where helpers live, how to call the project's code).
	Notes string
}

var languageLine = regexp.MustCompile(`(?im)^\s*[-*]?\s*language:\s*(.*?)\s*$`)

// ParseConvention reads the "## Lab" section of a goal. ok is false when
// the goal has no such section.
func ParseConvention(goal string) (c Convention, ok bool, err error) {
	sec := spec.Section(goal, "lab")
	if sec == "" {
		return c, false, nil
	}
	m := languageLine.FindStringSubmatch(sec)
	if m == nil || strings.Trim(m[1], "`*_ ") == "" {
		return c, true, errors.New("## Lab needs a line `Language: <language>` naming the one language the lab's instruments are written in")
	}
	c.Language = strings.ToLower(strings.Trim(m[1], "`*_ "))
	// "Go (because ...)" names the language first: keep just that word.
	if i := strings.IndexAny(c.Language, " (,;:"); i > 0 {
		c.Language = c.Language[:i]
	}
	c.Notes = strings.TrimSpace(languageLine.ReplaceAllString(sec, ""))
	return c, true, nil
}

// IsGo reports whether the convention names Go.
func (c Convention) IsGo() bool { return c.Language == "go" || c.Language == "golang" }
