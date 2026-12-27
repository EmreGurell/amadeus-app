package harness

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// H7.2b: with the plan lock shut, CronCreate and CronDelete are refused with a
// pointer to the plan, before they run and in every mode; CronList reads.

type planRig struct {
	rules   []tools.AutomationRule
	created int
	deleted int
	cards   int
}

func (p *planRig) ListRules(context.Context) ([]tools.AutomationRule, error) { return p.rules, nil }
func (p *planRig) GetRule(context.Context, int) (tools.AutomationRule, error) {
	return tools.AutomationRule{}, tools.ErrAutomationNotFound
}
func (p *planRig) CreateRule(context.Context, tools.NewAutomation) (tools.AutomationRule, error) {
	p.created++
	return tools.AutomationRule{ID: 1}, nil
}
func (p *planRig) DeleteRule(context.Context, int) error { p.deleted++; return nil }

func TestPlanLockRefusesCronWrites(t *testing.T) {
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeFullAuto} {
		t.Run(string(mode), func(t *testing.T) {
			rig := &planRig{}
			host := &tools.AutomationHost{Backend: rig, SessionID: "s1", AgentID: "hera", Runner: "desktop", Timezone: "Europe/Istanbul", Person: true,
				Confirm: func(context.Context, tools.Call, string) (bool, string) { rig.cards++; return true, "" }}
			reg := tools.NewRegistry()
			for _, tool := range tools.NewCronTools(host) {
				reg.Register(tool)
			}
			gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
				t.Fatal("asked")
				return approval.DecisionDeny, nil
			}), approval.WithApprovalMode(mode), approval.WithCronTool())
			create, _ := json.Marshal(map[string]any{"name": "n", "prompt": "p", "schedule": map[string]any{"type": "daily", "at": "09:00"}})
			calls := []ToolCall{
				toolCall("c", tools.ToolCronCreate, string(create)),
				toolCall("d", tools.ToolCronDelete, `{"id":3}`),
				toolCall("l", tools.ToolCronList, `{}`),
			}
			p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: calls}}}
			l := newLoop(t, p, reg, WithGate(gate), WithPlanLock(&tools.PlanLock{}))
			var events []router.StreamEvent
			if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "planla"}, collect(&events)); err != nil {
				t.Fatal(err)
			}
			results := toolResults(events)
			for _, id := range []string{"c", "d"} {
				if r := results[id]; !r.IsError || !strings.Contains(r.Output, "plan modu açık") || !strings.Contains(r.Output, "ExitPlanMode") {
					t.Fatalf("%s: %+v", id, r)
				}
			}
			if r := results["l"]; r.IsError {
				t.Fatalf("CronList: %+v", r)
			}
			if rig.created != 0 || rig.deleted != 0 || rig.cards != 0 {
				t.Fatalf("something happened under the lock: %+v", rig)
			}
		})
	}
}
