package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/router"
)

// effortServer answers GET /models with models and every Chat Completions
// request with a short text, keeping each request's body.
type effortServer struct {
	mu     sync.Mutex
	bodies []string
}

func newEffortServer(t *testing.T, models string) (*httptest.Server, *effortServer) {
	t.Helper()
	rec := &effortServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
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
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"ÖZET ya da yanıt"},"finish_reason":"stop"}],"usage":{"prompt_tokens":40,"completion_tokens":9}}`+"\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

func (s *effortServer) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.bodies...)
}

const effortModels = `{"data":[
	{"id":"m","context_length":9000,"effort":{"supported_levels":["low","high"],"default_level":"high"}},
	{"id":"every","reasoning":{"supported_efforts":null,"default_effort":"medium"}},
	{"id":"none","supported_parameters":["tools"]},
	{"id":"plain"}]}`

// isSummary: the compaction's own instruction closes the summary request.
func isSummary(body string) bool { return strings.Contains(body, "Bağlam penceresi doluyor") }

// H3.6d: the chosen effort goes with every request of the turn, and never
// with a compaction's summary request, automatic or manual.
func TestEffortReachesTurnRequestsButNotTheSummary(t *testing.T) {
	srv, rec := newEffortServer(t, effortModels)
	account := chatAccount("eff", srv.URL)
	d := testDeps(t, []accounts.Account{account}, []agents.Agent{nativeAgent("hera", "openai-compat")})
	b, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir(), Effort: "high", SkipInstructionFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	var compacted bool
	if _, err := b.Loop.Run(context.Background(), harness.RunRequest{SessionID: "s1", AgentID: "hera", Prompt: "devam", Messages: compactConversation()},
		func(ev router.StreamEvent) { compacted = compacted || ev.Type == "compact" }); err != nil {
		t.Fatal(err)
	}
	if !compacted {
		t.Fatal("no automatic compaction")
	}
	if _, err := b.Loop.Compact(context.Background(), harness.CompactRequest{SessionID: "s1", AgentID: "hera", Messages: compactConversation()}, nil); err != nil {
		t.Fatal(err)
	}
	summaries, turns := 0, 0
	for _, body := range rec.all() {
		if isSummary(body) {
			summaries++
			if strings.Contains(body, "reasoning") {
				t.Errorf("summary request carries an effort: %.200s", body)
			}
			continue
		}
		turns++
		if !strings.HasSuffix(body, `,"reasoning_effort":"high"}`) {
			t.Errorf("turn request without the effort: ...%s", body[max(0, len(body)-120):])
		}
	}
	if summaries < 2 || turns < 1 {
		t.Fatalf("%d summary and %d turn requests", summaries, turns)
	}
}

// Without an effort no request has a reasoning field (the adapter's golden
// test pins the bytes).
func TestNoEffortSendsNoReasoningField(t *testing.T) {
	srv, rec := newEffortServer(t, effortModels)
	d := testDeps(t, []accounts.Account{chatAccount("eff0", srv.URL)}, []agents.Agent{nativeAgent("hera", "openai-compat")})
	b, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir(), SkipInstructionFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Loop.Run(context.Background(), harness.RunRequest{SessionID: "s1", AgentID: "hera", Prompt: "selam"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, body := range rec.all() {
		if strings.Contains(body, "reasoning") {
			t.Fatalf("request carries a reasoning field: %s", body)
		}
	}
}

// An effort is let through only when its shape is an effort's, the preset has
// a place for it and the model's own list states it; nothing is guessed, and
// a refusal never quotes what the caller sent.
func TestCheckEffort(t *testing.T) {
	srv, rec := newEffortServer(t, effortModels)
	down, _ := newEffortServer(t, "")
	lm := accounts.Account{ID: "lm", Brand: "lmstudio", Local: true, BaseURL: srv.URL + "/v1", Model: "m", Active: true}
	nolist := chatAccount("nolist", down.URL)
	d := testDeps(t, []accounts.Account{chatAccount("eff1", srv.URL), lm, nolist, ollamaAccount("ol")}, []agents.Agent{
		nativeAgent("hera", "openai-compat"), nativeAgent("lm-agent", "lmstudio"), nativeAgent("ol-agent", "ollama"),
	})
	for _, tc := range []struct {
		name, agent, account, model, effort, want string
	}{
		{"none", "hera", "eff1", "", "", ""},
		{"listed", "hera", "eff1", "", "low", ""},
		{"not listed", "hera", "eff1", "", "xhigh", "geçerli düzeyler: low, high"},
		{"every level is not a list", "hera", "eff1", "every", "medium", "bilinmiyor"},
		{"takes none", "hera", "eff1", "none", "low", "bilinmiyor"},
		{"unknown", "hera", "eff1", "plain", "low", "bilinmiyor"},
		{"not on the list", "hera", "eff1", "yok", "low", "bilinmiyor"},
		{"list unreadable", "hera", "nolist", "", "low", "okunamadı"},
		{"odd characters", "hera", "eff1", "", `hi"gh`, "Geçersiz efor"},
		{"too long", "hera", "eff1", "", strings.Repeat("h", 33), "Geçersiz efor"},
		{"preset without a place", "lm-agent", "lm", "", "low", "desteklemiyor"},
		{"another adapter", "ol-agent", "ol", "", "low", "desteklemiyor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := Request{AgentID: tc.agent, AccountID: tc.account, Model: tc.model, Effort: tc.effort}
			err := d.CheckEffort(context.Background(), req)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var ee EffortError
			if !errors.As(err, &ee) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
			if tc.effort != "low" && strings.Contains(err.Error(), tc.effort) {
				t.Fatalf("refusal quotes the request: %v", err)
			}
			req.SessionID, req.WorkDir, req.SkipInstructionFiles = "s1", t.TempDir(), true
			if _, err := d.Build(req); !errors.As(err, &ee) {
				t.Fatalf("Build: %v", err)
			}
		})
	}
	if n := len(rec.all()); n != 0 {
		t.Fatalf("a check reached the provider: %d requests", n)
	}
}
