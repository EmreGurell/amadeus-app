package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

// H5.1e fix 1: the harness state directory (the gateway's -harness-dir,
// `amadeus chat`'s -state-dir) is registered on every session's Workdir
// (sessionWorkdir, the path Build and BuildBridge take for native chats, the
// bridge/MCP endpoint, rooms and sub-agents, tasks and `amadeus chat`): every
// write into it is refused without a card - from Bash at the gate and from
// Write/Edit in the tool itself - while reading stays as it was. A chat's own
// scratch folder in it stays writable.
func TestHarnessStateRootRefusesWritesOnEverySession(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(base, "harness")
	records := filepath.Join(state, "chat-stream")
	scratch := filepath.Join(records, "workspaces")
	own := filepath.Join(scratch, "chat-1")
	for _, d := range []string{filepath.Join(state, "pending"), own} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	pendingFile := filepath.Join(state, "pending", "a.json")
	if err := os.WriteFile(pendingFile, []byte(`{"id":"BEKLEYEN-4141"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &Deps{HarnessStateRoot: state, ChatRecordsRoot: records, ChatScratchRoot: scratch}

	refusedBash := func(t *testing.T, b Bridge, command string) {
		t.Helper()
		input, _ := json.Marshal(map[string]string{"command": command})
		out := b.Gate.Evaluate(context.Background(), "s", "ap", tools.Call{Name: tools.ToolBash, Input: input})
		if out.Allowed || !strings.Contains(out.Result.Output, "harness-state") {
			t.Fatalf("Bash %q: outcome = %+v, want a harness-state refusal", command, out)
		}
	}
	for name, req := range map[string]Request{
		"native chat, workdir holding the state dir": {SessionID: "n-1", TurnID: "t", WorkDir: base},
		"bridge/MCP session":                         {SessionID: "b-1", TurnID: "t", WorkDir: base, ApprovalMode: "full_auto"},
		"sub-agent":                                  {SessionID: "sub-1", TurnID: "t", WorkDir: base, ApprovalMode: "auto_risky", InheritedApprovalMode: "full_auto"},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := d.BuildBridge(req)
			if err != nil {
				t.Fatal(err)
			}
			if !b.workdir.ProtectedStatePath(filepath.Join(state, "pending", "new.json")) {
				t.Fatal("the session's Workdir does not know the state dir")
			}
			refusedBash(t, b, "echo x > harness/pending/new.json")
			refusedBash(t, b, "cp harness/pending/a.json harness/allowlist.json")
			res := dispatchJSONNoT(b.Registry, tools.ToolWrite, map[string]any{"path": "harness/pending/new.json", "content": "{}"})
			if !res.IsError {
				t.Fatalf("Write into the state dir = %q", res.Output)
			}
			if _, err := os.Lstat(filepath.Join(state, "pending", "new.json")); err == nil {
				t.Fatal("the Write tool wrote into the state dir")
			}
			// Reading stays free.
			if res := dispatchJSONNoT(b.Registry, tools.ToolRead, map[string]any{"path": "harness/pending/a.json"}); res.IsError || !strings.Contains(res.Output, "4141") {
				t.Fatalf("Read in the state dir = %q", res.Output)
			}
			// Beside it, writes are as before.
			if res := dispatchJSONNoT(b.Registry, tools.ToolWrite, map[string]any{"path": "notes-" + req.SessionID + ".txt", "content": "x"}); res.IsError {
				t.Fatalf("Write beside the state dir = %q", res.Output)
			}
		})
	}
	t.Run("a chat's own scratch folder", func(t *testing.T) {
		b, err := d.BuildBridge(Request{SessionID: "chat-1", TurnID: "t", WorkDir: own, ApprovalMode: "full_auto"})
		if err != nil {
			t.Fatal(err)
		}
		if res := dispatchJSONNoT(b.Registry, tools.ToolWrite, map[string]any{"path": "notes.txt", "content": "x"}); res.IsError {
			t.Fatalf("Write in its own folder = %q", res.Output)
		}
		input, _ := json.Marshal(map[string]string{"command": "echo x > notes2.txt"})
		if out := b.Gate.Evaluate(context.Background(), "s", "ap", tools.Call{Name: tools.ToolBash, Input: input}); !out.Allowed {
			t.Fatalf("Bash in its own folder: %+v", out)
		}
		refusedBash(t, b, "echo x > "+pendingFile)
	})
}
