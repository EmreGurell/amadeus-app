package httpapi

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
)

// H6.3a fix round 3 (G1): the stop of a search worker names Explore's own reason in
// the turn's log, and the plain stop still says what it always said.

func interruptMessages(t *testing.T, f *deliveryFixture, session string) []string {
	t.Helper()
	events, err := f.events.After(context.Background(), session, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range events {
		if e.Type != sessionlog.TurnInterrupted {
			continue
		}
		var p struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(e.Payload, &p)
		out = append(out, p.Message)
	}
	return out
}

func runAndStop(t *testing.T, stop func(f *deliveryFixture, session string)) []string {
	t.Helper()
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
	stop(f, f.session("coder"))
	f.model.unblock()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the stopped turn never ended")
	}
	return interruptMessages(t, f, f.session("coder"))
}

func TestStopSessionBecauseWritesTheReasonInTheTurnLog(t *testing.T) {
	const reason = "arama süresi doldu, işçi durduruldu"
	got := runAndStop(t, func(f *deliveryFixture, session string) {
		if stopped, err := f.deps.StopSessionBecause(context.Background(), session, reason); err != nil || !stopped {
			t.Fatalf("StopSessionBecause = %v, %v", stopped, err)
		}
	})
	if len(got) != 1 || got[0] != reason {
		t.Fatalf("turn.interrupted messages = %q, want [%q]", got, reason)
	}
}

func TestPlainStopSessionStillSaysTheUserStoppedIt(t *testing.T) {
	got := runAndStop(t, func(f *deliveryFixture, session string) {
		if stopped, err := f.deps.StopSession(context.Background(), session); err != nil || !stopped {
			t.Fatalf("StopSession = %v, %v", stopped, err)
		}
	})
	if len(got) != 1 || got[0] != "tur kullanıcı tarafından durduruldu" {
		t.Fatalf("turn.interrupted messages = %q", got)
	}
}

// What Explore asks of its AgentControl is what the gateway has.
var (
	_ tools.SessionStopReasoner = (*HarnessDeps)(nil)
	_ tools.SessionIdleChecker  = (*HarnessDeps)(nil)
)

func TestStopExploreWaitsForBackgroundCleanupsAndIsNilSafe(t *testing.T) {
	StopExplore(nil)
	f := newDeliveryFixture(t)
	StopExplore(f.deps) // explore off: nothing to do
	f.deps.EnableExplore()
	gate := f.deps.exploreGate()
	ran := make(chan struct{})
	gate.Go(func(quit <-chan struct{}) { <-quit; close(ran) })
	StopExplore(f.deps)
	select {
	case <-ran:
	default:
		t.Fatal("kapanış arka plan temizliğinin beklemesini bitirmedi")
	}
}
