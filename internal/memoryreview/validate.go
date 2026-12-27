package memoryreview

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"amadeus/internal/harness/memory"
	"amadeus/internal/redact"
)

// proposal is an edit that passed the checks, ready to apply.
type proposal struct {
	scope  memory.Scope
	file   memory.File
	action memory.Action
	old    string
	text   string
}

// checker holds what every proposal of one review is judged against.
type checker struct {
	view     memory.View
	haystack []string
	undone   map[string]bool
}

// check judges one proposal against the file as it is now (content). The
// reason it returns is for tests and the log, never for the person.
func (c checker) check(e rawEdit, content string) (proposal, string) {
	scope, ok := c.scopeOf(e.Scope)
	if !ok {
		return proposal{}, "scope"
	}
	file := memory.File(e.File)
	if !hasFile(scope, file) {
		return proposal{}, "file"
	}
	p := proposal{scope: scope, file: file, action: memory.Action(e.Action)}
	switch p.action {
	case memory.ActionAdd, memory.ActionReplace, memory.ActionRemove:
	default:
		return proposal{}, "action"
	}
	if !c.quoted(e.Evidence) {
		return proposal{}, "evidence"
	}
	if p.action != memory.ActionRemove {
		text := strings.TrimSpace(e.Text)
		if reason := checkText(text); reason != "" {
			return proposal{}, reason
		}
		if strings.Contains(foldText(content), foldText(text)) {
			return proposal{}, "exists"
		}
		if c.undone[foldText(text)] {
			return proposal{}, "undone"
		}
		p.text = text
	}
	switch p.action {
	case memory.ActionAdd:
		if e.OldText != "" {
			return proposal{}, "old_text"
		}
	default:
		if reason := checkOldLine(content, e.OldText); reason != "" {
			return proposal{}, reason
		}
		p.old = e.OldText
		if p.action == memory.ActionRemove && c.undone[removalKey(p.old)] {
			return proposal{}, "undone"
		}
		if p.action == memory.ActionReplace && foldText(p.text) == foldText(p.old) {
			return proposal{}, "same"
		}
	}
	return p, ""
}

// scopeOf is the view's writable layer named name. USER and the rest are
// checked by hasFile.
func (c checker) scopeOf(name string) (memory.Scope, bool) {
	for _, sc := range c.view.Scopes() {
		if string(sc.Layer) == name {
			return sc, true
		}
	}
	return memory.Scope{}, false
}

func hasFile(sc memory.Scope, f memory.File) bool {
	for _, have := range sc.Files() {
		if have == f {
			return true
		}
	}
	return false
}

// quoted reports whether evidence is at least MinEvidenceRunes of a person's
// message, word for word (white space made single).
func (c checker) quoted(evidence string) bool {
	q := strings.Join(strings.Fields(evidence), " ")
	if utf8.RuneCountInString(q) < MinEvidenceRunes {
		return false
	}
	for _, h := range c.haystack {
		if strings.Contains(h, q) {
			return true
		}
	}
	return false
}

// checkText is the rules of a line the review writes.
func checkText(text string) string {
	if n := utf8.RuneCountInString(text); n < MinTextRunes || n > MaxTextRunes {
		return "length"
	}
	return checkLine(text)
}

// checkLine: one plain line without a secret.
func checkLine(text string) string {
	for _, r := range text {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return "control"
		}
	}
	if redact.Text(text) != text {
		return "secret"
	}
	return ""
}

// checkOldLine: old must be one whole line of content, not a heading, and
// there exactly once.
func checkOldLine(content, old string) string {
	if strings.TrimSpace(old) == "" || strings.ContainsAny(old, "\r\n") {
		return "old_text"
	}
	if strings.HasPrefix(strings.TrimSpace(old), "#") {
		return "heading"
	}
	if lineCount(content, old) != 1 {
		return "old_text"
	}
	return ""
}
