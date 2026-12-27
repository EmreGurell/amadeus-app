package openaicompat

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/harness"
	"amadeus/internal/harness/provider/openaicompat/preset"
)

var updateGolden = flag.Bool("update-golden", false, "rewrite testdata/*.golden.json from the current code")

// testKey has no shape redact.Text would know it by.
const testKey = "gizlianahtarkuyruk123456"

func named(t *testing.T, name string) preset.Preset {
	t.Helper()
	p, ok := preset.Named(name)
	if !ok {
		t.Fatalf("no preset %q", name)
	}
	return p
}

// custom is a provider without any preset of its own.
func custom(srv *httptest.Server) *Provider {
	p, _ := preset.Named("openai-compat")
	return New(p, testKey, WithBaseURL(srv.URL+"/v1/"), WithHTTPClient(srv.Client()))
}

// serve answers every request with body as an event stream.
func serve(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

type events struct {
	text, thinking string
	tools          []string
}

func collect(e *events) func(harness.ProviderEvent) {
	return func(ev harness.ProviderEvent) {
		switch ev.Type {
		case harness.EventText:
			e.text += ev.Delta
		case harness.EventThinking:
			e.thinking += ev.Delta
		case harness.EventToolUse:
			e.tools = append(e.tools, ev.ToolName+" "+string(ev.Input))
		}
	}
}

// goldenRequest exercises every message shape buildRequest emits.
func goldenRequest(media mapMedia) harness.ProviderRequest {
	img := media.add("ekran", 10, 20)
	return harness.ProviderRequest{
		Model: "vendor/model-1", System: "Sen Amadeus'sun.", MaxTokens: 8000, Media: media,
		Tools: []harness.ToolSchema{
			{Name: "Read", Description: "okur", Parameters: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)},
			{Name: "Bash", Parameters: json.RawMessage(`{"type":"object"}`)},
		},
		Messages: []harness.Message{
			{Role: harness.RoleUser, Content: "a.go'yu oku <b>"},
			{Role: harness.RoleAssistant, Content: "bakıyorum", Reasoning: "önce okurum", ToolCalls: []harness.ToolCall{
				{ID: "call_1", Name: "Read", Input: json.RawMessage(`{"path":"a.go"}`)},
				{ID: "call_2", Name: "ReadMediaFile", Input: json.RawMessage(`{"path":"ekran.png"}`)},
			}},
			{Role: harness.RoleTool, ToolCallID: "call_1", ToolName: "Read", Content: "package a"},
			{Role: harness.RoleTool, ToolCallID: "call_2", ToolName: "ReadMediaFile", Content: "görsel 10x20", Media: []harness.MediaRef{img}},
			{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: "call_3", Name: "Bash", Input: json.RawMessage(`"{bozuk"`)}}},
			{Role: harness.RoleTool, ToolCallID: "call_3", ToolName: "Bash", Content: "invalid_input", IsError: true},
			{Role: harness.RoleUser, Content: "devam"},
		},
	}
}

func TestGoldenRequestBody(t *testing.T) {
	srv, body := probeServer(t, sse(fixture(t, "no_usage.sse")))
	if _, err := custom(srv).Complete(context.Background(), goldenRequest(mapMedia{}), nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", "request.golden.json")
	if *updateGolden {
		if err := os.WriteFile(path, *body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(*body, want) {
		t.Fatalf("body\n got %s\nwant %s", *body, want)
	}
}

func TestStreams(t *testing.T) {
	call := func(id, name, input string) harness.ToolCall {
		return harness.ToolCall{ID: id, Name: name, Input: json.RawMessage(input)}
	}
	for _, tc := range []struct {
		fixture  string
		want     harness.ProviderResult
		thinking string
	}{
		{"ollama_text.sse", harness.ProviderResult{StopReason: harness.StopEndTurn, Content: "Merhaba.", InputTokens: 21, CacheReadInputTokens: 1, OutputTokens: 5}, ""},
		{"fragmented_call.sse", harness.ProviderResult{StopReason: harness.StopToolUse, Content: "bakıyorum",
			ToolCalls:   []harness.ToolCall{call("call_a1", "Read", `{"path":"a\u0062.go"}`)},
			InputTokens: 36, CacheReadInputTokens: 64, OutputTokens: 20}, ""},
		{"parallel_calls.sse", harness.ProviderResult{StopReason: harness.StopToolUse,
			ToolCalls:   []harness.ToolCall{call("call_1", "Read", `{"path":"b"}`), call("call_2", "Grep", `{"pattern":"x"}`)},
			InputTokens: 7, OutputTokens: 3}, ""},
		{"reasoning_content.sse", harness.ProviderResult{StopReason: harness.StopEndTurn, Content: "cevap",
			InputTokens: 20, CacheReadInputTokens: 30, OutputTokens: 9}, "önce düşün"},
		{"reasoning.sse", harness.ProviderResult{StopReason: harness.StopEndTurn, Content: "tamam", InputTokens: 11, OutputTokens: 4}, "tartıyorum"},
		{"no_usage.sse", harness.ProviderResult{StopReason: harness.StopEndTurn, Content: "selam"}, ""},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			var ev events
			got, err := custom(serve(t, fixture(t, tc.fixture))).Complete(context.Background(), harness.ProviderRequest{Model: "m"}, collect(&ev))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("result\n got %+v\nwant %+v", got, tc.want)
			}
			if ev.thinking != tc.thinking || ev.text != tc.want.Content || len(ev.tools) != len(tc.want.ToolCalls) {
				t.Errorf("events = %+v", ev)
			}
		})
	}
}

// What the local server really sent (recorded): whole calls in one fragment,
// reasoning beside them.
func TestRecordedToolCalls(t *testing.T) {
	for name, paths := range map[string][]string{"ollama_tool_call.sse": {"a.txt"}, "ollama_parallel.sse": {"a.txt", "b.txt"}} {
		res, err := custom(serve(t, fixture(t, name))).Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.StopReason != harness.StopToolUse || len(res.ToolCalls) != len(paths) || res.InputTokens == 0 || res.OutputTokens == 0 {
			t.Fatalf("%s = %+v", name, res)
		}
		for i, want := range paths {
			var in struct{ Path string }
			if json.Unmarshal(res.ToolCalls[i].Input, &in) != nil || in.Path != want || !strings.HasPrefix(res.ToolCalls[i].ID, "call_") {
				t.Errorf("%s call %d = %s %s", name, i, res.ToolCalls[i].ID, res.ToolCalls[i].Input)
			}
		}
	}
}

// oneChunk is a stream of the given delta and finish reason.
func oneChunk(delta, finish string) string {
	return `data: {"choices":[{"index":0,"delta":` + delta + `,"finish_reason":` + finish + `}]}` + "\n\ndata: [DONE]\n\n"
}

func TestToolCallShapes(t *testing.T) {
	for _, tc := range []struct {
		name, stream string
		want         []string // name + input
		ids          []string // "" = generated
		stop         string
	}{
		{"finish stop with a call", oneChunk(`{"tool_calls":[{"index":0,"id":"a","function":{"name":"Read","arguments":"{}"}}]}`, `"stop"`),
			[]string{"Read {}"}, []string{"a"}, harness.StopToolUse},
		{"no index, whole calls", oneChunk(`{"tool_calls":[{"id":"a","function":{"name":"Read","arguments":"{\"p\":1}"}},{"id":"b","function":{"name":"Read","arguments":"{\"p\":2}"}}]}`, `"tool_calls"`),
			[]string{`Read {"p":1}`, `Read {"p":2}`}, []string{"a", "b"}, harness.StopToolUse},
		{"no index, fragments", `data: {"choices":[{"delta":{"tool_calls":[{"id":"a","function":{"name":"Read","arguments":"{\"p\""}}]}}]}` + "\n" +
			oneChunk(`{"tool_calls":[{"function":{"arguments":":1}"}}]}`, `"tool_calls"`), []string{`Read {"p":1}`}, []string{"a"}, harness.StopToolUse},
		{"no index, no id", oneChunk(`{"tool_calls":[{"function":{"name":"Read","arguments":"{}"}},{"function":{"name":"Grep","arguments":"{}"}}]}`, `"tool_calls"`),
			[]string{"Read {}", "Grep {}"}, []string{"", ""}, harness.StopToolUse},
		{"one index for two calls", oneChunk(`{"tool_calls":[{"index":0,"id":"a","function":{"name":"Read","arguments":"{}"}},{"index":0,"id":"b","function":{"name":"Grep","arguments":"{}"}}]}`, `"tool_calls"`),
			[]string{"Read {}", "Grep {}"}, []string{"a", "b"}, harness.StopToolUse},
		{"id and name repeated", `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"Read","arguments":"{\"p\""}}]}}]}` + "\n" +
			oneChunk(`{"tool_calls":[{"index":0,"id":"a","function":{"name":"Read","arguments":":1}"}}]}`, `"tool_calls"`), []string{`Read {"p":1}`}, []string{"a"}, harness.StopToolUse},
		{"arguments as an object", oneChunk(`{"tool_calls":[{"index":0,"id":"a","function":{"name":"Read","arguments":{"p":1}}}]}`, `"tool_calls"`),
			[]string{`Read {"p":1}`}, []string{"a"}, harness.StopToolUse},
		{"no arguments", oneChunk(`{"tool_calls":[{"index":0,"id":"a","function":{"name":"Read"}}]}`, `"tool_calls"`),
			[]string{"Read {}"}, []string{"a"}, harness.StopToolUse},
		{"broken arguments stay JSON", oneChunk(`{"tool_calls":[{"index":0,"id":"a","function":{"name":"Read","arguments":"{\"p\":"}}]}`, `"tool_calls"`),
			[]string{`Read "{\"p\":"`}, []string{"a"}, harness.StopToolUse},
		{"cut by the output limit", oneChunk(`{"content":"x","tool_calls":[{"index":0,"id":"a","function":{"name":"Read","arguments":"{}"}},{"index":1,"id":"b","function":{"name":"Write","arguments":"{\"path\":\"a"}}]}`, `"length"`),
			[]string{"Read {}"}, []string{"a"}, harness.StopToolUse},
		{"only a cut call", oneChunk(`{"tool_calls":[{"index":0,"id":"b","function":{"name":"Write","arguments":"{\"path\":\"a"}}]}`, `"length"`),
			nil, nil, harness.StopMaxTokens},
		{"length", oneChunk(`{"content":"yarım"}`, `"length"`), nil, nil, harness.StopMaxTokens},
		{"tool_calls without a call", oneChunk(`{"content":"x"}`, `"tool_calls"`), nil, nil, harness.StopEndTurn},
		{"[DONE] without a finish reason", oneChunk(`{"content":"x"}`, `null`), nil, nil, harness.StopEndTurn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ev events
			res, err := custom(serve(t, tc.stream)).Complete(context.Background(), harness.ProviderRequest{Model: "m"}, collect(&ev))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			seen := map[string]bool{}
			for i, c := range res.ToolCalls {
				got = append(got, c.Name+" "+string(c.Input))
				if !json.Valid(c.Input) {
					t.Errorf("input is not JSON: %s", c.Input)
				}
				if want := tc.ids[i]; (want != "" && c.ID != want) || c.ID == "" || seen[c.ID] {
					t.Errorf("id %d = %q, want %q", i, c.ID, want)
				}
				seen[c.ID] = true
			}
			if !reflect.DeepEqual(got, tc.want) || !reflect.DeepEqual(ev.tools, tc.want) || res.StopReason != tc.stop {
				t.Fatalf("calls %v events %v stop %s, want %v %s", got, ev.tools, res.StopReason, tc.want, tc.stop)
			}
		})
	}
}

// A finish reason without [DONE] is a complete answer; some servers never send
// the marker.
func TestFinishWithoutDoneIsComplete(t *testing.T) {
	res, err := custom(serve(t, `data: {"choices":[{"delta":{"content":"tamam"},"finish_reason":"stop"}]}`+"\n\n")).
		Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil)
	if err != nil || res.Content != "tamam" {
		t.Fatalf("%+v, %v", res, err)
	}
}

// A 200 that is one JSON object is an answer too: an error noticed before the
// stream started, or a server that ignored stream.
func TestUnstreamedAnswer(t *testing.T) {
	answer := func(body string) (harness.ProviderResult, error) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			io.WriteString(w, body)
		}))
		defer srv.Close()
		return custom(srv).Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil)
	}
	res, err := answer(`{"choices":[{"message":{"content":"tamam","tool_calls":[{"id":"a","type":"function","function":{"name":"Read","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
	if err != nil || res.Content != "tamam" || len(res.ToolCalls) != 1 || res.InputTokens != 3 {
		t.Fatalf("%+v, %v", res, err)
	}
	if _, err := answer(`{"error":{"code":503,"message":"no provider"}}`); !harness.IsRetryable(err) {
		t.Fatalf("err = %v", err)
	}
}

// A malformed count never turns negative.
func TestUsageIsClamped(t *testing.T) {
	res, err := custom(serve(t, `data: {"choices":[{"delta":{"content":"x"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":-1,"cached_tokens":9}}`+"\n\ndata: [DONE]\n\n")).
		Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil)
	if err != nil || res.InputTokens != 0 || res.CacheReadInputTokens != 5 || res.OutputTokens != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestHeadersAndKey(t *testing.T) {
	for _, key := range []string{testKey, ""} {
		var got http.Header
		var path string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got, path = r.Header.Clone(), r.URL.Path
			io.WriteString(w, fixture(t, "no_usage.sse"))
		}))
		p := New(named(t, "openrouter"), key, WithBaseURL(srv.URL+"/api/v1/"))
		if _, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil); err != nil {
			t.Fatal(err)
		}
		srv.Close()
		if path != "/api/v1/chat/completions" {
			t.Errorf("path = %s", path)
		}
		want := []string{"Bearer " + key}
		if key == "" {
			want = nil
		}
		if !reflect.DeepEqual(got["Authorization"], want) {
			t.Errorf("Authorization = %v, want %v", got["Authorization"], want)
		}
		// Nothing that names the app or its user.
		for _, h := range []string{"Http-Referer", "Referer", "X-Title", "X-Openrouter-Title", "Originator"} {
			if got.Get(h) != "" {
				t.Errorf("%s sent: %q", h, got.Get(h))
			}
		}
		for h, v := range got {
			if strings.Contains(strings.ToLower(strings.Join(v, " ")), "amadeus") {
				t.Errorf("%s = %v", h, v)
			}
		}
	}
}

func TestMissingModelAndURL(t *testing.T) {
	pre := named(t, "openai-compat")
	if _, err := New(pre, "").Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil); err == nil || !strings.Contains(err.Error(), "base_url") {
		t.Errorf("no URL: %v", err)
	}
	if _, err := New(named(t, "lmstudio"), "").Complete(context.Background(), harness.ProviderRequest{}, nil); err == nil || !strings.Contains(err.Error(), "model belirtilmedi") {
		t.Errorf("no model: %v", err)
	}
}

// An endpoint that refuses a field is asked once more without it, and not
// offered it again by this Provider.
func TestDialectConcessions(t *testing.T) {
	type req struct {
		StreamOptions       json.RawMessage `json:"stream_options"`
		MaxTokens           int             `json:"max_tokens"`
		MaxCompletionTokens int             `json:"max_completion_tokens"`
	}
	var got []req
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body req
		json.NewDecoder(r.Body).Decode(&body)
		got = append(got, body)
		switch {
		case body.StreamOptions != nil:
			w.WriteHeader(422)
			io.WriteString(w, `{"detail":[{"loc":["body","stream_options"],"msg":"Extra inputs are not permitted"}]}`)
		case body.MaxTokens != 0:
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"message":"Unsupported parameter: 'max_tokens' is not supported with this model. Use 'max_completion_tokens' instead."}}`)
		default:
			io.WriteString(w, fixture(t, "no_usage.sse"))
		}
	}))
	defer srv.Close()
	p := custom(srv)
	for range 2 {
		if _, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "m", MaxTokens: 80}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 4 { // two refusals, then one request per call
		t.Fatalf("%d requests: %+v", len(got), got)
	}
	for _, g := range got[2:] {
		if g.StreamOptions != nil || g.MaxTokens != 0 || g.MaxCompletionTokens != 80 {
			t.Errorf("sent %+v", g)
		}
	}
}

// A field is given up only when the error object says that field was refused.
// The name turning up elsewhere in the body - the request quoted back, the
// user's own text - is not a refusal, and a body that is not JSON says nothing
// about any field. A server that keeps refusing is asked once more at most:
// each field is conceded once per request, so the loop cannot spin.
func TestOnlyAStatedRefusalIsConceded(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		capped bool
		posts  int
	}{
		{"unrelated 400", `{"error":{"message":"unknown model"}}`, false, 1},
		{"the request quoted back", `{"error":"bad","input":{"stream_options":{"include_usage":true},"max_tokens":80}}`, true, 1},
		{"the user's own text quoted", `{"error":{"message":"content policy","param":"messages"},"prompt":"max_tokens nedir, stream_options ne yapar?"}`, true, 1},
		{"not JSON", `stream_options and max_tokens are not supported`, true, 1},
		{"the request quoted in the message", `{"error":{"message":"Invalid request: {\"stream_options\":{\"include_usage\":true},\"max_tokens\":80}"}}`, true, 1},
		{"a refusal of something else beside the quoted request", `{"error":{"message":"Unknown field 'foo' in {\"stream_options\":{\"include_usage\":true},\"max_tokens\":80}"}}`, true, 1},
		{"the user's text quoted in the message", `{"error":{"message":"Images are not supported. Prompt was: stream_options nedir, max_tokens nedir"}}`, true, 1},
		{"unknown model, fields named", `{"error":{"message":"unknown model 'x' for a request with max_tokens"}}`, true, 1},
		{"a longer field name", `{"error":{"message":"Unsupported parameter: 'max_tokens_to_sample'"}}`, true, 1},
		{"a tool's own parameter", `{"detail":[{"loc":["body","tools",0,"function","parameters","max_tokens"],"msg":"Extra inputs are not permitted"}]}`, true, 1},
		{"a detail entry quoting its input", `{"detail":[{"loc":["body","foo"],"msg":"Extra inputs are not permitted","input":{"stream_options":{},"max_tokens":80}}]}`, true, 1},
		// About the value, not about sending the field.
		{"a detail entry about the value", `{"detail":[{"loc":["body","max_tokens"],"msg":"Input should be less than or equal to 50"}]}`, true, 1},
		{"an invalid value", `{"error":{"message":"Invalid value for 'max_tokens': integer above maximum","param":"max_tokens","code":"integer_above_max_value"}}`, true, 1},
		{"an unsupported value", `{"error":{"message":"Unsupported value: 'max_tokens' does not support 80 with this model.","param":"max_tokens","code":"unsupported_value"}}`, true, 1},
		{"a value refused", `{"error":{"message":"max_tokens must be a positive integer"}}`, true, 1},
		{"no cap sent", `{"error":{"message":"Unsupported parameter: 'max_tokens'","param":"max_tokens","code":"unsupported_parameter"}}`, false, 1},
		// OpenAI's shape: the refused field in param, the reason in code. The
		// message recommends max_completion_tokens; what decides is that
		// max_tokens was refused.
		{"OpenAI unsupported_parameter", `{"error":{"message":"Unsupported parameter: 'max_tokens' is not supported with this model. Use 'max_completion_tokens' instead.","type":"invalid_request_error","param":"max_tokens","code":"unsupported_parameter"}}`, true, 2},
		{"refused in the message alone", `{"error":{"message":"Extra inputs are not permitted: stream_options"}}`, false, 2},
		{"refused by param alone", `{"error":{"message":"nope","param":"stream_options.include_usage"}}`, false, 2},
		{"unrecognized argument", `{"error":{"message":"Unrecognized request argument supplied: stream_options"}}`, false, 2},
		{"the field first", `{"message":"max_tokens is deprecated, use max_completion_tokens","code":400}`, true, 2},
		{"a plain error string", `{"error":"json: unknown field \"stream_options\""}`, false, 2},
		{"not supported by the model", `{"error":{"message":"This model does not support max_tokens","param":null,"code":null}}`, true, 2},
		{"a long quoted request beside the refusal", `{"error":{"message":"Unsupported parameter: stream_options","param":"stream_options"},"request":"` + strings.Repeat("x", 3*maxErrorText) + `"}`, false, 2},
		// Oddly shaped neighbours do not hide the refusal.
		{"a param of another shape", `{"error":{"message":"Unknown parameter: 'stream_options'.","param":["x"]}}`, false, 2},
		{"pydantic detail", `{"detail":[{"loc":["body","stream_options"],"msg":"Extra inputs are not permitted"}]}`, false, 2},
		// Both at once: one concession each, still one resend.
		{"both fields refused", `{"detail":[{"loc":["body","stream_options"],"msg":"Extra inputs are not permitted"},{"loc":["body","max_tokens"],"msg":"Unsupported parameter"}]}`, true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n++
				w.WriteHeader(400)
				io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			p := custom(srv)
			req := harness.ProviderRequest{Model: "m"}
			if tc.capped {
				req.MaxTokens = 80
			}
			if _, err := p.Complete(context.Background(), req, nil); err == nil {
				t.Fatal("a 400 produced no error")
			}
			if n != tc.posts {
				t.Errorf("%d POSTs, want %d", n, tc.posts)
			}
			// Nothing succeeded, so nothing is remembered either.
			if d := p.known(); d != (dialect{}) {
				t.Errorf("remembered %+v from a request that was refused too", d)
			}
		})
	}
}

// Two Completes run at once: the one that finishes second started from an
// older copy of the dialect and must not write the first one's concession
// away. Run under -race.
func TestConcurrentCompletesKeepWhatWasLearned(t *testing.T) {
	stalePosted, learnerDone := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model         string          `json:"model"`
			StreamOptions json.RawMessage `json:"stream_options"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		switch {
		case body.Model == "stale":
			// Its dialect copy is already taken; let it finish last.
			close(stalePosted)
			<-learnerDone
		case body.StreamOptions != nil:
			w.WriteHeader(422)
			io.WriteString(w, `{"detail":[{"loc":["body","stream_options"],"msg":"Extra inputs are not permitted"}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, fixture(t, "no_usage.sse"))
	}))
	defer srv.Close()
	p := custom(srv)

	stale := make(chan error, 1)
	go func() {
		_, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "stale"}, nil)
		stale <- err
	}()
	<-stalePosted
	if _, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "learner"}, nil); err != nil {
		t.Fatal(err)
	}
	if !p.known().noUsage {
		t.Fatal("the learner did not record the concession")
	}
	close(learnerDone)
	if err := <-stale; err != nil {
		t.Fatal(err)
	}
	if !p.known().noUsage {
		t.Fatal("the stale Complete wrote the concession away")
	}
}

// The same without an order between them, which is what -race needs: each half
// of the calls learns the other field.
func TestParallelCompletesLearnBothFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model         string          `json:"model"`
			StreamOptions json.RawMessage `json:"stream_options"`
			MaxTokens     int             `json:"max_tokens"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		field := ""
		if body.Model == "a" && body.StreamOptions != nil {
			field = "stream_options"
		} else if body.Model == "b" && body.MaxTokens != 0 {
			field = "max_tokens"
		}
		if field != "" {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"message":"Unsupported parameter","param":"`+field+`"}}`)
			return
		}
		io.WriteString(w, fixture(t, "no_usage.sse"))
	}))
	defer srv.Close()
	p := custom(srv)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			model := string("ab"[i%2])
			if _, err := p.Complete(context.Background(), harness.ProviderRequest{Model: model, MaxTokens: 80}, nil); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if d := p.known(); d != (dialect{noUsage: true, completionTokens: true}) {
		t.Errorf("learned %+v", d)
	}
}

func TestPresetOutputCapField(t *testing.T) {
	for name, want := range map[string][2]int{"moonshot": {0, 9}, "openrouter": {9, 0}, "deepseek": {9, 0}, "lmstudio": {9, 0}} {
		p := New(named(t, name), "")
		w := p.buildRequest(harness.ProviderRequest{Model: "m", MaxTokens: 9}, p.dialect)
		if got := [2]int{w.MaxTokens, w.MaxCompletionTokens}; got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
}

// Reasoning is kept, and goes back, only under the preset's field.
func TestReasoningGoesBackWhereThePresetSays(t *testing.T) {
	for name, field := range map[string]string{
		"deepseek": "reasoning_content", "moonshot": "reasoning_content", "openrouter": "reasoning", "lmstudio": "", "openai-compat": "",
	} {
		srv := serve(t, fixture(t, "reasoning_content.sse"))
		p := New(named(t, name), "", WithBaseURL(srv.URL))
		res, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		kept := ""
		if field != "" {
			kept = "önce düşün"
		}
		if res.Reasoning != kept {
			t.Errorf("%s keeps %q, want %q", name, res.Reasoning, kept)
		}
		body, _ := json.Marshal(p.buildRequest(harness.ProviderRequest{Model: "m", Messages: []harness.Message{
			{Role: harness.RoleUser, Content: "q"},
			{Role: harness.RoleAssistant, Content: "a", Reasoning: "önce düşün"},
			{Role: harness.RoleUser, Content: "q2"},
			{Role: harness.RoleAssistant, Reasoning: "sonra", ToolCalls: []harness.ToolCall{{ID: "c", Name: "Read", Input: json.RawMessage(`{}`)}}},
			{Role: harness.RoleTool, ToolCallID: "c", Content: "r"},
		}}, p.dialect).Messages)
		for _, f := range []string{"reasoning_content", "reasoning"} {
			want := 0
			if f == field {
				want = 2 // every earlier assistant message, not only the open tool loop's
			}
			if n := strings.Count(string(body), `"`+f+`":`); n != want {
				t.Errorf("%s: %d × %s, want %d in %s", name, n, f, want, body)
			}
		}
	}
}

// A server may quote the key it refused; neither an error nor anything logged
// from it carries the key.
func TestKeyNeverReachesAnError(t *testing.T) {
	const other = "sk-baskasinin-anahtari"
	quoting := `{"error":{"message":"refused ` + testKey + `, and ` + other + `"}}`
	for name, h := range map[string]http.HandlerFunc{
		"HTTP 401": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401); io.WriteString(w, quoting) },
		"HTTP 500": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(500)
			io.WriteString(w, strings.Repeat("x ", maxErrorText/2-4)+testKey+strings.Repeat(" y", maxErrorText))
		},
		"stream": func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "data: "+quoting+"\n\n") },
		"cut":    func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, fixture(t, "cut.sse")) },
	} {
		srv := httptest.NewServer(h)
		_, err := custom(srv).Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil)
		srv.Close()
		if err == nil || strings.Contains(err.Error(), testKey[:8]) || strings.Contains(err.Error(), other) {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && len(err.Error()) > maxErrorText+200 {
			t.Errorf("%s: error text of %d bytes", name, len(err.Error()))
		}
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	p := custom(closed)
	closed.Close()
	if _, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil); err == nil || strings.Contains(err.Error(), testKey) {
		t.Errorf("transport: %v", err)
	}
}

// A model whose live metadata says "no tools" is still offered them (the
// adapter does not look); what the provider answers is what the user reads.
func TestToolRefusalIsPassedThrough(t *testing.T) {
	srv, body := probeServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(404)
		io.WriteString(w, `{"error":{"message":"No endpoints found that support tool use.","code":404}}`)
	})
	_, err := custom(srv).Complete(context.Background(), harness.ProviderRequest{Model: "m", Tools: []harness.ToolSchema{{Name: "Read"}}}, nil)
	if err == nil || harness.IsRetryable(err) || !strings.Contains(err.Error(), "support tool use") || !bytes.Contains(*body, []byte(`"tools"`)) {
		t.Fatalf("err = %v, body %s", err, *body)
	}
}
