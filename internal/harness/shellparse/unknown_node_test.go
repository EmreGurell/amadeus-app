package shellparse

import (
	"strings"
	"testing"

	"mvdan.cc/sh/v3/syntax"
)

// fakeCommand and fakePart stand in for node types a newer parser release
// might add: they satisfy syntax.Command / syntax.WordPart through the
// embedded node, but no case in this package names them.
type fakeCommand struct{ *syntax.CallExpr }

type fakePart struct{ *syntax.Lit }

func parseTree(t *testing.T, src string) *syntax.File {
	t.Helper()
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash), syntax.KeepComments(true)).Parse(strings.NewReader(src), "")
	if err != nil {
		t.Fatalf("parse %q: %v", src, err)
	}
	return file
}

func fixed(file *syntax.File) func() (*syntax.File, error) {
	return func() (*syntax.File, error) { return file, nil }
}

// innerCall returns the call inside the first command substitution of the
// first statement's first argument.
func innerCall(t *testing.T, file *syntax.File) *syntax.Stmt {
	t.Helper()
	call := file.Stmts[0].Cmd.(*syntax.CallExpr)
	for _, arg := range call.Args {
		for _, p := range arg.Parts {
			if cs, ok := p.(*syntax.CmdSubst); ok && len(cs.Stmts) > 0 {
				return cs.Stmts[0]
			}
		}
	}
	t.Fatal("no command substitution")
	return nil
}

// TestUnknownNodeIsUnanalyzable pins the default branch: a node type without
// a case is unanalyzable, wherever it sits, and never silently skipped.
func TestUnknownNodeIsUnanalyzable(t *testing.T) {
	cases := []struct {
		name  string
		src   string
		patch func(*testing.T, *syntax.File)
	}{
		{"top-level command", "ls && rm -rf x", func(t *testing.T, f *syntax.File) {
			bin := f.Stmts[0].Cmd.(*syntax.BinaryCmd)
			bin.Y.Cmd = fakeCommand{bin.Y.Cmd.(*syntax.CallExpr)}
		}},
		{"command inside a substitution", "echo $(rm x)", func(t *testing.T, f *syntax.File) {
			st := innerCall(t, f)
			st.Cmd = fakeCommand{st.Cmd.(*syntax.CallExpr)}
		}},
		{"word part", "rm -rf x", func(t *testing.T, f *syntax.File) {
			arg := f.Stmts[0].Cmd.(*syntax.CallExpr).Args[1]
			arg.Parts[0] = fakePart{arg.Parts[0].(*syntax.Lit)}
		}},
	}
	for _, tc := range cases {
		file := parseTree(t, tc.src)
		tc.patch(t, file)
		s, err := analyze(tc.src, fixed(file))
		if got := reasonOf(err); got != ReasonUnsupported || s != nil {
			t.Errorf("%s: reason %q (err %v), script %v; want %q", tc.name, got, err, s != nil, ReasonUnsupported)
		}
	}
	// The unpatched trees analyze, so the failures above come from the
	// unknown node alone.
	for _, tc := range cases {
		if _, err := analyze(tc.src, fixed(parseTree(t, tc.src))); err != nil {
			t.Errorf("%s: unpatched tree: %v", tc.name, err)
		}
	}
}

// TestPanicIsUnanalyzable: a panic in the parser or in the walk comes back as
// ReasonPanic, never as a crash and never as a script.
func TestPanicIsUnanalyzable(t *testing.T) {
	s, err := analyze("ls", func() (*syntax.File, error) { panic("parser bug") })
	if got := reasonOf(err); got != ReasonPanic || s != nil {
		t.Errorf("parser panic: reason %q (err %v), script %v", got, err, s != nil)
	}

	file := parseTree(t, "ls; rm -rf x")
	file.Stmts[1] = nil // a malformed tree makes the walk itself panic
	s, err = analyze("ls; rm -rf x", fixed(file))
	if got := reasonOf(err); got != ReasonPanic || s != nil {
		t.Errorf("walk panic: reason %q (err %v), script %v", got, err, s != nil)
	}
}
