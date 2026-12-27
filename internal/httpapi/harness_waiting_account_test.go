package httpapi

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/router"
)

// TestHarnessEventRecorderPersistsWaitingAccount is the 1b gap an
// independent review found in the first cut of this dilim: the router's own
// "waiting_account" StreamEvent (docs/specs/01b) reached
// harnessEventRecorder.Record but fell into its default: return nil branch,
// so it never became a durable sessionlog.TurnWaiting event - a client that
// reconnects mid-wait (or replays the transcript later) would never see it.
func TestHarnessEventRecorderPersistsWaitingAccount(t *testing.T) {
	recorder, store := cleanupRecorder(t)

	retryAt := time.Now().Add(90 * time.Second).UTC()
	ev := router.StreamEvent{Type: "waiting_account", Brand: "claude", RetryAt: retryAt}
	if err := recorder.Record(context.Background(), ev); err != nil {
		t.Fatalf("Record: %v", err)
	}

	events, err := store.After(context.Background(), "s", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if got := countHarnessEvents(events, sessionlog.TurnWaiting); got != 1 {
		t.Fatalf("turn.waiting events = %d, want 1: %+v", got, events)
	}

	var found sessionlog.Event
	for _, e := range events {
		if e.Type == sessionlog.TurnWaiting {
			found = e
		}
	}
	var payload router.StreamEvent
	if err := json.Unmarshal(found.Payload, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if payload.Brand != "claude" {
		t.Fatalf("payload.Brand = %q, want claude", payload.Brand)
	}
	if !payload.RetryAt.Equal(retryAt) {
		t.Fatalf("payload.RetryAt = %v, want %v", payload.RetryAt, retryAt)
	}

	// The turn is still open (no completed/failed) - a waiting_account
	// event must not itself close it out.
	if recorder.Terminal() {
		t.Fatal("recorder.Terminal() = true after waiting_account, want false")
	}
}
