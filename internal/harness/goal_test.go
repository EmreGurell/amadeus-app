package harness

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// H7.1a: the goal tools under the plan lock, and the goal block a
// compaction's summary carries.

// Acceptance 7: with the plan lock shut, the three goal tools that write are
// refused with a pointer to the plan, before they run and in every mode;
// GetGoal reads.
func TestPlanLockRefusesGoalWrites(t *testing.T) {
	store, err := room.Open(filepath.Join(t.TempDir(), "rooms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.CreateSessionGoal(context.Background(), room.NewGoal{SessionID: "s1", Objective: "x", Source: room.GoalSourceModel, MaxTurns: 5}); err != nil {
		t.Fatal(err)
	}
	confirmed := 0
	host := &tools.GoalHost{Store: store, SessionID: "s1", Limits: room.DefaultGoalLimits(),
		Confirm: func(context.Context, tools.Call, string) (bool, string) { confirmed++; return true, "" }}
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeFullAuto} {
		t.Run(string(mode), func(t *testing.T) {
			reg := tools.NewRegistry()
			for _, tool := range tools.NewGoalTools(host) {
				reg.Register(tool)
			}
			gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
				t.Fatal("asked")
				return approval.DecisionDeny, nil
			}), approval.WithApprovalMode(mode), approval.WithGoalTool())
			calls := []ToolCall{
				toolCall("c", tools.ToolCreateGoal, `{"objective":"y"}`),
				toolCall("u", tools.ToolUpdateGoal, `{"status":"paused"}`),
				toolCall("b", tools.ToolSetGoalBudget, `{"max_turns":2}`),
				toolCall("g", tools.ToolGetGoal, `{}`),
			}
			p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: calls}}}
			l := newLoop(t, p, reg, WithGate(gate), WithPlanLock(&tools.PlanLock{}))
			var events []router.StreamEvent
			if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "planla"}, collect(&events)); err != nil {
				t.Fatal(err)
			}
			results := toolResults(events)
			for _, id := range []string{"c", "u", "b"} {
				if r := results[id]; !r.IsError || !strings.Contains(r.Output, "hedef plan onaylanana kadar") || !strings.Contains(r.Output, "GetGoal") {
					t.Fatalf("%s: %+v", id, r)
				}
			}
			if r := results["g"]; r.IsError || !strings.Contains(r.Output, `"status":"active"`) {
				t.Fatalf("GetGoal: %+v", r)
			}
			g, _, _ := store.SessionGoal(context.Background(), "s1")
			if g.Status != room.GoalActive || g.MaxTurns != 5 || confirmed != 0 {
				t.Fatalf("goal changed under the lock: %+v (confirmed %d)", g, confirmed)
			}
		})
	}
}

// Acceptance 9: the summary block ends with the goal block; a note that is
// empty (no goal) leaves the summary exactly as without the option.
func TestCompactionCarriesTheGoalBlock(t *testing.T) {
	compact := func(opts ...Option) string {
		reg, _ := bigRegistry(10, false)
		l := newLoop(t, &ctxProvider{}, reg, opts...)
		msgs := storedConversation(6, 2000, 200)
		res, err := l.Compact(context.Background(), CompactRequest{SessionID: "s1", Messages: msgs}, nil)
		if err != nil || res.Stage != "summary" || !res.Messages[0].Summary {
			t.Fatalf("compact = %+v, %v", res.Stage, err)
		}
		return res.Messages[0].Content
	}
	plain := compact()
	if got := compact(WithCompactNote(func(context.Context) string { return "" })); got != plain {
		t.Fatalf("an empty note changed the summary:\n%s\n---\n%s", plain, got)
	}
	block := "[Amadeus hedefi] durum: active\n<untrusted_objective>\nx\n</untrusted_objective>"
	got := compact(WithCompactNote(func(context.Context) string { return block }))
	if got != plain+"\n\n"+block {
		t.Fatalf("summary with the goal block:\n%s", got)
	}
}
