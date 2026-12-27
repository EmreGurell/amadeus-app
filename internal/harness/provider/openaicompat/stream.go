package openaicompat

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"amadeus/internal/harness"
)

// text is a string field that some servers fill with something else (null, an
// array of parts, an object); those read as empty instead of losing the chunk.
type text string

func (t *text) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*t = text(s)
	}
	return nil
}

// arguments is a tool call's argument fragment: a string, or from a server
// that sends the parsed object, that object's JSON.
type arguments string

func (a *arguments) UnmarshalJSON(b []byte) error {
	var s string
	switch {
	case json.Unmarshal(b, &s) == nil:
		*a = arguments(s)
	case isObject(b):
		*a = arguments(b)
	}
	return nil
}

type wireChunk struct {
	Choices []wireChoice `json:"choices"`
	Usage   *wireUsage   `json:"usage"`
	Error   *wireError   `json:"error"`
}

type wireChoice struct {
	Delta wireDelta `json:"delta"`
	// Message is Delta's place in an answer that was not streamed.
	Message      wireDelta  `json:"message"`
	FinishReason string     `json:"finish_reason"`
	Error        *wireError `json:"error"`
}

type wireDelta struct {
	Content text `json:"content"`
	// Refusal is OpenAI's: the answer, when the model declined.
	Refusal text `json:"refusal"`
	// A server sends one of the two, some both with the same text.
	ReasoningContent text            `json:"reasoning_content"`
	Reasoning        text            `json:"reasoning"`
	ToolCalls        []wireCallDelta `json:"tool_calls"`
}

type wireCallDelta struct {
	// Index is nil from servers that leave it out.
	Index    *int   `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string    `json:"name"`
		Arguments arguments `json:"arguments"`
	} `json:"function"`
}

type wireUsage struct {
	// PromptTokens includes the cached part.
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	PromptTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	// DeepSeek's and Moonshot's own places for the same number.
	PromptCacheHitTokens int `json:"prompt_cache_hit_tokens"`
	CachedTokens         int `json:"cached_tokens"`
}

// wireError is an error object inside a 200 answer. Code is an HTTP status
// (OpenRouter) or a name; Type and Metadata.ErrorType are names.
type wireError struct {
	Message  string          `json:"message"`
	Code     json.RawMessage `json:"code"`
	Type     string          `json:"type"`
	Metadata struct {
		ErrorType string `json:"error_type"`
	} `json:"metadata"`
}

// UnmarshalJSON takes the plain string some servers send for an error too.
func (e *wireError) UnmarshalJSON(b []byte) error {
	type plain wireError
	if json.Unmarshal(b, (*plain)(e)) != nil {
		*e = wireError{Message: strings.Trim(string(b), `"`)}
	}
	return nil
}

// transientErrorTypes are the named errors a resend can fix: OpenRouter's
// error_type values for 429, 502, 503, 504 and 500, and OpenAI's and
// Moonshot's type names for the same conditions. A name not listed is final.
var transientErrorTypes = map[string]bool{
	"rate_limit_exceeded":      true,
	"provider_overloaded":      true,
	"provider_unavailable":     true,
	"timeout":                  true,
	"server":                   true,
	"server_error":             true,
	"server_unavailable":       true,
	"engine_overloaded_error":  true,
	"rate_limit_reached_error": true,
}

// transientFinish are the finish reasons of an answer the server broke off
// itself (DeepSeek): the request is sent again.
var transientFinish = map[string]bool{
	"insufficient_system_resource": true,
	"aborted":                      true,
}

// streamError classifies an in-stream error object. A numeric code decides as
// the same HTTP status would have (harness.TransientStatus); without one the
// names do.
func (p *Provider) streamError(e *wireError) error {
	var status int
	var code string
	if json.Unmarshal(e.Code, &status) != nil {
		status = 0
		_ = json.Unmarshal(e.Code, &code)
	}
	names := []string{e.Metadata.ErrorType, code, e.Type}
	class := "stream_error"
	named := false
	for _, n := range names {
		if n == "" {
			continue
		}
		if class == "stream_error" {
			class = p.mask(n)
		}
		named = named || transientErrorTypes[n]
	}
	if status != 0 {
		class = fmt.Sprintf("stream_%d", status)
	}
	msg := e.Message
	for _, n := range names {
		// The name often says more than the message (context_length_exceeded
		// is what IsContextOverflow reads).
		if n != "" && !strings.Contains(msg, n) {
			msg = strings.TrimSpace(msg + " (" + n + ")")
			break
		}
	}
	if msg == "" {
		msg = "bilinmeyen hata"
	}
	err := fmt.Errorf("%s: %s", p.preset.Name, p.safeText(msg))
	switch {
	case quotaExhausted(strings.Join(names, " ")):
		return harness.Permanent("quota_exhausted", err)
	case status != 0 && harness.TransientStatus(status), status == 0 && named:
		return harness.Transient(class, err)
	}
	return harness.Permanent(class, err)
}

// call is one tool call being put together.
type call struct {
	id, name string
	args     strings.Builder
}

// stream collects one answer.
type stream struct {
	p       *Provider
	onEvent func(harness.ProviderEvent)

	// content and reasoning are the text as it arrived; result masks it whole.
	content   strings.Builder
	reasoning strings.Builder
	calls     []*call
	// byIndex is where the call of a delta's index is.
	byIndex map[int]*call
	finish  string
	usage   *wireUsage

	// One key mask per streamed text: each is a separate run of fragments, so
	// a tail held in one must not be spliced onto the other.
	contentKey, reasoningKey keyMask
}

// readResponse reads a 200 answer: an event stream, or from a server that did
// not stream (an error it noticed late, a proxy) one JSON object.
func (p *Provider) readResponse(ctx context.Context, resp *http.Response, onEvent func(harness.ProviderEvent)) (harness.ProviderResult, error) {
	s := &stream{p: p, onEvent: onEvent, byIndex: map[int]*call{},
		contentKey: p.keyMask(), reasoningKey: p.keyMask()}
	var ended bool
	var err error
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		ended, err = s.readObject(ctx, resp.Body)
	} else {
		ended, err = s.readEvents(ctx, resp.Body)
	}
	// However the answer ended, nothing more comes to complete a key.
	s.release(&s.reasoningKey, harness.EventThinking)
	s.release(&s.contentKey, harness.EventText)
	if err != nil {
		return harness.ProviderResult{}, err
	}
	if !ended && s.finish == "" {
		// The connection closed cleanly before the answer was complete. As
		// good as a cut one: nothing says what is missing.
		return harness.ProviderResult{}, harness.StreamError(ctx,
			fmt.Errorf("%s: akış yarıda kesildi: %w", p.preset.Name, io.ErrUnexpectedEOF))
	}
	return s.result()
}

func (s *stream) readObject(ctx context.Context, r io.Reader) (bool, error) {
	var chunk wireChunk
	if err := json.NewDecoder(r).Decode(&chunk); err != nil {
		return false, harness.StreamError(ctx, fmt.Errorf("%s: yanıt okunamadı: %w", s.p.preset.Name, harness.WithoutAddress(err)))
	}
	return false, s.chunk(chunk)
}

// readEvents consumes the event stream until [DONE] and reports whether it
// came.
func (s *stream) readEvents(ctx context.Context, r io.Reader) (bool, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		// Everything but data lines is skipped: separators, comments (": ..."
		// keep-alives), event names, a fixture's "#" line.
		payload, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		if payload = strings.TrimSpace(payload); payload == "[DONE]" {
			return true, nil
		}
		var chunk wireChunk
		if json.Unmarshal([]byte(payload), &chunk) != nil {
			continue // tolerate a stray line rather than losing the turn
		}
		if err := s.chunk(chunk); err != nil {
			return false, err
		}
	}
	if err := sc.Err(); err != nil {
		return false, harness.StreamError(ctx, fmt.Errorf("%s: akış okunamadı: %w", s.p.preset.Name, harness.WithoutAddress(err)))
	}
	return false, nil
}

func (s *stream) chunk(c wireChunk) error {
	if c.Error != nil {
		return s.p.streamError(c.Error)
	}
	if c.Usage != nil {
		s.usage = c.Usage
	}
	for _, choice := range c.Choices {
		if choice.Error != nil {
			return s.p.streamError(choice.Error)
		}
		s.delta(choice.Delta)
		s.delta(choice.Message)
		if choice.FinishReason != "" {
			s.finish = choice.FinishReason
		}
	}
	return nil
}

func (s *stream) delta(d wireDelta) {
	thinking := d.ReasoningContent
	if thinking == "" {
		thinking = d.Reasoning
	}
	if thinking != "" {
		s.release(&s.contentKey, harness.EventText)
		s.reasoning.WriteString(string(thinking))
		s.emit(harness.EventThinking, s.reasoningKey.write(string(thinking)))
	}
	for _, t := range []text{d.Content, d.Refusal} {
		if t != "" {
			s.release(&s.reasoningKey, harness.EventThinking)
			s.content.WriteString(string(t))
			s.emit(harness.EventText, s.contentKey.write(string(t)))
		}
	}
	for _, cd := range d.ToolCalls {
		c := s.callFor(cd)
		if c.id == "" {
			c.id = cd.ID
		}
		if c.name == "" {
			c.name = s.p.mask(cd.Function.Name)
		}
		// Masked whole in result(): the arguments are not streamed out, so a
		// key split over fragments is gone by the time anyone reads them.
		c.args.WriteString(string(cd.Function.Arguments))
	}
}

// emit announces a masked fragment. One the key mask is still holding back
// comes out empty and waits.
func (s *stream) emit(kind string, delta string) {
	if delta != "" {
		s.onEvent(harness.ProviderEvent{Type: kind, Delta: delta})
	}
}

// release announces what a key mask holds, so that text of the other kind does
// not overtake it: the events keep the order the server sent them in.
func (s *stream) release(m *keyMask, kind string) { s.emit(kind, m.release()) }

// callFor is the call a delta belongs to. The index decides; id and name come
// with a call's first fragment only, so where the index is missing, or one
// index is reused for several calls, a fragment that brings a name under
// another id starts a new call.
func (s *stream) callFor(cd wireCallDelta) *call {
	var cur *call
	if cd.Index != nil {
		cur = s.byIndex[*cd.Index]
	} else if len(s.calls) > 0 {
		cur = s.calls[len(s.calls)-1]
	}
	starts := cur == nil
	if !starts && cd.Function.Name != "" {
		if cd.ID != "" {
			starts = cd.ID != cur.id
		} else {
			starts = cd.Index == nil
		}
	}
	if !starts {
		return cur
	}
	c := &call{}
	s.calls = append(s.calls, c)
	if cd.Index != nil {
		s.byIndex[*cd.Index] = c
	}
	return c
}

func (s *stream) result() (harness.ProviderResult, error) {
	res := harness.ProviderResult{Content: s.p.mask(s.content.String())}
	switch {
	case s.finish == "content_filter":
		// Like a refusal: an answer the loop must not take for a normal one.
		return res, harness.Permanent("content_filter",
			fmt.Errorf("%s: yanıt içerik filtresine takıldı (finish_reason: content_filter)", s.p.preset.Name))
	case transientFinish[s.finish]:
		return res, harness.Transient(s.finish, fmt.Errorf("%s: sunucu yanıtı yarıda kesti (finish_reason: %s)", s.p.preset.Name, s.finish))
	case s.finish == "error":
		return res, harness.Permanent("stream_error", errors.New(s.p.preset.Name+": sunucu yanıtı hatayla bitirdi (finish_reason: error)"))
	}

	truncated := s.finish == "length"
	for _, c := range s.calls {
		if c.name == "" {
			continue
		}
		args := strings.TrimSpace(c.args.String())
		if truncated && args != "" && !json.Valid([]byte(args)) {
			// The output limit cut this call's arguments; running half of
			// them is worse than the call not being there.
			continue
		}
		tc := harness.ToolCall{ID: c.id, Name: c.name, Input: toolInput(s.p.maskArguments(args))}
		if tc.ID == "" || s.p.mask(tc.ID) != tc.ID {
			// An id that quotes the key is replaced whole: it has to stay
			// unique, which a masked one need not be.
			tc.ID = s.p.newCallID()
		}
		res.ToolCalls = append(res.ToolCalls, tc)
		s.onEvent(harness.ProviderEvent{Type: harness.EventToolUse, ToolID: tc.ID, ToolName: tc.Name, Input: tc.Input})
	}
	// Derived from what arrived before what finish_reason says: several
	// servers report "stop" on an answer that calls tools, and the loop's
	// decision to continue hinges on this.
	switch {
	case len(res.ToolCalls) > 0:
		res.StopReason = harness.StopToolUse
	case truncated:
		res.StopReason = harness.StopMaxTokens
	default:
		res.StopReason = harness.StopEndTurn
	}
	if s.p.preset.ReasoningField != "" {
		res.Reasoning = s.p.mask(s.reasoning.String())
	}
	if u := s.usage; u != nil {
		// ProviderResult.InputTokens is the uncached part only; clamped so a
		// malformed usage cannot produce a negative count.
		cached := max(u.PromptTokensDetails.CachedTokens, u.PromptCacheHitTokens, u.CachedTokens, 0)
		cached = min(cached, max(u.PromptTokens, 0))
		res.InputTokens = max(u.PromptTokens, 0) - cached
		res.CacheReadInputTokens = cached
		res.OutputTokens = max(u.CompletionTokens, 0)
	}
	return res, nil
}

// toolInput is a call's arguments as valid JSON, whatever the model sent: the
// conversation is saved as JSON, and one broken RawMessage would make all of
// it unsavable. Broken arguments become a JSON string, which the tool refuses
// with an error the model reads.
func toolInput(args string) json.RawMessage {
	switch {
	case args == "" || args == "null":
		return json.RawMessage("{}")
	case json.Valid([]byte(args)):
		return json.RawMessage(args)
	}
	quoted, _ := json.Marshal(args)
	return quoted
}

// randRead is a variable so that a test can choose a call id's bytes.
var randRead = rand.Read

// newCallID names a call the server gave no usable id: the id links the result
// back to its call, and must not repeat over the conversation. It never
// contains the account's key.
func (p *Provider) newCallID() string {
	var b [8]byte
	_, _ = randRead(b[:])
	id := "call_" + hex.EncodeToString(b[:])
	if p.key != "" && strings.Contains(id, p.key) {
		// Without its first byte the key cannot occur. The id has no 'x', so
		// a key found in it starts with another byte: the swap removes every
		// one of those, and ids of different random bytes stay different.
		id = strings.ReplaceAll(id, p.key[:1], "x")
	}
	return id
}
