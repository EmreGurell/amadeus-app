package harness

import (
	"context"
	"testing"

	"amadeus/internal/harness/tools"
)

// A session started before H1.2 is resumed: its history holds tool_use blocks
// under the old snake_case names, and the model - reading that history - calls
// the old name again. The history must come back untouched and the call must
// still reach the renamed tool.
func TestResumedSessionWithLegacyToolNamesKeepsWorking(t *testing.T) {
	reg := tools.NewRegistry()
	read := &echoTool{name: tools.ToolRead}
	reg.Register(read)
	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("2", "read_file", `{"x":"b"}`)}},
		{StopReason: StopEndTurn, Content: "tamam"},
	}}
	history := []Message{
		{Role: RoleUser, Content: "a.txt'yi oku"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall("1", "read_file", `{"x":"a"}`)}},
		{Role: RoleTool, Content: "ok", ToolCallID: "1", ToolName: "read_file"},
		{Role: RoleAssistant, Content: "okudum"},
	}
	l := newLoop(t, p, reg)
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s-old", Prompt: "b'yi de oku", Messages: history}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if read.count() != 1 {
		t.Fatalf("legacy read_file call reached the tool %d times, want 1", read.count())
	}
	if got := res.Messages[1].ToolCalls[0].Name; got != "read_file" {
		t.Fatalf("history rewritten: tool_use name = %q", got)
	}
	var sawResult bool
	for _, m := range res.Messages[len(history):] {
		if m.Role == RoleTool && m.ToolCallID == "2" {
			sawResult = true
			if m.IsError {
				t.Fatalf("legacy call failed: %+v", m)
			}
		}
	}
	if !sawResult {
		t.Fatalf("no tool result for the legacy call: %+v", res.Messages)
	}
}
