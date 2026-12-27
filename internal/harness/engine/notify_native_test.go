package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// H7.3a, engine side: NotifyUser exists only where Request.Notices is set
// (the gateway's main chat: native, right before the goal tools; its bridge,
// right before the goal tools too), each Build or BuildBridge a turn of its
// own, and the gate lets it through without a card.

func noticeHost(sessionID string, clock *time.Time, published *[]tools.Notice) *tools.NoticeHost {
	return &tools.NoticeHost{SessionID: sessionID, Limiter: &tools.NoticeLimiter{},
		Now: func() time.Time { return *clock },
		Publish: func(_ context.Context, n tools.Notice) error {
			*published = append(*published, n)
			return nil
		}}
}

func TestNotifyUserOnlyWhereNoticesAreSet(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	wd := t.TempDir()
	now := time.Now()
	var published []tools.Notice
	host := noticeHost("chat-1", &now, &published)

	// Native main chat: right before the goal tools, which stay right before
	// the plan tools.
	native, err := d.Build(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: wd, Questioner: testQuestioner, PlanSwitch: true,
		Goals: &tools.GoalHost{SessionID: "chat-1"}, Notices: host})
	if err != nil {
		t.Fatal(err)
	}
	names := registryNames(native.Registry)
	n := len(names)
	if got := strings.Join(names[n-7:], ","); got != "NotifyUser,CreateGoal,GetGoal,UpdateGoal,SetGoalBudget,EnterPlanMode,ExitPlanMode" {
		t.Fatalf("last native tools %s", got)
	}
	// The definition is the same with any host (N4).
	other, err := d.Build(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: wd, Questioner: testQuestioner, PlanSwitch: true,
		Goals: &tools.GoalHost{SessionID: "chat-1"}, Notices: &tools.NoticeHost{SessionID: "chat-1"}})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(mustJSON(t, native.Registry.Schemas()), mustJSON(t, other.Registry.Schemas())) {
		t.Fatal("the notice host changed the tool definitions")
	}

	// The main chat's bridge: right before its goal tools, which stay last;
	// the rest of the list is the bridge's as it was.
	bridge, err := d.BuildBridge(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: wd, Questioner: testQuestioner,
		Goals: &tools.GoalHost{SessionID: "chat-1"}, Notices: host})
	if err != nil {
		t.Fatal(err)
	}
	names = registryNames(bridge.Registry)
	n = len(names)
	if got := strings.Join(names[n-5:], ","); got != "NotifyUser,CreateGoal,GetGoal,UpdateGoal,SetGoalBudget" {
		t.Fatalf("last bridge tools %s", got)
	}
	plain, err := d.BuildBridge(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: wd, Questioner: testQuestioner})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(registryNames(plain.Registry), ",") != strings.Join(names[:n-5], ",") {
		t.Fatal("NotifyUser changed the bridge's other tools")
	}

	// Every other session: a request without Notices (a group room's, a loop's,
	// queued turns of no room, the raw /v1/mcp endpoint, amadeus chat) has none.
	headless, err := d.Build(Request{SessionID: "q1", AgentID: "hera", WorkDir: wd, PlanSwitch: true, Goals: &tools.GoalHost{SessionID: "q1"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []*tools.Registry{headless.Registry, plain.Registry} {
		if _, ok := r.Get(tools.ToolNotifyUser); ok {
			t.Fatal("a session without Notices has NotifyUser")
		}
	}
}

// Each Build is a turn: five notices in one, the sixth refused; the next
// Build has its five again. The gate never asks, in any mode, and the call
// goes through the registry like any other.
func TestNotifyUserTurnsAndGate(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	d.Asker = approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		t.Fatal("NotifyUser asked")
		return approval.DecisionDeny, nil
	})
	now := time.Now()
	var published []tools.Notice
	host := noticeHost("chat-1", &now, &published)
	call := tools.Call{ID: "c", Name: tools.ToolNotifyUser, Input: json.RawMessage(`{"message":"adım bitti"}`)}
	for _, mode := range []agents.ApprovalMode{"", agents.ApprovalModeAsk, agents.ApprovalModeFullAuto} {
		built, err := d.Build(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: t.TempDir(), ApprovalMode: mode, PlanSwitch: true, Notices: host})
		if err != nil {
			t.Fatal(err)
		}
		if _, ask := built.Gate.WouldAsk(call); ask {
			t.Fatalf("%q: the gate would ask", mode)
		}
		for i := 0; i < tools.NoticeTurnMax; i++ {
			if out := built.Gate.Evaluate(context.Background(), "chat-1", "a", call); !out.Allowed {
				t.Fatalf("%q: gate %+v", mode, out)
			}
			if res := built.Registry.Dispatch(context.Background(), call); res.IsError {
				t.Fatalf("%q notice %d: %+v", mode, i+1, res)
			}
			now = now.Add(tools.NoticeMinGap)
		}
		if res := built.Registry.Dispatch(context.Background(), call); !res.IsError || !strings.Contains(res.Output, "bu turda en çok 5") {
			t.Fatalf("%q sixth: %+v", mode, res)
		}
		// Past the hour's ceiling of the three turns' fifteen: a new hour.
		now = now.Add(time.Hour)
	}
	if len(published) != 3*tools.NoticeTurnMax {
		t.Fatalf("published %d", len(published))
	}
}
