package approval

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"amadeus/internal/harness/tools"
)

func evaluateAs(b *Broker, gate *Gate, id string, client ClientCall) <-chan Outcome {
	out := make(chan Outcome, 1)
	go func() {
		out <- gate.Evaluate(WithClientCall(context.Background(), client), "sess-1", id,
			tools.Call{ID: "rpc:1", Name: "Bash", Input: json.RawMessage(`{"command":"touch x"}`)})
	}()
	return out
}

func pendingIDs(b *Broker) string {
	var ids []string
	for _, p := range b.Pending() {
		ids = append(ids, p.ID)
	}
	return strings.Join(ids, ",")
}

// Two calls with the same tool, arguments and item: a call's own id picks one,
// the item's id picks all that are left, and ids are never mixed up.
func TestWithdrawByClientIDs(t *testing.T) {
	b := NewBroker()
	gate := NewGate(b)
	withdrawn := make(chan Request, 4)
	defer b.AttachWithWithdrawals("sess-1", func(Request) {}, func(r Request) { withdrawn <- r })()
	if b.AwaitingClientCall("sess-1") {
		t.Fatal("nothing is waiting yet")
	}
	one := evaluateAs(b, gate, "ap-1", ClientCall{CallID: "exec-1", ItemID: "ctc_1", ThreadID: "thread-1"})
	two := evaluateAs(b, gate, "ap-2", ClientCall{CallID: "exec-2", ItemID: "ctc_1", ThreadID: "thread-1"})
	waitForPending(t, b, 2)
	if !b.AwaitingClientCall("sess-1") || b.AwaitingClientCall("sess-2") {
		t.Fatal("AwaitingClientCall is per session")
	}

	for name, hit := range map[string]bool{
		"other session":         b.WithdrawClientCall("sess-2", "thread-1", "exec-1"),
		"other thread":          b.WithdrawClientCall("sess-1", "thread-2", "exec-1"),
		"other call":            b.WithdrawClientCall("sess-1", "thread-1", "exec-3"),
		"item id as call id":    b.WithdrawClientCall("sess-1", "thread-1", "ctc_1"),
		"empty call id":         b.WithdrawClientCall("sess-1", "thread-1", ""),
		"item of other thread":  b.WithdrawClientItem("sess-1", "thread-2", "ctc_1"),
		"other item":            b.WithdrawClientItem("sess-1", "thread-1", "ctc_2"),
		"call id as item id":    b.WithdrawClientItem("sess-1", "thread-1", "exec-1"),
		"empty item id":         b.WithdrawClientItem("sess-1", "thread-1", ""),
		"client id as stream's": b.WithdrawCall("sess-1", "exec-1"),
	} {
		if hit {
			t.Errorf("%s withdrew a request", name)
		}
	}
	if got := pendingIDs(b); got != "ap-1,ap-2" && got != "ap-2,ap-1" {
		t.Fatalf("pending = %s", got)
	}

	if !b.WithdrawClientCall("sess-1", "thread-1", "exec-2") {
		t.Fatal("exec-2 not found")
	}
	if out := <-two; out.Allowed {
		t.Fatalf("withdrawn call ran: %+v", out)
	}
	if r := <-withdrawn; r.ID != "ap-2" {
		t.Fatalf("withdrawn %q", r.ID)
	}
	if got := pendingIDs(b); got != "ap-1" {
		t.Fatalf("pending = %s, want only ap-1", got)
	}
	if err := b.Decide("ap-2", DecisionOnce); !errors.Is(err, ErrUnknownApproval) {
		t.Fatalf("late Decide = %v", err)
	}

	if !b.WithdrawClientItem("sess-1", "thread-1", "ctc_1") {
		t.Fatal("ctc_1 not found")
	}
	if out := <-one; out.Allowed {
		t.Fatalf("withdrawn call ran: %+v", out)
	}
	if b.AwaitingClientCall("sess-1") {
		t.Fatal("still awaiting")
	}
}

func TestClientCallsWithoutIDsStayAsTheyWere(t *testing.T) {
	b := NewBroker()
	out := evaluateAs(b, NewGate(b), "ap-1", ClientCall{ThreadID: "thread-1"})
	waitForPending(t, b, 1)
	if b.AwaitingClientCall("sess-1") || b.WithdrawClientCall("sess-1", "thread-1", "rpc:1") || b.WithdrawClientItem("sess-1", "thread-1", "rpc:1") {
		t.Fatal("a call without client ids was matched")
	}
	if err := b.Decide("ap-1", DecisionOnce); err != nil {
		t.Fatal(err)
	}
	if got := <-out; !got.Allowed {
		t.Fatalf("outcome = %+v", got)
	}
}

func TestWithdrawClientCallWithdrawsAQuestionAndStaysOffTheWire(t *testing.T) {
	b := NewBroker()
	// No thread in the request: the client did not say, so any thread matches.
	res := askQuestionAsync(b, WithClientCall(context.Background(), ClientCall{CallID: "exec-secret"}), questionRequest("ap-q"))
	waitForPending(t, b, 1)
	wire, err := json.Marshal(b.Pending())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), "exec-secret") || !strings.Contains(string(wire), "toolu_ap-q") {
		t.Fatalf("wire form = %s", wire)
	}
	if !b.WithdrawClientCall("sess-1", "thread-1", "exec-secret") {
		t.Fatal("question not found")
	}
	if got := <-res; !errors.Is(got.err, ErrCallAbandoned) {
		t.Fatalf("AskQuestion err = %v", got.err)
	}
	if err := b.Answer("ap-q", QuestionReply{Dismissed: true}); !errors.Is(err, ErrUnknownApproval) {
		t.Fatalf("late Answer = %v", err)
	}
}

// Forgotten calls end as calls without client ids do; calls asked afterwards,
// and other sessions', keep theirs.
func TestForgetClientCalls(t *testing.T) {
	b := NewBroker()
	gate := NewGate(b)
	early := evaluateAs(b, gate, "ap-early", ClientCall{CallID: "exec-1", ItemID: "ctc_1", ThreadID: "thread-1"})
	waitForPending(t, b, 1)
	b.ForgetClientCalls("sess-2")
	if !b.AwaitingClientCall("sess-1") {
		t.Fatal("another session's forget reached this one")
	}
	b.ForgetClientCalls("sess-1")
	if b.AwaitingClientCall("sess-1") || b.WithdrawClientCall("sess-1", "thread-1", "exec-1") || b.WithdrawClientItem("sess-1", "thread-1", "ctc_1") {
		t.Fatal("a forgotten call was matched")
	}
	late := evaluateAs(b, gate, "ap-late", ClientCall{CallID: "exec-2", ItemID: "ctc_1", ThreadID: "thread-1"})
	waitForPending(t, b, 2)
	if !b.AwaitingClientCall("sess-1") || !b.WithdrawClientItem("sess-1", "thread-1", "ctc_1") {
		t.Fatal("a call asked afterwards was forgotten too")
	}
	if out := <-late; out.Allowed {
		t.Fatalf("withdrawn call ran: %+v", out)
	}
	if err := b.Decide("ap-early", DecisionOnce); err != nil {
		t.Fatal(err)
	}
	if out := <-early; !out.Allowed {
		t.Fatalf("outcome = %+v", out)
	}
}
