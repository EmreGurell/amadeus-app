package openaicompat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"amadeus/internal/harness"
)

// A compacted conversation (H2.7a): the summary is a user message after the
// system prompt, user messages may follow each other, and a tail that starts
// with an assistant turn keeps the call and its result joined by id.
func TestCompactedConversationOnTheWire(t *testing.T) {
	p := New(named(t, "openrouter"), "")
	summary := harness.Message{Role: harness.RoleUser, Content: "<özet>ÖZET</özet>"}
	w := p.buildRequest(harness.ProviderRequest{Model: "m", System: "SYS", Messages: []harness.Message{
		summary,
		{Role: harness.RoleUser, Content: "devam"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: "call_1", Name: "Read", Input: json.RawMessage(`{}`)}}},
		{Role: harness.RoleTool, ToolCallID: "call_1", ToolName: "Read", Content: "[Amadeus: eski araç sonucu budandı]"},
	}}, p.dialect)
	got, _ := json.Marshal(w.Messages)
	want := `[{"role":"system","content":"SYS"},{"role":"user","content":"\u003cözet\u003eÖZET\u003c/özet\u003e"},{"role":"user","content":"devam"},` +
		`{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"Read","arguments":"{}"}}]},` +
		`{"role":"tool","content":"[Amadeus: eski araç sonucu budandı]","tool_call_id":"call_1"}]`
	if string(got) != want {
		t.Fatalf("messages\n got %s\nwant %s", got, want)
	}
}

// Overflow refusals through this adapter's own error paths. Bodies follow the
// providers' documented shapes (none captured live in H3.1b).
func TestContextOverflowIsRecognized(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"OpenAI", 400, `{"error":{"message":"This model's maximum context length is 128000 tokens.","type":"invalid_request_error","code":"context_length_exceeded"}}`, true},
		{"OpenRouter", 400, `{"error":{"code":400,"message":"too much","metadata":{"error_type":"context_length_exceeded"}}}`, true},
		{"Moonshot", 400, `{"error":{"type":"invalid_request_error","message":"Input token length too long"}}`, true},
		{"413", 413, `x`, true},
		{"in-stream", 200, `data: {"error":{"code":400,"message":"too much","metadata":{"error_type":"context_length_exceeded"}}}` + "\n\n", true},
		{"other 400", 400, `{"error":{"message":"unknown model"}}`, false},
		{"rate limit", 429, `{"error":{"message":"maximum context length tokens per minute"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			_, err := custom(srv).Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil)
			if got := harness.IsContextOverflow(err); got != tc.want {
				t.Fatalf("IsContextOverflow(%v) = %v, want %v", err, got, tc.want)
			}
		})
	}
}
