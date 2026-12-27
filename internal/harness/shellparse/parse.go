package shellparse

import (
	"fmt"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// abort carries an unanalyzable verdict out of the recursive walk.
type abort struct{ err *UnanalyzableError }

func fail(reason Reason, format string, args ...any) {
	panic(abort{&UnanalyzableError{Reason: reason, Detail: fmt.Sprintf(format, args...)}})
}

// Parse analyzes src. It never executes, expands or reads anything, and it
// does not panic: every failure, including a panic inside the parser, comes
// back as *UnanalyzableError.
func Parse(src string) (script *Script, err error) {
	if len(src) > MaxInputBytes {
		return nil, &UnanalyzableError{Reason: ReasonInputTooLong, Detail: fmt.Sprintf("%d bytes > %d", len(src), MaxInputBytes)}
	}
	if strings.IndexByte(src, 0) >= 0 {
		return nil, &UnanalyzableError{Reason: ReasonNUL}
	}
	return analyze(src, func() (*syntax.File, error) {
		parser := syntax.NewParser(syntax.Variant(syntax.LangBash), syntax.KeepComments(true))
		return parser.Parse(strings.NewReader(src), "")
	})
}

// analyze runs parse and reduces its tree. Every panic - in the parser or in
// the walk - is recovered here. parse is a parameter so tests can hand in a
// tree with a node type this package has no case for.
func analyze(src string, parse func() (*syntax.File, error)) (script *Script, err error) {
	defer func() {
		if r := recover(); r != nil {
			script = nil
			if a, ok := r.(abort); ok {
				err = a.err
				return
			}
			err = &UnanalyzableError{Reason: ReasonPanic, Detail: fmt.Sprint(r)}
		}
	}()
	file, perr := parse()
	if perr != nil {
		return nil, &UnanalyzableError{Reason: ReasonSyntax, Detail: perr.Error()}
	}
	w := &walker{
		src:       src,
		s:         &Script{Source: src},
		stmtCmd:   map[*syntax.Stmt]int{},
		stmtFrame: map[*syntax.Stmt]int{},
	}
	w.inventory(file)
	w.list(file.Stmts, stmtAttrs{})
	w.topLevel(file.Stmts)
	return w.s, nil
}

type walker struct {
	src       string
	s         *Script
	stack     []int // enclosing frames, outermost first
	nesting   int
	words     int
	stmtCmd   map[*syntax.Stmt]int
	stmtFrame map[*syntax.Stmt]int
}

type stmtAttrs struct {
	pipeline, pipeAll, background, negated bool
}

// ---- positions ----

func (w *walker) off(p syntax.Pos) int {
	if !p.IsValid() {
		fail(ReasonSourceMismatch, "invalid position")
	}
	o := int(p.Offset())
	if o > len(w.src) {
		fail(ReasonSourceMismatch, "position %d past the end", o)
	}
	return o
}

func (w *walker) span(from, to syntax.Pos) Span {
	s := Span{Start: w.off(from), End: w.off(to)}
	if s.End < s.Start {
		fail(ReasonSourceMismatch, "inverted span %d-%d", s.Start, s.End)
	}
	return s
}

func (w *walker) text(s Span) string { return w.src[s.Start:s.End] }

// ---- inventory: every node type, comments, quotes, text integrity ----

// inventory walks the whole tree once. Any node type without a case here is
// unsupported - this is the default branch that keeps a node type added by a
// newer parser release from passing unseen. It also records comments and
// quoted parts, and checks that literal text matches the source bytes.
func (w *walker) inventory(file *syntax.File) {
	var stack []syntax.Node
	heredocBodies := map[*syntax.Word]bool{}
	// How many here-document body words and double-quoted strings enclose
	// the node being visited. Counted on the way in and out rather than
	// looked up by scanning the stack, which can be thousands of nodes deep
	// (`$((1+1+...))`) and was scanned once per literal.
	bodies, doubles := 0, 0
	track := func(n syntax.Node, delta int) {
		switch n := n.(type) {
		case *syntax.Word:
			if heredocBodies[n] {
				bodies += delta
			}
		case *syntax.DblQuoted:
			doubles += delta
		}
	}
	inHeredocBody := func() bool { return bodies > 0 }
	inDouble := func() bool { return doubles > 0 }
	syntax.Walk(file, func(n syntax.Node) bool {
		if n == nil {
			track(stack[len(stack)-1], -1)
			stack = stack[:len(stack)-1]
			return true
		}
		switch n := n.(type) {
		case *syntax.File, *syntax.Assign, *syntax.CallExpr, *syntax.Subshell,
			*syntax.Block, *syntax.IfClause, *syntax.WhileClause, *syntax.ForClause,
			*syntax.WordIter, *syntax.CStyleLoop, *syntax.BinaryCmd, *syntax.FuncDecl,
			*syntax.Word, *syntax.BraceExp, *syntax.CmdSubst, *syntax.ParamExp,
			*syntax.ArithmExp, *syntax.ArithmCmd, *syntax.BinaryArithm, *syntax.BinaryTest,
			*syntax.UnaryArithm, *syntax.UnaryTest, *syntax.ParenArithm, *syntax.ParenTest,
			*syntax.CaseClause, *syntax.CaseItem, *syntax.TestClause, *syntax.DeclClause,
			*syntax.ArrayExpr, *syntax.ArrayElem, *syntax.ExtGlob, *syntax.ProcSubst,
			*syntax.TimeClause, *syntax.CoprocClause, *syntax.LetClause:
		case *syntax.Stmt:
			if n.Coprocess || n.Disown {
				fail(ReasonUnsupported, "non-bash statement terminator")
			}
		case *syntax.Redirect:
			if n.Hdoc != nil {
				heredocBodies[n.Hdoc] = true
			}
		case *syntax.Comment:
			w.s.Comments = append(w.s.Comments, w.span(n.Pos(), n.End()))
		case *syntax.Lit:
			// Heredoc bodies are exempt: the parser's last body literal runs
			// over the delimiter line and <<- strips tabs, so their text is
			// legitimately not a copy of the source.
			if !inHeredocBody() {
				w.checkText(n.Pos(), n.Value)
			}
		case *syntax.SglQuoted:
			kind, open := PartSingleQuoted, 1
			if n.Dollar {
				kind, open = PartAnsiCQuoted, 2
			}
			sp := w.span(n.Pos(), n.End())
			if sp.End-sp.Start < open+1 || w.src[sp.Start+open:sp.End-1] != n.Value {
				fail(ReasonSourceMismatch, "single-quoted text differs from the source")
			}
			w.s.Quotes = append(w.s.Quotes, Quote{Span: sp, Kind: kind, InDouble: inDouble()})
		case *syntax.DblQuoted:
			kind := PartDoubleQuoted
			if n.Dollar {
				kind = PartLocaleQuoted
			}
			w.s.Quotes = append(w.s.Quotes, Quote{Span: w.span(n.Pos(), n.End()), Kind: kind, InDouble: inDouble()})
		default:
			fail(ReasonUnsupported, "node %T", n)
		}
		stack = append(stack, n)
		track(n, +1)
		return true
	})
}

// checkText requires the source at pos to start with value: the parser drops
// some bytes (line continuations inside a word, for one), and a value that is
// not what the shell will read must not be judged.
func (w *walker) checkText(pos syntax.Pos, value string) {
	o := w.off(pos)
	if !strings.HasPrefix(w.src[o:], value) {
		fail(ReasonSourceMismatch, "literal text differs from the source at %d", o)
	}
}

// ---- frames ----

func (w *walker) pushFrame(f Frame) int {
	if f.Kind != FrameHeredocBody {
		w.nesting++
		if w.nesting > MaxNesting {
			fail(ReasonTooDeep, "more than %d nested constructs", MaxNesting)
		}
	}
	f.Parent = -1
	if len(w.stack) > 0 {
		f.Parent = w.stack[len(w.stack)-1]
	}
	idx := len(w.s.Frames)
	w.s.Frames = append(w.s.Frames, f)
	w.stack = append(w.stack, idx)
	return idx
}

func (w *walker) popFrame() {
	idx := w.stack[len(w.stack)-1]
	w.stack = w.stack[:len(w.stack)-1]
	if w.s.Frames[idx].Kind != FrameHeredocBody {
		w.nesting--
	}
}

func (w *walker) context() []int {
	if len(w.stack) == 0 {
		return nil
	}
	return append([]int(nil), w.stack...)
}

// ---- statements ----

func (w *walker) list(stmts []*syntax.Stmt, inherited stmtAttrs) {
	for _, st := range stmts {
		w.stmt(st, inherited)
	}
}

func (w *walker) stmt(st *syntax.Stmt, inherited stmtAttrs) {
	attrs := stmtAttrs{
		pipeline:   inherited.pipeline,
		pipeAll:    inherited.pipeAll,
		background: inherited.background || st.Background,
		negated:    inherited.negated || st.Negated,
	}
	if bin, ok := st.Cmd.(*syntax.BinaryCmd); ok {
		if len(st.Redirs) > 0 {
			fail(ReasonUnsupported, "redirection on a command list")
		}
		left, right := attrs, attrs
		left.pipeline, left.pipeAll, right.pipeline, right.pipeAll = false, false, false, false
		switch bin.Op {
		case syntax.AndStmt, syntax.OrStmt:
		case syntax.Pipe:
			left.pipeline, right.pipeline = true, true
		case syntax.PipeAll:
			left.pipeline, left.pipeAll, right.pipeline = true, true, true
		default:
			fail(ReasonUnsupported, "binary operator %s", bin.Op)
		}
		w.stmt(bin.X, left)
		w.stmt(bin.Y, right)
		return
	}

	switch st.Cmd.(type) {
	case nil, *syntax.CallExpr, *syntax.DeclClause, *syntax.LetClause, *syntax.TestClause, *syntax.ArithmCmd:
		w.command(st, attrs)
		return
	}

	frame := Frame{OwnerCommand: -1, OwnerFrame: -1,
		Pipeline: attrs.pipeline, PipeAll: attrs.pipeAll, Background: attrs.background, Negated: attrs.negated}
	frame.Span = w.span(st.Cmd.Pos(), st.Cmd.End())
	switch c := st.Cmd.(type) {
	case *syntax.Subshell:
		frame.Kind = FrameSubshell
		idx := w.pushFrame(frame)
		w.list(c.Stmts, stmtAttrs{})
		w.popFrame()
		w.finishStatementFrame(st, idx)
	case *syntax.Block:
		frame.Kind = FrameGroup
		idx := w.pushFrame(frame)
		w.list(c.Stmts, stmtAttrs{})
		w.popFrame()
		w.finishStatementFrame(st, idx)
	case *syntax.IfClause:
		frame.Kind = FrameIf
		idx := w.pushFrame(frame)
		for clause := c; clause != nil; clause = clause.Else {
			w.list(clause.Cond, stmtAttrs{})
			w.list(clause.Then, stmtAttrs{})
		}
		w.popFrame()
		w.finishStatementFrame(st, idx)
	case *syntax.WhileClause:
		if c.Braces || c.Short {
			fail(ReasonUnsupported, "non-bash loop form")
		}
		frame.Kind = FrameWhile
		if c.Until {
			frame.Kind = FrameUntil
		}
		idx := w.pushFrame(frame)
		w.list(c.Cond, stmtAttrs{})
		w.list(c.Do, stmtAttrs{})
		w.popFrame()
		w.finishStatementFrame(st, idx)
	case *syntax.ForClause:
		if c.Foreach || c.Braces || c.Short {
			fail(ReasonUnsupported, "non-bash loop form")
		}
		frame.Kind = FrameFor
		if c.Select {
			frame.Kind = FrameSelect
		}
		idx := w.pushFrame(frame)
		switch loop := c.Loop.(type) {
		case *syntax.WordIter:
			if len(loop.Names) > 0 {
				fail(ReasonUnsupported, "multiple loop names")
			}
			for _, item := range loop.Items {
				w.word(item, -1, idx, false)
			}
		case *syntax.CStyleLoop:
			w.nested(loop, -1, idx)
		default:
			fail(ReasonUnsupported, "loop %T", c.Loop)
		}
		w.list(c.Do, stmtAttrs{})
		w.popFrame()
		w.finishStatementFrame(st, idx)
	case *syntax.CaseClause:
		if c.Braces {
			fail(ReasonUnsupported, "non-bash case form")
		}
		frame.Kind = FrameCase
		idx := w.pushFrame(frame)
		w.word(c.Word, -1, idx, false)
		for _, item := range c.Items {
			for _, pattern := range item.Patterns {
				w.word(pattern, -1, idx, false)
			}
			w.list(item.Stmts, stmtAttrs{})
		}
		w.popFrame()
		w.finishStatementFrame(st, idx)
	case *syntax.FuncDecl:
		if len(c.Names) > 0 || len(c.Args) > 0 || c.Body == nil {
			fail(ReasonUnsupported, "non-bash function form")
		}
		frame.Kind = FrameFunction
		idx := w.pushFrame(frame)
		w.stmt(c.Body, stmtAttrs{})
		w.popFrame()
		w.finishStatementFrame(st, idx)
	case *syntax.TimeClause:
		frame.Kind = FrameTime
		idx := w.pushFrame(frame)
		if c.Stmt != nil {
			w.stmt(c.Stmt, stmtAttrs{})
		}
		w.popFrame()
		w.finishStatementFrame(st, idx)
	case *syntax.CoprocClause:
		frame.Kind = FrameCoproc
		idx := w.pushFrame(frame)
		if c.Name != nil {
			w.word(c.Name, -1, idx, false)
		}
		w.stmt(c.Stmt, stmtAttrs{})
		w.popFrame()
		w.finishStatementFrame(st, idx)
	default:
		fail(ReasonUnsupported, "command %T", st.Cmd)
	}
}

// finishStatementFrame records the statement's redirections. They are walked
// after the frame is popped: a substitution in `( ... ) > "$(x)"` runs in the
// enclosing shell, not inside the subshell.
func (w *walker) finishStatementFrame(st *syntax.Stmt, idx int) {
	w.stmtFrame[st] = idx
	redirs := make([]Redirect, 0, len(st.Redirs))
	for _, r := range st.Redirs {
		redirs = append(redirs, w.redirect(r, -1, idx))
	}
	if len(redirs) > 0 {
		w.s.Frames[idx].Redirects = redirs
		sp := w.s.Frames[idx].Span
		for _, r := range redirs {
			sp.Start = min(sp.Start, r.Span.Start)
			sp.End = max(sp.End, r.Span.End)
		}
		w.s.Frames[idx].Span = sp
	}
}

func (w *walker) command(st *syntax.Stmt, attrs stmtAttrs) {
	if len(w.s.Commands) >= MaxCommands {
		fail(ReasonTooManyCommands, "more than %d commands", MaxCommands)
	}
	idx := len(w.s.Commands)
	w.stmtCmd[st] = idx
	w.s.Commands = append(w.s.Commands, Command{
		Context:  w.context(),
		Pipeline: attrs.pipeline, PipeAll: attrs.pipeAll, Background: attrs.background, Negated: attrs.negated,
	})

	var (
		kind    CommandKind
		assigns []Assign
		words   []Word
		sp      Span
		hasSpan bool
	)
	if st.Cmd != nil {
		sp, hasSpan = w.span(st.Cmd.Pos(), st.Cmd.End()), true
	}
	switch c := st.Cmd.(type) {
	case nil:
		kind = KindSimple
	case *syntax.CallExpr:
		kind = KindSimple
		for _, a := range c.Assigns {
			assigns = append(assigns, w.assign(a, idx))
		}
		for _, arg := range c.Args {
			words = append(words, w.word(arg, idx, -1, false))
		}
	case *syntax.DeclClause:
		kind = KindDecl
		for _, a := range c.Assigns {
			assigns = append(assigns, w.assign(a, idx))
		}
		words = append(words, w.litWord(c.Variant))
		for _, a := range c.Args {
			assigns = append(assigns, w.assign(a, idx))
		}
	case *syntax.LetClause:
		kind = KindLet
		let := w.span(c.Let, c.Let)
		let.End = let.Start + len("let")
		if let.End > len(w.src) || w.text(let) != "let" {
			fail(ReasonSourceMismatch, "let keyword")
		}
		words = append(words, Word{Span: let, Raw: "let", Value: "let", Parts: []Part{{Kind: PartLit, Span: let, Value: "let", Frame: -1}}})
		for _, expr := range c.Exprs {
			esp := w.span(expr.Pos(), expr.End())
			words = append(words, Word{Span: esp, Raw: w.text(esp), Dynamic: DynArith})
			w.nested(expr, idx, -1)
		}
	case *syntax.TestClause:
		kind = KindTest
		w.nested(c.X, idx, -1)
	case *syntax.ArithmCmd:
		kind = KindArith
		w.nested(c.X, idx, -1)
	}

	redirs := make([]Redirect, 0, len(st.Redirs))
	for _, r := range st.Redirs {
		red := w.redirect(r, idx, -1)
		redirs = append(redirs, red)
		if !hasSpan {
			sp, hasSpan = red.Span, true
		}
		sp.Start = min(sp.Start, red.Span.Start)
		sp.End = max(sp.End, red.Span.End)
	}
	if !hasSpan {
		fail(ReasonUnsupported, "empty statement")
	}
	cmd := &w.s.Commands[idx]
	cmd.Kind, cmd.Span, cmd.Assigns, cmd.Words = kind, sp, assigns, words
	if len(redirs) > 0 {
		cmd.Redirects = redirs
	}
}

func (w *walker) assign(a *syntax.Assign, ownerCmd int) Assign {
	w.countWord()
	out := Assign{Span: w.span(a.Pos(), a.End()), Append: a.Append, Naked: a.Naked, Indexed: a.Index != nil, Array: a.Array != nil}
	if a.Name != nil {
		out.Name = a.Name.Value
	}
	if a.Index != nil {
		w.nested(a.Index, ownerCmd, -1)
	}
	if a.Value != nil {
		v := w.word(a.Value, ownerCmd, -1, true)
		out.Value = &v
	}
	if a.Array != nil {
		for _, el := range a.Array.Elems {
			if el.Index != nil {
				w.nested(el.Index, ownerCmd, -1)
			}
			if el.Value != nil {
				w.word(el.Value, ownerCmd, -1, true)
			}
		}
	}
	return out
}

func (w *walker) redirect(r *syntax.Redirect, ownerCmd, ownerFrame int) Redirect {
	if r.Word == nil {
		fail(ReasonUnsupported, "redirection without a word")
	}
	out := Redirect{Op: r.Op.String(), Heredoc: -1}
	if r.N != nil {
		out.Fd = r.N.Value
	}
	out.Target = w.word(r.Word, ownerCmd, ownerFrame, false)
	// For a here-document, Redirect.End covers the body; the redirection
	// itself ends with its delimiter word.
	out.Span = w.span(r.Pos(), r.Word.End())
	switch r.Op {
	case syntax.Hdoc, syntax.DashHdoc:
		h := Heredoc{StripTabs: r.Op == syntax.DashHdoc, Terminated: r.ClosePos.IsValid(), Frame: -1}
		h.Expands = !quotedDelimiter(r.Word)
		if r.Hdoc != nil {
			h.Body = w.span(r.Hdoc.Pos(), r.Hdoc.End())
		} else {
			h.Body = Span{Start: out.Span.End, End: out.Span.End}
		}
		if h.Terminated {
			if end := w.off(r.ClosePos); end >= h.Body.Start && end < h.Body.End {
				h.Body.End = end
			}
		}
		if h.Expands && r.Hdoc != nil {
			h.Frame = w.pushFrame(Frame{Kind: FrameHeredocBody, Span: h.Body, OwnerCommand: ownerCmd, OwnerFrame: ownerFrame})
			for _, p := range r.Hdoc.Parts {
				part, _ := w.part(p, ownerCmd, ownerFrame, true)
				h.Parts = append(h.Parts, part)
			}
			w.popFrame()
		}
		out.Heredoc = len(w.s.Heredocs)
		w.s.Heredocs = append(w.s.Heredocs, h)
	case syntax.RdrOut, syntax.AppOut, syntax.RdrIn, syntax.RdrInOut, syntax.DplIn, syntax.DplOut,
		syntax.RdrClob, syntax.WordHdoc, syntax.RdrAll, syntax.AppAll:
	default:
		// Includes the zsh-only clobber forms (>>|, &>|, &>>|).
		fail(ReasonUnsupported, "redirection %s", r.Op)
	}
	return out
}

// quotedDelimiter reports whether a here-document delimiter is quoted (or
// escaped), which turns off expansion in its body.
func quotedDelimiter(word *syntax.Word) bool {
	for _, p := range word.Parts {
		switch p := p.(type) {
		case *syntax.SglQuoted, *syntax.DblQuoted:
			return true
		case *syntax.Lit:
			if strings.ContainsRune(p.Value, '\\') {
				return true
			}
		}
	}
	return false
}

// ---- words ----

func (w *walker) countWord() {
	w.words++
	if w.words > MaxWords {
		fail(ReasonTooManyWords, "more than %d words", MaxWords)
	}
}

func (w *walker) litWord(l *syntax.Lit) Word {
	w.countWord()
	sp := w.span(l.Pos(), l.End())
	return Word{Span: sp, Raw: w.text(sp), Value: l.Value, Parts: []Part{{Kind: PartLit, Span: sp, Value: l.Value, Frame: -1}}}
}

func (w *walker) word(wd *syntax.Word, ownerCmd, ownerFrame int, assignment bool) Word {
	w.countWord()
	if len(wd.Parts) == 0 {
		fail(ReasonUnsupported, "empty word")
	}
	sp := w.span(wd.Pos(), wd.End())
	out := Word{Span: sp, Raw: w.text(sp)}
	var value strings.Builder
	braceOpen, braceList := false, false
	for i, p := range wd.Parts {
		part, dyn := w.part(p, ownerCmd, ownerFrame, false)
		out.Parts = append(out.Parts, part)
		out.Dynamic |= dyn
		switch part.Kind {
		case PartLit:
			lit := part.Value
			if hasUnescaped(lit, "*?[") {
				out.Dynamic |= DynGlob
			}
			if hasUnescaped(lit, "{") {
				braceOpen = true
			}
			if hasUnescaped(lit, ",") || strings.Contains(lit, "..") {
				braceList = true
			}
			if (i == 0 && strings.HasPrefix(lit, "~")) || (assignment && strings.Contains(lit, ":~")) {
				out.Dynamic |= DynTilde
			}
			value.WriteString(unescapeUnquoted(lit))
		case PartSingleQuoted:
			value.WriteString(part.Value)
		case PartDoubleQuoted:
			for _, inner := range part.Parts {
				if inner.Kind == PartLit {
					value.WriteString(unescapeDouble(inner.Value))
				}
			}
		}
	}
	if braceOpen && braceList {
		out.Dynamic |= DynBrace
	}
	if out.Dynamic == 0 {
		out.Value = value.String()
	}
	return out
}

// part converts one word part. inHeredoc marks parts of an expanding
// here-document body, where quotes are plain text.
func (w *walker) part(p syntax.WordPart, ownerCmd, ownerFrame int, inHeredoc bool) (Part, Dynamic) {
	sp := w.span(p.Pos(), p.End())
	out := Part{Span: sp, Frame: -1}
	switch p := p.(type) {
	case *syntax.Lit:
		out.Kind, out.Value = PartLit, p.Value
		return out, 0
	case *syntax.SglQuoted:
		if p.Dollar {
			out.Kind, out.Value = PartAnsiCQuoted, p.Value
			return out, DynAnsiC
		}
		out.Kind, out.Value = PartSingleQuoted, p.Value
		return out, 0
	case *syntax.DblQuoted:
		var dyn Dynamic
		out.Kind = PartDoubleQuoted
		if p.Dollar {
			out.Kind = PartLocaleQuoted
			dyn |= DynLocale
		}
		for _, inner := range p.Parts {
			part, d := w.part(inner, ownerCmd, ownerFrame, inHeredoc)
			out.Parts = append(out.Parts, part)
			dyn |= d
		}
		return out, dyn
	case *syntax.ParamExp:
		out.Kind = PartParam
		w.nested(p, ownerCmd, ownerFrame)
		return out, DynParam
	case *syntax.CmdSubst:
		if p.TempFile || p.ReplyVar {
			fail(ReasonUnsupported, "non-bash command substitution")
		}
		out.Kind = PartCmdSubst
		kind := FrameCmdSubst
		if p.Backquotes {
			out.Kind, kind = PartBackquote, FrameBackquote
		}
		out.Frame = w.pushFrame(Frame{Kind: kind, Span: sp, OwnerCommand: ownerCmd, OwnerFrame: ownerFrame, Empty: len(p.Stmts) == 0})
		w.list(p.Stmts, stmtAttrs{})
		w.popFrame()
		return out, DynCmdSubst
	case *syntax.ArithmExp:
		if p.Bracket || p.Unsigned {
			fail(ReasonUnsupported, "non-bash arithmetic form")
		}
		out.Kind = PartArith
		w.nested(p.X, ownerCmd, ownerFrame)
		return out, DynArith
	case *syntax.ProcSubst:
		out.Kind = PartProcSubst
		out.Frame = w.pushFrame(Frame{Kind: FrameProcSubst, Span: sp, OwnerCommand: ownerCmd, OwnerFrame: ownerFrame, Empty: len(p.Stmts) == 0})
		w.list(p.Stmts, stmtAttrs{})
		w.popFrame()
		return out, DynProcSubst
	case *syntax.ExtGlob:
		out.Kind = PartExtGlob
		return out, DynGlob
	case *syntax.BraceExp:
		out.Kind = PartBraceExp
		w.nested(p, ownerCmd, ownerFrame)
		return out, DynBrace
	}
	fail(ReasonUnsupported, "word part %T", p)
	return out, 0
}

// nested walks an expression (parameter expansion, arithmetic, test, loop
// header, array) for the substitutions inside it, which run as commands.
func (w *walker) nested(n syntax.Node, ownerCmd, ownerFrame int) {
	syntax.Walk(n, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.CmdSubst:
			w.part(n, ownerCmd, ownerFrame, false)
			return false
		case *syntax.ProcSubst:
			w.part(n, ownerCmd, ownerFrame, false)
			return false
		case *syntax.Word:
			w.countWord()
		}
		return true
	})
}

// hasUnescaped reports whether s (unquoted shell text) contains one of chars
// outside a backslash escape.
func hasUnescaped(s, chars string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if strings.IndexByte(chars, s[i]) >= 0 {
			return true
		}
	}
	return false
}

// unescapeUnquoted applies quote removal to unquoted text: a backslash keeps
// the next character literally; backslash-newline disappears.
func unescapeUnquoted(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			if s[i] == '\n' {
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// unescapeDouble applies quote removal inside double quotes, where a
// backslash only escapes $ ` " \ and newline.
func unescapeDouble(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("$`\"\\\n", s[i+1]) >= 0 {
			i++
			if s[i] == '\n' {
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// ---- top-level segments ----

func (w *walker) topLevel(stmts []*syntax.Stmt) {
	for i, st := range stmts {
		sep := SepNone
		switch {
		case st.Background:
			sep = SepBackground
		case st.Semicolon.IsValid():
			sep = SepSemicolon
		case i+1 < len(stmts):
			sep = SepNewline
		}
		w.flatten(st, sep)
	}
}

func (w *walker) flatten(st *syntax.Stmt, sep Separator) {
	if bin, ok := st.Cmd.(*syntax.BinaryCmd); ok && !st.Negated {
		var mid Separator
		switch bin.Op {
		case syntax.AndStmt:
			mid = SepAnd
		case syntax.OrStmt:
			mid = SepOr
		case syntax.Pipe:
			mid = SepPipe
		case syntax.PipeAll:
			mid = SepPipeAll
		}
		w.flatten(bin.X, mid)
		w.flatten(bin.Y, sep)
		return
	}
	seg := Segment{Span: w.stmtSpan(st), Sep: sep, Command: -1, Frame: -1, Negated: st.Negated}
	if idx, ok := w.stmtCmd[st]; ok {
		seg.Command = idx
	}
	if idx, ok := w.stmtFrame[st]; ok {
		seg.Frame = idx
	}
	seg.Text = w.text(seg.Span)
	w.s.Segments = append(w.s.Segments, seg)
}

// stmtSpan is the statement without its trailing separator and without
// here-document bodies.
func (w *walker) stmtSpan(st *syntax.Stmt) Span {
	sp := Span{Start: w.off(st.Pos())}
	sp.End = sp.Start
	if st.Cmd != nil {
		sp.End = max(sp.End, w.off(st.Cmd.End()))
	}
	for _, r := range st.Redirs {
		if r.Word != nil {
			sp.End = max(sp.End, w.off(r.Word.End()))
		}
	}
	if sp.End > len(w.src) {
		fail(ReasonSourceMismatch, "statement past the end")
	}
	return sp
}
