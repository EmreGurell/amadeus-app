package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"
)

func grepFixture(t *testing.T) (*Workdir, string) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "a.go", "package a\nfunc Foo() {}\nvar x = 1\nfunc Bar() {}\n")
	writeFixture(t, root, "b.go", "package b\nfunc FOO() {}\n")
	writeFixture(t, root, "c.go", "package c\n")
	return w, root
}

func TestGrepDefaultIsFilesWithMatches(t *testing.T) {
	w, _ := grepFixture(t)
	res := run(t, NewGrep(w), map[string]any{"pattern": "func"})
	if res.IsError || res.Output != "a.go\nb.go" {
		t.Fatalf("Output = %q, want only the file paths in walk order", res.Output)
	}
	// Same call with the mode spelled out is identical.
	explicit := run(t, NewGrep(w), map[string]any{"pattern": "func", "output_mode": "files_with_matches"})
	if explicit.Output != res.Output {
		t.Fatalf("explicit = %q", explicit.Output)
	}
}

// A call recorded before output_mode existed (no field) takes the new default.
func TestGrepLegacyCallUsesNewDefault(t *testing.T) {
	w, _ := grepFixture(t)
	res := NewGrep(w).Execute(context.Background(), json.RawMessage(`{"pattern":"func Foo","path":"."}`))
	if res.IsError || res.Output != "a.go" {
		t.Fatalf("Output = %q", res.Output)
	}
}

func TestGrepContentMode(t *testing.T) {
	w, _ := grepFixture(t)
	res := run(t, NewGrep(w), map[string]any{"pattern": "func", "output_mode": "content"})
	want := "a.go:2:func Foo() {}\na.go:4:func Bar() {}\nb.go:2:func FOO() {}"
	if res.Output != want {
		t.Fatalf("Output = %q, want %q", res.Output, want)
	}
}

func TestGrepCountMode(t *testing.T) {
	w, _ := grepFixture(t)
	res := run(t, NewGrep(w), map[string]any{"pattern": "func", "output_mode": "count"})
	want := "a.go: 2\nb.go: 1\ntoplam: 3 eşleşme, 2 dosya"
	if res.Output != want {
		t.Fatalf("Output = %q, want %q", res.Output, want)
	}
}

func TestGrepCaseInsensitive(t *testing.T) {
	w, _ := grepFixture(t)
	res := run(t, NewGrep(w), map[string]any{"pattern": "func foo", "output_mode": "content", "case_insensitive": true})
	if res.Output != "a.go:2:func Foo() {}\nb.go:2:func FOO() {}" {
		t.Fatalf("Output = %q", res.Output)
	}
	res = run(t, NewGrep(w), map[string]any{"pattern": "func foo"})
	if !strings.Contains(res.Output, "eşleşme yok") {
		t.Fatalf("case-sensitive default matched: %q", res.Output)
	}
	// An alternation keeps the flag on both branches.
	res = run(t, NewGrep(w), map[string]any{"pattern": "PACKAGE C|nope", "case_insensitive": true})
	if res.Output != "c.go" {
		t.Fatalf("alternation: %q", res.Output)
	}
}

func TestGrepContextLines(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "f.txt", "1\nM2\n3\n4\nM5\n6\n7\n8\n9\nM10\n11\n")
	writeFixture(t, root, "g.txt", "M1\n2\n")
	res := run(t, NewGrep(w), map[string]any{"pattern": "^M", "output_mode": "content", "context": 1})
	want := strings.Join([]string{
		"f.txt-1-1", "f.txt:2:M2", "f.txt-3-3", // group 1
		"f.txt-4-4", "f.txt:5:M5", "f.txt-6-6", // adjacent: no separator
		"--",
		"f.txt-9-9", "f.txt:10:M10", "f.txt-11-11",
		"--", // between files
		"g.txt:1:M1", "g.txt-2-2",
	}, "\n")
	if res.Output != want {
		t.Fatalf("Output =\n%s\nwant\n%s", res.Output, want)
	}
}

func TestGrepContextOverlapAndFileEdges(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "f.txt", "M1\nx\nM3\n")
	res := run(t, NewGrep(w), map[string]any{"pattern": "^M", "output_mode": "content", "context": 5})
	if res.Output != "f.txt:1:M1\nf.txt-2-x\nf.txt:3:M3" {
		t.Fatalf("Output = %q", res.Output)
	}
}

func TestGrepContextOutOfRange(t *testing.T) {
	w, _ := grepFixture(t)
	for _, c := range []int{-1, 11} {
		res := run(t, NewGrep(w), map[string]any{"pattern": "x", "output_mode": "content", "context": c})
		if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
			t.Errorf("context %d: %q", c, res.Output)
		}
	}
	res := run(t, NewGrep(w), map[string]any{"pattern": "x", "output_mode": "bogus"})
	if !res.IsError || !strings.HasPrefix(res.Output, ClassInvalidInput+":") {
		t.Errorf("bad mode: %q", res.Output)
	}
}

func manyFiles(t *testing.T, root string, n, perFile int) {
	for i := 0; i < n; i++ {
		var b strings.Builder
		for j := 0; j < perFile; j++ {
			b.WriteString("hit\n")
		}
		writeFixture(t, root, fmt.Sprintf("f%02d.txt", i), b.String())
	}
}

func TestGrepMaxResultsMeaningPerMode(t *testing.T) {
	w, root := newTestWorkdir(t)
	manyFiles(t, root, 10, 4)
	tool := NewGrep(w)
	limitNote := "[... 3 sonuç sınırına ulaşıldı, daha dar bir desen dene]"

	files := run(t, tool, map[string]any{"pattern": "hit", "max_results": 3})
	if files.Output != "f00.txt\nf01.txt\nf02.txt\n"+limitNote {
		t.Fatalf("files: %q", files.Output)
	}
	count := run(t, tool, map[string]any{"pattern": "hit", "output_mode": "count", "max_results": 3})
	if count.Output != "f00.txt: 4\nf01.txt: 4\nf02.txt: 4\ntoplam: 12 eşleşme, 3 dosya\n"+limitNote {
		t.Fatalf("count: %q", count.Output)
	}
	content := run(t, tool, map[string]any{"pattern": "hit", "output_mode": "content", "max_results": 3})
	if content.Output != "f00.txt:1:hit\nf00.txt:2:hit\nf00.txt:3:hit\n"+limitNote {
		t.Fatalf("content: %q", content.Output)
	}
}

func TestGrepContentLimitStillShowsTrailingContext(t *testing.T) {
	w, root := newTestWorkdir(t)
	writeFixture(t, root, "f.txt", "M1\nM2\nM3\nafter\nmore\n")
	res := run(t, NewGrep(w), map[string]any{"pattern": "^M", "output_mode": "content", "context": 1, "max_results": 2})
	if !strings.HasPrefix(res.Output, "f.txt:1:M1\nf.txt:2:M2\nf.txt-3-M3\n[... 2 sonuç sınırına") {
		t.Fatalf("Output = %q (M3 is context, not a third match)", res.Output)
	}
}

// endlessReader serves "hit\n" and then an unbounded stream of short lines. It
// counts what was consumed, so a scan that does not stop at the first match
// shows up as a huge count (or the cap below).
type endlessReader struct {
	sent int
	head bool
}

const endlessCap = 8 << 20

func (e *endlessReader) Read(p []byte) (int, error) {
	if e.sent >= endlessCap {
		return 0, io.EOF
	}
	n := 0
	if !e.head {
		n = copy(p, "hit\n")
		e.head = true
	}
	for n+2 <= len(p) {
		p[n], p[n+1] = 'x', '\n'
		n += 2
	}
	e.sent += n
	return n, nil
}

func TestGrepFilesModeStopsReadingAfterFirstMatch(t *testing.T) {
	r := &endlessReader{}
	scan := grepReader(r, "f.txt", mustRe(t, "hit"), grepScan{mode: grepModeFiles})
	if scan.matches != 1 {
		t.Fatalf("matches = %d, want 1", scan.matches)
	}
	// bufio.Scanner reads ahead in chunks; a few hundred KB is already
	// generous. Reading on to the cap means the early return is gone.
	if r.sent > 256<<10 {
		t.Fatalf("read %d bytes after the first match, want the scan to stop early", r.sent)
	}
}

func TestGrepOutputBudgetCutsOnLineBoundaryAndCounts(t *testing.T) {
	w, root := newTestWorkdir(t)
	long := strings.Repeat("y", 400)
	var b strings.Builder
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&b, "hit %s\n", long)
	}
	writeFixture(t, root, "f.txt", b.String())
	res := run(t, NewGrep(w), map[string]any{"pattern": "hit", "output_mode": "content", "max_results": 500})

	idx := strings.LastIndex(res.Output, "\n[... ")
	if idx < 0 || len(res.Output[:idx]) > grepMaxChars {
		t.Fatalf("no budget note or body too long (%d)", len(res.Output))
	}
	body := strings.Split(res.Output[:idx], "\n")
	for _, l := range body {
		if !strings.HasSuffix(l, long) {
			t.Fatalf("line cut mid-record: %.30q", l)
		}
	}
	hidden := 300 - len(body)
	wantNote := fmt.Sprintf("[... %d sonuç gösterilmedi", hidden)
	if !strings.Contains(res.Output[idx:], wantNote) {
		t.Fatalf("note = %q, want it to start with %q", res.Output[idx:], wantNote)
	}
}

func TestGrepNoMatchMessageUnchanged(t *testing.T) {
	w, _ := grepFixture(t)
	for _, mode := range []string{"files_with_matches", "content", "count"} {
		res := run(t, NewGrep(w), map[string]any{"pattern": "kesinlikle-yok", "output_mode": mode})
		if res.IsError || res.Output != "\"kesinlikle-yok\" ile eşleşme yok (3 dosya tarandı)" {
			t.Errorf("%s: %q", mode, res.Output)
		}
	}
}

func TestGrepSchemaDescribesModes(t *testing.T) {
	w, _ := newTestWorkdir(t)
	d := NewGrep(w).Schema().Description
	for _, want := range []string{"files_with_matches", "output_mode", "content", "count"} {
		if !strings.Contains(d, want) {
			t.Errorf("description %q lacks %q", d, want)
		}
	}
}

// Bash writes a large output to a file; the model pages it back with Read.
// The file is written by hand here (Spill is H2.3a), but goes through the
// registry exactly as a model call would.
func TestRegistryPagedReadReassemblesLargeFile(t *testing.T) {
	w, root := newTestWorkdir(t)
	reg := NewCoreRegistry(w)
	var want strings.Builder
	for i := 1; i <= 4500; i++ {
		fmt.Fprintf(&want, "çıktı satırı %d %s\n", i, strings.Repeat("·", i%40))
	}
	writeFixture(t, root, ".amadeus/spill/cmd-1.txt", want.String())

	var got strings.Builder
	offset, next := 1, 1
	for guard := 0; guard < 10; guard++ {
		input, _ := json.Marshal(map[string]any{"path": ".amadeus/spill/cmd-1.txt", "offset": offset})
		res := reg.Dispatch(context.Background(), Call{ID: "t", Name: "Read", Input: input})
		if res.IsError {
			t.Fatalf("Read: %s", res.Output)
		}
		body, trailer, _ := strings.Cut(res.Output, "\n[satır ")
		for _, line := range strings.Split(body, "\n") {
			num, text, _ := strings.Cut(line, "\t")
			if strings.TrimSpace(num) != fmt.Sprint(next) {
				t.Fatalf("line numbering broke at %d: %.30q", next, line)
			}
			got.WriteString(text + "\n")
			next++
		}
		var from, to, total int
		var tail string
		if _, err := fmt.Sscanf(trailer, "%d–%d / toplam %d; %s", &from, &to, &total, &tail); err != nil {
			t.Fatalf("trailer %q: %v", trailer, err)
		}
		if strings.HasPrefix(tail, "dosya") {
			break
		}
		offset = to + 1
	}
	if got.String() != want.String() {
		t.Fatal("reassembled file differs from the original")
	}
}

func mustRe(t *testing.T, p string) *regexp.Regexp {
	t.Helper()
	re, err := regexp.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	return re
}
