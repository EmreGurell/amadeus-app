package httpapi

import (
	"context"
	"strings"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/tools"
)

// declareFor opens a result owed by agent in the fixture's room.
func (f *deliveryFixture) declareFor(t *testing.T, agent, ref string) {
	t.Helper()
	if err := f.rooms.DeclareResultFor(context.Background(), f.roomID, agent, e2eSchema, "task-"+ref, ref); err != nil {
		t.Fatal(err)
	}
}

func (f *deliveryFixture) resultOf(t *testing.T, agent string) room.Result {
	t.Helper()
	row, found, err := f.rooms.ResultFor(context.Background(), f.roomID, agent)
	if err != nil || !found {
		t.Fatalf("no result row: %v %v", found, err)
	}
	return row
}

// A turn that failed for good (last attempt) must not leave its result pending:
// it is closed as failed with a plain reason, so the next invite is not refused.
func TestSubagentTurnThatFailsForGoodClosesItsResultAsFailed(t *testing.T) {
	f := newDeliveryFixture(t)
	// An agent whose provider cannot be reached: every attempt fails.
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "broken", Name: "Kırık", Brand: "ollama", Engine: agents.EngineNative, AccountID: "ollama-pilot"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.rooms.Invite(context.Background(), f.roomID, "broken", f.session("broken"), "görev"); err != nil {
		t.Fatal(err)
	}
	f.declareFor(t, "broken", "call-1")
	// A failed attempt that will be retried leaves the result alone.
	if err := <-f.attempt(t, f.command(t, "broken", f.session("broken"), "t1"), 1, 3); err == nil {
		t.Fatal("the turn was expected to fail")
	}
	if row := f.resultOf(t, "broken"); row.Status != room.ResultPending {
		t.Fatalf("a turn that is going to be retried closed the result: %+v", row)
	}
	if err := <-f.attempt(t, f.command(t, "broken", f.session("broken"), "t1"), 3, 3); err == nil {
		t.Fatal("the turn was expected to fail")
	}
	row := f.resultOf(t, "broken")
	if row.Status != room.ResultFailed || row.Error == "" || row.Error == noResultReturned || strings.Contains(row.Error, "\n") {
		t.Fatalf("row = %+v, want failed with a one-line reason", row)
	}
	if err := f.rooms.DeclareResultFor(context.Background(), f.roomID, "broken", e2eSchema, "task-other", "call-2"); err != nil {
		t.Fatalf("a new invite after the failure: %v", err)
	}
}

// A stopped turn (by the person, or by the agent that invited it) is closed as
// interrupted and the agent can be invited again.
func TestInterruptedSubagentTurnClosesItsResultAsInterrupted(t *testing.T) {
	f := newDeliveryFixture(t)
	f.model.blockFirst, f.model.started, f.model.release = true, make(chan struct{}), make(chan struct{})
	t.Cleanup(f.model.unblock)
	f.declareFor(t, "coder", "call-1")
	done := f.attempt(t, f.command(t, "coder", f.session("coder"), "t1"), 1, 3)
	select {
	case <-f.model.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the turn never reached the provider")
	}
	if !f.deps.interruptTurn("t1") {
		t.Fatal("the running turn could not be interrupted")
	}
	// The model stays held: only the interrupt may end the turn. Letting it
	// answer now would race its reply with the cancel; on a slow machine the
	// turn could finish by itself and its result would not be interrupted.
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the interrupted turn never ended")
	}
	if row := f.resultOf(t, "coder"); row.Status != room.ResultInterrupted {
		t.Fatalf("row = %+v, want interrupted", row)
	}
	if err := f.rooms.DeclareResultFor(context.Background(), f.roomID, "coder", e2eSchema, "task-again", "call-2"); err != nil {
		t.Fatalf("a new invite after the interruption: %v", err)
	}
}

// The reminder turn has no person behind it: it opens no notice, file or page
// cards. An ordinary turn of the same agent keeps the bounded cards.
func TestReminderTurnOpensNoDeliveryCards(t *testing.T) {
	f := newDeliveryFixture(t)
	f.declareFor(t, "coder", "call-1")
	row := f.resultOf(t, "coder")
	_, reminderTurn := roomKeyIDs(resultReminderKey(row))
	cards := []string{tools.ToolNotifyUser, tools.ToolSendFileToUser, tools.ToolArtifact, tools.ToolBrowser, tools.ToolBrowserAct, tools.ToolComputer, tools.ToolComputerAct}

	bindFor := func(turnID string) engine.Request {
		delivery, err := f.deps.subagentDelivery(context.Background(), f.session("coder"), turnID)
		if err != nil || delivery == nil {
			t.Fatalf("delivery for %s = %v, %v", turnID, delivery, err)
		}
		var req engine.Request
		delivery.bind(&req, false)
		return req
	}
	req := bindFor(reminderTurn)
	for _, name := range cards {
		if !containsString(req.NoCards, name) {
			t.Fatalf("the reminder turn may open a %s card: NoCards = %v", name, req.NoCards)
		}
	}
	if req.AskExpiry != nil {
		t.Fatal("a card that is refused needs no expiry")
	}
	req = bindFor("an-ordinary-turn")
	if !req.SubagentBrowser || req.SubagentOf == "" || req.SubagentOf == f.session("coder") {
		t.Fatal("no browser for a main chat's sub-agent")
	}
	if len(req.NoCards) != 0 || req.AskExpiry == nil {
		t.Fatalf("an ordinary turn must keep its bounded cards: NoCards=%v expiry=%v", req.NoCards, req.AskExpiry)
	}
}
