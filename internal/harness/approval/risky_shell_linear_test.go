package approval

import (
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/shellparse"
)

// budgetEdgeQuoteInputs are commands at the parser's budgets (16384 words or
// MaxInputBytes) that put one quote span, comment or backslash next to every
// few bytes. They are only parsed and classified, never run.
func budgetEdgeQuoteInputs() map[string]string {
	words := func(word string) string {
		return "echo " + strings.Join(repeatStrings(word, shellparse.MaxWords-1), " ")
	}
	concat := func(prefix, unit string) string {
		return prefix + strings.Repeat(unit, (shellparse.MaxInputBytes-len(prefix))/len(unit))
	}
	return map[string]string{
		// A single quote inside each of 16383 double-quoted strings.
		"double-words": words(`"'"`),
		// A backslash inside each of 16383 single-quoted strings.
		"single-words": words(`'\'`),
		// The same, as one word, up to the byte budget.
		"double-concat": concat("echo ", `"'"`),
		"single-concat": concat("echo ", `'\'`),
		// A double quote inside each single-quoted string.
		"single-dquote-concat": concat("echo ", `'"'`),
		// A backslash in each of ~43000 comments.
		"comments": concat("echo\n", "#\\\n"),
	}
}

func repeatStrings(s string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = s
	}
	return out
}

// TestShellSpanScansLinear: compatMask and riskBackslashes ask, for bytes of
// the source, whether they lie in any of a list of spans. Asked span by span
// that is quadratic (16383 quotes x 16383 spans per Blocked call); the work
// must stay within a constant factor of the command length.
func TestShellSpanScansLinear(t *testing.T) {
	for name, command := range budgetEdgeQuoteInputs() {
		t.Run(name, func(t *testing.T) {
			script, err := shellparse.Parse(command)
			if err != nil {
				t.Fatalf("the input must reach the scans: %v", err)
			}
			limit := 4 * len(command)
			var mask workTally
			compatMaskTally(script, &mask)
			if mask.steps > limit {
				t.Errorf("compatMask: %d steps for %d bytes, want <= %d", mask.steps, len(command), limit)
			}
			var backslashes workTally
			riskBackslashesTally(script, &backslashes)
			if backslashes.steps > limit {
				t.Errorf("riskBackslashes: %d steps for %d bytes, want <= %d", backslashes.steps, len(command), limit)
			}
			t.Logf("%d bytes: compatMask %d steps, riskBackslashes %d steps", len(command), mask.steps, backslashes.steps)
		})
	}
}

// TestShellBudgetEdgeDecisions runs the public entry points on the same
// inputs; the expected decisions are the ones recorded before the scans were
// made linear. The step count above is the real guard; the 2 s bound only
// catches a gross regression elsewhere on the path (the quadratic scans took
// about 0.3 s here) without flaking on a loaded machine.
func TestShellBudgetEdgeDecisions(t *testing.T) {
	want := map[string]struct{ risky, onceOnly bool }{
		"double-words":         {risky: false, onceOnly: false},
		"single-words":         {risky: false, onceOnly: true},
		"double-concat":        {risky: true, onceOnly: false},
		"single-concat":        {risky: true, onceOnly: true},
		"single-dquote-concat": {risky: true, onceOnly: false},
		"comments":             {risky: false, onceOnly: true},
	}
	for name, command := range budgetEdgeQuoteInputs() {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			if reason, blocked := Blocked(command); blocked {
				t.Errorf("Blocked: %q", reason)
			}
			if got := RiskyIn(command, t.TempDir(), ""); got != want[name].risky {
				t.Errorf("RiskyIn = %v, want %v", got, want[name].risky)
			}
			req := Classify(call(t, "Bash", map[string]any{"command": command}))
			if got := OnceOnly(req); got != want[name].onceOnly {
				t.Errorf("OnceOnly = %v, want %v", got, want[name].onceOnly)
			}
			if elapsed := time.Since(start); elapsed > budgetTestLimit {
				t.Errorf("took %v", elapsed)
			}
		})
	}
}

// Generous on purpose: a shared machine under the race detector is many times
// slower, and what is being caught grows far past this.
const budgetTestLimit = 10 * time.Second
