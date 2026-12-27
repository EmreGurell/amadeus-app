package openai

import "testing"

// Pins the adapter's window answers across the move to the shared model table
// (H3.1a): the edges of the gpt-5 prefix. Since H3.1d (N61 #5, #6) the name
// ends there or goes on after a separator, and case is folded.
func TestContextWindowEdges(t *testing.T) {
	p := New(Credential{AccessToken: "t"})
	for model, want := range map[string]int{
		"gpt-5": 272_000, "gpt-5-mini": 272_000, "gpt-5-nano": 272_000, "gpt-5.1": 272_000,
		"gpt-5.6-sol": 272_000, "gpt-5-2025-08-07": 272_000, "gpt-5-audio": 272_000, "gpt-5:latest": 272_000,
		"gpt-50": 0, "gpt-5o": 0, // another name, not the gpt-5 family
		"gpt-6-astra": 0, "gpt-4.1": 0, "gpt-4o": 0, "o3": 0, "o4-mini": 0, "gpt": 0,
		// Case and outer space folded; a routing prefix is not removed.
		"GPT-5": 272_000, "Gpt-5.5": 272_000, " gpt-5": 272_000, "gpt-5 ": 272_000, "openai/gpt-5": 0,
		// Another vendor's id on this adapter (a proxy) is unknown.
		"claude-opus-5": 0, "claude-": 0, "qwen3:8b": 0, " ": 0,
	} {
		if got := p.ContextWindow(model); got != want {
			t.Errorf("ContextWindow(%q) = %d, want %d", model, got, want)
		}
	}
}
