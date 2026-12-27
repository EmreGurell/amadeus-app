package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"amadeus/internal/harness"
)

// A compacted conversation (H2.7a) on the Responses API's flat input list:
// the summary is a user item; a tail starting with the user's message gives
// two user items in a row, which this list format has no rule against (items
// are not turns); a tail starting with an assistant turn keeps the
// function_call / function_call_output pair joined by call_id.
func TestCompactedConversationOnTheWire(t *testing.T) {
	p := New(Credential{AccessToken: "t"})
	summary := harness.Message{Role: harness.RoleUser, Content: "[Amadeus bağlam özeti] ... <özet>\nÖZET\n</özet>"}

	w := p.buildRequest(harness.ProviderRequest{Model: "gpt-5.5", Messages: []harness.Message{summary, {Role: harness.RoleUser, Content: "devam"}}})
	if len(w.Input) != 2 || w.Input[0].Role != "user" || w.Input[1].Role != "user" || w.Input[1].Content[0].Text != "devam" {
		t.Fatalf("user-tail input = %+v", w.Input)
	}

	w = p.buildRequest(harness.ProviderRequest{Model: "gpt-5.5", Messages: []harness.Message{
		summary,
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: "call_1", Name: "Read", Input: json.RawMessage(`{}`)}}},
		{Role: harness.RoleTool, ToolCallID: "call_1", ToolName: "Read", Content: "[Amadeus: eski araç sonucu budandı — Read, 9000 bayt; ...]"},
		{Role: harness.RoleUser, Content: "devam"},
	}})
	if len(w.Input) != 4 || w.Input[1].Type != "function_call" || w.Input[2].Type != "function_call_output" ||
		w.Input[1].CallID != w.Input[2].CallID || w.Input[3].Role != "user" {
		t.Fatalf("assistant-tail input = %+v", w.Input)
	}
}

// Overflow refusals through this adapter's own error paths, an HTTP 400 and a
// response.failed inside a 200 stream, are what IsContextOverflow recognizes;
// a model-name 400 is not. Bodies follow the Responses API error shape (not
// captured live from this backend in H2.7a).
func TestContextOverflowIsRecognized(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		want    bool
	}{
		{"HTTP 400", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":{"message":"Your input exceeds the context window of this model. Please adjust your input and try again.","type":"invalid_request_error","param":"input","code":"context_length_exceeded"}}`))
		}, true},
		{"response.failed", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"context_length_exceeded\",\"message\":\"Your input exceeds the context window of this model. Please adjust your input and try again.\"}}}\n\n"))
		}, true},
		{"unsupported model", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"detail":"The 'gpt-5.5-codex' model is not supported when using Codex with a ChatGPT account."}`))
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			_, err := newProvider(t, srv).Complete(context.Background(), harness.ProviderRequest{Model: "gpt-5.5"}, nil)
			if got := harness.IsContextOverflow(err); got != tc.want {
				t.Fatalf("IsContextOverflow(%v) = %v, want %v", err, got, tc.want)
			}
		})
	}
}

func TestContextWindowTable(t *testing.T) {
	p := New(Credential{AccessToken: "t"})
	for model, want := range map[string]int{"gpt-5": 272_000, "gpt-5-codex": 272_000, "gpt-5.5": 272_000, "gpt-5.4-mini": 272_000, "gpt-4o": 0, "": 0} {
		if got := p.ContextWindow(model); got != want {
			t.Errorf("ContextWindow(%q) = %d, want %d", model, got, want)
		}
	}
	var _ harness.ContextWindower = p
}
