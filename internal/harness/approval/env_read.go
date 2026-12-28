package approval

// Reading an environment file at the gate (K4, protected row project-env,
// class read_ask): the read tools and a Bash command that may read the file
// open a once-only card in every mode. This file holds the Bash side that
// the H5.1e walk (protected_path.go) does not already cover: which commands
// only name a file (noContentPrograms), and words whose value is only known
// when the command runs - a glob, a variable, a brace list - that could name
// an environment file (envCandidates). Like the rest of the walk this is an
// accident preventer, not a sandbox.

import (
	"path/filepath"
	"strings"
	"unicode"

	"amadeus/internal/harness/shellparse"
	"amadeus/internal/harness/tools"
)

// noContentPrograms name, test, move or remove a file without printing what
// is in it: their arguments are no read (K4). Writing commands among them
// (touch, rm, mv, chmod, tee…) are decided as any write, as before.
var noContentPrograms = map[string]bool{
	"ls": true, "stat": true, "test": true, "[": true, "file": true, "find": true, "du": true,
	"realpath": true, "readlink": true, "basename": true, "dirname": true, "echo": true, "printf": true,
	"touch": true, "rm": true, "rmdir": true, "unlink": true, "mv": true, "ln": true, "mkdir": true,
	"chmod": true, "chown": true, "chgrp": true, "tee": true, "truncate": true, "shred": true,
	"cd": true, "pushd": true, "popd": true,
}

// lastOperand is the index of cp's destination among its arguments: the
// last word that is not an option; -1 when there is none.
func lastOperand(args []string) int {
	for i := len(args) - 1; i >= 0; i-- {
		if !strings.HasPrefix(args[i], "-") {
			return i
		}
	}
	return -1
}

// envCandidate is a path a word may name an environment file through: value
// (home expanded) read from where the command stands, or - unknownDir - from
// a directory that is not known (the three readings of useUnknownDir). guess:
// value only stands for what the word may name (a wildcard or a dynamic part
// in its last component); a brace list's plain words are no guess.
type envCandidate struct {
	value      string
	unknownDir bool
	guess      bool
}

// useEnv looks at a candidate as a read of the read_ask rows alone: a word
// that only may name an environment file adds no other decision. A guess
// opens the card but is not remembered for the turn (concreteFile).
func (c *protectCheck) useEnv(e envCandidate, s *shellDir, reads bool) {
	if !reads {
		return
	}
	savedOnly, savedReads, savedGuess := c.onlyReadAsk, c.reads, c.guess
	c.onlyReadAsk, c.reads = true, true
	c.guess = c.guess || e.guess || e.unknownDir
	if e.unknownDir {
		lost := shellDir{lost: true}
		c.use(e.value, &lost, false, false)
	} else {
		c.use(e.value, s, false, false)
	}
	c.onlyReadAsk, c.reads, c.guess = savedOnly, savedReads, savedGuess
}

// globTok is one piece of a word as the shell expands it: a literal rune,
// * (any run of characters but /), ? or a bracket expression (one
// character), a dynamic part ($X, $(…): anything, / included) or the brace
// syntax { , }.
type globTok struct {
	kind byte // 'c' literal, '*', '?', 'a' dynamic, '{', ',', '}'
	ch   rune
}

// maxEnvExpansions bounds the brace expansions looked at for one word.
const maxEnvExpansions = 64

// envCandidates are the environment files word may name when its value is
// only known as the command runs (K4): a glob, a variable or a brace list
// whose last component could be .env or .env.* (a template name excepted
// when it is spelled out). The component must start with a plain dot - the
// shell's * and ? do not match a leading dot - so `cat *` or `cat $F` is
// not one (a known limit: a variable alone is not guessed at). The directory
// is the word's own when it is plain text, otherwise not known (read three
// ways, useUnknownDir); a glob whose plain prefix lies outside the root and
// does not hold it cannot reach the root and is not one. Nothing is looked
// at without a session root.
func (c *protectCheck) envCandidates(w shellparse.Word, s *shellDir) []envCandidate {
	if c.root == "" || w.Dynamic&^shellparse.DynTilde == 0 {
		return nil
	}
	toks, ok := c.envTokens(w)
	if !ok {
		return nil
	}
	var out []envCandidate
	for _, exp := range expandBraces(toks) {
		if e, ok := c.envCandidate(exp, s); ok {
			out = append(out, e)
		}
	}
	return out
}

func (c *protectCheck) envCandidate(toks []globTok, s *shellDir) (envCandidate, bool) {
	slash := -1
	for i, t := range toks {
		if t.kind == 'c' && t.ch == '/' {
			slash = i
		}
	}
	dir, comp := toks[:slash+1], toks[slash+1:]
	if !envComponent(comp) {
		return envCandidate{}, false
	}
	plainDir, dirKnown := plainText(dir)
	if dirKnown {
		// A spelled-out name (a brace list's word) is the file itself; a
		// pattern stands for some env file there, named .env.
		if name, ok := plainText(comp); ok {
			return envCandidate{value: plainDir + name}, true
		}
		return envCandidate{value: plainDir + ".env", guess: true}, true
	}
	// The directory holds a wildcard or a dynamic part. A plain prefix ahead
	// of it bounds where the glob can reach: outside the root, and not
	// holding it, it cannot name a file in the root.
	if dir[0].kind == 'a' {
		return envCandidate{value: ".env", unknownDir: true}, true
	}
	prefix := ""
	for _, t := range dir {
		if t.kind != 'c' {
			break
		}
		prefix += string(t.ch)
	}
	if i := strings.LastIndexByte(prefix, '/'); i >= 0 {
		prefix = prefix[:i+1]
	} else {
		prefix = ""
	}
	base := shellPath(prefix)
	if !filepath.IsAbs(base) {
		if !s.known {
			return envCandidate{value: ".env", unknownDir: true}, true
		}
		base = filepath.Join(s.logical, base)
	}
	base = filepath.Clean(base)
	if !lexicallyWithin(c.root, base) && !lexicallyWithin(base, c.root) {
		return envCandidate{}, false
	}
	return envCandidate{value: ".env", unknownDir: true}, true
}

// envComponent reports whether a last path component could expand to an
// environment file name: spelled out, it must be one (tools.EnvFileName);
// with a wildcard or a dynamic part it must start with a plain dot and be
// able to match .env or a name starting .env. (a template such a pattern
// may also match is not told apart: the safe side).
func envComponent(comp []globTok) bool {
	if text, ok := plainText(comp); ok {
		return tools.EnvFileName(text)
	}
	if len(comp) == 0 || comp[0].kind != 'c' || comp[0].ch != '.' {
		return false
	}
	return globMatches(comp, []rune(".env"), false) || globMatches(comp, []rune(".env."), true)
}

// globMatches reports whether the tokens match s (prefix: match a string
// that starts with s), letter case folded as the file names are. Dynamic
// parts count as *, which here may also cross a /.
func globMatches(p []globTok, s []rune, prefix bool) bool {
	n := len(s)
	cur := make([]bool, n+1)
	cur[0] = true
	if prefix && n == 0 {
		return true
	}
	for _, t := range p {
		next := make([]bool, n+1)
		for j := 0; j <= n; j++ {
			switch t.kind {
			case '*', 'a':
				next[j] = cur[j] || (j > 0 && next[j-1])
			case '?':
				next[j] = j > 0 && cur[j-1]
			default:
				next[j] = j > 0 && cur[j-1] && unicode.ToLower(t.ch) == unicode.ToLower(s[j-1])
			}
		}
		cur = next
		if prefix && cur[n] {
			return true
		}
	}
	return cur[n]
}

// plainText is the text of tokens that hold no wildcard or dynamic part.
func plainText(toks []globTok) (string, bool) {
	var b strings.Builder
	for _, t := range toks {
		if t.kind != 'c' {
			return "", false
		}
		b.WriteRune(t.ch)
	}
	return b.String(), true
}

// envTokens reads word into tokens: unquoted text with its wildcards, escapes
// and brace syntax; quoted text as plain runes; every expansion as a dynamic
// part. A leading ~ or ~/ is home (its directory then is plain text); ~user
// is not known (dynamic).
func (c *protectCheck) envTokens(w shellparse.Word) ([]globTok, bool) {
	var toks []globTok
	lit := func(text string) {
		for _, r := range text {
			toks = append(toks, globTok{kind: 'c', ch: r})
		}
	}
	for i, p := range w.Parts {
		switch p.Kind {
		case shellparse.PartLit:
			v := p.Value
			if i == 0 && strings.HasPrefix(v, "~") {
				end := strings.IndexByte(v, '/')
				if end < 0 {
					end = len(v)
				}
				if end == 1 {
					c.prepare()
					if c.home == "" {
						return nil, false
					}
					lit(c.home)
				} else {
					toks = append(toks, globTok{kind: 'a'})
				}
				v = v[end:]
			}
			toks = append(toks, unquotedTokens(v)...)
		case shellparse.PartSingleQuoted:
			lit(p.Value)
		case shellparse.PartDoubleQuoted:
			for _, inner := range p.Parts {
				if inner.Kind == shellparse.PartLit {
					lit(inner.Value)
				} else {
					toks = append(toks, globTok{kind: 'a'})
				}
			}
		default:
			toks = append(toks, globTok{kind: 'a'})
		}
	}
	return toks, len(toks) > 0
}

// unquotedTokens reads unquoted text: \x is x, * and ? and a closed bracket
// expression are wildcards, { , } are brace syntax (expandBraces).
func unquotedTokens(v string) []globTok {
	var out []globTok
	runes := []rune(v)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch r {
		case '\\':
			if i+1 < len(runes) {
				i++
				out = append(out, globTok{kind: 'c', ch: runes[i]})
			}
		case '*':
			out = append(out, globTok{kind: '*'})
		case '?':
			out = append(out, globTok{kind: '?'})
		case '[':
			end := i + 1
			if end < len(runes) && (runes[end] == '!' || runes[end] == '^') {
				end++
			}
			if end < len(runes) && runes[end] == ']' {
				end++
			}
			for end < len(runes) && runes[end] != ']' {
				end++
			}
			if end < len(runes) {
				out = append(out, globTok{kind: '?'})
				i = end
			} else {
				out = append(out, globTok{kind: 'c', ch: r})
			}
		case '{', ',', '}':
			out = append(out, globTok{kind: byte(r)})
		default:
			out = append(out, globTok{kind: 'c', ch: r})
		}
	}
	return out
}

// expandBraces is every word a brace list ({a,b}) makes of toks, at most
// maxEnvExpansions (past that, one word that could be anything starting with
// a dot: the safe side). Brace syntax that forms no list is plain text.
func expandBraces(toks []globTok) [][]globTok {
	out, ok := braceWords(toks, maxEnvExpansions)
	if !ok {
		return [][]globTok{{{kind: 'c', ch: '.'}, {kind: 'a'}}}
	}
	return out
}

func braceWords(toks []globTok, budget int) ([][]globTok, bool) {
	open, closeAt, commas := -1, -1, []int(nil)
	for i, t := range toks {
		if t.kind != '{' {
			continue
		}
		depth, cs := 0, []int(nil)
		for j := i; j < len(toks); j++ {
			switch toks[j].kind {
			case '{':
				depth++
			case '}':
				depth--
			case ',':
				if depth == 1 {
					cs = append(cs, j)
				}
			}
			if depth == 0 {
				if len(cs) > 0 {
					open, closeAt, commas = i, j, cs
				}
				break
			}
		}
		if open >= 0 {
			break
		}
	}
	if open < 0 {
		plain := make([]globTok, len(toks))
		for i, t := range toks {
			if t.kind == '{' || t.kind == ',' || t.kind == '}' {
				t = globTok{kind: 'c', ch: rune(t.kind)}
			}
			plain[i] = t
		}
		return [][]globTok{plain}, true
	}
	var out [][]globTok
	bounds := append(append([]int{open}, commas...), closeAt)
	for k := 0; k+1 < len(bounds); k++ {
		word := append(append(append([]globTok(nil), toks[:open]...), toks[bounds[k]+1:bounds[k+1]]...), toks[closeAt+1:]...)
		more, ok := braceWords(word, budget-len(out))
		if !ok {
			return nil, false
		}
		out = append(out, more...)
		if len(out) > budget {
			return nil, false
		}
	}
	return out, true
}
