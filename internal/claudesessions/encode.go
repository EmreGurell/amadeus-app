// Package claudesessions reads the chats Claude Code keeps in the terminal
// (~/.claude/projects/<encoded workdir>/<uuid>.jsonl) and copies one into an
// Amadeus account's config directory so `claude --resume` continues it there
// (H8.5a). The terminal's file is only ever read: the copy is a new file under
// a new uuid, and nothing here writes outside the target account's directory.
//
// The file format is not documented and changes with the CLI version, so the
// readers skip what they do not know (unknown line types, unparsable lines, a
// half-written last line) instead of failing.
package claudesessions

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// maxEncodedName is the longest folder name Claude Code writes as is; above
// it the CLI appends a hash we do not know, so such workdirs are refused.
const maxEncodedName = 200

var (
	// ErrWorkdirEmpty: there is no folder to encode.
	ErrWorkdirEmpty = errors.New("claudesessions: empty workdir")
	// ErrWorkdirTooLong: the encoded name would be over 200 characters.
	ErrWorkdirTooLong = errors.New("claudesessions: encoded workdir name is over 200 characters")
	// ErrWorkdirUnverified: a character above U+FFFF (or invalid UTF-8) is in
	// the path; how the CLI counts it was not measured.
	ErrWorkdirUnverified = errors.New("claudesessions: workdir has a character the encoding was not verified for")
)

// EncodeWorkdir is the project folder name Claude Code uses for the real path
// workdir: every character outside [A-Za-z0-9] becomes "-", one per character
// (so "ö" is one "-", not two).
func EncodeWorkdir(workdir string) (string, error) {
	if workdir == "" {
		return "", ErrWorkdirEmpty
	}
	var b strings.Builder
	n := 0
	for _, r := range workdir {
		if r == utf8.RuneError || r > 0xFFFF {
			return "", ErrWorkdirUnverified
		}
		n++
		if n > maxEncodedName {
			return "", ErrWorkdirTooLong
		}
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String(), nil
}
