//go:build !windows

package mcpserver

// H8.1b: PostToolUse over the bridge: a native tool and an external one, and
// not for a call the gate refused.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/hooks"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpbridge"
)

func TestPostHookOnBridgeCalls(t *testing.T) {
	state := t.TempDir()
	mark := filepath.Join(state, "mark")
	hooksPath := filepath.Join(state, hooks.FileName)
	if err := os.WriteFile(hooksPath, []byte(`{"hooks":{
		"PreToolUse":[{"matcher":"Grep","hooks":[{"type":"command","command":"exit 2"}]}],
		"PostToolUse":[{"hooks":[{"type":"command","name":"after",
			"command":"echo run >>`+mark+`; echo from-post >&2; exit 2"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rulesPath := filepath.Join(state, approval.RulesFileName)
	if err := os.WriteFile(rulesPath, []byte(`{"version":1,"rules":[{"id":"no-glob","tool":"Glob","decision":"deny","reason":"yok"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatcher := &fakeDispatcher{
		toolList: []mcpbridge.ExternalTool{{Alias: "ext_abc_ping", InputSchema: json.RawMessage(`{"type":"object"}`)}},
		dispatchFn: func(req mcpbridge.DispatchRequest) (tools.Result, bool, error) {
			return tools.Ok("pong"), req.Alias == "ext_abc_ping", nil
		},
	}
	classifier := approval.ExternalClassifierFunc(func(c tools.Call) (approval.Request, bool) {
		if c.Name != "ext_abc_ping" {
			return approval.Request{}, false
		}
		return approval.Request{Tool: c.Name, Risk: approval.RiskExternal}, true
	})
	set := hooks.New(hooksPath, nil)
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		return approval.DecisionDeny, nil
	}), approval.WithExternalClassifier(classifier), approval.WithRules(approval.NewRuleSet(rulesPath, nil)),
		approval.WithApprovalMode(agents.ApprovalModeAsk), approval.WithHooks(set))
	s, _, root := newTestServer(t, WithGate(gate), WithExternalTools(dispatcher, noopAuditRecorder{}))
	s.registry.SetPostHook(set, "bridge", root, nil)
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("icerik"), 0o600); err != nil {
		t.Fatal(err)
	}

	answer := func(name, arguments string) (string, bool) {
		t.Helper()
		result := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":`+arguments+`}}`)["result"].(map[string]any)
		var all []string
		for _, c := range result["content"].([]any) {
			text, _ := c.(map[string]any)["text"].(string)
			all = append(all, text)
		}
		return strings.Join(all, "\n"), result["isError"] == true
	}
	// Refused by a Pre hook, a deny rule and the person: nothing runs.
	for name, arguments := range map[string]string{
		"Grep": `{"pattern":"x"}`, "Glob": `{"pattern":"*"}`, "Write": `{"path":"b.txt","content":"x"}`,
	} {
		if text, isErr := answer(name, arguments); !isErr || strings.Contains(text, "from-post") {
			t.Fatalf("%s: %q", name, text)
		}
	}
	// And by a protected path: the gate's own file.
	if text, isErr := answer("Write", `{"path":"`+hooksPath+`","content":"x"}`); !isErr || strings.Contains(text, "from-post") {
		t.Fatalf("protected path: %q", text)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("PostToolUse ran for a refused call")
	}
	if text, isErr := answer("Read", `{"path":"a.txt"}`); isErr || !strings.Contains(text, "icerik") || !strings.Contains(text, "from-post") {
		t.Fatalf("native: %q", text)
	}
	if err := gate.SetMode(agents.ApprovalModeFullAuto); err != nil {
		t.Fatal(err)
	}
	if text, isErr := answer("ext_abc_ping", `{}`); isErr || !strings.HasPrefix(text, "pong") || !strings.Contains(text, "from-post") {
		t.Fatalf("external: %q", text)
	}
}
