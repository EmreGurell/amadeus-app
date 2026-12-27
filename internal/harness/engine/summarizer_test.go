package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/router"
	"amadeus/internal/taskmodels"
)

// countingServer is an OpenAI compatible (or, with ollama, an Ollama) server
// that reports an honest input count (bytes/4) and keeps every request body.
type countingServer struct {
	mu     sync.Mutex
	bodies []string
}

func newCountingServer(t *testing.T, models string, ollama bool) (*httptest.Server, *countingServer) {
	t.Helper()
	rec := &countingServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") || r.URL.Path == "/api/show" {
			if models == "" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, models)
			return
		}
		if r.URL.Path == "/api/version" {
			// A local endpoint is asked whether it is Ollama (K5); it is not.
			http.NotFound(w, r)
			return
		}
		data, _ := io.ReadAll(r.Body)
		rec.mu.Lock()
		rec.bodies = append(rec.bodies, string(data))
		rec.mu.Unlock()
		if ollama {
			fmt.Fprintf(w, `{"message":{"role":"assistant","content":"YAN ÖZET"},"done":false}`+"\n"+
				`{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":%d,"eval_count":5}`+"\n", len(data)/4)
			return
		}
		fmt.Fprintf(w, `data: {"choices":[{"delta":{"content":"YAN ÖZET ya da yanıt"},"finish_reason":"stop"}],"usage":{"prompt_tokens":%d,"completion_tokens":9}}`+"\n\ndata: [DONE]\n\n", len(data)/4)
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

func (s *countingServer) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.bodies...)
}

func (s *countingServer) summaries() int {
	n := 0
	for _, b := range s.all() {
		if isSummary(b) {
			n++
		}
	}
	return n
}

const sideModels = `{"data":[{"id":"s","context_length":200000}]}`

// summarizerDeps: a main account (window 9 000, so the compaction
// conversation compacts) and side accounts, with a task model store.
func summarizerDeps(t *testing.T, mainURL string, extra ...accounts.Account) (*Deps, *taskmodels.Store) {
	t.Helper()
	list := append([]accounts.Account{chatAccount("main", mainURL)}, extra...)
	d := testDeps(t, list, []agents.Agent{nativeAgent("hera", "openai-compat")})
	store := taskmodels.NewStore(filepath.Join(t.TempDir(), taskmodels.FileName))
	d.TaskModels = store
	return d, store
}

// compactBoth runs an automatic and a manual compaction on one Build.
func compactBoth(t *testing.T, d *Deps, effort string) []router.StreamEvent {
	t.Helper()
	b, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir(), Effort: effort, SkipInstructionFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	var events []router.StreamEvent
	if _, err := b.Loop.Run(context.Background(), harness.RunRequest{SessionID: "s1", AgentID: "hera", AccountID: b.Account.ID, Prompt: "devam", Messages: compactConversation()},
		func(ev router.StreamEvent) { events = append(events, ev) }); err != nil {
		t.Fatal(err)
	}
	if res, err := b.Loop.Compact(context.Background(), harness.CompactRequest{SessionID: "s1", AgentID: "hera", AccountID: b.Account.ID, Messages: compactConversation()},
		func(ev router.StreamEvent) { events = append(events, ev) }); err != nil || !res.Compacted {
		t.Fatalf("Compact = %+v, %v", res, err)
	}
	return events
}

// With a compaction model set, both compactions' summary requests go to it,
// with its model and without the session's effort; the session's turns stay
// on the session's account, with the effort.
func TestCompactionModelServesTheSummaries(t *testing.T) {
	mainSrv, mainRec := newCountingServer(t, effortModels, false)
	sideSrv, sideRec := newCountingServer(t, sideModels, false)
	d, store := summarizerDeps(t, mainSrv.URL, chatAccount("side", sideSrv.URL))
	if err := store.SetCompaction(taskmodels.Compaction{AccountID: "side", Model: "s"}); err != nil {
		t.Fatal(err)
	}
	events := compactBoth(t, d, "high")
	if n := mainRec.summaries(); n != 0 {
		t.Fatalf("session account got %d summary requests", n)
	}
	turns := 0
	for _, body := range mainRec.all() {
		turns++
		if !strings.Contains(body, `"reasoning_effort":"high"`) {
			t.Errorf("turn request without the effort: %.120s", body)
		}
	}
	sides := sideRec.all()
	if len(sides) < 2 || turns == 0 {
		t.Fatalf("%d summarizer and %d session requests", len(sides), turns)
	}
	for _, body := range sides {
		if !isSummary(body) || strings.Contains(body, "reasoning") || !strings.Contains(body, `"model":"s"`) {
			t.Fatalf("summarizer request: %.300s", body)
		}
	}
	models := 0
	for _, ev := range events {
		if ev.Type == "compact" && ev.CompactModel == "s" {
			models++
		}
	}
	if models != 2 {
		t.Fatalf("compact events naming the summarizer: %d", models)
	}
}

// Nothing set (no store, an empty store, a store with another key only):
// the session's model summarizes and its requests are the same bytes.
func TestCompactionModelUnsetChangesNothing(t *testing.T) {
	// One workdir for every run: its path is part of the system prompt.
	wd := t.TempDir()
	run := func(configure func(*Deps, *taskmodels.Store)) []string {
		srv, rec := newCountingServer(t, effortModels, false)
		d, store := summarizerDeps(t, srv.URL)
		configure(d, store)
		b, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: wd, SkipInstructionFiles: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Loop.Run(context.Background(), harness.RunRequest{SessionID: "s1", AgentID: "hera", Prompt: "devam", Messages: compactConversation()}, nil); err != nil {
			t.Fatal(err)
		}
		if rec.summaries() == 0 {
			t.Fatal("no summary request")
		}
		return rec.all()
	}
	want := run(func(d *Deps, _ *taskmodels.Store) { d.TaskModels = nil })
	for name, configure := range map[string]func(*Deps, *taskmodels.Store){
		"empty store": func(*Deps, *taskmodels.Store) {},
		"other key only": func(_ *Deps, s *taskmodels.Store) {
			if err := os.WriteFile(s.Path(), []byte(`{"title":{"account_id":"x","model":"y"}}`), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		if got := run(configure); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("%s: requests differ from no setting at all", name)
		}
	}
}

// A setting no turn can use never fails the turn: the session's model
// summarizes, and the summarizer's server is never asked.
func TestCompactionModelUnusableFallsBack(t *testing.T) {
	for _, tc := range []struct {
		name    string
		setting string // raw file content; "" uses SetCompaction below
		set     taskmodels.Compaction
		mutate  func(*Deps)
	}{
		{name: "broken file", setting: "{bozuk"},
		{name: "invalid window", setting: `{"compaction":{"account_id":"side","model":"s","context_window":5}}`},
		{name: "account deleted", set: taskmodels.Compaction{AccountID: "side", Model: "s"}, mutate: func(d *Deps) {
			if err := d.Accounts.Remove("side"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "account disabled", set: taskmodels.Compaction{AccountID: "side", Model: "s"}, mutate: func(d *Deps) {
			a, _ := d.Accounts.Resolve("side")
			a.Active = false
			if err := d.Accounts.Update("side", a); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "claude subscription", set: taskmodels.Compaction{AccountID: "claude-sub", Model: "claude-haiku-4-5"}},
		{name: "same account and model", set: taskmodels.Compaction{AccountID: "main", Model: "m"}},
		{name: "window unknown", set: taskmodels.Compaction{AccountID: "side", Model: "unlisted"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mainSrv, mainRec := newCountingServer(t, effortModels, false)
			sideSrv, sideRec := newCountingServer(t, sideModels, false)
			olSrv, olRec := newCountingServer(t, `{"model_info":{"qwen3.context_length":40960}}`, true)
			ol := ollamaAccount("ol")
			ol.BaseURL = olSrv.URL
			d, store := summarizerDeps(t, mainSrv.URL, chatAccount("side", sideSrv.URL), ol,
				accounts.Account{ID: "claude-sub", Brand: "claude", Command: "claude", Active: true})
			if tc.setting != "" {
				if err := os.WriteFile(store.Path(), []byte(tc.setting), 0o600); err != nil {
					t.Fatal(err)
				}
			} else if err := store.SetCompaction(tc.set); err != nil {
				t.Fatal(err)
			}
			if tc.mutate != nil {
				tc.mutate(d)
			}
			compactBoth(t, d, "")
			if mainRec.summaries() < 2 {
				t.Fatalf("session model wrote %d summaries", mainRec.summaries())
			}
			if n, m := len(sideRec.all()), len(olRec.all()); n+m != 0 {
				t.Fatalf("summarizer servers asked %d + %d times", n, m)
			}
		})
	}
}

// An Ollama summarizer with a stated window gets it as num_ctx, the only
// request that carries one.
func TestOllamaSummarizerCarriesTheStatedWindow(t *testing.T) {
	mainSrv, mainRec := newCountingServer(t, effortModels, false)
	olSrv, olRec := newCountingServer(t, "", true)
	ol := ollamaAccount("ol")
	ol.BaseURL = olSrv.URL
	d, store := summarizerDeps(t, mainSrv.URL, ol)
	if err := store.SetCompaction(taskmodels.Compaction{AccountID: "ol", Model: "qwen3:8b", ContextWindow: 32_768}); err != nil {
		t.Fatal(err)
	}
	compactBoth(t, d, "")
	if mainRec.summaries() != 0 || len(olRec.all()) < 2 {
		t.Fatalf("session summaries %d, ollama requests %d", mainRec.summaries(), len(olRec.all()))
	}
	for _, body := range olRec.all() {
		var req struct {
			Model   string `json:"model"`
			Options struct {
				NumCtx int `json:"num_ctx"`
			} `json:"options"`
		}
		if err := json.Unmarshal([]byte(body), &req); err != nil || req.Model != "qwen3:8b" || req.Options.NumCtx != 32_768 {
			t.Fatalf("ollama request %+v (%v)", req, err)
		}
	}
	for _, body := range mainRec.all() {
		if strings.Contains(body, "num_ctx") {
			t.Fatal("session request carries num_ctx")
		}
	}
}

// An Ollama compaction model without a stated window (K1): its window is
// the num_ctx its requests carry, min(the model's length, 32768), so it
// writes the summaries with that value; before K1 its window was unknown and
// the session's model summarized.
func TestOllamaSummarizerWithoutAStatedWindow(t *testing.T) {
	mainSrv, mainRec := newCountingServer(t, effortModels, false)
	olSrv, olRec := newCountingServer(t, `{"model_info":{"qwen3.context_length":40960}}`, true)
	ol := ollamaAccount("ol")
	ol.BaseURL = olSrv.URL
	d, store := summarizerDeps(t, mainSrv.URL, ol)
	if err := store.SetCompaction(taskmodels.Compaction{AccountID: "ol", Model: "qwen3:8b"}); err != nil {
		t.Fatal(err)
	}
	compactBoth(t, d, "")
	if mainRec.summaries() != 0 || len(olRec.all()) < 2 {
		t.Fatalf("session summaries %d, ollama requests %d", mainRec.summaries(), len(olRec.all()))
	}
	for _, body := range olRec.all() {
		if !strings.Contains(body, `"num_ctx":32768`) {
			t.Fatalf("ollama request %s", body)
		}
	}
}

func TestTaskModelAccountProblem(t *testing.T) {
	for _, tc := range []struct {
		account accounts.Account
		ok      bool
	}{
		{accounts.Account{ID: "k", Brand: "openrouter", Auth: accounts.AuthAPIKey, SecretRef: "k", Active: true}, true},
		{accounts.Account{ID: "l", Brand: "lmstudio", Local: true, Active: true}, true},
		{ollamaAccount("o"), true},
		{accounts.Account{ID: "c", Brand: "codex", Command: "codex", Active: true}, true},
		{accounts.Account{ID: "cl", Brand: "claude", Command: "claude", Active: true}, false},
		{accounts.Account{ID: "ak", Brand: "claude", Auth: accounts.AuthAPIKey, SecretRef: "k", Active: true}, true},
		{accounts.Account{ID: "off", Brand: "openrouter", Auth: accounts.AuthAPIKey, SecretRef: "k"}, false},
		{accounts.Account{ID: "x", Brand: "bilinmeyen", Command: "x", Active: true}, false},
	} {
		if got := TaskModelAccountProblem(tc.account) == ""; got != tc.ok {
			t.Errorf("%s: usable = %v, want %v", tc.account.ID, got, tc.ok)
		}
	}
}

func TestTaskModelLeavesMachine(t *testing.T) {
	for _, tc := range []struct {
		account accounts.Account
		leaves  bool
	}{
		{ollamaAccount("o"), false},
		{accounts.Account{ID: "o2", Brand: "ollama", Local: true, BaseURL: "http://127.0.0.1:11434"}, false},
		{accounts.Account{ID: "o3", Brand: "ollama", Local: true, BaseURL: "http://192.168.1.20:11434"}, true},
		{accounts.Account{ID: "l", Brand: "lmstudio", Local: true}, false},
		{accounts.Account{ID: "k", Brand: "openrouter", Auth: accounts.AuthAPIKey}, true},
		{accounts.Account{ID: "c", Brand: "codex"}, true},
	} {
		if got := TaskModelLeavesMachine(tc.account); got != tc.leaves {
			t.Errorf("%s: leaves = %v, want %v", tc.account.ID, got, tc.leaves)
		}
	}
}
