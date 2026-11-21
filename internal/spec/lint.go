package spec

import (
	"fmt"
	"regexp"
	"strings"
)

// CheckProblems flags check commands that cannot do what they evidently
// intend. A check that can never pass costs whole worker attempts before a
// reviewer notices, so the obvious cases are caught when the spec is written.
//
// The one lint today: grep in basic-regex mode (no -E/-P/-F) given ERE
// syntax. In a BRE `{4}`, `|`, and `+`/`?` are literal characters, so
// `grep -c '^0x[0-9a-f]{4}'` matches nothing and the check can never pass.
func CheckProblems(checks []string) []string {
	var errs []string
	for _, c := range checks {
		for _, p := range breProblems(c) {
			errs = append(errs, fmt.Sprintf("check `%s`: %s", c, p))
		}
	}
	return errs
}

var grepStartRE = regexp.MustCompile(`(?:^|[\s|;&({$` + "`" + `])(grep)\s`)

// breProblems inspects every grep invocation in a shell command.
func breProblems(cmd string) []string {
	var out []string
	for _, m := range grepStartRE.FindAllStringSubmatchIndex(cmd, -1) {
		words := shellWords(cmd[m[2]:])
		if len(words) == 0 || words[0] != "grep" {
			continue
		}
		pat, ok := grepBREPattern(words[1:])
		if !ok {
			continue
		}
		if why := ereInBRE(pat); why != "" {
			out = append(out, fmt.Sprintf("grep without -E treats the pattern %q as a basic regex, where %s; use `grep -E` (or escape it for a basic regex)", pat, why))
		}
	}
	return out
}

// grepBREPattern returns grep's pattern if grep runs in basic-regex mode.
func grepBREPattern(args []string) (string, bool) {
	var pats []string
	takesArg := map[string]bool{"m": true, "A": true, "B": true, "C": true, "d": true, "D": true}
	positional := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case positional || !strings.HasPrefix(a, "-") || a == "-":
			if len(pats) == 0 {
				pats = append(pats, a)
			}
			positional = true // the rest are files
		case a == "--":
			positional = true
		case strings.HasPrefix(a, "--"):
			name, val, hasVal := strings.Cut(a[2:], "=")
			switch name {
			case "extended-regexp", "perl-regexp", "fixed-strings", "file":
				return "", false
			case "regexp":
				if hasVal {
					pats = append(pats, val)
				} else if i+1 < len(args) {
					i++
					pats = append(pats, args[i])
				}
			case "max-count", "after-context", "before-context", "context", "label", "include", "exclude", "exclude-dir":
				if !hasVal {
					i++
				}
			}
		default:
			flags := a[1:]
			for j := 0; j < len(flags); j++ {
				f := flags[j : j+1]
				switch {
				case f == "E" || f == "P" || f == "F" || f == "f":
					return "", false
				case f == "e":
					if j+1 < len(flags) {
						pats = append(pats, flags[j+1:])
					} else if i+1 < len(args) {
						i++
						pats = append(pats, args[i])
					}
					j = len(flags)
				case takesArg[f]:
					if j+1 == len(flags) {
						i++
					}
					j = len(flags)
				}
			}
		}
	}
	if len(pats) == 0 {
		return "", false
	}
	return strings.Join(pats, "\n"), true
}

// ereInBRE names ERE-only syntax in a basic regex, or returns "".
func ereInBRE(p string) string {
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c == '\\' {
			i++
			continue
		}
		if c == '[' { // skip a bracket expression: its contents are literal
			j := i + 1
			if j < len(p) && p[j] == '^' {
				j++
			}
			if j < len(p) && p[j] == ']' {
				j++
			}
			for j < len(p) && p[j] != ']' {
				j++
			}
			if j < len(p) {
				i = j
				if i+1 < len(p) && (p[i+1] == '+' || p[i+1] == '?') {
					return fmt.Sprintf("`%c` after a bracket expression is a literal character, not a repeat", p[i+1])
				}
			}
			continue
		}
		switch {
		case c == '{' && i > 0 && p[i-1] != '^' && i+1 < len(p) && p[i+1] >= '0' && p[i+1] <= '9':
			return "`{n}` is literal text, not a repeat count"
		case c == '|':
			return "`|` is a literal character, not alternation"
		case (c == '+' || c == '?') && i > 0 && p[i-1] == ')':
			return fmt.Sprintf("`%c` after a group is a literal character, not a repeat", c)
		}
	}
	return ""
}

// shellWords splits the start of a shell command into words, honouring
// quotes and backslashes, and stops at the first unquoted operator.
func shellWords(s string) []string {
	var words []string
	var cur strings.Builder
	inWord := false
	flush := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				j = len(s) - i - 1
			}
			cur.WriteString(s[i+1 : i+1+j])
			i += j + 1
			inWord = true
		case c == '"':
			i++
			for ; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("\"\\$`", s[i+1]) >= 0 {
					i++
				}
				cur.WriteByte(s[i])
			}
			inWord = true
		case c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
			inWord = true
		case c == ' ' || c == '\t':
			flush()
		case strings.IndexByte("|;&()<>\n`", c) >= 0:
			flush()
			return words
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	flush()
	return words
}
