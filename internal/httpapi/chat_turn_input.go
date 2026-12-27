package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"

	"amadeus/internal/harness"
	"amadeus/internal/router"
)

// A main chat turn (/v1/chat/stream) takes messages while it runs (N41): the
// desktop posts the head of its queue to POST /v1/chat/turns/{id}/input, the
// gateway writes it to the running Claude CLI process (router.TurnInput, the
// same channel queued harness turns use since H2.8b), and the turn's stream
// carries a user_message event once the CLI starts on it - at the CLI's own
// echo, not at acceptance, so the transcript only ever shows what the model
// read. A message the CLI never started on gets no event; the turn's done (or
// terminal error) lists it in unprocessed_inputs and the client sends it again
// as a turn of its own, as it did before.
//
// A native main chat turn (H3.6c) takes messages through the same endpoint,
// with the same answers: they wait in the turn's own in-memory queue
// (chatTurnInput.take, the loop's RunRequest.PendingInput) until the loop
// reaches a boundary (after a response's tool results, at the end of a
// response without tools) and announces each with a user_message event as it
// takes it. The queue closes as soon as the loop returns, before the
// conversation is saved (closeNative): a message that arrives later is
// refused (turn_ending), one still queued then is listed in unprocessed_inputs.
// The gateway never carries a message over to another turn.

// Refusal reasons of the input endpoint (409 {"status":"refused","reason"}).
const (
	chatInputNotClaude       = "not_claude"
	chatInputBranchFirstTurn = "branch_first_turn"
	chatInputAttachments     = "attachments"
	chatInputCompact         = "compact"
	chatInputSlashCommand    = "slash_command"
	// The turn's process never opened its input: not started yet, a CLI
	// without --replay-user-messages, an executor that cannot take input.
	chatInputUnavailable = "input_unavailable"
	// The turn's input was open and is not any more: its result is in, a
	// reservation is open, or the turn is failing.
	chatInputTurnEnding = "turn_ending"
	chatInputTooMany    = "too_many_inputs"
)

// maxChatTurnInputs bounds the answers one turn remembers (idempotency).
const maxChatTurnInputs = 128

// maxChatInputBody bounds the endpoint's request body.
const maxChatInputBody = 1 << 20

// chatTurnInputs maps running main chat turns to their input, by turn id. A
// turn is in it from right after the registry starts it until RouteStream
// returns; the endpoint answers 404 for any other id.
type chatTurnInputs struct {
	mu     sync.Mutex
	byTurn map[string]*chatTurnInput
	// stopHooks hears of every message tried (H8.1d); nil without them.
	stopHooks *chatStopHooks
}

func (s *chatTurnInputs) hooks() *chatStopHooks {
	if s == nil {
		return nil
	}
	return s.stopHooks
}

func newChatTurnInputs() *chatTurnInputs {
	return &chatTurnInputs{byTurn: make(map[string]*chatTurnInput)}
}

func (s *chatTurnInputs) add(turnID string, in *chatTurnInput) {
	if s == nil || in == nil {
		return
	}
	s.mu.Lock()
	s.byTurn[turnID] = in
	s.mu.Unlock()
}

func (s *chatTurnInputs) remove(turnID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	delete(s.byTurn, turnID)
	s.mu.Unlock()
}

func (s *chatTurnInputs) get(turnID string) *chatTurnInput {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byTurn[turnID]
}

type chatInputAnswer struct {
	status int
	reason string
}

// chatTurnInput is one main chat turn's side of the channel.
type chatTurnInput struct {
	// refusal, when set, is why this turn takes no input at all; input is
	// then nil.
	refusal string
	input   *router.TurnInput
	// native: a native turn's messages wait in queue until the loop takes
	// them (take); closed once the loop has returned (closeNative).
	native bool

	mu      sync.Mutex
	opened  bool
	ended   bool
	queue   []harness.PendingInput
	closed  bool
	answers map[string]chatInputAnswer // by client_message_id
	// accepted: ids handed (or being handed) to the CLI, in order.
	// processed: those the CLI started on (a user_message event went out).
	accepted  []string
	processed map[string]bool
}

// newChatTurnInput decides once, before the turn starts, whether it can take
// input: a native turn that is not a compaction (H3.6c), and a plain Claude
// turn (the router opens the channel only on its plain streamed path; a
// branch's first turn, an attachment turn and a compaction never do). A
// native turn is told apart first: its brand is never "claude".
func newChatTurnInput(turn *chatTurn) *chatTurnInput {
	in := &chatTurnInput{answers: make(map[string]chatInputAnswer), processed: make(map[string]bool)}
	switch {
	case turn.native != nil && turn.body.compact():
		in.refusal = chatInputCompact
	case turn.native != nil:
		in.native = true
	case turn.brand != "claude":
		in.refusal = chatInputNotClaude
	case turn.body.compact():
		in.refusal = chatInputCompact
	case turn.body.Fork != nil:
		in.refusal = chatInputBranchFirstTurn
	case len(turn.body.Attachments) > 0 || len(turn.attachments) > 0:
		in.refusal = chatInputAttachments
	default:
		in.input = router.NewTurnInput(in.markOpened).EmitProcessed()
	}
	return in
}

// turnInput is what the turn's StreamRequest carries (nil: none).
func (in *chatTurnInput) turnInput() *router.TurnInput {
	if in == nil {
		return nil
	}
	return in.input
}

// pendingInput is what a native turn's RunRequest carries (nil: none).
func (in *chatTurnInput) pendingInput() harness.PendingInputSource {
	if in == nil || !in.native {
		return nil
	}
	return in.take
}

// take hands the loop every queued message, in order; it owns them from here
// and announces each (user_message). Nothing once the queue is closed.
func (in *chatTurnInput) take(context.Context) []harness.PendingInput {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.closed {
		return nil
	}
	out := in.queue
	in.queue = nil
	return out
}

// closeNative: the native loop has returned and takes nothing more. A
// message given from here is refused; those still queued are the turn's
// unprocessed_inputs.
func (in *chatTurnInput) closeNative() {
	if in == nil {
		return
	}
	in.mu.Lock()
	in.closed = true
	in.mu.Unlock()
}

func (in *chatTurnInput) markOpened() {
	in.mu.Lock()
	in.opened = true
	in.mu.Unlock()
}

// end: RouteStream has returned; nothing more is taken.
func (in *chatTurnInput) end() {
	if in == nil {
		return
	}
	in.mu.Lock()
	in.ended = true
	in.mu.Unlock()
}

// observe runs for every event of the turn before it is journaled and
// emitted: it records which messages the CLI started on, drops a repeated
// user_message for the same id, and puts unprocessed_inputs on the turn's
// done and terminal error. ok false: drop the event.
func (in *chatTurnInput) observe(ev router.StreamEvent) (router.StreamEvent, bool) {
	if in == nil || (in.input == nil && !in.native) {
		return ev, true
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	switch {
	case ev.Type == "user_message":
		if ev.InputID != "" {
			if in.processed[ev.InputID] {
				return ev, false
			}
			in.processed[ev.InputID] = true
		}
	case ev.Type == "done" || (ev.Type == "error" && ev.Terminal):
		ev.UnprocessedInputs = in.unprocessedLocked()
	}
	return ev, true
}

// unprocessed lists, in order, the accepted messages the CLI never started on.
func (in *chatTurnInput) unprocessed() []string {
	if in == nil {
		return nil
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.unprocessedLocked()
}

func (in *chatTurnInput) unprocessedLocked() []string {
	var ids []string
	for _, id := range in.accepted {
		if !in.processed[id] {
			ids = append(ids, id)
		}
	}
	return ids
}

// give hands one message to the running turn. Calls for one turn are
// serialized (in.mu), so a repeated client_message_id gets the first answer
// and is never written twice. Every answer is remembered, refusals too,
// except input_unavailable: nothing was written, and an input that had not
// opened yet may open a moment later.
func (in *chatTurnInput) give(id, prompt string) (chatInputAnswer, bool) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if answer, ok := in.answers[id]; ok {
		return answer, true
	}
	if in.ended {
		return chatInputAnswer{}, false
	}
	answer := in.decideLocked(id, prompt)
	if answer.reason != chatInputUnavailable && len(in.answers) < maxChatTurnInputs {
		in.answers[id] = answer
	}
	return answer, true
}

func (in *chatTurnInput) decideLocked(id, prompt string) chatInputAnswer {
	refuse := func(reason string) chatInputAnswer {
		return chatInputAnswer{status: http.StatusConflict, reason: reason}
	}
	if in.refusal != "" {
		return refuse(in.refusal)
	}
	if len(in.answers) >= maxChatTurnInputs {
		return refuse(chatInputTooMany)
	}
	if in.native {
		// The native loop runs no commands: a leading "/" is text to it.
		if in.closed {
			return refuse(chatInputTurnEnding)
		}
		in.accepted = append(in.accepted, id)
		in.queue = append(in.queue, harness.PendingInput{ID: id, Text: prompt})
		return chatInputAnswer{status: http.StatusAccepted}
	}
	// The CLI runs a leading "/" as one of its commands (harness rule).
	if looksLikeSlashCommand(prompt) {
		return refuse(chatInputSlashCommand)
	}
	reservation, ok := in.input.Reserve()
	if !ok {
		if in.opened {
			return refuse(chatInputTurnEnding)
		}
		return refuse(chatInputUnavailable)
	}
	// Counted before Deliver: once delivered the turn may end at any moment
	// (the process can exit), and its done must already list the message if
	// the CLI never started on it. observe waits for in.mu meanwhile.
	in.accepted = append(in.accepted, id)
	if err := reservation.Deliver([]router.TurnInputMessage{{ID: id, Text: prompt}}); err != nil {
		in.accepted = in.accepted[:len(in.accepted)-1]
		return refuse(chatInputTurnEnding)
	}
	return chatInputAnswer{status: http.StatusAccepted}
}

type chatTurnInputRequest struct {
	ClientMessageID string `json:"client_message_id"`
	Prompt          string `json:"prompt"`
	// Attachments and SkillIDs are never taken mid-turn: a message that
	// carries them is refused (attachments) and waits for a turn of its own,
	// rather than joining the turn without them. The desktop never sends one.
	Attachments []string `json:"attachments"`
	SkillIDs    []string `json:"skill_ids"`
}

// handleChatTurnInput is POST /v1/chat/turns/{id}/input.
func handleChatTurnInput(w http.ResponseWriter, req *http.Request, inputs *chatTurnInputs, turnID string) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	var body chatTurnInputRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, maxChatInputBody)).Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if !journalIDPattern.MatchString(body.ClientMessageID) {
		writeError(w, http.StatusBadRequest, "client_message_id is required")
		return
	}
	if strings.TrimSpace(body.Prompt) == "" {
		writeError(w, http.StatusBadRequest, "prompt is required")
		return
	}
	stops := inputs.hooks()
	// A turn whose stop hooks run is gone for input (404) and the client
	// keeps the message for a turn of its own.
	left := func() { stops.inputAttempt(turnID, body.ClientMessageID, false) }
	in := inputs.get(turnID)
	if in == nil {
		left()
		writeError(w, http.StatusNotFound, "unknown or finished turn")
		return
	}
	if len(body.Attachments) > 0 || len(body.SkillIDs) > 0 {
		left()
		writeJSON(w, http.StatusConflict, map[string]string{"status": "refused", "reason": chatInputAttachments})
		return
	}
	if stops.inputHeld(turnID, body.ClientMessageID) {
		writeJSON(w, http.StatusConflict, map[string]string{"status": "refused", "reason": chatInputTurnEnding})
		return
	}
	answer, ok := in.give(body.ClientMessageID, body.Prompt)
	if !ok {
		left()
		writeError(w, http.StatusNotFound, "unknown or finished turn")
		return
	}
	stops.inputAttempt(turnID, body.ClientMessageID, answer.status == http.StatusAccepted)
	if answer.status == http.StatusAccepted {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "accepted", "input_id": body.ClientMessageID})
		return
	}
	writeJSON(w, answer.status, map[string]string{"status": "refused", "reason": answer.reason})
}
