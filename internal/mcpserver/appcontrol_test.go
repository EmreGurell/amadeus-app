package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
	"amadeus/internal/receipt"
)

type appBackend struct {
	mu    sync.Mutex
	moves int
}

func (b *appBackend) ListChats(context.Context) ([]tools.AppChat, error) { return nil, nil }
func (b *appBackend) ListProjects(context.Context) ([]tools.AppProject, error) {
	return nil, nil
}
func (b *appBackend) MoveChatToProject(_ context.Context, id int, _ *int) (tools.AppChat, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.moves++
	return tools.AppChat{ID: id}, nil
}
func (b *appBackend) count() int { b.mu.Lock(); defer b.mu.Unlock(); return b.moves }

const moveRPC = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"AppChatMoveToProject","arguments":{"chat_id":5,"chat_project_id":2}}}`

func appServer(t *testing.T, mode agents.ApprovalMode, asker approval.Asker, backend *appBackend, receipts string) *Server {
	t.Helper()
	deps := &engine.Deps{
		Asker: asker, Agents: agents.New(), AppControl: backend,
		Receipts: receipt.NewWriter(receipts),
	}
	bridge, err := deps.BuildBridge(engine.Request{SessionID: "sess-A", AgentID: "a1", WorkDir: t.TempDir(), ApprovalMode: mode})
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(bridge.Registry, WithGate(bridge.Gate), WithSessionID("sess-A"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A write is a question first: the backend is untouched while the card is
// open, and a refusal leaves it untouched for good - in every mode.
func TestAppWriteIsGatedAndNeverAppliedBeforeApproval(t *testing.T) {
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		backend := &appBackend{}
		var asked []approval.Request
		var movesWhileAsking = -1
		asker := approval.AskerFunc(func(_ context.Context, req approval.Request) (approval.Decision, error) {
			asked = append(asked, req)
			movesWhileAsking = backend.count()
			return approval.DecisionDeny, nil
		})
		s := appServer(t, mode, asker, backend, t.TempDir())
		resp := call(t, s, moveRPC)
		if len(asked) != 1 || asked[0].Tool != tools.ToolAppChatMoveToProject || asked[0].SessionID != "sess-A" {
			t.Fatalf("mode %s: asked = %+v", mode, asked)
		}
		if movesWhileAsking != 0 || backend.count() != 0 {
			t.Fatalf("mode %s: backend touched before/without approval", mode)
		}
		if res, _ := resp["result"].(map[string]any); res == nil || res["isError"] != true {
			t.Fatalf("mode %s: denied call reported success: %v", mode, resp)
		}
	}
}

func TestAppWriteRunsOnceAfterApprovalAndWritesReceipt(t *testing.T) {
	backend := &appBackend{}
	dir := t.TempDir()
	asker := approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		return approval.DecisionAlways, nil // "always" must not stick
	})
	s := appServer(t, agents.ApprovalModeAsk, asker, backend, dir)
	call(t, s, moveRPC)
	call(t, s, moveRPC)
	if backend.count() != 2 {
		t.Fatalf("moves = %d", backend.count())
	}
	files, _ := filepath.Glob(filepath.Join(dir, "receipts-*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("receipt files = %v", files)
	}
	data, _ := os.ReadFile(files[0])
	if strings.Count(string(data), `"tool_name":"mcp__amadeus__AppChatMoveToProject"`) != 2 || !strings.Contains(string(data), `"session_id":"sess-A"`) {
		t.Fatalf("receipts = %s", data)
	}
}

// The agent has no way to approve: with only a DenyAll asker (nobody to ask)
// the write is refused, and the tool list carries nothing approval-shaped.
func TestAppWriteRefusedWhenNobodyCanBeAsked(t *testing.T) {
	backend := &appBackend{}
	s := appServer(t, agents.ApprovalModeAsk, approval.DenyAll, backend, t.TempDir())
	call(t, s, moveRPC)
	if backend.count() != 0 {
		t.Fatal("write applied without a human answer")
	}
	list := call(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	names := []string{}
	for _, raw := range list["result"].(map[string]any)["tools"].([]any) {
		names = append(names, strings.ToLower(raw.(map[string]any)["name"].(string)))
	}
	joined := strings.Join(names, " ")
	for _, bad := range []string{"approve", "approval_mode", "delete", "secret"} {
		if strings.Contains(joined, bad) {
			t.Fatalf("tool names mention %q: %s", bad, joined)
		}
	}
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
