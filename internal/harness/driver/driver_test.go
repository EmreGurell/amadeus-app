package driver

import (
	"context"
	"errors"
	"testing"

	"amadeus/internal/harness"
	"amadeus/internal/router"
)

type fakeNativeLoop struct {
	request harness.RunRequest
	event   router.StreamEvent
	result  harness.RunResult
	err     error
}

func (f *fakeNativeLoop) Run(_ context.Context, request harness.RunRequest, onEvent func(router.StreamEvent)) (harness.RunResult, error) {
	f.request = request
	if onEvent != nil {
		onEvent(f.event)
	}
	return f.result, f.err
}

func TestNewNativeRejectsMissingLoop(t *testing.T) {
	if _, err := NewNative(nil); err == nil {
		t.Fatal("NewNative(nil) = nil error")
	}
}

func TestNativeMapsCommonTurnAndEvents(t *testing.T) {
	wantErr := errors.New("provider unavailable")
	loop := &fakeNativeLoop{
		event:  router.StreamEvent{Type: "text", Delta: "hello"},
		result: harness.RunResult{Messages: []harness.Message{{Role: harness.RoleAssistant, Content: "hello"}}},
		err:    wantErr,
	}
	driver, err := NewNative(loop)
	if err != nil {
		t.Fatal(err)
	}
	var events []router.StreamEvent
	result, err := driver.Run(context.Background(), Turn{
		SessionID: "session-1", TurnID: "turn-1", AgentID: "agent-1",
		AccountID: "account-1", Brand: "claude", WorkDir: "/work",
		Prompt: "hi", Messages: []harness.Message{{Role: harness.RoleUser, Content: "before"}},
	}, func(event router.StreamEvent) { events = append(events, event) })
	if !errors.Is(err, wantErr) {
		t.Fatalf("Run error = %v", err)
	}
	if driver.Kind() != KindNative {
		t.Fatalf("Kind = %q", driver.Kind())
	}
	if loop.request.SessionID != "session-1" || loop.request.AgentID != "agent-1" || loop.request.AccountID != "account-1" {
		t.Fatalf("identity fields were not mapped: %+v", loop.request)
	}
	if loop.request.Brand != "claude" || loop.request.WorkDir != "/work" || loop.request.Prompt != "hi" {
		t.Fatalf("execution fields were not mapped: %+v", loop.request)
	}
	if len(loop.request.Messages) != 1 || loop.request.Messages[0].Content != "before" {
		t.Fatalf("messages were not mapped: %+v", loop.request.Messages)
	}
	if len(events) != 1 || events[0].Delta != "hello" {
		t.Fatalf("events = %+v", events)
	}
	if len(result.Messages) != 1 || result.Messages[0].Content != "hello" {
		t.Fatalf("result = %+v", result)
	}
}

// The turn's PendingInput source reaches the native loop unchanged (H2.8a).
func TestNativePassesThePendingInputSource(t *testing.T) {
	loop := &fakeNativeLoop{}
	driver, err := NewNative(loop)
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	source := func(context.Context) []harness.PendingInput { asked++; return nil }
	if _, err := driver.Run(context.Background(), Turn{SessionID: "s", PendingInput: source}, nil); err != nil {
		t.Fatal(err)
	}
	if loop.request.PendingInput == nil {
		t.Fatal("PendingInput was dropped")
	}
	loop.request.PendingInput(context.Background())
	if asked != 1 {
		t.Fatal("PendingInput is not the turn's source")
	}
}
