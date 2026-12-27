package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/sessionworker"
	"amadeus/internal/router"
)

// Tests for N39: a queued native turn whose conversation was saved but whose
// turn.completed never got written (the process died in between) is run
// again by the worker. The saved conversation already holds the turn, so the
// new attempt must not add its prompt, or its absorbed steers, a second time.

// dieOnceAfterSave makes the first save of turnID end its attempt before
// turn.completed, as a process dying in that window would.
func dieOnceAfterSave(t *testing.T, turnID string) {
	t.Helper()
	var once sync.Once
	afterNativeConversationSave = func(id string) error {
		var err error
		if id == turnID {
			once.Do(func() { err = errors.New("süreç öldü") })
		}
		return err
	}
	t.Cleanup(func() { afterNativeConversationSave = nil })
}

func countContent(msgs []harness.Message, role, content string) int {
	n := 0
	for _, m := range msgs {
		if m.Role == role && m.Content == content {
			n++
		}
	}
	return n
}

func wireUsers(req fakeOllamaRequest) []string {
	var out []string
	for _, m := range req.Messages {
		if m.Role == "user" {
			out = append(out, m.Content)
		}
	}
	return out
}

func savedConversation(t *testing.T, f *harnessFixture, session string) []harness.Message {
	t.Helper()
	saved, err := f.conversations.Load(session)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func TestRerunAfterSaveDoesNotAddThePromptAgain(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("cevap"), finalTurn("tekrar cevap")))
	f := newHarnessFixture(t, fake.start(t))
	dieOnceAfterSave(t, "turn-run")
	stop := startWorker(t, f)
	defer stop()

	postTurn(t, f, turnBody(f, "s-rerun", "cmd-run", "turn-run", "başla"))
	waitForCompletedTurnsOrDump(t, f, "s-rerun", 1)

	// The turn was done: the second attempt asks the model nothing.
	if fake.count() != 1 {
		t.Fatalf("model requests = %d, want 1 (second request users: %v)", fake.count(), wireUsers(fake.request(fake.count()-1)))
	}
	saved := savedConversation(t, f, "s-rerun")
	if countContent(saved, harness.RoleUser, "başla") != 1 || countContent(saved, harness.RoleAssistant, "cevap") != 1 || len(saved) != 2 {
		t.Fatalf("saved conversation = %+v", saved)
	}
	for _, m := range saved {
		if m.TurnID != "turn-run" {
			t.Fatalf("message not marked with its turn: %+v", m)
		}
	}
	types := eventTypes(t, f, "s-rerun")
	if countOf(types, "turn.completed") != 1 || countOf(types, "turn.failed") != 0 || countOf(types, "assistant.message") != 1 {
		t.Fatalf("events = %v", types)
	}
	if users := userMessages(t, f, "s-rerun"); len(users) != 1 {
		t.Fatalf("user.message events = %+v", users)
	}
	waitInboxStatus(t, f, "cmd-run", "completed")
}

// The same with a steer the turn absorbed: it is in the saved conversation
// once and is not handed to the model again; the queue counts it absorbed.
func TestRerunAfterSaveDoesNotAddAnAbsorbedSteerAgain(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("ilk cevap"), finalTurn("steer cevabı")), 0)
	f := newHarnessFixture(t, fake.start(t))
	dieOnceAfterSave(t, "turn-run")
	stop := startWorker(t, f)
	defer stop()

	postTurn(t, f, turnBody(f, "s-rerun-steer", "cmd-run", "turn-run", "başla"))
	fake.waitEntered(t, 0)
	postSteer(t, f, "turn-run", turnBody(f, "s-rerun-steer", "cmd-steer", "turn-steer", "bunu da yap"))
	fake.let(0)
	waitForCompletedTurnsOrDump(t, f, "s-rerun-steer", 1)

	if fake.count() != 2 {
		t.Fatalf("model requests = %d, want 2", fake.count())
	}
	saved := savedConversation(t, f, "s-rerun-steer")
	if countContent(saved, harness.RoleUser, "başla") != 1 || countContent(saved, harness.RoleUser, "bunu da yap") != 1 {
		t.Fatalf("saved conversation = %+v", saved)
	}
	steers := 0
	for _, u := range userMessages(t, f, "s-rerun-steer") {
		if u.commandID == "cmd-steer" {
			steers++
		}
	}
	if steers != 1 {
		t.Fatalf("steer user.message × %d, want 1", steers)
	}
	if st := inboxStatus(t, f, "cmd-steer"); st != sessionlog.StatusAbsorbed {
		t.Fatalf("steer status = %q", st)
	}
	types := eventTypes(t, f, "s-rerun-steer")
	if countOf(types, "turn.completed") != 1 || countOf(types, "turn.started") != 1 {
		t.Fatalf("events = %v", types)
	}
}

// A conversation saved before turns were marked carries no turn ids: the
// next turn runs on it as before and marks only what it adds.
func TestUnmarkedConversationRunsAsBefore(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("yeni cevap")))
	f := newHarnessFixture(t, fake.start(t))
	old := []harness.Message{
		{Role: harness.RoleUser, Content: "eski soru"},
		{Role: harness.RoleAssistant, Content: "eski cevap"},
	}
	if err := f.conversations.Save("s-old", old); err != nil {
		t.Fatal(err)
	}
	stop := startWorker(t, f)
	defer stop()

	postTurn(t, f, turnBody(f, "s-old", "cmd-new", "turn-new", "yeni soru"))
	waitForCompletedTurnsOrDump(t, f, "s-old", 1)

	if fake.count() != 1 {
		t.Fatalf("model requests = %d", fake.count())
	}
	if got := wireUsers(fake.request(0)); len(got) != 2 || got[0] != "eski soru" || got[1] != "yeni soru" {
		t.Fatalf("request users = %v", got)
	}
	saved := savedConversation(t, f, "s-old")
	if len(saved) != 4 || saved[0].TurnID != "" || saved[1].TurnID != "" || saved[2].TurnID != "turn-new" || saved[3].TurnID != "turn-new" {
		t.Fatalf("saved conversation = %+v", saved)
	}
}

// The same words written in two turns are two messages: the mark is the
// turn, not the text.
func TestSameTextInTwoTurnsStaysTwoMessages(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("bir"), finalTurn("iki")))
	f := newHarnessFixture(t, fake.start(t))
	stop := startWorker(t, f)
	defer stop()

	postTurn(t, f, turnBody(f, "s-same", "cmd-a", "turn-a", "devam"))
	waitForCompletedTurnsOrDump(t, f, "s-same", 1)
	postTurn(t, f, turnBody(f, "s-same", "cmd-b", "turn-b", "devam"))
	waitForCompletedTurnsOrDump(t, f, "s-same", 2)

	if fake.count() != 2 {
		t.Fatalf("model requests = %d", fake.count())
	}
	if got := wireUsers(fake.request(1)); len(got) != 2 || got[0] != "devam" || got[1] != "devam" {
		t.Fatalf("second request users = %v", got)
	}
	saved := savedConversation(t, f, "s-same")
	if countContent(saved, harness.RoleUser, "devam") != 2 || !harness.HasTurn(saved, "turn-a") || !harness.HasTurn(saved, "turn-b") {
		t.Fatalf("saved conversation = %+v", saved)
	}
}

// startWorkerAttempts runs a worker with its own retry budget and a short
// retry delay, so a test can choose whether a rerun is the final attempt.
func startWorkerAttempts(t *testing.T, f *harnessFixture, attempts int) func() {
	t.Helper()
	worker, err := sessionworker.New(sessionworker.Config{
		Store: f.deps.Events, OwnerID: "rerun-worker", Execute: f.deps.executeQueuedTurn,
		OnFinish: f.deps.clearFinishedTurnInterrupt, LeaseTTL: harnessWorkerLeaseTTL,
		PollInterval: 5 * time.Millisecond, RetryDelay: time.Millisecond, MaxAttempts: attempts,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	return func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

// terminalEvent returns the one terminal event of a turn.
func terminalEvent(t *testing.T, f *harnessFixture, session, turnID string) sessionlog.Event {
	t.Helper()
	events, err := f.events.After(context.Background(), session, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	var found []sessionlog.Event
	for _, e := range events {
		if e.TurnID == turnID && (e.Type == sessionlog.TurnCompleted || e.Type == sessionlog.TurnFailed || e.Type == sessionlog.TurnInterrupted) {
			found = append(found, e)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s/%s terminal events = %+v", session, turnID, found)
	}
	return found[0]
}

// A turn that stops at its turn limit returns no error and is saved, but it
// did not finish: rerun after that save, it must end the way the same
// attempt would have without the crash, not as plainly completed. Which end
// that is depends on the retry budget left (the recorder defers a failure
// while the worker could still retry), so both sides are compared at the
// same position: an attempt with retries left, and a final one.
func TestRerunAfterSaveOfATurnLimitStopEndsLikeTheUninterruptedRun(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		refAttempts, attempts int // the crash rerun is attempt 2
		wantType              sessionlog.Type
	}{
		{"retries left", 3, 3, sessionlog.TurnCompleted},
		{"final attempt", 1, 2, sessionlog.TurnFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Every request asks for another tool: one request fills a
			// one-turn limit.
			fake := newHeldOllama(func(int) (int, string) {
				return http.StatusOK, toolTurn("Read", `{"path":"notes.md"}`)
			})
			f := newHarnessFixture(t, fake.start(t))
			if err := os.WriteFile(filepath.Join(f.workDir, "notes.md"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}

			stop := startWorkerAttempts(t, f, tc.refAttempts)
			postTurn(t, f, turnBody(f, "s-ref", "cmd-ref", "turn-ref", "başla", `"max_turns":1`))
			waitInboxStatus(t, f, "cmd-ref", "completed")
			stop()
			ref := terminalEvent(t, f, "s-ref", "turn-ref")

			dieOnceAfterSave(t, "turn-crash")
			stop = startWorkerAttempts(t, f, tc.attempts)
			postTurn(t, f, turnBody(f, "s-crash", "cmd-crash", "turn-crash", "başla", `"max_turns":1`))
			waitInboxStatus(t, f, "cmd-crash", "completed")
			stop()
			got := terminalEvent(t, f, "s-crash", "turn-crash")

			if ref.Type != tc.wantType || got.Type != ref.Type || string(got.Payload) != string(ref.Payload) {
				t.Fatalf("rerun ended %s %s, uninterrupted %s %s", got.Type, got.Payload, ref.Type, ref.Payload)
			}
			if tc.wantType == sessionlog.TurnFailed && !strings.Contains(string(got.Payload), "tur sınırı") {
				t.Fatalf("failure payload = %s", got.Payload)
			}
			// One request each: the rerun asked the model nothing.
			if fake.count() != 2 {
				t.Fatalf("model requests = %d, want 2", fake.count())
			}
			saved := savedConversation(t, f, "s-crash")
			if countContent(saved, harness.RoleUser, "başla") != 1 || harness.TurnEndOf(saved, "turn-crash") == nil || harness.TurnEndOf(saved, "turn-crash").Stop == "" {
				t.Fatalf("saved conversation = %+v", saved)
			}
			types := eventTypes(t, f, "s-crash")
			if countOf(types, "turn.started") != 1 || len(userMessages(t, f, "s-crash")) != 1 {
				t.Fatalf("events = %v", types)
			}
		})
	}
}

// withRooms gives the fixture a room store and puts each session in a room of
// its own, so the room usage a turn records can be read back. Call it before
// the worker starts.
func withRooms(t *testing.T, f *harnessFixture, sessions ...string) map[string]string {
	t.Helper()
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	f.deps.Engine.Room = store
	rooms := map[string]string{}
	for _, session := range sessions {
		id := "rm-" + session
		if _, err := store.CreateRoom(context.Background(), id, "pilot", "creator-"+session, f.workDir,
			room.DefaultMaxTurns, room.DefaultMaxCostUSD); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Invite(context.Background(), id, "hera", session, "iş"); err != nil {
			t.Fatal(err)
		}
		rooms[session] = id
	}
	return rooms
}

func roomUsage(t *testing.T, f *harnessFixture, roomID string) (int, float64) {
	t.Helper()
	rm, err := f.deps.Engine.Room.Get(context.Background(), roomID)
	if err != nil {
		t.Fatal(err)
	}
	return rm.TotalTurns, rm.TotalCostUSD
}

// dieOnceAfterSaveEditing is dieOnceAfterSave that first rewrites the saved
// conversation with edit: the state another provider, or an older gateway,
// would have left on disk.
func dieOnceAfterSaveEditing(t *testing.T, f *harnessFixture, session, turnID string, edit func([]harness.Message)) {
	t.Helper()
	var once sync.Once
	afterNativeConversationSave = func(id string) error {
		var err error
		if id == turnID {
			once.Do(func() {
				saved, loadErr := f.conversations.Load(session)
				if loadErr != nil {
					t.Error(loadErr)
				}
				edit(saved)
				if saveErr := f.conversations.Save(session, saved); saveErr != nil {
					t.Error(saveErr)
				}
				err = errors.New("süreç öldü")
			})
		}
		return err
	}
	t.Cleanup(func() { afterNativeConversationSave = nil })
}

// A turn that ended normally, rerun after its conversation was saved, ends
// exactly as the uninterrupted run did: the same turn.completed payload, byte
// for byte (its done counters come from the saved conversation), and the same
// room usage.
func TestRerunAfterSaveOfANormalEndEndsLikeTheUninterruptedRun(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("cevap"), finalTurn("cevap")))
	f := newHarnessFixture(t, fake.start(t))
	rooms := withRooms(t, f, "s-ref", "s-crash")

	stop := startWorkerAttempts(t, f, 3)
	postTurn(t, f, turnBody(f, "s-ref", "cmd-ref", "turn-ref", "başla"))
	waitInboxStatus(t, f, "cmd-ref", "completed")
	stop()
	ref := terminalEvent(t, f, "s-ref", "turn-ref")

	dieOnceAfterSave(t, "turn-crash")
	stop = startWorkerAttempts(t, f, 3)
	postTurn(t, f, turnBody(f, "s-crash", "cmd-crash", "turn-crash", "başla"))
	waitInboxStatus(t, f, "cmd-crash", "completed")
	stop()
	got := terminalEvent(t, f, "s-crash", "turn-crash")

	if ref.Type != sessionlog.TurnCompleted || !strings.Contains(string(ref.Payload), `"input_tokens":10`) {
		t.Fatalf("uninterrupted end = %s %s", ref.Type, ref.Payload)
	}
	if got.Type != ref.Type || string(got.Payload) != string(ref.Payload) {
		t.Fatalf("rerun ended %s %s, uninterrupted %s %s", got.Type, got.Payload, ref.Type, ref.Payload)
	}
	if fake.count() != 2 {
		t.Fatalf("model requests = %d, want 2", fake.count())
	}
	refTurns, refCost := roomUsage(t, f, rooms["s-ref"])
	gotTurns, gotCost := roomUsage(t, f, rooms["s-crash"])
	if refTurns != 1 || gotTurns != refTurns || gotCost != refCost {
		t.Fatalf("room usage: rerun %d turns $%v, uninterrupted %d turns $%v", gotTurns, gotCost, refTurns, refCost)
	}
}

// The local model in these tests reports no cost. A provider that does leaves
// it in the saved end (the same value as the done event and the Run's result,
// TestNormalEndIsMarkedWithItsDoneEvent); the rerun reports it in
// turn.completed and charges it to the room, as the uninterrupted run would.
func TestRerunAfterSaveCountsTheTurnsCost(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("cevap")))
	f := newHarnessFixture(t, fake.start(t))
	rooms := withRooms(t, f, "s-cost")
	dieOnceAfterSaveEditing(t, f, "s-cost", "turn-cost", func(saved []harness.Message) {
		cost := 0.5
		harness.TurnEndOf(saved, "turn-cost").CostUSD = &cost
	})
	stop := startWorkerAttempts(t, f, 3)
	postTurn(t, f, turnBody(f, "s-cost", "cmd-cost", "turn-cost", "başla"))
	waitInboxStatus(t, f, "cmd-cost", "completed")
	stop()

	got := terminalEvent(t, f, "s-cost", "turn-cost")
	if got.Type != sessionlog.TurnCompleted || !strings.Contains(string(got.Payload), `"cost_usd":0.5`) ||
		!strings.Contains(string(got.Payload), `"input_tokens":10`) {
		t.Fatalf("rerun ended %s %s", got.Type, got.Payload)
	}
	if turns, cost := roomUsage(t, f, rooms["s-cost"]); turns != 1 || cost != 0.5 {
		t.Fatalf("room usage = %d turns $%v, want 1 turn $0.5", turns, cost)
	}
}

// A conversation saved with turn marks but without the end (before TurnEnd
// existed) is rerun as before it: an empty done, the turn counted at no cost.
func TestRerunAfterSaveWithoutATurnEndCompletesEmpty(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("cevap")))
	f := newHarnessFixture(t, fake.start(t))
	rooms := withRooms(t, f, "s-legacy")
	dieOnceAfterSaveEditing(t, f, "s-legacy", "turn-legacy", func(saved []harness.Message) {
		for i := range saved {
			saved[i].TurnEnd = nil
		}
	})
	stop := startWorkerAttempts(t, f, 3)
	postTurn(t, f, turnBody(f, "s-legacy", "cmd-legacy", "turn-legacy", "başla"))
	waitInboxStatus(t, f, "cmd-legacy", "completed")
	stop()

	got := terminalEvent(t, f, "s-legacy", "turn-legacy")
	want, err := json.Marshal(router.StreamEvent{Type: "done"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != sessionlog.TurnCompleted || string(got.Payload) != string(want) {
		t.Fatalf("rerun ended %s %s, want %s", got.Type, got.Payload, want)
	}
	if fake.count() != 1 {
		t.Fatalf("model requests = %d, want 1", fake.count())
	}
	if turns, cost := roomUsage(t, f, rooms["s-legacy"]); turns != 1 || cost != 0 {
		t.Fatalf("room usage = %d turns $%v, want 1 turn $0", turns, cost)
	}
}
