package lsp

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Lang is a language the pool serves.
type Lang string

const (
	LangGo Lang = "go"
	LangTS Lang = "typescript"
)

// LangFor maps a file name to its language and LSP language id. ok is false
// for every other file type.
func LangFor(path string) (lang Lang, languageID string, ok bool) {
	dot := strings.LastIndexByte(path, '.')
	if dot < 0 {
		return "", "", false
	}
	switch strings.ToLower(path[dot:]) {
	case ".go":
		return LangGo, "go", true
	case ".ts", ".mts", ".cts":
		return LangTS, "typescript", true
	case ".tsx":
		return LangTS, "typescriptreact", true
	case ".js", ".mjs", ".cjs":
		return LangTS, "javascript", true
	case ".jsx":
		return LangTS, "javascriptreact", true
	}
	return "", "", false
}

// ErrSymbolNotOnLine: the name is not on that line (or only inside another
// name).
var ErrSymbolNotOnLine = errors.New("lsp: symbol not on the line")

// Position is a zero-based LSP position; Character counts UTF-16 code units.
type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

// Locate finds symbol on the 1-based line of text and returns where the first
// whole-word occurrence starts, with the column in UTF-16 units. The model
// never counts columns; this does.
func Locate(text string, line int, symbol string) (Position, error) {
	if symbol == "" {
		return Position{}, errors.New("lsp: symbol is empty")
	}
	if line < 1 {
		return Position{}, fmt.Errorf("lsp: line %d: lines start at 1", line)
	}
	lines := strings.Split(text, "\n")
	if line > len(lines) {
		return Position{}, fmt.Errorf("lsp: line %d: the file has %d lines", line, len(lines))
	}
	l := strings.TrimSuffix(lines[line-1], "\r")
	from := 0
	inside := false
	for {
		i := strings.Index(l[from:], symbol)
		if i < 0 {
			break
		}
		start := from + i
		end := start + len(symbol)
		if wordEdge(l, start, end, symbol) {
			return Position{Line: line - 1, Character: utf16Len(l[:start])}, nil
		}
		inside = true
		from = start + 1
		for from < len(l) && !utf8.RuneStart(l[from]) {
			from++
		}
	}
	if inside {
		return Position{}, fmt.Errorf("%w: %q on line %d only appears inside a longer name", ErrSymbolNotOnLine, symbol, line)
	}
	return Position{}, fmt.Errorf("%w: %q is not on line %d", ErrSymbolNotOnLine, symbol, line)
}

// wordEdge: the match does not continue a longer identifier on either side
// (checked only where the symbol itself starts or ends with a word character).
func wordEdge(l string, start, end int, symbol string) bool {
	first, _ := utf8.DecodeRuneInString(symbol)
	last, _ := utf8.DecodeLastRuneInString(symbol)
	if isWordRune(first) && start > 0 {
		if r, _ := utf8.DecodeLastRuneInString(l[:start]); isWordRune(r) {
			return false
		}
	}
	if isWordRune(last) && end < len(l) {
		if r, _ := utf8.DecodeRuneInString(l[end:]); isWordRune(r) {
			return false
		}
	}
	return true
}

func isWordRune(r rune) bool {
	return r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}
