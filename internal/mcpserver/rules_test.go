package mcpserver

// H5.1c acceptance 10: the bridge's MCP calls go through the same Gate, so a
// deny rule refuses them too - in full_auto, without a card. Nothing is run.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
)

func TestDenyRuleHoldsOnTheBridge(t *testing.T) {
	rulesPath := filepath.Join(t.TempDir(), approval.RulesFileName)
	rules := `{"version": 1, "rules": [
		{"id": "no-publish", "tool": "Bash", "prefix": ["npm", "publish"], "decision": "deny",
		 "reason": "paket yayını elle yapılır", "match": ["npm publish"]},
		{"id": "no-write", "tool": "Write", "decision": "deny", "reason": "bu oturumda yazma yok"}]}`
	if err := os.WriteFile(rulesPath, []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	asked := 0
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		asked++
		return approval.DecisionAlways, nil
	}), approval.WithRules(approval.NewRuleSet(rulesPath, nil)), approval.WithApprovalMode(agents.ApprovalModeFullAuto))
	s, _, root := newTestServer(t, WithGate(gate), WithSessionID("bridge-rules"))

	for _, tc := range []struct{ msg, rule string }{
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{
			"name":"Bash","arguments":{"command":"bash -c 'npm publish'"}}}`, "no-publish"},
		{`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{
			"name":"Write","arguments":{"path":"yeni.txt","content":"x"}}}`, "no-write"},
	} {
		resp := call(t, s, tc.msg)
		result := resp["result"].(map[string]any)
		text := result["content"].([]any)[0].(map[string]any)["text"].(string)
		if result["isError"] != true || !strings.Contains(text, tc.rule) {
			t.Fatalf("result = %v, want a refusal naming %s", result, tc.rule)
		}
	}
	if asked != 0 {
		t.Fatalf("a denied bridge call opened %d cards", asked)
	}
	if _, err := os.Stat(filepath.Join(root, "yeni.txt")); err == nil {
		t.Fatal("the denied write happened anyway")
	}
}
