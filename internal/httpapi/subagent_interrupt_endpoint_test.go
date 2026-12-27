package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"amadeus/internal/harness/room"
)

// The phone's "Durdur": POST /v1/rooms/{room_id}/agents/{agent_id}/interrupt.

type interruptAnswer struct {
	Interrupted bool   `json:"interrupted"`
	Status      string `json:"status"`
}

func (f *deliveryFixture) interruptAgent(t *testing.T, roomID, agentID string) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, http.MethodPost, "/v1/rooms/"+roomID+"/agents/"+agentID+"/interrupt", "")
}

func decodeInterruptAnswer(t *testing.T, w *httptest.ResponseRecorder) interruptAnswer {
	t.Helper()
	var out interruptAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return out
}

func TestAgentInterruptEndpointStopsARunningTurn(t *testing.T) {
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
	f.queueTurn(t, "coder", "next job")
	w := f.interruptAgent(t, f.roomID, "coder")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	if got := decodeInterruptAnswer(t, w); !got.Interrupted || got.Status == "" || got.Status == "running" {
		t.Fatalf("answer = %+v", got)
	}
	f.model.unblock()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the stopped turn never ended")
	}
	if row := f.resultOf(t, "coder"); row.Status != room.ResultInterrupted {
		t.Fatalf("row = %+v, want interrupted", row)
	}
	if items, _ := f.events.QueuedTurnCommands(context.Background(), f.session("coder")); len(items) != 0 {
		t.Fatalf("the queue was not cleared: %d left", len(items))
	}
}

func TestAgentInterruptEndpointCancelsAQueuedTurn(t *testing.T) {
	f := newDeliveryFixture(t)
	f.declareFor(t, "coder", "call-1")
	f.queueTurn(t, "coder", "first job")
	w := f.interruptAgent(t, f.roomID, "coder")
	if w.Code != http.StatusOK || !decodeInterruptAnswer(t, w).Interrupted {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	if row := f.resultOf(t, "coder"); row.Status != room.ResultInterrupted {
		t.Fatalf("row = %+v, want interrupted", row)
	}
	if items, _ := f.events.QueuedTurnCommands(context.Background(), f.session("coder")); len(items) != 0 {
		t.Fatalf("the queue was not cleared: %d left", len(items))
	}
}

func TestAgentInterruptEndpointWithNoTurnIsOKAndSaysSo(t *testing.T) {
	f := newDeliveryFixture(t)
	f.declareFor(t, "coder", "call-1")
	w := f.interruptAgent(t, f.roomID, "coder")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if v, ok := raw["interrupted"].(bool); !ok || v {
		t.Fatalf("body = %s, want interrupted:false", w.Body.String())
	}
	if s, _ := raw["status"].(string); s == "" {
		t.Fatalf("body = %s, want a status", w.Body.String())
	}
	if row := f.resultOf(t, "coder"); row.Status != room.ResultPending {
		t.Fatalf("a no-op stop changed the result: %+v", row)
	}
}

func TestAgentInterruptEndpointHidesWhatIsNotTheCallersToStop(t *testing.T) {
	f := newDeliveryFixture(t)
	f.declareFor(t, "coder", "call-1")
	f.queueTurn(t, "coder", "first job")
	// A group room: its members are not sub-agents.
	f.open(t, "rm-group", f.chat, room.KindGroup)
	groupSession := room.SessionIDFor("rm-group", "coder")
	if _, err := f.events.QueuedTurnCommands(context.Background(), groupSession); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string][2]string{
		"a group room":          {"rm-group", "coder"},
		"an agent not invited":  {f.roomID, "ghost"},
		"a room that is absent": {"rm-nothing", "coder"},
	} {
		w := f.interruptAgent(t, path[0], path[1])
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s: status = %d: %s", name, w.Code, w.Body.String())
		}
	}
	// Nothing was stopped by the refused calls.
	if items, _ := f.events.QueuedTurnCommands(context.Background(), f.session("coder")); len(items) != 1 {
		t.Fatalf("a refused call touched the queue: %d left", len(items))
	}
	if w := f.do(t, http.MethodGet, "/v1/rooms/"+f.roomID+"/agents/coder/interrupt", ""); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d", w.Code)
	}
}

func TestAgentInterruptEndpointRefusesTheRoomsOwner(t *testing.T) {
	f := newDeliveryFixture(t)
	// The room's creator ("pilot") is a member but not an invited sub-agent
	// session of the room.
	if w := f.interruptAgent(t, f.roomID, "pilot"); w.Code != http.StatusNotFound {
		t.Fatalf("owner status = %d: %s", w.Code, w.Body.String())
	}
}

// A sub-agent room that a task or another session opened (the task runner's
// loop rooms) is not a chat's: the phone's route does not reach it.
func TestAgentInterruptEndpointHidesARoomThatNoChatOpened(t *testing.T) {
	f := newDeliveryFixture(t)
	ctx := context.Background()
	if _, err := f.rooms.CreateRoomFrom(ctx, room.OriginSession, "rm-task", "pilot", "task-session-1", f.workDir, 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.rooms.Invite(ctx, "rm-task", "coder", room.SessionIDFor("rm-task", "coder"), "görev"); err != nil {
		t.Fatal(err)
	}
	if w := f.interruptAgent(t, "rm-task", "coder"); w.Code != http.StatusNotFound {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
}
