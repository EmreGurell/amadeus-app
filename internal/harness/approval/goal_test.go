package approval

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

// H7.1a: the goal tools' own calls pass the gate without a card on a gate
// that knows them (WithGoalTool); the card the tools open themselves
// (Confirm) is once-only and answered by a person in every mode.

func goalCall(name string) tools.Call {
	return tools.Call{ID: "c-" + name, Name: name, Input: json.RawMessage(`{"objective":"x"}`)}
}

func TestGoalToolsPassTheGoalGate(t *testing.T) {
	g := NewGate(AskerFunc(func(context.Context, Request) (Decision, error) {
		t.Fatal("the gate asked about a goal tool")
		return DecisionDeny, nil
	}), WithGoalTool())
	for _, name := range []string{tools.ToolCreateGoal, tools.ToolGetGoal, tools.ToolUpdateGoal, tools.ToolSetGoalBudget} {
		if _, asks := g.WouldAsk(goalCall(name)); asks {
			t.Fatalf("%s would ask", name)
		}
		if ok, res := g.Check(context.Background(), "s", goalCall(name)); !ok {
			t.Fatalf("%s refused: %+v", name, res)
		}
	}
	// Off a gate that knows them they are unknown tools, as before.
	if _, asks := NewGate(nil).WouldAsk(goalCall(tools.ToolCreateGoal)); !asks {
		t.Fatal("a gate without WithGoalTool passes CreateGoal")
	}
}

// Acceptance 1: in full_auto, with a standing permission and an allow rule
// in place, the card still opens; "always" leaves no standing permission;
// the decision is in the audit.
func TestGoalConfirmAsksInEveryMode(t *testing.T) {
	dir := t.TempDir()
	allow, err := LoadAllowlist(filepath.Join(dir, "allowlist.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := allow.Grant("", tools.ToolCreateGoal, "önceden"); err != nil {
		t.Fatal(err)
	}
	if err := allow.Grant("", tools.ToolCreateGoal+":*", "önceden"); err != nil {
		t.Fatal(err)
	}
	audit := filepath.Join(dir, "approvals.jsonl")
	var asked []Request
	g := NewGate(AskerFunc(func(_ context.Context, r Request) (Decision, error) {
		asked = append(asked, r)
		return DecisionAlways, nil
	}), WithApprovalMode(agents.ApprovalModeFullAuto), WithAllowlist(allow), WithAudit(audit), WithGoalTool(),
		WithPreApproved([]string{tools.ToolCreateGoal, tools.ToolCreateGoal + ":*"}))
	before := len(allow.List())
	call := goalCall(tools.ToolCreateGoal)
	for i := 0; i < 2; i++ {
		out := g.Confirm(context.Background(), "s", call, "[hedef onayı] x")
		if !out.Allowed || out.Decision != DecisionAlways {
			t.Fatalf("confirm %d: %+v", i, out)
		}
	}
	if len(asked) != 2 {
		t.Fatalf("asked %d times, want a card each time", len(asked))
	}
	r := asked[0]
	if r.Tool != tools.ToolCreateGoal || r.Summary != "[hedef onayı] x" || !OnceOnly(r) || r.ID == "" || r.SessionID != "s" ||
		string(r.Input) != `{"objective":"x"}` {
		t.Fatalf("card %+v", r)
	}
	if len(allow.List()) != before {
		t.Fatalf("always left a standing permission: %+v", allow.List())
	}
	lines := auditLines(t, audit)
	if len(lines) != 2 || lines[0].Tool != tools.ToolCreateGoal || lines[0].Rule != GoalRule || lines[0].Decision != DecisionAlways ||
		!strings.Contains(lines[0].Reason, "once") {
		t.Fatalf("audit %+v", lines)
	}

	denied := NewGate(AskerFunc(func(context.Context, Request) (Decision, error) { return DecisionDeny, nil }), WithAudit(audit))
	if out := denied.Confirm(context.Background(), "s", call, "x"); out.Allowed || !out.Result.IsError {
		t.Fatalf("deny %+v", out)
	}
	if out := NewGate(nil).Confirm(context.Background(), "s", call, "x"); out.Allowed {
		t.Fatal("a gate nobody answers approved")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if out := g.Confirm(ctx, "s", call, "x"); out.Allowed {
		t.Fatal("a cancelled card approved")
	}
}

// A chat gate in full_auto attached to the broker answers its own approvals,
// never a goal card.
func TestGoalCardNotAnsweredByTheBroker(t *testing.T) {
	b := NewBroker()
	gate := NewGate(b, WithApprovalMode(agents.ApprovalModeFullAuto), WithGoalTool())
	defer b.AttachChatGate("s", gate)()
	done := make(chan Outcome, 1)
	go func() { done <- gate.Confirm(context.Background(), "s", goalCall(tools.ToolSetGoalBudget), "artır") }()
	p := waitForPending(t, b, 1)
	if err := b.Decide(p[0].ID, DecisionOnce); err != nil {
		t.Fatal(err)
	}
	if out := <-done; !out.Allowed || out.Decision != DecisionOnce {
		t.Fatalf("%+v", out)
	}
}

func TestGateNote(t *testing.T) {
	audit := filepath.Join(t.TempDir(), "approvals.jsonl")
	g := NewGate(nil, WithAudit(audit))
	g.Note("s", tools.ToolUpdateGoal, "Hedef tamamlandı: x | kanıt: 1) ok", "goal:complete")
	lines := auditLines(t, audit)
	if len(lines) != 1 || lines[0].Tool != tools.ToolUpdateGoal || lines[0].Reason != "goal:complete" ||
		lines[0].Decision != DecisionAuto || !strings.Contains(lines[0].Summary, "kanıt") || lines[0].SessionID != "s" {
		t.Fatalf("%+v", lines)
	}
}

func auditLines(t *testing.T, path string) []Record {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []Record
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}
