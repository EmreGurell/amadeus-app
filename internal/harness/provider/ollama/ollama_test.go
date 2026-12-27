package ollama

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness"
	"amadeus/internal/harness/tools"
)

// serveFixture replays a captured Ollama response. The fixtures under
// testdata/ are literal bytes from a live qwen3:8b call on 2026-09-02 - the
// rule from Amadeus#18, where using invented JSON would have hidden that
// session_id arrives on every line.
func serveFixture(t *testing.T, name string) *httptest.Server {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Write(data)
	}))
}

func newProvider(t *testing.T, srv *httptest.Server) *Provider {
	t.Helper()
	return New(WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
}

// TestToolCallArgumentsAreAnObject pins the finding that shaped this adapter:
// Ollama sends arguments as a JSON object, where OpenAI-compatible APIs send a
// JSON string. Treating it as a string would have produced a double-encoded
// payload no tool could parse.
func TestToolCallArgumentsAreAnObject(t *testing.T) {
	srv := serveFixture(t, "single_tool_call.jsonl")
	defer srv.Close()

	res, err := newProvider(t, srv).Complete(context.Background(),
		harness.ProviderRequest{Model: "qwen3:8b"}, nil)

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
		t.Fatalf("arguments are not directly unmarshalable: %v (raw: %s)", err, call.Input)
	}
	if args.Path != "internal/router/router.go" {
		t.Fatalf("path = %q", args.Path)
	}
	if !strings.HasPrefix(call.ID, "call_") {
		t.Fatalf("ID = %q, want the server-generated id", call.ID)
	}
}

// TestStopReasonIsDerivedFromContent: Ollama reports done_reason "stop" even
// when it emitted tool calls. Trusting that field would end the loop right
// where it needs to continue.
func TestStopReasonIsDerivedFromContent(t *testing.T) {
	srv := serveFixture(t, "single_tool_call.jsonl")
	defer srv.Close()

	res, err := newProvider(t, srv).Complete(context.Background(),
		harness.ProviderRequest{Model: "qwen3:8b"}, nil)

	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if res.StopReason != harness.StopToolUse {
		t.Fatalf("StopReason = %q, want %q despite done_reason=stop on the wire",
			res.StopReason, harness.StopToolUse)
	}
}

func TestBuildRequestAttachesBase64ImagesToUserMessage(t *testing.T) {
	provider := New(WithThinking(false))
	request := provider.buildRequest(harness.ProviderRequest{
		Model:    "qwen3-vl",
		Messages: []harness.Message{{Role: harness.RoleUser, Content: "Describe this."}},
		Images:   []string{"aGVsbG8="},
	})
	if len(request.Messages) != 1 || len(request.Messages[0].Images) != 1 || request.Messages[0].Images[0] != "aGVsbG8=" {
		t.Fatalf("wire messages = %+v", request.Messages)
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"images":["aGVsbG8="]`) || !strings.Contains(string(encoded), `"think":false`) {
		t.Fatalf("wire request omitted Ollama images field: %s", encoded)
	}
}

func TestBuildRequestDefaultsThinkToTrueAndAllowsExplicitOverride(t *testing.T) {
	request := New().buildRequest(harness.ProviderRequest{Model: "qwen3:8b"})
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"think":true`) {
		t.Fatalf("default request must enable Ollama thinking: %s", encoded)
	}

	for _, tc := range []struct {
		value bool
		want  string
	}{{value: false, want: `"think":false`}, {value: true, want: `"think":true`}} {
		request := New(WithThinking(tc.value)).buildRequest(harness.ProviderRequest{Model: "qwen3:8b"})
		encoded, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(encoded), tc.want) {
			t.Errorf("explicit think=%t request = %s, want %s", tc.value, encoded, tc.want)
		}
	}
}

func TestCompletePostsBase64ImagesWithoutOpeningANetworkSocket(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/api/show" {
			// The model's context length (K1); unknown here.
			return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		}
		if req.URL.Path != "/api/chat" {
			t.Fatalf("request path = %q", req.URL.Path)
		}
		var got wireRequest
		if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if len(got.Messages) != 1 || len(got.Messages[0].Images) != 1 || got.Messages[0].Images[0] != "aGVsbG8=" || got.Think == nil || *got.Think {
			t.Fatalf("image request = %+v", got)
		}
		return &http.Response{
			StatusCode: http.StatusOK, Header: make(http.Header),
			Body:    io.NopCloser(strings.NewReader(`{"model":"qwen3-vl","message":{"role":"assistant","content":"ok"},"done":true}`)),
			Request: req,
		}, nil
	})}
	provider := New(WithBaseURL("http://ollama.test"), WithHTTPClient(client), WithThinking(false))
	result, err := provider.Complete(context.Background(), harness.ProviderRequest{
		Model: "qwen3-vl", Messages: []harness.Message{{Role: harness.RoleUser, Content: "Describe."}}, Images: []string{"aGVsbG8="},
	}, nil)
	if err != nil || result.Content != "ok" {
		t.Fatalf("result=%+v error=%v", result, err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// TestThinkingIsSeparateFromContent is the improvement over the CLI path.
// Amadeus#18 found qwen3 streaming raw chain-of-thought as if it were the
// answer; the HTTP API puts it in its own field.
func TestThinkingIsSeparateFromContent(t *testing.T) {
	srv := serveFixture(t, "text_with_thinking.jsonl")
	defer srv.Close()

	var thinking, text strings.Builder
	res, err := newProvider(t, srv).Complete(context.Background(),
		harness.ProviderRequest{Model: "qwen3:8b"},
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
	if thinking.Len() == 0 {
		t.Fatal("no thinking events emitted")
	}
	if strings.Contains(res.Content, "Okay") {
		t.Fatalf("reasoning leaked into the answer: %q", res.Content)
	}
	if res.StopReason != harness.StopEndTurn {
		t.Fatalf("StopReason = %q, want %q", res.StopReason, harness.StopEndTurn)
	}
	if res.InputTokens == 0 || res.OutputTokens == 0 {
		t.Fatalf("token counts lost: %d/%d", res.InputTokens, res.OutputTokens)
	}
}

func TestRequestShape(t *testing.T) {
	var got wireRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"model":"m","message":{"role":"assistant","content":"ok"},"done":true,"done_reason":"stop"}`))
	}))
	defer srv.Close()

	_, err := newProvider(t, srv).Complete(context.Background(), harness.ProviderRequest{
		Model:     "qwen3:8b",
		System:    "Sen Amadeus'sun.",
		MaxTokens: 512,
		Messages: []harness.Message{
			{Role: harness.RoleUser, Content: "soru"},
			{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{
				{ID: "c1", Name: "read_file", Input: json.RawMessage(`{"path":"a.go"}`)},
			}},
			{Role: harness.RoleTool, Content: "içerik", ToolCallID: "c1", ToolName: "read_file"},
		},
		Tools: []harness.ToolSchema{{
			Name: "read_file", Description: "okur",
			Parameters: json.RawMessage(`{"type":"object","properties":{}}`),
		}},
	}, nil)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}

	if !got.Stream {
		t.Fatal("stream must be on; the loop relies on incremental events")
	}
	if got.Think == nil || !*got.Think {
		t.Fatalf("default request think = %v, want explicitly true", got.Think)
	}
	// System prompt goes in as the first message - Ollama has no separate
	// system field on /api/chat.
	if len(got.Messages) != 4 || got.Messages[0].Role != "system" {
		t.Fatalf("messages = %+v, want the system prompt prepended", got.Messages)
	}
	// The round trip was verified live: a tool result needs tool_name set, or
	// the model cannot tell which call it answers.
	last := got.Messages[3]
	if last.Role != "tool" || last.ToolName != "read_file" {
		t.Fatalf("tool result message = %+v", last)
	}
	assistant := got.Messages[2]
	if len(assistant.ToolCalls) != 1 || assistant.ToolCalls[0].Function.Name != "read_file" {
		t.Fatalf("assistant tool call lost: %+v", assistant)
	}
	if string(assistant.ToolCalls[0].Function.Arguments) != `{"path":"a.go"}` {
		t.Fatalf("arguments re-encoded: %s", assistant.ToolCalls[0].Function.Arguments)
	}
	if got.Tools[0].Type != "function" || got.Tools[0].Function.Name != "read_file" {
		t.Fatalf("tool schema = %+v", got.Tools[0])
	}
	if got.Options == nil || got.Options.NumPredict != 512 {
		t.Fatalf("max tokens not passed through: %+v", got.Options)
	}
}

func TestHTTPErrorCarriesTheServerMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":"model 'yok:8b' not found, try pulling it first"}`))
	}))
	defer srv.Close()

	_, err := newProvider(t, srv).Complete(context.Background(),
		harness.ProviderRequest{Model: "yok:8b"}, nil)

	if err == nil {
		t.Fatal("Complete = nil error on HTTP 404")
	}
	// "HTTP 404" alone would leave the user guessing; the server already says
	// exactly what is wrong.
	if !strings.Contains(err.Error(), "not found") {
		t.Fatalf("error = %q, want the server's own message", err)
	}
}

func TestMidStreamErrorIsReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"model":"m","message":{"role":"assistant","content":"başladım"},"done":false}` + "\n"))
		w.Write([]byte(`{"error":"context length exceeded"}` + "\n"))
	}))
	defer srv.Close()

	_, err := newProvider(t, srv).Complete(context.Background(),
		harness.ProviderRequest{Model: "m"}, nil)

	if err == nil || !strings.Contains(err.Error(), "context length") {
		t.Fatalf("err = %v, want the mid-stream error surfaced", err)
	}
}

// TestMalformedLinesAreSkipped: Amadeus#18 found raw non-JSON leaking into
// codex's stdout. Being tolerant here costs nothing and prevents one stray
// line from killing a turn.
func TestMalformedLinesAreSkipped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("bu JSON değil\n"))
		w.Write([]byte(`{"model":"m","message":{"role":"assistant","content":"merhaba"},"done":false}` + "\n"))
		w.Write([]byte("}{ bozuk\n"))
		w.Write([]byte(`{"model":"m","message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":5,"eval_count":3}` + "\n"))
	}))
	defer srv.Close()

	res, err := newProvider(t, srv).Complete(context.Background(),
		harness.ProviderRequest{Model: "m"}, nil)

	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if res.Content != "merhaba" {
		t.Fatalf("Content = %q, want the valid line's content", res.Content)
	}
}

// done_reason "length" changes nothing for any request but a compaction
// summarizer's (harness.IsSummarizerRequest, covered end to end in the engine
// tests): the session's own requests keep StopEndTurn.
func TestLengthStopIsEndTurnOutsideTheSummarizer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"model":"m","message":{"role":"assistant","content":"yarım"},"done":false}` + "\n"))
		w.Write([]byte(`{"model":"m","message":{"role":"assistant","content":""},"done":true,"done_reason":"length","prompt_eval_count":5,"eval_count":3}` + "\n"))
	}))
	defer srv.Close()
	res, err := newProvider(t, srv).Complete(context.Background(), harness.ProviderRequest{Model: "m", MaxTokens: 3}, nil)
	if err != nil || res.StopReason != harness.StopEndTurn || res.Content != "yarım" {
		t.Fatalf("Complete = %+v, %v", res, err)
	}
}

// providerFunc is a harness.Provider made of one function.
type providerFunc func(context.Context, harness.ProviderRequest, func(harness.ProviderEvent)) (harness.ProviderResult, error)

func (f providerFunc) Complete(ctx context.Context, req harness.ProviderRequest, onEvent func(harness.ProviderEvent)) (harness.ProviderResult, error) {
	return f(ctx, req, onEvent)
}

// A reply cut at the output cap that also carries a tool call is still cut for
// a compaction summarizer's request; any other request keeps StopToolUse. The
// summarizer's mark is only set by the harness, so the marked request is made
// from inside a compaction.
func TestLengthStopWithToolCallsIsCutOnlyForTheSummarizer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"model":"m","message":{"role":"assistant","content":"yarım","tool_calls":[{"function":{"name":"read_file","arguments":{"path":"x"}}}]},"done":false}` + "\n"))
		w.Write([]byte(`{"model":"m","message":{"role":"assistant","content":""},"done":true,"done_reason":"length","prompt_eval_count":5,"eval_count":3}` + "\n"))
	}))
	defer srv.Close()
	p := newProvider(t, srv)

	res, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "m", MaxTokens: 3}, nil)
	if err != nil || res.StopReason != harness.StopToolUse || res.Content != "yarım" || len(res.ToolCalls) != 1 {
		t.Fatalf("unmarked Complete = %+v, %v", res, err)
	}

	var marked []harness.ProviderResult
	side := providerFunc(func(ctx context.Context, req harness.ProviderRequest, onEvent func(harness.ProviderEvent)) (harness.ProviderResult, error) {
		res, err := p.Complete(ctx, req, onEvent)
		if err == nil {
			marked = append(marked, res)
		}
		return res, err
	})
	main := providerFunc(func(context.Context, harness.ProviderRequest, func(harness.ProviderEvent)) (harness.ProviderResult, error) {
		return harness.ProviderResult{StopReason: harness.StopEndTurn, Content: "ana özet"}, nil
	})
	loop, err := harness.New(main, tools.NewRegistry(),
		harness.WithSummarizer(harness.Summarizer{Provider: side, Model: "m", ContextWindow: func() int { return 1_000_000 }}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var stored []harness.Message
	for i := 0; i < 6; i++ {
		stored = append(stored,
			harness.Message{Role: harness.RoleUser, Content: strings.Repeat("s", 2000)},
			harness.Message{Role: harness.RoleAssistant, Content: strings.Repeat("y", 2000)})
	}
	if _, err := loop.Compact(context.Background(), harness.CompactRequest{SessionID: "s1", Messages: stored}, nil); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if len(marked) != 1 || marked[0].StopReason != harness.StopMaxTokens || marked[0].Content != "yarım" || len(marked[0].ToolCalls) != 1 {
		t.Fatalf("summarizer replies = %+v", marked)
	}
}

func TestMissingModelIsRejectedEarly(t *testing.T) {
	_, err := New().Complete(context.Background(), harness.ProviderRequest{}, nil)

	// Caught before any network call - the server's own error for this is far
	// less clear.
	if err == nil || !strings.Contains(err.Error(), "model") {
		t.Fatalf("err = %v, want an early rejection", err)
	}
}

func TestCostIsNilForALocalModel(t *testing.T) {
	srv := serveFixture(t, "text_with_thinking.jsonl")
	defer srv.Close()

	res, _ := newProvider(t, srv).Complete(context.Background(),
		harness.ProviderRequest{Model: "qwen3:8b"}, nil)

	// Reporting 0.0 would be a claim about price; nil is the absence of one.
	if res.CostUSD != nil {
		t.Fatalf("CostUSD = %v, want nil for a local model", *res.CostUSD)
	}
}

func TestContextCancellationStopsTheRequest(t *testing.T) {
	srv := serveFixture(t, "text_with_thinking.jsonl")
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := newProvider(t, srv).Complete(ctx, harness.ProviderRequest{Model: "qwen3:8b"}, nil)

	if err == nil {
		t.Fatal("Complete = nil error on a cancelled context")
	}
}
