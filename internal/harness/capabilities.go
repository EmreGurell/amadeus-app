package harness

// UnknownProvider is the name Describe reports for a Provider that does not
// describe itself (a test fake, an adapter written before H2.1b).
const UnknownProvider = "unknown"

// Capabilities states what one configured adapter actually does with a
// ProviderRequest and what it reports back. Every field is a fact about the
// adapter's code today, not about the model or the vendor's API: a field is
// true only when the adapter sends, parses or emits the thing, and each
// adapter's Describe cites the code that makes it so.
//
// Deliberately absent: anything no adapter does yet. Those are added together
// with the code that does them (H2.9, H3.1), so a true here never promises
// behavior that does not exist. A model's context window is not here either:
// it is a fact about the model, answered per model name by the optional
// ContextWindower (H2.7a).
//
// The loop branches on ToolResultImages (H2.9a-2: an image a tool read is
// stored and referenced only when the adapter can send it) and UserImages
// (PromptImageSupport, H3.6b) only. The other
// values are recorded (Built.Provider, the request log's adapter name) and
// readable.
type Capabilities struct {
	// Tools: ProviderRequest.Tools is sent and the response's tool calls are
	// parsed into ProviderResult.ToolCalls with the credential this adapter
	// was built with.
	Tools bool
	// SystemPrompt: ProviderRequest.System reaches the model.
	SystemPrompt bool
	// Images: ProviderRequest.Images is sent to the model. False means the
	// adapter drops them without error.
	Images bool
	// ToolResultImages: Message.Media is sent with its tool result, bytes
	// read from ProviderRequest.Media (H2.9a-2). Whether the MODEL takes
	// image input is a separate, per-model fact (WithImageInput); both must
	// hold for the loop to give a model an image.
	ToolResultImages bool
	// UserImages: Message.Media on a user message (images a person attached,
	// RunRequest.PromptMedia, H3.6b) is sent with that message, bytes read
	// from ProviderRequest.Media. The loop asks it only for
	// PromptImageSupport; what a request carries is decided as for tool
	// result images (requestMessages).
	UserImages bool
	// Thinking: the adapter emits EventThinking for reasoning the server
	// streams back under this configuration. It does not say the request
	// asks for reasoning: Anthropic and Ollama do ask (and report false when
	// thinking is switched off), the OpenAI adapter only relays a summary if
	// the backend sends one.
	Thinking bool
	// CacheUsage: CacheReadInputTokens / CacheCreationInputTokens are read
	// from the response. False means they are always 0 from this adapter.
	CacheUsage bool
	// PromptCache: the adapter puts prompt-cache breakpoints (cache_control)
	// on the requests it sends. False means it marks nothing; a backend may
	// still cache on its own, which CacheUsage would then show.
	PromptCache bool
	// ReportsCost: the adapter sets ProviderResult.CostUSD itself.
	ReportsCost bool
	// RetryAfter: a non-200 response goes through HTTPError, so the server's
	// Retry-After header reaches the retry policy (H2.10).
	RetryAfter bool
	// TransientStreamErrors: some error events arriving inside a 200 stream
	// are classified as transient and retried. False means every in-stream
	// error is final.
	TransientStreamErrors bool
}

// ProviderInfo names an adapter and what it can do.
type ProviderInfo struct {
	// Name identifies the adapter by the wire API it speaks
	// ("anthropic-messages", "openai-responses", "ollama-chat"), not by the
	// brand an account carries: several brands can share one adapter.
	Name         string
	Capabilities Capabilities
}

// Describer is implemented by adapters that can state what they are. It is
// separate from Provider on purpose: Provider stays a one-method interface
// that a test fake satisfies with a closure.
type Describer interface {
	Describe() ProviderInfo
}

// Describe returns p's self-description, or the UnknownProvider name with no
// capabilities when p does not implement Describer (or is nil).
func Describe(p Provider) ProviderInfo {
	if d, ok := p.(Describer); ok {
		return d.Describe()
	}
	return ProviderInfo{Name: UnknownProvider}
}
