package modelcaps

import "testing"

// Over Chat Completions ids are routed ("openai/gpt-5"): what follows the
// prefix is looked up, so window, image input and image cost agree (H3.1b).
// The other adapters keep their answers (TestLookupAdapterScope).
func TestLookupOpenAIChatReadsRoutedIDs(t *testing.T) {
	for _, tc := range []struct {
		model  string
		window int
		sees   Support
		cost   ImageCostKind
	}{
		{"openai/gpt-5", 272_000, Yes, ImageCostTiles},
		{"gpt-5.5", 272_000, Yes, ImageCostPatch32},
		{"OpenAI/GPT-4.1", 1_047_576, Yes, ImageCostTiles},
		{"gpt-4o-2024-08-06", 128_000, Yes, ImageCostTiles},
		{"openai/gpt-4o-mini", 0, Yes, ImageCostTiles},
		{"openai/o3", 200_000, Yes, ImageCostTiles},
		{"openai/o3-mini", 0, Unknown, ImageCostTiles},
		{"anthropic/claude-opus-5", 1_000_000, Yes, ImageCostPatch28},
		// A dotted id finds the family's floor, not the exact line.
		{"anthropic/claude-opus-4.6", 200_000, Yes, ImageCostPatch28},
		{"deepseek/deepseek-v4-pro", 1_048_576, No, ImageCostUnknown},
		{"deepseek-flash", 1_048_576, Yes, ImageCostUnknown},
		{"moonshotai/kimi-k3", 1_048_576, Unknown, ImageCostUnknown},
		{"kimi-k2.6", 262_144, Unknown, ImageCostUnknown},
		{"openai/gpt-oss-20b", 0, Unknown, ImageCostUnknown},
		{"qwen3:8b", 0, Unknown, ImageCostUnknown},
	} {
		got := Lookup(Query{OpenAIChat, tc.model})
		if got.ContextWindow != tc.window || got.ImageInput != tc.sees || got.ImageCost.Kind != tc.cost {
			t.Errorf("%s = %+v", tc.model, got)
		}
	}
	// The new rows are this adapter's alone.
	for _, adapter := range []string{"", AnthropicMessages, OpenAIResponses, OllamaChat} {
		for _, model := range []string{"deepseek-flash", "kimi-k3", "gpt-4o", "o3"} {
			if got := Lookup(Query{adapter, model}); got.ContextWindow != 0 || got.Tools != Unknown || got.MaxOutput != 0 {
				t.Errorf("%q %s = %+v", adapter, model, got)
			}
		}
	}
}
