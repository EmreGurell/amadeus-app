package router

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"amadeus/internal/redact"
)

// A failed CLI run's stderr is the fastest way to find out why it failed -
// the live incident on 2026-09-04 took several rounds to trace because the
// receipt carried nothing but "exit_code": 1.
//
// It is also where a credential is most likely to surface: both CLIs print
// auth diagnostics there. So stderr is masked and capped before it reaches a
// receipt, a log line or a client-visible error event. The masking rules
// themselves live in internal/redact (TASKS.md item 7), so this path and the
// native harness's tool output apply the exact same patterns instead of two
// copies that quietly drift apart.

// maxStderrDiag caps one diagnostic. Long enough for a real CLI error and the
// line or two of context around it, short enough to keep receipts readable
// and to bound what a single failure can copy anywhere.
const maxStderrDiag = 800

const redactedMark = redact.Mark

// stderrDiag turns a CLI's raw stderr into something safe to record: ANSI
// codes stripped, known credential shapes masked, length capped. Returns ""
// for stderr that carries nothing.
func stderrDiag(stderr string) string {
	return stderrDiagWithMask(stderr, nil)
}

// stderrDiagWithMask applies an additional text mask to the raw stderr before
// removing ANSI codes and credential shapes and before the length cap.
func stderrDiagWithMask(stderr string, mask func(string) string) string {
	// Apply the caller's mask to the raw text first: credential redaction can
	// rewrite part of a masked value and break its exact match.
	s := stderr
	if mask != nil {
		s = mask(s)
	}
	s = strings.TrimSpace(redact.Text(s))
	// And again after normalization: ANSI codes inside a value hide it from
	// the first pass.
	if mask != nil {
		s = mask(s)
	}
	if s == "" {
		return ""
	}

	if len(s) > maxStderrDiag {
		cut := maxStderrDiag
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = fmt.Sprintf("%s… [%d bytes total, truncated]", s[:cut], len(s))
	}
	return s
}

// withStderrDiag appends a masked, capped stderr to a diagnostic message,
// leaving the message alone when there was no stderr to add.
func withStderrDiag(msg, stderr string) string {
	return withStderrDiagMask(msg, stderr, nil)
}

func withStderrDiagMask(msg, stderr string, mask func(string) string) string {
	if d := stderrDiagWithMask(stderr, mask); d != "" {
		return msg + ": " + d
	}
	return msg
}
