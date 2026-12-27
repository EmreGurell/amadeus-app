package anthropic

import (
	"bytes"
	"encoding/json"
	"testing"

	"amadeus/internal/harness"
)

// midTurnConversation is what the native loop sends after a user message
// joined a running turn at a tool boundary (H2.8a): two tool results, then
// two mid-turn user messages.
func midTurnConversation() []harness.Message {
	return []harness.Message{
		{Role: harness.RoleUser, Content: "testleri koş"},
		{Role: harness.RoleAssistant, Content: "koşuyorum", ToolCalls: []harness.ToolCall{
			{ID: "toolu_1", Name: "bash", Input: json.RawMessage(`{"command":"go test"}`)},
			{ID: "toolu_2", Name: "read_file", Input: json.RawMessage(`{"path":"a.go"}`)},
		}},
		{Role: harness.RoleTool, Content: "FAIL", ToolCallID: "toolu_1", ToolName: "bash", IsError: true},
		{Role: harness.RoleTool, Content: "package a", ToolCallID: "toolu_2", ToolName: "read_file"},
		{Role: harness.RoleUser, Content: "dur, önce lint", MidTurn: true},
		{Role: harness.RoleUser, Content: "sonra testler", MidTurn: true},
	}
}

// Tool results and the text that joined after them travel in ONE user
// message, results first, then the text blocks in order.
func TestMidTurnTextJoinsTheToolResultsMessage(t *testing.T) {
	for _, cache := range []bool{false, true} {
		p := New(Credential{Kind: AuthAPIKey, Secret: "s"}, WithPromptCache(cache))
		w := p.buildRequest(harness.ProviderRequest{Model: "m", Messages: midTurnConversation()})
		if len(w.Messages) != 3 {
			t.Fatalf("cache=%v: %d wire messages, want 3: %+v", cache, len(w.Messages), w.Messages)
		}
		last := w.Messages[2]
		if last.Role != "user" || len(last.Content) != 4 {
			t.Fatalf("cache=%v: last message = %+v", cache, last)
		}
		want := []struct{ typ, id, text string }{
			{"tool_result", "toolu_1", ""}, {"tool_result", "toolu_2", ""},
			{"text", "", "dur, önce lint"}, {"text", "", "sonra testler"},
		}
		for i, b := range last.Content {
			if b.Type != want[i].typ || b.ToolUseID != want[i].id || b.Text != want[i].text {
				t.Fatalf("cache=%v: block %d = %+v, want %+v", cache, i, b, want[i])
			}
		}
		if !last.Content[0].IsError || last.Content[0].Content != "FAIL" {
			t.Fatalf("tool result lost its content: %+v", last.Content[0])
		}
		if cache && last.Content[3].CacheControl == nil {
			t.Fatal("moving cache marker is not on the last block")
		}
	}
}

// A mid-turn message after an assistant answer (turn-end boundary) is an
// ordinary user message; a plain user message after tool results is sent as
// before (two user messages), so existing conversations keep their bytes.
func TestOnlyMidTurnTextAfterResultsIsMerged(t *testing.T) {
	p := New(Credential{Kind: AuthAPIKey, Secret: "s"}, WithPromptCache(false))
	w := p.buildRequest(harness.ProviderRequest{Messages: []harness.Message{
		{Role: harness.RoleUser, Content: "soru"},
		{Role: harness.RoleAssistant, Content: "cevap"},
		{Role: harness.RoleUser, Content: "bir şey daha", MidTurn: true},
	}})
	if len(w.Messages) != 3 || w.Messages[2].Role != "user" || len(w.Messages[2].Content) != 1 || w.Messages[2].Content[0].Text != "bir şey daha" {
		t.Fatalf("turn-end message = %+v", w.Messages)
	}

	plain := midTurnConversation()
	plain[4].MidTurn, plain[5].MidTurn = false, false
	before, _ := json.Marshal(p.buildRequest(harness.ProviderRequest{Messages: plain}))
	w = p.buildRequest(harness.ProviderRequest{Messages: plain})
	if len(w.Messages) != 6 {
		t.Fatalf("plain messages merged: %+v", w.Messages)
	}
	// A summary leading the tail is a user message, not a result: the
	// mid-turn message after it stays separate too.
	w = p.buildRequest(harness.ProviderRequest{Messages: []harness.Message{
		{Role: harness.RoleUser, Content: "[Amadeus bağlam özeti] ..."},
		{Role: harness.RoleUser, Content: "dur", MidTurn: true},
	}})
	if len(w.Messages) != 2 {
		t.Fatalf("summary + mid-turn = %+v", w.Messages)
	}
	if after, _ := json.Marshal(p.buildRequest(harness.ProviderRequest{Messages: plain})); !bytes.Equal(before, after) {
		t.Fatal("buildRequest is not deterministic")
	}
}

// The request after the merged one extends it on the wire: the merged
// message keeps its bytes once an assistant turn follows (prompt-prefix rule).
func TestMergedMessageIsStableInTheNextRequest(t *testing.T) {
	p := New(Credential{Kind: AuthAPIKey, Secret: "s"}, WithPromptCache(false))
	msgs := midTurnConversation()
	first := p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs})
	msgs = append(msgs, harness.Message{Role: harness.RoleAssistant, Content: "tamam, lint"})
	second := p.buildRequest(harness.ProviderRequest{Model: "m", Messages: msgs})
	a, _ := json.Marshal(first.Messages)
	b, _ := json.Marshal(second.Messages[:len(first.Messages)])
	if !bytes.Equal(a, b) {
		t.Fatalf("prefix changed\n first %s\nsecond %s", a, b)
	}
}
