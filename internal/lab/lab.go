// Package lab is a run's body of evidence: instruments (small, durable,
// anchored programs that measure something), and a notebook of hypotheses,
// the observations instruments produced, and the conclusions drawn from
// them. It lives in the working directory under Dir, so accepted work keeps
// it (it is committed with the milestone) and rejected work loses it, like
// any other change.
//
// The point is that an agent settles a question by running an instrument,
// not by working it out in its head: every observation is recorded by
// ratchet with the instrument's content hash and output hash, a conclusion
// must cite observations made after its hypothesis was stated (predict
// before measuring), and an instrument whose anchors fail cannot support
// one.
package lab

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Dir is the lab's directory, relative to the working directory.
const Dir = "lab"

// Layout inside Dir.
const (
	instrumentsDir  = "instruments"
	notebookFile    = "notebook.jsonl"
	observationsDir = "observations"
	runFile         = "run"
	anchorFile      = "anchor"
	docFile         = "INSTRUMENT.md"
	// A Go lab is one module (lab/go.mod); shared helpers live in lab/lib.
	goModFile = "go.mod"
	goSumFile = "go.sum"
	libDir    = "lib"
)

// Limits.
const (
	// MaxStoredOutput is how much of an observation's output is kept in the
	// lab (the hash covers all of it).
	MaxStoredOutput = 64 << 10
	// maxShownOutput is how much an agent sees in the tool result.
	maxShownOutput = 12 << 10
	maxShownLines  = 200
)

// Verdicts a conclusion may reach.
const (
	Confirmed    = "confirmed"
	Falsified    = "falsified"
	Inconclusive = "inconclusive"
)

// Anchor states recorded on an observation.
const (
	AnchorPass = "pass"
	AnchorFail = "fail"
	AnchorNone = "none"
)

// Lab is the lab of one working directory.
type Lab struct {
	// Workdir is the working directory the lab lives in.
	Workdir string
	// Milestone and Attempt stamp new notebook entries.
	Milestone, Attempt int
	// Role stamps new entries.
	Role string
	// AnchorCache, if set, is a file remembering which instrument versions
	// passed their anchors, so they are not re-run for every observation.
	AnchorCache string
	// Env is the environment instruments run with (nil: inherit).
	Env []string
	// Now is the clock (tests); nil means time.Now.
	Now func() time.Time
	// Convention is the goal's "## Lab" agreement, if it has one.
	Convention *Convention
}

func (l *Lab) dir() string                   { return filepath.Join(l.Workdir, Dir) }
func (l *Lab) notebook() string              { return filepath.Join(l.dir(), notebookFile) }
func (l *Lab) instrumentDir(n string) string { return filepath.Join(l.dir(), instrumentsDir, n) }

func (l *Lab) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

// Entry is one notebook line. Type says which fields apply.
type Entry struct {
	ID        string    `json:"id,omitempty"`
	Type      string    `json:"type"` // hypothesis | observation | conclusion
	Time      time.Time `json:"time"`
	Milestone int       `json:"milestone,omitempty"`
	Attempt   int       `json:"attempt,omitempty"`
	Role      string    `json:"role,omitempty"`

	// hypothesis
	Question   string `json:"question,omitempty"` // e.g. "Q1": which of the milestone's questions it addresses
	Statement  string `json:"statement,omitempty"`
	Prediction string `json:"prediction,omitempty"`
	Falsifier  string `json:"falsifier,omitempty"`

	// observation
	Instrument       string   `json:"instrument,omitempty"`
	Args             []string `json:"args,omitempty"`
	Exit             *int     `json:"exit,omitempty"`
	Anchor           string   `json:"anchor,omitempty"`
	InstrumentSHA256 string   `json:"instrument_sha256,omitempty"`
	OutputSHA256     string   `json:"output_sha256,omitempty"`
	OutputFile       string   `json:"output_file,omitempty"`
	OutputBytes      int      `json:"output_bytes,omitempty"`

	// conclusion
	Hypothesis   string   `json:"hypothesis,omitempty"`
	Verdict      string   `json:"verdict,omitempty"`
	Observations []string `json:"observations,omitempty"`
	Reasoning    string   `json:"reasoning,omitempty"`
}

// Notebook reads every entry, in order. A missing notebook is empty.
func (l *Lab) Notebook() ([]Entry, error) {
	f, err := os.Open(l.notebook())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var es []Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for n := 1; sc.Scan(); n++ {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, fmt.Errorf("%s line %d: %w", filepath.Join(Dir, notebookFile), n, err)
		}
		es = append(es, e)
	}
	return es, sc.Err()
}

// append adds an entry under the notebook lock, assigning the next id with
// prefix (H or O; "" for none) and letting prepare complete the entry
// first, so ids stay unique when an agent makes calls in parallel.
func (l *Lab) append(e Entry, prefix string, prepare func(e *Entry) error) (Entry, error) {
	if err := os.MkdirAll(l.dir(), 0o755); err != nil {
		return e, err
	}
	unlock, err := lock(l.notebook() + ".lock")
	if err != nil {
		return e, err
	}
	defer unlock()
	if prefix != "" {
		es, err := l.Notebook()
		if err != nil {
			return e, err
		}
		e.ID = nextID(es, prefix)
	}
	if prepare != nil {
		if err := prepare(&e); err != nil {
			return e, err
		}
	}
	e.Time = l.now().UTC()
	e.Milestone, e.Attempt, e.Role = l.Milestone, l.Attempt, l.Role
	b, err := json.Marshal(e)
	if err != nil {
		return e, err
	}
	f, err := os.OpenFile(l.notebook(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return e, err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return e, err
	}
	return e, f.Close()
}

func nextID(es []Entry, prefix string) string {
	max := 0
	for _, e := range es {
		if strings.HasPrefix(e.ID, prefix) {
			if n, err := strconv.Atoi(e.ID[len(prefix):]); err == nil && n > max {
				max = n
			}
		}
	}
	return fmt.Sprintf("%s%d", prefix, max+1)
}

// lock takes an exclusive lock file, waiting up to 30s for another caller.
func lock(path string) (func(), error) {
	deadline := time.Now().Add(30 * time.Second)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			f.Close()
			return func() { os.Remove(path) }, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		// A lock left by a killed process: break it after a while.
		if fi, serr := os.Stat(path); serr == nil && time.Since(fi.ModTime()) > 2*time.Minute {
			os.Remove(path)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the lab notebook is locked (%s)", path)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

var questionID = regexp.MustCompile(`^Q[1-9][0-9]*$`)

// Hypothesis records a claim before it is tested and returns its id.
// question, if not empty, names the milestone question it addresses (Q1).
func (l *Lab) Hypothesis(question, statement, prediction, falsifier string) (Entry, error) {
	question = strings.ToUpper(strings.TrimSpace(question))
	statement, prediction, falsifier = strings.TrimSpace(statement), strings.TrimSpace(prediction), strings.TrimSpace(falsifier)
	switch {
	case question != "" && !questionID.MatchString(question):
		return Entry{}, fmt.Errorf("question must look like Q1, Q2, ... (the numbered questions in the spec), got %q", question)
	case statement == "":
		return Entry{}, errors.New("statement is empty: say what you believe is true")
	case prediction == "":
		return Entry{}, errors.New("prediction is empty: say what an instrument will show if the statement is true")
	case falsifier == "":
		return Entry{}, errors.New("falsifier is empty: say what an instrument would show if the statement is FALSE. A claim nothing could disprove cannot be tested")
	case strings.EqualFold(prediction, falsifier):
		return Entry{}, errors.New("the falsifier must be an outcome different from the prediction")
	}
	return l.append(Entry{Type: "hypothesis", Question: question, Statement: statement, Prediction: prediction, Falsifier: falsifier}, "H", nil)
}

// Conclude records a verdict on an open hypothesis. Confirmed and falsified
// verdicts must cite at least one observation recorded after the
// hypothesis, none of them from an instrument whose anchors failed.
func (l *Lab) Conclude(hyp, verdict string, observations []string, reasoning string) (Entry, error) {
	hyp, verdict, reasoning = strings.ToUpper(strings.TrimSpace(hyp)), strings.ToLower(strings.TrimSpace(verdict)), strings.TrimSpace(reasoning)
	if !slices.Contains([]string{Confirmed, Falsified, Inconclusive}, verdict) {
		return Entry{}, fmt.Errorf("verdict must be %s, %s or %s", Confirmed, Falsified, Inconclusive)
	}
	if reasoning == "" {
		return Entry{}, errors.New("reasoning is empty: say how the observations compare with the prediction and the falsifier")
	}
	es, err := l.Notebook()
	if err != nil {
		return Entry{}, err
	}
	hpos := -1
	for i, e := range es {
		if e.Type == "hypothesis" && e.ID == hyp {
			hpos = i
		}
		if e.Type == "conclusion" && e.Hypothesis == hyp {
			return Entry{}, fmt.Errorf("%s is already concluded (%s). To revise it, state a new hypothesis", hyp, e.Verdict)
		}
	}
	if hpos < 0 {
		return Entry{}, fmt.Errorf("no hypothesis %s in the notebook (lab_catalog lists them)", hyp)
	}
	var cited []string
	for _, o := range observations {
		o = strings.ToUpper(strings.TrimSpace(o))
		if o == "" || slices.Contains(cited, o) {
			continue
		}
		pos := -1
		for i, e := range es {
			if e.Type == "observation" && e.ID == o {
				pos = i
			}
		}
		switch {
		case pos < 0:
			return Entry{}, fmt.Errorf("no observation %s in the notebook", o)
		case pos < hpos:
			return Entry{}, fmt.Errorf("%s was observed BEFORE %s was stated. Predict first, then measure: run the instrument again now (lab_observe) and cite the new observation", o, hyp)
		case es[pos].Anchor == AnchorFail && verdict != Inconclusive:
			return Entry{}, fmt.Errorf("%s came from instrument %q while its anchor test was failing, so it cannot settle anything. Fix the instrument (or its anchor), observe again, and cite that", o, es[pos].Instrument)
		}
		cited = append(cited, o)
	}
	if verdict != Inconclusive && len(cited) == 0 {
		return Entry{}, fmt.Errorf("a %s verdict must cite at least one observation (lab_observe gives you one)", verdict)
	}
	return l.append(Entry{Type: "conclusion", Hypothesis: hyp, Verdict: verdict, Observations: cited, Reasoning: reasoning}, "", nil)
}

// Instrument is one directory under lab/instruments: either an executable
// `run` (any language) with an optional executable `anchor`, or a Go main
// package in the lab's module, whose tests are its anchor.
type Instrument struct {
	Name      string
	Purpose   string // first paragraph of INSTRUMENT.md
	Usage     string // the line starting "Usage:" in INSTRUMENT.md, if any
	Go        bool   // a Go main package rather than a `run` executable
	HasAnchor bool
	Problem   string // why it cannot be run, if it cannot
}

var instrumentName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// Instruments lists the lab's instruments, sorted by name.
func (l *Lab) Instruments() ([]Instrument, error) {
	ents, err := os.ReadDir(filepath.Join(l.dir(), instrumentsDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Instrument
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		out = append(out, l.inspect(e.Name()))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (l *Lab) inspect(name string) Instrument {
	in := Instrument{Name: name}
	dir := l.instrumentDir(name)
	if !instrumentName.MatchString(name) {
		in.Problem = "name must be lowercase letters, digits, . _ -"
	}
	doc, _ := os.ReadFile(filepath.Join(dir, docFile))
	in.Purpose, in.Usage = describe(string(doc))
	if in.Purpose == "" && in.Problem == "" {
		in.Problem = "no " + docFile + " (first paragraph: what it measures)"
	}
	switch {
	case executable(filepath.Join(dir, runFile)):
		in.HasAnchor = executable(filepath.Join(dir, anchorFile))
	case hasGoFiles(dir, false):
		in.Go = true
		in.HasAnchor = hasGoFiles(dir, true)
		if _, err := os.Stat(filepath.Join(l.dir(), goModFile)); err != nil && in.Problem == "" {
			in.Problem = "a Go instrument needs the lab module: create " + filepath.Join(Dir, goModFile) + " (cd " + Dir + " && go mod init lab)"
		}
	case in.Problem == "":
		in.Problem = "no executable `" + runFile + "` (chmod +x, with a #! line) and no Go main package"
	}
	return in
}

// hasGoFiles reports whether dir holds Go source files (tests=false) or Go
// test files (tests=true).
func hasGoFiles(dir string, tests bool) bool {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range ents {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".go") {
			continue
		}
		if strings.HasSuffix(n, "_test.go") == tests {
			return true
		}
	}
	return false
}

func executable(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0
}

// describe returns the first prose paragraph of an INSTRUMENT.md (headings
// skipped) and its "Usage:" line.
func describe(doc string) (purpose, usage string) {
	var para []string
	for _, line := range strings.Split(doc, "\n") {
		t := strings.TrimSpace(line)
		if u, ok := strings.CutPrefix(t, "Usage:"); ok && usage == "" {
			usage = strings.TrimSpace(u)
			continue
		}
		if purpose != "" {
			continue
		}
		switch {
		case strings.HasPrefix(t, "#"):
		case t == "":
			if len(para) > 0 {
				purpose = strings.Join(para, " ")
			}
		default:
			para = append(para, t)
		}
	}
	if purpose == "" {
		purpose = strings.Join(para, " ")
	}
	return purpose, usage
}

// hashInstrument hashes every file an instrument consists of (paths, modes
// and contents), so an observation records exactly which version produced
// it. For a Go instrument that includes the lab's shared library and module
// files, which change what it does.
func (l *Lab) hashInstrument(in Instrument) (string, error) {
	h := sha256.New()
	var files []string
	roots := []string{l.instrumentDir(in.Name)}
	if in.Go {
		roots = append(roots, filepath.Join(l.dir(), libDir), filepath.Join(l.dir(), goModFile), filepath.Join(l.dir(), goSumFile))
	}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) && p == root {
				return nil
			}
			if err != nil {
				return err
			}
			if d.IsDir() && (d.Name() == "__pycache__" || d.Name() == ".pytest_cache") {
				return filepath.SkipDir
			}
			if d.Type().IsRegular() {
				files = append(files, p)
			}
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	sort.Strings(files)
	dir := l.dir()
	for _, p := range files {
		fi, err := os.Stat(p)
		if err != nil {
			return "", err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return "", err
		}
		rel, _ := filepath.Rel(dir, p)
		fmt.Fprintf(h, "%s\x00%o\x00%d\x00", rel, fi.Mode().Perm()&0o111, len(b))
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Observation is what Observe returns.
type Observation struct {
	Entry
	Recorded     bool
	Output       []byte // all of it
	Stderr       []byte
	AnchorOutput string // when the anchor failed
}

// Observe runs an instrument with args from the working directory. With
// record set the observation goes into the notebook (and its output into
// lab/observations); otherwise it is only returned.
func (l *Lab) Observe(ctx context.Context, name string, args []string, timeout time.Duration, record bool) (*Observation, error) {
	name = strings.TrimSpace(name)
	if !instrumentName.MatchString(name) {
		return nil, fmt.Errorf("bad instrument name %q", name)
	}
	in := l.inspect(name)
	if _, err := os.Stat(l.instrumentDir(name)); err != nil {
		return nil, fmt.Errorf("no instrument %q in %s/%s (lab_catalog lists them)", name, Dir, instrumentsDir)
	}
	if in.Problem != "" {
		return nil, fmt.Errorf("instrument %q cannot be run: %s", name, in.Problem)
	}
	sum, err := l.hashInstrument(in)
	if err != nil {
		return nil, err
	}
	o := &Observation{Entry: Entry{Type: "observation", Instrument: name, Args: args, InstrumentSHA256: sum, Anchor: AnchorNone}}
	prog, anchorProg, anchorArgs := filepath.Join(l.instrumentDir(name), runFile), filepath.Join(l.instrumentDir(name), anchorFile), []string(nil)
	if in.Go {
		gobin, err := exec.LookPath("go")
		if err != nil {
			return nil, fmt.Errorf("instrument %q is a Go package, but no go toolchain is on PATH", name)
		}
		pkg := "./" + instrumentsDir + "/" + name
		anchorProg, anchorArgs = gobin, []string{"-C", l.dir(), "test", pkg}
		tmp, err := os.MkdirTemp("", "ratchet-lab-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(tmp)
		prog = filepath.Join(tmp, name)
		_, berr, code, err := l.run(ctx, gobin, []string{"-C", l.dir(), "build", "-o", prog, pkg}, timeout)
		if err != nil {
			return nil, err
		}
		if code != 0 {
			return nil, fmt.Errorf("instrument %q failed to build (go build %s, in %s):\n%s", name, pkg, Dir, tail(string(berr), 40))
		}
	}
	if in.HasAnchor {
		o.Anchor, o.AnchorOutput = l.anchor(ctx, anchorProg, anchorArgs, sum, timeout)
	}
	stdout, stderr, code, err := l.run(ctx, prog, args, timeout)
	if err != nil {
		return nil, err
	}
	o.Output, o.Stderr = stdout, stderr
	o.Exit = &code
	full := sha256.Sum256(stdout)
	o.OutputSHA256 = hex.EncodeToString(full[:])
	o.OutputBytes = len(stdout)
	if !record {
		return o, nil
	}
	e, err := l.append(o.Entry, "O", func(e *Entry) error {
		rel := filepath.Join(Dir, observationsDir, e.ID+".txt")
		if err := os.MkdirAll(filepath.Join(l.Workdir, Dir, observationsDir), 0o755); err != nil {
			return err
		}
		kept := stdout
		if len(kept) > MaxStoredOutput {
			kept = append(slices.Clip(kept[:MaxStoredOutput]), []byte(fmt.Sprintf("\n[ratchet: output truncated: %d of %d bytes kept; output_sha256 covers all of it]\n", MaxStoredOutput, len(stdout)))...)
		}
		e.OutputFile = rel
		return os.WriteFile(filepath.Join(l.Workdir, rel), kept, 0o644)
	})
	if err != nil {
		return nil, err
	}
	o.Entry, o.Recorded = e, true
	return o, nil
}

// anchor runs an instrument's anchor test (prog with args), unless this
// exact version already passed.
func (l *Lab) anchor(ctx context.Context, prog string, args []string, sum string, timeout time.Duration) (state, output string) {
	cache := map[string]bool{}
	if l.AnchorCache != "" {
		if b, err := os.ReadFile(l.AnchorCache); err == nil {
			_ = json.Unmarshal(b, &cache)
		}
		if cache[sum] {
			return AnchorPass, ""
		}
	}
	stdout, stderr, code, err := l.run(ctx, prog, args, timeout)
	if err != nil {
		return AnchorFail, err.Error()
	}
	if code != 0 {
		return AnchorFail, tail(string(stdout)+string(stderr), 40)
	}
	if l.AnchorCache != "" {
		cache[sum] = true
		if b, err := json.Marshal(cache); err == nil {
			_ = os.WriteFile(l.AnchorCache, b, 0o644)
		}
	}
	return AnchorPass, ""
}

// run executes prog from the working directory. A non-zero exit is not an
// error (an instrument may report through it); failing to start, or
// running out of time, is.
func (l *Lab) run(ctx context.Context, prog string, args []string, timeout time.Duration) (stdout, stderr []byte, code int, err error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, prog, args...)
	cmd.Dir = l.Workdir
	cmd.Env = l.Env
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	// Kill the whole process group, as checks do, so children holding the
	// output pipes do not outlive the timeout.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	rerr := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return nil, nil, -1, fmt.Errorf("%s ran out of time after %s: make it faster, or narrow what you ask it", filepath.Base(prog), timeout)
	}
	var ee *exec.ExitError
	if errors.As(rerr, &ee) {
		return o.Bytes(), e.Bytes(), ee.ExitCode(), nil
	}
	if rerr != nil {
		return nil, nil, -1, fmt.Errorf("could not run %s: %w", prog, rerr)
	}
	return o.Bytes(), e.Bytes(), 0, nil
}

// Show renders an observation for the agent: its id and provenance, then
// the output, truncated.
func (o *Observation) Show() string {
	var b strings.Builder
	if o.Recorded {
		fmt.Fprintf(&b, "%s recorded", o.ID)
	} else {
		b.WriteString("Observation (NOT recorded: only a worker's observations go into the notebook)")
	}
	fmt.Fprintf(&b, ": instrument %s", o.Instrument)
	if len(o.Args) > 0 {
		fmt.Fprintf(&b, " %s", strings.Join(quoteArgs(o.Args), " "))
	}
	fmt.Fprintf(&b, ", exit %d, anchor %s, %d bytes of output", *o.Exit, strings.ToUpper(o.Anchor), o.OutputBytes)
	if o.OutputFile != "" {
		fmt.Fprintf(&b, " (kept in %s)", o.OutputFile)
	}
	b.WriteString("\n")
	if o.Anchor == AnchorFail {
		fmt.Fprintf(&b, "WARNING: the instrument's anchor test FAILED, so this output cannot settle a hypothesis. Anchor output:\n%s\n", o.AnchorOutput)
	}
	b.WriteString("--- output ---\n")
	b.WriteString(clip(string(o.Output)))
	if s := strings.TrimSpace(string(o.Stderr)); s != "" {
		b.WriteString("\n--- stderr (not part of the observation) ---\n")
		b.WriteString(tail(s, 20))
	}
	return b.String()
}

func quoteArgs(a []string) []string {
	out := make([]string, len(a))
	for i, s := range a {
		if s == "" || strings.ContainsAny(s, " \t'\"\\$") {
			out[i] = strconv.Quote(s)
		} else {
			out[i] = s
		}
	}
	return out
}

func clip(s string) string {
	lines := strings.SplitAfter(s, "\n")
	cut := false
	if len(lines) > maxShownLines {
		lines, cut = lines[:maxShownLines], true
	}
	s2 := strings.Join(lines, "")
	if len(s2) > maxShownOutput {
		s2, cut = s2[:maxShownOutput], true
	}
	if cut {
		s2 += fmt.Sprintf("\n[ratchet: output shown truncated (%d bytes in all); ask the instrument for less, or read the kept file]", len(s))
	}
	return s2
}

func tail(s string, n int) string {
	ls := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, "\n")
}

// Catalog describes the instruments and hypotheses for an agent, filtered
// to lines containing query (case-insensitive) when it is not empty.
func (l *Lab) Catalog(query string) (string, error) {
	ins, err := l.Instruments()
	if err != nil {
		return "", err
	}
	es, err := l.Notebook()
	if err != nil {
		return "", err
	}
	q := strings.ToLower(strings.TrimSpace(query))
	keep := func(s string) bool { return q == "" || strings.Contains(strings.ToLower(s), q) }

	var b strings.Builder
	if c := l.Convention; c != nil {
		fmt.Fprintf(&b, "Lab language (GOAL.md ## Lab): %s. Write every instrument and helper in it, so they can share %s/%s.", c.Language, Dir, libDir)
		if c.Notes != "" {
			fmt.Fprintf(&b, " %s", strings.Join(strings.Fields(c.Notes), " "))
		}
		b.WriteString("\n\n")
	}
	fmt.Fprintf(&b, "Instruments (%s/%s/<name>; run one with lab_observe):\n", Dir, instrumentsDir)
	shown := 0
	for _, in := range ins {
		line := "- " + in.Name + ": " + in.Purpose
		if in.Usage != "" {
			line += " Usage: " + in.Usage
		}
		if in.Go {
			line += " [go]"
		}
		if in.HasAnchor {
			line += " [anchored]"
		} else {
			line += " [NO anchor test]"
		}
		if in.Problem != "" {
			line += " [BROKEN: " + in.Problem + "]"
		}
		if keep(line) {
			b.WriteString(line + "\n")
			shown++
		}
	}
	if shown == 0 {
		b.WriteString("- (none" + map[bool]string{true: "", false: " matching"}[q == ""] + ")\n")
	}

	concl := map[string]Entry{}
	for _, e := range es {
		if e.Type == "conclusion" {
			concl[e.Hypothesis] = e
		}
	}
	b.WriteString("\nHypotheses (open first):\n")
	var open, closed []string
	for _, e := range es {
		if e.Type != "hypothesis" {
			continue
		}
		if c, ok := concl[e.ID]; ok {
			line := fmt.Sprintf("- %s [%s", e.ID, strings.ToUpper(c.Verdict))
			if len(c.Observations) > 0 {
				line += " by " + strings.Join(c.Observations, ", ")
			}
			line += "]" + questionTag(e) + " " + e.Statement
			if keep(line) {
				closed = append(closed, line)
			}
			continue
		}
		line := fmt.Sprintf("- %s [OPEN]%s %s | predicts: %s | falsified if: %s", e.ID, questionTag(e), e.Statement, e.Prediction, e.Falsifier)
		if keep(line) {
			open = append(open, line)
		}
	}
	if len(open)+len(closed) == 0 {
		b.WriteString("- (none" + map[bool]string{true: "", false: " matching"}[q == ""] + ")\n")
	}
	for _, s := range append(open, closed...) {
		b.WriteString(s + "\n")
	}
	return b.String(), nil
}

func questionTag(e Entry) string {
	if e.Question == "" {
		return ""
	}
	return fmt.Sprintf(" (m%03d %s)", e.Milestone, e.Question)
}
