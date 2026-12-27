// Package ollama adapts a local Ollama server to harness.Provider.
//
// First adapter written, and deliberately so: it runs on this machine, costs
// nothing and has no quota, which means the loop itself can be iterated on
// hundreds of times without spending anything. Amadeus#15 chose Ollama for the
// same reason.
//
// Wire format was captured live on 2026-09-02 against Ollama 0.33.1 with
// qwen3:8b, not assumed - the fixtures under testdata/ are those exact bytes.
// Two findings that shaped this code:
//
//   - tool_calls[].function.arguments is a JSON OBJECT here, not the JSON
//     string OpenAI-compatible APIs use. It maps straight to json.RawMessage
//     with no unquoting step.
//   - Reasoning arrives in its own `message.thinking` field, separate from
//     `content`. That is new: Amadeus#18 (Adım 3) found qwen3 streaming raw
//     chain-of-thought as if it were the answer, and worked around it with
//     `--hidethinking` on the CLI path. The HTTP API has no such problem, so
//     thinking becomes a first-class event instead of something to suppress.
package ollama

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"amadeus/internal/harness"
	"amadeus/internal/redact"
)

// DefaultBaseURL is where a local Ollama listens.
const DefaultBaseURL = "http://localhost:11434"

// defaultTimeout is generous because a local model on a laptop is slow, and a
// long generation is normal rather than a symptom. The loop's own context
// cancels earlier when the caller wants it to.
const defaultTimeout = 10 * time.Minute

// Provider talks to one Ollama server.
type Provider struct {
	baseURL string
	client  *http.Client
	// A pointer distinguishes an explicit false from the true default.
	think *bool
	// numCtx is the user's num_ctx setting (WithNumCtx), 0 automatic;
	// modelNumCtx a setting for one model (WithModelNumCtx), over it.
	numCtx      int
	modelNumCtx map[string]int
	// session fixes num_ctx per conversation (WithSession); "" none.
	session string
}

// WithNumCtx is the user's num_ctx setting for every model of this server
// (K1); 0 or less is automatic. Every request carries options.num_ctx, with
// the value EffectiveNumCtx decides from it: the server then loads the model
// with that context length instead of its own default (4096 on most laptops),
// which a tool-carrying request does not fit in.
func WithNumCtx(n int) Option {
	return func(p *Provider) {
		if n > 0 {
			p.numCtx = n
		}
	}
}

// WithModelNumCtx is a num_ctx setting for model alone, over WithNumCtx: the
// window the user stated for it as the compaction model (H3.2a), so its
// summaries and a session on the same model ask the server for the same
// length (a different one reloads the model). 0 or less sets nothing.
func WithModelNumCtx(model string, n int) Option {
	return func(p *Provider) {
		if n <= 0 || model == "" {
			return
		}
		if p.modelNumCtx == nil {
			p.modelNumCtx = map[string]int{}
		}
		p.modelNumCtx[model] = n
	}
}

// WithSession names the session (conversation) this Provider serves: the
// num_ctx and window its first request decides hold for the session's
// lifetime (SessionNumCtx), whatever the settings are later. "" fixes
// nothing: each request decides.
func WithSession(id string) Option {
	return func(p *Provider) { p.session = id }
}

// setting is the user's num_ctx setting for model; 0 automatic.
func (p *Provider) setting(model string) int {
	if n, ok := p.modelNumCtx[model]; ok {
		return n
	}
	return p.numCtx
}

// loaded is the num_ctx this Provider's requests for model carry and
// whether it is known rather than the fallback (SessionNumCtx).
func (p *Provider) loaded(ctx context.Context, model string) (int, bool) {
	return SessionNumCtx(ctx, p.client, p.session, p.baseURL, model, p.setting(model))
}

// NumCtx is the num_ctx this Provider's requests for model carry.
func (p *Provider) NumCtx(ctx context.Context, model string) int {
	n, _ := p.loaded(ctx, model)
	return n
}

// ContextWindow implements harness.ContextWindower: the window a request for
// model is served with is the num_ctx it carries, not the longest context the
// model supports, so compaction is triggered against that. 0 (unknown) when
// that num_ctx is the fallback, a guess (LoadedNumCtx).
func (p *Provider) ContextWindow(model string) int {
	n, known := p.loaded(context.Background(), model)
	if !known {
		return 0
	}
	return n
}

// Option configures a Provider.
type Option func(*Provider)

// WithBaseURL overrides DefaultBaseURL - a remote Ollama, or a proxy.
func WithBaseURL(u string) Option {
	return func(p *Provider) {
		if u != "" {
			p.baseURL = strings.TrimRight(u, "/")
		}
	}
}

// WithHTTPClient overrides the default client, mainly for tests.
func WithHTTPClient(c *http.Client) Option {
	return func(p *Provider) {
		if c != nil {
			p.client = c
		}
	}
}

// WithThinking explicitly toggles the server's separate reasoning stream.
func WithThinking(on bool) Option { return func(p *Provider) { p.think = &on } }

// New builds a Provider.
func New(opts ...Option) *Provider {
	think := true
	p := &Provider{
		baseURL: DefaultBaseURL,
		client:  &http.Client{Timeout: defaultTimeout},
		think:   &think,
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// AdapterName identifies this adapter in harness.ProviderInfo and the request
// log. Named after the wire API (POST /api/chat), not a brand.
const AdapterName = "ollama-chat"

// Describe states what this Provider does, as configured.
//
// Evidence for each value is the code in this file:
//   - Tools: buildRequest sends req.Tools and readStream parses
//     message.tool_calls.
//   - SystemPrompt: buildRequest prepends req.System as a role=system message.
//   - Images: buildRequest attaches req.Images to the last user message (or a
//     new one when there is none).
//   - ToolResultImages: buildRequest follows a run of tool results whose
//     Message.Media it can read (req.Media) with one derived user message
//     carrying those images (toolImagesMessage).
//   - UserImages: buildRequest puts a user message's Message.Media in that
//     message's images.
//   - Thinking: readStream emits EventThinking for message.thinking, and the
//     request asks for it (think) unless WithThinking(false) turned it off.
//   - CacheUsage: false; only prompt_eval_count/eval_count are read.
//   - ReportsCost: false; readStream leaves CostUSD nil.
//   - RetryAfter: Complete wraps every non-200 in harness.HTTPError.
//   - TransientStreamErrors: false; an in-stream error is always
//     harness.Permanent.
func (p *Provider) Describe() harness.ProviderInfo {
	return harness.ProviderInfo{
		Name: AdapterName,
		Capabilities: harness.Capabilities{
			Tools:                 true,
			SystemPrompt:          true,
			Images:                true,
			ToolResultImages:      true,
			UserImages:            true,
			Thinking:              p.think != nil && *p.think,
			CacheUsage:            false,
			ReportsCost:           false,
			RetryAfter:            true,
			TransientStreamErrors: false,
		},
	}
}

// --- wire types, mirroring what was captured live ---

type wireRequest struct {
	Model    string        `json:"model"`
	Messages []wireMessage `json:"messages"`
	Tools    []wireTool    `json:"tools,omitempty"`
	Stream   bool          `json:"stream"`
	Think    *bool         `json:"think,omitempty"`
	Options  *wireOptions  `json:"options,omitempty"`
}

type wireOptions struct {
	NumPredict int `json:"num_predict,omitempty"`
	// NumCtx is the context length the server loads the model with
	// (Provider.NumCtx); set by Complete on every request.
	NumCtx int `json:"num_ctx,omitempty"`
}

type wireMessage struct {
	Role      string         `json:"role"`
	Content   string         `json:"content"`
	Images    []string       `json:"images,omitempty"`
	Thinking  string         `json:"thinking,omitempty"`
	ToolCalls []wireToolCall `json:"tool_calls,omitempty"`
	// ToolName identifies which tool a role="tool" message answers. Verified
	// live: the model reads the result correctly with this field set.
	ToolName string `json:"tool_name,omitempty"`
}

type wireToolCall struct {
	ID       string `json:"id"`
	Function struct {
		Index int    `json:"index"`
		Name  string `json:"name"`
		// Arguments is an object, not a string - see the package doc.
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type wireTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

type wireChunk struct {
	Model      string      `json:"model"`
	Message    wireMessage `json:"message"`
	Done       bool        `json:"done"`
	DoneReason string      `json:"done_reason"`
	// Token counts arrive only on the final chunk.
	PromptEvalCount int `json:"prompt_eval_count"`
	EvalCount       int `json:"eval_count"`
	// Error is set when the server rejects the request mid-stream.
	Error string `json:"error"`
}

// Complete runs one turn against the Ollama server.
func (p *Provider) Complete(ctx context.Context, req harness.ProviderRequest, onEvent func(harness.ProviderEvent)) (harness.ProviderResult, error) {
	if onEvent == nil {
		onEvent = func(harness.ProviderEvent) {}
	}
	if req.Model == "" {
		return harness.ProviderResult{}, fmt.Errorf("ollama: model belirtilmedi")
	}

	wire := p.buildRequest(req)
	p.fitCapabilities(ctx, &wire)
	if wire.Options == nil {
		wire.Options = &wireOptions{}
	}
	wire.Options.NumCtx = p.NumCtx(ctx, req.Model)
	body, err := json.Marshal(wire)
	if err != nil {
		return harness.ProviderResult{}, fmt.Errorf("ollama: istek hazırlanamadı: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/api/chat", bytes.NewReader(body))
	if err != nil {
		return harness.ProviderResult{}, fmt.Errorf("ollama: istek oluşturulamadı: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return harness.ProviderResult{}, harness.TransportError(ctx, fmt.Errorf("ollama: sunucuya ulaşılamadı: %w", harness.WithoutURL(err)))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// Ollama puts a plain message in the body; passing it through is more
		// useful than a bare status code (a missing model reads as
		// "model 'x' not found, try pulling it first").
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, redact.ErrorBodyLimit))
		return harness.ProviderResult{}, harness.HTTPError(resp.StatusCode, resp.Header,
			fmt.Errorf("ollama: HTTP %d: %s", resp.StatusCode, redact.ErrorText(string(snippet))))
	}

	return p.readStream(ctx, resp.Body, onEvent)
}

// readStream consumes the newline-delimited JSON chunks.
func (p *Provider) readStream(ctx context.Context, r io.Reader, onEvent func(harness.ProviderEvent)) (harness.ProviderResult, error) {
	var (
		result  harness.ProviderResult
		content strings.Builder
		calls   []harness.ToolCall
		// cutOff: the final chunk's done_reason was "length".
		cutOff bool
	)

	sc := bufio.NewScanner(r)
	// A single chunk stays small, but a long thinking stream can produce many
	// of them; the default 64KB limit is enough per line, raised here only to
	// tolerate an unusually large tool-call payload.
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] == '#' {
			continue // blank, or a fixture's provenance comment
		}

		var chunk wireChunk
		if err := json.Unmarshal(line, &chunk); err != nil {
			// A malformed line is skipped rather than fatal - the same
			// tolerance the CLI parsers landed on in Amadeus#18 after finding
			// raw ERROR lines leaking into codex's stdout.
			continue
		}
		if chunk.Error != "" {
			// Ollama's in-stream errors are free text with no code (a model
			// that failed to load, a template error); none is known to be
			// worth resending, so they stay final.
			return result, harness.Permanent("stream_error", fmt.Errorf("ollama: %s", redact.MediaData(chunk.Error)))
		}

		if chunk.Message.Thinking != "" {
			onEvent(harness.ProviderEvent{Type: harness.EventThinking, Delta: chunk.Message.Thinking})
		}
		if chunk.Message.Content != "" {
			content.WriteString(chunk.Message.Content)
			onEvent(harness.ProviderEvent{Type: harness.EventText, Delta: chunk.Message.Content})
		}
		for _, tc := range chunk.Message.ToolCalls {
			call := harness.ToolCall{
				ID:    tc.ID,
				Name:  tc.Function.Name,
				Input: tc.Function.Arguments,
			}
			if call.ID == "" {
				// Ollama does generate ids (call_xxxxxxxx, captured live), but
				// an id is what links a result back to its call, so it must
				// never be empty.
				call.ID = fmt.Sprintf("call_%d", len(calls)+1)
			}
			if len(call.Input) == 0 {
				call.Input = json.RawMessage("{}")
			}
			calls = append(calls, call)
			onEvent(harness.ProviderEvent{
				Type: harness.EventToolUse, ToolID: call.ID, ToolName: call.Name, Input: call.Input,
			})
		}

		if chunk.Done {
			result.InputTokens = chunk.PromptEvalCount
			result.OutputTokens = chunk.EvalCount
			cutOff = chunk.DoneReason == "length"
			break
		}
	}
	if err := sc.Err(); err != nil {
		return result, harness.StreamError(ctx, fmt.Errorf("ollama: akış okunamadı: %w", harness.WithoutAddress(err)))
	}

	result.Content = content.String()
	result.ToolCalls = calls
	// Ollama reports done_reason "stop" even when it emitted tool calls, so
	// the stop reason is derived from what actually arrived rather than from
	// the field - the loop's decision to continue hinges on this.
	if len(calls) > 0 {
		result.StopReason = harness.StopToolUse
	} else {
		result.StopReason = harness.StopEndTurn
	}
	// done_reason "length" (num_predict reached) is reported only for a
	// compaction summarizer's request, which refuses a cut summary - tool
	// calls in it or not; every other request keeps the stop reason it
	// always had.
	if cutOff && harness.IsSummarizerRequest(ctx) {
		result.StopReason = harness.StopMaxTokens
	}
	// CostUSD stays nil: a local model has no per-token price, and reporting
	// zero would be a claim rather than an absence.
	return result, nil
}

// buildRequest is the request for req without options.num_ctx, which Complete
// adds (it may take a request to /api/show).
func (p *Provider) buildRequest(req harness.ProviderRequest) wireRequest {
	out := wireRequest{Model: req.Model, Stream: true, Think: p.think}
	if req.MaxTokens > 0 {
		out.Options = &wireOptions{NumPredict: req.MaxTokens}
	}
	if req.System != "" {
		out.Messages = append(out.Messages, wireMessage{Role: "system", Content: req.System})
	}
	// userIndex is the last user message the conversation itself holds
	// (not a derived one), where req.Images go.
	userIndex := -1
	var pending []harness.MediaPart
	flush := func() {
		if len(pending) > 0 {
			out.Messages = append(out.Messages, toolImagesMessage(pending))
			pending = nil
		}
	}
	for _, m := range req.Messages {
		if m.Role != harness.RoleTool {
			flush()
		}
		wm := toWireMessage(m)
		switch {
		case m.Role == harness.RoleTool:
			parts, missing := harness.ResolveMedia(req.Media, m)
			wm.Content = harness.WithPlaceholders(m.Content, missing)
			pending = append(pending, parts...)
		case m.Role == harness.RoleUser && len(m.Media) > 0:
			// Images a person attached (H3.6b) go on their own message,
			// the field Ollama documents for a user message's images.
			parts, missing := harness.ResolveMedia(req.Media, m)
			wm.Content = harness.WithPlaceholders(m.Content, missing)
			for _, p := range parts {
				wm.Images = append(wm.Images, base64.StdEncoding.EncodeToString(p.Data))
			}
		}
		out.Messages = append(out.Messages, wm)
		if m.Role == harness.RoleUser {
			userIndex = len(out.Messages) - 1
		}
	}
	flush()
	if len(req.Images) > 0 {
		if userIndex < 0 {
			out.Messages = append(out.Messages, wireMessage{Role: harness.RoleUser, Images: append([]string(nil), req.Images...)})
		} else {
			// After the message's own images, if it has any (the CLI path
			// that sets req.Images never puts Media on a message).
			out.Messages[userIndex].Images = append(append([]string(nil), out.Messages[userIndex].Images...), req.Images...)
		}
	}
	for _, t := range req.Tools {
		var wt wireTool
		wt.Type = "function"
		wt.Function.Name = t.Name
		wt.Function.Description = t.Description
		wt.Function.Parameters = t.Parameters
		out.Tools = append(out.Tools, wt)
	}
	return out
}

// toolImagesIntro opens the derived user message that carries tool result
// images. Fixed text: the message is rebuilt on every request and must come
// out byte for byte the same (prompt prefix).
const toolImagesIntro = "[Amadeus: yukarıdaki araç sonuçlarının görselleri, sırayla:"

// toolImagesMessage is the user message that carries the images of one run of
// consecutive tool results (H2.9a-2). Ollama documents images on a message
// but only shows them on user messages, never on a tool message; Chat
// Completions-style APIs refuse anything but text in a tool message. So the
// tool messages stay text and, right after the last of them (results are
// never split), one user message follows with every image of the run in
// order, named in its text. It is never saved: derived from the stored
// messages on every request, the same way each time.
func toolImagesMessage(parts []harness.MediaPart) wireMessage {
	var b strings.Builder
	b.WriteString(toolImagesIntro)
	images := make([]string, 0, len(parts))
	for i, p := range parts {
		name := p.Ref.CleanName()
		if name == "" {
			name = "görsel"
		}
		fmt.Fprintf(&b, "\n%d. %s %dx%d", i+1, name, p.Ref.Width, p.Ref.Height)
		images = append(images, base64.StdEncoding.EncodeToString(p.Data))
	}
	b.WriteString("]")
	return wireMessage{Role: harness.RoleUser, Content: b.String(), Images: images}
}

func toWireMessage(m harness.Message) wireMessage {
	out := wireMessage{Role: m.Role, Content: m.Content}
	switch m.Role {
	case harness.RoleTool:
		out.ToolName = m.ToolName
	case harness.RoleAssistant:
		for _, c := range m.ToolCalls {
			var wc wireToolCall
			wc.ID = c.ID
			wc.Function.Name = c.Name
			wc.Function.Arguments = c.Input
			out.ToolCalls = append(out.ToolCalls, wc)
		}
	}
	return out
}
