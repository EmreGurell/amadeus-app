package openaicompat

import (
	"context"

	"amadeus/internal/harness"
)

// A prompt cut in silence (H3.3 finding): Ollama's /v1 takes no num_ctx, and a
// prompt longer than the context the model was loaded with is shortened by the
// server, which then answers 200. The only trace is that fewer tokens were read
// than were sent.

const (
	// A token is rarely more than 5 bytes of text (English prose is about 4.5,
	// Turkish, code and JSON less), so bytes/cutBytesPerToken is a floor of
	// what was sent, and a server that counted fewer than bytes/cutBytesPerRead
	// cannot have read it all.
	cutBytesPerToken = 5
	cutBytesPerRead  = 8
	// cutMinBytes: below this no server's context is too small.
	cutMinBytes = 8 << 10
)

// CutNoticeTR is the notice; the hint follows it. A fixed text, so that the
// desktop can show its translation (en-services.ts).
const CutNoticeTR = "Konuşma modelin belleğine sığmadı; sunucu bir kısmını atladı, yanıt eksik bilgiyle yazılmış olabilir."

// WithCutNotice: loaded reports the context (tokens) the server loaded model
// with, 0 when unknown. After an answer to a prompt that cannot have fitted,
// the person gets one notice with the hint of WithContextHint. The registry
// sets both for an endpoint that may be an Ollama server.
func WithCutNotice(loaded func(ctx context.Context, model string) int) Option {
	return func(p *Provider) { p.loadedContext = loaded }
}

func (p *Provider) noticeCut(ctx context.Context, req harness.ProviderRequest, res harness.ProviderResult, onEvent func(harness.ProviderEvent)) {
	if p.loadedContext == nil || p.contextHint == nil || harness.IsCompactionRequest(ctx) {
		return
	}
	size := promptBytes(req)
	if size < cutMinBytes {
		return
	}
	p.mu.Lock()
	said := p.cutSaid
	p.mu.Unlock()
	if said {
		return
	}
	window := p.loadedContext(ctx, req.Model)
	read := res.InputTokens + res.CacheReadInputTokens
	overWindow := window > 0 && size/cutBytesPerToken > window
	tooFew := read > 0 && size/cutBytesPerRead > read
	if !overWindow && !tooFew {
		return
	}
	// Empty: not an Ollama server, whose counts mean something else.
	hint := p.contextHint(ctx)
	if hint == "" {
		return
	}
	p.mu.Lock()
	said, p.cutSaid = p.cutSaid, true
	p.mu.Unlock()
	if said {
		return
	}
	onEvent(harness.ProviderEvent{Type: harness.EventNotice, Delta: CutNoticeTR + " " + hint})
}

// promptBytes is the text a request carries; images are not counted.
func promptBytes(req harness.ProviderRequest) int {
	n := len(req.System)
	for _, m := range req.Messages {
		n += len(m.Content)
		for _, c := range m.ToolCalls {
			n += len(c.Name) + len(c.Input)
		}
	}
	for _, t := range req.Tools {
		n += len(t.Name) + len(t.Description) + len(t.Parameters)
	}
	return n
}
