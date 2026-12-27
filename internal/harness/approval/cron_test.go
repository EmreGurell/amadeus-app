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

// H7.2b: CronCreate and CronDelete pass the gate of a chat that registers them
// without a card of their own (WithCronTool): CronCreate opens its card itself
// (ConfirmAs under CronRule), CronDelete has none.

func cronCall(name string) tools.Call {
	return tools.Call{ID: "c-" + name, Name: name, Input: json.RawMessage(`{"name":"x"}`)}
}

func TestCronToolsPassTheCronGateOnly(t *testing.T) {
	g := NewGate(AskerFunc(func(context.Context, Request) (Decision, error) {
		t.Fatal("the gate asked about a cron tool")
		return DecisionDeny, nil
	}), WithCronTool())
	for _, name := range []string{tools.ToolCronCreate, tools.ToolCronDelete, tools.ToolCronList} {
		if _, asks := g.WouldAsk(cronCall(name)); asks {
			t.Fatalf("%s would ask", name)
		}
		if ok, res := g.Check(context.Background(), "s", cronCall(name)); !ok {
			t.Fatalf("%s refused: %+v", name, res)
		}
	}
	// A gate of a session that does not register them: unknown write tools, as
	// any other one.
	for _, name := range []string{tools.ToolCronCreate, tools.ToolCronDelete} {
		if _, asks := NewGate(nil).WouldAsk(cronCall(name)); !asks {
			t.Fatalf("a gate without WithCronTool passes %s", name)
		}
	}
	// And the option does not open the goal tools.
	if _, asks := g.WouldAsk(goalCall(tools.ToolCreateGoal)); !asks {
		t.Fatal("WithCronTool passes CreateGoal")
	}
}

func TestCronCardAsksInEveryModeOverEveryStandingPermission(t *testing.T) {
	dir := t.TempDir()
	allow, err := LoadAllowlist(filepath.Join(dir, "allowlist.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, sig := range []string{tools.ToolCronCreate, tools.ToolCronCreate + ":*"} {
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
		}), WithApprovalMode(mode), WithAllowlist(allow), WithAudit(audit), WithCronTool(),
			WithPreApproved([]string{tools.ToolCronCreate, tools.ToolCronCreate + ":*"}))
		before := len(allow.List())
		for i := 0; i < 2; i++ {
			out := g.ConfirmAs(context.Background(), "s", CronRule, RiskWrite, cronCall(tools.ToolCronCreate), "Zamanlanmış iş: x")
			if !out.Allowed {
				t.Fatalf("mode %q, %d: %+v", mode, i, out)
			}
		}
		if len(asked) != 2 {
			t.Fatalf("mode %q: asked %d times, want a card each time", mode, len(asked))
		}
		if r := asked[0]; !OnceOnly(r) || r.Rule != CronRule || r.Tool != tools.ToolCronCreate || r.Summary != "Zamanlanmış iş: x" {
			t.Fatalf("mode %q: card %+v", mode, r)
		}
		if len(allow.List()) != before || len(g.SessionGrants()) != 0 {
			t.Fatalf("mode %q: always left something standing: %+v %v", mode, allow.List(), g.SessionGrants())
		}
	}
	lines := auditLines(t, audit)
	if len(lines) == 0 || lines[0].Rule != CronRule || !strings.Contains(lines[0].Reason, "once") {
		t.Fatalf("audit %+v", lines)
	}
}

func TestCronCardIsNotAnsweredByTheBroker(t *testing.T) {
	b := NewBroker()
	gate := NewGate(b, WithApprovalMode(agents.ApprovalModeFullAuto), WithCronTool())
	defer b.AttachChatGate("s", gate)()
	done := make(chan Outcome, 1)
	go func() {
		done <- gate.ConfirmAs(context.Background(), "s", CronRule, RiskWrite, cronCall(tools.ToolCronCreate), "x")
	}()
	p := waitForPending(t, b, 1)
	if err := b.Decide(p[0].ID, DecisionOnce); err != nil {
		t.Fatal(err)
	}
	if out := <-done; !out.Allowed || out.Decision != DecisionOnce {
		t.Fatalf("%+v", out)
	}
}
