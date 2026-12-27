package shellparse

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func mustParse(t *testing.T, src string) *Script {
	t.Helper()
	s, err := Parse(src)
	if err != nil {
		t.Fatalf("Parse(%q): %v", src, err)
	}
	return s
}

func argv(c Command) []string {
	var out []string
	for _, w := range c.Words {
		if w.Literal() {
			out = append(out, w.Value)
		} else {
			out = append(out, "<"+w.Raw+">")
		}
	}
	return out
}

func frameKinds(s *Script, c Command) []FrameKind {
	var out []FrameKind
	for _, f := range c.Context {
		out = append(out, s.Frames[f].Kind)
	}
	return out
}

func TestChainSplitsIntoCommandsAndSegments(t *testing.T) {
	s := mustParse(t, "ls && rm -rf x")
	if len(s.Commands) != 2 {
		t.Fatalf("commands = %d, want 2", len(s.Commands))
	}
	if got := argv(s.Commands[0]); !reflect.DeepEqual(got, []string{"ls"}) {
		t.Errorf("argv[0] = %q", got)
	}
	if got := argv(s.Commands[1]); !reflect.DeepEqual(got, []string{"rm", "-rf", "x"}) {
		t.Errorf("argv[1] = %q", got)
	}
	want := []Segment{
		{Span: Span{0, 2}, Text: "ls", Sep: SepAnd, Command: 0, Frame: -1},
		{Span: Span{6, 14}, Text: "rm -rf x", Sep: SepNone, Command: 1, Frame: -1},
	}
	if !reflect.DeepEqual(s.Segments, want) {
		t.Fatalf("segments = %+v, want %+v", s.Segments, want)
	}
}

func TestSeparators(t *testing.T) {
	cases := map[string][]Separator{
		"a; b":       {SepSemicolon, SepNone},
		"a\nb":       {SepNewline, SepNone},
		"a || b":     {SepOr, SepNone},
		"a | b | c":  {SepPipe, SepPipe, SepNone},
		"a |& b":     {SepPipeAll, SepNone},
		"a & b":      {SepBackground, SepNone},
		"a;":         {SepSemicolon},
		"a &":        {SepBackground},
		"a | b && c": {SepPipe, SepAnd, SepNone},
	}
	for src, want := range cases {
		s := mustParse(t, src)
		var got []Separator
		for _, seg := range s.Segments {
			got = append(got, seg.Sep)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q: separators = %q, want %q", src, got, want)
		}
	}
}

func TestQuotedOperatorsDoNotSplit(t *testing.T) {
	for _, src := range []string{`echo "a && b"`, `echo 'x | y'`, `git commit -m "fix; cleanup"`, `echo $'a;b'`} {
		if s := mustParse(t, src); len(s.Segments) != 1 || len(s.Commands) != 1 {
			t.Errorf("%q: %d segments, %d commands, want 1 and 1", src, len(s.Segments), len(s.Commands))
		}
	}
}

func TestPipelineAndBackgroundAttributes(t *testing.T) {
	s := mustParse(t, "a | b && c &")
	if !s.Commands[0].Pipeline || !s.Commands[1].Pipeline || s.Commands[2].Pipeline {
		t.Errorf("pipeline flags = %v %v %v", s.Commands[0].Pipeline, s.Commands[1].Pipeline, s.Commands[2].Pipeline)
	}
	for i, c := range s.Commands {
		if !c.Background {
			t.Errorf("command %d not marked background", i)
		}
	}
	if s := mustParse(t, "a |& b"); !s.Commands[0].PipeAll {
		t.Error("|& not marked on the producer")
	}
	if s := mustParse(t, "! ls"); !s.Commands[0].Negated || !s.Segments[0].Negated {
		t.Error("! not marked")
	}
}

func TestContexts(t *testing.T) {
	cases := []struct {
		src     string
		command int
		argv    []string
		context []FrameKind
	}{
		{"(cd a && ls)", 1, []string{"ls"}, []FrameKind{FrameSubshell}},
		{"echo $(rm x)", 1, []string{"rm", "x"}, []FrameKind{FrameCmdSubst}},
		{"echo `rm x`", 1, []string{"rm", "x"}, []FrameKind{FrameBackquote}},
		{`echo "$(rm x)"`, 1, []string{"rm", "x"}, []FrameKind{FrameCmdSubst}},
		{"diff <(ls a) b", 1, []string{"ls", "a"}, []FrameKind{FrameProcSubst}},
		{"cat <<EOF\n$(rm x)\nEOF", 1, []string{"rm", "x"}, []FrameKind{FrameHeredocBody, FrameCmdSubst}},
		{"{ rm x; }", 0, []string{"rm", "x"}, []FrameKind{FrameGroup}},
		{"if true; then rm x; fi", 1, []string{"rm", "x"}, []FrameKind{FrameIf}},
		{"while true; do rm x; done", 1, []string{"rm", "x"}, []FrameKind{FrameWhile}},
		{"until false; do rm x; done", 1, []string{"rm", "x"}, []FrameKind{FrameUntil}},
		{"for f in a; do rm $f; done", 0, []string{"rm", "<$f>"}, []FrameKind{FrameFor}},
		{"for f in $(ls); do :; done", 0, []string{"ls"}, []FrameKind{FrameFor, FrameCmdSubst}},
		{"case x in a) rm x;; esac", 0, []string{"rm", "x"}, []FrameKind{FrameCase}},
		{"f() { rm x; }", 0, []string{"rm", "x"}, []FrameKind{FrameFunction, FrameGroup}},
		{"time rm x", 0, []string{"rm", "x"}, []FrameKind{FrameTime}},
		{"coproc rm x", 0, []string{"rm", "x"}, []FrameKind{FrameCoproc}},
		{"echo ${x:-$(rm y)}", 1, []string{"rm", "y"}, []FrameKind{FrameCmdSubst}},
		{"echo $(( $(rm y) + 1 ))", 1, []string{"rm", "y"}, []FrameKind{FrameCmdSubst}},
		{"[[ $(rm y) ]]", 1, []string{"rm", "y"}, []FrameKind{FrameCmdSubst}},
	}
	for _, tc := range cases {
		s := mustParse(t, tc.src)
		if tc.command >= len(s.Commands) {
			t.Errorf("%q: only %d commands", tc.src, len(s.Commands))
			continue
		}
		c := s.Commands[tc.command]
		if got := argv(c); !reflect.DeepEqual(got, tc.argv) {
			t.Errorf("%q: argv = %q, want %q", tc.src, got, tc.argv)
		}
		if got := frameKinds(s, c); !reflect.DeepEqual(got, tc.context) {
			t.Errorf("%q: context = %q, want %q", tc.src, got, tc.context)
		}
	}
}

func TestSubstitutionOwner(t *testing.T) {
	s := mustParse(t, "echo $(rm x)")
	f := s.Frames[s.Commands[1].Context[0]]
	if f.OwnerCommand != 0 || f.OwnerFrame != -1 {
		t.Fatalf("owner = %d/%d, want command 0", f.OwnerCommand, f.OwnerFrame)
	}
	// A substitution in a subshell's redirection runs in the enclosing shell.
	s = mustParse(t, `(ls) > "$(rm x)"`)
	rm := s.Commands[1]
	if got := frameKinds(s, rm); !reflect.DeepEqual(got, []FrameKind{FrameCmdSubst}) {
		t.Fatalf("context = %q, want only the substitution", got)
	}
	if owner := s.Frames[rm.Context[0]].OwnerFrame; owner < 0 || s.Frames[owner].Kind != FrameSubshell {
		t.Fatalf("owner frame = %d, want the subshell", owner)
	}
	if s.Frames[s.Segments[0].Frame].Redirects[0].Op != ">" {
		t.Fatal("subshell redirection not recorded")
	}
}

func TestWords(t *testing.T) {
	cases := []struct {
		src     string
		value   string
		dynamic Dynamic
	}{
		{"x", "x", 0},
		{"'a b'", "a b", 0},
		{`"a b"`, "a b", 0},
		{`a"b"'c'`, "abc", 0},
		{`a\ b`, "a b", 0},
		{`"a\"b\$c\d"`, `a"b$c\d`, 0},
		{"$x", "", DynParam},
		{"${x}", "", DynParam},
		{`"$x"`, "", DynParam},
		{"$(x)", "", DynCmdSubst},
		{"`x`", "", DynCmdSubst},
		{"$((1+2))", "", DynArith},
		{"*.go", "", DynGlob},
		{"a?", "", DynGlob},
		{"[ab]", "", DynGlob},
		{`\*`, "*", 0},
		{"'*'", "*", 0},
		{"{a,b}", "", DynBrace},
		{"{}", "{}", 0},
		{"~/x", "", DynTilde},
		{"a~", "a~", 0},
		{"$'a\\nb'", "", DynAnsiC},
		{`$"hi"`, "", DynLocale},
		{"@(a|b)", "", DynGlob},
		{"<(ls)", "", DynProcSubst},
	}
	for _, tc := range cases {
		s := mustParse(t, "cmd "+tc.src)
		w := s.Commands[0].Words[1]
		if w.Dynamic != tc.dynamic || (tc.dynamic == 0 && w.Value != tc.value) {
			t.Errorf("%s: value %q dynamic %b, want %q %b", tc.src, w.Value, w.Dynamic, tc.value, tc.dynamic)
		}
		if w.Raw != tc.src {
			t.Errorf("%s: raw = %q", tc.src, w.Raw)
		}
	}
}

func TestAssignments(t *testing.T) {
	s := mustParse(t, "FOO=bar BAR+=x cmd arg")
	c := s.Commands[0]
	if len(c.Assigns) != 2 || c.Assigns[0].Name != "FOO" || c.Assigns[0].Value.Value != "bar" || !c.Assigns[1].Append {
		t.Fatalf("assigns = %+v", c.Assigns)
	}
	if got := argv(c); !reflect.DeepEqual(got, []string{"cmd", "arg"}) {
		t.Fatalf("argv = %q", got)
	}
	s = mustParse(t, "export A=1 B")
	if c := s.Commands[0]; c.Kind != KindDecl || c.Words[0].Value != "export" || len(c.Assigns) != 2 || !c.Assigns[1].Naked {
		t.Fatalf("declare = %+v", c)
	}
	if c := mustParse(t, "a=(1 $(rm x))").Commands; len(c) != 2 || !c[0].Assigns[0].Array {
		t.Fatalf("array assignment = %+v", c)
	}
}

func TestRedirects(t *testing.T) {
	cases := []struct {
		src    string
		op, fd string
		target string
		writes bool
	}{
		{"cmd > f", ">", "", "f", true},
		{"cmd >> f", ">>", "", "f", true},
		{"cmd < f", "<", "", "f", false},
		{"cmd 2> f", ">", "2", "f", true},
		{"cmd 2>&1", ">&", "2", "1", false},
		{"cmd >&-", ">&", "", "-", false},
		{"cmd >&f", ">&", "", "f", true},
		{"cmd &> f", "&>", "", "f", true},
		{"cmd &>> f", "&>>", "", "f", true},
		{"cmd >| f", ">|", "", "f", true},
		{"cmd <> f", "<>", "", "f", true},
		{"cmd <<< hi", "<<<", "", "hi", false},
		{"cmd <&3", "<&", "", "3", false},
	}
	for _, tc := range cases {
		r := mustParse(t, tc.src).Commands[0].Redirects[0]
		if r.Op != tc.op || r.Fd != tc.fd || r.Target.Value != tc.target || r.Writes() != tc.writes {
			t.Errorf("%q: %+v writes=%v", tc.src, r, r.Writes())
		}
	}
	if c := mustParse(t, "> out.txt").Commands; len(c) != 1 || len(c[0].Words) != 0 || len(c[0].Redirects) != 1 {
		t.Errorf("a redirection-only statement = %+v", c)
	}
}

func TestHeredocs(t *testing.T) {
	s := mustParse(t, "cat <<EOF > out\nhi $(date)\nEOF\necho done")
	if len(s.Heredocs) != 1 || len(s.Commands) != 3 {
		t.Fatalf("heredocs %d, commands %d", len(s.Heredocs), len(s.Commands))
	}
	h := s.Heredocs[0]
	if !h.Expands || !h.Terminated || s.Source[h.Body.Start:h.Body.End] != "hi $(date)\n" {
		t.Fatalf("heredoc = %+v body %q", h, s.Source[h.Body.Start:h.Body.End])
	}
	if s.Segments[0].Text != "cat <<EOF > out" || s.Segments[1].Text != "echo done" {
		t.Fatalf("segments = %q / %q", s.Segments[0].Text, s.Segments[1].Text)
	}
	quoted := mustParse(t, "cat <<'EOF'\n$(rm x)\nEOF")
	if quoted.Heredocs[0].Expands || len(quoted.Commands) != 1 {
		t.Fatalf("a quoted heredoc expanded: %+v", quoted.Heredocs[0])
	}
	if open := mustParse(t, "cat <<EOF\nno end"); open.Heredocs[0].Terminated {
		t.Fatal("unterminated heredoc reported as terminated")
	}
}

func TestCommentsAndQuotes(t *testing.T) {
	s := mustParse(t, "ls # list; reboot\necho \"$(echo 'x')\"")
	if len(s.Comments) != 1 || s.Source[s.Comments[0].Start:s.Comments[0].End] != "# list; reboot" {
		t.Fatalf("comments = %+v", s.Comments)
	}
	if len(s.Quotes) != 2 || s.Quotes[0].InDouble || !s.Quotes[1].InDouble {
		t.Fatalf("quotes = %+v", s.Quotes)
	}
}

func reasonOf(err error) Reason {
	var u *UnanalyzableError
	if errors.As(err, &u) {
		return u.Reason
	}
	return ""
}

func TestUnanalyzable(t *testing.T) {
	cases := []struct {
		src  string
		want Reason
	}{
		{"echo 'open", ReasonSyntax},
		{"ls &&", ReasonSyntax},
		{"a | | b", ReasonSyntax},
		{"cmd &>| f", ReasonSyntax},
		{"echo a\x00b", ReasonNUL},
		{strings.Repeat("a", MaxInputBytes+1), ReasonInputTooLong},
		{strings.Repeat("( ", MaxNesting+1) + "ls" + strings.Repeat(" )", MaxNesting+1), ReasonTooDeep},
		{"echo " + strings.Repeat("$(", MaxNesting+1) + "ls" + strings.Repeat(")", MaxNesting+1), ReasonTooDeep},
		{strings.Repeat("a;", MaxCommands+1), ReasonTooManyCommands},
		{"cmd" + strings.Repeat(" a", MaxWords), ReasonTooManyWords},
		{"l\\\ns", ReasonSourceMismatch},
	}
	for _, tc := range cases {
		s, err := Parse(tc.src)
		if got := reasonOf(err); got != tc.want || s != nil {
			label := tc.src
			if len(label) > 40 {
				label = label[:40] + "…"
			}
			t.Errorf("%q: reason %q (err %v), want %q", label, got, err, tc.want)
		}
	}
	deepest := "echo " + strings.Repeat("$(", MaxNesting) + "ls" + strings.Repeat(")", MaxNesting)
	if _, err := Parse(deepest); err != nil {
		t.Fatalf("nesting at the budget: %v", err)
	}
}

// TestHugeNestingFailsFast: the parser recurses before the nesting budget is
// checked; the input budget is what keeps that bounded.
func TestHugeNestingFailsFast(t *testing.T) {
	n := MaxInputBytes / 3
	src := strings.Repeat("$(", n) + strings.Repeat(")", n)
	start := time.Now()
	if _, err := Parse(src); err == nil {
		t.Fatal("deeply nested input was analyzed")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("took %v", elapsed)
	}
}

func TestEmptyInput(t *testing.T) {
	for _, src := range []string{"", "  ", "\n\n", "# only a comment"} {
		s := mustParse(t, src)
		if len(s.Commands) != 0 || len(s.Segments) != 0 {
			t.Errorf("%q: %d commands, %d segments", src, len(s.Commands), len(s.Segments))
		}
	}
}

func TestFrameKindHelpers(t *testing.T) {
	for kind, want := range map[FrameKind][2]bool{
		FrameSubshell:    {true, true},
		FrameCmdSubst:    {true, false},
		FrameHeredocBody: {false, false},
		FrameGroup:       {false, true},
		FrameIf:          {false, true},
	} {
		if kind.RunsInNewShell() != want[0] || kind.IsStatement() != want[1] {
			t.Errorf("%s: RunsInNewShell %v IsStatement %v", kind, kind.RunsInNewShell(), kind.IsStatement())
		}
	}
}
