package openai

import (
	"encoding/json"
	"testing"

	"amadeus/internal/harness"
)

// H2.8a: a user message that joined a running turn right after tool results
// is an ordinary input message after the function_call_output items - the
// Responses API takes items in any role order, so nothing is merged.
func TestMidTurnTextAfterFunctionOutputs(t *testing.T) {
	p := New(Credential{AccessToken: "t", AccountID: "a"})
	w := p.buildRequest(harness.ProviderRequest{Model: "gpt-5.5", Messages: []harness.Message{
		{Role: harness.RoleUser, Content: "koş"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{
			{ID: "call_1", Name: "bash", Input: json.RawMessage(`{}`)},
			{ID: "call_2", Name: "read", Input: json.RawMessage(`{}`)},
		}},
		{Role: harness.RoleTool, Content: "o1", ToolCallID: "call_1", ToolName: "bash"},
		{Role: harness.RoleTool, Content: "o2", ToolCallID: "call_2", ToolName: "read"},
		{Role: harness.RoleUser, Content: "dur", MidTurn: true},
		{Role: harness.RoleUser, Content: "lint", MidTurn: true},
	}})
	got, _ := json.Marshal(w.Input)
	want := `[{"role":"user","content":[{"type":"input_text","text":"koş"}]},` +
		`{"type":"function_call","call_id":"call_1","name":"bash","arguments":"{}"},` +
		`{"type":"function_call","call_id":"call_2","name":"read","arguments":"{}"},` +
		`{"type":"function_call_output","call_id":"call_1","output":"o1"},` +
		`{"type":"function_call_output","call_id":"call_2","output":"o2"},` +
		`{"role":"user","content":[{"type":"input_text","text":"dur"}]},` +
		`{"role":"user","content":[{"type":"input_text","text":"lint"}]}]`
	if string(got) != want {
		t.Fatalf("input\n got %s\nwant %s", got, want)
	}
}
