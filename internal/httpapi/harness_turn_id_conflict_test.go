package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/sessionlog"
)

// A turn id names one turn of a session and belongs to the command that
// queued or started it. Another command arriving with it is refused at
// acceptance (409) on every endpoint that takes a turn; a replay of the same
// command id is not another command and is accepted as before.

// wantTurnConflict posts body and expects the turn-conflict 409.
func wantTurnConflict(t *testing.T, f *harnessFixture, path, body string) {
	t.Helper()
	w := f.do(t, http.MethodPost, path, body)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), harnessTurnConflictMessage) {
		t.Fatalf("%s = %d %s, want 409 turn conflict", path, w.Code, w.Body.String())
	}
}

// inInbox reports whether commandID was ever enqueued. The probe goes to a
// session of its own, so an absent id leaves only a harmless probe row.
func inInbox(t *testing.T, f *harnessFixture, commandID string) bool {
	t.Helper()
	res, err := f.events.Enqueue(context.Background(), sessionlog.Command{
		ID: commandID, SessionID: "probe-" + commandID, Type: "probe",
	}, time.Time{})
	if err != nil && res.Item.Command.ID == "" {
		t.Fatal(err)
	}
	return res.Replayed
}

func TestAnotherCommandWithAFinishedTurnsIDIsRefused(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("bir cevap")))
	f := newHarnessFixture(t, fake.start(t))
	stop := startWorker(t, f)
	defer stop()

	postTurn(t, f, turnBody(f, "s-reuse", "cmd-a", "turn-x", "bir"))
	waitInboxStatus(t, f, "cmd-a", "completed")
	eventsBefore := eventTypes(t, f, "s-reuse")
	savedBefore := savedConversation(t, f, "s-reuse")

	wantTurnConflict(t, f, "/v1/harness/turns", turnBody(f, "s-reuse", "cmd-b", "turn-x", "iki"))
	wantTurnConflict(t, f, "/v1/harness/stream", turnBody(f, "s-reuse", "cmd-c", "turn-x", "üç"))

	// Give a worker the chance to run anything that slipped in.
	time.Sleep(50 * time.Millisecond)
	if fake.count() != 1 {
		t.Fatalf("model requests = %d, want 1", fake.count())
	}
	if got := eventTypes(t, f, "s-reuse"); len(got) != len(eventsBefore) {
		t.Fatalf("events %v -> %v", eventsBefore, got)
	}
	if got := savedConversation(t, f, "s-reuse"); len(got) != len(savedBefore) {
		t.Fatalf("conversation %+v -> %+v", savedBefore, got)
	}
	for _, id := range []string{"cmd-b", "cmd-c"} {
		if inInbox(t, f, id) {
			t.Fatalf("%s was queued", id)
		}
	}
}

func TestAnotherCommandWithAQueuedOrRunningTurnsIDIsRefused(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("bir cevap"), finalTurn("iki cevap")), 0)
	f := newHarnessFixture(t, fake.start(t))

	// Queued: no worker yet.
	postTurn(t, f, turnBody(f, "s-live", "cmd-run", "turn-run", "bir"))
	postTurn(t, f, turnBody(f, "s-live", "cmd-wait", "turn-wait", "iki"))
	wantTurnConflict(t, f, "/v1/harness/turns", turnBody(f, "s-live", "cmd-q1", "turn-wait", "x"))
	wantTurnConflict(t, f, "/v1/harness/stream", turnBody(f, "s-live", "cmd-q2", "turn-run", "x"))

	// Running: the first turn holds its model request.
	stop := startWorker(t, f)
	defer stop()
	fake.waitEntered(t, 0)
	wantTurnConflict(t, f, "/v1/harness/turns", turnBody(f, "s-live", "cmd-r1", "turn-run", "x"))
	// A steer runs under a turn id of its own; it cannot take the turn it
	// is addressed to, nor one still waiting in the queue.
	wantTurnConflict(t, f, "/v1/harness/turns/turn-run/steer", turnBody(f, "s-live", "cmd-r2", "turn-run", "x"))
	wantTurnConflict(t, f, "/v1/harness/turns/turn-run/steer", turnBody(f, "s-live", "cmd-r3", "turn-wait", "x"))

	fake.let(0)
	waitInboxStatus(t, f, "cmd-wait", "completed")
	if fake.count() != 2 {
		t.Fatalf("model requests = %d, want 2", fake.count())
	}
	types := eventTypes(t, f, "s-live")
	if countOf(types, "turn.started") != 2 || countOf(types, "turn.completed") != 2 || len(userMessages(t, f, "s-live")) != 2 {
		t.Fatalf("events = %v", types)
	}
	for _, id := range []string{"cmd-q1", "cmd-q2", "cmd-r1", "cmd-r2", "cmd-r3"} {
		if inInbox(t, f, id) {
			t.Fatalf("%s was queued", id)
		}
	}
}

func TestTheSameCommandResentWithItsTurnIDIsStillAReplay(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("bir cevap")))
	f := newHarnessFixture(t, fake.start(t))
	body := turnBody(f, "s-again", "cmd-a", "turn-x", "bir")

	postTurn(t, f, body)
	w := f.do(t, http.MethodPost, "/v1/harness/turns", body)
	var queued harnessTurnResponse
	if err := json.Unmarshal(w.Body.Bytes(), &queued); err != nil || w.Code != http.StatusAccepted || !queued.Replayed {
		t.Fatalf("resend while queued = %d %s", w.Code, w.Body.String())
	}
	stop := startWorker(t, f)
	defer stop()
	waitInboxStatus(t, f, "cmd-a", "completed")
	w = f.do(t, http.MethodPost, "/v1/harness/turns", body)
	if err := json.Unmarshal(w.Body.Bytes(), &queued); err != nil || w.Code != http.StatusAccepted || !queued.Replayed || queued.Status != "completed" {
		t.Fatalf("resend after completion = %d %s", w.Code, w.Body.String())
	}

	time.Sleep(50 * time.Millisecond)
	if fake.count() != 1 {
		t.Fatalf("model requests = %d, want 1", fake.count())
	}
	types := eventTypes(t, f, "s-again")
	if countOf(types, "turn.started") != 1 || countOf(types, "turn.completed") != 1 || len(userMessages(t, f, "s-again")) != 1 {
		t.Fatalf("events = %v", types)
	}
}

func TestATurnIDIsFreeInAnotherSession(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("bir cevap"), finalTurn("iki cevap")))
	f := newHarnessFixture(t, fake.start(t))
	stop := startWorker(t, f)
	defer stop()

	postTurn(t, f, turnBody(f, "s-one", "cmd-a", "turn-x", "bir"))
	waitInboxStatus(t, f, "cmd-a", "completed")
	postTurn(t, f, turnBody(f, "s-two", "cmd-b", "turn-x", "iki"))
	waitInboxStatus(t, f, "cmd-b", "completed")

	if fake.count() != 2 {
		t.Fatalf("model requests = %d, want 2", fake.count())
	}
	if saved := savedConversation(t, f, "s-two"); countContent(saved, "user", "iki") != 1 || countContent(saved, "assistant", "iki cevap") != 1 {
		t.Fatalf("saved conversation = %+v", saved)
	}
}

// Two commands racing for one turn id: exactly one is accepted.
func TestConcurrentCommandsForOneTurnIDAcceptExactlyOne(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	for round := 0; round < 20; round++ {
		session, turn := fmt.Sprintf("s-race-%d", round), fmt.Sprintf("turn-%d", round)
		var wg sync.WaitGroup
		codes := make([]int, 2)
		start := make(chan struct{})
		for i := range codes {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				body := turnBody(f, session, fmt.Sprintf("cmd-%d-%d", round, i), turn, "x")
				<-start
				codes[i] = f.do(t, http.MethodPost, "/v1/harness/turns", body).Code
			}(i)
		}
		close(start)
		wg.Wait()
		accepted, refused := 0, 0
		for _, code := range codes {
			switch code {
			case http.StatusAccepted:
				accepted++
			case http.StatusConflict:
				refused++
			}
		}
		if accepted != 1 || refused != 1 {
			t.Fatalf("round %d codes = %v", round, codes)
		}
	}
}
