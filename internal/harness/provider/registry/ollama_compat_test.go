package registry

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/harness"
	"amadeus/internal/harness/modelcaps"
	"amadeus/internal/harness/provider/openaicompat"
	"amadeus/internal/modelcatalog"
)

const ollamaTooLong = `{"error":{"message":"the prompt is longer than the context length currently available to the model","type":"api_error"}}`

// compatServer is an OpenAI compatible endpoint; ollama makes it an Ollama
// server (/api/version and /api/show answer). Every chat request is refused
// with ollamaTooLong. paths records what was asked.
type compatServer struct {
	mu    sync.Mutex
	paths []string
}

func newCompatServer(t *testing.T, ollama bool) (*httptest.Server, *compatServer) {
	t.Helper()
	rec := &compatServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec.mu.Lock()
		rec.paths = append(rec.paths, r.URL.Path)
		rec.mu.Unlock()
		switch {
		case r.URL.Path == "/api/version" && ollama:
			_, _ = w.Write([]byte(`{"version":"0.13.0"}`))
		case r.URL.Path == "/api/show" && ollama:
			if strings.Contains(string(body), `"vl"`) {
				_, _ = w.Write([]byte(`{"capabilities":["completion","vision"]}`))
				return
			}
			_, _ = w.Write([]byte(`{"capabilities":["completion","tools"]}`))
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(ollamaTooLong))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

func compatAccount(id, base string) accounts.Account {
	return accounts.Account{ID: id, Brand: "openai-compat", Local: true, BaseURL: base, Model: "m", Active: true}
}

func completeOnce(t *testing.T, a accounts.Account) error {
	t.Helper()
	p, err := Builtin().Build(openaicompat.AdapterName, ConfigFor(a, t.TempDir(), t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Complete(context.Background(), harness.ProviderRequest{Model: "m", Messages: []harness.Message{{Role: harness.RoleUser, Content: "selam"}}}, nil)
	if err == nil {
		t.Fatal("no error")
	}
	return err
}

// K1 acceptance 6: an openai-compat account on an Ollama server, refused for
// a prompt too long for the context, is told how to make the context larger;
// on a local server that is not Ollama the error is what it was.
func TestOllamaContextHintOnTheCompatPath(t *testing.T) {
	srv, _ := newCompatServer(t, true)
	err := completeOnce(t, compatAccount("o", srv.URL+"/v1"))
	lines := strings.Split(err.Error(), "\n")
	if len(lines) != 2 || lines[1] != OllamaContextHint || !strings.Contains(lines[0], "longer than the context length") {
		t.Fatalf("error %q", err)
	}

	other, _ := newCompatServer(t, false)
	err = completeOnce(t, compatAccount("l", other.URL+"/v1"))
	if strings.Contains(err.Error(), "\n") || strings.Contains(err.Error(), "OLLAMA_CONTEXT_LENGTH") {
		t.Fatalf("hint on a server that is not Ollama: %q", err)
	}
}

// K5 acceptance 4 (the source): an openai-compat account on an Ollama server
// knows its models' image input from /api/show.
func TestOllamaBehindCompatStatesImageInput(t *testing.T) {
	srv, _ := newCompatServer(t, true)
	src := Builtin().CapabilitySource(openaicompat.AdapterName, SourceConfig{Account: compatAccount("o", srv.URL+"/v1"), SecretsDir: t.TempDir()})
	for model, want := range map[string]modelcaps.Support{"vl": modelcaps.Yes, "txt": modelcaps.No} {
		caps, err := src.Capabilities(context.Background(), model)
		if err != nil || caps.ImageInput != want {
			t.Fatalf("%s: %+v %v", model, caps, err)
		}
	}
}

// Fix 4: an openai-compat account on an Ollama server takes no window from
// the embedded OpenAI table (a local "gpt-4o" is not GPT-4o, nor served with
// its window): the adapter's own answer is unknown there, while a local
// server that is not Ollama keeps the table's.
func TestOllamaBehindCompatHasNoTableWindow(t *testing.T) {
	if modelcaps.Lookup(modelcaps.Query{Adapter: openaicompat.AdapterName, Model: "gpt-4o"}).ContextWindow == 0 {
		t.Fatal("the table no longer knows gpt-4o: the test needs another name")
	}
	for ollama, wantKnown := range map[bool]bool{true: false, false: true} {
		srv, _ := newCompatServer(t, ollama)
		a := compatAccount("w", srv.URL+"/v1")
		p, err := Builtin().Build(openaicompat.AdapterName, ConfigFor(a, t.TempDir(), t.TempDir()))
		if err != nil {
			t.Fatal(err)
		}
		cw, ok := p.(harness.ContextWindower)
		if !ok {
			t.Fatal("no ContextWindower")
		}
		if got := cw.ContextWindow("gpt-4o") > 0; got != wantKnown {
			t.Fatalf("ollama %v: window %d", ollama, cw.ContextWindow("gpt-4o"))
		}
	}
}

// Fix 3: LoadedWindow on a session is the session's fixed window.
func TestLoadedWindowKeepsTheSessions(t *testing.T) {
	var length sync.Mutex
	show := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		length.Lock()
		s := show
		length.Unlock()
		if r.URL.Path == "/api/show" && s != "" {
			_, _ = w.Write([]byte(s))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	a := accounts.Account{ID: "ol", Brand: "ollama", Local: true, BaseURL: srv.URL, Active: true}
	if n, ok := LoadedWindow(context.Background(), a, "qwen3:8b", 0, "lw"); !ok || n != 0 {
		t.Fatalf("show fails: %d %v", n, ok)
	}
	length.Lock()
	show = `{"model_info":{"general.architecture":"qwen3","qwen3.context_length":40960}}`
	length.Unlock()
	if n, ok := LoadedWindow(context.Background(), a, "qwen3:8b", 0, "lw"); !ok || n != 0 {
		t.Fatalf("same session after recovery: %d %v, want unknown", n, ok)
	}
	if n, ok := LoadedWindow(context.Background(), a, "qwen3:8b", 0, "lw2"); !ok || n != 32_768 {
		t.Fatalf("new session: %d %v", n, ok)
	}
}

// recordAll replaces http.DefaultTransport (which every client here without
// a transport of its own uses) with one that records each request and
// answers it as an OpenAI compatible endpoint refusing a long prompt would.
func recordAll(t *testing.T) *[]string {
	t.Helper()
	var (
		mu   sync.Mutex
		urls []string
	)
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		urls = append(urls, r.Method+" "+r.URL.String())
		mu.Unlock()
		status, body := http.StatusBadRequest, ollamaTooLong
		if strings.HasSuffix(r.URL.Path, "/models") {
			status, body = http.StatusOK, `{"data":[{"id":"m","context_length":9000}]}`
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Request: r,
			Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	return &urls
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// K5 acceptance 5: an endpoint on the public internet is never asked whether
// it is Ollama - not by a turn, not by its capability source - and both
// behave as before: the same requests, the same error, the list's own
// source.
func TestPublicEndpointIsNeverProbed(t *testing.T) {
	urls := recordAll(t)
	for _, base := range []string{"https://llm.example.com/v1", "http://203.0.113.7:11434/v1"} {
		a := compatAccount("pub", base)
		err := completeOnce(t, a)
		pre := presetFor(a)
		_, want := openaicompat.New(*pre, "", openaicompat.WithBaseURL(base)).Complete(context.Background(),
			harness.ProviderRequest{Model: "m", Messages: []harness.Message{{Role: harness.RoleUser, Content: "selam"}}}, nil)
		if want == nil || err.Error() != want.Error() {
			t.Fatalf("error %q, want %q", err, want)
		}

		cfg := SourceConfig{Account: a, SecretsDir: t.TempDir()}
		src := Builtin().CapabilitySource(openaicompat.AdapterName, cfg)
		list, _ := modelcatalog.ChatModelListFor(a, cfg.SecretsDir)
		if direct := (modelcatalog.ChatModelsSource{List: list}); reflect.TypeOf(src) != reflect.TypeOf(direct) {
			t.Fatalf("source %T, want %T", src, direct)
		}
		if _, err := src.Capabilities(context.Background(), "m"); err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range *urls {
		if strings.Contains(u, "/api/") {
			t.Fatalf("probed %s (all: %v)", u, *urls)
		}
	}
	if len(*urls) == 0 {
		t.Fatal("nothing recorded")
	}
}
