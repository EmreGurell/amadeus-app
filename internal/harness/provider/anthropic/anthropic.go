// Package anthropic adapts the Anthropic Messages API to harness.Provider.
//
// Two credential kinds, and the difference is the whole reason Amadeus#20 made
// engine selection depend on auth:
//
//   - api-key: header `x-api-key`. Ordinary pay-per-token access. Works fully,
//     tools included.
//   - oauth-token: header `Authorization: Bearer` plus `anthropic-beta:
//     oauth-2025-04-20`. A subscription token, e.g. from `claude setup-token`.
//
// The oauth path carries a caveat this adapter cannot fix, measured 2026-09-02:
// a subscription token is rejected with HTTP 400 the moment a request carries
// `tools` (hermes-agent#15080 isolated it to that single variable), and Claude
// Pro cannot use the path at all - Max plus separately purchased extra credits
// is the documented requirement. So a Pro/Max subscription still runs through
// the CLI or the MCP bridge; this adapter's oauth mode exists for the day that
// changes, and for a Max account that has the credits.
//
// Written against raw HTTP rather than the official Go SDK, deliberately and
// consistently with the ollama and openai adapters: the Provider interface
// already normalizes three wire formats, the gateway ships as one dependency-thin
// binary (Amadeus#20's "üç API de düz HTTP+SSE" decision), and the oauth-token
// path is not a first-class SDK mode.
//
// Wire shapes verified against the official streaming documentation on
// 2026-09-02, not from memory. The one that matters most: tool arguments arrive
// as `input_json_delta.partial_json` FRAGMENTS that must be accumulated across
// events. That is a third distinct mechanism - Ollama sends an object in one
// piece, OpenAI a complete string on the done item, Anthropic a stream of
// fragments. Exactly the per-brand divergence this harness exists to absorb.
package anthropic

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
	"amadeus/internal/harness/modelcaps"
	"amadeus/internal/redact"
)

// DefaultBaseURL is Anthropic's API host.
const DefaultBaseURL = "https://api.anthropic.com"

// APIVersion is the required anthropic-version header value.
const APIVersion = "2023-06-01"

// OAuthBeta is the beta flag a subscription (Bearer) token must send.
const OAuthBeta = "oauth-2025-04-20"

// DefaultModel is used when a request does not name one.
//
// Opus 5 rather than a cheaper tier because the harness's whole reason for
// reaching Anthropic is capability - the cheap, high-volume path is Ollama,
// which costs nothing.
const DefaultModel = "claude-opus-5"

// defaultMaxTokens is what the API requires and the request may override.
// Generous because streaming removes the timeout pressure that makes small
// caps tempting.
const defaultMaxTokens = 16000

const defaultTimeout = 10 * time.Minute

// AuthKind selects which header carries the credential.
type AuthKind string

const (
	// AuthAPIKey sends `x-api-key`.
	AuthAPIKey AuthKind = "api-key"
	// AuthOAuthToken sends `Authorization: Bearer` + the oauth beta flag.
	AuthOAuthToken AuthKind = "oauth-token"
)

// Credential is one Anthropic identity.
type Credential struct {
	Kind   AuthKind
	Secret string
}

// Provider talks to the Messages API.
type Provider struct {
	baseURL string
	client  *http.Client
	cred    Credential
	// thinking enables adaptive thinking. On by default: on current models
	// leaving it off does not mean "no reasoning", it means reasoning leaks
	// into the visible answer.
	thinking bool
	// effort maps to output_config.effort ("low".."max").
	effort string
	// promptCache puts cache_control breakpoints on the wire (see
	// applyCacheBreakpoints). On by default; off sends exactly the body the
	// adapter sent before H2.2a, for a compatible proxy that rejects
	// cache_control.
	promptCache bool
}

// Option configures a Provider.
type Option func(*Provider)

// WithBaseURL overrides DefaultBaseURL - a proxy or a gateway.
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

// WithThinking toggles adaptive thinking.
func WithThinking(on bool) Option { return func(p *Provider) { p.thinking = on } }

// WithEffort sets output_config.effort.
func WithEffort(e string) Option { return func(p *Provider) { p.effort = e } }

// WithPromptCache toggles prompt-cache breakpoints (default on). Off is for an
// Anthropic-compatible endpoint that rejects cache_control; the request body
// is then byte-for-byte the pre-cache one.
func WithPromptCache(on bool) Option { return func(p *Provider) { p.promptCache = on } }

// New builds a Provider.
func New(cred Credential, opts ...Option) *Provider {
	p := &Provider{
		baseURL:     DefaultBaseURL,
		client:      &http.Client{Timeout: defaultTimeout},
		cred:        cred,
		thinking:    true,
		promptCache: true,
	}
	for _, opt := range opts {
		opt(p)
	}
	if p.cred.Kind == "" {
		p.cred.Kind = AuthAPIKey
	}
	return p
}

// AdapterName identifies this adapter in harness.ProviderInfo and the request
// log. Named after the wire API (POST /v1/messages), not a brand.
const AdapterName = "anthropic-messages"

// Describe states what this Provider does, as configured.
//
// Evidence for each value is the code in this file:
//   - Tools: buildRequest sends req.Tools and readSSE assembles tool_use
//     blocks, with either credential kind. Whether the SERVER accepts tools
//     from an oauth-token is a fact about the account, not this code (it
//     rejects them with HTTP 400 unless the plan has extra usage; see the
//     package doc and classifyHTTPError), so it is not encoded here: a false
//     would make a later consumer strip tools from an account that can run
//     them.
//   - SystemPrompt: buildRequest copies req.System into wireRequest.System.
//   - Images: false. buildRequest never reads req.Images.
//   - ToolResultImages: toWireMessage sends a tool result's Message.Media as
//     image blocks inside tool_result.content, bytes from req.Media.
//   - UserImages: userWireMessage sends a user message's Message.Media as
//     image blocks after its text.
//   - Thinking: readSSE emits EventThinking for thinking_delta, and the
//     request only asks for adaptive thinking while p.thinking is on.
//   - CacheUsage: readSSE reads cache_read/cache_creation_input_tokens from
//     message_start and message_delta.
//   - PromptCache: buildRequest calls applyCacheBreakpoints while
//     p.promptCache is on.
//   - ReportsCost: false; readSSE leaves CostUSD nil.
//   - RetryAfter: Complete wraps every non-200 in harness.HTTPError.
//   - TransientStreamErrors: streamErrorEvent retries the transient types in
//     transientStreamErrors.
func (p *Provider) Describe() harness.ProviderInfo {
	return harness.ProviderInfo{
		Name: AdapterName,
		Capabilities: harness.Capabilities{
			Tools:                 true,
			SystemPrompt:          true,
			Images:                false,
			ToolResultImages:      true,
			UserImages:            true,
			Thinking:              p.thinking,
			CacheUsage:            true,
			PromptCache:           p.promptCache,
			ReportsCost:           false,
			RetryAfter:            true,
			TransientStreamErrors: true,
		},
	}
}

// --- wire types ---

type wireRequest struct {
	Model     string `json:"model"`
	MaxTokens int    `json:"max_tokens"`
	// System is a plain string, or with the prompt cache on a one-element
	// []wireBlock so the block can carry cache_control. nil when there is no
	// system prompt (an empty string would not be omitted).
	System       any            `json:"system,omitempty"`
	Messages     []wireMessage  `json:"messages"`
	Tools        []wireTool     `json:"tools,omitempty"`
	Stream       bool           `json:"stream"`
	Thinking     *wireThinking  `json:"thinking,omitempty"`
	OutputConfig *wireOutputCfg `json:"output_config,omitempty"`
}

// wireThinking uses the adaptive form only. budget_tokens is removed on
// current models and returns 400 - a stale pattern worth not reintroducing.
type wireThinking struct {
	Type string `json:"type"`
}

type wireOutputCfg struct {
	Effort string `json:"effort,omitempty"`
}

type wireMessage struct {
	Role    string      `json:"role"`
	Content []wireBlock `json:"content"`
}

// wireBlock covers the block shapes this adapter sends or receives.
type wireBlock struct {
	Type string `json:"type"`
	// text
	Text string `json:"text,omitempty"`
	// tool_use
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
	// tool_result. Content is a string, or with images a []wireBlock of
	// text and image blocks (handle-tool-calls docs, read 2026-11-22:
	// "content" may be a list of text, image, document or search_result
	// blocks). nil when empty, which omits it as the string form did.
	ToolUseID string `json:"tool_use_id,omitempty"`
	Content   any    `json:"content,omitempty"`
	IsError   bool   `json:"is_error,omitempty"`
	// image
	Source *wireImageSource `json:"source,omitempty"`
	// CacheControl marks a prompt-cache breakpoint; see applyCacheBreakpoints.
	CacheControl *wireCacheControl `json:"cache_control,omitempty"`
}

// wireImageSource is an image block's source; only the base64 form is sent
// ({"type":"base64","media_type":...,"data":...}, vision docs).
type wireImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type wireTool struct {
	Name         string            `json:"name"`
	Description  string            `json:"description,omitempty"`
	InputSchema  json.RawMessage   `json:"input_schema"`
	CacheControl *wireCacheControl `json:"cache_control,omitempty"`
}

// wireCacheControl is the breakpoint marker. Only the default 5-minute TTL is
// used: no ttl field is sent (a 1h TTL doubles the write price; not decided).
type wireCacheControl struct {
	Type string `json:"type"`
}

// wireEvent is one SSE data payload.
type wireEvent struct {
	Type  string `json:"type"`
	Index int    `json:"index"`

	Message struct {
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
			// Prompt-cache counters. Absent when the request used no cache;
			// they decode to 0 then, which is the true value.
			CacheReadInputTokens     int `json:"cache_read_input_tokens"`
			CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	} `json:"message"`

	ContentBlock struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
		Text string `json:"text"`
	} `json:"content_block"`

	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`

	// Usage on message_delta is cumulative. Newer API versions repeat the
	// cache counters here too; pointers tell "repeated" from "not sent", so a
	// delta that omits them never wipes the message_start values.
	Usage struct {
		OutputTokens             int  `json:"output_tokens"`
		CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
		CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
	} `json:"usage"`

	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// Complete runs one turn against the Messages API.
func (p *Provider) Complete(ctx context.Context, req harness.ProviderRequest, onEvent func(harness.ProviderEvent)) (harness.ProviderResult, error) {
	if onEvent == nil {
		onEvent = func(harness.ProviderEvent) {}
	}
	if p.cred.Secret == "" {
		return harness.ProviderResult{}, fmt.Errorf("anthropic: kimlik yok - hesabın secret_ref'ini kontrol et")
	}

	body, err := json.Marshal(p.buildRequest(req))
	if err != nil {
		return harness.ProviderResult{}, fmt.Errorf("anthropic: istek hazırlanamadı: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return harness.ProviderResult{}, fmt.Errorf("anthropic: istek oluşturulamadı: %w", err)
	}
	p.setHeaders(httpReq, len(req.Tools) > 0)

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return harness.ProviderResult{}, harness.TransportError(ctx, fmt.Errorf("anthropic: sunucuya ulaşılamadı: %w", harness.WithoutURL(err)))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, redact.ErrorBodyLimit))
		return harness.ProviderResult{}, harness.HTTPError(resp.StatusCode, resp.Header,
			p.classifyHTTPError(resp.StatusCode, snippet, len(req.Tools) > 0))
	}

	return readSSE(ctx, resp.Body, onEvent)
}

func (p *Provider) setHeaders(r *http.Request, hasTools bool) {
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "text/event-stream")
	r.Header.Set("anthropic-version", APIVersion)

	switch p.cred.Kind {
	case AuthOAuthToken:
		// A subscription token goes on Authorization, never x-api-key, and
		// needs the beta flag - converting from an API key is a header
		// change, not a value swap.
		r.Header.Set("Authorization", "Bearer "+p.cred.Secret)
		r.Header.Set("anthropic-beta", OAuthBeta)
	default:
		r.Header.Set("x-api-key", p.cred.Secret)
	}
	_ = hasTools
}

// classifyHTTPError turns a status into an actionable message.
//
// The oauth+tools case gets its own branch because the raw 400 reads like a
// billing problem ("You're out of extra usage") when the real cause is that
// this credential kind cannot carry tools at all. Someone hitting that without
// this hint would go top up their account and hit it again.
func (p *Provider) classifyHTTPError(status int, body []byte, hadTools bool) error {
	// The body may quote the request's images back, so they are dropped
	// before it is cut (redact.ErrorText); the decision below reads only the
	// status.
	text := redact.ErrorText(string(body))
	switch {
	case status == http.StatusBadRequest && p.cred.Kind == AuthOAuthToken && hadTools:
		return fmt.Errorf("anthropic: abonelik token'ı araç taşıyan isteği kabul etmiyor (HTTP 400) - "+
			"bu kimlik türü native motoru süremiyor, ajanı cli veya bridge motoruna al: %s", text)
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return fmt.Errorf("anthropic: kimlik reddedildi (HTTP %d): %s", status, text)
	case status == http.StatusTooManyRequests:
		return fmt.Errorf("anthropic: hız/kota sınırı (HTTP 429): %s", text)
	case status == 529:
		return fmt.Errorf("anthropic: sunucu aşırı yüklü (HTTP 529), tekrar dene: %s", text)
	default:
		return fmt.Errorf("anthropic: HTTP %d: %s", status, text)
	}
}

// readSSE consumes the event stream.
//
// Tool arguments need accumulation: each input_json_delta carries a fragment
// of the JSON, and only their concatenation is parseable. Blocks are tracked
// by index because a response can interleave several.
func readSSE(ctx context.Context, r io.Reader, onEvent func(harness.ProviderEvent)) (harness.ProviderResult, error) {
	type pending struct {
		id   string
		name string
		args strings.Builder
	}

	var (
		result  harness.ProviderResult
		content strings.Builder
		blocks  = map[int]*pending{}
		calls   []harness.ToolCall
	)

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "", strings.HasPrefix(line, "#"), strings.HasPrefix(line, "event:"):
			// The type is repeated inside every data payload, so the event:
			// name line carries nothing extra.
			continue
		case !strings.HasPrefix(line, "data:"):
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}

		var ev wireEvent
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			continue
		}

		switch ev.Type {
		case "message_start":
			result.InputTokens = ev.Message.Usage.InputTokens
			result.CacheReadInputTokens = ev.Message.Usage.CacheReadInputTokens
			result.CacheCreationInputTokens = ev.Message.Usage.CacheCreationInputTokens

		case "content_block_start":
			if ev.ContentBlock.Type == "tool_use" {
				blocks[ev.Index] = &pending{id: ev.ContentBlock.ID, name: ev.ContentBlock.Name}
			}

		case "content_block_delta":
			switch ev.Delta.Type {
			case "text_delta":
				content.WriteString(ev.Delta.Text)
				onEvent(harness.ProviderEvent{Type: harness.EventText, Delta: ev.Delta.Text})
			case "thinking_delta":
				onEvent(harness.ProviderEvent{Type: harness.EventThinking, Delta: ev.Delta.Thinking})
			case "input_json_delta":
				if b := blocks[ev.Index]; b != nil {
					b.args.WriteString(ev.Delta.PartialJSON)
				}
			}

		case "content_block_stop":
			b := blocks[ev.Index]
			if b == nil {
				continue
			}
			delete(blocks, ev.Index)
			args := strings.TrimSpace(b.args.String())
			if args == "" {
				// A no-argument tool emits zero deltas; the API's own
				// content_block_start already showed `input: {}`.
				args = "{}"
			}
			call := harness.ToolCall{ID: b.id, Name: b.name, Input: json.RawMessage(args)}
			if call.ID == "" {
				call.ID = fmt.Sprintf("call_%d", len(calls)+1)
			}
			calls = append(calls, call)
			onEvent(harness.ProviderEvent{
				Type: harness.EventToolUse, ToolID: call.ID, ToolName: call.Name, Input: call.Input,
			})

		case "message_delta":
			if ev.Usage.OutputTokens > 0 {
				result.OutputTokens = ev.Usage.OutputTokens
			}
			if v := ev.Usage.CacheReadInputTokens; v != nil {
				result.CacheReadInputTokens = *v
			}
			if v := ev.Usage.CacheCreationInputTokens; v != nil {
				result.CacheCreationInputTokens = *v
			}
			switch ev.Delta.StopReason {
			case "tool_use":
				result.StopReason = harness.StopToolUse
			case "max_tokens":
				result.StopReason = harness.StopMaxTokens
			case "refusal":
				// A refusal is an HTTP 200 with content the loop should not
				// treat as a normal answer.
				return result, harness.Permanent("refusal", fmt.Errorf("anthropic: model isteği reddetti (stop_reason: refusal)"))
			case "end_turn", "stop_sequence":
				result.StopReason = harness.StopEndTurn
			}

		case "error":
			msg := ev.Error.Message
			if msg == "" {
				msg = ev.Error.Type
			}
			return result, streamErrorEvent(ev.Error.Type, fmt.Errorf("anthropic: %s", redact.MediaData(msg)))
		}
	}
	if err := sc.Err(); err != nil {
		return result, harness.StreamError(ctx, fmt.Errorf("anthropic: akış okunamadı: %w", harness.WithoutAddress(err)))
	}

	result.Content = content.String()
	result.ToolCalls = calls
	if len(calls) > 0 {
		result.StopReason = harness.StopToolUse
	} else if result.StopReason == "" {
		result.StopReason = harness.StopEndTurn
	}
	// CostUSD stays nil: per-token pricing is a property of the account's
	// plan, not something the response reports.
	return result, nil
}

// transientStreamErrors are the in-stream error types a resend can fix. Each
// is the stream form of a status harness.TransientStatus already retries:
// overloaded_error 529, api_error 500, rate_limit_error 429, timeout_error
// 504. invalid_request_error, authentication_error, permission_error,
// not_found_error, request_too_large and billing_error stay final, as does
// any type not listed here.
var transientStreamErrors = map[string]bool{
	"overloaded_error": true,
	"api_error":        true,
	"rate_limit_error": true,
	"timeout_error":    true,
}

func streamErrorEvent(typ string, err error) error {
	class := typ
	if class == "" {
		class = "stream_error"
	}
	if transientStreamErrors[typ] {
		return harness.Transient(class, err)
	}
	return harness.Permanent(class, err)
}

func (p *Provider) buildRequest(req harness.ProviderRequest) wireRequest {
	model := req.Model
	if model == "" {
		model = DefaultModel
	}
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultMaxTokens
	}

	out := wireRequest{
		Model:     model,
		MaxTokens: maxTokens,
		Stream:    true,
	}
	if req.System != "" {
		out.System = req.System
	}
	if p.thinking {
		// Adaptive is the only supported on-mode on current models; the older
		// budget_tokens form is rejected with a 400.
		out.Thinking = &wireThinking{Type: "adaptive"}
	}
	if p.effort != "" {
		out.OutputConfig = &wireOutputCfg{Effort: p.effort}
	}
	// resultsStart is the first wire message of the tool results that end
	// out.Messages so far, -1 when it does not end with tool results.
	resultsStart := -1
	for _, m := range req.Messages {
		if m.Role == harness.RoleUser && m.MidTurn && resultsStart >= 0 {
			// A user message that joined a running turn right after tool
			// results (H2.8a) travels in the same user message as those
			// results, results first and the text after them: the shape the
			// Messages API documents for text alongside tool results. Every
			// other message, including a MidTurn one that follows an
			// assistant answer, is sent exactly as before.
			var blocks []wireBlock
			for _, w := range out.Messages[resultsStart:] {
				blocks = append(blocks, w.Content...)
			}
			blocks = append(blocks, wireBlock{Type: "text", Text: m.Content})
			out.Messages = append(out.Messages[:resultsStart], wireMessage{Role: "user", Content: blocks})
			continue
		}
		out.Messages = append(out.Messages, toWireMessage(m, req.Media))
		switch {
		case m.Role != harness.RoleTool:
			resultsStart = -1
		case resultsStart < 0:
			resultsStart = len(out.Messages) - 1
		}
	}
	for _, t := range req.Tools {
		out.Tools = append(out.Tools, wireTool{
			Name: t.Name, Description: t.Description, InputSchema: t.Parameters,
		})
	}
	if p.promptCache {
		applyCacheBreakpoints(&out)
	}
	return out
}

// toWireMessage maps one harness message onto the Messages API's block shape.
//
// A tool result is a `user` message here, not its own role - which is why the
// harness's neutral Message type earns its keep: three providers, three
// different placements for the same idea.
//
// A tool result with images (Message.Media, H2.9a-2) carries them inside its
// tool_result: content becomes [text, image, image...], the text first. An
// image whose bytes media cannot return becomes a placeholder line in the
// text instead; an error result carries no images (harness.ResolveMedia).
func toWireMessage(m harness.Message, media harness.MediaReader) wireMessage {
	switch m.Role {
	case harness.RoleTool:
		parts, missing := harness.ResolveMedia(media, m)
		text := harness.WithPlaceholders(m.Content, missing)
		block := wireBlock{Type: "tool_result", ToolUseID: m.ToolCallID, IsError: m.IsError}
		switch {
		case len(parts) > 0:
			var content []wireBlock
			if text != "" {
				// An empty text block is refused by the API.
				content = append(content, wireBlock{Type: "text", Text: text})
			}
			for _, p := range parts {
				content = append(content, wireBlock{Type: "image", Source: &wireImageSource{
					Type: "base64", MediaType: p.Ref.MIME, Data: base64.StdEncoding.EncodeToString(p.Data),
				}})
			}
			block.Content = content
		case text != "":
			block.Content = text
		}
		return wireMessage{Role: "user", Content: []wireBlock{block}}

	case harness.RoleAssistant:
		out := wireMessage{Role: "assistant"}
		if m.Content != "" {
			out.Content = append(out.Content, wireBlock{Type: "text", Text: m.Content})
		}
		for _, c := range m.ToolCalls {
			input := c.Input
			if len(input) == 0 {
				input = json.RawMessage("{}")
			}
			out.Content = append(out.Content, wireBlock{
				Type: "tool_use", ID: c.ID, Name: c.Name, Input: input,
			})
		}
		return out

	default:
		return userWireMessage(m, media)
	}
}

// userWireMessage is a user message. Without images it is the one text
// block it always was. With images a person attached (Message.Media, H3.6b)
// the text block (when there is text) is followed by one image block per
// image, the order a tool result uses here; an image the store cannot return
// is a placeholder line in the text instead.
func userWireMessage(m harness.Message, media harness.MediaReader) wireMessage {
	if len(m.Media) == 0 {
		return wireMessage{Role: "user", Content: []wireBlock{{Type: "text", Text: m.Content}}}
	}
	parts, missing := harness.ResolveMedia(media, m)
	text := harness.WithPlaceholders(m.Content, missing)
	var content []wireBlock
	if text != "" || len(parts) == 0 {
		// An empty text block is refused by the API; one stays only when
		// it is all the message has, as before.
		content = append(content, wireBlock{Type: "text", Text: text})
	}
	for _, p := range parts {
		content = append(content, wireBlock{Type: "image", Source: &wireImageSource{
			Type: "base64", MediaType: p.Ref.MIME, Data: base64.StdEncoding.EncodeToString(p.Data),
		}})
	}
	return wireMessage{Role: "user", Content: content}
}

// maxCacheBreakpoints is the API's limit on cache_control markers per request
// (prompt-caching docs, read 2026-11-16: "up to 4 cache breakpoints").
// applyCacheBreakpoints sets at most 4.
const maxCacheBreakpoints = 4

// applyCacheBreakpoints marks where the prompt cache should be written and
// read. It only touches out, which buildRequest has just built from fresh
// slices: the caller's ProviderRequest (shared with the request log) is never
// modified.
//
// The cache is a prefix match in the order tools -> system -> messages, and
// the loop keeps that prefix stable within a run (harness.ProviderRequest's
// doc). Up to four markers, which is the API's limit:
//
//  0. Tools: the last tool definition. Tools come first in the prefix and
//     change least. The system prompt after them does change between user
//     turns (turn instructions, the memory block after a Memory write); a
//     marker of their own lets the next turn still read the tool schemas
//     instead of rewriting them together with the changed system prompt.
//  1. Stable prefix: the end of tools + system. The system prompt is sent as a
//     one-block array and that block carries the marker; with no system
//     prompt marker 0 already is the end of the stable prefix.
//  2. Moving point: the last eligible block of the conversation, so this
//     request writes everything up to its end and the next request, which
//     only appends, reads it.
//  3. Previous request's end: the message just before the last assistant
//     message, which is where the previous request (the one that produced
//     that assistant turn) put its own marker 2. The API looks back at most
//     20 positions from a marker for an earlier entry; a turn with many tool
//     calls appends an assistant message and one user message per result, and
//     the docs do not say how separate consecutive user messages are counted.
//     A marker exactly on the previous entry makes the read independent of
//     that window and costs nothing extra (it is a hit, not a new write).
//     Derived from the history, so the adapter stays stateless.
//
// A marker goes on the tool_result block itself, never on the text and image
// blocks inside its content: the cache documentation lists tool results and
// user-turn images as cacheable blocks, and the marker on the enclosing
// tool_result covers both.
//
// A marker never goes on an empty text block (the API refuses to cache one);
// a message without an eligible block passes the marker to the nearest
// earlier eligible block. Thinking blocks are never sent by this adapter, so
// they never need skipping.
func applyCacheBreakpoints(out *wireRequest) {
	mark := &wireCacheControl{Type: "ephemeral"}

	if n := len(out.Tools); n > 0 {
		out.Tools[n-1].CacheControl = mark
	}
	if sys, ok := out.System.(string); ok && sys != "" {
		out.System = []wireBlock{{Type: "text", Text: sys, CacheControl: mark}}
	}

	last := len(out.Messages) - 1
	if mi, bi, ok := lastEligibleBlock(out.Messages, last); ok {
		out.Messages[mi].Content[bi].CacheControl = mark
	}
	prevAssistant := -1
	for i := last; i >= 0; i-- {
		if out.Messages[i].Role == "assistant" {
			prevAssistant = i
			break
		}
	}
	if prevAssistant > 0 {
		if mi, bi, ok := lastEligibleBlock(out.Messages, prevAssistant-1); ok {
			// Same block as marker 2 just stays one marker.
			out.Messages[mi].Content[bi].CacheControl = mark
		}
	}
}

// lastEligibleBlock finds the last block at or before message upTo that may
// carry cache_control.
func lastEligibleBlock(msgs []wireMessage, upTo int) (int, int, bool) {
	for mi := upTo; mi >= 0; mi-- {
		blocks := msgs[mi].Content
		for bi := len(blocks) - 1; bi >= 0; bi-- {
			if cacheable(blocks[bi]) {
				return mi, bi, true
			}
		}
	}
	return 0, 0, false
}

func cacheable(b wireBlock) bool {
	switch b.Type {
	case "text":
		return b.Text != ""
	case "tool_use", "tool_result":
		return true
	case "image":
		// Only a user message's own images are top-level image blocks
		// (userWireMessage, H3.6b); the cache documentation lists user-turn
		// images as cacheable.
		return true
	default:
		return false
	}
}

// ContextWindow implements harness.ContextWindower from the shared model
// table (modelcaps, H3.1a); 0 for a model that is not a Claude id at all. An
// empty model is DefaultModel, the one buildRequest sends.
func (p *Provider) ContextWindow(model string) int {
	if model == "" {
		model = DefaultModel
	}
	return modelcaps.Lookup(modelcaps.Query{Adapter: AdapterName, Model: model}).ContextWindow
}
