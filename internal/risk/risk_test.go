package risk

import "testing"

func TestReaches(t *testing.T) {
	cases := []struct {
		level, threshold string
		want             bool
	}{
		{"medium", "blocker", false},
		{"blocker", "blocker", true},
		{"high", "medium", true},
		{"low", "low", true},
		{"blocker", "never", false},
		{"bogus", "low", false},
	}
	for _, c := range cases {
		if got := Reaches(c.level, c.threshold); got != c.want {
			t.Errorf("Reaches(%q, %q) = %v", c.level, c.threshold, got)
		}
	}
	if ValidThreshold("never") != nil || ValidThreshold("High") != nil || ValidThreshold("urgent") == nil {
		t.Error("ValidThreshold")
	}
}
