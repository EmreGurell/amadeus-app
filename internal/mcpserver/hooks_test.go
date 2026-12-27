//go:build !windows

package mcpserver

// H8.1a: a hook's block over the bridge, for a native tool and an external one.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/hooks"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpbridge"
)

func TestHookBlocksBridgeCalls(t *testing.T) {
	path := filepath.Join(t.TempDir(), hooks.FileName)
	if err := os.WriteFile(path, []byte(`{"hooks":{"PreToolUse":[{"matcher":"Write|ext_abc_ping","hooks":[
		{"type":"command","name":"guard","command":"echo yasak >&2; exit 2"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatcher := &fakeDispatcher{
		toolList: []mcpbridge.ExternalTool{{Alias: "ext_abc_ping", InputSchema: json.RawMessage(`{"type":"object"}`)}},
		dispatchFn: func(mcpbridge.DispatchRequest) (tools.Result, bool, error) {
			return tools.Ok("should not run"), true, nil
		},
	}
	classifier := approval.ExternalClassifierFunc(func(c tools.Call) (approval.Request, bool) {
		if c.Name != "ext_abc_ping" {
			return approval.Request{}, false
		}
		return approval.Request{Tool: c.Name, Risk: approval.RiskExternal}, true
	})
	gate := approval.NewGate(approval.DenyAll, approval.WithExternalClassifier(classifier),
		approval.WithApprovalMode("full_auto"), approval.WithHooks(hooks.New(path, nil)))
	s, _, root := newTestServer(t, WithGate(gate), WithExternalTools(dispatcher, noopAuditRecorder{}))

	for _, msg := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"Write","arguments":{"path":"a.txt","content":"x"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ext_abc_ping","arguments":{}}}`,
	} {
		result := call(t, s, msg)["result"].(map[string]any)
		text := result["content"].([]any)[0].(map[string]any)["text"].(string)
		if result["isError"] != true || !strings.Contains(text, `Hook "guard" bu çağrıyı engelledi: yasak`) {
			t.Fatalf("result = %v", result)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "a.txt")); err == nil {
		t.Fatal("blocked Write ran")
	}
	if dispatcher.callCount() != 0 {
		t.Fatal("blocked external call was dispatched")
	}
}
