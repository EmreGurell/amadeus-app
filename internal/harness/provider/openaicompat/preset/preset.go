// Package preset is the one table of the providers the OpenAI compatible
// (Chat Completions) adapter serves (H3.1b): what differs between them, as
// data. Nothing else in Amadeus knows these names; a new provider that speaks
// the same API is a new row.
//
// A leaf package (standard library only), so the account table, the CLI router
// and the adapter registry can all read it without an import cycle.
package preset

import "strings"

// Preset is one provider.
type Preset struct {
	// Name is the account brand.
	Name string
	// BaseURL is the API root "/chat/completions" and "/models" are appended
	// to. Empty: the account's base_url is required.
	BaseURL string
	// KeyRequired: the provider refuses a request without an API key. False
	// also allows a keyless account (a local server).
	KeyRequired bool
	// ReasoningField is the assistant message field an earlier answer's
	// reasoning is sent back in, on every later request. Empty: it is not
	// kept and not sent back.
	ReasoningField string
	// MaxCompletionTokens: the output cap is sent as max_completion_tokens
	// instead of max_tokens.
	MaxCompletionTokens bool
	// EffortStyle is how a chosen reasoning effort goes into the request
	// (H3.6d). EffortNone: the provider documents no such field, and a turn
	// that asks for an effort is refused.
	EffortStyle EffortStyle
}

// EffortStyle names where a request carries the reasoning effort.
type EffortStyle string

const (
	// EffortNone: no effort is ever sent.
	EffortNone EffortStyle = ""
	// EffortReasoningObject: "reasoning": {"effort": "<level>"}.
	EffortReasoningObject EffortStyle = "reasoning-object"
	// EffortTopLevel: "reasoning_effort": "<level>".
	EffortTopLevel EffortStyle = "reasoning_effort"
)

// table's values come from each provider's documentation, read 2026-11-24:
//
//   - openrouter: openrouter.ai/docs/api-reference/overview (base URL; the
//     HTTP-Referer and X-Title headers are optional and not sent) and
//     /docs/use-cases/reasoning-tokens (an assistant message may carry its
//     plain-text "reasoning" back to keep it across turns).
//   - deepseek: api-docs.deepseek.com (base URL) and /guides/thinking_mode:
//     with tools in the request the reasoning_content of every earlier
//     assistant message must come back or the API answers 400; without tools
//     it is ignored.
//   - moonshot: platform.kimi.ai/docs/api/chat (base URL; max_tokens is
//     deprecated for max_completion_tokens) and /docs/guide/use-thinking-models
//     (pass the assistant message back as it came, reasoning_content included).
//   - lmstudio: lmstudio.ai/docs/developer/openai-compat (port 1234, no
//     authentication unless API tokens are switched on). No reasoning rule is
//     documented, so nothing is sent back.
//   - openai-compat: any other server; nothing is assumed about it.
//
// EffortStyle, read 2026-11-28 (H3.6d): OpenRouter takes the effort in its
// reasoning object (openrouter.ai/docs/guides/best-practices/reasoning-tokens);
// DeepSeek (api-docs.deepseek.com/guides/thinking_mode), Moonshot
// (platform.kimi.ai/docs/guide/use-reasoning-effort) and OpenAI's own Chat
// Completions take a top-level reasoning_effort, the form a custom endpoint
// speaking that API is taken to follow. LM Studio's documented Chat
// Completions parameters have no reasoning field. Which levels a model takes
// is never written here: only the provider's own model list says (an endpoint
// whose list says nothing gets no effort offered).
var table = []Preset{
	{Name: "openrouter", BaseURL: "https://openrouter.ai/api/v1", KeyRequired: true, ReasoningField: "reasoning", EffortStyle: EffortReasoningObject},
	{Name: "deepseek", BaseURL: "https://api.deepseek.com", KeyRequired: true, ReasoningField: "reasoning_content", EffortStyle: EffortTopLevel},
	{Name: "moonshot", BaseURL: "https://api.moonshot.ai/v1", KeyRequired: true, ReasoningField: "reasoning_content", MaxCompletionTokens: true, EffortStyle: EffortTopLevel},
	{Name: "lmstudio", BaseURL: "http://localhost:1234/v1"},
	{Name: "openai-compat", EffortStyle: EffortTopLevel},
}

// Named returns the preset called name, ignoring case (as the registry's
// brand lookup does).
func Named(name string) (Preset, bool) {
	for _, p := range table {
		if strings.EqualFold(p.Name, name) {
			return p, true
		}
	}
	return Preset{}, false
}

// All lists the presets in table order.
func All() []Preset { return append([]Preset(nil), table...) }

// Endpoint is the API root for an account whose own base_url is override;
// empty when neither names one.
func (p Preset) Endpoint(override string) string {
	if override = CleanBaseURL(override); override != "" {
		return override
	}
	return p.BaseURL
}

// CleanBaseURL is the one rule for what a user may write as a base URL: the
// API root, with or without a trailing slash, or the full chat address their
// provider's page shows. The root is what comes out.
func CleanBaseURL(u string) string {
	u = strings.TrimRight(strings.TrimSpace(u), "/")
	u = strings.TrimSuffix(u, "/chat/completions")
	return strings.TrimRight(u, "/")
}
