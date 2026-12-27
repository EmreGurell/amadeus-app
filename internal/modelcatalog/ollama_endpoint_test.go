package modelcatalog

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/harness/modelcaps"
)

// K5: an OpenAI compatible endpoint is asked whether it is an Ollama server
// only when its address is this machine or a private network.
func TestMayProbeOllama(t *testing.T) {
	for endpoint, want := range map[string]bool{
		"http://localhost:11434/v1":     true,
		"http://127.0.0.1:11434/v1":     true,
		"http://127.8.9.10:8080":        true,
		"http://[::1]:11434/v1":         true,
		"http://10.0.0.5:11434/v1":      true,
		"http://172.16.4.2:11434/v1":    true,
		"http://172.31.255.1/v1":        true,
		"http://192.168.1.20:11434/v1/": true,
		"http://studio.local:11434/v1":  true,
		"http://STUDIO.LOCAL/v1":        true,
		"http://[fd00::5]:11434/v1":     true,
		"http://localhost.:11434/v1":    true,
		"http://studio.local.:11434":    true,
		"http://[::ffff:127.0.0.1]:80":  true,
		"http://[::ffff:8.8.8.8]:11434": false,
		"http://[2001:4860::8888]/v1":   false,
		"http://localhost.example./v1":  false,
		"http://.local/v1":              false,
		"https://api.openai.com/v1":     false,
		"https://openrouter.ai/api/v1":  false,
		"http://8.8.8.8:11434/v1":       false,
		"http://172.32.0.1/v1":          false,
		"http://100.64.0.1/v1":          true, // CGNAT / Tailscale
		"http://100.100.5.5:11434/v1":   true,
		"http://100.127.255.254/v1":     true,
		"http://100.63.255.255/v1":      false,
		"http://100.128.0.1/v1":         false,
		"http://169.254.1.1/v1":         false,
		"http://ollama.example.com/v1":  false,
		"http://localhost.example/v1":   false,
		"http://intranet/v1":            false,
		"":                              false,
		"not a url":                     false,
	} {
		if got := MayProbeOllama(endpoint); got != want {
			t.Errorf("MayProbeOllama(%q) = %v, want %v", endpoint, got, want)
		}
	}
}

func TestOllamaRootOf(t *testing.T) {
	for in, want := range map[string]string{
		"http://127.0.0.1:11434/v1":       "http://127.0.0.1:11434",
		"http://127.0.0.1:11434/v1/":      "http://127.0.0.1:11434",
		"http://127.0.0.1:11434":          "http://127.0.0.1:11434",
		"http://127.0.0.1:9000/ollama/v1": "http://127.0.0.1:9000/ollama",
		// No credential in the URL goes out with a probe (K1/K5 fix 1).
		"http://user:secret@127.0.0.1:11434/v1":  "http://127.0.0.1:11434",
		"http://127.0.0.1:11434/v1?key=secret#x": "http://127.0.0.1:11434",
	} {
		if got := ollamaRootOf(in); got != want {
			t.Errorf("ollamaRootOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// fakeCompatOllama is an Ollama server behind its OpenAI compatible API:
// /api/version answers (when version is set), /api/show states each model's
// capabilities (a model missing from caps gets HTTP 500), /v1/models lists
// what Ollama lists there (no modalities).
type fakeCompatOllama struct {
	versions atomic.Int32
	shows    atomic.Int32
	mu       sync.Mutex
	paths    []string
}

func newFakeCompatOllama(t *testing.T, version string, caps map[string][]string) (*httptest.Server, *fakeCompatOllama) {
	t.Helper()
	f := &fakeCompatOllama{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.mu.Unlock()
		switch r.URL.Path {
		case "/api/version":
			f.versions.Add(1)
			if version == "" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(`{"version":"` + version + `"}`))
		case "/api/show":
			f.shows.Add(1)
			for model, c := range caps {
				if strings.Contains(string(body), `"`+model+`"`) {
					_, _ = w.Write([]byte(`{"capabilities":["` + strings.Join(c, `","`) + `"]}`))
					return
				}
			}
			http.Error(w, "boom", http.StatusInternalServerError)
		case "/v1/models":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"vl","object":"model","owned_by":"library"},{"id":"txt","object":"model","owned_by":"library"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, f
}

func TestDetectOllamaIsAskedOnce(t *testing.T) {
	srv, f := newFakeCompatOllama(t, "0.13.0", nil)
	for range 3 {
		root, ok := DetectOllama(context.Background(), srv.Client(), srv.URL+"/v1")
		if !ok || root != srv.URL {
			t.Fatalf("DetectOllama = %q %v", root, ok)
		}
	}
	if n := f.versions.Load(); n != 1 {
		t.Fatalf("/api/version asked %d times, want once", n)
	}

	other, g := newFakeCompatOllama(t, "", nil)
	for range 2 {
		if _, ok := DetectOllama(context.Background(), other.Client(), other.URL+"/v1"); ok {
			t.Fatal("a server without /api/version is Ollama")
		}
	}
	if n := g.versions.Load(); n != 1 {
		t.Fatalf("a refusal asked %d times, want once (cached)", n)
	}
}

// recordingTransport records every request and answers none.
type recordingTransport struct {
	mu   sync.Mutex
	urls []string
}

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.urls = append(r.urls, req.URL.String())
	r.mu.Unlock()
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(`{"version":"0.13.0"}`))}, nil
}

// K5 acceptance 5: a public address is never probed, whatever it would answer.
func TestDetectOllamaNeverProbesAPublicAddress(t *testing.T) {
	rec := &recordingTransport{}
	client := &http.Client{Transport: rec}
	for _, endpoint := range []string{"https://api.example.com/v1", "http://203.0.113.7:11434/v1", "https://openrouter.ai/api/v1"} {
		if _, ok := DetectOllama(context.Background(), client, endpoint); ok {
			t.Fatalf("%s detected as Ollama", endpoint)
		}
	}
	if len(rec.urls) != 0 {
		t.Fatalf("probed %v", rec.urls)
	}
}

// K5 acceptance 4: an Ollama server behind an OpenAI compatible endpoint
// states image input through /api/show: vision yes, without it no, an
// unreadable answer unknown (an error, which the resolver logs).
func TestOllamaAwareSource(t *testing.T) {
	srv, f := newFakeCompatOllama(t, "0.13.0", map[string][]string{"vl": {"completion", "vision"}, "txt": {"completion", "tools"}})
	list := ChatModelList{BaseURL: srv.URL + "/v1", AccountID: "o", Client: srv.Client()}
	src := OllamaAwareSource{Endpoint: list.BaseURL, Client: srv.Client(), Fallback: ChatModelsSource{List: list}}
	if src.Provides()&modelcaps.FieldImageInput == 0 {
		t.Fatal("image input not provided")
	}
	for model, want := range map[string]modelcaps.Support{"vl": modelcaps.Yes, "txt": modelcaps.No} {
		caps, err := src.Capabilities(context.Background(), model)
		if err != nil || caps.ImageInput != want {
			t.Fatalf("%s: %+v %v, want %v", model, caps, err, want)
		}
	}
	if caps, err := src.Capabilities(context.Background(), "broken"); err == nil || caps.ImageInput != modelcaps.Unknown {
		t.Fatalf("broken: %+v %v, want unknown with an error", caps, err)
	}
	if f.versions.Load() != 1 {
		t.Fatalf("/api/version asked %d times", f.versions.Load())
	}
}

// A local endpoint that is not Ollama keeps its own list's answer.
func TestOllamaAwareSourceFallsBack(t *testing.T) {
	resetChatModelsCache()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"m","context_length":9000,"architecture":{"input_modalities":["text","image"]}}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	list := ChatModelList{BaseURL: srv.URL + "/v1", AccountID: "l", Client: srv.Client()}
	src := OllamaAwareSource{Endpoint: list.BaseURL, Client: srv.Client(), Fallback: ChatModelsSource{List: list}}
	got, err := src.Capabilities(context.Background(), "m")
	want, _ := ChatModelsSource{List: list}.Capabilities(context.Background(), "m")
	if err != nil || got.ContextWindow != 9000 || got.ImageInput != modelcaps.Yes || got.ContextWindow != want.ContextWindow {
		t.Fatalf("got %+v %v, want %+v", got, err, want)
	}
	if src.Provides() != (ChatModelsSource{}).Provides() {
		t.Fatal("fields differ from the list's")
	}
}

// redirectingPair is a local server that answers every request with a 302 to
// another host, and that host, counting what reaches it.
func redirectingPair(t *testing.T) (first *httptest.Server, reached *atomic.Int32) {
	t.Helper()
	reached = &atomic.Int32{}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		switch r.URL.Path {
		case "/api/version":
			_, _ = w.Write([]byte(`{"version":"0.13.0"}`))
		default:
			_, _ = w.Write([]byte(`{"capabilities":["completion","vision"]}`))
		}
	}))
	t.Cleanup(other.Close)
	// "localhost" names the other host: not the first server's address.
	target := strings.Replace(other.URL, "127.0.0.1", "localhost", 1)
	first = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(first.Close)
	return first, reached
}

// Fix 1: a probe never follows a redirect; a 3xx is "not Ollama" / "cannot
// be read", and the host it names is never asked.
func TestOllamaProbesDoNotFollowRedirects(t *testing.T) {
	resetOllamaImageInputCache()
	t.Cleanup(resetOllamaImageInputCache)
	first, reached := redirectingPair(t)
	for name, client := range map[string]*http.Client{"nil": nil, "server's": first.Client()} {
		if _, ok := DetectOllama(context.Background(), client, first.URL+"/"+name+"/v1"); ok {
			t.Fatalf("%s client: a redirect was taken for Ollama", name)
		}
		if _, err := OllamaImageInput(context.Background(), client, first.URL, "vl"); err == nil {
			t.Fatalf("%s client: a redirected /api/show was read", name)
		}
		if _, err := CachedOllamaImageInput(context.Background(), client, first.URL, "vl"); err == nil {
			t.Fatalf("%s client: a redirected cached /api/show was read", name)
		}
	}
	if n := reached.Load(); n != 0 {
		t.Fatalf("the redirect target was asked %d times", n)
	}
}

// Fix 2: a credential written into the configured URL never goes out with a
// probe.
func TestOllamaProbesCarryNoUserinfo(t *testing.T) {
	resetOllamaImageInputCache()
	t.Cleanup(resetOllamaImageInputCache)
	var leaked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.URL.User != nil || r.URL.RawQuery != "" {
			leaked.Add(1)
		}
		switch r.URL.Path {
		case "/api/version":
			_, _ = w.Write([]byte(`{"version":"0.13.0"}`))
		case "/api/show":
			_, _ = w.Write([]byte(`{"capabilities":["vision"]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	withUser := strings.Replace(srv.URL, "http://", "http://user:secret@", 1)
	root, ok := DetectOllama(context.Background(), nil, withUser+"/v1?key=secret")
	if !ok || strings.Contains(root, "secret") {
		t.Fatalf("DetectOllama = %q %v", root, ok)
	}
	if v, err := OllamaImageInput(context.Background(), nil, withUser, "vl"); err != nil || !v {
		t.Fatalf("OllamaImageInput = %v %v", v, err)
	}
	if n := leaked.Load(); n != 0 {
		t.Fatalf("%d probes carried the URL's credential", n)
	}
}

// fakeDialClient is a client whose every connection goes through a fake
// dialer: no socket is opened. Connections are recorded; with target (a
// "host:port"), they are made to it, else refused.
type fakeDialClient struct {
	*http.Client
	mu     sync.Mutex
	dialed []string
}

func newFakeDialClient(target string) *fakeDialClient {
	f := &fakeDialClient{}
	f.Client = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		f.mu.Lock()
		f.dialed = append(f.dialed, addr)
		f.mu.Unlock()
		if target == "" {
			return nil, fmt.Errorf("test: no connection to %s", addr)
		}
		return (&net.Dialer{}).DialContext(ctx, network, target)
	}}}
	return f
}

func (f *fakeDialClient) dials() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.dialed...)
}

// stubSource is a capability source that states nothing and asks nobody.
type stubSource struct{}

func (stubSource) Provides() modelcaps.Field { return modelcaps.FieldImageInput }
func (stubSource) Capabilities(context.Context, string) (modelcaps.Caps, error) {
	return modelcaps.Caps{}, nil
}

// Fix 2 / fix2 item 1: the local-address restriction belongs to DETECTION,
// asking a server that is not known to be Ollama. Whatever the name check, a
// detected-path /api/show never makes a connection to a public address, and
// an OpenAI compatible endpoint there is not probed at all. No socket is
// opened in any of it (fake dialer).
func TestDetectedOllamaNeverReadsShowAtAPublicAddress(t *testing.T) {
	resetOllamaImageInputCache()
	t.Cleanup(resetOllamaImageInputCache)
	client := newFakeDialClient("")
	for _, base := range []string{"http://8.8.8.8:11434", "http://[::ffff:8.8.8.8]:11434", "http://203.0.113.7:11434", "http://100.128.0.1:11434"} {
		if _, err := requestOllamaVision(context.Background(), client.Client, base, "vl", true); err == nil {
			t.Fatalf("%s: /api/show was read", base)
		}
		if _, err := (OllamaSource{BaseURL: base, Client: client.Client, Detected: true}).Capabilities(context.Background(), "vl"); err == nil {
			t.Fatalf("%s: the detected source read /api/show", base)
		}
		endpoint := base + "/v1"
		if _, ok := DetectOllama(context.Background(), client.Client, endpoint); ok {
			t.Fatalf("%s: detected as Ollama", endpoint)
		}
		src := OllamaAwareSource{Endpoint: endpoint, Client: client.Client, Fallback: stubSource{}}
		if _, err := src.Capabilities(context.Background(), "vl"); err != nil {
			t.Fatalf("%s: the OpenAI compatible account's source failed: %v", endpoint, err)
		}
	}
	if d := client.dials(); len(d) != 0 {
		t.Fatalf("connections attempted: %v", d)
	}
}

// Fix2 item 1: a native Ollama account is a host the user named as Ollama,
// and chat requests already go there: its /api/show (image capability) may go
// there too, a "public" address included, through the account's own client,
// still without following a redirect.
func TestNativeOllamaReadsShowAtItsOwnHost(t *testing.T) {
	resetOllamaImageInputCache()
	t.Cleanup(resetOllamaImageInputCache)
	var shows atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/show" {
			shows.Add(1)
		}
		_, _ = w.Write([]byte(`{"capabilities":["completion","vision"]}`))
	}))
	t.Cleanup(srv.Close)
	client := newFakeDialClient(srv.Listener.Addr().String())
	const base = "http://203.0.113.7:11434" // a public address (documentation range); the fake dialer never opens a socket
	if v, err := OllamaImageInput(context.Background(), client.Client, base, "vl"); err != nil || !v {
		t.Fatalf("OllamaImageInput = %v %v", v, err)
	}
	if v, err := CachedOllamaImageInput(context.Background(), client.Client, base, "vl"); err != nil || !v {
		t.Fatalf("CachedOllamaImageInput = %v %v", v, err)
	}
	caps, err := OllamaSource{BaseURL: base, Client: client.Client}.Capabilities(context.Background(), "vl")
	if err != nil || caps.ImageInput != modelcaps.Yes {
		t.Fatalf("OllamaSource = %+v %v", caps, err)
	}
	if shows.Load() < 2 {
		t.Fatalf("/api/show reached the host %d times", shows.Load())
	}
	for _, d := range client.dials() {
		if d != "203.0.113.7:11434" {
			t.Fatalf("connected to %s, not the account's host", d)
		}
	}
	// The detected path's cache does not answer for it, nor the reverse.
	resetOllamaImageInputCache()
	if _, err := requestOllamaVision(context.Background(), client.Client, base, "vl", true); err == nil {
		t.Fatal("the detected path read a public host")
	}
}

// Fix2 item 1: the native path still follows no redirect, and the account's
// credential reaches only the host it is for.
func TestNativeOllamaShowFollowsNoRedirect(t *testing.T) {
	resetOllamaImageInputCache()
	t.Cleanup(resetOllamaImageInputCache)
	var reached atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		_, _ = w.Write([]byte(`{"capabilities":["vision"]}`))
	}))
	t.Cleanup(other.Close)
	var auth atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			auth.Add(1)
		}
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	client := newFakeDialClient(srv.Listener.Addr().String())
	if _, err := OllamaImageInput(context.Background(), client.Client, "http://user:secret@ollama.example.test:11434", "vl"); err == nil {
		t.Fatal("a redirected /api/show was read")
	}
	if reached.Load() != 0 || auth.Load() != 0 {
		t.Fatalf("redirect target asked %d times, credential sent %d times", reached.Load(), auth.Load())
	}
}

// Fix 4: on a detected Ollama server the embedded OpenAI table answers
// neither the context window nor image input: a local model named "gpt-4o"
// is not GPT-4o. /api/show failing, or stating no capabilities at all (an
// older Ollama), leaves image input unknown; the window is unknown either
// way (Ollama states no loaded window).
func TestOllamaAwareSourceSettlesAgainstTheTable(t *testing.T) {
	resetOllamaImageInputCache()
	t.Cleanup(resetOllamaImageInputCache)
	if lookup := modelcaps.Lookup(modelcaps.Query{Adapter: modelcaps.OpenAIChat, Model: "gpt-4o"}); lookup.ImageInput != modelcaps.Yes || lookup.ContextWindow == 0 {
		t.Fatalf("the table no longer knows gpt-4o (%+v): the test needs another name", lookup)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/api/version":
			_, _ = w.Write([]byte(`{"version":"0.13.0"}`))
		case r.URL.Path == "/api/show" && strings.Contains(string(body), `"old-vl"`):
			_, _ = w.Write([]byte(`{"model_info":{"general.architecture":"llama"}}`))
		case r.URL.Path == "/api/show" && strings.Contains(string(body), `"txt"`):
			_, _ = w.Write([]byte(`{"capabilities":["completion"]}`))
		case r.URL.Path == "/api/show":
			http.Error(w, "boom", http.StatusInternalServerError)
		case r.URL.Path == "/v1/models":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"gpt-4o","object":"model"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	list := ChatModelList{BaseURL: srv.URL + "/v1", AccountID: "settle", Client: srv.Client()}
	src := OllamaAwareSource{Endpoint: list.BaseURL, Client: srv.Client(), Fallback: ChatModelsSource{List: list}}
	resolve := func(model string) modelcaps.Caps {
		return modelcaps.Resolver{Source: src}.Resolve(context.Background(), modelcaps.Query{Adapter: modelcaps.OpenAIChat, Model: model}, modelcaps.FieldContextWindow|modelcaps.FieldImageInput)
	}
	for _, model := range []string{"gpt-4o", "old-vl"} {
		if got := resolve(model); got.ImageInput != modelcaps.Unknown || got.ContextWindow != 0 {
			t.Fatalf("%s: %+v, want both unknown", model, got)
		}
	}
	if got := resolve("txt"); got.ImageInput != modelcaps.No || got.ContextWindow != 0 {
		t.Fatalf("txt: %+v", got)
	}
	// Missing capabilities is unknown, not "no", on its own too.
	if _, err := OllamaImageInput(context.Background(), srv.Client(), srv.URL, "old-vl"); err == nil {
		t.Fatal("an answer without capabilities was read as no")
	}

	// A local endpoint that is not Ollama still gets the table's answer.
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(plain.Close)
	plainList := ChatModelList{BaseURL: plain.URL + "/v1", AccountID: "plain", Client: plain.Client()}
	plainSrc := OllamaAwareSource{Endpoint: plainList.BaseURL, Client: plain.Client(), Fallback: ChatModelsSource{List: plainList}}
	got := modelcaps.Resolver{Source: plainSrc}.Resolve(context.Background(), modelcaps.Query{Adapter: modelcaps.OpenAIChat, Model: "gpt-4o"}, modelcaps.FieldContextWindow|modelcaps.FieldImageInput)
	if got.ImageInput != modelcaps.Yes || got.ContextWindow == 0 {
		t.Fatalf("not Ollama: %+v, want the table's", got)
	}
}

// Fix 5: a positive detection is believed for ollamaFoundTTL, not for the
// process's lifetime.
func TestDetectOllamaPositiveExpires(t *testing.T) {
	var version atomic.Value
	version.Store("0.13.0")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v := version.Load().(string); r.URL.Path == "/api/version" && v != "" {
			_, _ = w.Write([]byte(`{"version":"` + v + `"}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	now := time.Now()
	ollamaProbeNow = func() time.Time { return now }
	t.Cleanup(func() { ollamaProbeNow = time.Now })
	if _, ok := DetectOllama(context.Background(), srv.Client(), srv.URL+"/v1"); !ok {
		t.Fatal("not detected")
	}
	version.Store("") // another server takes the port
	now = now.Add(ollamaFoundTTL - time.Second)
	if _, ok := DetectOllama(context.Background(), srv.Client(), srv.URL+"/v1"); !ok {
		t.Fatal("a fresh answer was not reused")
	}
	now = now.Add(2 * time.Second)
	if _, ok := DetectOllama(context.Background(), srv.Client(), srv.URL+"/v1"); ok {
		t.Fatal("a positive answer outlived ollamaFoundTTL")
	}
}

// Fix 5: the detection cache holds at most ollamaProbeCacheSize roots.
func TestDetectOllamaCacheIsBounded(t *testing.T) {
	for i := range ollamaProbeCacheSize + 20 {
		// Port 1 refuses at once: each root is a quick "not Ollama".
		DetectOllama(context.Background(), nil, fmt.Sprintf("http://127.0.0.1:1/p%d/v1", i))
	}
	if n := ollamaProbeCache.Len(); n > ollamaProbeCacheSize {
		t.Fatalf("%d entries, bound %d", n, ollamaProbeCacheSize)
	}
}
