package tools

import (
	"context"
	"testing"
)

// H6.1d: a result WaitAgent hands to the parent in a terminal state is
// collected, so the gateway does not wake the chat for it afterwards.

func (f *resultFixture) collected(agent string) bool {
	f.t.Helper()
	row, found, err := f.store.ResultFor(context.Background(), f.roomID, agent)
	if err != nil || !found {
		f.t.Fatalf("no result row for %s: %v", agent, err)
	}
	return row.Collected
}

func TestWaitAgentCollectsWhatItReturnsInATerminalState(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "job a", summarySchema)
	f.inviteSchema("worker2", "job b", summarySchema)
	f.returnResult("worker", `{"summary":"a"}`)
	if f.collected("worker") {
		t.Fatal("a result is collected before anyone asked for it")
	}
	// One finished, one still running: only the finished one is handed over.
	f.waitFor(map[string]any{"timeout_s": 0})
	if !f.collected("worker") || f.collected("worker2") {
		t.Fatalf("collected: worker %v, worker2 %v", f.collected("worker"), f.collected("worker2"))
	}
	f.returnResult("worker2", `{"summary":"b"}`)
	if f.collected("worker2") {
		t.Fatal("a result written after the wait is collected")
	}
	f.waitFor(map[string]any{"timeout_s": 0, "agent_id": "worker2"})
	if !f.collected("worker2") {
		t.Fatal("the second wait did not collect")
	}
}

func TestWaitAgentCollectsAFailedResult(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	if _, err := f.store.FailResult(context.Background(), f.roomID, "worker", "no result returned", "x"); err != nil {
		t.Fatal(err)
	}
	f.waitFor(map[string]any{"timeout_s": 0})
	if !f.collected("worker") {
		t.Fatal("a failed result handed over is not collected")
	}
}

func TestWaitAgentDoesNotCollectATimedOutWait(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "do it", summarySchema)
	f.waitFor(map[string]any{"timeout_s": 0})
	f.returnResult("worker", `{"summary":"late"}`)
	if f.collected("worker") {
		t.Fatal("a result that arrived after the wait ended was collected")
	}
}

func TestANewInviteIsUncollectedAfterACollectedOne(t *testing.T) {
	f := newResultFixture(t)
	f.inviteSchema("worker", "first", summarySchema)
	f.returnResult("worker", `{"summary":"a"}`)
	f.waitFor(map[string]any{"timeout_s": 0})
	f.inviteWithCall("call-2", "worker", "second", summarySchema)
	f.returnResult("worker", `{"summary":"b"}`)
	if f.collected("worker") {
		t.Fatal("the second invite's result starts collected")
	}
}
