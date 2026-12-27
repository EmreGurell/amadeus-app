package httpapi

import (
	"context"
	"encoding/json"
	"testing"

	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/router"
)

// H2.10: text streamed by a native request that then failed transiently is
// not part of the conversation the loop keeps, so the session log must not
// keep it either - only the resend's text becomes the assistant message.
func TestHarnessRecorderDropsTextOfARetriedRequest(t *testing.T) {
	store, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if _, err := store.Append(ctx, sessionlog.Event{SessionID: "s", TurnID: "t", Type: sessionlog.TurnStarted}); err != nil {
		t.Fatal(err)
	}
	r := newHarnessEventRecorder(store, "s", "t", "anthropic-1")
	for _, ev := range []router.StreamEvent{
		{Type: "text", Delta: "yarım "},
		{Type: "provider_retry", Attempt: 2, MaxAttempts: 5},
		{Type: "text", Delta: "tam cevap"},
		{Type: "done"},
	} {
		if err := r.Record(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	events, err := store.After(ctx, "s", 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	var contents []string
	for _, e := range events {
		if e.Type != sessionlog.AssistantMessage {
			continue
		}
		var p struct{ Content string }
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		contents = append(contents, p.Content)
	}
	if len(contents) != 1 || contents[0] != "tam cevap" {
		t.Fatalf("assistant messages = %q, want only the resend's text", contents)
	}
}
