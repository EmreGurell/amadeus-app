package harness

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// ContextWindower is implemented by adapters that know how large a model's
// context window is (H2.7a). Separate from Describer and Capabilities on
// purpose: the window is a fact about the model, not about the adapter's code,
// and it is answered per model name. 0 means "not known" - never a guess.
type ContextWindower interface {
	ContextWindow(model string) int
}

// ToolRefuser is implemented by adapters whose server refuses a request with
// tools for some models: a session on such a model has no tools at all, in its
// requests and in the size they are counted at. false: it takes them, or
// nobody knows.
type ToolRefuser interface {
	RefusesTools(ctx context.Context, model string) bool
}

// WithContextWindow sets the model's context window in tokens explicitly,
// overriding whatever the adapter knows. <= 0 leaves the adapter's answer.
func WithContextWindow(tokens int) Option {
	return func(l *Loop) {
		if tokens > 0 {
			l.contextWindow = tokens
		}
	}
}

// WithContextWindowFunc is WithContextWindow asked late: f runs when a Run
// starts, not when the Loop is built, because its answer may take a request
// (the provider's own model list, H3.1b). <= 0 leaves the adapter's answer. f
// caches for itself; an answer that failed once is asked again next Run.
func WithContextWindowFunc(f func() int) Option {
	return func(l *Loop) { l.contextWindowFn = f }
}

// window resolves the context window, in order: the explicit override, the
// late answer, the adapter's own table, 0 (unknown). With 0 only the reactive
// path compacts.
func (l *Loop) window() int {
	if l.contextWindow > 0 {
		return l.contextWindow
	}
	if l.contextWindowFn != nil {
		if n := l.contextWindowFn(); n > 0 {
			return n
		}
	}
	if cw, ok := l.provider.(ContextWindower); ok {
		if n := cw.ContextWindow(l.model); n > 0 {
			return n
		}
	}
	return 0
}

// overflowPhrases are the provider texts that say "the prompt does not fit the
// context window". Matched case-insensitively against the error text, which
// every adapter builds from the server's own body. Sources (none re-verified
// against a live server in this slice):
//
//   - Anthropic Messages API: HTTP 400 invalid_request_error
//     "prompt is too long: N tokens > M maximum".
//   - OpenAI Responses API: HTTP 400 code "context_length_exceeded", message
//     "Your input exceeds the context window of this model..."; the same text
//     can arrive on response.failed inside a 200 stream. The older chat API
//     says "This model's maximum context length is N tokens".
//   - Chat Completions backends (H3.1b, from their documentation): the OpenAI
//     wording above (OpenRouter puts error_type "context_length_exceeded"
//     beside it) and Moonshot's "Input token length too long".
//   - Ollama normally truncates silently (no error at all); a server that does
//     refuse says "...exceeds ... context length".
var overflowPhrases = []string{
	"prompt is too long",
	"context_length_exceeded",
	"exceeds the context window",
	"maximum context length",
	"context window exceeded",
	"input token length too long",
}

// IsContextOverflow reports whether err is a provider's "context too long"
// refusal, the one failure compaction can fix. The single place that decides
// it (H2.7a): an HTTP 413 (request too large - Anthropic's request_too_large),
// or an HTTP 400 / in-stream final error whose text carries one of
// overflowPhrases. Any other 400 - a bad max_tokens, an unknown model, an
// oauth token carrying tools - is not an overflow, and neither is a transient
// error: those keep their own handling.
func IsContextOverflow(err error) bool {
	if err == nil {
		return false
	}
	var pe *ProviderError
	if !errors.As(err, &pe) || pe.Transient {
		return false
	}
	if pe.Status == http.StatusRequestEntityTooLarge {
		return true
	}
	if pe.Status != 0 && pe.Status != http.StatusBadRequest {
		return false
	}
	text := strings.ToLower(err.Error())
	for _, p := range overflowPhrases {
		if strings.Contains(text, p) {
			return true
		}
	}
	// "input length exceeds the context length" and similar wordings.
	return strings.Contains(text, "context length") && strings.Contains(text, "exceed")
}
