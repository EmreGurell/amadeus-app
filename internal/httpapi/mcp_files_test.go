//go:build !windows

package httpapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

// approvedCall runs one tools/call that asks for approval, approves it and
// returns the tool's answer. The card itself is part of what the test shows:
// the gate runs before the tool, so a call the tool will refuse still asks.
func approvedCall(t *testing.T, f *harnessFixture, session string, id int, name string, args map[string]any) (string, bool) {
	t.Helper()
	done := make(chan []byte)
	go func() {
		done <- f.rpc(t, session, f.workDir, mcpToolCall(t, id, name, args)).Body.Bytes()
	}()
	p := waitForBrokerPending(t, f)
	if p.Tool != name {
		t.Fatalf("approval card for %q, want %q", p.Tool, name)
	}
	if err := f.broker.Decide(p.ID, "once"); err != nil {
		t.Fatal(err)
	}
	return rpcText(t, <-done)
}

// TestMCPReadBeforeEditThroughTheBridge: Claude Code / Codex reach the same
// rule through mcp__amadeus__Read / Edit / Write. The Read of one call counts
// for the Edit of the next, but not for another bridge session. (The MCP
// handler reuses one bridge per session id here; that a Read survives a
// rebuilt registry is shown in engine/files_test.go.)
func TestMCPReadBeforeEditThroughTheBridge(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))
	f.deps.Engine.Files = tools.NewFileStateManager()
	path := filepath.Join(f.workDir, "r.go")
	if err := os.WriteFile(path, []byte("package r\n\nconst x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	edit := map[string]any{"path": "r.go", "old_string": "const x = 1", "new_string": "const x = 2"}

	text, isError := approvedCall(t, f, "kopru-1", 1, "Edit", edit)
	if !isError || text != "not_read: r.go bu oturumda okunmadı; önce Read ile oku" {
		t.Fatalf("unread Edit = %q (error=%v)", text, isError)
	}
	if got, _ := os.ReadFile(path); string(got) != "package r\n\nconst x = 1\n" {
		t.Fatalf("file changed: %q", got)
	}

	// Read asks for nothing (a card would block this call on the broker).
	text, isError = rpcText(t, f.rpc(t, "kopru-1", f.workDir, mcpToolCall(t, 2, "Read", map[string]any{"path": "r.go", "limit": 1})).Body.Bytes())
	if isError || !strings.HasPrefix(text, "     1\tpackage r") {
		t.Fatalf("Read = %q", text)
	}

	// Another bridge session did not read it.
	text, isError = approvedCall(t, f, "kopru-2", 3, "Edit", edit)
	if !isError || !strings.HasPrefix(text, tools.ClassNotRead) {
		t.Fatalf("another session's Edit = %q", text)
	}

	text, isError = approvedCall(t, f, "kopru-1", 4, "Edit", edit)
	if isError || !strings.HasPrefix(text, "r.go güncellendi (1 değişiklik)\n") || !strings.Contains(text, "     3\tconst x = 2") {
		t.Fatalf("Edit after Read = %q (error=%v)", text, isError)
	}
	if got, _ := os.ReadFile(path); string(got) != "package r\n\nconst x = 2\n" {
		t.Fatalf("file = %q", got)
	}

	// The file changes behind the model's back.
	if err := os.WriteFile(path, []byte("package r\n\nconst x = 2\nconst y = 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	text, isError = approvedCall(t, f, "kopru-1", 5, "Write", map[string]any{"path": "r.go", "content": "ezilecek\n"})
	if !isError || text != "stale_file: r.go son okumandan sonra değişti; Read ile yeniden oku" {
		t.Fatalf("stale Write = %q (error=%v)", text, isError)
	}
	if got, _ := os.ReadFile(path); string(got) != "package r\n\nconst x = 2\nconst y = 3\n" {
		t.Fatalf("file overwritten: %q", got)
	}
}
