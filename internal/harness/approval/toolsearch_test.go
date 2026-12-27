package approval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

// H2.9d: ToolSearch only reads the session's deferred tool set: no card in
// any mode. CallTool is deliberately not read-only: the loop resolves it to
// its target before the gate, and a path that did not still asks.
func TestToolSearchNeverAsksCallToolDoes(t *testing.T) {
	if req := Classify(call(t, tools.ToolToolSearch, map[string]any{"query": "issue"})); req.NeedsApproval() || req.Risk != RiskNone {
		t.Fatalf("ToolSearch classified %+v", req)
	}
	if req := Classify(call(t, tools.ToolCallTool, map[string]any{"name": "ext_a", "arguments": map[string]any{}})); !req.NeedsApproval() {
		t.Fatalf("an unresolved CallTool passed without a card: %+v", req)
	}
}

// A proxied call keeps its proxy's name on the request (the card can say it)
// and on every audit line, while the tool, the signatures and the decision
// are the target's.
func TestProxiedCallCarriesViaToTheAudit(t *testing.T) {
	audit := filepath.Join(t.TempDir(), "audit.jsonl")
	external := ExternalClassifierFunc(func(c tools.Call) (Request, bool) {
		if c.Name != "ext_write" {
			return Request{}, false
		}
		return Request{Tool: c.Name, Input: c.Input, Risk: RiskExternal, Signatures: []string{"mcp_exact:ext_write"}, Summary: "github bağlayıcısı · write"}, true
	})
	var asked []Request
	g := NewGate(AskerFunc(func(_ context.Context, r Request) (Decision, error) {
		asked = append(asked, r)
		return DecisionOnce, nil
	}), WithAudit(audit), WithExternalClassifier(external))
	target := tools.Call{ID: "c1", Name: "ext_write", Input: json.RawMessage(`{"a":1}`), Via: tools.ToolCallTool}
	out := g.Evaluate(context.Background(), "s1", "ap-1", target)
	if !out.Allowed || len(asked) != 1 || asked[0].Tool != "ext_write" || asked[0].Via != tools.ToolCallTool || string(asked[0].Input) != `{"a":1}` {
		t.Fatalf("outcome %+v asked %+v", out, asked)
	}
	data, err := os.ReadFile(audit)
	if err != nil {
		t.Fatal(err)
	}
	var rec Record
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(data))), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Tool != "ext_write" || rec.Via != tools.ToolCallTool || rec.Decision != DecisionOnce {
		t.Fatalf("audit %+v", rec)
	}
	// A direct call writes no via.
	if req, _ := g.WouldAsk(tools.Call{Name: "ext_write", Input: json.RawMessage(`{}`)}); req.Via != "" {
		t.Fatalf("direct call via %q", req.Via)
	}
}
