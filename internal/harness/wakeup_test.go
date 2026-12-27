package harness

import (
	"context"
	"strings"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// H7.2c: with the plan lock shut, ScheduleWakeup is refused with a pointer to
// the plan, before it runs and in every mode.

func TestPlanLockRefusesScheduleWakeup(t *testing.T) {
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeFullAuto} {
		t.Run(string(mode), func(t *testing.T) {
			armed, cards := 0, 0
			host := &tools.WakeupHost{SessionID: "s1", Person: true,
				Confirm: func(context.Context, tools.Call, string) (bool, string) { cards++; return true, "" },
				Arm: func(context.Context, tools.WakeupRequest) (tools.WakeupResult, error) {
					armed++
					return tools.WakeupResult{At: time.Now()}, nil
				}}
			reg := tools.NewRegistry()
			reg.Register(tools.NewScheduleWakeup(host))
			gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
				t.Fatal("asked")
				return approval.DecisionDeny, nil
			}), approval.WithApprovalMode(mode), approval.WithWakeupTool())
			calls := []ToolCall{toolCall("w", tools.ToolScheduleWakeup, `{"delay_seconds":600,"reason":"r","prompt":"p"}`)}
			p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: calls}}}
			l := newLoop(t, p, reg, WithGate(gate), WithPlanLock(&tools.PlanLock{}))
			var events []router.StreamEvent
			if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "planla"}, collect(&events)); err != nil {
				t.Fatal(err)
			}
			r := toolResults(events)["w"]
			if !r.IsError || !strings.Contains(r.Output, "plan modu açık") || !strings.Contains(r.Output, "ExitPlanMode") {
				t.Fatalf("%+v", r)
			}
			if armed != 0 || cards != 0 {
				t.Fatalf("something happened under the lock: armed %d cards %d", armed, cards)
			}
		})
	}
}
