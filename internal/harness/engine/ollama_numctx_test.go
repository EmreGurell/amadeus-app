package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/router"
	"amadeus/internal/taskmodels"
)

// numCtxServer is a fake Ollama: /api/show states contextLength (404 when
// 0), /api/chat records each body's options.num_ctx and answers in one line.
type numCtxServer struct {
	mu      sync.Mutex
	numCtxs []int
	// length is what /api/show states (setLength changes it).
	length atomic.Int64
}

func (s *numCtxServer) setLength(n int) { s.length.Store(int64(n)) }

// numCtxServers numbers the fake servers: see newNumCtxServer.
var numCtxServers atomic.Int64

func newNumCtxServer(t *testing.T, contextLength int) (*httptest.Server, *numCtxServer) {
	t.Helper()
	rec := &numCtxServer{}
	rec.setLength(contextLength)
	// The provider keeps a model's length and a session's num_ctx for the
	// whole process, by base URL. The system may give a new server the port of
	// one that was closed (a busy machine does), and it would then be handed
	// that server's numbers. A path of its own makes every server's URL unique.
	prefix := fmt.Sprintf("/fake-%d", numCtxServers.Add(1))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		switch strings.TrimPrefix(r.URL.Path, prefix) {
		case "/api/show":
			contextLength := rec.length.Load()
			if contextLength == 0 {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"capabilities":["completion","tools"],"model_info":{"general.architecture":"qwen3","qwen3.context_length":%d}}`, contextLength)
		case "/api/chat":
			var req struct {
				Options struct {
					NumCtx int `json:"num_ctx"`
				} `json:"options"`
			}
			_ = json.Unmarshal(data, &req)
			rec.mu.Lock()
			rec.numCtxs = append(rec.numCtxs, req.Options.NumCtx)
			rec.mu.Unlock()
			fmt.Fprintf(w, `{"message":{"role":"assistant","content":"YAN ÖZET ya da yanıt"},"done":false}`+"\n"+
				`{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":%d,"eval_count":5}`+"\n", len(data)/4)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	srv.URL += prefix
	return srv, rec
}

func (s *numCtxServer) all() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.numCtxs...)
}

func ollamaAt(id, url string) accounts.Account {
	a := ollamaAccount(id)
	a.BaseURL = url
	return a
}

// runAndCompact runs one turn and a manual compaction on one Build of an
// Ollama session, returning the done event's window and whether the turn
// compacted by itself.
func runAndCompact(t *testing.T, d *Deps) (window int, compacted bool) {
	t.Helper()
	return runAndCompactIn(t, d, "s1")
}

// runAndCompactIn is runAndCompact in session.
func runAndCompactIn(t *testing.T, d *Deps, session string) (window int, compacted bool) {
	t.Helper()
	b, err := d.Build(Request{SessionID: session, AgentID: "hera", WorkDir: t.TempDir(), SkipInstructionFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Loop.Run(context.Background(), harness.RunRequest{SessionID: session, AgentID: "hera", AccountID: b.Account.ID, Prompt: "devam", Messages: compactConversation()},
		func(ev router.StreamEvent) {
			compacted = compacted || ev.Type == "compact"
			if ev.Type == "done" {
				window = ev.ContextWindow
			}
		}); err != nil {
		t.Fatal(err)
	}
	if res, err := b.Loop.Compact(context.Background(), harness.CompactRequest{SessionID: session, AgentID: "hera", AccountID: b.Account.ID, Messages: compactConversation()},
		func(router.StreamEvent) {}); err != nil || !res.Compacted {
		t.Fatalf("Compact = %+v, %v", res, err)
	}
	return window, compacted
}

// K1 acceptance 1 and 2: a native Ollama session's every request - turns and
// the compaction summary - carries one num_ctx (setting > min(the model's
// length, 32768) > 16384), and compaction is measured against that value, not
// against the model's longest context.
func TestOllamaSessionCarriesOneNumCtx(t *testing.T) {
	for _, tc := range []struct {
		name          string
		contextLength int
		setting       int
		want          int
		window        int
		compacts      bool
	}{
		{"large model, capped", 40_960, 0, 32_768, 32_768, false},
		{"small model", 8_192, 0, 8_192, 8_192, true},
		// 16384 is sent but is a guess: no window, so no compaction of our
		// own - the server's answer (a missing model, say) reaches the user.
		{"show fails", 0, 0, 16_384, 0, false},
		{"show fails, gateway setting", 0, 6_144, 6_144, 6_144, true},
		{"gateway setting", 40_960, 6_144, 6_144, 6_144, true},
		{"gateway setting over the model", 40_960, 65_536, 40_960, 40_960, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, rec := newNumCtxServer(t, tc.contextLength)
			d := testDeps(t, []accounts.Account{ollamaAt("ol", srv.URL)}, []agents.Agent{nativeAgent("hera", "ollama")})
			d.OllamaNumCtx = tc.setting
			window, compacted := runAndCompact(t, d)
			got := rec.all()
			if len(got) < 2 {
				t.Fatalf("%d requests", len(got))
			}
			for _, n := range got {
				if n != tc.want {
					t.Fatalf("num_ctx %v, want %d on every request", got, tc.want)
				}
			}
			if window != tc.window || compacted != tc.compacts {
				t.Fatalf("window %d, compacted %v; want %d, %v", window, compacted, tc.window, tc.compacts)
			}
		})
	}
}

// The compaction model's stated window is its num_ctx, and a session on the
// same model of the same server sends it too: the summaries do not reload
// the model.
func TestOllamaSummarizerAndSessionShareTheStatedWindow(t *testing.T) {
	srv, rec := newNumCtxServer(t, 40_960)
	d := testDeps(t, []accounts.Account{ollamaAt("ol", srv.URL), ollamaAt("ol2", srv.URL)}, []agents.Agent{nativeAgent("hera", "ollama")})
	d.OllamaNumCtx = 16_384
	store := taskmodels.NewStore(t.TempDir() + "/" + taskmodels.FileName)
	d.TaskModels = store
	if err := store.SetCompaction(taskmodels.Compaction{AccountID: "ol2", Model: "qwen3:8b", ContextWindow: 24_576}); err != nil {
		t.Fatal(err)
	}
	window, _ := runAndCompact(t, d)
	for _, n := range rec.all() {
		if n != 24_576 {
			t.Fatalf("num_ctx %v, want 24576 on every request", rec.all())
		}
	}
	if window != 24_576 {
		t.Fatalf("window %d", window)
	}
	if n, from := d.TaskModelWindow(context.Background(), ollamaAt("ol2", srv.URL), "qwen3:8b", 24_576); n != 24_576 || from != WindowFromSetting {
		t.Fatalf("TaskModelWindow = %d %q", n, from)
	}
}

// sentSince is what the server received after the first n requests.
func sentSince(rec *numCtxServer, n int) []int { return rec.all()[n:] }

// Fix 3a: one session keeps the num_ctx and window it started with across
// Builds (turns), its compaction summaries included, though /api/show
// recovers in between; a new session decides again.
func TestOllamaSessionKeepsItsNumCtxAcrossTurns(t *testing.T) {
	srv, rec := newNumCtxServer(t, 0)
	d := testDeps(t, []accounts.Account{ollamaAt("ol", srv.URL), ollamaAt("ol2", srv.URL)}, []agents.Agent{nativeAgent("hera", "ollama")})
	store := taskmodels.NewStore(t.TempDir() + "/" + taskmodels.FileName)
	d.TaskModels = store
	// The summaries come from another account on the same server and model.
	if err := store.SetCompaction(taskmodels.Compaction{AccountID: "ol2", Model: "qwen3:8b"}); err != nil {
		t.Fatal(err)
	}
	every := func(got []int, want int) {
		t.Helper()
		if len(got) < 2 {
			t.Fatalf("%d requests", len(got))
		}
		for _, n := range got {
			if n != want {
				t.Fatalf("num_ctx %v, want %d on every request", got, want)
			}
		}
	}
	window, _ := runAndCompactIn(t, d, "keep")
	every(rec.all(), 16_384)
	if window != 0 {
		t.Fatalf("first turn window %d, want unknown", window)
	}
	rec.setLength(40_960)
	before := len(rec.all())
	window, _ = runAndCompactIn(t, d, "keep")
	every(sentSince(rec, before), 16_384)
	if window != 0 {
		t.Fatalf("second turn window %d, want unknown still", window)
	}
	s, ok := d.compactionSummarizer(ollamaAt("ol", srv.URL), "qwen3:8b", "keep")
	if !ok || s.ContextWindow() != 0 {
		t.Fatalf("summarizer window %v %d, want the session's (unknown)", ok, s.ContextWindow())
	}
	before = len(rec.all())
	window, _ = runAndCompactIn(t, d, "fresh")
	every(sentSince(rec, before), 32_768)
	if window != 32_768 {
		t.Fatalf("new session window %d", window)
	}
}

// Fix 3b: the gateway's setting or the compaction model's stated window
// changed while a session runs reaches new sessions only.
func TestOllamaSettingChangeReachesNewSessions(t *testing.T) {
	srv, rec := newNumCtxServer(t, 40_960)
	d := testDeps(t, []accounts.Account{ollamaAt("ol", srv.URL), ollamaAt("ol2", srv.URL)}, []agents.Agent{nativeAgent("hera", "ollama")})
	d.OllamaNumCtx = 20_000
	window, _ := runAndCompactIn(t, d, "running")
	if window != 20_000 {
		t.Fatalf("window %d", window)
	}
	d.OllamaNumCtx = 24_576
	store := taskmodels.NewStore(t.TempDir() + "/" + taskmodels.FileName)
	d.TaskModels = store
	if err := store.SetCompaction(taskmodels.Compaction{AccountID: "ol2", Model: "qwen3:8b", ContextWindow: 28_672}); err != nil {
		t.Fatal(err)
	}
	before := len(rec.all())
	window, _ = runAndCompactIn(t, d, "running")
	for _, n := range sentSince(rec, before) {
		if n != 20_000 {
			t.Fatalf("running session num_ctx %v, want 20000", sentSince(rec, before))
		}
	}
	if window != 20_000 {
		t.Fatalf("running session window %d", window)
	}
	before = len(rec.all())
	window, _ = runAndCompactIn(t, d, "new")
	for _, n := range sentSince(rec, before) {
		if n != 28_672 {
			t.Fatalf("new session num_ctx %v, want the stated 28672", sentSince(rec, before))
		}
	}
	if window != 28_672 {
		t.Fatalf("new session window %d", window)
	}
}

// An Ollama compaction model without a stated window now has a known one:
// the num_ctx its requests carry.
func TestOllamaTaskModelWindow(t *testing.T) {
	srv, _ := newNumCtxServer(t, 40_960)
	a := ollamaAt("ol", srv.URL)
	d := &Deps{}
	if n, from := d.TaskModelWindow(context.Background(), a, "qwen3:8b", 0); n != 32_768 || from != WindowFromModel {
		t.Fatalf("automatic: %d %q", n, from)
	}
	if n, from := d.TaskModelWindow(context.Background(), a, "qwen3:8b", 65_536); n != 40_960 || from != WindowFromSetting {
		t.Fatalf("stated over the model: %d %q", n, from)
	}
	d.OllamaNumCtx = 16_384
	if n, from := d.TaskModelWindow(context.Background(), a, "qwen3:8b", 0); n != 16_384 || from != WindowFromSetting {
		t.Fatalf("gateway setting: %d %q", n, from)
	}
	// /api/show unreadable and nothing stated: unknown, as before K1 (the
	// session's model summarizes).
	broken, _ := newNumCtxServer(t, 0)
	if n, from := (&Deps{}).TaskModelWindow(context.Background(), ollamaAt("b", broken.URL), "qwen3:8b", 0); n != 0 || from != "" {
		t.Fatalf("unreadable: %d %q", n, from)
	}
}
