package openaicompat

import (
	"encoding/json"
	"testing"

	"amadeus/internal/harness"
)

// H2.8a: a user message that joined a running turn right after tool results is
// a plain user message after the tool messages.
func TestMidTurnTextAfterToolMessages(t *testing.T) {
	p := New(named(t, "lmstudio"), "")
	w := p.buildRequest(harness.ProviderRequest{Model: "m", Messages: []harness.Message{
		{Role: harness.RoleUser, Content: "koş"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{
			{ID: "c1", Name: "Bash", Input: json.RawMessage(`{}`)}, {ID: "c2", Name: "Read", Input: json.RawMessage(`{}`)},
		}},
		{Role: harness.RoleTool, Content: "o1", ToolCallID: "c1", ToolName: "Bash"},
		{Role: harness.RoleTool, Content: "o2", ToolCallID: "c2", ToolName: "Read"},
		{Role: harness.RoleUser, Content: "dur", MidTurn: true},
		{Role: harness.RoleUser, Content: "lint", MidTurn: true},
	}}, p.dialect)
	got, _ := json.Marshal(w.Messages)
	want := `[{"role":"user","content":"koş"},` +
		`{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"Bash","arguments":"{}"}},{"id":"c2","type":"function","function":{"name":"Read","arguments":"{}"}}]},` +
		`{"role":"tool","content":"o1","tool_call_id":"c1"},{"role":"tool","content":"o2","tool_call_id":"c2"},` +
		`{"role":"user","content":"dur"},{"role":"user","content":"lint"}]`
	if string(got) != want {
		t.Fatalf("messages\n got %s\nwant %s", got, want)
	}
}
