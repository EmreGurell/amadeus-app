package ollama

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"amadeus/internal/harness"
)

// fakeOllama answers /api/show with show (404 when empty) and /api/chat with
// a one-line answer, recording every chat body and counting show requests.
type fakeOllama struct {
	mu    sync.Mutex
	show  string
	shows int
	chats []string
}

func newFakeOllama(t *testing.T, show string) (*httptest.Server, *fakeOllama) {
	t.Helper()
	f := &fakeOllama{show: show}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/api/show":
			f.shows++
			if f.show == "" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(f.show))
		case "/api/chat":
			f.chats = append(f.chats, string(data))
			_, _ = w.Write([]byte(`{"message":{"role":"assistant","content":"tamam"},"done":true,"done_reason":"stop"}` + "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, f
}

func (f *fakeOllama) numCtxs(t *testing.T) []int {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []int
	for _, body := range f.chats {
		var req struct {
			Options *struct {
				NumCtx int `json:"num_ctx"`
			} `json:"options"`
		}
		if err := json.Unmarshal([]byte(body), &req); err != nil {
			t.Fatal(err)
		}
		if req.Options == nil {
			out = append(out, 0)
			continue
		}
		out = append(out, req.Options.NumCtx)
	}
	return out
}

const show40k = `{"capabilities":["completion","tools"],"model_info":{"general.architecture":"qwen3","qwen3.context_length":40960}}`

// K1: every request carries options.num_ctx, decided by setting > min(the
// model's context_length, 32768) > 16384, the same on every turn; the model's
// length is asked once.
func TestNumCtxOnEveryRequest(t *testing.T) {
	for _, tc := range []struct {
		name    string
		show    string
		opts    []Option
		want    int
		wantWin int
	}{
		{"automatic, capped", show40k, nil, 32_768, 32_768},
		{"automatic, small model", `{"model_info":{"general.architecture":"llama","llama.context_length":8000}}`, nil, 8_000, 8_000},
		{"automatic, no architecture name", `{"model_info":{"x.context_length":20000}}`, nil, 20_000, 20_000},
		// The fallback is sent, but it is a guess: the window stays unknown.
		{"show fails", "", nil, FallbackNumCtx, 0},
		{"show without model_info", `{"capabilities":["completion"]}`, nil, FallbackNumCtx, 0},
		{"setting", show40k, []Option{WithNumCtx(16_384)}, 16_384, 16_384},
		{"setting above the model is cut", show40k, []Option{WithNumCtx(65_536)}, 40_960, 40_960},
		{"setting, show fails", "", []Option{WithNumCtx(65_536)}, 65_536, 65_536},
		{"model setting over the global one", show40k, []Option{WithNumCtx(16_384), WithModelNumCtx("qwen3:8b", 24_576)}, 24_576, 24_576},
		{"another model's setting", show40k, []Option{WithModelNumCtx("baska:1b", 24_576)}, 32_768, 32_768},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, f := newFakeOllama(t, tc.show)
			p := New(append([]Option{WithBaseURL(srv.URL), WithHTTPClient(srv.Client())}, tc.opts...)...)
			for range 2 {
				if _, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "qwen3:8b"}, nil); err != nil {
					t.Fatal(err)
				}
			}
			// A compaction summary request (capped output): the same value.
			if _, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "qwen3:8b", MaxTokens: 1000}, nil); err != nil {
				t.Fatal(err)
			}
			got := f.numCtxs(t)
			if len(got) != 3 || got[0] != tc.want || got[1] != tc.want || got[2] != tc.want {
				t.Fatalf("num_ctx %v, want %d on every request", got, tc.want)
			}
			if w := p.ContextWindow("qwen3:8b"); w != tc.wantWin {
				t.Fatalf("ContextWindow = %d, want %d", w, tc.wantWin)
			}
			f.mu.Lock()
			shows := f.shows
			f.mu.Unlock()
			if got[0] != FallbackNumCtx && tc.want != 65_536 && shows != 1 {
				t.Fatalf("/api/show asked %d times, want once", shows)
			}
		})
	}
}

// A summary request keeps its num_predict next to num_ctx.
func TestNumCtxKeepsNumPredict(t *testing.T) {
	srv, f := newFakeOllama(t, show40k)
	p := New(WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
	if _, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "qwen3:8b", MaxTokens: 1234}, nil); err != nil {
		t.Fatal(err)
	}
	var req struct {
		Options map[string]int `json:"options"`
	}
	f.mu.Lock()
	body := f.chats[0]
	f.mu.Unlock()
	if err := json.Unmarshal([]byte(body), &req); err != nil || req.Options["num_predict"] != 1234 || req.Options["num_ctx"] != 32_768 {
		t.Fatalf("options %v (%v)", req.Options, err)
	}
}

func TestValidNumCtx(t *testing.T) {
	for n, ok := range map[int]bool{0: true, 2048: true, 32_768: true, 1_000_000: true, 2047: false, 1: false, -1: false} {
		if got := ValidNumCtx(n) == nil; got != ok {
			t.Errorf("ValidNumCtx(%d) ok = %v, want %v", n, got, ok)
		}
	}
}

// Fix 3c: the fallback is 16384 (Amadeus's own first turn does not fit
// 8192).
func TestFallbackNumCtx(t *testing.T) {
	if FallbackNumCtx != 16_384 {
		t.Fatalf("FallbackNumCtx = %d, want 16384", FallbackNumCtx)
	}
}

func (f *fakeOllama) setShow(show string) {
	f.mu.Lock()
	f.show = show
	f.mu.Unlock()
}

// turn is one turn of session on a Provider built for it, as the engine
// builds one per turn: the num_ctx it sent and the window it reported.
func turn(t *testing.T, srv *httptest.Server, f *fakeOllama, session string, opts ...Option) (sent, window int) {
	t.Helper()
	p := New(append([]Option{WithBaseURL(srv.URL), WithHTTPClient(srv.Client()), WithSession(session)}, opts...)...)
	if _, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "qwen3:8b"}, nil); err != nil {
		t.Fatal(err)
	}
	got := f.numCtxs(t)
	return got[len(got)-1], p.ContextWindow("qwen3:8b")
}

// Fix 3a: the num_ctx and window a session starts with hold for the whole
// session, a failed /api/show included; a new session decides again.
func TestSessionKeepsItsNumCtx(t *testing.T) {
	srv, f := newFakeOllama(t, "")
	if sent, win := turn(t, srv, f, "s1"); sent != 16_384 || win != 0 {
		t.Fatalf("first turn: num_ctx %d window %d, want 16384 and unknown", sent, win)
	}
	f.setShow(show40k)
	for range 2 {
		if sent, win := turn(t, srv, f, "s1"); sent != 16_384 || win != 0 {
			t.Fatalf("same session after /api/show recovered: num_ctx %d window %d, want 16384 and unknown", sent, win)
		}
	}
	if sent, win := turn(t, srv, f, "s2"); sent != 32_768 || win != 32_768 {
		t.Fatalf("new session: num_ctx %d window %d, want min(40960, 32768)", sent, win)
	}
	// The summarizer of s1 (the same model on the same server) asks the
	// session's value too.
	if n, known := SessionNumCtx(context.Background(), srv.Client(), "s1", srv.URL+"/", "qwen3:8b", 0); n != 16_384 || known {
		t.Fatalf("SessionNumCtx(s1) = %d %v", n, known)
	}
}

// Fix 3b: a setting changed while a session runs reaches new sessions only.
func TestSessionKeepsItsSetting(t *testing.T) {
	srv, f := newFakeOllama(t, show40k)
	if sent, _ := turn(t, srv, f, "a", WithNumCtx(20_000)); sent != 20_000 {
		t.Fatalf("first turn %d", sent)
	}
	if sent, win := turn(t, srv, f, "a", WithNumCtx(24_576), WithModelNumCtx("qwen3:8b", 30_000)); sent != 20_000 || win != 20_000 {
		t.Fatalf("after the setting changed: %d %d, want 20000", sent, win)
	}
	if sent, _ := turn(t, srv, f, "b", WithNumCtx(24_576)); sent != 24_576 {
		t.Fatalf("new session %d, want the new setting", sent)
	}
	// No session (a caller that names none): decided on every request, as
	// before.
	if sent, _ := turn(t, srv, f, "", WithNumCtx(28_000)); sent != 28_000 {
		t.Fatalf("no session %d", sent)
	}
}

// redirecting is a local server that answers /api/show with a 302 and
// /api/chat with a 307 to target, which counts the /api/show requests that
// reach it.
func redirecting(t *testing.T) (first *httptest.Server, shows *atomic.Int32) {
	t.Helper()
	shows = &atomic.Int32{}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/show":
			shows.Add(1)
			_, _ = w.Write([]byte(show40k))
		case "/api/chat":
			_, _ = w.Write([]byte(`{"message":{"role":"assistant","content":"tamam"},"done":true,"done_reason":"stop"}` + "\n"))
		}
	}))
	t.Cleanup(other.Close)
	target := strings.Replace(other.URL, "127.0.0.1", "localhost", 1)
	first = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := http.StatusFound
		if r.URL.Path == "/api/chat" {
			code = http.StatusTemporaryRedirect
		}
		http.Redirect(w, r, target+r.URL.Path, code)
	}))
	t.Cleanup(first.Close)
	return first, shows
}

// Fix 1: /api/show never follows a redirect (it cannot be read: the
// fallback); the chat request's own client is untouched and still does.
func TestShowDoesNotFollowRedirects(t *testing.T) {
	first, shows := redirecting(t)
	for name, client := range map[string]*http.Client{"nil": nil, "server's": first.Client()} {
		if n, known := LoadedNumCtx(context.Background(), client, first.URL, "qwen3:8b", 0); n != FallbackNumCtx || known {
			t.Fatalf("%s client: %d %v, want the fallback", name, n, known)
		}
	}
	p := New(WithBaseURL(first.URL), WithHTTPClient(first.Client()))
	if _, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "qwen3:8b"}, nil); err != nil {
		t.Fatalf("the chat request no longer follows its redirect: %v", err)
	}
	if n := shows.Load(); n != 0 {
		t.Fatalf("/api/show reached the redirect target %d times", n)
	}
}

// Fix 2: no credential in the base URL goes out with /api/show.
func TestShowCarriesNoUserinfo(t *testing.T) {
	var leaked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			leaked.Add(1)
		}
		_, _ = w.Write([]byte(show40k))
	}))
	t.Cleanup(srv.Close)
	base := strings.Replace(srv.URL, "http://", "http://user:secret@", 1)
	if n, known := LoadedNumCtx(context.Background(), nil, base, "qwen3:8b", 0); n != 32_768 || !known {
		t.Fatalf("%d %v", n, known)
	}
	if leaked.Load() != 0 {
		t.Fatal("/api/show carried the URL's credential")
	}
}

// Fix2 item 1: this adapter is only ever the account's own host, which the
// user named as Ollama and the chat requests already go to, so /api/show goes
// there too, a "public" address included, through the account's own client
// (no socket is opened: a fake dialer stands for the network). It follows no
// redirect, and the num_ctx is min(length, 32768).
func TestShowReadsTheAccountsOwnHost(t *testing.T) {
	const show128k = `{"capabilities":["completion","tools"],"model_info":{"general.architecture":"llama","llama.context_length":131072}}`
	srv, f := newFakeOllama(t, show128k)
	var mu sync.Mutex
	var dialed []string
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, addr)
		mu.Unlock()
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}}}
	for _, base := range []string{"http://203.0.113.7:11434", "http://[::ffff:8.8.8.8]:11434"} {
		if n, known := LoadedNumCtx(context.Background(), client, base, "llama3:8b", 0); n != AutoNumCtxCap || !known {
			t.Fatalf("%s: %d %v, want %d known", base, n, known, AutoNumCtxCap)
		}
	}
	f.mu.Lock()
	shows := f.shows
	f.mu.Unlock()
	if shows != 2 {
		t.Fatalf("/api/show reached the host %d times, want 2", shows)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(dialed) != 2 || dialed[0] != "203.0.113.7:11434" {
		t.Fatalf("connections %v", dialed)
	}
}

// Fix 5: the length cache and the session store are bounded.
func TestNumCtxCachesAreBounded(t *testing.T) {
	srv, _ := newFakeOllama(t, show40k)
	for i := range lengthCacheSize + 10 {
		model := fmt.Sprintf("m%d", i)
		LoadedNumCtx(context.Background(), srv.Client(), srv.URL, model, 0)
		SessionNumCtx(context.Background(), srv.Client(), fmt.Sprintf("s%d", i), srv.URL, model, 0)
	}
	if n := lengthCache.Len(); n > lengthCacheSize {
		t.Fatalf("length cache %d over %d", n, lengthCacheSize)
	}
	for i := range sessionPinSize + 10 {
		SessionNumCtx(context.Background(), srv.Client(), fmt.Sprintf("p%d", i), srv.URL, "m0", 0)
	}
	if n := sessionPins.Len(); n > sessionPinSize {
		t.Fatalf("session store %d over %d", n, sessionPinSize)
	}
}

// EffectiveNumCtx is what the engine reports as the window: the same value
// the adapter sends.
func TestEffectiveNumCtxMatchesTheRequest(t *testing.T) {
	srv, f := newFakeOllama(t, show40k)
	p := New(WithBaseURL(srv.URL), WithHTTPClient(srv.Client()), WithNumCtx(20_000))
	if _, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "qwen3:8b"}, nil); err != nil {
		t.Fatal(err)
	}
	if got, sent := EffectiveNumCtx(context.Background(), srv.Client(), srv.URL, "qwen3:8b", 20_000), f.numCtxs(t)[0]; got != sent || got != 20_000 {
		t.Fatalf("EffectiveNumCtx %d, sent %d", got, sent)
	}
}
