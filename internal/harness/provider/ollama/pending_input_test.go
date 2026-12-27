package ollama

import (
	"encoding/json"
	"testing"

	"amadeus/internal/harness"
)

// H2.8a: a user message that joined a running turn right after tool results
// is a plain user message after the tool messages - /api/chat takes the
// sequence as it is, so nothing is merged.
func TestMidTurnTextAfterToolMessages(t *testing.T) {
	p := New()
	w := p.buildRequest(harness.ProviderRequest{Model: "qwen3:8b", Messages: []harness.Message{
		{Role: harness.RoleUser, Content: "koş"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: "c1", Name: "bash", Input: json.RawMessage(`{}`)}}},
		{Role: harness.RoleTool, Content: "o1", ToolCallID: "c1", ToolName: "bash"},
		{Role: harness.RoleUser, Content: "dur", MidTurn: true},
	}})
	got, _ := json.Marshal(w.Messages)
	want := `[{"role":"user","content":"koş"},` +
		`{"role":"assistant","content":"","tool_calls":[{"id":"c1","function":{"index":0,"name":"bash","arguments":{}}}]},` +
		`{"role":"tool","content":"o1","tool_name":"bash"},` +
		`{"role":"user","content":"dur"}]`
	if string(got) != want {
		t.Fatalf("messages\n got %s\nwant %s", got, want)
	}
}
