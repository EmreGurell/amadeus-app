package anthropic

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

// serveFixture replays a captured SSE stream.
//
// Unlike the ollama and openai fixtures, these come from Anthropic's official
// streaming documentation rather than a live call - there is no Anthropic
// credential on this machine, which is exactly why Amadeus#20 defined this
// step's closing condition as "code complete, live verification when a
// credential arrives". Each file says so in its header.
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

func newProvider(t *testing.T, srv *httptest.Server, kind AuthKind) *Provider {
	t.Helper()
	return New(Credential{Kind: kind, Secret: "test-secret"},
		WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
}

// TestToolArgumentsAreAccumulatedFromFragments is the finding that shaped this
// adapter. Anthropic streams tool arguments as input_json_delta fragments;
// only their concatenation parses. Ollama sends an object in one piece and
// OpenAI a complete string on the done item - three providers, three
// mechanisms for the same idea.
func TestToolArgumentsAreAccumulatedFromFragments(t *testing.T) {
	srv := serveFixture(t, "single_tool_call.sse")
	defer srv.Close()

	res, err := newProvider(t, srv, AuthAPIKey).Complete(context.Background(),
		harness.ProviderRequest{Model: "claude-opus-5"}, nil)

	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if len(res.ToolCalls) != 1 {
		t.Fatalf("got %d tool calls, want 1", len(res.ToolCalls))
	}
	call := res.ToolCalls[0]
	if call.Name != "read_file" || call.ID != "toolu_01T1x1fJ34qAmk2tNTrN7Up6" {
		t.Fatalf("call = %+v", call)
	}
	var args struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(call.Input, &args); err != nil {
		t.Fatalf("accumulated arguments do not parse: %v (raw: %s)", err, call.Input)
	}
	// The value was split across four fragments, one of them mid-key.
	if args.Path != "notlar.txt" {
		t.Fatalf("path = %q, want the reassembled value", args.Path)
	}
	if res.StopReason != harness.StopToolUse {
		t.Fatalf("StopReason = %q", res.StopReason)
	}
	if res.Content != "Dosyayı okuyorum." {
		t.Fatalf("Content = %q, want the text block that preceded the tool call", res.Content)
	}
	if res.InputTokens != 472 || res.OutputTokens != 89 {
		t.Fatalf("usage = %d/%d, want 472/89", res.InputTokens, res.OutputTokens)
	}
}

// TestBlocksAreTrackedByIndex: a response can interleave several blocks, so
// fragments have to be routed by index rather than appended to whichever tool
// was seen last.
func TestBlocksAreTrackedByIndex(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, l := range []string{
			`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t1","name":"read_file","input":{}}}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"t2","name":"grep","input":{}}}`,
			// Interleaved on purpose.
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\":"}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"pattern\":"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"a.go\"}"}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"func\"}"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_stop","index":1}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":10}}`,
		} {
			w.Write([]byte("data: " + l + "\n\n"))
		}
	}))
	defer srv.Close()

	res, err := newProvider(t, srv, AuthAPIKey).Complete(context.Background(),
		harness.ProviderRequest{Model: "claude-opus-5"}, nil)

	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if len(res.ToolCalls) != 2 {
		t.Fatalf("got %d calls, want 2", len(res.ToolCalls))
	}
	if string(res.ToolCalls[0].Input) != `{"path":"a.go"}` {
		t.Fatalf("first call args = %s", res.ToolCalls[0].Input)
	}
	if string(res.ToolCalls[1].Input) != `{"pattern":"func"}` {
		t.Fatalf("second call args = %s", res.ToolCalls[1].Input)
	}
}

func TestThinkingIsSeparateFromText(t *testing.T) {
	srv := serveFixture(t, "text_with_thinking.sse")
	defer srv.Close()

	var thinking, text strings.Builder
	res, err := newProvider(t, srv, AuthAPIKey).Complete(context.Background(),
		harness.ProviderRequest{Model: "claude-opus-5"},
		func(e harness.ProviderEvent) {
			switch e.Type {
			case harness.EventThinking:
				thinking.WriteString(e.Delta)
			case harness.EventText:
				text.WriteString(e.Delta)
			}
		})

	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if !strings.Contains(thinking.String(), "Euclid") {
		t.Fatalf("thinking = %q", thinking.String())
	}
	if res.Content != "Cevap: 21" {
		t.Fatalf("Content = %q - reasoning must not leak into the answer", res.Content)
	}
	// signature_delta and ping carry nothing for the loop and must not become
	// stray text.
	if strings.Contains(text.String(), "EqQB") {
		t.Fatalf("a signature leaked into the text stream: %q", text.String())
	}
	if res.StopReason != harness.StopEndTurn {
		t.Fatalf("StopReason = %q", res.StopReason)
	}
}

func TestAPIKeyAuthHeaders(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Write([]byte(`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}` + "\n\n"))
	}))
	defer srv.Close()

	newProvider(t, srv, AuthAPIKey).Complete(context.Background(),
		harness.ProviderRequest{Model: "claude-opus-5"}, nil)

	if got.Get("x-api-key") != "test-secret" {
		t.Fatalf("x-api-key = %q", got.Get("x-api-key"))
	}
	if got.Get("Authorization") != "" {
		t.Fatal("an API key must not be sent as a Bearer token")
	}
	if got.Get("anthropic-version") != APIVersion {
		t.Fatalf("anthropic-version = %q, want %q", got.Get("anthropic-version"), APIVersion)
	}
	if got.Get("anthropic-beta") != "" {
		t.Fatal("the oauth beta flag must not be sent with an API key")
	}
}

// TestOAuthAuthHeaders: converting from an API key is a header change, not a
// value swap - the token goes on Authorization and needs the beta flag.
func TestOAuthAuthHeaders(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Write([]byte(`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}` + "\n\n"))
	}))
	defer srv.Close()

	newProvider(t, srv, AuthOAuthToken).Complete(context.Background(),
		harness.ProviderRequest{Model: "claude-opus-5"}, nil)

	if got.Get("Authorization") != "Bearer test-secret" {
		t.Fatalf("Authorization = %q", got.Get("Authorization"))
	}
	if got.Get("x-api-key") != "" {
		t.Fatal("an OAuth token must not be sent as x-api-key")
	}
	if got.Get("anthropic-beta") != OAuthBeta {
		t.Fatalf("anthropic-beta = %q, want %q", got.Get("anthropic-beta"), OAuthBeta)
	}
}

// TestOAuthWithToolsGetsAnActionableError is the caveat this adapter cannot
// fix. The raw 400 reads like a billing problem when the real cause is that a
// subscription credential cannot carry tools at all - someone would go top up
// their account and hit it again.
func TestOAuthWithToolsGetsAnActionableError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":{"type":"invalid_request_error","message":"You're out of extra usage."}}`))
	}))
	defer srv.Close()

	_, err := newProvider(t, srv, AuthOAuthToken).Complete(context.Background(), harness.ProviderRequest{
		Model: "claude-opus-5",
		Tools: []harness.ToolSchema{{Name: "read_file", Parameters: json.RawMessage(`{"type":"object"}`)}},
	}, nil)

	if err == nil {
		t.Fatal("Complete = nil error")
	}
	if !strings.Contains(err.Error(), "cli veya bridge") {
		t.Fatalf("error = %q, want it to name the real fix (change engine)", err)
	}
}

func TestRequestShape(t *testing.T) {
	var got wireRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}` + "\n\n"))
	}))
	defer srv.Close()

	p := New(Credential{Kind: AuthAPIKey, Secret: "k"},
		WithBaseURL(srv.URL), WithHTTPClient(srv.Client()), WithEffort("high"))
	_, err := p.Complete(context.Background(), harness.ProviderRequest{
		Model:  "claude-opus-5",
		System: "Sen Amadeus'sun.",
		Messages: []harness.Message{
			{Role: harness.RoleUser, Content: "soru"},
			{Role: harness.RoleAssistant, Content: "bakıyorum", ToolCalls: []harness.ToolCall{
				{ID: "toolu_1", Name: "read_file", Input: json.RawMessage(`{"path":"a.go"}`)},
			}},
			{Role: harness.RoleTool, Content: "içerik", ToolCallID: "toolu_1", ToolName: "read_file", IsError: true},
		},
		Tools: []harness.ToolSchema{{Name: "read_file", Description: "okur",
			Parameters: json.RawMessage(`{"type":"object","properties":{}}`)}},
	}, nil)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}

	if !got.Stream {
		t.Fatal("stream must be on")
	}
	// System is a top-level field here, not a message - a third placement for
	// the same idea across three providers. With the prompt cache on (the
	// default) it is a one-block array so the block can carry cache_control.
	if systemText(got.System) != "Sen Amadeus'sun." {
		t.Fatalf("System = %#v", got.System)
	}
	if got.MaxTokens == 0 {
		t.Fatal("max_tokens is required by the API and must be defaulted")
	}
	// Adaptive is the only supported on-mode; budget_tokens returns 400 on
	// current models.
	if got.Thinking == nil || got.Thinking.Type != "adaptive" {
		t.Fatalf("Thinking = %+v, want adaptive", got.Thinking)
	}
	if got.OutputConfig == nil || got.OutputConfig.Effort != "high" {
		t.Fatalf("OutputConfig = %+v", got.OutputConfig)
	}

	if len(got.Messages) != 3 {
		t.Fatalf("messages = %d, want 3", len(got.Messages))
	}
	assistant := got.Messages[1]
	if len(assistant.Content) != 2 || assistant.Content[1].Type != "tool_use" {
		t.Fatalf("assistant blocks = %+v, want text + tool_use", assistant.Content)
	}
	// A tool result is a USER message here, not its own role.
	toolMsg := got.Messages[2]
	if toolMsg.Role != "user" || toolMsg.Content[0].Type != "tool_result" {
		t.Fatalf("tool result message = %+v, want a user/tool_result block", toolMsg)
	}
	if toolMsg.Content[0].ToolUseID != "toolu_1" || !toolMsg.Content[0].IsError {
		t.Fatalf("tool_result lost its linkage or error flag: %+v", toolMsg.Content[0])
	}
	if got.Tools[0].Name != "read_file" || len(got.Tools[0].InputSchema) == 0 {
		t.Fatalf("tools = %+v", got.Tools)
	}
}

func TestDefaultModelIsUsedWhenUnset(t *testing.T) {
	var got wireRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}` + "\n\n"))
	}))
	defer srv.Close()

	newProvider(t, srv, AuthAPIKey).Complete(context.Background(), harness.ProviderRequest{}, nil)

	if got.Model != DefaultModel {
		t.Fatalf("Model = %q, want %q", got.Model, DefaultModel)
	}
}

func TestStreamErrorIsSurfaced(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}` + "\n\n"))
	}))
	defer srv.Close()

	_, err := newProvider(t, srv, AuthAPIKey).Complete(context.Background(),
		harness.ProviderRequest{Model: "claude-opus-5"}, nil)

	if err == nil || !strings.Contains(err.Error(), "Overloaded") {
		t.Fatalf("err = %v", err)
	}
}

func TestRefusalStopsTheTurn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`data: {"type":"message_delta","delta":{"stop_reason":"refusal"},"usage":{"output_tokens":5}}` + "\n\n"))
	}))
	defer srv.Close()

	_, err := newProvider(t, srv, AuthAPIKey).Complete(context.Background(),
		harness.ProviderRequest{Model: "claude-opus-5"}, nil)

	// A refusal arrives as HTTP 200; the loop must not treat the content as a
	// normal answer.
	if err == nil || !strings.Contains(err.Error(), "refusal") {
		t.Fatalf("err = %v, want the refusal surfaced", err)
	}
}

func TestMaxTokensStopReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"yarı"}}` + "\n\n"))
		w.Write([]byte(`data: {"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":16}}` + "\n\n"))
	}))
	defer srv.Close()

	res, err := newProvider(t, srv, AuthAPIKey).Complete(context.Background(),
		harness.ProviderRequest{Model: "claude-opus-5"}, nil)

	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if res.StopReason != harness.StopMaxTokens {
		t.Fatalf("StopReason = %q, want %q", res.StopReason, harness.StopMaxTokens)
	}
}

func TestHTTPErrorClassification(t *testing.T) {
	cases := []struct {
		status int
		want   string
	}{
		{http.StatusUnauthorized, "kimlik reddedildi"},
		{http.StatusTooManyRequests, "kota sınırı"},
		{529, "aşırı yüklü"},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			w.Write([]byte(`{"error":{"message":"x"}}`))
		}))
		_, err := newProvider(t, srv, AuthAPIKey).Complete(context.Background(),
			harness.ProviderRequest{Model: "claude-opus-5"}, nil)
		srv.Close()

		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("status %d -> %v, want a message containing %q", tc.status, err, tc.want)
		}
	}
}

func TestMissingCredentialIsRejectedEarly(t *testing.T) {
	_, err := New(Credential{Kind: AuthAPIKey}).Complete(context.Background(),
		harness.ProviderRequest{Model: "claude-opus-5"}, nil)

	if err == nil || !strings.Contains(err.Error(), "secret_ref") {
		t.Fatalf("err = %v, want it to point at the account's configuration", err)
	}
}

func TestToolWithNoArgumentsGetsEmptyObject(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// A no-argument tool emits zero input_json_delta events.
		w.Write([]byte(`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t1","name":"list","input":{}}}` + "\n\n"))
		w.Write([]byte(`data: {"type":"content_block_stop","index":0}` + "\n\n"))
		w.Write([]byte(`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":3}}` + "\n\n"))
	}))
	defer srv.Close()

	res, err := newProvider(t, srv, AuthAPIKey).Complete(context.Background(),
		harness.ProviderRequest{Model: "claude-opus-5"}, nil)

	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if len(res.ToolCalls) != 1 || string(res.ToolCalls[0].Input) != "{}" {
		t.Fatalf("call input = %s, want {}", res.ToolCalls[0].Input)
	}
}

func TestContextCancellation(t *testing.T) {
	srv := serveFixture(t, "text_with_thinking.sse")
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := newProvider(t, srv, AuthAPIKey).Complete(ctx,
		harness.ProviderRequest{Model: "claude-opus-5"}, nil); err == nil {
		t.Fatal("Complete = nil error on a cancelled context")
	}
}

// TestCacheCountersComeFromMessageStart: the benchmark's cost estimate needs
// the cache counters, and Anthropic reports them beside input_tokens, not
// inside it. A message_delta that omits them must not reset them.
func TestCacheCountersComeFromMessageStart(t *testing.T) {
	srv := serveFixture(t, "cache_usage.sse")
	defer srv.Close()

	res, err := newProvider(t, srv, AuthAPIKey).Complete(context.Background(),
		harness.ProviderRequest{Model: "claude-haiku-5-5"}, nil)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if res.InputTokens != 21 || res.OutputTokens != 7 {
		t.Fatalf("usage = %d/%d, want 21/7 (input_tokens stays the uncached part)", res.InputTokens, res.OutputTokens)
	}
	if res.CacheReadInputTokens != 12000 || res.CacheCreationInputTokens != 1800 {
		t.Fatalf("cache = read %d / write %d, want 12000/1800",
			res.CacheReadInputTokens, res.CacheCreationInputTokens)
	}
}

// TestCacheCountersInMessageDeltaAreCumulative: when message_delta repeats the
// cache counters, its (cumulative) values are the final ones.
func TestCacheCountersInMessageDeltaAreCumulative(t *testing.T) {
	stream := strings.Join([]string{
		`data: {"type":"message_start","message":{"usage":{"input_tokens":5,"cache_read_input_tokens":100,"output_tokens":1}}}`,
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3,"cache_read_input_tokens":100,"cache_creation_input_tokens":40}}`,
		`data: {"type":"message_stop"}`,
	}, "\n\n") + "\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte(stream))
	}))
	defer srv.Close()

	res, err := newProvider(t, srv, AuthAPIKey).Complete(context.Background(),
		harness.ProviderRequest{Model: "claude-haiku-5-5"}, nil)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if res.CacheReadInputTokens != 100 || res.CacheCreationInputTokens != 40 || res.OutputTokens != 3 {
		t.Fatalf("result = %+v, want read 100, write 40, output 3", res)
	}
}

// TestFixturesWithoutCacheFieldsReportZero: the older documented streams carry
// no cache counters; that must read as 0, not fail.
func TestFixturesWithoutCacheFieldsReportZero(t *testing.T) {
	srv := serveFixture(t, "single_tool_call.sse")
	defer srv.Close()

	res, err := newProvider(t, srv, AuthAPIKey).Complete(context.Background(),
		harness.ProviderRequest{Model: "claude-opus-5"}, nil)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if res.CacheReadInputTokens != 0 || res.CacheCreationInputTokens != 0 {
		t.Fatalf("cache = %d/%d, want 0/0", res.CacheReadInputTokens, res.CacheCreationInputTokens)
	}
}
