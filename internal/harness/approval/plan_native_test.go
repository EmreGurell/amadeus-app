package approval

import (
	"context"
	"encoding/json"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

// H3.6g: the native ExitPlanMode tool is the plan card's own tool name. It
// asks no approval of its own only on a Gate built for a plan-mode turn
// (WithPlanTool); on every other Gate it is an unknown tool and asks like one,
// as before the native plan mode existed. Its card is answered by the person
// only.

func TestExitPlanModeNeedsNoApprovalOnPlanGate(t *testing.T) {
	if ToolExitPlanMode != tools.ToolExitPlanMode {
		t.Fatalf("plan card tool %q, native tool %q", ToolExitPlanMode, tools.ToolExitPlanMode)
	}
	call := tools.Call{ID: "c", Name: tools.ToolExitPlanMode, Input: json.RawMessage(`{"plan":"x"}`)}
	g := NewGate(AskerFunc(func(context.Context, Request) (Decision, error) {
		t.Fatal("the gate asked about a plan")
		return DecisionDeny, nil
	}), WithPlanTool())
	if req, asks := g.WouldAsk(call); asks || req.NeedsApproval() {
		t.Fatalf("ExitPlanMode on the plan gate classified as %+v (asks %v)", req, asks)
	}
	if ok, _ := g.Check(context.Background(), "s", call); !ok {
		t.Fatal("gate refused ExitPlanMode")
	}
}

// Off a plan-mode turn the name gets exactly what an unknown tool gets: the
// same classification, a card in ask mode, full_auto's own answer otherwise.
func TestExitPlanModeIsUnknownOffPlanGate(t *testing.T) {
	call := tools.Call{ID: "c", Name: tools.ToolExitPlanMode, Input: json.RawMessage(`{"plan":"x"}`)}
	unknown := tools.Call{ID: "c", Name: "SomeUnknownTool", Input: json.RawMessage(`{"plan":"x"}`)}
	req, want := Classify(call), Classify(unknown)
	if !req.NeedsApproval() || req.Risk != want.Risk || req.Summary != want.Summary ||
		len(req.Signatures) != 1 || req.Signatures[0] != tools.ToolExitPlanMode+":*" {
		t.Fatalf("ExitPlanMode classified as %+v, an unknown tool as %+v", req, want)
	}
	asked := 0
	g := NewGate(AskerFunc(func(_ context.Context, r Request) (Decision, error) {
		asked++
		if r.Tool != tools.ToolExitPlanMode || r.Risk != RiskWrite {
			t.Fatalf("asked %+v", r)
		}
		return DecisionDeny, nil
	}))
	if _, asks := g.WouldAsk(call); !asks {
		t.Fatal("a Gate without WithPlanTool would not ask about ExitPlanMode")
	}
	if ok, _ := g.Check(context.Background(), "s", call); ok || asked != 1 {
		t.Fatalf("ExitPlanMode off the plan gate: allowed %v, asked %d", ok, asked)
	}
	gotOK, gotRes := NewGate(nil, WithApprovalMode(agents.ApprovalModeFullAuto)).Check(context.Background(), "s", call)
	wantOK, wantRes := NewGate(nil, WithApprovalMode(agents.ApprovalModeFullAuto)).Check(context.Background(), "s", unknown)
	if gotOK != wantOK || gotRes.IsError != wantRes.IsError || gotRes.Output != wantRes.Output {
		t.Fatalf("full_auto: ExitPlanMode %v %+v, unknown tool %v %+v", gotOK, gotRes, wantOK, wantRes)
	}
}

// A chat gate in full_auto answers its own approvals, never a plan; the wait
// pauses the session's turn budget like any other approval.
func TestPlanCardNotAnsweredByFullAuto(t *testing.T) {
	b := NewBroker()
	gate := NewGate(b, WithApprovalMode(agents.ApprovalModeFullAuto))
	defer b.AttachChatGate("s", gate)()
	budget := &trackedBudget{}
	defer b.AttachBudget("s", budget)()
	done := make(chan PlanReply, 1)
	go func() {
		reply, _ := b.AskPlan(context.Background(), Request{ID: "plan-1", SessionID: "s", Tool: ToolExitPlanMode, Input: json.RawMessage(`{"plan":"x"}`)})
		done <- reply
	}()
	waitForPending(t, b, 1)
	budget.mu.Lock()
	p, r := budget.pauses, budget.resumes
	budget.mu.Unlock()
	if p != 1 || r != 0 {
		t.Fatalf("budget during the plan wait %d/%d", p, r)
	}
	if err := b.DecideWith("plan-1", DecisionOnce, PlanReply{Mode: PlanModeAcceptEdits}); err != nil {
		t.Fatal(err)
	}
	if reply := <-done; reply.Decision != DecisionOnce || reply.Mode != PlanModeAcceptEdits {
		t.Fatalf("reply %+v", reply)
	}
	budget.mu.Lock()
	defer budget.mu.Unlock()
	if budget.resumes != 1 {
		t.Fatal("budget not resumed")
	}
}
