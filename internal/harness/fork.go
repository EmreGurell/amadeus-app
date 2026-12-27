package harness

import (
	"errors"
	"fmt"

	"amadeus/internal/harness/memory"
)

// Errors ForkMessages reports. Each is a reason a session cannot be branched
// at the requested turn, not a malfunction.
var (
	// ErrForkTurnNotInConversation: no message carries the turn's id. The
	// conversation was saved before turns were stamped (N39), or the turn's
	// messages were summarized away; the caller tells the two apart from the
	// session log.
	ErrForkTurnNotInConversation = errors.New("harness: turn is not marked in the conversation")
	// ErrForkTurnCompacted: a later turn's message sits before the end of the
	// requested turn. Compaction puts its summary - written from the whole
	// conversation at that time, the later turn's request included - in
	// front of the tail it keeps, so the prefix up to the requested turn
	// would carry what came after it.
	ErrForkTurnCompacted = errors.New("harness: turn lies in a compacted part of the conversation")
	// ErrForkIncompleteToolCall: the prefix holds a tool call without its
	// result. A completed turn never ends like that; providers reject such
	// a history, so it is refused rather than copied.
	ErrForkIncompleteToolCall = errors.New("harness: conversation prefix has a tool call without a result")
)

// ForkMessages returns the conversation a branch of a session starts from
// (H2.8d): messages up to and including the last one turnID added, or all of
// them when turnID is empty. order gives each turn of the session its
// position (session log order of turn.started); every stamped message up to
// the cut must belong to turnID or a turn before it.
//
// The copy keeps every provider-visible field exactly as saved (role, text,
// tool calls and their raw input, tool results, MidTurn, image references) and the
// Summary mark (it describes the message, not a turn of the parent) so the branch's
// first request repeats the parent's prefix byte for byte. Only the
// bookkeeping is cleared: TurnID and TurnEnd name turns of the parent's
// session log, which the branch does not have. Left in, a branch turn whose
// client reused one of those ids would, on a retry, read its own result as
// already saved (N39) and skip the model.
func ForkMessages(messages []Message, turnID string, order map[string]int) ([]Message, error) {
	end := len(messages)
	if turnID != "" {
		end = -1
		for i := len(messages) - 1; i >= 0; i-- {
			if messages[i].TurnID == turnID {
				end = i + 1
				break
			}
		}
		if end < 0 {
			return nil, ErrForkTurnNotInConversation
		}
		at, ok := order[turnID]
		if !ok {
			return nil, fmt.Errorf("harness: turn %q has no order", turnID)
		}
		for _, m := range messages[:end] {
			if m.TurnID == "" || m.TurnID == turnID {
				continue
			}
			if pos, known := order[m.TurnID]; !known || pos > at {
				return nil, ErrForkTurnCompacted
			}
		}
	}
	prefix := messages[:end]
	if err := checkToolPairs(prefix); err != nil {
		return nil, err
	}
	out := make([]Message, len(prefix))
	for i, m := range prefix {
		m = copyForkMessage(m)
		m.TurnID, m.TurnEnd = "", nil
		out[i] = m
	}
	return out, nil
}

// ErrForkTurnIncomplete: the turn did not end the way a branch can start
// from: it was stopped, failed, or stopped at the turn limit (no TurnEnd on
// its last message, or one that says it stopped).
var ErrForkTurnIncomplete = errors.New("harness: turn did not complete")

// ForkChatMessages returns the conversation a branch of a native main chat
// starts from (H3.2b): messages up to and including the last one turnID
// added. A main chat has no session log, so the turns' order is the
// conversation's own, and what ForkMessages learns from the log is checked
// here on the messages themselves:
//
//   - turnID's messages are one run of messages, and its last one carries a
//     TurnEnd without Stop: the turn completed (ErrForkTurnIncomplete).
//   - When the cut is not the whole conversation, nothing in it may come from
//     after turnID. A compaction's summary (Summary) is written from the whole
//     conversation of its time and put in front of the tail it keeps, stamped
//     with the turn that compacted (automatic) or with nothing (manual), so
//     any summary anywhere refuses an earlier turn; so does an unstamped
//     message before the cut (a summary from before the Summary mark, or a
//     message of unknown time), and a turn that has messages on both sides of
//     turnID's (ErrForkTurnCompacted). When turnID is the conversation's last
//     turn the copy is the whole conversation, summary included: nothing in it
//     is from after the branch point.
//   - Every tool call in the copy has its result (ErrForkIncompleteToolCall).
//
// Unlike ForkMessages the copy keeps TurnID and TurnEnd: a main chat's turn
// ids are the gateway's own random registry ids, never chosen by a client, so
// no branch turn can reuse one (the N39 concern ForkMessages clears them
// for), and keeping them lets a branch be branched again at a turn it
// inherited. messages is not modified.
func ForkChatMessages(messages []Message, turnID string) ([]Message, error) {
	if turnID == "" {
		return nil, ErrForkTurnNotInConversation
	}
	start, end := -1, -1
	for i, m := range messages {
		if m.TurnID == turnID {
			// An automatic summary carries the stamp of the turn that
			// compacted, in front of turns before it: it is not where that
			// turn's messages start.
			if start < 0 && !m.Summary {
				start = i
			}
			end = i + 1
		}
	}
	if end < 0 {
		return nil, ErrForkTurnNotInConversation
	}
	if start < 0 {
		// Only the turn's summary is left: its messages were summarized.
		return nil, ErrForkTurnCompacted
	}
	for _, m := range messages[start:end] {
		if m.TurnID != turnID {
			return nil, ErrForkTurnCompacted
		}
	}
	if last := messages[end-1].TurnEnd; last == nil || last.Stop != "" {
		return nil, ErrForkTurnIncomplete
	}
	if end < len(messages) {
		earlier := map[string]bool{}
		for _, m := range messages[:start] {
			if m.TurnID == "" {
				return nil, ErrForkTurnCompacted
			}
			earlier[m.TurnID] = true
		}
		for _, m := range messages {
			if m.Summary {
				return nil, ErrForkTurnCompacted
			}
		}
		for _, m := range messages[end:] {
			if earlier[m.TurnID] {
				return nil, ErrForkTurnCompacted
			}
		}
	}
	prefix := messages[:end]
	if err := checkToolPairs(prefix); err != nil {
		return nil, err
	}
	out := make([]Message, len(prefix))
	for i, m := range prefix {
		out[i] = copyForkMessage(m)
	}
	return out, nil
}

// copyForkMessage is m with nothing shared with the parent's copy but the
// strings and the media blobs.
func copyForkMessage(m Message) Message {
	if m.ToolCalls != nil {
		calls := make([]ToolCall, len(m.ToolCalls))
		for j, c := range m.ToolCalls {
			c.Input = append([]byte(nil), c.Input...)
			calls[j] = c
		}
		m.ToolCalls = calls
	}
	// The branch refers to the same blobs (content-addressed, shared); only
	// the reference list is copied.
	if m.Media != nil {
		m.Media = append([]MediaRef(nil), m.Media...)
	}
	if m.TurnEnd != nil {
		end := *m.TurnEnd
		if end.CostUSD != nil {
			cost := *end.CostUSD
			end.CostUSD = &cost
		}
		m.TurnEnd = &end
	}
	// The branch keeps the parent's pinned memory block and what it knew
	// (H4.1a): its prefix is the parent's.
	if m.Memory != nil {
		mark := *m.Memory
		mark.Digests = memory.Digests{}.Merge(m.Memory.Digests)
		m.Memory = &mark
	}
	return m
}

// checkToolPairs reports a tool call in messages that no later tool result
// answers.
func checkToolPairs(messages []Message) error {
	open := map[string]bool{}
	for _, m := range messages {
		switch m.Role {
		case RoleAssistant:
			for _, c := range m.ToolCalls {
				open[c.ID] = true
			}
		case RoleTool:
			delete(open, m.ToolCallID)
		}
	}
	if len(open) > 0 {
		return ErrForkIncompleteToolCall
	}
	return nil
}
