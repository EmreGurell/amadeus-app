package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/room"
)

// H6.3a: a search worker stays out of the sub-agent tools. ListAgents and the
// parameterless WaitAgent do not see it, and no tool can address it by id. The
// worker is told from a real agent by one rule (IsExploreWorker): the id's shape
// AND no record in the agent table.

const exploreHiddenID = "explore-0a1b2c3d4e"

// hideExploreWorkers binds the gateway's rule to the store the way EnableExplore does.
func hideExploreWorkers(store *room.Store, table *agents.Table) {
	store.SetAgentHidden(func(id string) bool { return IsExploreWorker(table, id) })
}

func seatExploreInto(t *testing.T, f *lifecycleFixture) {
	t.Helper()
	ctx := context.Background()
	hideExploreWorkers(f.store, fixtureAgents(t, "boss", "w1"))
	session := room.SessionIDFor(f.roomID, exploreHiddenID)
	if _, err := f.store.Invite(ctx, f.roomID, exploreHiddenID, session, "Arama: x"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.DeclareResultFor(ctx, f.roomID, exploreHiddenID, `{"type":"object"}`, "h", "ref"); err != nil {
		t.Fatal(err)
	}
}

func TestIsExploreWorkerNeedsTheShapeAndNoRecord(t *testing.T) {
	table := fixtureAgents(t, "explore-real", "coder")
	for id, want := range map[string]bool{
		"explore-0a1b2c3d4e": true,
		"explore-real":       false, // a real agent wins
		"coder":              false,
		"":                   false,
		"xexplore-1":         false,
	} {
		if got := IsExploreWorker(table, id); got != want {
			t.Errorf("IsExploreWorker(%q) = %v, beklenen %v", id, got, want)
		}
	}
	if !IsExploreWorker(nil, "explore-1") {
		t.Error("tablo yokken önek yeter")
	}
}

func TestExploreWorkerIsHiddenFromListAndWait(t *testing.T) {
	f := newLifecycleFixture(t, "w1")
	seatExploreInto(t, f)
	listed := decodeListed(t, call(t, f.list, map[string]any{}))
	for _, a := range listed.Agents {
		if strings.HasPrefix(a.AgentID, ExploreIDPrefix) {
			t.Fatalf("ListAgents arama işçisini gösterdi: %+v", listed)
		}
	}
	if len(listed.Agents) != 1 || listed.Agents[0].AgentID != "w1" {
		t.Fatalf("beklenen yalnız w1: %+v", listed)
	}
	if _, err := f.store.CompleteResult(context.Background(), f.roomID, "w1", json.RawMessage(`{"summary":"done"}`)); err != nil {
		t.Fatal(err)
	}
	wait := NewWaitAgent(f.store, nil, "boss", "chat-boss")
	done := make(chan Result, 1)
	go func() { done <- call(t, wait, map[string]any{"room_id": f.roomID}) }()
	select {
	case res := <-done:
		if res.IsError || strings.Contains(res.Output, "explore-") {
			t.Fatalf("WaitAgent arama işçisini bekledi/gösterdi: %s", res.Output)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitAgent bekleyen arama işçisinde takıldı")
	}
	// Named, it is not found either.
	if res := call(t, wait, map[string]any{"room_id": f.roomID, "agent_id": exploreHiddenID}); !res.IsError || !strings.Contains(res.Output, "no such agent") {
		t.Fatalf("WaitAgent adıyla arama işçisini buldu: %s", res.Output)
	}
}

func TestExploreIDsCannotBeAddressed(t *testing.T) {
	f := newLifecycleFixture(t, "w1")
	seatExploreInto(t, f)
	for name, tool := range map[string]Tool{"interrupt": f.interrupt, "close": f.closeAgent, "resume": f.resume} {
		input := map[string]any{"agent_id": exploreHiddenID}
		if name == "resume" {
			input["task"] = "again"
		}
		if res := call(t, tool, input); !res.IsError {
			t.Fatalf("%s explore kimliğini kabul etti: %s", name, res.Output)
		}
	}
	if len(f.control.calls()) != 0 {
		t.Fatalf("durdurma çağrısı yapıldı: %v", f.control.calls())
	}
	invite := NewInviteAgent(f.store, f.dispatcher, fixtureAgents(t, "boss", "w1"), "boss", "chat-boss", "wd", 0, 0, nil)
	if res := call(t, invite, map[string]any{"agent_id": "explore-ffffffffff", "task": "x"}); !res.IsError {
		t.Fatalf("InviteAgent uydurma explore kimliğini kabul etti: %s", res.Output)
	}
	if len(f.dispatcher.calls) != 0 {
		t.Fatalf("tur kuyruğa alındı: %v", f.dispatcher.calls)
	}
}

func TestExploreMentionIsNeverDispatched(t *testing.T) {
	f := newLifecycleFixture(t, "w1")
	seatExploreInto(t, f)
	res, err := PostToRoomAndDispatch(context.Background(), f.store, f.dispatcher, nil, f.roomID, "boss", "wd", "@"+exploreHiddenID+" hello")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.dispatcher.calls) != 0 {
		t.Fatalf("arama işçisine tur gönderildi: %v", f.dispatcher.calls)
	}
	if len(res.Unknown) != 1 {
		t.Fatalf("bilinmeyen sayılmalıydı: %+v", res)
	}
}

// A real agent called explore-<something> is an ordinary agent in every tool:
// listed, waited on, interrupted, addressed by mention and resumed.
func TestARealAgentCalledExploreWorksEverywhere(t *testing.T) {
	const real = "explore-real"
	f := newLifecycleFixture(t, real)
	hideExploreWorkers(f.store, fixtureAgents(t, "boss", real))
	listed := decodeListed(t, call(t, f.list, map[string]any{}))
	if len(listed.Agents) != 1 || listed.Agents[0].AgentID != real {
		t.Fatalf("ListAgents gerçek ajanı göstermedi: %+v", listed)
	}
	if _, err := f.store.CompleteResult(context.Background(), f.roomID, real, json.RawMessage(`{"summary":"done"}`)); err != nil {
		t.Fatal(err)
	}
	wait := NewWaitAgent(f.store, nil, "boss", "chat-boss")
	done := make(chan Result, 1)
	go func() { done <- call(t, wait, map[string]any{"room_id": f.roomID}) }()
	select {
	case res := <-done:
		if res.IsError || !strings.Contains(res.Output, real) {
			t.Fatalf("WaitAgent gerçek ajanı beklemedi: %s", res.Output)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitAgent gerçek ajanda takıldı")
	}
	if res := call(t, wait, map[string]any{"room_id": f.roomID, "agent_id": real}); res.IsError {
		t.Fatalf("WaitAgent adıyla gerçek ajanı bulamadı: %s", res.Output)
	}
	if res := call(t, f.interrupt, map[string]any{"agent_id": real}); strings.Contains(res.Output, "no such agent") {
		t.Fatalf("InterruptAgent gerçek ajanı bulamadı: %s", res.Output)
	}
	if _, err := PostToRoomAndDispatchWithAgents(context.Background(), f.store, f.dispatcher, nil, fixtureAgents(t, "boss", real), f.roomID, "boss", "wd", "@"+real+" hello"); err != nil {
		t.Fatal(err)
	}
	if len(f.dispatcher.calls) == 0 {
		t.Fatal("gerçek ajana tur gönderilmedi")
	}
}

// The room's own deliveries and wakes follow the same rule.
func TestRoomDeliveriesAndWakesFollowTheWorkerRule(t *testing.T) {
	f := newLifecycleFixture(t, "w1")
	ctx := context.Background()
	table := fixtureAgents(t, "boss", "w1", "explore-real")
	hideExploreWorkers(f.store, table)
	for _, id := range []string{"explore-0a1b2c3d4e", "explore-real"} {
		if _, err := f.store.Invite(ctx, f.roomID, id, room.SessionIDFor(f.roomID, id), "t"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.Post(ctx, f.roomID, id, "hello from "+id, nil); err != nil {
			t.Fatal(err)
		}
	}
	msgs, err := f.store.ParticipantMessages(ctx, f.roomID, 0, "boss", 10)
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for _, m := range msgs {
		seen = append(seen, m.AgentID)
	}
	joined := strings.Join(seen, ",")
	if strings.Contains(joined, "explore-0a1b2c3d4e") || !strings.Contains(joined, "explore-real") {
		t.Fatalf("teslimat kuralı yanlış: %v", seen)
	}
	// A limited read still fills up past a hidden agent's messages.
	limited, err := f.store.ParticipantMessages(ctx, f.roomID, 0, "boss", 1)
	if err != nil || len(limited) != 1 || limited[0].AgentID != "explore-real" {
		t.Fatalf("sınırlı okuma gizli mesajda takıldı: %v %v", limited, err)
	}
	maxSeq, err := f.store.MaxDeliverableSeq(ctx, f.roomID, "boss")
	if err != nil || maxSeq != msgs[len(msgs)-1].Seq {
		t.Fatalf("MaxDeliverableSeq = %d (%v), beklenen %d", maxSeq, err, msgs[len(msgs)-1].Seq)
	}
}
