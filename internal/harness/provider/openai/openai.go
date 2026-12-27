// Package openai adapts OpenAI's Responses API to harness.Provider, reached
// through a ChatGPT subscription rather than a pay-per-token API key.
//
// This is the adapter Amadeus#20 flagged as a bet: the endpoint and header set
// are not a documented contract, they are a surface kept alive by
// reverse-engineering (llm-openai-via-codex and friends), with OpenAI's own
// stated blessing that people should be able to use "Codex, and their ChatGPT
// subscription, wherever they like".
//
// Measured live on 2026-09-02 against the real codex-1 account, and the bet
// paid off. Four findings, all of which shaped this code:
//
//  1. The endpoint is https://chatgpt.com/backend-api/codex/responses. The
//     access token's own `aud` claim says api.openai.com/v1, which is
//     misleading: that host answers 401 "Missing scopes: api.responses.write"
//     for this credential. Only the ChatGPT backend honors it.
//  2. Tool calls work. Unlike Anthropic - where a subscription token gets HTTP
//     400 the moment a request carries `tools` (hermes-agent#15080) - the same
//     request with and without tools behaved identically here.
//  3. That 401 on api.openai.com is also the billing evidence: a credential
//     with no API scope cannot produce an API bill, so usage lands on the
//     ChatGPT plan.
//  4. Model names are account-specific and NOT the public API's. Asking for
//     "gpt-5.5-codex" returns 400 "not supported when using Codex with a
//     ChatGPT account"; the live list comes from GET /backend-api/codex/models
//     and included gpt-5.5 and gpt-5.4-mini as the two with unrestricted
//     function calling.
//
// Note the wire difference from the ollama adapter: here tool arguments arrive
// as a JSON *string* that has to be parsed, where Ollama sends an object.
// Writing one adapter to both shapes is exactly the translation layer the
// Provider interface exists for.
package openai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"amadeus/internal/harness"
	"amadeus/internal/harness/modelcaps"
	"amadeus/internal/redact"
)

// DefaultBaseURL is the ChatGPT backend that honors a subscription token.
const DefaultBaseURL = "https://chatgpt.com/backend-api/codex"

// ModelsPath lists the models this account may use. Worth calling before
// guessing a name: the accepted slugs are account-specific and differ from the
// public API's.
const ModelsPath = "/models"

const defaultTimeout = 10 * time.Minute

// Credential is what one ChatGPT-subscription account presents.
//
// AccountID is not optional decoration: the backend routes and attributes
// usage by the chatgpt-account-id header, so omitting it changes which
// account's quota is spent.
type Credential struct {
	AccessToken string
	AccountID   string
}

// Provider talks to the ChatGPT Codex backend.
type Provider struct {
	baseURL string
	client  *http.Client
	cred    Credential
	// reasoningEffort maps to the request's reasoning.effort. Left empty the
	// server picks the model's default.
	reasoningEffort string
}

// Option configures a Provider.
type Option func(*Provider)

// WithBaseURL overrides DefaultBaseURL.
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

// WithReasoningEffort sets reasoning.effort ("none", "low", "medium", "high").
func WithReasoningEffort(e string) Option { return func(p *Provider) { p.reasoningEffort = e } }

// New builds a Provider for one credential.
func New(cred Credential, opts ...Option) *Provider {
	p := &Provider{
		baseURL: DefaultBaseURL,
		client:  &http.Client{Timeout: defaultTimeout},
		cred:    cred,
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// AdapterName identifies this adapter in harness.ProviderInfo and the request
// log. Named after the wire API (POST <base>/responses), not a brand.
const AdapterName = "openai-responses"

// Describe states what this Provider does.
//
// Evidence for each value is the code in this file:
//   - Tools: buildRequest sends req.Tools as function tools and readSSE
//     assembles function_call items (measured working with a subscription
//     token, package doc finding 2).
//   - SystemPrompt: buildRequest copies req.System into Instructions.
//   - Images: false. buildRequest never reads req.Images.
//   - ToolResultImages: toWireInputs sends a tool result's Message.Media as
//     input_image parts of function_call_output.output, bytes from
//     req.Media.
//   - UserImages: userInput sends a user message's Message.Media as
//     input_image parts after its input_text.
//   - Thinking: readSSE emits EventThinking for
//     response.reasoning_summary_text.delta. The request does not ask for a
//     reasoning summary, so whether the backend sends one is up to it.
//   - CacheUsage: readSSE reads usage.input_tokens_details.cached_tokens into
//     CacheReadInputTokens (and takes it out of InputTokens). Cache writes
//     are not reported separately, so CacheCreationInputTokens stays 0. No
//     prompt_cache_key is sent; caching is whatever the backend does on its
//     own.
//   - ReportsCost: false; readSSE leaves CostUSD nil.
//   - RetryAfter: classifyResponse starts from harness.HTTPError.
//   - TransientStreamErrors: false; response.failed and error events are
//     always harness.Permanent.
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
			ReportsCost:           false,
			RetryAfter:            true,
			TransientStreamErrors: false,
		},
	}
}

// CredentialFromCodexAuth reads a Codex CLI auth.json (the file `codex login`
// writes into CODEX_HOME) and extracts what this adapter needs.
//
// Reading Codex's own store rather than copying the token elsewhere keeps one
// source of truth: `codex login` refreshes that file, and anything holding a
// duplicate would silently go stale.
func CredentialFromCodexAuth(path string) (Credential, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Credential{}, fmt.Errorf("openai: codex auth.json okunamadı (%s): %w", path, err)
	}
	var parsed struct {
		AuthMode string `json:"auth_mode"`
		Tokens   struct {
			AccessToken string `json:"access_token"`
			AccountID   string `json:"account_id"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return Credential{}, fmt.Errorf("openai: codex auth.json çözümlenemedi: %w", err)
	}
	if parsed.Tokens.AccessToken == "" {
		return Credential{}, fmt.Errorf("openai: %s içinde access_token yok - `codex login` gerekiyor", path)
	}
	if parsed.AuthMode != "" && parsed.AuthMode != "chatgpt" {
		// An api-key-mode codex home would not work against this endpoint;
		// saying so here beats a confusing 401 later.
		return Credential{}, fmt.Errorf("openai: auth_mode %q - bu adaptör ChatGPT aboneliği bekliyor", parsed.AuthMode)
	}
	return Credential{AccessToken: parsed.Tokens.AccessToken, AccountID: parsed.Tokens.AccountID}, nil
}

// --- wire types, mirroring what was captured live ---

type wireRequest struct {
	Model        string        `json:"model"`
	Instructions string        `json:"instructions,omitempty"`
	Input        []wireInput   `json:"input"`
	Tools        []wireTool    `json:"tools,omitempty"`
	ToolChoice   string        `json:"tool_choice,omitempty"`
	Stream       bool          `json:"stream"`
	Store        bool          `json:"store"`
	MaxOutput    int           `json:"max_output_tokens,omitempty"`
	Reasoning    *wireReasoner `json:"reasoning,omitempty"`
}

type wireReasoner struct {
	Effort string `json:"effort,omitempty"`
}

// wireInput is one item in the Responses API's flat input list. A turn is not
// a "message" here: a tool call and its output are separate top-level items,
// which is why this type carries three shapes behind one struct.
type wireInput struct {
	Type    string        `json:"type,omitempty"`
	Role    string        `json:"role,omitempty"`
	Content []wireContent `json:"content,omitempty"`
	// function_call
	CallID    string `json:"call_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	// function_call_output. Output is a string, or with images a
	// []wireOutputPart (Responses API reference, read 2026-11-22: "output:
	// string or array of ResponseInputTextContent or
	// ResponseInputImageContent or ResponseInputFileContent"). nil when
	// empty, which omits it as the string form did.
	Output any `json:"output,omitempty"`
}

// wireOutputPart is one element of an array function_call_output.output:
// {"type":"input_text","text":...} or {"type":"input_image","image_url":
// "data:<mime>;base64,..."}. detail is optional (defaults to auto) and not
// sent; the Codex CLI sends a tool's image to this same backend the same way.
type wireOutputPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
}

type wireContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
	// ImageURL is an input_image's data URI (H3.6b); such a part has no
	// text field on the wire (MarshalJSON).
	ImageURL string `json:"-"`
}

// MarshalJSON writes an input_image part as {"type","image_url"} and every
// other part as {"type","text"}, the text always present: the bytes a text
// part always had.
func (c wireContent) MarshalJSON() ([]byte, error) {
	if c.Type == "input_image" {
		return json.Marshal(struct {
			Type     string `json:"type"`
			ImageURL string `json:"image_url"`
		}{c.Type, c.ImageURL})
	}
	return json.Marshal(struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}{c.Type, c.Text})
}

type wireTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// wireEvent is one SSE data payload.
type wireEvent struct {
	Type  string `json:"type"`
	Delta string `json:"delta"`
	Item  struct {
		Type      string `json:"type"`
		CallID    string `json:"call_id"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"item"`
	Response struct {
		Status string `json:"status"`
		Usage  struct {
			// InputTokens INCLUDES the cached part; cached_tokens is its
			// breakdown, not an addition (see readSSE).
			InputTokens        int `json:"input_tokens"`
			InputTokensDetails struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"input_tokens_details"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	} `json:"response"`
}

// Complete runs one turn against the Responses API.
func (p *Provider) Complete(ctx context.Context, req harness.ProviderRequest, onEvent func(harness.ProviderEvent)) (harness.ProviderResult, error) {
	if onEvent == nil {
		onEvent = func(harness.ProviderEvent) {}
	}
	if p.cred.AccessToken == "" {
		return harness.ProviderResult{}, fmt.Errorf("openai: access_token yok - `codex login` gerekiyor")
	}
	if req.Model == "" {
		return harness.ProviderResult{}, fmt.Errorf("openai: model belirtilmedi")
	}

	body, err := json.Marshal(p.buildRequest(req))
	if err != nil {
		return harness.ProviderResult{}, fmt.Errorf("openai: istek hazırlanamadı: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/responses", bytes.NewReader(body))
	if err != nil {
		return harness.ProviderResult{}, fmt.Errorf("openai: istek oluşturulamadı: %w", err)
	}
	p.setHeaders(httpReq)

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return harness.ProviderResult{}, harness.TransportError(ctx, fmt.Errorf("openai: sunucuya ulaşılamadı: %w", harness.WithoutURL(err)))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, redact.ErrorBodyLimit))
		return harness.ProviderResult{}, classifyResponse(resp.StatusCode, resp.Header, snippet)
	}

	return readSSE(ctx, resp.Body, onEvent)
}

func (p *Provider) setHeaders(r *http.Request) {
	r.Header.Set("Authorization", "Bearer "+p.cred.AccessToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "text/event-stream")
	if p.cred.AccountID != "" {
		// Usage is attributed by this header; dropping it changes whose quota
		// is spent.
		r.Header.Set("chatgpt-account-id", p.cred.AccountID)
	}
	r.Header.Set("OpenAI-Beta", "responses=v1")
	// The backend gates on these two. Verified live: requests without them
	// are rejected.
	r.Header.Set("originator", "codex_cli_rs")
	r.Header.Set("User-Agent", "codex_cli_rs/0.0.0")
}

// classifyHTTPError turns a status plus body into a message that says what to
// do about it. The raw responses are unusually informative here, so they are
// passed through rather than flattened into "HTTP 4xx".
func classifyHTTPError(status int, body []byte) error {
	raw := strings.TrimSpace(string(body))
	// What is said: without the request's images, should the body quote
	// them back, and cut only after that (redact.ErrorText). What is decided
	// reads raw.
	text := redact.ErrorText(raw)
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("openai: kimlik reddedildi (HTTP %d) - `codex login` ile yenile: %s", status, text)
	case http.StatusTooManyRequests:
		return fmt.Errorf("openai: kota/hız sınırı (HTTP %d): %s", status, text)
	case http.StatusBadRequest:
		if strings.Contains(raw, "not supported when using Codex") {
			// The single most likely mistake: a public API model name.
			return fmt.Errorf("openai: bu model ChatGPT hesabıyla desteklenmiyor - GET %s%s ile geçerli listeyi al: %s",
				DefaultBaseURL, ModelsPath, text)
		}
		return fmt.Errorf("openai: geçersiz istek (HTTP 400): %s", text)
	default:
		return fmt.Errorf("openai: HTTP %d: %s", status, text)
	}
}

// classifyResponse adds the retry decision to classifyHTTPError's message.
//
// A 429 is normally a short rate limit, but this backend also answers 429
// when the ChatGPT plan's usage is used up (usage_limit_reached) and the
// public API when the balance is (insufficient_quota). Neither lifts within a
// retry window, so those bodies are final - the same "quota is not a rate
// limit" line Anthropic's 400 branch draws.
func classifyResponse(status int, header http.Header, body []byte) error {
	pe := harness.HTTPError(status, header, classifyHTTPError(status, body))
	if status == http.StatusTooManyRequests && quotaExhausted(body) {
		pe.Transient = false
		pe.Class = "quota_exhausted"
	}
	return pe
}

func quotaExhausted(body []byte) bool {
	text := string(body)
	return strings.Contains(text, "usage_limit_reached") || strings.Contains(text, "insufficient_quota")
}

// readSSE consumes the event stream.
//
// Tool arguments are assembled from output_item.done rather than from the
// delta events: the deltas are token fragments of a JSON string and only the
// final item carries the complete, parseable value. Building from deltas would
// work until one arrived split mid-escape.
func readSSE(ctx context.Context, r io.Reader, onEvent func(harness.ProviderEvent)) (harness.ProviderResult, error) {
	var (
		result  harness.ProviderResult
		content strings.Builder
		calls   []harness.ToolCall
	)

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "", strings.HasPrefix(line, "#"), strings.HasPrefix(line, "event:"):
			// Blank separators, fixture provenance comments, and the event:
			// name line - the type is repeated inside the data payload, so
			// only data lines are parsed.
			continue
		case !strings.HasPrefix(line, "data:"):
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}

		var ev wireEvent
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			continue // tolerate a stray line rather than losing the turn
		}

		switch ev.Type {
		case "response.output_text.delta":
			content.WriteString(ev.Delta)
			onEvent(harness.ProviderEvent{Type: harness.EventText, Delta: ev.Delta})

		case "response.reasoning_summary_text.delta":
			onEvent(harness.ProviderEvent{Type: harness.EventThinking, Delta: ev.Delta})

		case "response.output_item.done":
			if ev.Item.Type != "function_call" {
				continue
			}
			args := ev.Item.Arguments
			if strings.TrimSpace(args) == "" {
				args = "{}"
			}
			call := harness.ToolCall{
				ID:   ev.Item.CallID,
				Name: ev.Item.Name,
				// Arguments arrive as a JSON string here (unlike Ollama's
				// object) but the content IS json, so it passes through as
				// RawMessage without re-encoding.
				Input: json.RawMessage(args),
			}
			if call.ID == "" {
				call.ID = fmt.Sprintf("call_%d", len(calls)+1)
			}
			calls = append(calls, call)
			onEvent(harness.ProviderEvent{
				Type: harness.EventToolUse, ToolID: call.ID, ToolName: call.Name, Input: call.Input,
			})

		case "response.completed", "response.incomplete":
			// ProviderResult.InputTokens is the uncached part only (the
			// Anthropic convention the loop and the bench report share), while
			// this API's input_tokens counts cached tokens too. The cached part
			// is moved to CacheReadInputTokens so a sum of the three counters
			// is the whole prompt either way. Clamped so a malformed usage
			// (cached > input) cannot produce a negative count.
			usage := ev.Response.Usage
			cached := usage.InputTokensDetails.CachedTokens
			if cached < 0 {
				cached = 0
			}
			if cached > usage.InputTokens {
				cached = usage.InputTokens
			}
			result.InputTokens = usage.InputTokens - cached
			result.CacheReadInputTokens = cached
			result.OutputTokens = usage.OutputTokens
			if ev.Response.Status == "incomplete" {
				result.StopReason = harness.StopMaxTokens
			}

		case "response.failed", "error":
			msg := "bilinmeyen hata"
			if ev.Response.Error != nil && ev.Response.Error.Message != "" {
				msg = ev.Response.Error.Message
			}
			// The failure codes this backend puts on response.failed are not
			// documented, so a failed response is final until one is
			// observed and classified.
			return result, harness.Permanent("response_failed", fmt.Errorf("openai: %s", redact.MediaData(msg)))
		}
	}
	if err := sc.Err(); err != nil {
		return result, harness.StreamError(ctx, fmt.Errorf("openai: akış okunamadı: %w", harness.WithoutAddress(err)))
	}

	result.Content = content.String()
	result.ToolCalls = calls
	if len(calls) > 0 {
		result.StopReason = harness.StopToolUse
	} else if result.StopReason == "" {
		result.StopReason = harness.StopEndTurn
	}
	// CostUSD stays nil: usage lands on the ChatGPT plan, which has no
	// per-request price to report. Zero would be a claim, not an absence.
	return result, nil
}

func (p *Provider) buildRequest(req harness.ProviderRequest) wireRequest {
	out := wireRequest{
		Model:        req.Model,
		Instructions: req.System,
		Stream:       true,
		// store:false keeps conversations off OpenAI's servers - Amadeus keeps
		// its own history, and a second copy nobody asked for is a liability.
		Store:     false,
		MaxOutput: req.MaxTokens,
	}
	if p.reasoningEffort != "" {
		out.Reasoning = &wireReasoner{Effort: p.reasoningEffort}
	}
	for _, m := range req.Messages {
		out.Input = append(out.Input, toWireInputs(m, req.Media)...)
	}
	for _, t := range req.Tools {
		out.Tools = append(out.Tools, wireTool{
			Type: "function", Name: t.Name, Description: t.Description, Parameters: t.Parameters,
		})
	}
	if len(out.Tools) > 0 {
		out.ToolChoice = "auto"
	}
	return out
}

// toWireInputs expands one harness message into the Responses API's flat item
// list. An assistant turn that called two tools becomes three items here (its
// text plus one function_call each), which is why this returns a slice.
//
// A tool result with images (Message.Media, H2.9a-2) carries them in its own
// output: [input_text, input_image...], the text first. An image whose bytes
// media cannot return becomes a placeholder line in the text; an error
// result carries none (harness.ResolveMedia).
func toWireInputs(m harness.Message, media harness.MediaReader) []wireInput {
	switch m.Role {
	case harness.RoleTool:
		parts, missing := harness.ResolveMedia(media, m)
		text := harness.WithPlaceholders(m.Content, missing)
		item := wireInput{Type: "function_call_output", CallID: m.ToolCallID}
		switch {
		case len(parts) > 0:
			var output []wireOutputPart
			if text != "" {
				output = append(output, wireOutputPart{Type: "input_text", Text: text})
			}
			for _, p := range parts {
				output = append(output, wireOutputPart{
					Type:     "input_image",
					ImageURL: "data:" + p.Ref.MIME + ";base64," + base64.StdEncoding.EncodeToString(p.Data),
				})
			}
			item.Output = output
		case text != "":
			item.Output = text
		}
		return []wireInput{item}

	case harness.RoleAssistant:
		var out []wireInput
		if m.Content != "" {
			out = append(out, wireInput{
				Role: "assistant", Content: []wireContent{{Type: "output_text", Text: m.Content}},
			})
		}
		for _, c := range m.ToolCalls {
			args := string(c.Input)
			if args == "" {
				args = "{}"
			}
			out = append(out, wireInput{
				Type: "function_call", CallID: c.ID, Name: c.Name, Arguments: args,
			})
		}
		return out

	default:
		return []wireInput{userInput(m, media)}
	}
}

// userInput is a user message item. Without images it is the one
// input_text part it always was. With images a person attached
// (Message.Media, H3.6b) the text part (when there is text) is followed by
// one input_image part per image as a data URI, the order a tool result's
// output uses here; an image the store cannot return is a placeholder line
// in the text instead.
func userInput(m harness.Message, media harness.MediaReader) wireInput {
	if len(m.Media) == 0 {
		return wireInput{Role: "user", Content: []wireContent{{Type: "input_text", Text: m.Content}}}
	}
	parts, missing := harness.ResolveMedia(media, m)
	text := harness.WithPlaceholders(m.Content, missing)
	var content []wireContent
	if text != "" || len(parts) == 0 {
		content = append(content, wireContent{Type: "input_text", Text: text})
	}
	for _, p := range parts {
		content = append(content, wireContent{
			Type: "input_image", ImageURL: "data:" + p.Ref.MIME + ";base64," + base64.StdEncoding.EncodeToString(p.Data),
		})
	}
	return wireInput{Role: "user", Content: content}
}

// Models lists the model slugs this account may use.
//
// Worth calling before guessing: the accepted names are account-specific and
// are not the public API's. Asking for a public name returns a 400 that reads
// like a permissions problem but is really a naming one.
func (p *Provider) Models(ctx context.Context) ([]string, error) {
	url := fmt.Sprintf("%s%s?client_version=0.0.0", p.baseURL, ModelsPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	p.setHeaders(req)
	req.Header.Del("Content-Type")

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("openai: model listesi alınamadı: %w", harness.WithoutURL(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, redact.ErrorBodyLimit))
		return nil, classifyHTTPError(resp.StatusCode, snippet)
	}

	var parsed struct {
		Models []struct {
			Slug string `json:"slug"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("openai: model listesi çözümlenemedi: %w", err)
	}
	out := make([]string, 0, len(parsed.Models))
	for _, m := range parsed.Models {
		out = append(out, m.Slug)
	}
	return out, nil
}

// ContextWindow implements harness.ContextWindower from the shared model
// table (modelcaps, H3.1a), whose rows for this adapter are the subscription
// backend's; 0 for a slug it has no row for.
func (p *Provider) ContextWindow(model string) int {
	return modelcaps.Lookup(modelcaps.Query{Adapter: AdapterName, Model: model}).ContextWindow
}
