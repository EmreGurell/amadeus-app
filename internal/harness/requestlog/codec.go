package requestlog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"unicode/utf8"

	"amadeus/internal/harness"
)

// The stored encoding is JSON, but NOT harness.MarshalMessages. Plain
// encoding/json would quietly change what was sent in three ways, each of
// which breaks "byte for byte":
//
//   - a json.RawMessage (tool call input, tool parameters) is re-compacted and
//     HTML-escaped on the way out, so whitespace and '<' come back different;
//   - a string holding invalid UTF-8 (raw tool output can) is rewritten with
//     U+FFFD;
//   - nil and empty slices collapse into one another.
//
// So every string and raw-bytes field goes through xstr, which is a plain
// JSON string when the bytes are valid UTF-8 and {"b64": ...} otherwise, and
// raw JSON is carried as a string of its exact bytes, never re-parsed. Slices
// whose nil-ness matters are pointers: absent means nil, [] means empty.

// xstr is a string (or raw bytes) that survives a JSON round trip unchanged.
type xstr string

type b64Form struct {
	B64 []byte `json:"b64"`
}

func (s xstr) MarshalJSON() ([]byte, error) {
	if utf8.ValidString(string(s)) {
		return json.Marshal(string(s))
	}
	return json.Marshal(b64Form{B64: []byte(s)})
}

func (s *xstr) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '{' {
		var v b64Form
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*s = xstr(v.B64)
		return nil
	}
	var v string
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*s = xstr(v)
	return nil
}

// rawPtr carries a json.RawMessage, keeping nil distinct from empty.
func rawPtr(b json.RawMessage) *xstr {
	if b == nil {
		return nil
	}
	s := xstr(b)
	return &s
}

func rawFrom(p *xstr) json.RawMessage {
	if p == nil {
		return nil
	}
	out := make(json.RawMessage, len(*p)) // non-nil even when empty
	copy(out, *p)
	return out
}

type wireToolCall struct {
	ID    xstr  `json:"id"`
	Name  xstr  `json:"name"`
	Input *xstr `json:"input,omitempty"`
}

// wireMessage has no harness.Message.Memory: a request never carries it (the
// loop turns a memory update into the user message's text and drops the mark,
// harness.withMemoryNotes), so there is nothing to store and Reconstruct
// stays exact.
type wireMessage struct {
	Role       xstr            `json:"role"`
	Content    xstr            `json:"content,omitempty"`
	ToolCalls  *[]wireToolCall `json:"tool_calls,omitempty"`
	Reasoning  xstr            `json:"reasoning,omitempty"`
	ToolCallID xstr            `json:"tool_call_id,omitempty"`
	IsError    bool            `json:"is_error,omitempty"`
	ToolName   xstr            `json:"tool_name,omitempty"`
	MidTurn    bool            `json:"mid_turn,omitempty"`
	TurnID     xstr            `json:"turn_id,omitempty"`
	TurnEnd    *wireTurnEnd    `json:"turn_end,omitempty"`
	// Summary is omitted when false, so every message without the mark
	// encodes exactly as before the field existed.
	Summary bool `json:"summary,omitempty"`
	// Media is nil (omitted) for a message without images, so such a
	// message encodes exactly as before the field existed.
	Media *[]wireMediaRef `json:"media,omitempty"`
}

// wireMediaRef is a harness.MediaRef: the reference only, never the bytes
// (H2.9a-2).
type wireMediaRef struct {
	MIME   xstr `json:"mime"`
	SHA256 xstr `json:"sha256"`
	Width  int  `json:"width"`
	Height int  `json:"height"`
	Bytes  int  `json:"bytes"`
	Name   xstr `json:"name,omitempty"`
}

func toWireMedia(refs []harness.MediaRef) *[]wireMediaRef {
	if refs == nil {
		return nil
	}
	out := make([]wireMediaRef, len(refs))
	for i, r := range refs {
		out[i] = wireMediaRef{MIME: xstr(r.MIME), SHA256: xstr(r.SHA256), Width: r.Width, Height: r.Height, Bytes: r.Bytes, Name: xstr(r.CleanName())}
	}
	return &out
}

func fromWireMedia(p *[]wireMediaRef) []harness.MediaRef {
	if p == nil {
		return nil
	}
	out := make([]harness.MediaRef, len(*p))
	for i, r := range *p {
		out[i] = harness.MediaRef{MIME: string(r.MIME), SHA256: string(r.SHA256), Width: r.Width, Height: r.Height, Bytes: r.Bytes, Name: string(r.Name)}
		out[i].Name = out[i].CleanName()
	}
	return out
}

type wireTurnEnd struct {
	Stop                     xstr     `json:"stop,omitempty"`
	InputTokens              int      `json:"input_tokens,omitempty"`
	OutputTokens             int      `json:"output_tokens,omitempty"`
	CacheReadInputTokens     int      `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens int      `json:"cache_creation_input_tokens,omitempty"`
	CostUSD                  *float64 `json:"cost_usd,omitempty"`
	ContextTokens            int      `json:"context_tokens,omitempty"`
	ContextWindow            int      `json:"context_window,omitempty"`
}

// toWireTurnEnd keeps nil distinct from an empty end, like the slices above.
func toWireTurnEnd(e *harness.TurnEnd) *wireTurnEnd {
	if e == nil {
		return nil
	}
	return &wireTurnEnd{
		Stop:                     xstr(e.Stop),
		InputTokens:              e.InputTokens,
		OutputTokens:             e.OutputTokens,
		CacheReadInputTokens:     e.CacheReadInputTokens,
		CacheCreationInputTokens: e.CacheCreationInputTokens,
		CostUSD:                  copyCost(e.CostUSD),
		ContextTokens:            e.ContextTokens,
		ContextWindow:            e.ContextWindow,
	}
}

func fromWireTurnEnd(w *wireTurnEnd) *harness.TurnEnd {
	if w == nil {
		return nil
	}
	return &harness.TurnEnd{
		Stop:                     string(w.Stop),
		InputTokens:              w.InputTokens,
		OutputTokens:             w.OutputTokens,
		CacheReadInputTokens:     w.CacheReadInputTokens,
		CacheCreationInputTokens: w.CacheCreationInputTokens,
		CostUSD:                  copyCost(w.CostUSD),
		ContextTokens:            w.ContextTokens,
		ContextWindow:            w.ContextWindow,
	}
}

func copyCost(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

type wireTool struct {
	Name        xstr  `json:"name"`
	Description xstr  `json:"description"`
	Parameters  *xstr `json:"parameters,omitempty"`
}

func toWireCalls(calls []harness.ToolCall) *[]wireToolCall {
	if calls == nil {
		return nil
	}
	out := make([]wireToolCall, len(calls))
	for i, c := range calls {
		out[i] = wireToolCall{ID: xstr(c.ID), Name: xstr(c.Name), Input: rawPtr(c.Input)}
	}
	return &out
}

func fromWireCalls(p *[]wireToolCall) []harness.ToolCall {
	if p == nil {
		return nil
	}
	out := make([]harness.ToolCall, len(*p))
	for i, c := range *p {
		out[i] = harness.ToolCall{ID: string(c.ID), Name: string(c.Name), Input: rawFrom(c.Input)}
	}
	return out
}

// encodeMessage is the canonical byte form of one message: deterministic, so
// the same message always encodes to the same bytes, which is what the prefix
// comparison relies on.
func encodeMessage(m harness.Message) ([]byte, error) {
	return json.Marshal(wireMessage{
		Role:       xstr(m.Role),
		Content:    xstr(m.Content),
		ToolCalls:  toWireCalls(m.ToolCalls),
		Reasoning:  xstr(m.Reasoning),
		ToolCallID: xstr(m.ToolCallID),
		IsError:    m.IsError,
		ToolName:   xstr(m.ToolName),
		MidTurn:    m.MidTurn,
		TurnID:     xstr(m.TurnID),
		TurnEnd:    toWireTurnEnd(m.TurnEnd),
		Summary:    m.Summary,
		Media:      toWireMedia(m.Media),
	})
}

func decodeMessages(b []byte) ([]harness.Message, error) {
	var wire *[]wireMessage
	if err := json.Unmarshal(b, &wire); err != nil {
		return nil, err
	}
	if wire == nil {
		return nil, nil
	}
	out := make([]harness.Message, len(*wire))
	for i, w := range *wire {
		out[i] = harness.Message{
			Role:       string(w.Role),
			Content:    string(w.Content),
			ToolCalls:  fromWireCalls(w.ToolCalls),
			Reasoning:  string(w.Reasoning),
			ToolCallID: string(w.ToolCallID),
			IsError:    w.IsError,
			ToolName:   string(w.ToolName),
			MidTurn:    w.MidTurn,
			TurnID:     string(w.TurnID),
			TurnEnd:    fromWireTurnEnd(w.TurnEnd),
			Summary:    w.Summary,
			Media:      fromWireMedia(w.Media),
		}
	}
	return out, nil
}

// joinArray builds a JSON array from already-encoded elements. nilSlice
// writes null, which decodes back to a nil slice.
func joinArray(elems [][]byte, nilSlice bool) []byte {
	if nilSlice {
		return []byte("null")
	}
	return append(append([]byte("["), bytes.Join(elems, []byte(","))...), ']')
}

func encodeTools(tools []harness.ToolSchema) ([]byte, error) {
	if tools == nil {
		return []byte("null"), nil
	}
	wire := make([]wireTool, len(tools))
	for i, t := range tools {
		wire[i] = wireTool{Name: xstr(t.Name), Description: xstr(t.Description), Parameters: rawPtr(t.Parameters)}
	}
	return json.Marshal(wire)
}

func decodeTools(b []byte) ([]harness.ToolSchema, error) {
	var wire *[]wireTool
	if err := json.Unmarshal(b, &wire); err != nil {
		return nil, err
	}
	if wire == nil {
		return nil, nil
	}
	out := make([]harness.ToolSchema, len(*wire))
	for i, w := range *wire {
		out[i] = harness.ToolSchema{Name: string(w.Name), Description: string(w.Description), Parameters: rawFrom(w.Parameters)}
	}
	return out, nil
}

func encodeStrings(v []string) ([]byte, error) {
	if v == nil {
		return []byte("null"), nil
	}
	wire := make([]xstr, len(v))
	for i, s := range v {
		wire[i] = xstr(s)
	}
	return json.Marshal(wire)
}

func decodeStrings(b []byte) ([]string, error) {
	var wire *[]xstr
	if err := json.Unmarshal(b, &wire); err != nil {
		return nil, err
	}
	if wire == nil {
		return nil, nil
	}
	out := make([]string, len(*wire))
	for i, s := range *wire {
		out[i] = string(s)
	}
	return out, nil
}

func encodeToolCalls(calls []harness.ToolCall) ([]byte, error) {
	return json.Marshal(toWireCalls(calls))
}

func decodeToolCalls(b []byte) ([]harness.ToolCall, error) {
	var wire *[]wireToolCall
	if err := json.Unmarshal(b, &wire); err != nil {
		return nil, err
	}
	return fromWireCalls(wire), nil
}

// chainDigests returns d[0..n] where d[0] is the empty digest and
// d[i] = sha256(d[i-1] || encoded message i). d[k] identifies the first k
// messages exactly (up to SHA-256), so "is the parent's conversation a prefix
// of this one" is a single comparison of d[len(parent)] against the digest
// stored on the parent, without reading the parent's messages back.
func chainDigests(encoded [][]byte) [][]byte {
	out := make([][]byte, len(encoded)+1)
	out[0] = make([]byte, sha256.Size)
	for i, e := range encoded {
		h := sha256.New()
		h.Write(out[i])
		h.Write(e)
		out[i+1] = h.Sum(nil)
	}
	return out
}

func hexHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func encodeAll(messages []harness.Message) ([][]byte, error) {
	out := make([][]byte, len(messages))
	for i, m := range messages {
		b, err := encodeMessage(m)
		if err != nil {
			return nil, fmt.Errorf("requestlog: mesaj %d kodlanamadı: %w", i, err)
		}
		out[i] = b
	}
	return out, nil
}
