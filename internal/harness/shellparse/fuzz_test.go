package shellparse

import (
	"errors"
	"testing"
)

// FuzzParse checks that Parse never panics, that every failure is an
// *UnanalyzableError, and that every span and index it returns is valid.
// Persistent seeds live in testdata/fuzz/FuzzParse.
func FuzzParse(f *testing.F) {
	for _, seed := range []string{
		"ls && rm -rf x", "echo $(rm x) `ls` <(cat)", "cat <<EOF\n$(date)\nEOF", "(cd a; ls) > out 2>&1",
		"if a; then b; elif c; then d; else e; fi", "for i in $(seq 3); do echo $i; done &", "f() { ls; }; f",
		"echo ${x:-$(rm y)} $((1+$(z)))", "a=(1 2) b[1]=x cmd", "echo 'a' \"b $c\" $'d' $\"e\"", "! a |& b || c",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, src string) {
		s, err := Parse(src)
		if err != nil {
			var u *UnanalyzableError
			if !errors.As(err, &u) || s != nil {
				t.Fatalf("error %T %v with script %v", err, err, s != nil)
			}
			return
		}
		checkScript(t, s)
	})
}

func checkScript(t *testing.T, s *Script) {
	t.Helper()
	n := len(s.Source)
	validSpan := func(what string, sp Span) {
		if sp.Start < 0 || sp.End < sp.Start || sp.End > n {
			t.Fatalf("%s span %+v outside 0..%d", what, sp, n)
		}
	}
	validFrame := func(what string, i int, allowNone bool) {
		if (i == -1 && allowNone) || (i >= 0 && i < len(s.Frames)) {
			return
		}
		t.Fatalf("%s frame index %d of %d", what, i, len(s.Frames))
	}
	var checkWord func(Word)
	checkParts := func(parts []Part) {
		for _, p := range parts {
			validSpan("part", p.Span)
			validFrame("part", p.Frame, true)
		}
	}
	checkWord = func(w Word) {
		validSpan("word", w.Span)
		if w.Raw != s.Source[w.Span.Start:w.Span.End] {
			t.Fatalf("word raw %q differs from source", w.Raw)
		}
		checkParts(w.Parts)
	}
	checkRedirects := func(rs []Redirect) {
		for _, r := range rs {
			validSpan("redirect", r.Span)
			checkWord(r.Target)
			if r.Heredoc < -1 || r.Heredoc >= len(s.Heredocs) {
				t.Fatalf("heredoc index %d", r.Heredoc)
			}
		}
	}
	for _, c := range s.Commands {
		validSpan("command", c.Span)
		for _, f := range c.Context {
			validFrame("context", f, false)
		}
		for _, w := range c.Words {
			checkWord(w)
		}
		for _, a := range c.Assigns {
			validSpan("assign", a.Span)
			if a.Value != nil {
				checkWord(*a.Value)
			}
		}
		checkRedirects(c.Redirects)
	}
	for i, f := range s.Frames {
		validSpan("frame", f.Span)
		if f.Parent >= i {
			t.Fatalf("frame %d has parent %d", i, f.Parent)
		}
		validFrame("parent", f.Parent, true)
		validFrame("owner frame", f.OwnerFrame, true)
		if f.OwnerCommand < -1 || f.OwnerCommand >= len(s.Commands) {
			t.Fatalf("owner command %d", f.OwnerCommand)
		}
		checkRedirects(f.Redirects)
	}
	for _, seg := range s.Segments {
		validSpan("segment", seg.Span)
		if seg.Text != s.Source[seg.Span.Start:seg.Span.End] {
			t.Fatalf("segment text %q differs from source", seg.Text)
		}
		if seg.Command < -1 || seg.Command >= len(s.Commands) {
			t.Fatalf("segment command %d", seg.Command)
		}
		validFrame("segment", seg.Frame, true)
	}
	for _, sp := range s.Comments {
		validSpan("comment", sp)
	}
	for _, q := range s.Quotes {
		validSpan("quote", q.Span)
	}
	for _, h := range s.Heredocs {
		validSpan("heredoc body", h.Body)
		validFrame("heredoc", h.Frame, true)
		checkParts(h.Parts)
	}
}
