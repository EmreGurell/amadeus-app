package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

func TestNativeAndBridgeResolveAgentApprovalMode(t *testing.T) {
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		agent := nativeAgent("coder", "ollama")
		agent.ApprovalMode = mode
		deps := testDeps(t, nil, []agents.Agent{agent})
		if err := deps.Accounts.Add(ollamaAccount("local")); err != nil {
			t.Fatal(err)
		}
		req := Request{AgentID: "coder", SessionID: "s", WorkDir: t.TempDir()}
		bridge, err := deps.BuildBridge(req)
		if err != nil {
			t.Fatal(err)
		}
		native, err := deps.Build(req)
		if err != nil {
			t.Fatal(err)
		}
		tool := tools.Call{Name: "Write", Input: json.RawMessage(`{"path":"note"}`)}
		_, bridgeAsks := bridge.Gate.WouldAsk(tool)
		_, nativeAsks := native.Gate.WouldAsk(tool)
		if bridgeAsks != (mode == agents.ApprovalModeAsk) || nativeAsks != bridgeAsks {
			t.Fatal("gate mode differs between native and MCP")
		}
	}
}

func TestAgentlessAndBrandSessionsAlwaysAsk(t *testing.T) {
	deps := testDeps(t, nil, []agents.Agent{{ID: "coder", Name: "Coder", Brand: "claude", ApprovalMode: agents.ApprovalModeFullAuto}})
	for _, id := range []string{"", "brand:claude", "brand:codex", "brand:codex~2", "missing"} {
		bridge, err := deps.BuildBridge(Request{AgentID: id, SessionID: "s", WorkDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		_, asks := bridge.Gate.WouldAsk(tools.Call{Name: "Bash", Input: json.RawMessage(`{"command":"go build"}`)})
		if !asks {
			t.Fatalf("%q inherited an agent approval mode", id)
		}
	}
}

func TestChatRequestApprovalModeOverridesOnlyItsTurn(t *testing.T) {
	agent := nativeAgent("child", "ollama")
	agent.ApprovalMode = agents.ApprovalModeAsk
	deps := testDeps(t, nil, []agents.Agent{agent})
	call := tools.Call{Name: "Write", Input: json.RawMessage(`{"path":"note"}`)}
	for _, id := range []string{"child", "brand:claude", "brand:codex"} {
		for _, mode := range []agents.ApprovalMode{"", agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
			bridge, err := deps.BuildBridge(Request{AgentID: id, WorkDir: t.TempDir(), ApprovalMode: mode})
			if err != nil {
				t.Fatal(err)
			}
			_, asks := bridge.Gate.WouldAsk(call)
			if asks != (mode == "" || mode == agents.ApprovalModeAsk) {
				t.Fatal("request override ignored")
			}
		}
	}
	parent, err := deps.BuildBridge(Request{AgentID: "child", WorkDir: t.TempDir(), ApprovalMode: agents.ApprovalModeFullAuto})
	if err != nil {
		t.Fatal(err)
	}
	_, asks := parent.Gate.WouldAsk(call)
	if asks {
		t.Fatal("parent mode ignored")
	}
	child, err := deps.BuildBridge(Request{AgentID: "child", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, asks = child.Gate.WouldAsk(call)
	if !asks {
		t.Fatal("parent mode leaked into child turn")
	}
	for _, build := range []func() error{
		func() error {
			_, err := deps.BuildBridge(Request{ApprovalMode: "invalid", WorkDir: t.TempDir()})
			return err
		},
		func() error { _, err := deps.Build(Request{ApprovalMode: "invalid", WorkDir: t.TempDir()}); return err },
	} {
		if build() == nil {
			t.Fatal("invalid mode accepted")
		}
	}
}

func TestChatRequestOverridesAutomaticAgentWithAsk(t *testing.T) {
	agent := nativeAgent("worker", "ollama")
	agent.ApprovalMode = agents.ApprovalModeFullAuto
	deps := testDeps(t, nil, []agents.Agent{agent})
	if err := deps.Accounts.Add(ollamaAccount("local")); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []agents.ApprovalMode{"", agents.ApprovalModeAsk} {
		req := Request{AgentID: "worker", WorkDir: t.TempDir(), ApprovalMode: mode}
		bridge, err := deps.BuildBridge(req)
		if err != nil {
			t.Fatal(err)
		}
		native, err := deps.Build(req)
		if err != nil {
			t.Fatal(err)
		}
		call := tools.Call{Name: "Bash", Input: json.RawMessage(`{"command":"go build"}`)}
		_, b := bridge.Gate.WouldAsk(call)
		_, n := native.Gate.WouldAsk(call)
		if b != (mode == agents.ApprovalModeAsk) || n != b {
			t.Fatal("explicit ask did not override agent")
		}
	}
}

func TestChatRequestModePathAccessMapping(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work, outside := filepath.Join(base, "work"), filepath.Join(base, "outside")
	for _, dir := range []string{work, outside} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(outside, "note.txt")
	if err := os.WriteFile(path, []byte("text"), 0644); err != nil {
		t.Fatal(err)
	}
	deps := testDeps(t, nil, nil)
	deps.AllowedWorkdirRoots = []string{base}
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		bridge, err := deps.BuildBridge(Request{AgentID: "brand:claude", WorkDir: work, ApprovalMode: mode})
		if err != nil {
			t.Fatal(err)
		}
		input, _ := json.Marshal(map[string]string{"path": path})
		for _, tool := range []string{"Read", "Write"} {
			req, asks := bridge.Gate.WouldAsk(tools.Call{Name: tool, Input: input})
			want := mode == agents.ApprovalModeAsk || mode == agents.ApprovalModeAutoRisky && tool == "Write"
			if asks != want || req.Tool != "fs_access" {
				t.Fatal("path mode mapping differs")
			}
		}
	}
}

func TestChatFullAutoKeepsBlocklist(t *testing.T) {
	deps := testDeps(t, nil, nil)
	bridge, err := deps.BuildBridge(Request{AgentID: "brand:claude", WorkDir: t.TempDir(), ApprovalMode: agents.ApprovalModeFullAuto})
	if err != nil {
		t.Fatal(err)
	}
	out := bridge.Gate.Evaluate(context.Background(), "chat", "blocked", tools.Call{Name: "Bash", Input: json.RawMessage(`{"command":"rm -rf /"}`)})
	if out.Allowed {
		t.Fatal("request full_auto bypassed blocklist")
	}
}
func TestChatFullAutoKeepsReadOnlyTools(t *testing.T) {
	deps := testDeps(t, nil, nil)
	bridge, err := deps.BuildBridge(Request{AgentID: "brand:claude", WorkDir: t.TempDir(), ApprovalMode: agents.ApprovalModeFullAuto, FilesystemAccess: agents.FilesystemAccessReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Write", "Edit", "bash"} {
		if _, ok := bridge.Registry.Get(name); ok {
			t.Fatal("full_auto enabled a read-only agent's write tool")
		}
	}
}
