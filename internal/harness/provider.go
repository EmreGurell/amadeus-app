// Package harness runs Amadeus's own tool-execution loop (Amadeus#20).
//
// Until now Amadeus was a harness of harnesses: it routed to claude/codex/
// ollama and each of those owned its own loop, its own tools and its own
// permission model. That capped Amadeus's feature surface at the intersection
// of what every wrapped CLI happened to support, and every new provider
// narrowed the intersection further. Two concrete costs from this project's
// own history: `thinking` events arrived in three incompatible shapes
// (Amadeus#19), and "attach a tool to an agent" needed one mechanism per brand
// (Amadeus#13).
//
// Here the loop belongs to Amadeus. Tools, approval, receipts and memory are
// defined once, and a Provider is only a translation from one API's wire
// format into the types below.
package harness

import (
	"context"
	"encoding/json"

	"amadeus/internal/router"
)

// Role values for Message. Deliberately provider-neutral: adapters translate
// to and from their own vocabulary, so a conversation started on one provider
// can be resumed on another.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// Stop reasons a Provider can report.
const (
	// StopEndTurn - the model finished and produced a final answer.
	StopEndTurn = "end_turn"
	// StopToolUse - the model wants tools run; the loop executes them and
	// calls the provider again.
	StopToolUse = "tool_use"
	// StopMaxTokens - the model hit its output limit mid-answer.
	StopMaxTokens = "max_tokens"
)

// Message is one turn in the conversation, in the harness's own shape rather
// than any provider's.
//
// This type is what gets persisted for restart durability, and that is why it
// is neutral: a paused session has to be resumable, and pinning it to the wire
// format of whichever provider happened to serve it would make a paused
// conversation hostage to that provider still being reachable.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content,omitempty"`
	// ToolCalls is set on an assistant message that asked for tools.
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// Reasoning is the model's reasoning text of an assistant message, kept
	// only when the adapter has to send it back (ProviderResult.Reasoning,
	// H3.1b): some Chat Completions backends refuse a tool conversation
	// whose earlier assistant messages lost it. Empty from every other
	// adapter, so their conversations keep their bytes.
	Reasoning string `json:"reasoning,omitempty"`
	// ToolCallID and IsError are set on a tool result message, linking it back
	// to the call it answers.
	ToolCallID string `json:"tool_call_id,omitempty"`
	IsError    bool   `json:"is_error,omitempty"`
	// ToolName travels with the result because some providers need it on the
	// way back in, and because a persisted conversation should be readable
	// without cross-referencing ids.
	ToolName string `json:"tool_name,omitempty"`
	// MidTurn marks a user message that was handed to a Run while it was in
	// progress (RunRequest.PendingInput, H2.8a) rather than starting one. It
	// is persisted with the conversation so an adapter serializes it the same
	// way on every later request (prompt-prefix rule): the Anthropic adapter
	// puts it in the same user message as the tool results right before it.
	// Content is exactly what the user wrote.
	MidTurn bool `json:"mid_turn,omitempty"`
	// TurnID names the gateway turn that added this message to the
	// conversation (RunRequest.TurnID; empty when the caller gave none, and
	// on every message saved before it existed). It is bookkeeping only and
	// never reaches a provider: a retried turn uses it to see that its own
	// result is already in the saved conversation (N39), which comparing
	// texts could not tell apart from the same words written in a new turn.
	TurnID string `json:"turn_id,omitempty"`
	// TurnEnd is set on the last message of a marked Run that returned
	// without an error: how it ended. A retried turn that finds its result
	// saved ends it from this the way the Run did (N39), because the end
	// lives in the same saved conversation, written in one go with it. Nil on
	// every other message, on a Run without TurnID and on conversations saved
	// before it existed. Bookkeeping only, like TurnID.
	TurnEnd *TurnEnd `json:"turn_end,omitempty"`
	// Summary marks the user message a compaction wrote in place of the
	// summarized part (summaryBlock). Readers that take something back from
	// that block (the TodoWrite list, H2.9e) trust it only with this mark:
	// the text alone is what any user message or pasted tool output can
	// imitate. Never reaches a provider; false on every summary saved before
	// it existed, which is then read as an ordinary user message.
	Summary bool `json:"summary,omitempty"`
	// Media lists the images a tool result showed the model (H2.9a-2), set
	// only on a successful tool result message of a model that takes image
	// input. References only: the bytes live in the media store
	// (WithMediaStore) under SHA256 and are read back by the adapter while
	// it builds a request (ProviderRequest.Media). Content keeps the tool's
	// text summary, so a reader that ignores this field (an older gateway)
	// still has the text.
	Media []MediaRef `json:"media,omitempty"`
	// Memory is the session's memory bookkeeping (H4.1a, memory_pin.go): on
	// the first message the pinned memory block, on a user message an update
	// about layers another session changed, on a Memory tool result what this
	// session wrote. Saved with the conversation, so every path that keeps a
	// conversation keeps the pin. Never sent as a field: a request carries an
	// update as text in the user message (withMemoryNotes) and nothing else.
	Memory *MemoryMark `json:"memory,omitempty"`
}

// MediaRef names one stored image: what the adapter needs to send it and
// what a placeholder needs to describe it when it cannot be sent.
type MediaRef struct {
	MIME string `json:"mime"`
	// SHA256 is the lower-case hex digest of the prepared bytes (what the
	// model is sent, after any downscaling), the media store's key.
	SHA256 string `json:"sha256"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	// Bytes is the length of the prepared bytes (not base64).
	Bytes int `json:"bytes"`
	// Name is the base name of the path the tool was asked for (no
	// directory, control characters removed, at most 80 characters); empty
	// when the call had none. Placeholders use it. The full path stays in
	// the tool call's own input only.
	Name string `json:"name,omitempty"`
}

// CleanName is Name as every consumer must use it: passed through the same
// cleaner the tool used (mediaBaseName), so an old or hand-edited reference
// that carries a full path never puts a directory into a placeholder, a
// derived message or the request log.
func (r MediaRef) CleanName() string { return mediaBaseName(r.Name) }

// UnmarshalJSON cleans Name where a reference is read back from a saved
// conversation (paused session, session history), so whatever was stored
// leaves the decoder in the shape a tool writes.
func (r *MediaRef) UnmarshalJSON(data []byte) error {
	type plain MediaRef
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*r = MediaRef(p)
	r.Name = r.CleanName()
	return nil
}

// MediaReader returns stored image bytes by digest (MediaRef.SHA256).
type MediaReader interface {
	ReadMedia(sha256 string) ([]byte, error)
}

// MediaStore is a MediaReader the loop can also write to.
type MediaStore interface {
	MediaReader
	// PutMedia stores data and returns its digest; storing the same bytes
	// twice keeps one copy.
	PutMedia(data []byte) (string, error)
}

// TurnEnd is how a marked Run ended: the counters of its done event, or, for
// a Run that stopped at the turn limit, the error it reported. Only what the
// done or error event already carried to the client and the session log; no
// conversation text.
type TurnEnd struct {
	// Stop is the error message of a Run that did not finish its work (the
	// turn limit); empty when it ended normally.
	Stop                     string   `json:"stop,omitempty"`
	InputTokens              int      `json:"input_tokens,omitempty"`
	OutputTokens             int      `json:"output_tokens,omitempty"`
	CacheReadInputTokens     int      `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens int      `json:"cache_creation_input_tokens,omitempty"`
	CostUSD                  *float64 `json:"cost_usd,omitempty"`
	ContextTokens            int      `json:"context_tokens,omitempty"`
	ContextWindow            int      `json:"context_window,omitempty"`
}

// turnEndOf is the end a done event describes; DoneEvent turns it back into
// the same event.
func turnEndOf(done router.StreamEvent) *TurnEnd {
	end := &TurnEnd{
		InputTokens:              done.InputTokens,
		OutputTokens:             done.OutputTokens,
		CacheReadInputTokens:     done.CacheReadInputTokens,
		CacheCreationInputTokens: done.CacheCreationInputTokens,
		ContextTokens:            done.ContextTokens,
		ContextWindow:            done.ContextWindow,
	}
	if done.CostUSD != nil {
		cost := *done.CostUSD
		end.CostUSD = &cost
	}
	return end
}

// DoneEvent is the done event a Run that ended normally emitted.
func (e *TurnEnd) DoneEvent() router.StreamEvent {
	done := router.StreamEvent{
		Type:                     "done",
		InputTokens:              e.InputTokens,
		OutputTokens:             e.OutputTokens,
		CacheReadInputTokens:     e.CacheReadInputTokens,
		CacheCreationInputTokens: e.CacheCreationInputTokens,
		ContextTokens:            e.ContextTokens,
		ContextWindow:            e.ContextWindow,
	}
	if e.CostUSD != nil {
		cost := *e.CostUSD
		done.CostUSD = &cost
	}
	return done
}

// markTurnEnd puts end on the last message of messages when turnID added it.
func markTurnEnd(messages []Message, turnID string, end *TurnEnd) {
	if n := len(messages); n > 0 && turnID != "" && messages[n-1].TurnID == turnID {
		messages[n-1].TurnEnd = end
	}
}

// HasTurn reports whether turnID added any message to messages. An empty
// turnID never matches, so an unmarked conversation reads as before.
func HasTurn(messages []Message, turnID string) bool {
	if turnID == "" {
		return false
	}
	for _, m := range messages {
		if m.TurnID == turnID {
			return true
		}
	}
	return false
}

// TurnEndOf returns the TurnEnd of the last message turnID added: how a saved
// turn ended, nil when that is not recorded (or the turn is absent).
func TurnEndOf(messages []Message, turnID string) *TurnEnd {
	if turnID == "" {
		return nil
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].TurnID == turnID {
			return messages[i].TurnEnd
		}
	}
	return nil
}

// ToolCall is one tool invocation requested by the model.
type ToolCall struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// ToolSchema describes one available tool to a provider. Mirrors
// tools.Schema; kept as its own type so provider adapters do not import the
// tools package and cannot reach past the schema into execution.
type ToolSchema struct {
	Name        string
	Description string
	Parameters  json.RawMessage
}

// ProviderRequest is one turn's input.
//
// Prompt-prefix rule (H2.2a). Provider prompt caches match on a prefix in the
// order tools -> system -> messages; one changed byte re-bills everything
// after it. The loop therefore guarantees, and tests pin
// (promptcache_test.go, engine's TestBuildIsDeterministic, the anthropic
// adapter's TestEachRequestExtendsThePreviousOnTheWire):
//
//   - Within one Run (and the Run a Resume continues into), every request
//     carries byte-identical Tools and System, and Messages only grow at the
//     end: no earlier message is rewritten, reordered or dropped.
//   - The one deliberate exception is compaction (H2.7a, compact.go): when
//     the context passes its threshold the conversation is rewritten once,
//     down to well below it, and grows only at the end again from there.
//     Tools and System stay byte-identical even then, and the summary request
//     itself extends the previous request's prefix (a cache hit). Below the
//     threshold nothing is ever rewritten.
//   - Two engine Builds from the same inputs produce the same tool list in
//     the same order and the same system prompt: no timestamps, random ids
//     or unordered map iteration in either.
//
// Content that changes System changes the prefix at the next Run, so
// per-turn content is kept out of it: per-message skill instructions travel in
// that turn's user message (H2.2c). What still changes System between turns is
// the memory block after a Memory write, and project context when a caller
// passes it (no native chat path does yet; the CLI chat path pins the project
// source index to its chat session and leaves edited project instructions
// live). Cache markers are the adapter's business and never appear here, so
// the request log keeps exactly what the loop sent.
type ProviderRequest struct {
	System   string
	Messages []Message
	// Images are base64 images for the last user message. Only the CLI
	// executor's Ollama attachment path sets it; the native loop never does
	// (its images travel as Message.Media).
	Images    []string
	Tools     []ToolSchema
	Model     string
	MaxTokens int
	// Media is where an adapter reads the bytes of Message.Media (H2.9a-2).
	// Not part of what was sent and not recorded by the request log: the
	// messages carry the references, and the same references always read
	// back the same bytes. Nil, or a blob it cannot return, makes the adapter
	// send MediaMissingPlaceholder for that image instead of failing.
	Media MediaReader
}

// ProviderEvent is a piece of a response as it arrives.
//
// Granularity is whole content blocks, not sub-token deltas - the same choice
// router.StreamEvent already made (Amadeus#18) and for the same reason: only
// some providers expose token-level streaming, and normalizing at the finer
// granularity would make one brand feel smoother than another for no product
// reason.
type ProviderEvent struct {
	Type     string // "text" | "thinking" | "tool_use" | "notice"
	Delta    string
	ToolID   string
	ToolName string
	Input    json.RawMessage
}

// Event types a Provider can emit.
const (
	EventText     = "text"
	EventThinking = "thinking"
	EventToolUse  = "tool_use"
	// EventNotice is a line for the person about this request (Delta), never
	// part of the answer or of the conversation.
	EventNotice = "notice"
)

// ProviderResult is what one completed turn produced.
type ProviderResult struct {
	StopReason string
	Content    string
	ToolCalls  []ToolCall
	// Reasoning is the reasoning text the loop must keep with the assistant
	// message (Message.Reasoning); set only by an adapter that sends it back.
	// Showing reasoning to the user is EventThinking's business.
	Reasoning string
	// InputTokens is the uncached input the provider billed at the normal
	// rate. The cache counters are separate and NOT included in it (that is
	// how Anthropic reports them); providers without a prompt cache leave
	// them 0.
	InputTokens              int
	OutputTokens             int
	CacheReadInputTokens     int
	CacheCreationInputTokens int
	CostUSD                  *float64
}

// Provider is one model backend the harness can drive.
//
// Complete sends a single turn and streams the response through onEvent as it
// arrives. It returns when that turn ends - either the model produced tool
// calls (the loop runs them and calls Complete again) or it produced a final
// answer. The provider never executes a tool and never decides whether one is
// allowed; those belong to the loop and the approval gate, which is the whole
// point of owning the loop.
type Provider interface {
	Complete(ctx context.Context, req ProviderRequest, onEvent func(ProviderEvent)) (ProviderResult, error)
}
