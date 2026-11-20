// Package risk is the scale a direction review rates the run on, and the
// threshold at which ratchet stops for a human.
package risk

import (
	"fmt"
	"strings"
)

// Levels, least to most severe.
var Levels = []string{"low", "medium", "high", "blocker"}

// Never, as a threshold, means a direction review never stops the run.
const Never = "never"

// Rank returns a level's position (0 = low), or -1 if s is not a level.
func Rank(s string) int {
	for i, l := range Levels {
		if strings.EqualFold(strings.TrimSpace(s), l) {
			return i
		}
	}
	return -1
}

// ValidThreshold reports whether s is a level or Never.
func ValidThreshold(s string) error {
	if Rank(s) >= 0 || strings.EqualFold(strings.TrimSpace(s), Never) {
		return nil
	}
	return fmt.Errorf("%q: must be one of %s or %s", s, strings.Join(Levels, ", "), Never)
}

// Reaches reports whether a rated level meets the threshold (Never: no).
func Reaches(level, threshold string) bool {
	t := Rank(threshold)
	return t >= 0 && Rank(level) >= t
}
