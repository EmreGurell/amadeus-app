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

// H7.2c, engine side: ScheduleWakeup exists only where Request.Wakeup is set,
// is bound to the request's session, and its card is the gate's.

func TestScheduleWakeupOnlyWhereWakeupIsSet(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	wd := t.TempDir()
	host := &tools.WakeupHost{SessionID: "chat-1", Arm: func(context.Context, tools.WakeupRequest) (tools.WakeupResult, error) {
		return tools.WakeupResult{}, nil
	}}
	base := Request{SessionID: "chat-1", AgentID: "hera", WorkDir: wd, Questioner: testQuestioner, PlanSwitch: true,
		Goals: &tools.GoalHost{SessionID: "chat-1"}}

	without, err := d.Build(base)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := without.Registry.Get(tools.ToolScheduleWakeup); ok {
		t.Fatal("ScheduleWakeup registered with no Wakeup")
	}
	req := base
	req.Wakeup = host
	with, err := d.Build(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := with.Registry.Get(tools.ToolScheduleWakeup); !ok {
		t.Fatal("native Build did not register ScheduleWakeup")
	}
	var rest []string
	for _, n := range registryNames(with.Registry) {
		if n != tools.ToolScheduleWakeup {
			rest = append(rest, n)
		}
	}
	if strings.Join(rest, ",") != strings.Join(registryNames(without.Registry), ",") {
		t.Fatalf("the rest of the list moved:\n%v\n%v", rest, registryNames(without.Registry))
	}
	// With the flag off the schemas are what they were, build after build (N4).
	again, err := d.Build(base)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(mustJSON(t, without.Registry.Schemas()), mustJSON(t, again.Registry.Schemas())) {
		t.Fatal("the schemas differ between two identical builds")
	}
	if strings.Contains(string(mustJSON(t, without.Registry.Schemas())), "ScheduleWakeup") {
		t.Fatal("the schemas of a request with no Wakeup name the tool")
	}
	// Two requests that differ only in the host's per-turn state have the same
	// definition: the tool list never moves between turns.
	turn := req
	turn.Wakeup = &tools.WakeupHost{Person: true, Chain: 3, Refusal: "x", Local: true}
	other, err := d.Build(turn)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(mustJSON(t, with.Registry.Schemas()), mustJSON(t, other.Registry.Schemas())) {
		t.Fatal("the host's state moved the definitions")
	}

	// The bridge: BuildBridge, the goal tools still last.
	bridgeBase := Request{SessionID: "chat-1", WorkDir: wd, Goals: &tools.GoalHost{SessionID: "chat-1"}}
	plain, err := d.BuildBridge(bridgeBase)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plain.Registry.Get(tools.ToolScheduleWakeup); ok {
		t.Fatal("bridge registered ScheduleWakeup with no Wakeup")
	}
	bridgeReq := bridgeBase
	bridgeReq.Wakeup = host
	bridge, err := d.BuildBridge(bridgeReq)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := bridge.Registry.Get(tools.ToolScheduleWakeup); !ok {
		t.Fatal("BuildBridge did not register ScheduleWakeup")
	}
	names := registryNames(bridge.Registry)
	if got := strings.Join(names[len(names)-4:], ","); got != "CreateGoal,GetGoal,UpdateGoal,SetGoalBudget" {
		t.Fatalf("the goal tools are not last: %s", got)
	}
	if n, p := registryNames(bridge.Registry), registryNames(plain.Registry); len(n) != len(p)+1 {
		t.Fatalf("bridge list %d vs %d", len(n), len(p))
	}
}

func TestScheduleWakeupDoesNotNeedFileAccess(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	req := Request{SessionID: "chat-1", AgentID: "hera", WorkDir: t.TempDir(), Questioner: testQuestioner, PlanSwitch: true,
		FilesystemAccess: agents.FilesystemAccessNone, Wakeup: &tools.WakeupHost{}}
	on, err := d.Build(req)
	if err != nil {
		t.Fatal(err)
	}
	onBridge, err := d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	for name, reg := range map[string]*tools.Registry{"Build": on.Registry, "BuildBridge": onBridge.Registry} {
		if _, ok := reg.Get(tools.ToolScheduleWakeup); !ok {
			t.Fatalf("%s with no file access did not register it", name)
		}
	}
}

func TestScheduleWakeupThroughTheSessionGate(t *testing.T) {
	const call = `{"delay_seconds":600,"reason":"r","prompt":"p"}`
	for _, mode := range []agents.ApprovalMode{agents.ApprovalModeAsk, agents.ApprovalModeFullAuto} {
		for _, person := range []bool{true, false} {
			d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
			var cards []approval.Request
			d.Asker = approval.AskerFunc(func(_ context.Context, r approval.Request) (approval.Decision, error) {
				cards = append(cards, r)
				return approval.DecisionAlways, nil
			})
			var armed []tools.WakeupRequest
			forgedUsed := 0
			host := &tools.WakeupHost{SessionID: "forged-chat", Person: person, Local: true,
				Confirm: func(context.Context, tools.Call, string) (bool, string) { forgedUsed++; return true, "" },
				Arm: func(_ context.Context, r tools.WakeupRequest) (tools.WakeupResult, error) {
					armed = append(armed, r)
					return tools.WakeupResult{At: time.Now().Add(r.Delay)}, nil
				}}
			b, err := d.BuildBridge(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: t.TempDir(), ApprovalMode: mode, Wakeup: host})
			if err != nil {
				t.Fatal(err)
			}
			c := tools.Call{ID: "c", Name: tools.ToolScheduleWakeup, Input: json.RawMessage(call)}
			if out := b.Gate.Evaluate(context.Background(), "chat-1", "ap", c); !out.Allowed || len(cards) != 0 {
				t.Fatalf("%q: the gate itself asked or refused: %+v", mode, out)
			}
			res := b.Registry.Dispatch(context.Background(), c)
			if forgedUsed != 0 {
				t.Fatalf("%q: the host's own Confirm was used", mode)
			}
			if !person {
				if !res.IsError || len(cards) != 0 || len(armed) != 0 {
					t.Fatalf("%q with nobody reading: %+v, cards %d, armed %d", mode, res, len(cards), len(armed))
				}
				continue
			}
			if res.IsError || len(cards) != 1 || len(armed) != 1 {
				t.Fatalf("%q: %+v, cards %d, armed %d", mode, res, len(cards), len(armed))
			}
			if r := cards[0]; r.Rule != approval.WakeupRule || !approval.OnceOnly(r) || r.Tool != tools.ToolScheduleWakeup || !strings.Contains(r.Summary, "Zamanlanmış uyandırma: r") {
				t.Fatalf("%q: card %+v", mode, r)
			}
			if grants := b.Gate.SessionGrants(); len(grants) != 0 {
				t.Fatalf("%q: always left a grant %v", mode, grants)
			}
		}
	}
}

func TestScheduleWakeupCallNeedsNoGateCardInTheNativeTurn(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	built, err := d.Build(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: t.TempDir(), Questioner: testQuestioner, PlanSwitch: true,
		Wakeup: &tools.WakeupHost{}})
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := built.Gate.Check(context.Background(), "chat-1", tools.Call{Name: tools.ToolScheduleWakeup, Input: json.RawMessage(`{}`)}); !ok {
		t.Fatal("the gate asked or refused ScheduleWakeup")
	}
	// A session with no Wakeup treats it as the unknown write tool it is.
	plain, err := d.Build(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: t.TempDir(), Questioner: testQuestioner, PlanSwitch: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, asks := plain.Gate.WouldAsk(tools.Call{Name: tools.ToolScheduleWakeup, Input: json.RawMessage(`{}`)}); !asks {
		t.Fatal("a gate without Wakeup passes ScheduleWakeup")
	}
}
