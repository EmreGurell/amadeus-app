package engine

// H5.1c: Deps.Rules reaches the gates this Deps builds. Build and BuildBridge
// share buildGate; this pins the bridge's (the gate the MCP server
// evaluates), in full_auto, where only the rule can refuse.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

func TestDepsRulesReachEveryGate(t *testing.T) {
	rulesPath := filepath.Join(t.TempDir(), approval.RulesFileName)
	rules := `{"version": 1, "rules": [{"id": "no-publish", "tool": "Bash", "prefix": ["npm", "publish"],
		"decision": "deny", "reason": "paket yayını elle yapılır", "match": ["npm publish"]}]}`
	if err := os.WriteFile(rulesPath, []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	d := testDeps(t, nil, nil)
	d.Rules = approval.NewRuleSet(rulesPath, nil)
	d.Asker = approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		t.Fatal("a denied call opened a card")
		return approval.DecisionDeny, nil
	})
	wd := t.TempDir()
	built, err := d.BuildBridge(Request{SessionID: "s1", WorkDir: wd, ApprovalMode: agents.ApprovalModeFullAuto})
	if err != nil {
		t.Fatalf("BuildBridge: %v", err)
	}
	call := tools.Call{Name: "Bash", Input: json.RawMessage(`{"command":"npm publish"}`)}
	ok, res := built.Gate.Check(context.Background(), "s1", call)
	if ok || !strings.Contains(res.Output, "no-publish") {
		t.Fatalf("bridge gate: ok=%v output=%q, want the deny rule", ok, res.Output)
	}
}
