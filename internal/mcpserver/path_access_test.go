package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/engine"
)

func TestBridgePathAccessUsesSharedGate(t *testing.T) {
	for _, decision := range []approval.Decision{approval.DecisionOnce, approval.DecisionSession, approval.DecisionAlways, approval.DecisionDeny} {
		t.Run(string(decision), func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			work, repo := filepath.Join(base, "work"), filepath.Join(base, "other")
			for _, dir := range []string{work, filepath.Join(repo, ".git")} {
				if err := os.MkdirAll(dir, 0755); err != nil {
					t.Fatal(err)
				}
			}
			target := filepath.Join(repo, "note.txt")
			if err := os.WriteFile(target, []byte("bridge read"), 0644); err != nil {
				t.Fatal(err)
			}
			asked := 0
			deps := &engine.Deps{AllowedWorkdirRoots: []string{base}, Asker: approval.AskerFunc(func(_ context.Context, req approval.Request) (approval.Decision, error) {
				asked++
				if req.Tool != "fs_access" || req.Signatures[0] != "fsroot:r:"+repo {
					t.Errorf("wrong bridge request: %+v", req)
				}
				return decision, nil
			})}
			request := engine.Request{SessionID: "path-session", AgentID: "coder", WorkDir: work}
			bridge, err := deps.BuildBridge(request)
			if err != nil {
				t.Fatal(err)
			}
			server, err := New(bridge.Registry, WithGate(bridge.Gate), WithSessionID("path-session"))
			if err != nil {
				t.Fatal(err)
			}
			msg, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "Read", "arguments": map[string]any{"path": target}}})
			response := call(t, server, string(msg))
			result := response["result"].(map[string]any)
			if result["isError"] != (decision == approval.DecisionDeny) || asked != 1 {
				t.Fatalf("bridge decision failed: %v", result)
			}
			// A second turn reconstructs its Workdir and Gate, as startHarnessBridge does.
			bridge, err = deps.BuildBridge(request)
			if err != nil {
				t.Fatal(err)
			}
			server, err = New(bridge.Registry, WithGate(bridge.Gate), WithSessionID("path-session"))
			if err != nil {
				t.Fatal(err)
			}
			response = call(t, server, string(msg))
			result = response["result"].(map[string]any)
			wantAsked := 2
			if decision == approval.DecisionSession || decision == approval.DecisionAlways {
				wantAsked = 1
			}
			if asked != wantAsked || result["isError"] != (decision == approval.DecisionDeny) {
				t.Fatal("incorrect bridge grant scope")
			}
		})
	}
}
