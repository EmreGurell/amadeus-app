// Package openaicompat adapts the Chat Completions API (POST
// <base>/chat/completions) to harness.Provider (H3.1b): OpenRouter, DeepSeek,
// Moonshot, LM Studio and any other server that speaks it.
//
// One adapter for all of them. What a provider does differently is a field of
// its preset.Preset; no code here looks at which provider it talks to. The
// openai package is not this one: it speaks the Responses API to the ChatGPT
// subscription backend.
//
// Sources, read 2026-11-24: OpenAI's Chat Completions reference (request,
// tool_calls deltas, usage chunk, text-only tool messages) and the providers'
// own documentation (preset's table lists the pages). Ollama's
// OpenAI-compatible endpoint was also measured live that day
// (testdata/ollama_*.sse, live_test.go).
package openaicompat

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"amadeus/internal/harness"
	"amadeus/internal/harness/modelcaps"
	"amadeus/internal/harness/provider/openaicompat/preset"
	"amadeus/internal/redact"
)

// defaultTimeout matches the other adapters: a long generation is normal, and
// the loop's own context cancels earlier.
const defaultTimeout = 10 * time.Minute

// maxErrorText bounds how much of a refusal's body reaches an error message.
const maxErrorText = 2048

// maxErrorBody bounds how much of a refusal's body is read. Well above
// maxErrorText: a body cut short is not JSON anymore (parseRefusal), and some
// servers quote the request in theirs.
const maxErrorBody = 64 << 10

// Provider talks to one Chat Completions endpoint.
type Provider struct {
	preset  preset.Preset
	baseURL string
	key     string
	client  *http.Client

	// effort is the reasoning effort every request of the conversation
	// carries, in the preset's EffortStyle (WithEffort); "" sends none.
	effort string

	// contextHint, when set, is asked for one line to add to a refusal of a
	// prompt too long for the context (WithContextHint).
	contextHint func(context.Context) string
	// noTableWindow, when set and true, makes ContextWindow unknown
	// (WithoutTableWindow).
	noTableWindow func(context.Context) bool

	// loadedContext, when set, is the context the server loaded a model with;
	// 0 unknown or not that kind of server (WithCutNotice).
	loadedContext func(ctx context.Context, model string) int

	mu sync.Mutex
	// cutSaid: the notice was given; once per Provider, not per request.
	cutSaid bool
	// dialect is what this endpoint is known to take; see concede.
	dialect dialect
}

// dialect is the part of a request some endpoints refuse.
type dialect struct {
	// noUsage: stream_options.include_usage is not sent.
	noUsage bool
	// completionTokens: the output cap is max_completion_tokens.
	completionTokens bool
}

// Option configures a Provider.
type Option func(*Provider)

// WithBaseURL overrides the preset's endpoint.
func WithBaseURL(u string) Option {
	return func(p *Provider) { p.baseURL = p.preset.Endpoint(u) }
}

// WithHTTPClient overrides the default client, mainly for tests.
func WithHTTPClient(c *http.Client) Option {
	return func(p *Provider) {
		if c != nil {
			p.client = c
		}
	}
}

// WithEffort makes every request of the conversation carry a reasoning
// effort, where the preset's EffortStyle says (H3.6d); a compaction's summary
// request never does (harness.IsCompactionRequest). A level that is not
// effort-shaped (modelcaps.EffortName), or a preset with no style, sends
// none: whether this model takes level is the caller's to check first
// (engine.Deps.CheckEffort), and the registry refuses both cases.
func WithEffort(level string) Option {
	return func(p *Provider) {
		if p.preset.EffortStyle != preset.EffortNone && modelcaps.EffortName(level) {
			p.effort = level
		}
	}
}

// WithContextHint: f is asked, only after the endpoint refused a request as
// too long for the model's context (contextRefusal), for one line saying how
// to make that context larger on this endpoint; it goes after the refusal's
// text, on its own line. "" adds nothing. Nothing else about the error
// changes (its status, class, retry decision). The registry sets it for an
// endpoint that may be an Ollama server (K1), which takes no num_ctx here.
func WithContextHint(f func(context.Context) string) Option {
	return func(p *Provider) { p.contextHint = f }
}

// WithoutTableWindow: when f reports true, ContextWindow is 0 (unknown)
// instead of the embedded table's window. The registry sets it for an
// endpoint that may be an Ollama server, f reporting whether it is one
// (K1/K5 fix 4): there a model named like a vendor's ("gpt-4o") is a local
// model, served with the server's own context, not with the table's.
func WithoutTableWindow(f func(context.Context) bool) Option {
	return func(p *Provider) { p.noTableWindow = f }
}

// New builds a Provider for one preset. key "" sends no Authorization header
// (a keyless local server).
func New(pre preset.Preset, key string, opts ...Option) *Provider {
	p := &Provider{
		preset:  pre,
		baseURL: pre.BaseURL,
		key:     key,
		client:  &http.Client{Timeout: defaultTimeout},
		dialect: dialect{completionTokens: pre.MaxCompletionTokens},
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// AdapterName identifies this adapter in harness.ProviderInfo and the request
// log. Named after the wire API, not a brand.
const AdapterName = "openai-chat"

// Describe states what this Provider does.
//
// Evidence for each value is the code in this package:
//   - Tools: buildRequest sends req.Tools and stream.delta collects tool_calls.
//   - SystemPrompt: buildRequest opens with a role=system message.
//   - Images: false; req.Images is never read.
//   - ToolResultImages: buildRequest follows a run of tool results whose
//     Message.Media it can read with one derived user message carrying those
//     images (toolImagesMessage).
//   - UserImages: a user message with Message.Media goes as a parts array
//     with image_url data URIs (userMessage).
//   - Thinking: stream.delta emits EventThinking for reasoning_content /
//     reasoning. The request asks for reasoning only with a chosen effort
//     (WithEffort); a model that reasons by default sends it anyway.
//   - CacheUsage: stream.usage reads cached prompt tokens into
//     CacheReadInputTokens. Cache writes stay part of InputTokens.
//   - PromptCache: false; nothing is marked.
//   - ReportsCost: false; CostUSD stays nil.
//   - RetryAfter: every non-200 goes through harness.HTTPError.
//   - TransientStreamErrors: streamError retries the documented transient
//     codes of an in-stream error object.
func (p *Provider) Describe() harness.ProviderInfo {
	return harness.ProviderInfo{
		Name: AdapterName,
		Capabilities: harness.Capabilities{
			Tools:                 true,
			SystemPrompt:          true,
			Images:                false,
			ToolResultImages:      true,
			UserImages:            true,
			Thinking:              true,
			CacheUsage:            true,
			PromptCache:           false,
			ReportsCost:           false,
			RetryAfter:            true,
			TransientStreamErrors: true,
		},
	}
}

// ContextWindow implements harness.ContextWindower from the embedded model
// table; the engine asks the provider's own model list first
// (harness.WithContextWindowFunc). Unknown on a server WithoutTableWindow
// names.
func (p *Provider) ContextWindow(model string) int {
	if p.noTableWindow != nil && p.noTableWindow(context.Background()) {
		return 0
	}
	return modelcaps.Lookup(modelcaps.Query{Adapter: AdapterName, Model: model}).ContextWindow
}

// --- wire types ---

type wireRequest struct {
	Model               string             `json:"model"`
	Messages            []wireMessage      `json:"messages"`
	Tools               []wireTool         `json:"tools,omitempty"`
	Stream              bool               `json:"stream"`
	StreamOptions       *wireStreamOptions `json:"stream_options,omitempty"`
	MaxTokens           int                `json:"max_tokens,omitempty"`
	MaxCompletionTokens int                `json:"max_completion_tokens,omitempty"`
	// The effort's two places (preset.EffortStyle), last and omitted when
	// empty: a request without an effort is byte for byte what it was before
	// H3.6d.
	ReasoningEffort string         `json:"reasoning_effort,omitempty"`
	Reasoning       *wireReasoning `json:"reasoning,omitempty"`
}

// wireReasoning is OpenRouter's reasoning object; only the effort is set.
type wireReasoning struct {
	Effort string `json:"effort"`
}

type wireStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// wireMessage is one message. Content is a string, a []wirePart (the derived
// image message) or nil: null, what the API documents for an assistant message
// that only calls tools.
type wireMessage struct {
	Role       string         `json:"role"`
	Content    any            `json:"content"`
	ToolCalls  []wireToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`

	// The two names reasoning goes back under; at most one is set, the
	// preset's ReasoningField.
	ReasoningContent string `json:"reasoning_content,omitempty"`
	Reasoning        string `json:"reasoning,omitempty"`
}

type wirePart struct {
	Type     string        `json:"type"`
	Text     string        `json:"text,omitempty"`
	ImageURL *wireImageURL `json:"image_url,omitempty"`
}

type wireImageURL struct {
	URL string `json:"url"`
}

type wireToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function wireFunctionCall `json:"function"`
}

type wireFunctionCall struct {
	Name string `json:"name"`
	// Arguments is a JSON string holding an object, unlike Ollama's
	// /api/chat.
	Arguments string `json:"arguments"`
}

type wireTool struct {
	Type     string       `json:"type"`
	Function wireFunction `json:"function"`
}

type wireFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// Complete runs one turn.
func (p *Provider) Complete(ctx context.Context, req harness.ProviderRequest, onEvent func(harness.ProviderEvent)) (harness.ProviderResult, error) {
	if onEvent == nil {
		onEvent = func(harness.ProviderEvent) {}
	}
	if p.baseURL == "" {
		return harness.ProviderResult{}, fmt.Errorf("%s: base_url tanımlı değil", p.preset.Name)
	}
	if req.Model == "" {
		return harness.ProviderResult{}, fmt.Errorf("%s: model belirtilmedi", p.preset.Name)
	}

	d := p.known()
	effort := p.requestEffort(ctx)
	for {
		resp, err := p.post(ctx, p.withEffort(p.buildRequest(req, d), effort))
		if err != nil {
			return harness.ProviderResult{}, err
		}
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
			resp.Body.Close()
			if next := concede(d, resp.StatusCode, body, req.MaxTokens > 0); next != d {
				d = next
				continue
			}
			return harness.ProviderResult{}, p.withContextHint(ctx, p.classifyResponse(resp.StatusCode, resp.Header, body))
		}
		p.learn(d)
		defer resp.Body.Close()
		res, err := p.readResponse(ctx, resp, onEvent)
		if err == nil {
			p.noticeCut(ctx, req, res, onEvent)
		}
		return res, err
	}
}

// requestEffort is the effort this request carries: the conversation's
// (WithEffort), except on a compaction's summary request, whose answer is
// capped (harness compactSummaryMaxTokens) and must not be spent on
// reasoning (H3.6d decision 7).
func (p *Provider) requestEffort(ctx context.Context) string {
	if harness.IsCompactionRequest(ctx) {
		return ""
	}
	return p.effort
}

// withEffort puts effort where the preset's style says. A refusal of it is
// never conceded: the person chose it, so the turn fails with the
// provider's own answer instead of going on without it (decision 6).
func (p *Provider) withEffort(w wireRequest, effort string) wireRequest {
	if effort == "" {
		return w
	}
	switch p.preset.EffortStyle {
	case preset.EffortReasoningObject:
		w.Reasoning = &wireReasoning{Effort: effort}
	case preset.EffortTopLevel:
		w.ReasoningEffort = effort
	}
	return w
}

// known is what this endpoint is known to take right now.
func (p *Provider) known() dialect {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.dialect
}

// learn records what this request found out. The bits are merged, not
// assigned: two Completes run at once, each started from its own copy, and the
// one that finishes second must not write a concession away that the first
// learned in the meantime. A field once refused is never offered again, so
// merging is just an OR - no decision here is ever taken back.
func (p *Provider) learn(d dialect) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dialect.noUsage = p.dialect.noUsage || d.noUsage
	p.dialect.completionTokens = p.dialect.completionTokens || d.completionTokens
}

func (p *Provider) post(ctx context.Context, body wireRequest) (*http.Response, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("%s: istek hazırlanamadı: %w", p.preset.Name, err)
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/chat/completions", bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%s: istek oluşturulamadı: %w", p.preset.Name, err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "text/event-stream")
	// No header names the app or its user: OpenRouter's HTTP-Referer and
	// X-Title are optional, and what they would add is identification.
	if p.key != "" {
		r.Header.Set("Authorization", "Bearer "+p.key)
	}
	resp, err := p.client.Do(r)
	if err != nil {
		return nil, harness.TransportError(ctx, fmt.Errorf("%s: sunucuya ulaşılamadı: %w", p.preset.Name, harness.WithoutURL(err)))
	}
	return resp, nil
}

// concede is the dialect to try next after a refusal, or d itself when the
// refusal is about something else. Two request fields are not taken
// everywhere, and for a custom endpoint no preset can know: stream_options
// (refused by servers that predate it) and max_tokens (refused by OpenAI's
// reasoning models in favour of max_completion_tokens).
//
// Only a 400 or 422 whose error object says that field was refused counts
// (refusal.rejects), each field is given up at most once, and the result is
// remembered only when the resent request is accepted. The output cap is
// decided by max_tokens being refused, not by max_completion_tokens being
// mentioned: the message that refuses the one recommends the other.
func concede(d dialect, status int, body []byte, capped bool) dialect {
	if status != http.StatusBadRequest && status != http.StatusUnprocessableEntity {
		return d
	}
	r := parseRefusal(body)
	if !d.noUsage && r.rejects("stream_options", "include_usage") {
		d.noUsage = true
	}
	if capped && !d.completionTokens && r.rejects("max_tokens") {
		d.completionTokens = true
	}
	return d
}

// classifyResponse turns a non-200 into an error that says what to do about
// it, with the retry decision on top.
//
// A 429 normally is a short rate limit, but it is also how some providers say
// the balance or plan is used up, which no retry window lifts.
func (p *Provider) classifyResponse(status int, header http.Header, body []byte) error {
	text := p.safeText(string(body))
	var err error
	switch status {
	case http.StatusUnauthorized:
		err = fmt.Errorf("%s: kimlik reddedildi (HTTP 401) - hesabın API anahtarını kontrol et: %s", p.preset.Name, text)
	case http.StatusForbidden:
		err = fmt.Errorf("%s: istek reddedildi (HTTP 403): %s", p.preset.Name, text)
	case http.StatusPaymentRequired:
		err = fmt.Errorf("%s: bakiye yetersiz (HTTP 402): %s", p.preset.Name, text)
	case http.StatusTooManyRequests:
		err = fmt.Errorf("%s: kota/hız sınırı (HTTP 429): %s", p.preset.Name, text)
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		err = fmt.Errorf("%s: geçersiz istek (HTTP %d): %s", p.preset.Name, status, text)
	default:
		err = fmt.Errorf("%s: HTTP %d: %s", p.preset.Name, status, text)
	}
	pe := harness.HTTPError(status, header, err)
	if status == http.StatusTooManyRequests && quotaExhausted(string(body)) {
		pe.Transient = false
		pe.Class = "quota_exhausted"
	}
	return pe
}

// withContextHint adds the WithContextHint line to pe when it refused a
// prompt too long for the context.
func (p *Provider) withContextHint(ctx context.Context, err error) error {
	var pe *harness.ProviderError
	if p.contextHint == nil || !errors.As(err, &pe) || !contextRefusal(pe) {
		return err
	}
	if hint := p.contextHint(ctx); hint != "" {
		pe.Err = fmt.Errorf("%w\n%s", pe.Err, hint)
	}
	return pe
}

// contextRefusal: the overflow wordings compaction reacts to
// (harness.IsContextOverflow), and Ollama's own, at any status: "the prompt
// is longer than the context length currently available to the model"
// (captured live, live-h2-9 Bulgu 1).
func contextRefusal(err error) bool {
	return harness.IsContextOverflow(err) || strings.Contains(strings.ToLower(err.Error()), "longer than the context length")
}

// quotaExhausted: OpenAI's insufficient_quota, Moonshot's
// exceeded_current_quota_error.
func quotaExhausted(text string) bool {
	return strings.Contains(text, "insufficient_quota") || strings.Contains(text, "exceeded_current_quota")
}

// safeText is server text fit for an error message: without the key (a server
// may quote the one it refused, see keymask.go), masked like every other
// diagnostic, and bounded.
func (p *Provider) safeText(s string) string {
	// Like a stream's: a body cut at maxErrorBody may end inside the key, so
	// the end that could begin it is dropped with the rest.
	cut := len(s) >= maxErrorBody
	m := p.keyMask()
	s = m.write(s)
	if !cut {
		s += m.release()
	}
	// Images the request carried, should the server quote them back, are
	// dropped too (redact.MediaData), before the cut below and whether or not
	// the body was cut inside one.
	s = strings.TrimSpace(redact.Text(redact.MediaData(s)))
	if len(s) > maxErrorText {
		s = strings.ToValidUTF8(s[:maxErrorText], "")
	}
	return s
}

func (p *Provider) buildRequest(req harness.ProviderRequest, d dialect) wireRequest {
	out := wireRequest{Model: req.Model, Stream: true}
	if !d.noUsage {
		out.StreamOptions = &wireStreamOptions{IncludeUsage: true}
	}
	if d.completionTokens {
		out.MaxCompletionTokens = req.MaxTokens
	} else {
		out.MaxTokens = req.MaxTokens
	}
	if req.System != "" {
		out.Messages = append(out.Messages, wireMessage{Role: "system", Content: req.System})
	}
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
		switch m.Role {
		case harness.RoleTool:
			parts, missing := harness.ResolveMedia(req.Media, m)
			out.Messages = append(out.Messages, wireMessage{
				Role: "tool", ToolCallID: m.ToolCallID, Content: harness.WithPlaceholders(m.Content, missing),
			})
			pending = append(pending, parts...)
		case harness.RoleAssistant:
			out.Messages = append(out.Messages, p.assistantMessage(m))
		default:
			out.Messages = append(out.Messages, userMessage(m, req.Media))
		}
	}
	flush()
	for _, t := range req.Tools {
		out.Tools = append(out.Tools, wireTool{
			Type: "function", Function: wireFunction{Name: t.Name, Description: t.Description, Parameters: t.Parameters},
		})
	}
	return out
}

func (p *Provider) assistantMessage(m harness.Message) wireMessage {
	out := wireMessage{Role: "assistant", Content: m.Content}
	if m.Content == "" && len(m.ToolCalls) > 0 {
		out.Content = nil
	}
	for _, c := range m.ToolCalls {
		out.ToolCalls = append(out.ToolCalls, wireToolCall{
			ID: c.ID, Type: "function", Function: wireFunctionCall{Name: c.Name, Arguments: wireArguments(c.Input)},
		})
	}
	switch p.preset.ReasoningField {
	case "reasoning_content":
		out.ReasoningContent = m.Reasoning
	case "reasoning":
		out.Reasoning = m.Reasoning
	}
	return out
}

// wireArguments is a call's input as the API takes it back: the text of a JSON
// object. What a model sent broken (toolInput) goes back as {}: servers parse
// the arguments of earlier calls and refuse the whole conversation over one
// that is not an object. The tool's error result tells the model what happened.
func wireArguments(input json.RawMessage) string {
	if isObject(input) {
		return string(input)
	}
	return "{}"
}

func isObject(b []byte) bool {
	b = bytes.TrimSpace(b)
	return len(b) > 0 && b[0] == '{' && json.Valid(b)
}

// userMessage is a user message on the wire. Without images (Message.Media)
// it is the plain string form, byte for byte what it always was. With images
// a person attached (H3.6b) its content is the documented parts array: the
// text first (when there is any), then one image_url part per image as a
// data URI. An image the store cannot return is a placeholder line in the
// text instead; when none is left the string form is kept.
func userMessage(m harness.Message, media harness.MediaReader) wireMessage {
	if len(m.Media) == 0 {
		return wireMessage{Role: "user", Content: m.Content}
	}
	parts, missing := harness.ResolveMedia(media, m)
	text := harness.WithPlaceholders(m.Content, missing)
	if len(parts) == 0 {
		return wireMessage{Role: "user", Content: text}
	}
	content := make([]wirePart, 0, len(parts)+1)
	if text != "" {
		content = append(content, wirePart{Type: "text", Text: text})
	}
	for _, part := range parts {
		content = append(content, wirePart{Type: "image_url", ImageURL: &wireImageURL{URL: dataURI(part)}})
	}
	return wireMessage{Role: "user", Content: content}
}

// dataURI is an image as an image_url takes it inline.
func dataURI(part harness.MediaPart) string {
	return "data:" + part.Ref.MIME + ";base64," + base64.StdEncoding.EncodeToString(part.Data)
}

// toolImagesIntro opens the derived user message that carries tool result
// images. Fixed text: the message is rebuilt on every request and must come
// out byte for byte the same (prompt prefix).
const toolImagesIntro = "[Amadeus: yukarıdaki araç sonuçlarının görselleri, sırayla:"

// toolImagesMessage is the user message that carries the images of one run of
// consecutive tool results: a tool message takes text only, so the images
// follow the run in one user message, named in its text (the Ollama adapter's
// H2.9a-2 pattern). Never saved: derived from the stored messages on every
// request, the same way each time.
func toolImagesMessage(parts []harness.MediaPart) wireMessage {
	var b strings.Builder
	b.WriteString(toolImagesIntro)
	content := make([]wirePart, 1, len(parts)+1)
	for i, part := range parts {
		name := part.Ref.CleanName()
		if name == "" {
			name = "görsel"
		}
		fmt.Fprintf(&b, "\n%d. %s %dx%d", i+1, name, part.Ref.Width, part.Ref.Height)
		content = append(content, wirePart{Type: "image_url", ImageURL: &wireImageURL{URL: dataURI(part)}})
	}
	b.WriteString("]")
	content[0] = wirePart{Type: "text", Text: b.String()}
	return wireMessage{Role: "user", Content: content}
}
