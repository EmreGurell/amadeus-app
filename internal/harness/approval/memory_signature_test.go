package approval

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/tools"
)

// H4.1b: Memory:write:<scope>:<FILE> for every writing action.

func memoryCall(input string) tools.Call {
	return tools.Call{Name: tools.ToolMemory, Input: json.RawMessage(input)}
}

func TestMemorySignatureNamesTheLayer(t *testing.T) {
	view := memory.View{AgentID: "hera", ProjectID: 5}
	cases := []struct {
		input, want string
	}{
		{`{"action":"add","scope":"shared","file":"USER","content":"x"}`, "Memory:write:shared:USER"},
		{`{"action":"replace","scope":"project","old_text":"a","new_text":"b"}`, "Memory:write:project:MEMORY"},
		{`{"action":"remove","scope":"agent","file":"MEMORY","old_text":"a"}`, "Memory:write:agent:MEMORY"},
		{`{"action":"write","scope":"shared","file":"MEMORY","content":""}`, "Memory:write:shared:MEMORY"},
		// No scope: the layer the tool falls back to in this view.
		{`{"action":"write","file":"MEMORY","content":"x"}`, "Memory:write:agent:MEMORY"},
	}
	for _, tc := range cases {
		req := ClassifyIn(memoryCall(tc.input), view)
		if req.Risk != RiskWrite || len(req.Signatures) != 1 || req.Signatures[0] != tc.want {
			t.Fatalf("%s: risk %q signatures %v, want %s", tc.input, req.Risk, req.Signatures, tc.want)
		}
	}
	if req := ClassifyIn(memoryCall(`{"action":"read"}`), view); req.NeedsApproval() {
		t.Fatal("reading memory asks")
	}
	// No agent layer: the fallback is shared.
	if req := ClassifyIn(memoryCall(`{"action":"add","content":"x"}`), memory.View{AgentID: "brand:claude"}); req.Signatures[0] != "Memory:write:shared:MEMORY" {
		t.Fatalf("brand chat fallback = %v", req.Signatures)
	}
	// Anything the tool would not take never shapes a signature: the tool
	// refuses it whatever is answered, so nothing is asked (H4.1c fix 1;
	// it used to ask under Memory:write:invalid:invalid).
	if req := ClassifyIn(memoryCall(`{"action":"add","scope":"x:y","file":"../USER","content":"x"}`), view); req.NeedsApproval() || len(req.Signatures) != 0 {
		t.Fatalf("odd input: risk %s signatures %v", req.Risk, req.Signatures)
	}
}

// The approval card names the layer in words, not only in the signature.
func TestMemoryApprovalSummaryNamesTheLayer(t *testing.T) {
	view := memory.View{AgentID: "hera", ProjectID: 5}
	for input, want := range map[string]string{
		`{"action":"add","scope":"shared","file":"USER","content":"x"}`:        "ortak katman",
		`{"action":"replace","scope":"project","old_text":"a","new_text":"b"}`: "proje katmanı",
		`{"action":"add","content":"x"}`:                                       "ajan katmanı",
	} {
		req := ClassifyIn(memoryCall(input), view)
		if !strings.Contains(req.Summary, want) || !strings.Contains(FormatPrompt(req), want) {
			t.Fatalf("%s: summary %q lacks %q", input, req.Summary, want)
		}
	}
}

// Kabul 7: a legacy Memory:write:MEMORY "always" grant approves a shared
// write and nothing else.
func TestLegacyMemoryGrantApprovesOnlyTheSharedLayer(t *testing.T) {
	path := writeLegacyAllowlist(t, `[
  {"agent_id": "hera", "signature": "Memory:write:MEMORY", "granted_at": "2026-10-01T10:00:00Z"},
  {"agent_id": "hera", "signature": "memory:write:USER", "granted_at": "2026-10-01T10:00:00Z"}
]
`)
	list, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	gate := NewGate(DenyAll, WithAllowlist(list), WithAgentID("hera"), WithMemoryView(memory.View{AgentID: "hera", ProjectID: 5}))
	approved := []string{
		`{"action":"add","scope":"shared","content":"x"}`,
		`{"action":"write","scope":"shared","file":"MEMORY","content":"x"}`,
		`{"action":"replace","scope":"shared","file":"USER","old_text":"a","new_text":"b"}`,
	}
	asked := []string{
		`{"action":"add","scope":"agent","content":"x"}`,
		`{"action":"add","scope":"project","content":"x"}`,
		// No scope falls back to the agent layer here.
		`{"action":"write","file":"MEMORY","content":"x"}`,
	}
	for _, in := range approved {
		if req, asks := gate.WouldAsk(memoryCall(in)); asks {
			t.Errorf("%s asks (%v) despite the legacy grant", in, req.Signatures)
		}
	}
	for _, in := range asked {
		if req, asks := gate.WouldAsk(memoryCall(in)); !asks {
			t.Errorf("%s approved (%v) by a legacy shared grant", in, req.Signatures)
		}
		if ok, _ := gate.Check(context.Background(), "s1", memoryCall(in)); ok {
			t.Errorf("%s ran without a decision", in)
		}
	}
}

// A new grant is stored in the new form and covers that layer only; a task's
// pre-approval in the old form still covers the shared layer.
func TestNewMemoryGrantIsPerLayer(t *testing.T) {
	asks := 0
	gate := NewGate(AskerFunc(func(context.Context, Request) (Decision, error) {
		asks++
		return DecisionSession, nil
	}), WithMemoryView(memory.View{AgentID: "hera", ProjectID: 5}))
	agentWrite := memoryCall(`{"action":"add","scope":"agent","content":"x"}`)
	if ok, _ := gate.Check(context.Background(), "s1", agentWrite); !ok {
		t.Fatal("denied")
	}
	if _, again := gate.WouldAsk(agentWrite); again {
		t.Fatal("session grant did not cover the same layer")
	}
	if _, again := gate.WouldAsk(memoryCall(`{"action":"remove","scope":"agent","old_text":"x"}`)); again {
		t.Fatal("the action entered the signature")
	}
	if _, again := gate.WouldAsk(memoryCall(`{"action":"add","scope":"shared","content":"x"}`)); !again {
		t.Fatal("an agent grant approved a shared write")
	}
	if grants := strings.Join(gate.SessionGrants(), ","); grants != "Memory:write:agent:MEMORY" {
		t.Fatalf("session grants = %s", grants)
	}

	pre := NewGate(DenyAll, WithPreApproved([]string{"Memory:write:MEMORY"}), WithMemoryView(memory.View{AgentID: "hera"}))
	if _, a := pre.WouldAsk(memoryCall(`{"action":"add","scope":"shared","content":"x"}`)); a {
		t.Fatal("old-form pre-approval does not cover the shared layer")
	}
	if _, a := pre.WouldAsk(memoryCall(`{"action":"add","scope":"agent","content":"x"}`)); !a {
		t.Fatal("old-form pre-approval covers the agent layer")
	}
}
