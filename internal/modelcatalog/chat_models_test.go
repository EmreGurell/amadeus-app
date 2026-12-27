package modelcatalog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/modelcaps"
)

var _ modelcaps.Source = ChatModelsSource{}

func chatModelsServer(t *testing.T, body string) (*httptest.Server, *int) {
	t.Helper()
	resetChatModelsCache()
	t.Cleanup(resetChatModelsCache)
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func source(srv *httptest.Server) ChatModelsSource {
	return ChatModelsSource{List: ChatModelList{BaseURL: srv.URL + "/v1/", AccountID: "a", Client: srv.Client()}}
}

func TestChatModelsOpenRouterFields(t *testing.T) {
	body, err := os.ReadFile("testdata/openrouter_models.json")
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := chatModelsServer(t, string(body))
	for model, want := range map[string]modelcaps.Caps{
		"openai/gpt-5": {ContextWindow: 400_000, MaxOutput: 128_000, ImageInput: modelcaps.Yes, Tools: modelcaps.Yes,
			Reasoning: modelcaps.Reasoning{Efforts: []string{"high", "medium", "low", "minimal"}, Default: "medium"}},
		"deepseek/deepseek-v4-pro": {ContextWindow: 1_048_576, MaxOutput: 393_216, ImageInput: modelcaps.No, Tools: modelcaps.Yes,
			Reasoning: modelcaps.Reasoning{Efforts: []string{"xhigh", "high", "none"}, Default: "high"}},
		// The provider serves less than the model's window.
		"qwen/qwen3.8-27b": {ContextWindow: 262_144, MaxOutput: 235_929, ImageInput: modelcaps.Yes, Tools: modelcaps.Yes},
		// No tools, no reasoning: known, not unknown.
		"mistralai/pixtral-large-2502": {ContextWindow: 128_000, MaxOutput: 102_400, ImageInput: modelcaps.Yes, Tools: modelcaps.No,
			Reasoning: modelcaps.Reasoning{Efforts: []string{}}},
		"not/listed": {},
	} {
		got, err := source(srv).Capabilities(context.Background(), model)
		if err != nil {
			t.Fatal(err)
		}
		if model == "qwen/qwen3.8-27b" {
			got.Reasoning = modelcaps.Reasoning{}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s\n got %+v\nwant %+v", model, got, want)
		}
	}
}

func TestChatModelsOtherShapes(t *testing.T) {
	const list = `{"object":"list","data":[
		{"id":"plain","object":"model","owned_by":"library"},
		{"id":"deepseek-flash","name":"DeepSeek Flash","context_window":1048576,"max_output_tokens":393216,"input_modalities":["text","image"],"effort":{"supported_levels":["low","high"],"default_level":"high"}},
		{"id":"kimi-k3","context_length":1048576,"supports_image_in":true,"supports_reasoning":true},
		{"id":"kimi-text","context_length":262144,"supports_image_in":false,"supports_reasoning":false},
		{"id":"two-limits","max_output_tokens":8000,"top_provider":{"max_completion_tokens":4000}},
		{"id":"two-limits-reversed","max_output_tokens":4000,"top_provider":{"max_completion_tokens":8000}},
		{"id":"old-reasoning","supported_parameters":["tools","include_reasoning"]},
		{"id":"odd","context_length":"çok","supported_parameters":7},
		{"id":"zero","context_length":0,"top_provider":{"context_length":null,"max_completion_tokens":null}},
		{"object":"model"}, 42]}`
	srv, _ := chatModelsServer(t, list)
	models, err := source(srv).List.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []ChatModel{
		{ID: "plain", Label: "plain"},
		{ID: "deepseek-flash", Label: "DeepSeek Flash", Caps: modelcaps.Caps{ContextWindow: 1_048_576, MaxOutput: 393_216, ImageInput: modelcaps.Yes,
			Reasoning: modelcaps.Reasoning{Efforts: []string{"low", "high"}, Default: "high"}}},
		{ID: "kimi-k3", Label: "kimi-k3", Caps: modelcaps.Caps{ContextWindow: 1_048_576, ImageInput: modelcaps.Yes}},
		{ID: "kimi-text", Label: "kimi-text", Caps: modelcaps.Caps{ContextWindow: 262_144, ImageInput: modelcaps.No, Reasoning: modelcaps.Reasoning{Efforts: []string{}}}},
		// Two output limits: the smaller one is in force.
		{ID: "two-limits", Label: "two-limits", Caps: modelcaps.Caps{MaxOutput: 4000}},
		{ID: "two-limits-reversed", Label: "two-limits-reversed", Caps: modelcaps.Caps{MaxOutput: 4000}},
		// Reasons, efforts unknown: not "takes none".
		{ID: "old-reasoning", Label: "old-reasoning", Caps: modelcaps.Caps{Tools: modelcaps.Yes}},
		{ID: "odd", Label: "odd"},
		{ID: "zero", Label: "zero"},
	}
	if !reflect.DeepEqual(models, want) {
		t.Fatalf("models\n got %+v\nwant %+v", models, want)
	}
}

// A successful answer is asked for once per account; another account, and an
// expired answer, ask again.
func TestChatModelsCache(t *testing.T) {
	srv, n := chatModelsServer(t, `{"data":[{"id":"m","context_length":10}]}`)
	s := source(srv)
	for range 3 {
		if got, err := s.Capabilities(context.Background(), "m"); err != nil || got.ContextWindow != 10 {
			t.Fatalf("%+v, %v", got, err)
		}
	}
	if *n != 1 {
		t.Fatalf("asked %d times", *n)
	}
	other := s
	other.List.AccountID = "b"
	other.Capabilities(context.Background(), "m")
	if *n != 2 {
		t.Fatalf("second account: %d", *n)
	}
	chatModelsMu.Lock()
	for k, e := range chatModelsCache {
		e.expires = time.Now().Add(-time.Second)
		chatModelsCache[k] = e
	}
	chatModelsMu.Unlock()
	if s.Capabilities(context.Background(), "m"); *n != 3 {
		t.Fatalf("expired: %d", *n)
	}
}

// What cannot be read is unknown, is never cached, and its error carries
// neither the key nor the server's text.
func TestChatModelsErrors(t *testing.T) {
	resetChatModelsCache()
	t.Cleanup(resetChatModelsCache)
	const key = "sk-gizli-anahtar"
	status, body, n := 401, `{"error":"bad key `+key+`"}`, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if r.Header.Get("Authorization") != "Bearer "+key {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	defer srv.Close()
	s := source(srv)
	s.List.Key = func() (string, error) { return key, nil }
	for _, tc := range []struct {
		status int
		body   string
	}{{401, body}, {404, "x"}, {200, "<html>"}, {200, `{"models":[]}`}} {
		status, body = tc.status, tc.body
		got, err := s.Capabilities(context.Background(), "m")
		if err == nil || got.Known() != 0 || strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "bad key") {
			t.Errorf("%d %s = %+v, %v", tc.status, tc.body, got, err)
		}
	}
	if n != 4 {
		t.Fatalf("asked %d times", n)
	}
	noKey := errors.New("secret yok")
	s.List.Key = func() (string, error) { return "", noKey }
	if _, err := s.Capabilities(context.Background(), "m"); !errors.Is(err, noKey) || n != 4 {
		t.Fatalf("err = %v after %d requests", err, n)
	}
}
