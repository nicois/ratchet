package spec

import (
	"strings"
	"testing"
)

func TestCheckProblems(t *testing.T) {
	bad := []string{
		// m011's check: BRE interval inside a command substitution.
		`test "$(python3 probes/decode_irom_head.py fw.bin | grep -c '^0x400d[0-9a-f]{4} ')" -eq 1336`,
		`grep -q 'foo|bar' x`,
		`grep -c '[0-9]+' x`,
		`! grep -qi "a\(b\)+" x || true`,
		`grep -e '^[a-f]{2}' -q x`,
		`ls | grep -qi 'esp32|manager'`,
	}
	for _, c := range bad {
		if len(CheckProblems([]string{c})) == 0 {
			t.Errorf("not flagged: %s", c)
		}
	}
	good := []string{
		`grep -Ec '^401dd[67][0-9a-f]{2}:' f`,
		`grep -qiE "rs-485|modbus" REPORT.md`,
		`grep -qF 'a|b{2}' f`,
		`grep -P '\d{3}' f`,
		`grep -q '^0x[0-9a-f]\{4\}' f`,
		`grep -q 'C++' f`,
		`grep -q '[|+?{]' f`,
		`grep -m 2 -q 'x' f`,
		`grep --extended-regexp 'a|b' f`,
		`egrep 'a|b' f`,
		`for n in A B; do grep -q "$n" R || exit 1; done`,
		`grep -rqi "mcu_type" REPORT.md disasm/`,
		`python3 -c 'print("grep -c a|b")'`,
		`grep -q "x" f | wc -l | grep -q '{3}'`, // literal brace, not an interval
	}
	for _, c := range good {
		if p := CheckProblems([]string{c}); len(p) != 0 {
			t.Errorf("false positive for %s: %v", c, p)
		}
	}
	if p := CheckProblems(bad[:1]); !strings.Contains(p[0], "grep -E") {
		t.Errorf("message should say how to fix it: %v", p)
	}
}

func TestMilestoneRejectsBRELint(t *testing.T) {
	spec := "# T\n## Objective\no\n## Deliverable\nd\n## Out of scope\nn\n## Checks\n```checks\ngrep -c '^[0-9]{4}' f\n```\n"
	if _, err := ParseMilestone(spec); err == nil || !strings.Contains(err.Error(), "basic regex") {
		t.Fatalf("want lint error, got %v", err)
	}
}

func TestGreenReasonAndNamedPaths(t *testing.T) {
	if r := GreenReason("python3 -m pytest -q  # green: the existing suite must stay passing"); r != "the existing suite must stay passing" {
		t.Fatalf("green reason %q", r)
	}
	if r := GreenReason(`grep -q '# green: x' f`); r != "" {
		t.Fatalf("a quoted marker is not a justification: %q", r)
	}
	spec := "# T\n## Objective\no\n## Deliverable\n- `disasm/w.md`: window at `0x19D600`, using `$RATCHET_ASSETS/x/bin/y` and `notes.md` §3.4n, e.g. `grep -E`\n## Out of scope\nn\n## Allowed paths\n- `disasm/**`\n- `notes.md`\n- `HANDOFF.md`\n- `probes/`\n## Checks\n```checks\ntest -s disasm/w.md\n```\n"
	m, err := ParseMilestone(spec)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(m.NamedPaths, ","); got != "disasm/w.md,notes.md,HANDOFF.md" {
		t.Fatalf("named paths = %s", got)
	}
}

func TestGoalConcernIsABlocker(t *testing.T) {
	cs, err := ParseConcerns("- goal: DoD (d) cannot be met as written. Evidence: m026\n- low (fix-now): typo. Evidence: notes.md\n", 2)
	if err != nil || len(cs) != 2 || !cs[0].Goal || cs[0].Level != "blocker" || cs[1].Goal {
		t.Fatalf("%+v %v", cs, err)
	}
	if _, err := ParseConcerns("- goal (fix-now): x. Evidence: y\n", 2); err == nil {
		t.Fatal("a goal concern is not a nit: dispositions must be refused")
	}
}
