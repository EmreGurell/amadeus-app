package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/chatresume"
	"amadeus/internal/harness/room"
)

// H6.1d fix round 2: a result the gateway cannot hand to the parent is released
// to the client's delivery; it is collected only when WaitAgent returned it,
// the person cancelled, or the chat is gone.

// resultState is "pending" (the wake owns it), "collected" or "released".
func (w *subagentWakeNative) resultState(t *testing.T, roomID, agentID string) string {
	t.Helper()
	row, found, err := w.rooms.ResultFor(context.Background(), roomID, agentID)
	if err != nil || !found {
		t.Fatalf("no row: %v", err)
	}
	switch {
	case row.Collected:
		return "collected"
	case row.Released:
		return "released"
	}
	return "pending"
}

func (w *subagentWakeNative) waitState(t *testing.T, roomID, agentID, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for w.resultState(t, roomID, agentID) != want {
		if time.Now().After(deadline) {
			t.Fatalf("result of %s is %s, want %s", agentID, w.resultState(t, roomID, agentID), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// reachesTheClient: the result is in the chat's pending list once, and no
// second wake turn follows.
func (w *subagentWakeNative) reachesTheClient(t *testing.T, wakes int) {
	t.Helper()
	got := w.pendingOf(t)
	n := 0
	for _, m := range got {
		if strings.Contains(m.Content, "bitti") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("the result is %d time(s) in the pending list: %+v", n, got)
	}
	if turns := w.quiet(t); turns != wakes {
		t.Fatalf("%d wake turns, want %d", turns, wakes)
	}
}

func failingProvider(w *subagentWakeNative, n int) {
	for i := 0; i < n; i++ {
		w.llm.queue(llmStatus(http.StatusBadRequest, `{"error":"bad"}`))
	}
}

// Released: the wake turn ended and WaitAgent did not return the result.
func TestWakeTurnThatSkippedWaitAgentReleasesTheResult(t *testing.T) {
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker")
	w.person(t, nil)
	w.llm.queue(sseText("Gördüm."))
	w.complete(t, "rm-1", "worker")
	w.nextWake(t)
	w.waitState(t, "rm-1", "worker", "released")
	w.reachesTheClient(t, 1)
}

// A turn that fails is retried (twice at most) and then the result is released;
// the count is kept in the table.
func TestFailedWakeTurnsAreRetriedThenReleased(t *testing.T) {
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker")
	w.person(t, nil)
	failingProvider(w, 40)
	w.complete(t, "rm-1", "worker")
	for i := 0; i < 3; i++ {
		w.nextWake(t)
	}
	w.waitState(t, "rm-1", "worker", "released")
	w.reachesTheClient(t, 3)
}

func TestWakeFailureCountSurvivesARestart(t *testing.T) {
	w := newSubagentWakeNative(t)
	// The first wait is long, so the old watcher does not try again before it
	// is stopped; a new one has no hold and reads the count from the table.
	subagentWakeRetrySteps = []time.Duration{time.Hour, 40 * time.Millisecond}
	w.openRoom(t, "rm-1", "worker")
	w.person(t, nil)
	failingProvider(w, 40)
	w.complete(t, "rm-1", "worker")
	w.nextWake(t)
	w.sub.Close()
	list, _ := w.rooms.UncollectedResults(context.Background())
	if len(list) != 1 || list[0].Tries != 1 {
		t.Fatalf("after the first failed turn: %+v", list)
	}
	fresh := newChatSubagentWake(w.sub.starter, t.Logf)
	t.Cleanup(fresh.Close)
	// The new watcher takes the turn hooks over, as a new process would have them.
	w.deps.subagentWake = fresh
	w.sub.starter.deps.turnStarted, w.sub.starter.deps.turnFinished = fresh.turnStarted, fresh.turnFinished
	fresh.start()
	w.nextWake(t)
	w.nextWake(t)
	w.waitState(t, "rm-1", "worker", "released")
	w.reachesTheClient(t, 3)
}

// The chain is spent: released, not held back until the person writes.
func TestSpentChainReleasesTheResultToTheClient(t *testing.T) {
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker")
	w.person(t, nil)
	for i := 0; i < subagentWakeMaxChain; i++ {
		if _, _, err := w.rooms.ClaimWakeChain(context.Background(), w.chat, subagentWakeMaxChain); err != nil {
			t.Fatal(err)
		}
	}
	before := w.llm.count()
	w.complete(t, "rm-1", "worker")
	w.waitState(t, "rm-1", "worker", "released")
	w.reachesTheClient(t, 0)
	if w.llm.count() != before {
		t.Fatal("a turn ran past the bound")
	}
	// The client's delivery is a marked room_update: the chain stays.
	if got := w.chainNow(t); got != subagentWakeMaxChain {
		t.Fatalf("chain %d", got)
	}
}

func TestStaleResultIsReleased(t *testing.T) {
	old := subagentWakeMaxLate
	subagentWakeMaxLate = time.Nanosecond
	t.Cleanup(func() { subagentWakeMaxLate = old })
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker")
	w.person(t, nil)
	w.complete(t, "rm-1", "worker")
	w.waitState(t, "rm-1", "worker", "released")
	w.reachesTheClient(t, 0)
}

func TestPlanModeChatReleasesTheResult(t *testing.T) {
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker")
	w.person(t, nil)
	state, _, _ := w.rooms.WakeState(context.Background(), w.chat)
	var recipe chatResumeRecipe
	if err := json.Unmarshal(state.Recipe, &recipe); err != nil {
		t.Fatal(err)
	}
	recipe.PlanMode = true
	data, _ := json.Marshal(recipe)
	if err := w.rooms.SaveWakeRecipe(context.Background(), w.chat, data); err != nil {
		t.Fatal(err)
	}
	w.complete(t, "rm-1", "worker")
	w.waitState(t, "rm-1", "worker", "released")
	w.reachesTheClient(t, 0)
}

// A released result is not delivered twice, and not by the wake again.
func TestReleasedResultIsOnlyTheClients(t *testing.T) {
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker")
	w.person(t, nil)
	w.llm.queue(sseText("Gördüm."))
	w.complete(t, "rm-1", "worker")
	w.nextWake(t)
	w.waitState(t, "rm-1", "worker", "released")
	if pending := w.sub.pending(w.chat); pending != nil {
		t.Fatalf("the strip shows a released result: %v", pending)
	}
}

// A hold on the shared count that fails: no turn, the intent is kept.
func TestChainCounterErrorStartsNoWakeTurn(t *testing.T) {
	var hits atomic.Int32
	wakeChainClaim = func(ctx context.Context, store *room.Store, chatID string, max int) (int, bool, error) {
		hits.Add(1)
		return 0, false, errors.New("store down")
	}
	t.Cleanup(func() { wakeChainClaim = defaultWakeChainClaim })
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker")
	w.person(t, nil)
	before := w.llm.count()
	w.complete(t, "rm-1", "worker")
	// Three tries, then the result is released.
	w.waitState(t, "rm-1", "worker", "released")
	if hits.Load() != 3 || w.llm.count() != before || len(w.wakeTurns(t)) != 0 {
		t.Fatalf("claims %d, model calls %d (before %d), wake turns %d", hits.Load(), w.llm.count(), before, len(w.wakeTurns(t)))
	}
	w.reachesTheClient(t, 0)
}

func TestScheduleWakeupIsKeptWhileTheCounterFails(t *testing.T) {
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker")
	in := w.armScheduleWakeup(t)
	for i := 0; i < subagentWakeMaxChain; i++ {
		if _, _, err := w.rooms.ClaimWakeChain(context.Background(), w.chat, subagentWakeMaxChain); err != nil {
			t.Fatal(err)
		}
	}
	// The count is five and the store fails: a sixth turn must not open.
	var hits atomic.Int32
	wakeChainClaim = func(ctx context.Context, store *room.Store, chatID string, max int) (int, bool, error) {
		hits.Add(1)
		return 0, false, errors.New("store down")
	}
	t.Cleanup(func() { wakeChainClaim = defaultWakeChainClaim })
	before := w.llm.count()
	w.clock.until(t, in.FireAt, func() bool { return hits.Load() > 0 })
	time.Sleep(200 * time.Millisecond)
	if w.llm.count() != before {
		t.Fatal("a sixth automatic turn opened while the count failed")
	}
	now, ok, _ := w.deps.wakeup.sched.Get(w.chat)
	if !ok || now.Status != chatresume.StatusArmed {
		t.Fatalf("the intent was not kept: %+v %v", now, ok)
	}
}

// The delivered seq: a collected result never reaches the client's delivery,
// also when the feature is switched off or the gateway starts without it.
func TestCollectedResultNeverFallsToTheClientDelivery(t *testing.T) {
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker")
	w.person(t, nil)
	w.llm.queue(sseTools(waitAgentCall("wa", "rm-1", 0)), sseText("Aldım."))
	w.complete(t, "rm-1", "worker")
	w.nextWake(t)
	w.waitState(t, "rm-1", "worker", "collected")
	w.holdWake()
	w.deps.subagentWake = nil
	for _, m := range w.pendingOf(t) {
		if strings.Contains(m.Content, "bitti") {
			t.Fatalf("a collected result in the delivery with the wake off: %+v", m)
		}
	}
}

// A result held by the wake that is later delivered with the wake off: no loss.
func TestPendingResultIsDeliveredWhenTheWakeIsSwitchedOff(t *testing.T) {
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker")
	w.person(t, nil)
	w.holdWake()
	w.complete(t, "rm-1", "worker")
	w.deps.subagentWake = nil
	got := 0
	for _, m := range w.pendingOf(t) {
		if strings.Contains(m.Content, "bitti") {
			got++
		}
	}
	if got != 1 {
		t.Fatalf("the uncollected result is %d times in the delivery", got)
	}
}
