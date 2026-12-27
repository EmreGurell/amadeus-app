package harness

import (
	"testing"

	"amadeus/internal/harness/modelcaps"
)

// mediaCostAnthropic is the Claude profile media_test.go measures the
// cautious one against.
var mediaCostAnthropic = mediaCost{Kind: modelcaps.ImageCostPatch28}

// Pins every row of the image cost table and its name matching across the
// move to the shared model table (H3.1a), as the estimate of a 1568 px square
// (which tells every profile apart that has different figures).
func TestMediaCostTableRowsAndEdges(t *testing.T) {
	const (
		claude   = 3136
		x120     = 2882
		x150     = 3602
		x162     = 3890
		x172     = 4130
		cautious = 5907 // also gpt-4.1-nano's own 2.46
		gpt5     = 630
		gpt4o    = 765
		mini4o   = 25501
		oSeries  = 675
	)
	sq := MediaRef{Width: 1568, Height: 1568}
	for model, want := range map[string]int{
		"gpt-6-astra": x120, "gpt-5.6-sol": x120, "gpt-5.6-terra": x120, "gpt-5.6-luna": x120,
		"gpt-5.5": x120, "gpt-5.4": x120, "gpt-5.4-mini": x120, "gpt-5.4-nano": x120, "gpt-5.2": x120,
		"gpt-5-mini": x120, "gpt-5-nano": x150, "gpt-4.1-mini": x162, "gpt-4.1-nano": cautious, "o4-mini": x172,
		"gpt-5.1": gpt5, "gpt-5": gpt5, "gpt-4o": gpt4o, "gpt-4.1": gpt4o, "gpt-4o-mini": mini4o,
		"o1": oSeries, "o1-pro": oSeries, "o3": oSeries,
		// Suffix after "-": the longest key wins.
		"gpt-5-mini-2025-08-07": x120, "gpt-5-nano-x": x150, "gpt-5-pro": gpt5, "gpt-5-2025-08-07": gpt5,
		"gpt-5.1-codex": gpt5, "gpt-5.5-codex": x120, "gpt-4.1-2025-04-14": gpt4o, "gpt-4.1-mini-2025-04-14": x162,
		"gpt-4o-audio-preview": gpt4o, "gpt-4o-mini-tts": mini4o, "o1-mini": oSeries, "o3-mini": oSeries,
		"o1-pro-2025-03-19": oSeries, "o4-mini-2025-04-16": x172,
		// Not a key and not key + "-".
		"gpt-5.3": cautious, "gpt-5.6": cautious, "gpt-50": cautious, "gpt-5o": cautious, "gpt-4": cautious,
		"gpt-6.2-astra": cautious, "gpt-6-luna": cautious, "o4": cautious, "o3pro": cautious, "gpt-5:latest": cautious,
		// Claude by name anywhere, before any other row.
		"claude": claude, "my-claude-proxy": claude, "gpt-4o-claude": claude, "CLAUDE-OPUS-5": claude,
		"us.anthropic.claude-opus-5-v1": claude, "bedrock/us.anthropic.claude-3": claude,
		// Case, outer space and a routing prefix are ignored; only the last
		// path element counts.
		" GPT-5 ": gpt5, "openai/gpt-4o": gpt4o, "openrouter/OpenAI/GPT-4o-Mini": mini4o,
		"claude/gpt-5": gpt5, "claude/": cautious, "openai/ gpt-5": cautious, "/": cautious, " ": cautious,
		"qwen3:8b": cautious, "llava:7b": cautious,
	} {
		if got := mediaCostFor(model).tokens(sq); got != want {
			t.Errorf("%q = %d, want %d", model, got, want)
		}
	}
	// gpt-4.1-nano's own row and the cautious profile agree on the square;
	// a shape whose tiles bind tells them apart.
	small := MediaRef{Width: 29, Height: 28}
	if got := mediaCostFor("gpt-4.1-nano").tokens(small); got != 3 {
		t.Errorf("gpt-4.1-nano 29x28 = %d, want 3", got)
	}
	if got := mediaCostFor("no-such-model").tokens(small); got != 255 {
		t.Errorf("cautious 29x28 = %d, want 255", got)
	}
	// gpt-4o-audio keeps a cost though it is not known to see: the two
	// answers are separate fields.
}
