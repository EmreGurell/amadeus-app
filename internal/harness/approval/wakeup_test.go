package approval

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

// H7.2c: ScheduleWakeup passes the gate of a chat that registers it without a
// card of its own (WithWakeupTool); the tool opens its card itself (ConfirmAs
// under WakeupRule).

func wakeCall() tools.Call {
	return tools.Call{ID: "c-wake", Name: tools.ToolScheduleWakeup, Input: json.RawMessage(`{"delay_seconds":600}`)}
}

func TestScheduleWakeupPassesOnlyAGateThatRegistersIt(t *testing.T) {
	g := NewGate(AskerFunc(func(context.Context, Request) (Decision, error) {
		t.Fatal("the gate asked about ScheduleWakeup")
		return DecisionDeny, nil
	}), WithWakeupTool())
	if _, asks := g.WouldAsk(wakeCall()); asks {
		t.Fatal("it would ask")
	}
	if ok, res := g.Check(context.Background(), "s", wakeCall()); !ok {
		t.Fatalf("refused: %+v", res)
	}
	// A gate of a session that does not register it: an unknown write tool.
	if _, asks := NewGate(nil).WouldAsk(wakeCall()); !asks {
		t.Fatal("a gate without WithWakeupTool passes ScheduleWakeup")
	}
	// The cron option and the goal option do not open it, nor it them.
	if _, asks := NewGate(nil, WithCronTool(), WithGoalTool()).WouldAsk(wakeCall()); !asks {
		t.Fatal("WithCronTool or WithGoalTool pass ScheduleWakeup")
	}
	if _, asks := g.WouldAsk(cronCall(tools.ToolCronCreate)); !asks {
		t.Fatal("WithWakeupTool passes CronCreate")
	}
	if _, asks := g.WouldAsk(goalCall(tools.ToolCreateGoal)); !asks {
		t.Fatal("WithWakeupTool passes CreateGoal")
	}
}

func TestWakeupCardAsksInEveryModeOverEveryStandingPermission(t *testing.T) {
	dir := t.TempDir()
	allow, err := LoadAllowlist(filepath.Join(dir, "allowlist.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, sig := range []string{tools.ToolScheduleWakeup, tools.ToolScheduleWakeup + ":*"} {
		if err := allow.Grant("", sig, "önceden"); err != nil {
			t.Fatal(err)
		}
	}
	audit := filepath.Join(dir, "approvals.jsonl")
	for _, mode := range []agents.ApprovalMode{"", agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto} {
		var asked []Request
		g := NewGate(AskerFunc(func(_ context.Context, r Request) (Decision, error) {
			asked = append(asked, r)
			return DecisionAlways, nil
		}), WithApprovalMode(mode), WithAllowlist(allow), WithAudit(audit), WithWakeupTool(),
			WithPreApproved([]string{tools.ToolScheduleWakeup, tools.ToolScheduleWakeup + ":*"}))
		before := len(allow.List())
		for i := 0; i < 2; i++ {
			out := g.ConfirmAs(context.Background(), "s", WakeupRule, RiskWrite, wakeCall(), "Zamanlanmış uyandırma: x")
			if !out.Allowed {
				t.Fatalf("mode %q, %d: %+v", mode, i, out)
			}
		}
		if len(asked) != 2 {
			t.Fatalf("mode %q: asked %d times, want a card each time", mode, len(asked))
		}
		if r := asked[0]; !OnceOnly(r) || r.Rule != WakeupRule || r.Tool != tools.ToolScheduleWakeup {
			t.Fatalf("mode %q: card %+v", mode, r)
		}
		if len(allow.List()) != before || len(g.SessionGrants()) != 0 {
			t.Fatalf("mode %q: always left something standing: %+v %v", mode, allow.List(), g.SessionGrants())
		}
	}
	lines := auditLines(t, audit)
	if len(lines) == 0 || lines[0].Rule != WakeupRule || !strings.Contains(lines[0].Reason, "once") {
		t.Fatalf("audit %+v", lines)
	}
}

func TestWakeupCardIsNotAnsweredByTheBroker(t *testing.T) {
	b := NewBroker()
	gate := NewGate(b, WithApprovalMode(agents.ApprovalModeFullAuto), WithWakeupTool())
	defer b.AttachChatGate("s", gate)()
	done := make(chan Outcome, 1)
	go func() {
		done <- gate.ConfirmAs(context.Background(), "s", WakeupRule, RiskWrite, wakeCall(), "x")
	}()
	p := waitForPending(t, b, 1)
	if err := b.Decide(p[0].ID, DecisionOnce); err != nil {
		t.Fatal(err)
	}
	if out := <-done; !out.Allowed || out.Decision != DecisionOnce {
		t.Fatalf("%+v", out)
	}
}
