package anthropic

import "testing"

// Pins the adapter's window answers across the move to the shared model table
// (H3.1a): the edges of the old prefix table, not only its rows.
func TestContextWindowEdges(t *testing.T) {
	p := New(Credential{Secret: "s"})
	for model, want := range map[string]int{
		// Every row of the old table, bare.
		"claude-opus-4-6": 1_000_000, "claude-opus-4-7": 1_000_000, "claude-opus-4-8": 1_000_000,
		"claude-sonnet-4-6": 1_000_000, "claude-opus-4": 200_000, "claude-sonnet-4": 200_000,
		"claude-haiku-4": 200_000, "claude-3": 200_000, "claude-opus-5": 1_000_000,
		"claude-sonnet-5": 1_000_000, "claude-haiku-5": 1_000_000, "claude-fable-5": 1_000_000,
		"claude-mythos-5": 1_000_000, "claude-": 200_000,
		// Dated ids keep their line's window. Since H3.1d (N61 #6) a prefix
		// is a whole name part: another number is another line, which gets
		// its family's floor.
		"claude-opus-4-6-20260115": 1_000_000, "claude-opus-4-60": 200_000,
		"claude-opus-4-9": 200_000, "claude-sonnet-4-7": 200_000, "claude-sonnet-4-60": 200_000,
		"claude-3-5-sonnet-20241022": 200_000, "claude-opus-50": 200_000, "claude-haiku-5-5-20261001": 1_000_000,
		"claude-opus-6": 200_000, "claude-instant-1.2": 200_000, "claude-opus-4-6@20260115": 1_000_000,
		// Case and outer space folded (H3.1d, N61 #5); no routing prefix.
		"Claude-opus-5": 1_000_000, "CLAUDE-OPUS-5": 1_000_000, " claude-opus-5": 1_000_000, "claude-opus-5 ": 1_000_000,
		"anthropic/claude-opus-5": 0, "claude": 0, "claude_opus": 0, " ": 0,
		// Another vendor's id on this adapter (a proxy) is unknown.
		"gpt-5": 0, "gpt-5.5": 0, "qwen3:8b": 0,
	} {
		if got := p.ContextWindow(model); got != want {
			t.Errorf("ContextWindow(%q) = %d, want %d", model, got, want)
		}
	}
}
