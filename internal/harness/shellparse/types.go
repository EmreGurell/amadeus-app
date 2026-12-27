// Package shellparse turns one shell command string into the commands it
// would run, for the approval gate to judge. It is the gate's only shell
// parser (H5.1a).
//
// Nothing here executes, expands or looks anything up: no environment, no
// filesystem, no globbing. The input is parsed with mvdan.cc/sh/v3/syntax in
// the Bash dialect and the tree is reduced to plain data (Script). Anything
// the reduction does not recognise - a parse error, a node type it has no case
// for, a budget overrun, a parser panic - is reported as unanalyzable
// (*UnanalyzableError), never guessed at. A newer mvdan release that adds a
// node type therefore makes such input unanalyzable instead of letting it
// through unseen.
//
// Dialect: the harness Bash tool runs commands with `/bin/sh -c`
// (internal/harness/tools/exec.go). On macOS that is bash in POSIX mode; on
// most Linux systems it is dash. Bash is parsed because it is what /bin/sh is
// on the primary platform and because it is a superset: bash-only syntax that
// dash would read differently (`&>`, `[[ ]]`, `$'...'`) is still seen as the
// structure that writes or runs something, never as plain text.
package shellparse

import "fmt"

// Budgets. Input beyond any of them is unanalyzable.
const (
	// MaxInputBytes bounds the command length. It also bounds how deep the
	// parser can recurse before the nesting budget below is checked.
	MaxInputBytes = 128 << 10
	// MaxNesting bounds nested constructs (subshells, substitutions, groups,
	// control bodies, function bodies). Here-document bodies do not count;
	// the substitutions inside them do. Same limit as the earlier hand-written
	// parser (16).
	MaxNesting = 16
	// MaxCommands bounds the number of commands, including those inside
	// substitutions and compound statements.
	MaxCommands = 1024
	// MaxWords bounds the total number of words and assignments.
	MaxWords = 16384
)

// Reason says why a command is unanalyzable.
type Reason string

const (
	ReasonSyntax          Reason = "syntax"            // the parser rejected the input
	ReasonUnsupported     Reason = "unsupported"       // a construct this package does not model
	ReasonInputTooLong    Reason = "input_too_long"    // MaxInputBytes
	ReasonTooDeep         Reason = "too_deep"          // MaxNesting
	ReasonTooManyCommands Reason = "too_many_commands" // MaxCommands
	ReasonTooManyWords    Reason = "too_many_words"    // MaxWords
	ReasonNUL             Reason = "nul_byte"          // the parser silently drops NUL bytes
	ReasonSourceMismatch  Reason = "source_mismatch"   // parser text differs from the source bytes
	ReasonPanic           Reason = "parser_panic"      // recovered panic
)

// UnanalyzableError is the only error Parse returns.
type UnanalyzableError struct {
	Reason Reason
	Detail string
}

func (e *UnanalyzableError) Error() string {
	if e.Detail == "" {
		return "shellparse: unanalyzable: " + string(e.Reason)
	}
	return fmt.Sprintf("shellparse: unanalyzable: %s: %s", e.Reason, e.Detail)
}

// Span is a byte range [Start, End) of Script.Source.
type Span struct {
	Start, End int
}

// Script is the analysis of one command string.
type Script struct {
	Source string
	// Commands lists every command in source order (pre-order: a command
	// comes before the commands inside its substitutions).
	Commands []Command
	// Frames are the constructs commands sit inside, referenced by index from
	// Command.Context, Frame.Parent and Part.Frame.
	Frames []Frame
	// Segments is the top-level chain: the source split at ;, newline, &&,
	// ||, |, |& and &. A compound statement (subshell, group, if, ...) is one
	// segment.
	Segments []Segment
	// Comments are the spans of every comment, including the '#'.
	Comments []Span
	// Quotes lists every quoted part anywhere in the source.
	Quotes []Quote
	// Heredocs lists every here-document, wherever it is attached.
	Heredocs []Heredoc
}

// Separator is what follows a segment in the top-level chain.
type Separator string

const (
	SepNone       Separator = ""   // last segment, nothing follows
	SepSemicolon  Separator = ";"  // ;
	SepNewline    Separator = "\n" // newline
	SepAnd        Separator = "&&" // &&
	SepOr         Separator = "||" // ||
	SepPipe       Separator = "|"  // |
	SepPipeAll    Separator = "|&" // |&
	SepBackground Separator = "&"  // & (the segment before it runs in the background)
)

// Segment is one element of the top-level chain.
type Segment struct {
	Span Span
	Text string // Source[Span]; the trailing separator is not included
	Sep  Separator
	// Command is the index into Script.Commands when the segment is a single
	// command, -1 otherwise. Frame is the index into Script.Frames when the
	// segment is a compound statement, -1 otherwise.
	Command int
	Frame   int
	Negated bool // ! segment
}

// CommandKind says which shell construct a command is.
type CommandKind string

const (
	// KindSimple is an ordinary command (argv, assignments, redirections).
	// A statement made only of redirections (`> f`) is a KindSimple command
	// with no words.
	KindSimple CommandKind = "simple"
	// KindDecl is declare/local/export/readonly/typeset/nameref. Words holds
	// the variant; the arguments are in Assigns.
	KindDecl CommandKind = "decl"
	// KindLet is `let expr...`. Words holds "let" and one dynamic word per
	// expression.
	KindLet CommandKind = "let"
	// KindTest is `[[ ... ]]` and KindArith is `(( ... ))`. Their operands are
	// not split into words; substitutions inside them are walked.
	KindTest  CommandKind = "test"
	KindArith CommandKind = "arith"
)

// Command is one command that would run.
type Command struct {
	Kind CommandKind
	Span Span
	// Assigns are the leading `NAME=value` words (KindSimple) or the
	// arguments (KindDecl).
	Assigns   []Assign
	Words     []Word
	Redirects []Redirect
	// Context lists the enclosing frames, outermost first. Empty means the
	// command is in the top-level chain.
	Context []int
	// Statement attributes.
	Pipeline   bool // member of a | or |& pipeline
	PipeAll    bool // stderr is piped too (|&)
	Background bool // followed by &
	Negated    bool // preceded by !
}

// FrameKind names a construct that encloses commands.
type FrameKind string

const (
	FrameSubshell    FrameKind = "subshell"     // ( ... )
	FrameCmdSubst    FrameKind = "cmd_subst"    // $( ... )
	FrameBackquote   FrameKind = "backquote"    // ` ... `
	FrameProcSubst   FrameKind = "proc_subst"   // <( ... ) and >( ... )
	FrameHeredocBody FrameKind = "heredoc_body" // unquoted here-document body (its substitutions run)
	FrameGroup       FrameKind = "group"        // { ...; }
	FrameIf          FrameKind = "if"
	FrameWhile       FrameKind = "while"
	FrameUntil       FrameKind = "until"
	FrameFor         FrameKind = "for"
	FrameSelect      FrameKind = "select"
	FrameCase        FrameKind = "case"
	FrameFunction    FrameKind = "function" // function definition body
	FrameTime        FrameKind = "time"
	FrameCoproc      FrameKind = "coproc"
)

// RunsInNewShell reports whether commands in the frame run in a separate
// shell process (their cd, variables and exit do not reach the caller).
func (k FrameKind) RunsInNewShell() bool {
	switch k {
	case FrameSubshell, FrameCmdSubst, FrameBackquote, FrameProcSubst, FrameCoproc:
		return true
	}
	return false
}

// IsStatement reports whether the frame is itself a statement (and can carry
// redirections and pipeline attributes), as opposed to a substitution inside
// a word or a here-document body.
func (k FrameKind) IsStatement() bool {
	switch k {
	case FrameCmdSubst, FrameBackquote, FrameProcSubst, FrameHeredocBody:
		return false
	}
	return true
}

// Frame is one enclosing construct.
type Frame struct {
	Kind FrameKind
	Span Span
	// Parent is the enclosing frame, -1 at top level.
	Parent int
	// For substitutions and here-document bodies: the command (OwnerCommand)
	// or statement frame (OwnerFrame) whose word or redirection holds this
	// frame. The other one is -1. Both are -1 for statement frames.
	OwnerCommand int
	OwnerFrame   int
	// Statement frames only: redirections and statement attributes.
	Redirects  []Redirect
	Pipeline   bool
	PipeAll    bool
	Background bool
	Negated    bool
	// Empty is true for a substitution with no commands in it (`$()`).
	Empty bool
}

// Dynamic is a bit set of the reasons a word's value is not known before it
// runs. Zero means the word is plain text and Word.Value is exact.
type Dynamic uint16

const (
	DynParam     Dynamic = 1 << iota // $x, ${x}
	DynCmdSubst                      // $( ), backquotes
	DynArith                         // $(( )), let/(( )) operands
	DynProcSubst                     // <( ), >( )
	DynGlob                          // unquoted * ? [ or an extended glob
	DynBrace                         // unquoted { (brace expansion)
	DynTilde                         // unquoted leading ~
	DynAnsiC                         // $'...' (escape decoding)
	DynLocale                        // $"..." (translation)
)

// PartKind names a piece of a word.
type PartKind string

const (
	PartLit          PartKind = "lit"           // unquoted text (Value is raw, escapes kept)
	PartSingleQuoted PartKind = "single_quoted" // '...' (Value is the content)
	PartAnsiCQuoted  PartKind = "ansic_quoted"  // $'...' (Value is the raw content)
	PartDoubleQuoted PartKind = "double_quoted" // "..." (Parts holds the content)
	PartLocaleQuoted PartKind = "locale_quoted" // $"..." (Parts holds the content)
	PartParam        PartKind = "param"         // $x, ${...}
	PartCmdSubst     PartKind = "cmd_subst"     // $( )
	PartBackquote    PartKind = "backquote"     // ` `
	PartArith        PartKind = "arith"         // $(( ))
	PartProcSubst    PartKind = "proc_subst"    // <( ), >( )
	PartExtGlob      PartKind = "ext_glob"      // @( ) and friends
	PartBraceExp     PartKind = "brace_exp"     // parsed brace expansion
)

// Part is one piece of a word.
type Part struct {
	Kind  PartKind
	Span  Span
	Value string // PartLit, PartSingleQuoted, PartAnsiCQuoted
	Parts []Part // PartDoubleQuoted, PartLocaleQuoted
	Frame int    // PartCmdSubst, PartBackquote, PartProcSubst: index into Script.Frames; -1 otherwise
}

// Word is one shell word.
type Word struct {
	Span    Span
	Raw     string // Source[Span]
	Parts   []Part
	Dynamic Dynamic
	// Value is the word after quote removal. Exact only when Dynamic == 0.
	Value string
}

// Literal reports whether the word is plain text with an exact Value.
func (w Word) Literal() bool { return w.Dynamic == 0 }

// Assign is a NAME=value assignment (or a declare argument).
type Assign struct {
	Span    Span
	Name    string
	Append  bool  // NAME+=value
	Naked   bool  // declare argument without '=' (a name or an option)
	Indexed bool  // NAME[i]=value
	Array   bool  // NAME=(...)
	Value   *Word // nil when there is no value; for a Naked option, the option word
}

// Redirect is one redirection.
type Redirect struct {
	Span Span
	// Op is the operator as written: > >> < <> >& <& >| &> &>> << <<- <<<.
	Op string
	// Fd is the explicit descriptor before the operator ("2" in 2>&1, or
	// "{name}"), empty when none.
	Fd string
	// Target is the word after the operator; for here-documents, the
	// delimiter.
	Target Word
	// Heredoc is set for << and <<-, as an index into Script.Heredocs.
	Heredoc int
}

// Writes reports whether the redirection can create or change a file
// (as opposed to reading one or duplicating a descriptor). A descriptor
// duplication (>&2, >&-) does not write; >&word with any other word
// redirects to a file and does.
func (r Redirect) Writes() bool {
	switch r.Op {
	case ">", ">>", ">|", "<>", "&>", "&>>":
		return true
	case ">&":
		return !IsDescriptor(r.Target)
	}
	return false
}

// IsDescriptor reports whether w is a literal descriptor number or "-".
func IsDescriptor(w Word) bool {
	if !w.Literal() || w.Value == "" {
		return false
	}
	if w.Value == "-" {
		return true
	}
	for _, r := range w.Value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Heredoc is one here-document.
type Heredoc struct {
	// Body is the span of the body text, without the closing delimiter line.
	Body Span
	// Expands is true when the delimiter is unquoted, so the body's
	// substitutions run.
	Expands bool
	// Terminated is false when the body ran to the end of the input (or of a
	// backquote) without its delimiter line.
	Terminated bool
	StripTabs  bool   // <<-
	Parts      []Part // body parts when Expands
	// Frame is the FrameHeredocBody frame when Expands, -1 otherwise.
	Frame int
}

// Quote is one quoted part of the source.
type Quote struct {
	Span Span
	Kind PartKind // PartSingleQuoted, PartAnsiCQuoted, PartDoubleQuoted or PartLocaleQuoted
	// InDouble is true when the part sits inside a double-quoted string
	// (through a substitution), e.g. the inner quotes of "$(echo 'x')".
	InDouble bool
}
