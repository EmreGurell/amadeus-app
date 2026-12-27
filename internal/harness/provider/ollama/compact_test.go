package ollama

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"amadeus/internal/harness"
)

// A compacted conversation (H2.7a) on /api/chat: the summary is a user
// message after the system prompt; consecutive user messages are passed
// through as they are (the model's chat template renders each), and a tool
// result keeps its tool_name.
func TestCompactedConversationOnTheWire(t *testing.T) {
	p := New()
	summary := harness.Message{Role: harness.RoleUser, Content: "[Amadeus bağlam özeti] ... <özet>\nÖZET\n</özet>"}
	w := p.buildRequest(harness.ProviderRequest{Model: "qwen3:8b", System: "SYS", Messages: []harness.Message{
		summary,
		{Role: harness.RoleUser, Content: "devam"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: "call_1", Name: "Read", Input: json.RawMessage(`{}`)}}},
		{Role: harness.RoleTool, ToolCallID: "call_1", ToolName: "Read", Content: "[Amadeus: eski araç sonucu budandı — Read, 9000 bayt; ...]"},
	}})
	roles := []string{}
	for _, m := range w.Messages {
		roles = append(roles, m.Role)
	}
	want := []string{"system", "user", "user", "assistant", "tool"}
	if len(roles) != len(want) {
		t.Fatalf("roles = %v", roles)
	}
	for i := range want {
		if roles[i] != want[i] {
			t.Fatalf("roles = %v, want %v", roles, want)
		}
	}
	if w.Messages[4].ToolName != "Read" || w.Options != nil {
		t.Fatalf("tool message %+v, options %+v (buildRequest sets no num_ctx; Complete adds it)", w.Messages[4], w.Options)
	}
}

// Ollama usually truncates an over-long prompt silently instead of refusing
// it, so there is often no error to react to. When a server does refuse, the
// error reaches IsContextOverflow through this adapter's paths. The wording
// is assumed, not captured live.
func TestContextOverflowIsRecognized(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		want    bool
	}{
		{"HTTP 400", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":"input length exceeds the context length"}`))
		}, true},
		{"in-stream", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"error":"the input length exceeds the context length"}` + "\n"))
		}, true},
		{"missing model", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":"model 'x' not found, try pulling it first"}`))
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			_, err := newProvider(t, srv).Complete(context.Background(), harness.ProviderRequest{Model: "qwen3:8b"}, nil)
			if got := harness.IsContextOverflow(err); got != tc.want {
				t.Fatalf("IsContextOverflow(%v) = %v, want %v", err, got, tc.want)
			}
		})
	}
}
