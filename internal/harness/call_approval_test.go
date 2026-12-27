package harness

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// approvalProbe records the gate's conclusion it finds on its call's context.
type approvalProbe struct {
	name     string
	parallel bool
	mu       *sync.Mutex
	seen     map[string]tools.CallApproval
}

func (p *approvalProbe) Name() string { return p.name }
func (p *approvalProbe) Schema() tools.Schema {
	return tools.Schema{Name: p.name, Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (p *approvalProbe) ParallelSafe() bool { return p.parallel }
func (p *approvalProbe) Execute(ctx context.Context, _ json.RawMessage) tools.Result {
	a, ok := tools.CallApprovalFrom(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	if ok {
		p.seen[tools.ToolCallID(ctx)] = a
	}
	return tools.Ok("ok")
}

// H3.6h: a call the gate let through carries the gate's approval id and
// decision to its tool, on the sequential path, in a parallel batch and when
// a parked call is answered; a loop with no gate gives none.
func TestCallApprovalReachesTheTool(t *testing.T) {
	mu := &sync.Mutex{}
	seen := map[string]tools.CallApproval{}
	reg := tools.NewRegistry()
	reg.Register(&approvalProbe{name: "Probe", mu: mu, seen: seen})
	reg.Register(&approvalProbe{name: "ParProbe", parallel: true, mu: mu, seen: seen})
	ask := func(id string) approval.Decision {
		if id == "" {
			return approval.DecisionDeny
		}
		return approval.DecisionSession
	}
	gate := approval.NewGate(approval.AskerFunc(func(_ context.Context, r approval.Request) (approval.Decision, error) {
		return ask(r.ID), nil
	}), approval.WithExternalClassifier(approval.ExternalClassifierFunc(func(call tools.Call) (approval.Request, bool) {
		if call.Name != "Probe" {
			return approval.Request{Tool: call.Name}, true // needs no approval
		}
		return approval.Request{Tool: call.Name, Risk: approval.RiskExternal, Signatures: []string{"mcp_exact:x"}}, true
	})))
	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("seq", "Probe", `{}`), toolCall("p1", "ParProbe", `{}`), toolCall("p2", "ParProbe", `{}`)}},
		{StopReason: StopEndTurn, Content: "bitti"},
	}}
	l := newLoop(t, p, reg, WithGate(gate))
	var events []router.StreamEvent
	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", AgentID: "a1", Prompt: "dene"}, collect(&events)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if a := seen["seq"]; a.ID == "" || a.Decision != string(approval.DecisionSession) || !a.External {
		t.Fatalf("sequential call saw %+v", a)
	}
	for _, id := range []string{"p1", "p2"} {
		if a := seen[id]; a.ID == "" || a.Decision != string(approval.DecisionAuto) || !a.External {
			t.Fatalf("batch call %s saw %+v", id, a)
		}
	}
	mu.Unlock()

	// An answer given to a parked call.
	res := l.executeDecided(context.Background(), ResumeRequest{
		RunRequest: RunRequest{SessionID: "s1"}, Call: toolCall("parked", "Probe", `{}`),
		Request:  approval.Request{ID: "ap-parked", Tool: "Probe", Risk: approval.RiskExternal, Signatures: []string{"mcp_exact:y"}},
		Decision: approval.DecisionOnce,
	}, func(router.StreamEvent) {})
	if res.IsError {
		t.Fatalf("parked call %+v", res)
	}
	mu.Lock()
	if a := seen["parked"]; a.ID != "ap-parked" || a.Decision != string(approval.DecisionOnce) || !a.External {
		t.Fatalf("parked call saw %+v", a)
	}
	mu.Unlock()

	// H3.6h fix 1: a gate with no external classifier classifies the call as
	// a native (unknown) tool; the context says so (External false), which
	// the external MCP adapter refuses.
	plainGate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		return approval.DecisionOnce, nil
	}))
	plain := newLoop(t, &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("native", "Probe", `{}`)}},
		{StopReason: StopEndTurn, Content: "bitti"},
	}}, reg, WithGate(plainGate))
	if _, err := plain.Run(context.Background(), RunRequest{SessionID: "s3", Prompt: "dene"}, collect(&events)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if a, ok := seen["native"]; !ok || a.External {
		t.Fatalf("natively classified call saw %+v (%v)", a, ok)
	}
	mu.Unlock()

	// No gate, no approval on the context.
	bare := newLoop(t, &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("nogate", "Probe", `{}`)}},
		{StopReason: StopEndTurn, Content: "bitti"},
	}}, reg)
	if _, err := bare.Run(context.Background(), RunRequest{SessionID: "s2", Prompt: "dene"}, collect(&events)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if _, ok := seen["nogate"]; ok {
		t.Fatal("a call with no gate carried an approval")
	}
}
