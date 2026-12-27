package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/tools"
)

// H7.1a, engine side: the goal tools exist only where Request.Goals is set
// (the gateway's main chat: native, right before the plan tools; its bridge,
// last, H7.1d-1); the card is bound to the session's gate only with a person.

func goalStore(t *testing.T) *room.Store {
	t.Helper()
	s, err := room.Open(filepath.Join(t.TempDir(), "rooms.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestGoalToolsOnlyInTheMainChat(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	store := goalStore(t)
	wd := t.TempDir()
	goalNames := []string{tools.ToolCreateGoal, tools.ToolGetGoal, tools.ToolUpdateGoal, tools.ToolSetGoalBudget}

	chat := func(host *tools.GoalHost) []byte {
		built, err := d.Build(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: wd, Questioner: testQuestioner, PlanSwitch: true, Goals: host})
		if err != nil {
			t.Fatal(err)
		}
		return mustJSON(t, built.Registry.Schemas())
	}
	withStore := chat(&tools.GoalHost{Store: store, SessionID: "chat-1", Person: true})
	without := chat(&tools.GoalHost{SessionID: "chat-1"})
	if !bytes.Equal(withStore, without) {
		t.Fatal("the goal host changed the tool definitions")
	}
	var list []tools.Schema
	if err := json.Unmarshal(withStore, &list); err != nil {
		t.Fatal(err)
	}
	n := len(list)
	got := []string{list[n-6].Name, list[n-5].Name, list[n-4].Name, list[n-3].Name, list[n-2].Name, list[n-1].Name}
	want := append(append([]string{}, goalNames...), tools.ToolEnterPlanMode, tools.ToolExitPlanMode)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("last tools %v", got)
	}

	// Headless: no goal tools, and a call of one is the unknown tool it is.
	headless, err := d.Build(Request{SessionID: "q1", AgentID: "hera", WorkDir: wd, PlanSwitch: true})
	if err != nil {
		t.Fatal(err)
	}
	// H7.1d-1: a bridge without Goals (the queue, a room participant, the raw
	// /v1/mcp endpoint, amadeus chat) has none either.
	bridgeless, err := d.BuildBridge(Request{SessionID: "q1", AgentID: "hera", WorkDir: wd})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range goalNames {
		if _, ok := headless.Registry.Get(name); ok {
			t.Fatalf("headless session has %s", name)
		}
		if _, ok := bridgeless.Registry.Get(name); ok {
			t.Fatalf("a bridge without Goals has %s", name)
		}
	}
	for _, gate := range []*approval.Gate{headless.Gate, bridgeless.Gate} {
		if _, ask := gate.WouldAsk(tools.Call{ID: "c", Name: tools.ToolCreateGoal, Input: json.RawMessage(`{}`)}); !ask {
			t.Fatal("a gate without Goals passes CreateGoal")
		}
	}
}

// H7.1d-1: the main chat's bridge (Request.Goals set) has the four goal
// tools, last and in the native order, with the same definitions whatever the
// host holds; its gate lets their calls through.
func TestGoalToolsInTheMainChatBridge(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	store := goalStore(t)
	wd := t.TempDir()
	bridge := func(req Request) Bridge {
		b, err := d.BuildBridge(req)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	withStore := bridge(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: wd, Questioner: testQuestioner,
		Goals: &tools.GoalHost{Store: store, SessionID: "chat-1", Person: true}})
	without := bridge(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: wd, Questioner: testQuestioner,
		Goals: &tools.GoalHost{SessionID: "chat-1"}})
	a, b := mustJSON(t, withStore.Registry.Schemas()), mustJSON(t, without.Registry.Schemas())
	if !bytes.Equal(a, b) {
		t.Fatal("the goal host changed the bridge's tool definitions")
	}
	var list []tools.Schema
	if err := json.Unmarshal(a, &list); err != nil {
		t.Fatal(err)
	}
	n := len(list)
	got := []string{list[n-4].Name, list[n-3].Name, list[n-2].Name, list[n-1].Name}
	want := []string{tools.ToolCreateGoal, tools.ToolGetGoal, tools.ToolUpdateGoal, tools.ToolSetGoalBudget}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("last bridge tools %v", got)
	}
	// The rest of the list is the bridge's as it was without Goals.
	plain := mustJSON(t, bridge(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: wd, Questioner: testQuestioner}).Registry.Schemas())
	var plainList []tools.Schema
	if err := json.Unmarshal(plain, &plainList); err != nil {
		t.Fatal(err)
	}
	if len(plainList) != n-4 || !bytes.Equal(mustJSON(t, plainList), mustJSON(t, list[:n-4])) {
		t.Fatal("the goal tools changed the bridge's other tools")
	}
	if _, ask := withStore.Gate.WouldAsk(tools.Call{ID: "c", Name: tools.ToolCreateGoal, Input: json.RawMessage(`{}`)}); ask {
		t.Fatal("the main chat bridge's gate asks for CreateGoal itself")
	}
}

// H7.1d-1: the bridge's CreateGoal card goes through the session's gate (its
// asker and audit) in full_auto too; without a person it refuses.
func TestGoalCardThroughTheBridgeGate(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	audit := filepath.Join(t.TempDir(), "approvals.jsonl")
	d.AuditPath = audit
	var cards []approval.Request
	d.Asker = approval.AskerFunc(func(_ context.Context, r approval.Request) (approval.Decision, error) {
		cards = append(cards, r)
		return approval.DecisionOnce, nil
	})
	store := goalStore(t)
	build := func(person bool) *tools.Registry {
		b, err := d.BuildBridge(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: t.TempDir(), ApprovalMode: agents.ApprovalModeFullAuto,
			Goals: &tools.GoalHost{Store: store, SessionID: "chat-1", Person: person, Limits: room.DefaultGoalLimits()}})
		if err != nil {
			t.Fatal(err)
		}
		return b.Registry
	}
	call := tools.Call{ID: "c1", Name: tools.ToolCreateGoal, Input: json.RawMessage(`{"objective":"bitir"}`)}
	if res := build(false).Dispatch(context.Background(), call); !res.IsError || !strings.Contains(res.Output, "onaylayacak kullanıcı yok") || len(cards) != 0 {
		t.Fatalf("without a person: %+v, cards %d", res, len(cards))
	}
	if res := build(true).Dispatch(context.Background(), call); res.IsError || len(cards) != 1 {
		t.Fatalf("with a person: %+v, cards %d", res, len(cards))
	}
	if cards[0].Tool != tools.ToolCreateGoal || !approval.OnceOnly(cards[0]) || cards[0].SessionID != "chat-1" {
		t.Fatalf("card %+v", cards[0])
	}
	if g, ok, _ := store.SessionGoal(context.Background(), "chat-1"); !ok || g.Status != room.GoalActive {
		t.Fatalf("goal %+v", g)
	}
	data, err := os.ReadFile(audit)
	if err != nil || !strings.Contains(string(data), `"rule":"goal"`) {
		t.Fatalf("audit %s %v", data, err)
	}
}

// With a person the card goes through the session's gate (and its audit) in
// full_auto too; without one CreateGoal refuses; a compaction's note reads
// the goal.
func TestGoalCardThroughTheGate(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	audit := filepath.Join(t.TempDir(), "approvals.jsonl")
	d.AuditPath = audit
	var cards []approval.Request
	d.Asker = approval.AskerFunc(func(_ context.Context, r approval.Request) (approval.Decision, error) {
		cards = append(cards, r)
		return approval.DecisionAlways, nil
	})
	store := goalStore(t)
	build := func(person bool) *tools.Registry {
		built, err := d.Build(Request{SessionID: "chat-1", AgentID: "hera", WorkDir: t.TempDir(), ApprovalMode: agents.ApprovalModeFullAuto,
			PlanSwitch: true, Goals: &tools.GoalHost{Store: store, SessionID: "chat-1", Person: person, Limits: room.DefaultGoalLimits()}})
		if err != nil {
			t.Fatal(err)
		}
		return built.Registry
	}
	call := tools.Call{ID: "c1", Name: tools.ToolCreateGoal, Input: json.RawMessage(`{"objective":"bitir"}`)}
	if res := build(false).Dispatch(context.Background(), call); !res.IsError || !strings.Contains(res.Output, "onaylayacak kullanıcı yok") || len(cards) != 0 {
		t.Fatalf("without a person: %+v, cards %d", res, len(cards))
	}
	if res := build(true).Dispatch(context.Background(), call); res.IsError || len(cards) != 1 {
		t.Fatalf("with a person: %+v, cards %d", res, len(cards))
	}
	if cards[0].Tool != tools.ToolCreateGoal || !approval.OnceOnly(cards[0]) || cards[0].SessionID != "chat-1" {
		t.Fatalf("card %+v", cards[0])
	}
	if g, ok, _ := store.SessionGoal(context.Background(), "chat-1"); !ok || g.Status != room.GoalActive {
		t.Fatalf("goal %+v", g)
	}
	data, err := os.ReadFile(audit)
	if err != nil || !strings.Contains(string(data), `"rule":"goal"`) {
		t.Fatalf("audit %s %v", data, err)
	}
}
