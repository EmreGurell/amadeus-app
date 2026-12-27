package modelcatalog

import "testing"

// Pins the edges of the image input name table across the move to the shared
// model table (H3.1a). Since H3.1d (N61 #6) a family prefix is a whole name
// part: the name ends there or goes on after a separator.
func TestKnownImageInputEdges(t *testing.T) {
	for model, want := range map[string]bool{
		// Family prefixes.
		"claude-": true, "claude-anything": true, "gpt-5.3-codex": true, "o4-mini-x": true, "gpt-5:latest": true,
		"gpt-50": false, "gpt-5o": false, "gpt-4.10": false, "gpt-4o2": false, "o4-minimal": false,
		// Exact or dated only.
		"o1-2024-12-17": true, "o1-pro-2025-03-19": true, "o1-20": true, "o3-2": false, "o1-preview": false,
		"o3-deep-research": false, "o30": false, "o4": false,
		// The astra pattern.
		"gpt-6-astra-2026-10-01": true, "gpt-6.12-astra": true, "gpt-6.-astra": false, "gpt-6.1.2-astra": false,
		"gpt-60-astra": false, "x-gpt-6-astra": false,
		// Case and outer space are ignored, a routing prefix is not.
		" GPT-5.5\t": true, "O3": true, "GPT-6-Astra": true, "openai/gpt-5": false, "anthropic/claude-opus-5": false,
		// Special-purpose variants, anywhere in the name, in any family.
		"gpt-5-audio": false, "gpt-5-search-api": false, "gpt-5-realtime": false, "gpt-4o-transcribe": false,
		"gpt-4o-mini-transcribe": false, "claude-audio-1": false, "o3-2025-tts": false, "gpt-6-astra-realtime": false,
		"GPT-4o-AUDIO-preview": false, "gpt-5audio": false,
		"claude": false, "gpt-4": false, "gpt": false, " ": false,
	} {
		if got := KnownImageInput(model); got != want {
			t.Errorf("KnownImageInput(%q) = %v, want %v", model, got, want)
		}
	}
}
