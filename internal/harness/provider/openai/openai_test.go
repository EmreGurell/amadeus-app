package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness"
)

// serveFixture replays a captured SSE stream. The files under testdata/ are
// literal bytes from live calls against the real codex-1 account on
// 2026-09-02 - Amadeus#18's rule, and the reason the two wire surprises below
// were caught before they became bugs.
func serveFixture(t *testing.T, name string) *httptest.Server {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write(data)
	}))
}

func newProvider(t *testing.T, srv *httptest.Server) *Provider {
	t.Helper()
	return New(Credential{AccessToken: "test-token", AccountID: "acct-1"},
		WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
}

// TestToolArgumentsArriveAsAString pins the wire difference from Ollama: here
// arguments are a JSON string on the item, assembled by the server, where
// Ollama sends an object. The value is still JSON, so it passes through as
// RawMessage - but reading it from the wrong field would produce nothing.
func TestToolArgumentsArriveAsAString(t *testing.T) {
	srv := serveFixture(t, "single_tool_call.sse")
	defer srv.Close()

	res, err := newProvider(t, srv).Complete(context.Background(),
		harness.ProviderRequest{Model: "gpt-5.4-mini"}, nil)

	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if len(res.ToolCalls) != 1 {
		t.Fatalf("got %d tool calls, want 1", len(res.ToolCalls))
	}
	call := res.ToolCalls[0]
	if call.Name != "read_file" {
		t.Fatalf("Name = %q", call.Name)
	}
	var args struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(call.Input, &args); err != nil {
		t.Fatalf("arguments not usable as JSON: %v (raw: %s)", err, call.Input)
	}
	if args.Path != "notlar.txt" {
		t.Fatalf("path = %q", args.Path)
	}
	// call_id is what links the result back; without it the next turn cannot
	// answer the right call.
	if !strings.HasPrefix(call.ID, "call_") {
		t.Fatalf("ID = %q, want the server's call_id", call.ID)
	}
	if res.StopReason != harness.StopToolUse {
		t.Fatalf("StopReason = %q", res.StopReason)
	}
}

// TestArgumentsComeFromTheDoneItemNotTheDeltas: the delta events are token
// fragments of a JSON string. Assembling from them works until one splits
// mid-escape; the done item carries the complete value.
func TestArgumentsComeFromTheDoneItemNotTheDeltas(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// A delta split inside an escape sequence - valid on the wire,
		// unparseable if concatenated naively.
		for _, d := range []string{`{\"`, `path`, `\":\"a`, `\\`, `"b.txt\"}`} {
			w.Write([]byte("event: response.function_call_arguments.delta\n"))
			w.Write([]byte(`data: {"type":"response.function_call_arguments.delta","delta":"` + d + `"}` + "\n\n"))
		}
		w.Write([]byte("event: response.output_item.done\n"))
		w.Write([]byte(`data: {"type":"response.output_item.done","item":{"type":"function_call","call_id":"call_x","name":"read_file","arguments":"{\"path\":\"a.txt\"}"}}` + "\n\n"))
		w.Write([]byte("event: response.completed\n"))
		w.Write([]byte(`data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":10,"output_tokens":5}}}` + "\n\n"))
	}))
	defer srv.Close()

	res, err := newProvider(t, srv).Complete(context.Background(),
		harness.ProviderRequest{Model: "gpt-5.4-mini"}, nil)

	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if len(res.ToolCalls) != 1 || string(res.ToolCalls[0].Input) != `{"path":"a.txt"}` {
		t.Fatalf("arguments = %s, want the complete value from the done item", res.ToolCalls[0].Input)
	}
}

func TestTextStreamAndUsage(t *testing.T) {
	srv := serveFixture(t, "text_only.sse")
	defer srv.Close()

	var text strings.Builder
	res, err := newProvider(t, srv).Complete(context.Background(),
		harness.ProviderRequest{Model: "gpt-5.4-mini"},
		func(e harness.ProviderEvent) {
			if e.Type == harness.EventText {
				text.WriteString(e.Delta)
			}
		})

	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if text.Len() == 0 {
		t.Fatal("no text events emitted")
	}
	if res.Content != text.String() {
		t.Fatalf("Content %q does not match the streamed text %q", res.Content, text.String())
	}
	if res.StopReason != harness.StopEndTurn {
		t.Fatalf("StopReason = %q", res.StopReason)
	}
	if res.InputTokens == 0 || res.OutputTokens == 0 {
		t.Fatalf("usage lost: %d/%d", res.InputTokens, res.OutputTokens)
	}
	if res.CostUSD != nil {
		// Usage lands on the ChatGPT plan; there is no per-request price to
		// report, and 0.0 would be a claim rather than an absence.
		t.Fatalf("CostUSD = %v, want nil for a subscription", *res.CostUSD)
	}
}

func TestRequestShape(t *testing.T) {
	var got wireRequest
	var headers http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers = r.Header.Clone()
		json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte(`data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n"))
	}))
	defer srv.Close()

	_, err := newProvider(t, srv).Complete(context.Background(), harness.ProviderRequest{
		Model:  "gpt-5.4-mini",
		System: "Sen Amadeus'sun.",
		Messages: []harness.Message{
			{Role: harness.RoleUser, Content: "soru"},
			{Role: harness.RoleAssistant, Content: "düşündüm", ToolCalls: []harness.ToolCall{
				{ID: "call_1", Name: "read_file", Input: json.RawMessage(`{"path":"a.go"}`)},
			}},
			{Role: harness.RoleTool, Content: "içerik", ToolCallID: "call_1", ToolName: "read_file"},
		},
		Tools: []harness.ToolSchema{{Name: "read_file", Description: "okur",
			Parameters: json.RawMessage(`{"type":"object","properties":{}}`)}},
	}, nil)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}

	// Usage is attributed by this header; dropping it spends someone else's
	// quota (or none at all).
	if headers.Get("chatgpt-account-id") != "acct-1" {
		t.Fatalf("chatgpt-account-id = %q", headers.Get("chatgpt-account-id"))
	}
	// Verified live: the backend gates on originator.
	if headers.Get("originator") != "codex_cli_rs" {
		t.Fatalf("originator = %q", headers.Get("originator"))
	}
	if !strings.HasPrefix(headers.Get("Authorization"), "Bearer ") {
		t.Fatal("Authorization header missing")
	}

	// The system prompt is `instructions` here, not a message.
	if got.Instructions != "Sen Amadeus'sun." {
		t.Fatalf("Instructions = %q", got.Instructions)
	}
	if got.Store {
		t.Fatal("store must be false; Amadeus keeps its own history and a second copy is a liability")
	}
	// An assistant turn with text AND a tool call expands into two flat items.
	if len(got.Input) != 4 {
		t.Fatalf("input items = %d, want 4 (user, assistant text, function_call, output): %+v", len(got.Input), got.Input)
	}
	if got.Input[2].Type != "function_call" || got.Input[2].CallID != "call_1" {
		t.Fatalf("function_call item = %+v", got.Input[2])
	}
	if got.Input[3].Type != "function_call_output" || got.Input[3].Output != "içerik" {
		t.Fatalf("function_call_output item = %+v", got.Input[3])
	}
	if got.ToolChoice != "auto" || got.Tools[0].Name != "read_file" {
		t.Fatalf("tools = %+v, choice = %q", got.Tools, got.ToolChoice)
	}
}

// TestModelNameErrorIsActionable: the single most likely mistake is using a
// public API model name. The 400 reads like a permissions problem, so the
// adapter names the real cause and where to find valid slugs.
func TestModelNameErrorIsActionable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"detail":"The 'gpt-5.5-codex' model is not supported when using Codex with a ChatGPT account."}`))
	}))
	defer srv.Close()

	_, err := newProvider(t, srv).Complete(context.Background(),
		harness.ProviderRequest{Model: "gpt-5.5-codex"}, nil)

	if err == nil {
		t.Fatal("Complete = nil error")
	}
	if !strings.Contains(err.Error(), "/models") {
		t.Fatalf("error = %q, want it to point at the model list endpoint", err)
	}
}

func TestAuthErrorSaysWhatToDo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":{"message":"token expired"}}`))
	}))
	defer srv.Close()

	_, err := newProvider(t, srv).Complete(context.Background(),
		harness.ProviderRequest{Model: "gpt-5.4-mini"}, nil)

	if err == nil || !strings.Contains(err.Error(), "codex login") {
		t.Fatalf("error = %v, want it to name the fix", err)
	}
}

func TestStreamErrorEventIsSurfaced(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte(`data: {"type":"response.failed","response":{"error":{"message":"context length exceeded"}}}` + "\n\n"))
	}))
	defer srv.Close()

	_, err := newProvider(t, srv).Complete(context.Background(),
		harness.ProviderRequest{Model: "gpt-5.4-mini"}, nil)

	if err == nil || !strings.Contains(err.Error(), "context length") {
		t.Fatalf("err = %v, want the stream error surfaced", err)
	}
}

func TestIncompleteResponseReportsMaxTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte(`data: {"type":"response.output_text.delta","delta":"yarı"}` + "\n\n"))
		w.Write([]byte(`data: {"type":"response.incomplete","response":{"status":"incomplete","usage":{"input_tokens":5,"output_tokens":16}}}` + "\n\n"))
	}))
	defer srv.Close()

	res, err := newProvider(t, srv).Complete(context.Background(),
		harness.ProviderRequest{Model: "gpt-5.4-mini"}, nil)

	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	// The loop needs to tell "finished" from "ran out of room" - they call for
	// different follow-ups.
	if res.StopReason != harness.StopMaxTokens {
		t.Fatalf("StopReason = %q, want %q", res.StopReason, harness.StopMaxTokens)
	}
}

func TestMissingCredentialIsRejectedEarly(t *testing.T) {
	_, err := New(Credential{}).Complete(context.Background(),
		harness.ProviderRequest{Model: "gpt-5.4-mini"}, nil)

	if err == nil || !strings.Contains(err.Error(), "codex login") {
		t.Fatalf("err = %v, want an early, actionable rejection", err)
	}
}

func TestCredentialFromCodexAuth(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "auth.json")
	// Same shape as the real file, verified live on codex-1.
	if err := os.WriteFile(path, []byte(`{
	  "auth_mode": "chatgpt",
	  "tokens": {"id_token":"x","access_token":"at-123","refresh_token":"rt-1","account_id":"acct-9"},
	  "last_refresh": "2026-08-30T22:21:24Z"
	}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cred, err := CredentialFromCodexAuth(path)
	if err != nil {
		t.Fatalf("CredentialFromCodexAuth: %v", err)
	}
	if cred.AccessToken != "at-123" || cred.AccountID != "acct-9" {
		t.Fatalf("cred = %+v", cred)
	}
}

func TestCredentialFromCodexAuthRejectsApiKeyMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(path, []byte(`{"auth_mode":"apikey","tokens":{"access_token":"x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// An api-key CODEX_HOME would fail against this endpoint; saying so here
	// beats a confusing 401 later.
	if _, err := CredentialFromCodexAuth(path); err == nil {
		t.Fatal("api-key mode accepted")
	}
}

func TestCredentialFromMissingFile(t *testing.T) {
	if _, err := CredentialFromCodexAuth(filepath.Join(t.TempDir(), "yok.json")); err == nil {
		t.Fatal("missing auth.json accepted")
	}
}

func TestModelsListsSlugs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("client_version") == "" {
			// Verified live: the endpoint requires this query field.
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Write([]byte(`{"models":[{"slug":"gpt-5.5"},{"slug":"gpt-5.4-mini"}]}`))
	}))
	defer srv.Close()

	got, err := newProvider(t, srv).Models(context.Background())

	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if len(got) != 2 || got[0] != "gpt-5.5" {
		t.Fatalf("Models = %v", got)
	}
}

func TestContextCancellation(t *testing.T) {
	srv := serveFixture(t, "text_only.sse")
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := newProvider(t, srv).Complete(ctx, harness.ProviderRequest{Model: "gpt-5.4-mini"}, nil); err == nil {
		t.Fatal("Complete = nil error on a cancelled context")
	}
}

// TestCachedTokensAreSplitOutOfInput (H2.2a): this API's input_tokens counts
// the cached part too and input_tokens_details.cached_tokens is its breakdown.
// ProviderResult.InputTokens is the uncached part only, so the cached tokens
// move to CacheReadInputTokens and the three counters still sum to the prompt.
func TestCachedTokensAreSplitOutOfInput(t *testing.T) {
	for _, tc := range []struct {
		name                string
		usage               string
		wantInput, wantRead int
	}{
		{"with cached", `{"input_tokens":1000,"input_tokens_details":{"cached_tokens":896},"output_tokens":7}`, 104, 896},
		{"cached zero", `{"input_tokens":62,"input_tokens_details":{"cache_write_tokens":0,"cached_tokens":0},"output_tokens":7}`, 62, 0},
		{"no details", `{"input_tokens":62,"output_tokens":7}`, 62, 0},
		{"cached above input is clamped", `{"input_tokens":10,"input_tokens_details":{"cached_tokens":50},"output_tokens":7}`, 0, 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Write([]byte(`data: {"type":"response.completed","response":{"status":"completed","usage":` + tc.usage + `}}` + "\n\n"))
			}))
			defer srv.Close()
			res, err := newProvider(t, srv).Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil)
			if err != nil {
				t.Fatalf("Complete: %v", err)
			}
			if res.InputTokens != tc.wantInput || res.CacheReadInputTokens != tc.wantRead || res.OutputTokens != 7 {
				t.Fatalf("input/read/output = %d/%d/%d, want %d/%d/7",
					res.InputTokens, res.CacheReadInputTokens, res.OutputTokens, tc.wantInput, tc.wantRead)
			}
			if res.CacheCreationInputTokens != 0 {
				t.Fatalf("CacheCreationInputTokens = %d, want 0 (not reported by this API)", res.CacheCreationInputTokens)
			}
		})
	}
}

// TestLiveFixtureUsageIsUnchanged: the captured live stream carries
// cached_tokens 0, so its input count is the whole prompt as before.
func TestLiveFixtureUsageIsUnchanged(t *testing.T) {
	srv := serveFixture(t, "text_only.sse")
	defer srv.Close()
	res, err := newProvider(t, srv).Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if res.InputTokens != 28 || res.CacheReadInputTokens != 0 || res.OutputTokens != 5 {
		t.Fatalf("usage = %d/%d/%d, want 28/0/5", res.InputTokens, res.CacheReadInputTokens, res.OutputTokens)
	}
}
