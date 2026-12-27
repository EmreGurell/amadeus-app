package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/modelcaps"
	"amadeus/internal/router"
)

// chatServer answers Chat Completions and, unless models is "", GET /models.
func chatServer(t *testing.T, models string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	lists := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			lists.Add(1)
			if models == "" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, models)
			return
		}
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"tamam"},"finish_reason":"stop"}],"usage":{"prompt_tokens":40,"completion_tokens":9}}`+"\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv, lists
}

func chatAccount(id, url string) accounts.Account {
	return accounts.Account{ID: id, Brand: "openai-compat", Local: true, BaseURL: url + "/v1", Model: "m", Active: true}
}

// The endpoint's own list decides the window, the table stands in for it, and
// it is asked when a Run starts, not when Build does (H3.1b).
func TestLiveContextWindowReachesTheLoop(t *testing.T) {
	for _, tc := range []struct {
		name, models, model string
		override            int
		window              int
		lists               int32
	}{
		{"live", `{"data":[{"id":"m","context_length":9000}]}`, "m", 0, 9_000, 1},
		{"live over the table", `{"data":[{"id":"openai/gpt-5","context_length":9000}]}`, "openai/gpt-5", 0, 9_000, 1},
		{"not listed, table", `{"data":[{"id":"x"}]}`, "openai/gpt-5", 0, 272_000, 1},
		{"no list, table", "", "anthropic/claude-opus-5", 0, 1_000_000, 1},
		{"nobody knows", `{"data":[{"id":"m"}]}`, "m", 0, 0, 1},
		{"override asks nobody", `{"data":[{"id":"m","context_length":9000}]}`, "m", 50_000, 50_000, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, lists := chatServer(t, tc.models)
			account := chatAccount("c-"+strings.ReplaceAll(tc.name, " ", "-"), srv.URL)
			d := testDeps(t, []accounts.Account{account}, []agents.Agent{nativeAgent("hera", "openai-compat")})
			b, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir(), Model: tc.model, SkipInstructionFiles: true,
				ModelCaps: modelcaps.Caps{ContextWindow: tc.override}})
			if err != nil {
				t.Fatal(err)
			}
			if b.Provider.Name != "openai-chat" || lists.Load() != 0 {
				t.Fatalf("provider %s, %d list requests during Build", b.Provider.Name, lists.Load())
			}
			var done router.StreamEvent
			var compacted bool
			if _, err := b.Loop.Run(context.Background(), harness.RunRequest{SessionID: "s1", AgentID: "hera", Prompt: "devam", Messages: compactConversation()},
				func(ev router.StreamEvent) {
					compacted = compacted || ev.Type == "compact"
					if ev.Type == "done" {
						done = ev
					}
				}); err != nil {
				t.Fatal(err)
			}
			if done.ContextWindow != tc.window || lists.Load() != tc.lists {
				t.Fatalf("window %d after %d list requests, want %d after %d", done.ContextWindow, lists.Load(), tc.window, tc.lists)
			}
			if compacted != (tc.window == 9_000) {
				t.Fatalf("compacted = %v at %d", compacted, tc.window)
			}
		})
	}
}

// Image input of a routed name: live answer, then the table by family name,
// then unknown (not shown images).
func TestLiveImageInput(t *testing.T) {
	live := `{"data":[{"id":"v","architecture":{"input_modalities":["text","image"]}},{"id":"openai/gpt-5","architecture":{"input_modalities":["text"]}}]}`
	for _, tc := range []struct {
		models, model string
		want          modelcaps.Support
	}{
		{live, "v", modelcaps.Yes},
		{live, "openai/gpt-5", modelcaps.No},
		{live, "anthropic/claude-opus-5", modelcaps.Yes},
		{live, "qwen3:8b", modelcaps.Unknown},
		{"", "openai/gpt-5", modelcaps.Yes},
	} {
		srv, _ := chatServer(t, tc.models)
		d := &Deps{}
		if got := d.imageInput(Request{}, chatAccount("i", srv.URL), "openai-chat", tc.model); got != tc.want {
			t.Errorf("%s (list %v) = %v, want %v", tc.model, tc.models != "", got, tc.want)
		}
	}
}

// A list that says the model takes no tools does not take them away: the
// metadata can be wrong or about another provider's copy, and a turn without
// tools would be a different agent.
func TestNoToolsMetadataKeepsTheTools(t *testing.T) {
	srv, _ := chatServer(t, `{"data":[{"id":"m","supported_parameters":["max_tokens"]}]}`)
	account := chatAccount("nt", srv.URL)
	d := testDeps(t, []accounts.Account{account}, []agents.Agent{nativeAgent("hera", "openai-compat")})
	if got := d.modelCaps(Request{}, account, "openai-chat", "m", modelcaps.FieldTools).Tools; got != modelcaps.No {
		t.Fatalf("Tools = %v", got)
	}
	b, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir(), SkipInstructionFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	if b.Registry.Len() == 0 {
		t.Fatal("tools dropped")
	}
	if _, err := b.Loop.Run(context.Background(), harness.RunRequest{SessionID: "s1", AgentID: "hera", Prompt: "selam"}, nil); err != nil {
		t.Fatal(err)
	}
}

// One OpenAI compatible account serves many models, so the agent's own choice
// counts there, under the request's and over the account's (H3.1c). No other
// account's turn changes.
func TestAgentModelOnOpenAICompatibleAccounts(t *testing.T) {
	compat := chatAccount("am", "http://127.0.0.1:1")
	keyed := accounts.Account{ID: "ak", Brand: "claude", Auth: accounts.AuthAPIKey, SecretRef: "k.txt", Model: "claude-m", Active: true}
	local := ollamaAccount("ol")
	for _, tc := range []struct {
		name, brand, agentModel, accountID, reqModel, want string
	}{
		{"agent's own", "openai-compat", "vendor/x", "", "", "vendor/x"},
		{"account's default", "openai-compat", "", "", "", "m"},
		{"request first", "openai-compat", "vendor/x", "", "vendor/y", "vendor/y"},
		{"brand in another case", "OpenAI-Compat", "vendor/x", "am", "", "vendor/x"},
		{"another brand's agent on this account", "claude", "claude-opus", "am", "", "m"},
		{"ollama stays with the account", "ollama", "vendor/x", "", "", local.Model},
		{"claude stays with the account", "claude", "claude-opus", "", "", "claude-m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := nativeAgent("hera", tc.brand)
			agent.Model = tc.agentModel
			d := testDeps(t, []accounts.Account{compat, keyed, local}, []agents.Agent{agent})
			secrets := t.TempDir()
			if err := os.WriteFile(filepath.Join(secrets, "k.txt"), []byte("sk"), 0o600); err != nil {
				t.Fatal(err)
			}
			d.SecretsDir = secrets
			b, err := d.Build(Request{SessionID: "s1", AgentID: "hera", AccountID: tc.accountID, WorkDir: t.TempDir(), Model: tc.reqModel, SkipInstructionFiles: true})
			if err != nil {
				t.Fatal(err)
			}
			if b.Model != tc.want {
				t.Fatalf("model %q, want %q", b.Model, tc.want)
			}
		})
	}
}
