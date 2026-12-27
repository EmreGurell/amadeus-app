package mcpserver

// K4 acceptance 16: the bridge's MCP file tools and Bash go through the same
// gate, so reading an environment file in the root opens the same once-only
// card there - in full_auto, in plan mode too. Refused: no content; approved:
// the content. Grep leaves the file out. Nothing is run by a shell.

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

func envBridge(t *testing.T, decision approval.Decision, opts ...Option) (*Server, *[]approval.Request) {
	t.Helper()
	wd, err := tools.NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wd.Root(), ".env"), []byte("API_KEY=sk-gizli\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var asked []approval.Request
	gate := approval.NewGate(approval.AskerFunc(func(_ context.Context, req approval.Request) (approval.Decision, error) {
		asked = append(asked, req)
		return decision, nil
	}), approval.WithApprovalMode(agents.ApprovalModeFullAuto), approval.WithWorkdir(wd.Root()), approval.WithPathAccess(wd))
	s, err := New(tools.NewCoreRegistry(wd), append([]Option{WithGate(gate), WithSessionID("bridge-env")}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return s, &asked
}

func envText(t *testing.T, s *Server, msg string) (string, bool) {
	t.Helper()
	result := call(t, s, msg)["result"].(map[string]any)
	return result["content"].([]any)[0].(map[string]any)["text"].(string), result["isError"] == true
}

func TestEnvReadAsksOnTheBridge(t *testing.T) {
	read := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"Read","arguments":{"path":".env"}}}`
	cat := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"Bash","arguments":{"command":"cat .env"}}}`
	grep := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"Grep","arguments":{"pattern":"API_KEY","output_mode":"content"}}}`

	s, asked := envBridge(t, approval.DecisionDeny)
	for _, msg := range []string{read, cat} {
		out, isErr := envText(t, s, msg)
		if !isErr || strings.Contains(out, "sk-gizli") {
			t.Fatalf("refused read returned %q (error %v)", out, isErr)
		}
	}
	if len(*asked) != 2 {
		t.Fatalf("cards = %d, want 2", len(*asked))
	}
	for _, req := range *asked {
		if req.Rule != "protected:project-env" || !approval.OnceOnly(req) {
			t.Fatalf("card %+v, want the once-only env card", req)
		}
	}
	out, _ := envText(t, s, grep)
	if strings.Contains(out, "sk-gizli") || !strings.Contains(out, "korunan dosya atlandı") || len(*asked) != 2 {
		t.Fatalf("grep: %q, cards %d", out, len(*asked))
	}

	s, asked = envBridge(t, approval.DecisionOnce)
	if out, isErr := envText(t, s, read); isErr || !strings.Contains(out, "sk-gizli") || len(*asked) != 1 {
		t.Fatalf("approved read: %q (error %v), cards %d", out, isErr, len(*asked))
	}
	// Same turn (the bridge's gate is the turn's): no second card.
	if out, isErr := envText(t, s, read); isErr || !strings.Contains(out, "sk-gizli") || len(*asked) != 1 {
		t.Fatalf("second read: %q (error %v), cards %d", out, isErr, len(*asked))
	}

	// Plan mode: reads pass the plan lock and still meet the card.
	s, asked = envBridge(t, approval.DecisionDeny, WithPlanMode(&PlanLock{}, func(context.Context, string, json.RawMessage) (PlanDecision, error) {
		return PlanDecision{}, nil
	}))
	if out, isErr := envText(t, s, read); !isErr || strings.Contains(out, "sk-gizli") || len(*asked) != 1 {
		t.Fatalf("plan mode read: %q (error %v), cards %d", out, isErr, len(*asked))
	}
}
