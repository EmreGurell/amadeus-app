package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/mediastore"
)

// localLLM is a local model server's own API: /api/show states what each
// model can do, /api/chat answers with the next reply in line.
type localLLM struct {
	mu       sync.Mutex
	caps     map[string][]string
	requests []localRequest
	replies  []string
}

type localRequest struct {
	Model    string            `json:"model"`
	Think    *bool             `json:"think"`
	Tools    []json.RawMessage `json:"tools"`
	Messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
}

func (l *localLLM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch r.URL.Path {
	case "/api/show":
		var show struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&show)
		_ = json.NewEncoder(w).Encode(map[string]any{"capabilities": l.caps[show.Model],
			"model_info": map[string]any{"general.architecture": "x", "x.context_length": 32768}})
	case "/api/chat":
		var req localRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		l.requests = append(l.requests, req)
		reply := `{"message":{"role":"assistant","content":"tamam"},"done":true}`
		if len(l.replies) > 0 {
			reply, l.replies = l.replies[0], l.replies[1:]
		}
		fmt.Fprintln(w, reply)
	default:
		http.NotFound(w, r)
	}
}

func (l *localLLM) at(t *testing.T, i int) localRequest {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if i >= len(l.requests) {
		t.Fatalf("model got %d requests, want more than %d", len(l.requests), i)
	}
	return l.requests[i]
}

func newLocalChatFixture(t *testing.T) (*nativeChatFixture, *localLLM) {
	t.Helper()
	f := newNativeChatFixture(t)
	llm := &localLLM{caps: map[string][]string{"big": {"completion", "tools", "thinking"}, "plain": {"completion"}, "sees": {"completion", "tools", "vision"}}}
	srv := httptest.NewServer(llm)
	t.Cleanup(srv.Close)
	for _, model := range []string{"big", "plain", "sees"} {
		if err := f.deps.Engine.Accounts.Add(accounts.Account{ID: "l-" + model, Brand: "ollama", Command: "ollama", Model: model,
			BaseURL: srv.URL, Local: true, Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "yerel", Name: "Yerel", Brand: "ollama", AccountID: "l-big"}); err != nil {
		t.Fatal(err)
	}
	return f, llm
}

func (l *localLLM) queueTool(name, args string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.replies = append(l.replies, fmt.Sprintf(`{"message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":%q,"arguments":%s}}]},"done":true}`, name, args))
}

func providerSessionOf(t *testing.T, s *nativeStream) string {
	t.Helper()
	for _, ev := range s.events {
		if ev.CLISessionID != "" {
			return ev.CLISessionID
		}
	}
	t.Fatalf("no provider session in %s", turnEventTypes(s.events))
	return ""
}

// A chat with a local model itself, no agent, runs on the native loop with
// tools, and its next message goes on from the saved conversation.
func TestLocalModelChatHasToolsAndGoesOn(t *testing.T) {
	f, llm := newLocalChatFixture(t)
	target := map[string]any{"agent_id": nil, "brand": "ollama", "account_id": "l-big"}
	llm.queueTool("Glob", `{"pattern":"*"}`)
	first := f.start(t, target)
	first.rest(t)
	if got := turnEventTypes(first.events); !strings.Contains(got, "tool_use,tool_result") || !strings.HasSuffix(got, "done") {
		t.Fatalf("first turn: %s", got)
	}
	if req := llm.at(t, 0); req.Model != "big" || len(req.Tools) == 0 || req.Think == nil || !*req.Think {
		t.Fatalf("request: model %q, %d tools, think %v", req.Model, len(req.Tools), req.Think)
	}
	id := providerSessionOf(t, first)

	// Another model of the same server picked in the chat: the same chat, on
	// that model; one that takes no tools gets none.
	target["account_id"], target["cli_session_id"], target["prompt"] = "l-plain", id, "ikinci"
	second := f.start(t, target)
	second.rest(t)
	req := llm.at(t, 2)
	if req.Model != "plain" || len(req.Tools) != 0 || req.Think != nil {
		t.Fatalf("plain model: %q, %d tools, think %v", req.Model, len(req.Tools), req.Think)
	}
	var said []string
	for _, m := range req.Messages {
		if m.Role == "user" {
			said = append(said, m.Content)
		}
	}
	if len(said) != 2 || !strings.Contains(said[0], "selam") || !strings.Contains(said[1], "ikinci") {
		t.Fatalf("the model read %q", said)
	}
	if got := providerSessionOf(t, second); got != id {
		t.Fatalf("chat id moved: %s, want %s", got, id)
	}
}

func TestLocalModelAgentChatRunsNatively(t *testing.T) {
	f, llm := newLocalChatFixture(t)
	s := f.start(t, map[string]any{"agent_id": "yerel"})
	s.rest(t)
	if req := llm.at(t, 0); len(req.Tools) == 0 {
		t.Fatal("the agent's chat has no tools")
	}
	if id := providerSessionOf(t, s); !chatForkIDPattern.MatchString(id) {
		t.Fatalf("provider session %q", id)
	}
}

// An id the gateway never gave (what older clients made up for these chats)
// starts a chat; one shaped like the gateway's own is found or refused, never
// answered as if the chat were new.
func TestLocalModelChatIDs(t *testing.T) {
	f, llm := newLocalChatFixture(t)
	target := map[string]any{"agent_id": nil, "brand": "ollama", "account_id": "l-big", "cli_session_id": "local-ollama-6f6c0b52-6c57-4b1c-9d6b-3a1d7f7f6a10"}
	s := f.start(t, target)
	s.rest(t)
	if id := providerSessionOf(t, s); !chatForkIDPattern.MatchString(id) {
		t.Fatalf("provider session %q", id)
	}
	asked := len(llm.requests)
	target["cli_session_id"] = "6f6c0b52-6c57-4b1c-9d6b-3a1d7f7f6a10"
	if rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(target)); rec.Code != http.StatusConflict || len(llm.requests) != asked {
		t.Fatalf("unknown chat: %d %s", rec.Code, rec.Body.String())
	}
	// An account of another brand is not a local model.
	target["account_id"], target["cli_session_id"] = "oc-1", nil
	f.do(t, http.MethodPost, "/v1/chat/stream", f.body(target))
	if f.llm.count() != 0 || len(llm.requests) != asked {
		t.Fatal("another brand's account served a local chat")
	}
}

// The reserved id is the main chat's alone.
func TestLocalModelIDIsNotAnAgentElsewhere(t *testing.T) {
	f, llm := newLocalChatFixture(t)
	rec := f.do(t, http.MethodPost, "/v1/harness/stream", `{"prompt":"selam","session_id":"s1","command_id":"c1","agent_id":"brand:ollama","workdir":"`+f.workDir+`"}`)
	if len(llm.requests) != 0 || !strings.Contains(rec.Body.String(), "yalnız ana sohbette") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func TestLocalModelAttachmentCapabilities(t *testing.T) {
	f, _ := newLocalChatFixture(t)
	media, err := mediastore.Open(filepath.Join(t.TempDir(), "media"))
	if err != nil {
		t.Fatal(err)
	}
	f.deps.Engine.Media = media
	for query, image := range map[string]bool{"account_id=l-sees": true, "account_id=l-big&brand=ollama": false, "agent_id=yerel": false} {
		rec := f.do(t, http.MethodGet, "/v1/chat/attachment-capabilities?"+query, "")
		var got chatAttachmentCapabilities
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Image != image || !got.Text || got.Brand != "ollama" {
			t.Fatalf("%s: %d %s", query, rec.Code, rec.Body.String())
		}
	}
}
