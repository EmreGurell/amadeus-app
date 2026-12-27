package harness

import (
	"context"
	"slices"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// H5.1f acceptance 1: the model enters plan mode itself (EnterPlanMode) and
// the rest of the turn is a plan-mode turn: a write after it - in the same
// response and in the next - is refused before the gate, a read-only Bash
// command goes on to the ordinary gate (a card in ask, none in full_auto),
// and the entry itself raises no card in any mode. The receipt keeps the
// entry, with its reason, and the refused writes as plan_locked.
func TestEnterPlanModeLocksTheRestOfTheTurn(t *testing.T) {
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		t.Run(string(mode), func(t *testing.T) {
			var asked []string
			gate := approval.NewGate(approval.AskerFunc(func(_ context.Context, req approval.Request) (approval.Decision, error) {
				asked = append(asked, req.Tool+":"+req.Summary)
				return approval.DecisionOnce, nil
			}), approval.WithApprovalMode(mode), approval.WithWorkdir(t.TempDir()), approval.WithPlanTool())
			reg, byName := tierRegistry()
			lock := tools.NewPlanLockOff()
			var reasons []string
			reg.Register(tools.NewEnterPlanMode(lock, func(_ context.Context, reason string) error { reasons = append(reasons, reason); return nil }))
			p := &scriptedProvider{turns: []ProviderResult{
				{StopReason: StopToolUse, ToolCalls: []ToolCall{
					toolCall("enter", tools.ToolEnterPlanMode, `{"reason":"geniş değişiklik"}`),
					toolCall("w1", tools.ToolWrite, `{"path":"a.txt","content":"x"}`),
				}},
				{StopReason: StopToolUse, ToolCalls: []ToolCall{
					bashCall("status", "git status"),
					toolCall("w2", tools.ToolWrite, `{"path":"b.txt","content":"x"}`),
					toolCall("again", tools.ToolEnterPlanMode, `{}`),
				}},
			}}
			dir := t.TempDir()
			l := newLoop(t, p, reg, WithGate(gate), WithPlanLock(lock), WithReceipts(receipt.NewWriter(dir)))
			var events []router.StreamEvent
			if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "değiştir"}, collect(&events)); err != nil {
				t.Fatal(err)
			}
			// Only the read-only command reaches the gate: a card in ask; in
			// auto_risky and full_auto the mode passes it.
			want := []string(nil)
			if mode == agents.ApprovalModeAsk {
				want = []string{"Bash:git status"}
			}
			if !slices.Equal(asked, want) {
				t.Fatalf("asked %v, want %v", asked, want)
			}
			for _, a := range asked {
				if strings.HasPrefix(a, tools.ToolEnterPlanMode) || strings.HasPrefix(a, tools.ToolWrite) {
					t.Fatalf("card for %s", a)
				}
			}
			if !lock.Locked() || len(reasons) != 1 || reasons[0] != "geniş değişiklik" {
				t.Fatalf("locked=%v reasons=%v", lock.Locked(), reasons)
			}
			if byName[tools.ToolWrite].count() != 0 {
				t.Fatal("a write ran after EnterPlanMode")
			}
			results := toolResults(events)
			if r := results["enter"]; r.IsError || !strings.Contains(r.Output, "Plan moduna geçildi") {
				t.Fatalf("enter %+v", r)
			}
			if r := results["again"]; r.IsError || !strings.Contains(r.Output, "zaten plan modundasın") {
				t.Fatalf("again %+v", r)
			}
			for _, id := range []string{"w1", "w2"} {
				if r := results[id]; !r.IsError || !strings.Contains(r.Output, "plan modu açık") {
					t.Fatalf("%s: %+v", id, r)
				}
			}
			decisions := map[string]string{}
			for _, rec := range readReceipts(t, dir) {
				if rec.Result == receipt.ResultToolCall {
					decisions[rec.ToolName+" "+rec.ToolInput] = rec.ToolDecision
				}
			}
			entry := decisions[tools.ToolEnterPlanMode+` {"reason":"geniş değişiklik"}`]
			if entry == "" || entry == DecisionPlanLocked {
				t.Fatalf("entry receipt %q in %v", entry, decisions)
			}
			if decisions[tools.ToolWrite+` {"path":"a.txt","content":"x"}`] != DecisionPlanLocked {
				t.Fatalf("write receipt %v", decisions)
			}
		})
	}
}

// H5.1f acceptance 9: a lock that starts off and is never entered changes no
// decision: the same cards as a turn with no lock at all, the same results,
// and a Bash call keeps its timeout handoff.
func TestPlanLockOffChangesNothing(t *testing.T) {
	run := func(t *testing.T, mode agents.ApprovalMode, lock *tools.PlanLock) ([]string, map[string]router.StreamEvent, []bool) {
		var asked []string
		gate := approval.NewGate(approval.AskerFunc(func(_ context.Context, req approval.Request) (approval.Decision, error) {
			asked = append(asked, req.Tool+":"+req.Summary)
			return approval.DecisionOnce, nil
		}), approval.WithApprovalMode(mode), approval.WithWorkdir(t.TempDir()), approval.WithPlanTool())
		reg := tools.NewRegistry()
		for _, name := range []string{tools.ToolWrite, tools.ToolMemory} {
			reg.Register(&tierTool{planTool{echoTool: echoTool{name: name}}, tools.TierWrite})
		}
		shell := &handoffShell{fakeShell: fakeShell{planTool{echoTool: echoTool{name: tools.ToolBash}}}}
		reg.Register(shell)
		reg.Register(tools.NewExitPlanMode(tools.PlanApproverFunc(nil), lock))
		p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("w", tools.ToolWrite, `{"path":"a.txt","content":"x"}`),
			bashCall("touch", "touch f"),
			bashCall("status", "git status"),
			toolCall("m", tools.ToolMemory, `{"action":"add","target":"memory","content":"x"}`),
		}}}}
		opts := []Option{WithGate(gate)}
		if lock != nil {
			opts = append(opts, WithPlanLock(lock))
		}
		l := newLoop(t, p, reg, opts...)
		var events []router.StreamEvent
		if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "yap"}, collect(&events)); err != nil {
			t.Fatal(err)
		}
		return asked, toolResults(events), shell.handoff
	}
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		t.Run(string(mode), func(t *testing.T) {
			askedA, resA, handA := run(t, mode, nil)
			askedB, resB, handB := run(t, mode, tools.NewPlanLockOff())
			if !slices.Equal(askedA, askedB) || !slices.Equal(handA, handB) {
				t.Fatalf("asked %v vs %v, handoff %v vs %v", askedA, askedB, handA, handB)
			}
			for id, a := range resA {
				if b := resB[id]; a.IsError != b.IsError || a.Output != b.Output {
					t.Fatalf("%s: %+v vs %+v", id, a, b)
				}
			}
		})
	}
}
