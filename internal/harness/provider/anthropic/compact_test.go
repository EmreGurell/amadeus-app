package anthropic

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"amadeus/internal/harness"
)

// compactedConversation is what the native loop sends after a compaction
// (H2.7a): the summary as a user message, then the verbatim tail - here one
// that starts with an assistant turn (calls + pruned result) and ends with the
// user's next message.
func compactedConversation() []harness.Message {
	return []harness.Message{
		{Role: harness.RoleUser, Content: "[Amadeus bağlam özeti] ... <özet>\nÖZET\n</özet>"},
		{Role: harness.RoleAssistant, Content: "bakıyorum", ToolCalls: []harness.ToolCall{
			{ID: "toolu_1", Name: "Read", Input: json.RawMessage(`{"path":"a"}`)},
		}},
		{Role: harness.RoleTool, ToolCallID: "toolu_1", ToolName: "Read",
			Content: "[Amadeus: eski araç sonucu budandı — Read, 9000 bayt; içerik bağlamdan çıkarıldı, gerekirse aracı yeniden çağır]"},
		{Role: harness.RoleAssistant, Content: "tamam"},
		{Role: harness.RoleUser, Content: "devam"},
	}
}

// The summary always leads as a user message. A tail that starts with the
// user's own message puts two user messages in a row; this adapter sends them
// as two separate "user" messages, the same thing it already does for every
// run of tool results (each is its own user message), and the Messages API
// combines consecutive same-role turns into one. A tail starting with an
// assistant turn alternates normally, and the pruned result still answers its
// tool_use by id.
func TestCompactedConversationOnTheWire(t *testing.T) {
	p := New(Credential{Secret: "s"}, WithPromptCache(false))

	userTail := []harness.Message{compactedConversation()[0], {Role: harness.RoleUser, Content: "devam"}}
	w := p.buildRequest(harness.ProviderRequest{Messages: userTail})
	if len(w.Messages) != 2 || w.Messages[0].Role != "user" || w.Messages[1].Role != "user" ||
		w.Messages[0].Content[0].Type != "text" || w.Messages[1].Content[0].Text != "devam" {
		t.Fatalf("user-tail wire = %+v", w.Messages)
	}

	w = p.buildRequest(harness.ProviderRequest{Messages: compactedConversation()})
	roles := []string{}
	for _, m := range w.Messages {
		roles = append(roles, m.Role)
	}
	if want := []string{"user", "assistant", "user", "assistant", "user"}; !equal(roles, want) {
		t.Fatalf("roles = %v, want %v", roles, want)
	}
	use, result := w.Messages[1].Content[1], w.Messages[2].Content[0]
	if use.Type != "tool_use" || result.Type != "tool_result" || use.ID != result.ToolUseID {
		t.Fatalf("tool_use %+v / tool_result %+v", use, result)
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// The adapter's own error path for an overflow refusal is what the loop's
// IsContextOverflow recognizes; a similar 400 that is not an overflow is not.
// Bodies follow the Messages API error shape (not captured live in H2.7a).
func TestContextOverflowIsRecognized(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"prompt too long", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 215012 tokens > 200000 maximum"}}`, true},
		{"request too large", 413, `{"type":"error","error":{"type":"request_too_large","message":"Request exceeds the maximum allowed number of bytes."}}`, true},
		{"max_tokens too large", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: 64001 > 64000, which is the maximum allowed number of output tokens for claude-opus-5"}}`, false},
		{"overloaded", 529, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			_, err := newProvider(t, srv, AuthAPIKey).Complete(context.Background(), harness.ProviderRequest{}, nil)
			if got := harness.IsContextOverflow(err); got != tc.want {
				t.Fatalf("IsContextOverflow(%v) = %v, want %v", err, got, tc.want)
			}
		})
	}
}

func TestContextWindowTable(t *testing.T) {
	p := New(Credential{Secret: "s"})
	for model, want := range map[string]int{
		"claude-sonnet-4-5": 200_000, "claude-opus-4-1-20250805": 200_000, "claude-haiku-4-5": 200_000,
		"claude-opus-4-20250514": 200_000, "claude-opus-4-5": 200_000, "claude-sonnet-4-20250514": 200_000,
		// The narrower 4.6+ rows must win over the 200K "claude-opus-4" prefix.
		"claude-opus-4-6": 1_000_000, "claude-opus-4-8": 1_000_000, "claude-sonnet-4-6": 1_000_000,
		"claude-opus-5": 1_000_000, "claude-opus-5-5": 1_000_000, "claude-sonnet-5-5": 1_000_000,
		"claude-haiku-5-5": 1_000_000, "claude-fable-5-2": 1_000_000,
		"": 1_000_000, // DefaultModel
		// An unknown Claude id gets the 200K floor; a non-Claude id is unknown.
		"claude-yeni-6": 200_000, "başka": 0,
	} {
		if got := p.ContextWindow(model); got != want {
			t.Errorf("ContextWindow(%q) = %d, want %d", model, got, want)
		}
	}
	var _ harness.ContextWindower = p
}
