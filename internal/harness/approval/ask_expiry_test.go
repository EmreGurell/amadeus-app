package approval

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/tools"
)

// H7.3e-1a fix 1: the cards of the tools a gate names end; every other card
// waits as ever, and an answer that came first stands.

type expiryFixture struct {
	broker    *Broker
	gate      *Gate
	started   chan time.Duration
	fire      chan time.Time
	withdrawn chan Request
}

func newExpiryFixture(t *testing.T) *expiryFixture {
	t.Helper()
	f := &expiryFixture{broker: NewBroker(), started: make(chan time.Duration, 2), fire: make(chan time.Time), withdrawn: make(chan Request, 2)}
	f.gate = NewGate(f.broker, WithAskExpiry(AskExpiry{Tools: []string{"Beklemez"}, After: time.Minute,
		Timer: func(d time.Duration) (<-chan time.Time, func()) { f.started <- d; return f.fire, func() {} }}))
	t.Cleanup(f.broker.AttachWithWithdrawals("s", func(Request) {}, func(r Request) { f.withdrawn <- r }))
	return f
}

func (f *expiryFixture) confirm(tool string) <-chan Outcome {
	done := make(chan Outcome, 1)
	go func() {
		done <- f.gate.Confirm(context.Background(), "s", tools.Call{ID: "c", Name: tool, Input: json.RawMessage(`{}`)}, "soru")
	}()
	return done
}

func TestUnansweredCardExpires(t *testing.T) {
	f := newExpiryFixture(t)
	done := f.confirm("Beklemez")
	id := waitForPending(t, f.broker, 1)[0].ID
	if d := <-f.started; d != time.Minute {
		t.Fatalf("waits %s", d)
	}
	f.fire <- time.Time{}
	out := <-done
	if out.Allowed || out.Decision != DecisionDeny || !out.Result.IsError || !strings.Contains(out.Result.Output, "onay zaman aşımı") {
		t.Fatalf("outcome %+v", out)
	}
	if r := <-f.withdrawn; r.ID != id || !r.Expired() {
		t.Fatalf("withdrawn %+v", r)
	}
	if err := f.broker.Decide(id, DecisionOnce); !errors.Is(err, ErrUnknownApproval) || len(f.broker.Pending()) != 0 {
		t.Fatalf("a late answer: %v", err)
	}
}

func TestOtherCardsDoNotExpire(t *testing.T) {
	f := newExpiryFixture(t)
	done := f.confirm("Bekler")
	id := waitForPending(t, f.broker, 1)[0].ID
	if err := f.broker.Decide(id, DecisionOnce); err != nil {
		t.Fatal(err)
	}
	if out := <-done; !out.Allowed || len(f.started) != 0 {
		t.Fatalf("outcome %+v, %d timers", out, len(f.started))
	}
}

// The time is over while a decision that won is being recorded: the decision
// stands, and nothing is withdrawn.
func TestDecisionOutlivesTheExpiry(t *testing.T) {
	f := newExpiryFixture(t)
	done := f.confirm("Beklemez")
	id := waitForPending(t, f.broker, 1)[0].ID
	err := f.broker.DecideRecorded(id, DecisionOnce, PlanReply{}, func(Request) error {
		f.fire <- time.Time{}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if out := <-done; !out.Allowed || len(f.withdrawn) != 0 {
		t.Fatalf("outcome %+v, %d withdrawn", out, len(f.withdrawn))
	}
}
