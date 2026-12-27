package taskrunner

import (
	"context"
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
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/conversation"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/memory"
)

// H4.1c, kabul 3: a native queue task runs as its requested agent, and the
// agent record's memory.isolated reaches the session's memory block.
func TestNativeTaskOfAnIsolatedAgentSeesNoSharedLayer(t *testing.T) {
	var (
		mu       sync.Mutex
		captured []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		for _, m := range body.Messages {
			captured = append(captured, m.Content)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprint(w, `{"model":"qwen3:8b","message":{"role":"assistant","content":"bitti"},"done":false}
{"model":"qwen3:8b","message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":1,"eval_count":1}
`)
	}))
	t.Cleanup(srv.Close)

	accountTable := accounts.New()
	if err := accountTable.Add(accounts.Account{ID: "ollama-1", Brand: "ollama", Command: "ollama",
		Model: "qwen3:8b", BaseURL: srv.URL, Local: true, Active: true}); err != nil {
		t.Fatal(err)
	}
	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{ID: "gizli", Name: "Gizli", Brand: "ollama", Engine: agents.EngineNative,
		Memory: agents.Memory{Isolated: true}}); err != nil {
		t.Fatal(err)
	}
	mem, err := memory.Open(filepath.Join(t.TempDir(), "mem"))
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.Write(memory.FileMemory, "ORTAK-GOREV-SIRRI"); err != nil {
		t.Fatal(err)
	}
	sc, _ := memory.AgentScope("gizli")
	if err := mem.WriteScope(sc, memory.FileMemory, "GIZLI-GOREV-NOTU"); err != nil {
		t.Fatal(err)
	}
	conversations, err := conversation.NewStore(filepath.Join(t.TempDir(), "conversations"))
	if err != nil {
		t.Fatal(err)
	}
	executor := &GatewayExecutor{
		Engine: &engine.Deps{Accounts: accountTable, Agents: agentTable, Memory: mem,
			SecretsDir: t.TempDir(), ConfigBaseDir: t.TempDir()},
		Broker: approval.NewBroker(), Conversations: conversations, WorkDir: t.TempDir(),
	}
	if _, err := executor.Execute(context.Background(), Task{ID: 1, Prompt: "özetle", SessionID: "task-iso",
		RequestedAgentID: "gizli"}, ApprovalHooks{}); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	all := strings.Join(captured, "\n")
	if strings.Contains(all, "ORTAK-GOREV-SIRRI") || !strings.Contains(all, "GIZLI-GOREV-NOTU") {
		t.Fatalf("task request messages:\n%s", all)
	}
}
