package approval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"amadeus/internal/harness/tools"
)

// H1.2 renamed the native tools (bash -> Bash, write_file -> Write, ...).
// These tests pin the backward-compatibility contract: approvals stored under
// the old names keep approving the same calls, and the stored file is not
// rewritten just because it was read.

func writeLegacyAllowlist(t *testing.T, entries string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "approvals.json")
	if err := os.WriteFile(path, []byte(entries), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLegacyAllowlistEntryApprovesRenamedCall(t *testing.T) {
	path := writeLegacyAllowlist(t, `[
  {"agent_id": "hera", "signature": "bash:go test", "granted_at": "2026-10-01T10:00:00Z", "summary": "go test ./..."},
  {"signature": "write_file:docs/*", "granted_at": "2026-10-01T10:00:00Z"},
  {"agent_id": "hera", "signature": "memory:write:MEMORY", "granted_at": "2026-10-01T10:00:00Z"}
]
`)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	list, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	gate := NewGate(DenyAll, WithAllowlist(list), WithAgentID("hera"))

	cases := []tools.Call{
		{Name: tools.ToolBash, Input: json.RawMessage(`{"command":"go test ./internal/..."}`)},
		{Name: tools.ToolWrite, Input: json.RawMessage(`{"path":"docs/notes.md","content":"x"}`)},
		{Name: tools.ToolMemory, Input: json.RawMessage(`{"action":"write","file":"MEMORY","content":"x"}`)},
		// A legacy-named call (resumed history) matches the same entry.
		{Name: "bash", Input: json.RawMessage(`{"command":"go test ./..."}`)},
		{Name: "write_file", Input: json.RawMessage(`{"path":"docs/a.md","content":"x"}`)},
	}
	for _, call := range cases {
		if req, asks := gate.WouldAsk(call); asks {
			t.Errorf("%s %s: still asks (signatures %v) despite a legacy allowlist entry", call.Name, call.Input, req.Signatures)
		}
		if ok, res := gate.Check(context.Background(), "s1", call); !ok {
			t.Errorf("%s: denied: %s", call.Name, res.Output)
		}
	}

	// Different scope must still ask: the legacy entry is not widened.
	if _, asks := gate.WouldAsk(tools.Call{Name: tools.ToolBash, Input: json.RawMessage(`{"command":"git push"}`)}); !asks {
		t.Error("Bash:git push approved by a bash:go test entry")
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("allowlist was rewritten on read:\n%s", after)
	}
}

func TestGrantStoresCanonicalSignatureAndRevokeClearsBothSpellings(t *testing.T) {
	path := writeLegacyAllowlist(t, `[{"agent_id": "hera", "signature": "bash:go test", "granted_at": "2026-10-01T10:00:00Z"}]`)
	list, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	// A pending session saved before H1.2 carries the legacy signature.
	if err := list.Grant("hera", "edit_file:internal/*", "internal/x.go"); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range list.List() {
		if e.Signature == "edit_file:internal/*" {
			t.Fatal("new grant written under the legacy name")
		}
		if e.Signature == "Edit:internal/*" {
			found = true
		}
	}
	if !found {
		t.Fatalf("canonical grant missing: %+v", list.List())
	}
	// The legacy entry already on disk keeps its spelling (data is not migrated).
	if !list.Allows("hera", "Bash:go test") {
		t.Fatal("legacy entry lost after an unrelated grant")
	}
	if err := list.Revoke("hera", "Bash:go test"); err != nil {
		t.Fatal(err)
	}
	if list.Allows("hera", "Bash:go test") || list.Allows("hera", "bash:go test") {
		t.Fatal("revoking the canonical signature left the legacy entry granting it")
	}
}

func TestLegacyPreApprovalAndSessionGrantMatchRenamedCall(t *testing.T) {
	gate := NewGate(DenyAll, WithPreApproved([]string{"bash:go test"}))
	if _, asks := gate.WouldAsk(tools.Call{Name: tools.ToolBash, Input: json.RawMessage(`{"command":"go test ./..."}`)}); asks {
		t.Fatal("legacy pre-approval bash:go test does not cover Bash")
	}

	// A decision applied to a legacy pending request grants the canonical scope.
	gate = NewGate(DenyAll)
	legacy := Request{Tool: "edit_file", Risk: RiskWrite, Signatures: []string{"edit_file:pkg/*"}, Summary: "pkg/a.go"}
	if ok, _ := gate.Apply("s1", legacy, DecisionSession); !ok {
		t.Fatal("Apply denied")
	}
	if _, asks := gate.WouldAsk(tools.Call{Name: tools.ToolEdit, Input: json.RawMessage(`{"path":"pkg/b.go"}`)}); asks {
		t.Fatal("session grant from a legacy request does not cover Edit")
	}
}

func TestLegacyNamesKeepTheirApprovalClass(t *testing.T) {
	// The app-control write stays once-only under its old name.
	legacyMove := Request{Tool: "app_chat_move_to_project", Signatures: []string{"app_chat_move_to_project:1:2"}, Risk: RiskWrite}
	if !OnceOnly(legacyMove) {
		t.Fatal("legacy app_chat_move_to_project lost its once-only pin")
	}
	// A non-simple legacy bash request is still reduced to once.
	if !OnceOnly(Request{Tool: "bash", Summary: "a && b &"}) {
		t.Fatal("legacy bash request lost its once-only reduction")
	}
	// Read-only tools stay free under either name.
	for _, name := range []string{"read_file", tools.ToolRead, tools.ToolReadMediaFile, "query_code_graph", tools.ToolCodeGraph} {
		if req := Classify(tools.Call{Name: name, Input: json.RawMessage(`{}`)}); req.NeedsApproval() {
			t.Errorf("%s needs approval", name)
		}
	}
	// Classification reports the canonical name.
	if req := Classify(tools.Call{Name: "write_file", Input: json.RawMessage(`{"path":"a/b.txt"}`)}); req.Tool != tools.ToolWrite || req.Signatures[0] != "Write:a/*" {
		t.Fatalf("legacy write_file classified as %+v", req)
	}
}
