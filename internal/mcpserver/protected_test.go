package mcpserver

// H5.1e acceptance 8 (bridge): the bridge's MCP Bash and file tools go
// through the same Gate, so protected paths hold there too - in full_auto,
// over a standing permission. Nothing is run: the secret reads and the
// permission-file write are refused, the protected write is answered "deny".

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
)

func TestProtectedPathsHoldOnTheBridge(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".kube"), 0o755); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	list, err := approval.LoadAllowlist(filepath.Join(state, "allowlist.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"Bash:cat", "Bash:echo"} {
		if err := list.Grant("", s, s); err != nil {
			t.Fatal(err)
		}
	}
	var asked []approval.Request
	gate := approval.NewGate(approval.AskerFunc(func(_ context.Context, req approval.Request) (approval.Decision, error) {
		asked = append(asked, req)
		return approval.DecisionDeny, nil
	}), approval.WithAllowlist(list), approval.WithApprovalMode(agents.ApprovalModeFullAuto),
		approval.WithRules(approval.NewRuleSet(filepath.Join(state, approval.RulesFileName), nil)))
	s, _, root := newTestServer(t, WithGate(gate), WithSessionID("bridge-protected"))
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	text := func(msg string) (string, bool) {
		t.Helper()
		result := call(t, s, msg)["result"].(map[string]any)
		return result["content"].([]any)[0].(map[string]any)["text"].(string), result["isError"] == true
	}
	for _, msg := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"Bash","arguments":{"command":"cat ~/.ssh/id_rsa"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"Bash","arguments":{"command":"bash -c 'ls ~/.kube'"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"Bash","arguments":{"command":"echo x > ` + filepath.Join(state, "rules.json") + `"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"Write","arguments":{"path":"` + filepath.Join(home, ".kube", "config") + `","content":"x"}}}`,
	} {
		out, isErr := text(msg)
		if !isErr || !(strings.Contains(out, "korunan yol") || strings.Contains(out, "gizli dosya")) {
			t.Fatalf("result %q, want a protected-path refusal", out)
		}
	}
	if len(asked) != 0 {
		t.Fatalf("a refused bridge call opened %d cards", len(asked))
	}
	if _, err := os.Stat(filepath.Join(home, ".kube", "config")); err == nil {
		t.Fatal("the refused write happened anyway")
	}
	if _, err := os.Stat(filepath.Join(state, "rules.json")); err == nil {
		t.Fatal("the refused redirection happened anyway")
	}

	// A protected write asks once, also in full_auto; the card is refused here.
	// (This gate is built without WithWorkdir, so the path is absolute; the
	// engine's bridge gate knows its root, engine.buildGate.)
	out, isErr := text(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"Write","arguments":{"path":"` +
		filepath.Join(root, ".git", "config") + `","content":"x"}}}`)
	if !isErr || len(asked) != 1 || !approval.OnceOnly(asked[0]) || !strings.HasPrefix(asked[0].Summary, "[korumalı yol git") {
		t.Fatalf("Write .git/config: %q, cards %+v; want one once-only protected card", out, asked)
	}
	if _, err := os.Stat(filepath.Join(root, ".git", "config")); err == nil {
		t.Fatal("the refused card's write happened anyway")
	}
}
