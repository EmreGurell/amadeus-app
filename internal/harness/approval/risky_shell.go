package approval

import (
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"amadeus/internal/harness/shellparse"
)

const shellExpansion = "$()"

// shellSegment is one command as RiskyIn and the blocklist normalization
// judge it: its words, the files it writes through redirections, and the
// shell scope a `cd` in it changes.
type shellSegment struct {
	words      []string
	writes     []string
	scope      *shellScope
	group      bool
	redirected bool
}

// shellScope is one shell environment for `cd` tracking. A scope inherits
// its parent's directory the first time it is looked at (shellDirectory).
type shellScope struct {
	parent *shellScope
}

// riskShellSegments reduces command to the segments RiskyIn judges, from the
// shellparse analysis. ok is false - and RiskyIn asks - for anything outside
// the shapes agents normally produce:
//
//   - only simple commands, ( ) subshells, $( ) and backquote substitutions,
//     and here-documents; no { } groups, control structures, functions, !,
//     background &, |&, [[ ]], (( )), let, declare;
//   - a word is either unquoted text and substitutions, or exactly one quoted
//     string; no $VAR, ${...}, $((...)), $'...', <(...), globs that need
//     braces, and no backslash outside single quotes, comments and quoted
//     here-document bodies;
//   - redirections > >> < >& <& &> &>> << <<- only.
//
// These are the limits of the hand-written parser this replaced (H5.1a), kept
// so that nothing it asked about now passes unasked. The segment order and
// scopes are the ones that parser produced, so `cd` tracking is unchanged.
// Every word that holds a substitution is rendered with "$()" in its place,
// which RiskyIn treats as unknown.
func riskShellSegments(command string) ([]shellSegment, bool) {
	// The parser reads a carriage return as a blank; the earlier parser did
	// so between words but not after a redirection operator, where it gave
	// up and asked (`>\r0`). One reading for both is: unknown, ask.
	if strings.ContainsRune(command, '\r') {
		return nil, false
	}
	script, err := shellparse.Parse(command)
	if err != nil {
		return nil, false
	}
	b := riskBuilder{script: script}
	if !b.prepare() {
		return nil, false
	}
	if !b.level(-1, &shellScope{}) {
		return nil, false
	}
	return b.out, len(b.out) > 0
}

// riskItem is a statement inside one shell level: a command or a subshell.
type riskItem struct {
	start   int
	command int // index into script.Commands, or -1
	frame   int // index of a subshell frame, or -1
}

type riskBuilder struct {
	script *shellparse.Script
	out    []shellSegment
	// items per level; the key is the level frame (-1 for top level).
	items map[int][]riskItem
	// substitutions per owner, outside here-document bodies; the key is
	// ownerKey(command, frame).
	owned map[int][]int
	// substitutions directly inside each here-document body frame.
	inBody map[int][]int
}

func ownerKey(command, frame int) int {
	if command >= 0 {
		return command
	}
	return -2 - frame
}

func (b *riskBuilder) prepare() bool {
	s := b.script
	if !riskBackslashes(s) {
		return false
	}
	b.items = map[int][]riskItem{}
	b.owned = map[int][]int{}
	b.inBody = map[int][]int{}
	for i, f := range s.Frames {
		switch f.Kind {
		case shellparse.FrameSubshell:
			if f.Negated || f.Background || f.PipeAll || !riskRedirects(s, f.Redirects) {
				return false
			}
			level := b.levelOf(f.Parent)
			b.items[level] = append(b.items[level], riskItem{start: f.Span.Start, command: -1, frame: i})
		case shellparse.FrameCmdSubst, shellparse.FrameBackquote:
			if f.Empty {
				return false
			}
			if f.Parent >= 0 && s.Frames[f.Parent].Kind == shellparse.FrameHeredocBody {
				b.inBody[f.Parent] = append(b.inBody[f.Parent], i)
			} else {
				key := ownerKey(f.OwnerCommand, f.OwnerFrame)
				b.owned[key] = append(b.owned[key], i)
			}
		case shellparse.FrameHeredocBody:
		default:
			return false
		}
	}
	for i, c := range s.Commands {
		if c.Kind != shellparse.KindSimple || c.Negated || c.Background || c.PipeAll {
			return false
		}
		if !riskRedirects(s, c.Redirects) {
			return false
		}
		level := -1
		if len(c.Context) > 0 {
			level = b.levelOf(c.Context[len(c.Context)-1])
		}
		b.items[level] = append(b.items[level], riskItem{start: c.Span.Start, command: i, frame: -1})
	}
	for _, list := range b.items {
		sort.SliceStable(list, func(i, j int) bool { return list[i].start < list[j].start })
	}
	for _, m := range []map[int][]int{b.owned, b.inBody} {
		for _, list := range m {
			sort.SliceStable(list, func(i, j int) bool {
				return s.Frames[list[i]].Span.Start < s.Frames[list[j]].Span.Start
			})
		}
	}
	return true
}

// levelOf returns the innermost frame from f outwards that starts a shell
// level (subshell or substitution), or -1.
func (b *riskBuilder) levelOf(f int) int {
	for f >= 0 {
		switch b.script.Frames[f].Kind {
		case shellparse.FrameSubshell, shellparse.FrameCmdSubst, shellparse.FrameBackquote:
			return f
		}
		f = b.script.Frames[f].Parent
	}
	return -1
}

type pendingBody struct {
	start int
	frame int
	scope *shellScope
}

// level emits the segments of one shell level in the order the earlier parser
// produced them: for each statement, the substitutions in its words first,
// then the statement; the substitutions of a here-document body after the
// line that opened it.
func (b *riskBuilder) level(level int, scope *shellScope) bool {
	s := b.script
	var pending []pendingBody
	flush := func(before int) bool {
		for len(pending) > 0 && (before < 0 || pending[0].start <= before) {
			doc := pending[0]
			pending = pending[1:]
			local := &shellScope{parent: doc.scope}
			for _, f := range b.inBody[doc.frame] {
				if !b.level(f, &shellScope{parent: local}) {
					return false
				}
			}
		}
		return true
	}
	for _, item := range b.items[level] {
		if !flush(item.start) {
			return false
		}
		local := &shellScope{parent: scope}
		var (
			seg       shellSegment
			redirects []shellparse.Redirect
			pipeline  bool
			children  []int
		)
		if item.command >= 0 {
			c := s.Commands[item.command]
			words, ok := riskWords(c)
			if !ok {
				return false
			}
			seg.words, redirects, pipeline = words, c.Redirects, c.Pipeline
			children = b.owned[ownerKey(item.command, -1)]
		} else {
			f := s.Frames[item.frame]
			seg.group, redirects, pipeline = true, f.Redirects, f.Pipeline
			// The subshell's own body comes first: it precedes any
			// substitution in the subshell's redirections.
			children = append([]int{item.frame}, b.owned[ownerKey(-1, item.frame)]...)
		}
		for _, child := range children {
			if !b.level(child, &shellScope{parent: local}) {
				return false
			}
		}
		seg.scope = scope
		if pipeline {
			seg.scope = local
		}
		for _, r := range redirects {
			seg.redirected = true
			if r.Heredoc >= 0 {
				doc := s.Heredocs[r.Heredoc]
				if !riskHeredoc(s, doc, level) {
					return false
				}
				if doc.Expands {
					pending = append(pending, pendingBody{start: doc.Body.Start, frame: doc.Frame, scope: local})
				}
				continue
			}
			if write, ok := riskWrite(r); ok {
				seg.writes = append(seg.writes, write)
			}
		}
		b.out = append(b.out, seg)
	}
	return flush(-1)
}

// riskWords renders a command's assignments and words.
func riskWords(c shellparse.Command) ([]string, bool) {
	words := make([]string, 0, len(c.Assigns)+len(c.Words))
	for _, a := range c.Assigns {
		word, ok := riskAssign(a)
		if !ok {
			return nil, false
		}
		words = append(words, word)
	}
	for _, w := range c.Words {
		word, ok := riskWord(w)
		if !ok {
			return nil, false
		}
		words = append(words, word)
	}
	return words, true
}

// riskAssign renders NAME=value as the single word the earlier parser saw.
// A quote can only open a word there, so a quoted value is refused.
func riskAssign(a shellparse.Assign) (string, bool) {
	if a.Naked || a.Indexed || a.Array || a.Name == "" {
		return "", false
	}
	prefix := a.Name + "="
	if a.Append {
		prefix = a.Name + "+="
	}
	if a.Value == nil {
		return prefix, true
	}
	value, ok := riskUnquoted(a.Value.Parts)
	return prefix + value, ok
}

// riskWord renders a word: one quoted string, or unquoted text and
// substitutions.
func riskWord(w shellparse.Word) (string, bool) {
	if len(w.Parts) == 1 {
		switch p := w.Parts[0]; p.Kind {
		case shellparse.PartSingleQuoted:
			return p.Value, true
		case shellparse.PartDoubleQuoted:
			var out strings.Builder
			for _, inner := range p.Parts {
				switch inner.Kind {
				case shellparse.PartLit:
					if strings.ContainsAny(inner.Value, `\$`) {
						return "", false
					}
					out.WriteString(inner.Value)
				case shellparse.PartCmdSubst, shellparse.PartBackquote:
					out.WriteString(shellExpansion)
				default:
					return "", false
				}
			}
			return out.String(), true
		}
	}
	return riskUnquoted(w.Parts)
}

func riskUnquoted(parts []shellparse.Part) (string, bool) {
	var out strings.Builder
	for _, p := range parts {
		switch p.Kind {
		case shellparse.PartLit:
			if strings.ContainsAny(p.Value, `\$(){}`) {
				return "", false
			}
			out.WriteString(p.Value)
		case shellparse.PartCmdSubst, shellparse.PartBackquote:
			out.WriteString(shellExpansion)
		default:
			return "", false
		}
	}
	return out.String(), true
}

func riskRedirects(s *shellparse.Script, redirects []shellparse.Redirect) bool {
	for _, r := range redirects {
		switch r.Op {
		case ">", ">>", "<", ">&", "<&", "&>", "&>>", "<<", "<<-":
		default:
			return false
		}
		if strings.Trim(r.Fd, "0123456789") != "" {
			return false
		}
		target, ok := riskWord(r.Target)
		if !ok || target == "" {
			return false
		}
		if r.Heredoc >= 0 && strings.Contains(target, shellExpansion) {
			return false
		}
	}
	return true
}

// riskWrite returns the file a redirection writes, as the earlier parser
// rendered it: any > form except a descriptor duplication (>&2, >&-).
func riskWrite(r shellparse.Redirect) (string, bool) {
	switch r.Op {
	case ">", ">>", "&>", "&>>", ">&":
	default:
		return "", false
	}
	target, _ := riskWord(r.Target)
	if r.Op == ">&" && isShellDescriptor(target) {
		return "", false
	}
	return target, true
}

func isShellDescriptor(target string) bool {
	if target == "-" {
		return true
	}
	return target != "" && strings.Trim(target, "0123456789") == ""
}

// riskHeredoc accepts a here-document the earlier parser accepted: ended by
// its delimiter line, with only plain text and $( ) / backquote
// substitutions in an unquoted body. Inside a substitution or subshell the
// delimiter line must also end before the closing bracket.
func riskHeredoc(s *shellparse.Script, doc shellparse.Heredoc, level int) bool {
	if !doc.Terminated {
		return false
	}
	if level >= 0 {
		frame := s.Frames[level].Span
		end := strings.IndexByte(s.Source[doc.Body.End:], '\n')
		if doc.Body.Start < frame.Start || end < 0 || doc.Body.End+end >= frame.End {
			return false
		}
	}
	if !doc.Expands {
		return true
	}
	for _, p := range doc.Parts {
		switch p.Kind {
		case shellparse.PartLit:
			if strings.ContainsAny(p.Value, `\$`) {
				return false
			}
		case shellparse.PartCmdSubst, shellparse.PartBackquote:
		default:
			return false
		}
	}
	return true
}

// ---- chain view: signatures and standing permissions ----

// splitSegments breaks a command line into separately-approvable pieces at
// pipes and sequencing operators (;, newline, &&, ||, |, |&, &).
//
// A model that writes `go test ./... && git commit -am wip` is asking for two
// distinct permissions, and approving the line as one unit would let the
// second ride along on the first's approval. Splitting is why a "session"
// approval for `go test` cannot silently cover a `git commit` appended to it.
//
// Operators inside quotes, substitutions and compound statements do not
// split: a compound statement is one piece. A command that cannot be analyzed
// is split the way the blocklist's compatibility view splits it
// (compatSegments without masking); such a command is never simple, so its
// pieces only label the approval card.
func splitSegments(command string) []string {
	script, err := shellparse.Parse(command)
	if err != nil {
		return compatSegments(command, nil)
	}
	out := make([]string, 0, len(script.Segments))
	for _, seg := range script.Segments {
		if text := strings.TrimSpace(seg.Text); text != "" {
			out = append(out, text)
		}
	}
	return out
}

// chainCommand is one command of a provable chain: the exact values of its
// words, and whether it is a member of a pipeline (it then runs in its own
// shell, so a cd in it does not carry over).
type chainCommand struct {
	words    []string
	pipeline bool
	// text is the command as written (the segment's source), for the card's
	// parts (K2).
	text string
}

// simpleChain returns the commands of command when every one of them is
// simple and they are joined only by ;, &&, || or | (see IsSimpleChain).
func simpleChain(command string) ([]chainCommand, bool) {
	script, err := shellparse.Parse(command)
	if err != nil || len(script.Segments) == 0 || len(script.Comments) > 0 ||
		len(script.Frames) > 0 || len(script.Commands) != len(script.Segments) {
		return nil, false
	}
	last := len(script.Segments) - 1
	out := make([]chainCommand, 0, len(script.Segments))
	for i, seg := range script.Segments {
		switch seg.Sep {
		case shellparse.SepNone:
			if i != last {
				return nil, false
			}
		case shellparse.SepSemicolon, shellparse.SepAnd, shellparse.SepOr, shellparse.SepPipe:
			// A trailing separator leaves an empty piece.
			if i == last {
				return nil, false
			}
		default:
			return nil, false
		}
		if seg.Command < 0 || seg.Negated || !simpleCommand(script.Commands[seg.Command]) {
			return nil, false
		}
		c := script.Commands[seg.Command]
		words := make([]string, len(c.Words))
		for j, w := range c.Words {
			words[j] = w.Value
		}
		out = append(out, chainCommand{words: words, pipeline: c.Pipeline, text: strings.TrimSpace(seg.Text)})
	}
	return out, true
}

// simpleCommand is one command with only plain words: no assignment,
// substitution, variable, glob or escape, and no redirection but the ones
// that write no file (harmlessRedirect). Characters are held to the same
// conservative allowlist as before, inside quotes too: telling which
// expansions stay active in which quote style is not this check's job.
func simpleCommand(c shellparse.Command) bool {
	if c.Kind != shellparse.KindSimple || len(c.Assigns) > 0 || len(c.Words) == 0 ||
		c.Negated || c.Background || c.PipeAll {
		return false
	}
	for _, r := range c.Redirects {
		if !harmlessRedirect(r) {
			return false
		}
	}
	for i, w := range c.Words {
		if !simpleWord(w, i == 0) {
			return false
		}
	}
	return true
}

// harmlessRedirect is the one relaxation H5.1b makes (decision 6): these
// forms, written exactly so, write no file - `2>&1` duplicates a descriptor,
// and /dev/null discards. Every other redirection keeps the command from
// being covered by a standing permission (H5.1d decides the rest).
func harmlessRedirect(r shellparse.Redirect) bool {
	if r.Heredoc >= 0 || !r.Target.Literal() {
		return false
	}
	switch {
	case r.Op == ">&":
		return r.Fd == "2" && r.Target.Raw == "1"
	case r.Op == ">":
		return (r.Fd == "" || r.Fd == "2") && r.Target.Raw == "/dev/null"
	case r.Op == "&>":
		return r.Fd == "" && r.Target.Raw == "/dev/null"
	}
	return false
}

// labelSignatures are the card label of a call that cannot be proven, exactly
// as before H5.1b: one per top-level segment, from its text. Such a call is
// always once-only, so these are never matched against a permission, and
// the card a person already knows does not change.
func labelSignatures(command string) []string {
	var out []string
	for _, seg := range splitSegments(command) {
		out = append(out, commandSignature(seg))
	}
	return out
}

func simpleWord(w shellparse.Word, first bool) bool {
	var value strings.Builder
	for _, p := range w.Parts {
		switch p.Kind {
		case shellparse.PartLit:
			if !allRunes(p.Value, isSimpleTokenRune) {
				return false
			}
			value.WriteString(p.Value)
		case shellparse.PartSingleQuoted:
			if !allRunes(p.Value, isSimpleQuotedRune) {
				return false
			}
			value.WriteString(p.Value)
		case shellparse.PartDoubleQuoted:
			for _, inner := range p.Parts {
				if inner.Kind != shellparse.PartLit || !allRunes(inner.Value, isSimpleQuotedRune) {
					return false
				}
				value.WriteString(inner.Value)
			}
		default:
			return false
		}
	}
	// An empty word ('' or "") and an assignment-looking command name are
	// refused, as before.
	if value.Len() == 0 || (first && strings.ContainsRune(value.String(), '=')) {
		return false
	}
	return true
}

func isSimpleQuotedRune(r rune) bool {
	return r == ' ' || r == '\t' || r == '\'' || r == '"' || isSimpleTokenRune(r)
}

func allRunes(s string, ok func(rune) bool) bool {
	for _, r := range s {
		if !ok(r) {
			return false
		}
	}
	return true
}

// ---- blocklist view ----

// blockView is what Blocked matches besides the whole command line.
type blockView struct {
	// commands is the source text of every command, at any depth (inside
	// substitutions, subshells, groups and control structures too).
	commands []string
	// normalized is every command reduced to its executable words (see
	// normalizedCommand) plus "> target" for every redirection that writes.
	normalized []string
	// compat is the command split at every ;, newline, | and & outside
	// quotes, the way the hand-written splitter did it; see compatSegments.
	compat []string
	// relaxed is set only for a command that cannot be analyzed: the command
	// with quotes and backslashes removed, for the whole-line rules.
	relaxed string
	// scripts are command lines some command runs as a script of its own
	// (`bash -c '…'`, eval, watch, ssh, su -c, env -S): Blocked checks each
	// of them as a command (H5.1b).
	scripts []string
}

func blockSegments(command string) blockView {
	script, err := shellparse.Parse(command)
	if err != nil {
		return unanalyzedBlockView(command)
	}
	view := blockView{compat: compatSegments(command, compatMask(script))}
	for _, c := range script.Commands {
		view.commands = append(view.commands, script.Source[c.Span.Start:c.Span.End])
		if normalized := normalizedCommand(c); normalized != "" {
			view.normalized = append(view.normalized, normalized)
		}
		view.normalized = append(view.normalized, writeTargets(c.Redirects)...)
		words := make([]string, 0, len(c.Assigns)+len(c.Words))
		for _, a := range c.Assigns {
			words = append(words, a.Name+"=")
		}
		for _, w := range c.Words {
			words = append(words, blockWord(w))
		}
		view.unwrap(words, 0)
		// A script a shell reads from a here-string or here-document is
		// checked like a -c script (H5.1c review 1; only adds matches).
		view.scripts = append(view.scripts, stdinScripts(script, c, words)...)
	}
	for _, f := range script.Frames {
		view.normalized = append(view.normalized, writeTargets(f.Redirects)...)
	}
	return view
}

// normalizedCommand renders a command's words with quotes removed, then drops
// leading assignments and sudo and resolves the executable the way RiskyIn
// does, so `"git" -C dir push --force` reads as `git push --force`.
func normalizedCommand(c shellparse.Command) string {
	words := make([]string, 0, len(c.Assigns)+len(c.Words))
	for _, a := range c.Assigns {
		prefix := a.Name + "="
		if a.Append {
			prefix = a.Name + "+="
		}
		if a.Value == nil {
			words = append(words, prefix)
		} else {
			words = append(words, prefix+blockWord(*a.Value))
		}
	}
	for _, w := range c.Words {
		words = append(words, blockWord(w))
	}
	return normalizedWords(words)
}

// normalizedWords drops leading assignments and sudo and resolves the
// executable the way RiskyIn does.
func normalizedWords(words []string) string {
	for len(words) > 0 && strings.Contains(words[0], "=") {
		words = words[1:]
	}
	if len(words) > 1 && words[0] == "sudo" {
		words = words[1:]
	}
	if len(words) == 0 {
		return ""
	}
	if normalized, ok := riskCommandWords(words); ok {
		words = normalized
	} else {
		words[0] = filepath.Base(words[0])
	}
	return strings.Join(words, " ")
}

// unwrap adds what a wrapper runs to the view (decision 9): the inner
// command, normalized and as a segment, level by level, and the scripts that
// shells, eval and the like run. Unlike planBash it is lenient - an unknown
// option is skipped rather than ending the look - because here seeing more
// can only block more.
func (v *blockView) unwrap(words []string, depth int) {
	if depth > maxUnwrap {
		return
	}
	words = dropLeadingAssignments(words)
	if len(words) == 0 {
		return
	}
	inners, scripts := unwrapStep(words)
	v.scripts = append(v.scripts, scripts...)
	for _, inner := range inners {
		v.unwrapLevel(inner, depth)
	}
}

// dropLeadingAssignments drops the NAME=value words a lenient unwrap skips
// before the program.
func dropLeadingAssignments(words []string) []string {
	for len(words) > 0 && strings.Contains(words[0], "=") && !strings.HasPrefix(words[0], "-") {
		words = words[1:]
	}
	return words
}

// unwrapStep is what one command runs besides itself, read leniently (an
// unknown option is skipped rather than ending the look, since this view can
// only add matches): inner commands a wrapper runs (`nice x`, `sudo x`, each
// `find -exec x ;`) and scripts a command runs as command lines of their own
// (`bash -c '…'`, eval, watch, ssh, su -c, env -S). The blocklist (Blocked) and
// the deny and ask rules (ruleView) share it, so both see the same commands.
// words must not start with an assignment (dropLeadingAssignments).
func unwrapStep(words []string) (inners [][]string, scripts []string) {
	name, rest := filepath.Base(words[0]), words[1:]
	var inner []string
	switch {
	case name == "eval":
		return nil, []string{strings.Join(rest, " ")}
	case isShell(name) || name == "su":
		for i, a := range rest {
			if a == "-c" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.HasSuffix(a, "c")) {
				if i+1 < len(rest) {
					return nil, []string{rest[i+1]}
				}
				return nil, nil
			}
		}
		return nil, nil
	case name == "watch":
		return nil, []string{strings.Join(skipOptions(rest, "-n", "--interval", "-d", "-q"), " ")}
	case name == "ssh":
		rest = skipOptions(rest, "-b", "-c", "-D", "-E", "-e", "-F", "-I", "-i", "-J", "-L", "-l", "-m", "-O", "-o", "-p", "-Q", "-R", "-S", "-W", "-w")
		if len(rest) > 1 {
			return nil, []string{strings.Join(rest[1:], " ")}
		}
		return nil, nil
	case name == "find":
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-exec", "-execdir", "-ok", "-okdir":
				j := i + 1
				for j < len(rest) && rest[j] != ";" && rest[j] != "+" {
					j++
				}
				inners = append(inners, rest[i+1:j])
				i = j
			}
		}
		return inners, nil
	case name == "env":
		for i := 0; i < len(rest); i++ {
			if rest[i] == "-S" || rest[i] == "--split-string" {
				if i+1 < len(rest) {
					return nil, []string{rest[i+1]}
				}
				return nil, nil
			}
		}
		inner = skipOptions(rest, "-u", "--unset", "-C", "--chdir")
	case name == "xargs":
		inner = skipOptions(rest, "-I", "-i", "-n", "-P", "-L", "-l", "-s", "-d", "-E", "-e", "-a",
			"--max-args", "--max-procs", "--max-lines", "--max-chars", "--delimiter", "--eof", "--arg-file", "--replace")
	case isPrivilege(name):
		var keys []string
		for k := range sudoValueOptions {
			keys = append(keys, k)
		}
		inner = skipOptions(rest, keys...)
	case name == "timeout":
		inner = skipOptions(rest, "-s", "--signal", "-k", "--kill-after")
		if len(inner) > 0 {
			inner = inner[1:] // the duration
		}
	case name == "nice":
		inner = skipOptions(rest, "-n", "--adjustment")
	case name == "stdbuf":
		inner = skipOptions(rest, "-i", "-o", "-e")
	case name == "command" || name == "builtin" || name == "nohup" || name == "time" || name == "exec" || runners[name] ||
		name == "busybox" || name == "toybox":
		if name == "command" && len(rest) > 0 && (rest[0] == "-v" || rest[0] == "-V") {
			return nil, nil
		}
		inner = skipOptions(rest)
	default:
		return nil, nil
	}
	return [][]string{inner}, nil
}

// stdinScripts is the script a shell reads from its standard input when c
// runs one (directly or through a wrapper: nice bash, sudo -u x sh) without
// -c and without a script file operand, and c's stdin is a plain-text
// here-string (bash <<< 'text') or a here-document the outer shell does not
// expand (a quoted delimiter, or a body of plain text), closed or not. A body that depends
// on an expansion is not opened (known limit). words is c's argv as the
// caller renders it; it may start with assignments. Each script is a part of
// c's own source, so opening them costs no more than the -c scripts do.
func stdinScripts(s *shellparse.Script, c shellparse.Command, words []string) []string {
	text, ok := stdinText(s, c.Redirects)
	if !ok || !runsStdinShell(words, 0) {
		return nil
	}
	return []string{text}
}

// stdinText is the text c's last standard-input redirection feeds it, when
// that text is known before the command runs.
func stdinText(s *shellparse.Script, redirects []shellparse.Redirect) (string, bool) {
	text, ok := "", false
	for _, r := range redirects {
		if r.Fd != "" && r.Fd != "0" {
			continue
		}
		switch r.Op {
		case "<<<":
			text, ok = r.Target.Value, r.Target.Literal()
		case "<<", "<<-":
			if r.Heredoc < 0 || r.Heredoc >= len(s.Heredocs) {
				text, ok = "", false
				continue
			}
			doc := s.Heredocs[r.Heredoc]
			// An unterminated body runs to the end of the input and bash
			// reads it up to EOF, so it counts like a closed one.
			text, ok = s.Source[doc.Body.Start:doc.Body.End], plainHeredoc(doc)
			if ok && doc.StripTabs {
				lines := strings.Split(text, "\n")
				for i, line := range lines {
					lines[i] = strings.TrimLeft(line, "\t")
				}
				text = strings.Join(lines, "\n")
			}
		case "<", "<&", "<>":
			text, ok = "", false
		}
	}
	return text, ok
}

// plainHeredoc reports whether the outer shell passes the body on as written:
// a quoted delimiter, or a body of plain text without $, backquote or
// backslash.
func plainHeredoc(doc shellparse.Heredoc) bool {
	if !doc.Expands {
		return true
	}
	for _, p := range doc.Parts {
		if p.Kind != shellparse.PartLit || strings.ContainsAny(p.Value, "$`\\") {
			return false
		}
	}
	return true
}

// runsStdinShell reports whether words run a shell (isShell) that reads its
// script from stdin, through wrappers as unwrapStep opens them.
func runsStdinShell(words []string, depth int) bool {
	if depth > maxUnwrap {
		return false
	}
	words = dropLeadingAssignments(words)
	if len(words) == 0 {
		return false
	}
	if isShell(filepath.Base(words[0])) {
		return shellReadsStdin(words[1:])
	}
	inners, _ := unwrapStep(words)
	for _, inner := range inners {
		if runsStdinShell(inner, depth+1) {
			return true
		}
	}
	return false
}

// shellReadsStdin reports whether a shell given args reads its script from
// stdin: no -c (that script is unwrapStep's) and no script file operand,
// unless -s says the operands are positional parameters.
func shellReadsStdin(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--" || a == "-":
			return i+1 >= len(args)
		case a == "-o" || a == "+o" || a == "-O" || a == "+O" || a == "--rcfile" || a == "--init-file":
			i++
		case strings.HasPrefix(a, "--"):
		case strings.HasPrefix(a, "+"):
		case strings.HasPrefix(a, "-"):
			if strings.Contains(a, "c") {
				return false
			}
			if strings.Contains(a, "s") {
				return true
			}
		default:
			return false
		}
	}
	return true
}

func (v *blockView) unwrapLevel(inner []string, depth int) {
	if len(inner) == 0 {
		return
	}
	v.commands = append(v.commands, strings.Join(inner, " "))
	if normalized := normalizedWords(append([]string(nil), inner...)); normalized != "" {
		v.normalized = append(v.normalized, normalized)
	}
	v.unwrap(inner, depth+1)
}

// skipOptions drops leading options (and VAR=x words) from args; the options
// named take the next word as their value unless it is attached.
func skipOptions(args []string, valued ...string) []string {
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--" {
			return args[i+1:]
		}
		if _, _, ok := envAssignment(a); ok {
			i++
			continue
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		i++
		for _, o := range valued {
			if a == o {
				i++
				break
			}
		}
	}
	if i > len(args) {
		return nil
	}
	return args[i:]
}

func writeTargets(redirects []shellparse.Redirect) []string {
	var out []string
	for _, r := range redirects {
		if r.Writes() {
			out = append(out, "> "+blockWord(r.Target))
		}
	}
	return out
}

// blockWord renders a word as RiskyIn's segments do; a word outside that
// form falls back to its value when it is plain text, else to its source.
func blockWord(w shellparse.Word) string {
	if word, ok := riskWord(w); ok {
		return word
	}
	if w.Literal() {
		return w.Value
	}
	return w.Raw
}

// unanalyzedBlockView is the blocklist's view of a command the parser could
// not analyze. Such a command still runs if nothing stops it (full_auto asks
// nothing), and the hand-written parser this replaced read some of them - a
// leading `NAME[` that bash treats as a plain word, or `$((cmd) )`, which
// bash re-reads as a command substitution. So the view over-approximates on
// purpose: quotes and backslashes are dropped, the text is split at every
// separator, bracket and backquote, and each piece is matched both as written
// (per-segment rules) and normalized like a parsed command (every rule). It
// can only block more, never less.
func unanalyzedBlockView(command string) blockView {
	relaxed := strings.NewReplacer(`'`, "", `"`, "", `\`, "").Replace(command)
	view := blockView{compat: compatSegments(command, nil), relaxed: relaxed}
	for _, piece := range relaxedPieces(relaxed) {
		view.commands = append(view.commands, piece)
		if normalized := normalizedWords(dropRedirections(strings.Fields(piece))); normalized != "" {
			view.normalized = append(view.normalized, normalized)
		}
	}
	return view
}

// relaxedPieces splits at ; newline | ( ) { } and backquote, and at & unless
// it belongs to a redirection operator (&>, >&, <&).
func relaxedPieces(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '&':
			if (i > 0 && (s[i-1] == '>' || s[i-1] == '<')) || (i+1 < len(s) && s[i+1] == '>') {
				continue
			}
		case ';', '\n', '|', '(', ')', '{', '}', '`':
		default:
			continue
		}
		if piece := strings.TrimSpace(s[start:i]); piece != "" {
			out = append(out, piece)
		}
		start = i + 1
	}
	if piece := strings.TrimSpace(s[start:]); piece != "" {
		out = append(out, piece)
	}
	return out
}

var redirectionToken = regexp.MustCompile(`^[0-9]*(?:&>>|&>|<<<|<<-|<<|>>|<>|>\||>&|<&|>|<)(.*)$`)

// dropRedirections removes redirection tokens (and the target of a bare
// operator) so they are not mistaken for the command name.
func dropRedirections(words []string) []string {
	out := make([]string, 0, len(words))
	for i := 0; i < len(words); i++ {
		if m := redirectionToken.FindStringSubmatch(words[i]); m != nil {
			if m[1] == "" {
				i++
			}
			continue
		}
		out = append(out, words[i])
	}
	return out
}

// compatSegments splits command at every ;, newline, | and & byte, trimming
// each piece, and skips bytes covered by mask.
//
// This exists only to keep the blocklist's per-segment rules at least as
// strict as the hand-written splitter they used to run on (H5.1a). That
// splitter also split inside comments, here-document bodies, ${...} and
// arithmetic, after a backslash, and wherever its quote tracking drifted from
// the shell's. The parsed commands do not cover those places, and a command
// the old gate blocked must not now run unasked. mask (from compatMask) hides
// the inside of quoted strings exactly where the old quote tracking agreed
// with the parser; nil hides nothing, which splits more than the old splitter
// ever did.
func compatSegments(command string, mask []shellparse.Span) []string {
	var out []string
	start := 0
	emit := func(end int) {
		if piece := strings.TrimSpace(command[start:end]); piece != "" {
			out = append(out, piece)
		}
	}
	for i := 0; i < len(command); i++ {
		for len(mask) > 0 && i >= mask[0].End {
			mask = mask[1:]
		}
		if len(mask) > 0 && i >= mask[0].Start {
			continue
		}
		switch command[i] {
		case ';', '\n', '|', '&':
			emit(i)
			start = i + 1
		}
	}
	emit(len(command))
	return out
}

// compatMask returns the insides of the outermost quoted strings, sorted, or
// nil when a quote character appears anywhere the old splitter would have
// read differently from the parser: an escaped quote, a quote in a comment or
// a here-document body, $'...' holding a quote, or a quoted string nested
// inside a double-quoted one.
func compatMask(s *shellparse.Script) []shellparse.Span { return compatMaskTally(s, nil) }

// workTally counts the elementary steps of a scan, for the tests that keep
// the scans here linear in the command length; a nil tally counts nothing.
type workTally struct{ steps int }

func (t *workTally) add(n int) {
	if t != nil {
		t.steps += n
	}
}

func compatMaskTally(s *shellparse.Script, work *workTally) []shellparse.Span {
	var (
		delimiters = map[int]bool{}
		mask       []shellparse.Span
		single     []shellparse.Span // insides where " is plain text
		double     []shellparse.Span // insides where ' is plain text
	)
	for _, q := range s.Quotes {
		if q.InDouble {
			continue
		}
		open := q.Span.Start
		if q.Kind == shellparse.PartAnsiCQuoted || q.Kind == shellparse.PartLocaleQuoted {
			open++ // the $
		}
		inside := shellparse.Span{Start: open + 1, End: q.Span.End - 1}
		delimiters[open], delimiters[q.Span.End-1] = true, true
		mask = append(mask, inside)
		if q.Kind == shellparse.PartDoubleQuoted || q.Kind == shellparse.PartLocaleQuoted {
			double = append(double, inside)
		} else {
			single = append(single, inside)
		}
	}
	inDouble := spanCover(len(s.Source), double, work)
	inSingle := spanCover(len(s.Source), single, work)
	for i := 0; i < len(s.Source); i++ {
		work.add(1)
		switch c := s.Source[i]; {
		case delimiters[i]:
		case c == '\'' && inDouble[i]:
		case c == '"' && inSingle[i]:
		case c == '\'' || c == '"':
			return nil
		}
	}
	sort.Slice(mask, func(i, j int) bool { return mask[i].Start < mask[j].Start })
	return mask
}

// riskBackslashes refuses a backslash anywhere except inside single quotes,
// a comment or a quoted here-document body, as the earlier parser did. A
// line continuation between words leaves no trace in the parsed words, so
// this looks at the source itself.
func riskBackslashes(s *shellparse.Script) bool { return riskBackslashesTally(s, nil) }

func riskBackslashesTally(s *shellparse.Script, work *workTally) bool {
	var allowed []shellparse.Span
	for _, q := range s.Quotes {
		if q.Kind == shellparse.PartSingleQuoted {
			allowed = append(allowed, q.Span)
		}
	}
	allowed = append(allowed, s.Comments...)
	for _, doc := range s.Heredocs {
		if !doc.Expands {
			allowed = append(allowed, doc.Body)
		}
	}
	inside := spanCover(len(s.Source), allowed, work)
	for i := 0; i < len(s.Source); i++ {
		work.add(1)
		if s.Source[i] == '\\' && !inside[i] {
			return false
		}
	}
	return true
}

// spanCover reports, for every byte of a source n bytes long, whether it lies
// inside any of spans. Asking each byte against every span is quadratic at
// the parser's budgets (16383 quoted strings, each holding a quote, cost 134
// million comparisons); this is one pass over the spans, marking where each
// opens and closes, and one over the bytes, however the spans overlap.
func spanCover(n int, spans []shellparse.Span, work *workTally) []bool {
	edges := make([]int, n+1)
	for _, sp := range spans {
		work.add(1)
		if start, end := max(sp.Start, 0), min(sp.End, n); start < end {
			edges[start]++
			edges[end]--
		}
	}
	covered := make([]bool, n)
	open := 0
	for i := range covered {
		work.add(1)
		open += edges[i]
		covered[i] = open > 0
	}
	return covered
}
