package harness

import "strings"

// The notes CloseInterruptedTurn ends an interrupted turn with. They say only
// how the turn ended: never an error's text, which may name a server or
// carry what a provider quoted back.
const (
	InterruptedByUserNote  = "[Kullanıcı bu turu durdurdu; yanıt tamamlanmadı.]"
	InterruptedByErrorNote = "[Bu tur bir hata nedeniyle tamamlanamadı.]"
)

// CloseInterruptedTurn returns messages as a turn that was stopped or failed
// is kept: the calls that never ran closed (CloseUnansweredToolCalls) and,
// when the conversation then ends on the user's message or a tool result, an
// assistant message with note. Without it the next turn sends the provider
// two user messages in a row, and a model answers the first (the stopped
// request) instead of the new one.
//
// partial is the assistant text the client already saw from the response that
// never completed; it is kept before note when the conversation ended waiting
// for that response (on a message or a result, not on the assistant's own
// calls). A conversation that ends with an assistant message without calls is
// returned as is, so a note is never added twice. The note carries turnID.
// messages is not modified.
func CloseInterruptedTurn(messages []Message, turnID, partial, note string) []Message {
	if len(messages) == 0 {
		return messages
	}
	last := messages[len(messages)-1]
	if last.Role == RoleAssistant && len(last.ToolCalls) == 0 {
		return messages
	}
	closed := CloseUnansweredToolCalls(messages, turnID, "")
	// Waiting for a response: every call already had its result, and the
	// conversation ends on the message the next request was built from.
	awaitingResponse := len(closed) == len(messages) && (last.Role == RoleUser || last.Role == RoleTool)
	if end := closed[len(closed)-1]; end.Role != RoleUser && end.Role != RoleTool {
		return closed
	}
	content := note
	if partial = strings.TrimSpace(partial); awaitingResponse && partial != "" {
		content = partial + "\n\n" + note
	}
	out := append(make([]Message, 0, len(closed)+1), closed...)
	return append(out, Message{Role: RoleAssistant, Content: content, TurnID: turnID})
}

// UnansweredToolOutput is the result CloseUnansweredToolCalls gives a call
// the Run never started: the model reads it as that call's result.
const UnansweredToolOutput = "Bu araç çağrısı çalıştırılmadı: tur, çağrı yanıtlanmadan durduruldu."

// CloseUnansweredToolCalls returns messages with a tool result appended for
// every call of the last assistant message that has none, so a conversation a
// stopped or failed Run left behind can be sent to a provider again (each
// tool call needs its result) and is saved as what happened.
//
// Only the last assistant message can be short of results: the loop asks for
// the next response only after every result of the previous one is in. A
// call that ran keeps its own result, whatever it did; the appended result
// says the call did not run, with output as its text ("" is
// UnansweredToolOutput). The appended results are errors, carry turnID and
// follow the existing ones in the order the model asked for the calls.
// messages is not modified; when nothing is missing it is returned as is.
func CloseUnansweredToolCalls(messages []Message, turnID, output string) []Message {
	last := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == RoleAssistant {
			last = i
			break
		}
	}
	if last < 0 || len(messages[last].ToolCalls) == 0 {
		return messages
	}
	answered := make(map[string]bool, len(messages)-last-1)
	for _, m := range messages[last+1:] {
		if m.Role == RoleTool && m.ToolCallID != "" {
			answered[m.ToolCallID] = true
		}
	}
	if output == "" {
		output = UnansweredToolOutput
	}
	var out []Message
	for _, call := range messages[last].ToolCalls {
		if answered[call.ID] {
			continue
		}
		if out == nil {
			out = append(make([]Message, 0, len(messages)+len(messages[last].ToolCalls)), messages...)
		}
		answered[call.ID] = true
		out = append(out, Message{
			Role: RoleTool, Content: output, ToolCallID: call.ID, ToolName: call.Name,
			IsError: true, TurnID: turnID,
		})
	}
	if out == nil {
		return messages
	}
	return out
}
