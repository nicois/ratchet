package harness

import (
	"bytes"
	"testing"
)

func TestPrefixWriter(t *testing.T) {
	var b bytes.Buffer
	p := NewPrefixWriter(&b, "[w] ")
	p.Write([]byte("one\ntw"))
	p.Write([]byte("o\nthree"))
	p.Flush()
	if got, want := b.String(), "[w] one\n[w] two\n[w] three\n"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestShellQuote(t *testing.T) {
	got := ShellQuote([]string{"omp", "-p", "--cwd", "/a b", "@/x/p.md", "it's", ""})
	want := `omp -p --cwd '/a b' @/x/p.md 'it'\''s' ''`
	if got != want {
		t.Fatalf("got %s", got)
	}
}
