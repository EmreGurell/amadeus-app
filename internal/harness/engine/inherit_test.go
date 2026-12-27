package engine

import (
	"encoding/json"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

func TestInheritedFullAutoReachesPersonaAndBrandGates(t *testing.T) {
	agent := nativeAgent("child", "ollama")
	agent.ApprovalMode = agents.ApprovalModeAsk
	deps := testDeps(t, nil, []agents.Agent{agent})
	if err := deps.Accounts.Add(ollamaAccount("local")); err != nil {
		t.Fatal(err)
	}
	call := tools.Call{Name: "Write", Input: json.RawMessage(`{"path":"note"}`)}
	for _, id := range []string{"child", "brand:claude", "brand:codex"} {
		for _, inherited := range []agents.ApprovalMode{"", agents.ApprovalModeFullAuto} {
			bridge, err := deps.BuildBridge(Request{AgentID: id, SessionID: "rm.x", WorkDir: t.TempDir(), InheritedApprovalMode: inherited})
			if err != nil {
				t.Fatal(err)
			}
			_, asks := bridge.Gate.WouldAsk(call)
			if asks != (inherited == "") {
				t.Fatalf("%s inherited=%q asks=%v", id, inherited, asks)
			}
		}
	}
	native, err := deps.Build(Request{AgentID: "child", SessionID: "rm.n", WorkDir: t.TempDir(), InheritedApprovalMode: agents.ApprovalModeFullAuto})
	if err != nil {
		t.Fatal(err)
	}
	if _, asks := native.Gate.WouldAsk(call); asks {
		t.Fatal("native gate ignored inherited full_auto")
	}
}

func TestInheritedModeIsFullAutoOnly(t *testing.T) {
	deps := testDeps(t, nil, nil)
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, "bogus"} {
		if _, err := deps.BuildBridge(Request{AgentID: "brand:claude", WorkDir: t.TempDir(), InheritedApprovalMode: mode}); err == nil {
			t.Fatalf("inherited %q accepted", mode)
		}
		if _, err := deps.Build(Request{AgentID: "brand:claude", WorkDir: t.TempDir(), InheritedApprovalMode: mode}); err == nil {
			t.Fatalf("native build accepted inherited %q", mode)
		}
	}
}

func TestInheritedFullAutoDoesNotRelabelAnAgentsOwnFullAuto(t *testing.T) {
	agent := nativeAgent("child", "ollama")
	agent.ApprovalMode = agents.ApprovalModeFullAuto
	deps := testDeps(t, nil, []agents.Agent{agent})
	bridge, err := deps.BuildBridge(Request{AgentID: "child", SessionID: "rm.x", WorkDir: t.TempDir(), InheritedApprovalMode: agents.ApprovalModeFullAuto})
	if err != nil {
		t.Fatal(err)
	}
	if bridge.Gate.RevokeInherited() {
		t.Fatal("an agent's own full_auto was treated as inherited")
	}
}
