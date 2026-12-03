package lab

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCalc(t *testing.T) {
	cases := []struct{ in, want string }{
		{"0x98000 - 0x1CC", "0x97E34 (622132)"},
		{"0x7F * 0x800", "0x3F800 (260096)"},
		{"0x19D68D - 0x19D628", "0x65 (101)"},
		{"align(0x57D62 + 4, 4) + 0xA8C", "0x587F4 (362484)"},
		{"1 + 2 << 3", "0x18 (24)"},
		{"0xF0 & 0x3C + 1", "0x30 (48)"},
		{"-2 ** 2", "-0x4 (-4) [u32: 0xFFFFFFFC]"},
		{"2 ** 3 ** 2", "0x200 (512)"},
		{"2 ** -1", "0.5 (exactly 1/2)"},
		{"6 * 7 // 4", "0xA (10)"},
		{"5 % -3", "-0x1 (-1) [u32: 0xFFFFFFFF]"},
		{"0x10 ^ 0x01", "0x11 (17)"},
		{"max(3, 0x10, 7)", "0x10 (16)"},
		{"align_down(0x1003, 0x10)", "0x1000 (4096)"},
		{"bits(0xF85F1234, 31, 16)", "0xF85F (63583)"},
		{"s16(0xFFFE)", "-0x2 (-2) [u32: 0xFFFFFFFE]"},
		{"~0 & 0xFF", "0xFF (255)"},
		{"1 << 12 | 0x3", "0x1003 (4099)"},
		{"7 // 2", "0x3 (3)"},
		{"-7 // 2", "-0x4 (-4) [u32: 0xFFFFFFFC]"},
		{"2 ** 10", "0x400 (1024)"},
		{"bswap32(0x11223344)", "0x44332211 (1144201745)"},
		{"1400 * 1.4", "0x7A8 (1960)"},
		{"1 / 3", "0.333333333333 (exactly 1/3)"},
		{"-5 % 3", "0x1 (1)"},
	}
	for _, c := range cases {
		got, err := Calc(c.in)
		if err != nil {
			t.Errorf("Calc(%q): %v", c.in, err)
			continue
		}
		if want := c.in + "  =>  " + c.want; got != want {
			t.Errorf("Calc(%q)\n got %s\nwant %s", c.in, got, want)
		}
	}
}

func TestCalcVariablesAndErrors(t *testing.T) {
	got, err := Calc("base = 0x400D0020\noff = 0x401AC368 - base\n_ + 1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "off = 0x401AC368 - base  =>  0xDC348") || !strings.HasSuffix(got, "=>  0xDC349 (901961)") {
		t.Errorf("got\n%s", got)
	}
	for _, bad := range []string{"", "x + 1", "1.5 & 1", "1/0", "open('f')", "nope(1)", "1 +", "0x1G", "(1", "1 2"} {
		if _, err := Calc(bad); err == nil {
			t.Errorf("Calc(%q): want an error", bad)
		}
	}
}

func writeInstrument(t *testing.T, wd, name, run, anchor string) {
	t.Helper()
	d := filepath.Join(wd, Dir, instrumentsDir, name)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	must(t, os.WriteFile(filepath.Join(d, docFile), []byte("# "+name+"\n\nPrints a greeting\nfor tests.\n\nUsage: run NAME\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(d, runFile), []byte("#!/bin/sh\n"+run+"\n"), 0o755))
	if anchor != "" {
		must(t, os.WriteFile(filepath.Join(d, anchorFile), []byte("#!/bin/sh\n"+anchor+"\n"), 0o755))
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestLabFlow(t *testing.T) {
	wd := t.TempDir()
	l := &Lab{Workdir: wd, Milestone: 3, Attempt: 1, Role: "worker", AnchorCache: filepath.Join(t.TempDir(), "cache.json")}
	writeInstrument(t, wd, "greet", `echo "hello $1"`, "exit 0")
	writeInstrument(t, wd, "broken-anchor", `echo 42`, "echo anchor drifted; exit 1")
	ctx := context.Background()

	// Observed before the hypothesis: cannot support it.
	early, err := l.Observe(ctx, "greet", []string{"world"}, time.Minute, true)
	must(t, err)
	if early.ID != "O1" || string(early.Output) != "hello world\n" || early.Anchor != AnchorPass {
		t.Fatalf("early = %+v", early.Entry)
	}
	if b, err := os.ReadFile(filepath.Join(wd, early.OutputFile)); err != nil || string(b) != "hello world\n" {
		t.Fatalf("kept output %q, %v", b, err)
	}

	if _, err := l.Hypothesis("", "greets", "says hello", "says hello"); err == nil {
		t.Error("identical prediction and falsifier accepted")
	}
	if _, err := l.Hypothesis("", "greets", "says hello", ""); err == nil {
		t.Error("missing falsifier accepted")
	}
	h, err := l.Hypothesis("", "greet greets its argument", "output is 'hello world'", "output lacks 'world'")
	must(t, err)
	if h.ID != "H1" || h.Milestone != 3 || h.Role != "worker" {
		t.Fatalf("h = %+v", h)
	}

	if _, err := l.Conclude("H1", Confirmed, []string{"O1"}, "matches"); err == nil || !strings.Contains(err.Error(), "BEFORE") {
		t.Errorf("observation before hypothesis accepted: %v", err)
	}
	if _, err := l.Conclude("H1", Confirmed, nil, "matches"); err == nil {
		t.Error("confirmed without observations accepted")
	}
	bad, err := l.Observe(ctx, "broken-anchor", nil, time.Minute, true)
	must(t, err)
	if bad.Anchor != AnchorFail || !strings.Contains(bad.Show(), "anchor test FAILED") {
		t.Errorf("broken anchor: %+v\n%s", bad.Entry, bad.Show())
	}
	if _, err := l.Conclude("H1", Confirmed, []string{bad.ID}, "matches"); err == nil {
		t.Error("observation from a failing anchor accepted")
	}

	o, err := l.Observe(ctx, "greet", []string{"world"}, time.Minute, true)
	must(t, err)
	if o.ID != "O3" {
		t.Fatalf("o.ID = %s", o.ID)
	}
	c, err := l.Conclude("h1", "Confirmed", []string{"o3", "O3"}, "output is exactly as predicted")
	must(t, err)
	if c.Hypothesis != "H1" || len(c.Observations) != 1 {
		t.Errorf("c = %+v", c)
	}
	if _, err := l.Conclude("H1", Falsified, []string{"O3"}, "changed my mind"); err == nil {
		t.Error("second conclusion accepted")
	}

	// Unrecorded observations (a reviewer) leave the notebook alone.
	before, _ := l.Notebook()
	if u, err := l.Observe(ctx, "greet", []string{"x"}, time.Minute, false); err != nil || u.Recorded || u.ID != "" {
		t.Errorf("unrecorded = %+v, %v", u, err)
	}
	after, _ := l.Notebook()
	if len(after) != len(before) {
		t.Errorf("unrecorded observation changed the notebook")
	}

	cat, err := l.Catalog("")
	must(t, err)
	for _, want := range []string{"- greet: Prints a greeting for tests. Usage: run NAME [anchored]", "- H1 [CONFIRMED by O3] greet greets its argument"} {
		if !strings.Contains(cat, want) {
			t.Errorf("catalog lacks %q:\n%s", want, cat)
		}
	}
	if cat, _ := l.Catalog("broken"); strings.Contains(cat, "- greet:") || !strings.Contains(cat, "broken-anchor") {
		t.Errorf("filtered catalog:\n%s", cat)
	}
}

func TestObserveProblems(t *testing.T) {
	wd := t.TempDir()
	l := &Lab{Workdir: wd}
	ctx := context.Background()
	if _, err := l.Observe(ctx, "missing", nil, time.Minute, true); err == nil {
		t.Error("missing instrument ran")
	}
	if _, err := l.Observe(ctx, "../etc", nil, time.Minute, true); err == nil {
		t.Error("path escape accepted")
	}
	d := filepath.Join(wd, Dir, instrumentsDir, "nodoc")
	must(t, os.MkdirAll(d, 0o755))
	must(t, os.WriteFile(filepath.Join(d, runFile), []byte("#!/bin/sh\necho hi\n"), 0o755))
	if _, err := l.Observe(ctx, "nodoc", nil, time.Minute, true); err == nil || !strings.Contains(err.Error(), docFile) {
		t.Errorf("undocumented instrument: %v", err)
	}
	writeInstrument(t, wd, "slow", "sleep 5", "")
	if _, err := l.Observe(ctx, "slow", nil, 200*time.Millisecond, true); err == nil || !strings.Contains(err.Error(), "out of time") {
		t.Errorf("slow instrument: %v", err)
	}
	writeInstrument(t, wd, "fails", "echo no; exit 3", "")
	o, err := l.Observe(ctx, "fails", nil, time.Minute, true)
	if err != nil || *o.Exit != 3 || o.Anchor != AnchorNone {
		t.Errorf("non-zero exit should be an observation: %+v, %v", o, err)
	}
}

func TestCalcFloorDivMatchesPython(t *testing.T) {
	// python3 -c "print(5//-3, 5%-3, -5//-3, -5%-3, 7//-2)" -> -2 -1 1 -2 -4
	for in, want := range map[string]string{"5 // -3": "(-2)", "5 % -3": "(-1)", "-5 // -3": "(1)", "-5 % -3": "(-2)", "7 // -2": "(-4)"} {
		got, err := Calc(in)
		if err != nil || !strings.Contains(got, want) {
			t.Errorf("Calc(%q) = %q, %v; want %s", in, got, err, want)
		}
	}
}

func TestGoInstrument(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go toolchain")
	}
	wd := t.TempDir()
	labDir := filepath.Join(wd, Dir)
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(labDir, rel)
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.WriteFile(p, []byte(content), 0o644))
	}
	write("go.mod", "module lab\n\ngo 1.21\n")
	write("lib/lib.go", "package lib\n\nfunc Add(a, b int) int { return a + b }\n")
	write("instruments/adder/INSTRUMENT.md", "# adder\n\nAdds two integers.\n\nUsage: adder A B\n")
	write("instruments/adder/main.go", `package main

import (
	"fmt"
	"os"
	"strconv"

	"lab/lib"
)

func main() {
	a, _ := strconv.Atoi(os.Args[1])
	b, _ := strconv.Atoi(os.Args[2])
	fmt.Println(lib.Add(a, b))
}
`)
	write("instruments/adder/main_test.go", "package main\n\nimport (\n\t\"testing\"\n\n\t\"lab/lib\"\n)\n\nfunc TestKnown(t *testing.T) {\n\tif lib.Add(2, 3) != 5 {\n\t\tt.Fatal(\"2+3\")\n\t}\n}\n")

	l := &Lab{Workdir: wd, Role: "worker"}
	ins, err := l.Instruments()
	must(t, err)
	if len(ins) != 1 || !ins[0].Go || !ins[0].HasAnchor || ins[0].Problem != "" {
		t.Fatalf("instruments = %+v", ins)
	}
	ctx := context.Background()
	o, err := l.Observe(ctx, "adder", []string{"40", "2"}, 2*time.Minute, true)
	must(t, err)
	if string(o.Output) != "42\n" || o.Anchor != AnchorPass {
		t.Fatalf("observation %+v output %q anchor output %s", o.Entry, o.Output, o.AnchorOutput)
	}

	// The shared library is part of the instrument: changing it changes the
	// hash, and a broken library fails the anchor.
	write("lib/lib.go", "package lib\n\nfunc Add(a, b int) int { return a - b }\n")
	o2, err := l.Observe(ctx, "adder", []string{"40", "2"}, 2*time.Minute, true)
	must(t, err)
	if o2.InstrumentSHA256 == o.InstrumentSHA256 || o2.Anchor != AnchorFail || string(o2.Output) != "38\n" {
		t.Fatalf("after lib change: %+v output %q", o2.Entry, o2.Output)
	}

	write("instruments/adder/main.go", "package main\n\nfunc main() { undefined() }\n")
	if _, err := l.Observe(ctx, "adder", []string{"1", "1"}, 2*time.Minute, true); err == nil || !strings.Contains(err.Error(), "failed to build") {
		t.Fatalf("broken build: %v", err)
	}

	must(t, os.Remove(filepath.Join(labDir, "go.mod")))
	if ins, _ := l.Instruments(); !strings.Contains(ins[0].Problem, "go mod init") {
		t.Errorf("missing go.mod: %+v", ins[0])
	}
}

func TestConvention(t *testing.T) {
	c, ok, err := ParseConvention("# G\n\n## Goal\nx\n\n## Lab\n- Language: Go (no project code to call; stdlib covers binary parsing)\n- Shared helpers in lab/lib.\n")
	if !ok || err != nil || c.Language != "go" || !c.IsGo() || !strings.Contains(c.Notes, "lab/lib") {
		t.Fatalf("c=%+v ok=%v err=%v", c, ok, err)
	}
	if _, ok, _ := ParseConvention("## Goal\nx\n"); ok {
		t.Error("no section should be !ok")
	}
	if _, ok, err := ParseConvention("## Lab\nwhatever\n"); !ok || err == nil {
		t.Error("a Lab section without Language: should be an error")
	}
	cs, _, _ := ParseConvention("## Lab\nLanguage: `C#`\n")
	if cs.Language != "c#" {
		t.Errorf("c# = %q", cs.Language)
	}
	l := &Lab{Workdir: t.TempDir(), Convention: &cs}
	if cat, _ := l.Catalog(""); !strings.HasPrefix(cat, "Lab language (GOAL.md ## Lab): c#.") {
		t.Errorf("catalog:\n%s", cat)
	}
}
