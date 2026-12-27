package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/chatjournal"
	"amadeus/internal/chatresume"
	"amadeus/internal/harness/room"
	"amadeus/internal/turnregistry"
)

// H6.1d: a sub-agent's result wakes the main chat, end to end in the gateway's
// native main chat with a fake model.

const wakeSchema = `{"properties":{"summary":{"type":"string"}},"required":["summary"],"type":"object"}`

type subagentWakeNative struct {
	*nativeChatFixture
	cj    *ChatJournal
	rooms *room.Store
	sub   *chatSubagentWake
	clock *resumeClock
	chat  string
	cli   string
	seen  map[string]bool
}

// newSubagentWakeNative is a native main chat (agent kirke) with the wake on,
// short timings, and a chat that has had one turn.
func newSubagentWakeNative(t *testing.T, opts ...HandlerOption) *subagentWakeNative {
	t.Helper()
	oldWindow, oldRetry, oldSteps := subagentWakeWindow, subagentWakeRetry, subagentWakeRetrySteps
	subagentWakeWindow, subagentWakeRetry = 40*time.Millisecond, 120*time.Millisecond
	subagentWakeRetrySteps = []time.Duration{40 * time.Millisecond, 80 * time.Millisecond}
	t.Cleanup(func() { subagentWakeWindow, subagentWakeRetry, subagentWakeRetrySteps = oldWindow, oldRetry, oldSteps })
	w := &subagentWakeNative{seen: map[string]bool{}}
	w.cj, _ = openTestChatJournal(t, chatjournal.Options{})
	w.clock = newResumeClock(time.Now())
	sched := openResumeScheduler(t, filepath.Join(t.TempDir(), "chat-wakeup"), w.clock)
	t.Cleanup(func() { _ = sched.Close() })
	all := append([]HandlerOption{WithSubagentWake(true), WithChatWakeup(sched, true, time.UTC), WithChatJournal(w.cj)}, opts...)
	w.nativeChatFixture = newNativeChatFixture(t, all...)
	rooms, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rooms.Close() })
	w.rooms = rooms
	w.deps.Engine.Room = rooms
	w.sub = w.deps.subagentWake
	if w.sub == nil {
		t.Fatal("the wake was not built")
	}
	t.Cleanup(w.sub.Close)
	w.llm.queue(sseText("merhaba"))
	session, _, _ := w.runTurn(t, map[string]any{"approval_mode": "full_auto", "conversation_id": "c1"})
	w.chat, w.cli = session.SessionID, session.CLISessionID
	return w
}

// person runs a person's turn of the chat.
func (w *subagentWakeNative) person(t *testing.T, extra map[string]any) []turnregistry.Event {
	t.Helper()
	w.llm.queue(sseText("tamam"))
	body := map[string]any{"cli_session_id": w.cli, "approval_mode": "full_auto", "conversation_id": "c1"}
	for k, v := range extra {
		body[k] = v
	}
	_, _, events := w.runTurn(t, body)
	return events
}

// openRoom makes a sub-agent room the chat opened, with the agents invited
// under a schema (their results pending).
func (w *subagentWakeNative) openRoom(t *testing.T, roomID string, agentIDs ...string) {
	t.Helper()
	ctx := context.Background()
	if _, err := w.rooms.CreateRoomFrom(ctx, room.OriginChat, roomID, "kirke", w.chat, t.TempDir(), 0, 0); err != nil {
		t.Fatal(err)
	}
	for _, id := range agentIDs {
		w.invite(t, roomID, id, "call-"+id)
	}
}

func (w *subagentWakeNative) invite(t *testing.T, roomID, agentID, ref string) {
	t.Helper()
	ctx := context.Background()
	if _, err := w.rooms.Invite(ctx, roomID, agentID, room.SessionIDFor(roomID, agentID), "do it"); err != nil {
		t.Fatal(err)
	}
	if err := w.rooms.DeclareResultFor(ctx, roomID, agentID, wakeSchema, "task-"+ref, ref); err != nil {
		t.Fatal(err)
	}
}

func (w *subagentWakeNative) complete(t *testing.T, roomID, agentID string) {
	t.Helper()
	if _, err := w.rooms.CompleteResult(context.Background(), roomID, agentID, json.RawMessage(`{"summary":"bitti"}`)); err != nil {
		t.Fatal(err)
	}
}

// wakeTurns are the chat's sub-agent wake turns started so far.
func (w *subagentWakeNative) wakeTurns(t *testing.T) []turnregistry.Info {
	t.Helper()
	rec := doRequest(t, w.handler, http.MethodGet, "/v1/chat/turns", "", nil)
	var turns []turnregistry.Info
	if err := json.Unmarshal(rec.Body.Bytes(), &turns); err != nil {
		t.Fatal(err)
	}
	var out []turnregistry.Info
	for _, info := range turns {
		if info.SessionID == w.chat && info.AutoResume == subagentWakeInputKind {
			out = append(out, info)
		}
	}
	return out
}

// nextWake waits for a wake turn that has not been read yet and returns its
// events once it ended.
func (w *subagentWakeNative) nextWake(t *testing.T) (turnregistry.Info, []turnregistry.Event) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, info := range w.wakeTurns(t) {
			if !w.seen[info.TurnID] {
				w.seen[info.TurnID] = true
				return info, readTurn(t, w.server.URL, info.TurnID)
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no wake turn started")
	return turnregistry.Info{}, nil
}

// quiet waits long enough for any wake to have started and says how many there
// are now.
func (w *subagentWakeNative) quiet(t *testing.T) int {
	t.Helper()
	time.Sleep(6 * subagentWakeRetry)
	return len(w.wakeTurns(t))
}

func (w *subagentWakeNative) collected(t *testing.T, roomID, agentID string) bool {
	t.Helper()
	row, found, err := w.rooms.ResultFor(context.Background(), roomID, agentID)
	if err != nil || !found {
		t.Fatalf("no row: %v", err)
	}
	return row.Collected
}

func waitAgentCall(id, roomID string, timeout int) llmCall {
	args, _ := json.Marshal(map[string]any{"room_id": roomID, "timeout_s": timeout})
	return llmCall{id, "WaitAgent", string(args)}
}

// Acceptance 1: the parent's turn is over and the result is ok: one wake turn,
// the model collects the object with WaitAgent, and nothing wakes twice.
func TestSubagentResultWakesAnIdleChatOnce(t *testing.T) {
	var bodies []chatStreamRequest
	subagentWakeBodySeen = func(b chatStreamRequest) { bodies = append(bodies, b) }
	t.Cleanup(func() { subagentWakeBodySeen = nil })
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker")
	w.person(t, nil) // a turn that ends with the room open: its recipe is kept
	w.llm.queue(sseTools(waitAgentCall("wa", "rm-1", 0)), sseText("Çalışan bitirdi."))
	w.complete(t, "rm-1", "worker")

	info, events := w.nextWake(t)
	if info.AutoResume != subagentWakeInputKind || !strings.HasPrefix(info.ClientMessageID, subagentWakeMessagePrefix) {
		t.Fatalf("listed %+v", info)
	}
	if last := events[len(events)-1]; last.Type != "done" {
		t.Fatalf("wake turn: %s", turnEventTypes(events))
	}
	got := resultsByCall(events)["wa"]
	if got.IsError || !strings.Contains(got.Output, `"status":"ok"`) || !strings.Contains(got.Output, `"summary":"bitti"`) {
		t.Fatalf("WaitAgent in the wake turn: %+v", got)
	}
	// What the model was told: fixed text with the ids, never the result.
	users := resumeUserTexts(w.llm.request(t, w.llm.count()-2))
	prompt := users[len(users)-1]
	if !strings.Contains(prompt, "[Amadeus sub-agent result]") || !strings.Contains(prompt, "room_id rm-1, agent_id worker: ok") ||
		!strings.Contains(prompt, "WaitAgent") || strings.Contains(prompt, "bitti") {
		t.Fatalf("the wake's message: %q", prompt)
	}
	if len(bodies) != 1 || bodies[0].wakeup == nil || !bodies[0].wakeup.subagent || bodies[0].wakeup.chain != 1 || !bodies[0].gatewayTurn() {
		t.Fatalf("bodies %+v", bodies)
	}
	row, data := journalUserMessage(t, w.handler, w.cj, info.TurnID)
	if !strings.HasPrefix(row.ClientMessageID, subagentWakeMessagePrefix) || string(data.Input) != subagentWakeInputMarker || !strings.HasPrefix(data.Text, "Yardımcı bot sonucu: ") {
		t.Fatalf("journal %+v %+v", row, data)
	}
	if !w.collected(t, "rm-1", "worker") {
		t.Fatal("the result is not collected after the wake turn")
	}
	if n := w.quiet(t); n != 1 {
		t.Fatalf("%d wake turns, want 1", n)
	}
}

// Acceptance 2: the parent collected the result itself in its own turn.
func TestParentThatWaitedItselfIsNotWoken(t *testing.T) {
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker")
	w.person(t, nil)
	w.llm.queue(sseTools(waitAgentCall("wa", "rm-1", 30)), sseText("Aldım."))
	s := w.start(t, map[string]any{"cli_session_id": w.cli, "approval_mode": "full_auto", "conversation_id": "c1"})
	s.expect(t, "session")
	time.Sleep(150 * time.Millisecond) // WaitAgent is waiting; the window and a retry pass
	w.complete(t, "rm-1", "worker")
	events := s.rest(t)
	if got := resultsByCall(events)["wa"]; got.IsError || !strings.Contains(got.Output, `"status":"ok"`) {
		t.Fatalf("WaitAgent: %+v", got)
	}
	if n := w.quiet(t); n != 0 {
		t.Fatalf("%d wake turns after the parent collected it, want 0", n)
	}
	if !w.collected(t, "rm-1", "worker") {
		t.Fatal("not collected")
	}
}

// Acceptance 3: the result came while the parent's turn ran and the parent did
// not collect it: the wake waits for the turn's end, then comes.
func TestResultDuringABusyTurnWakesAfterItsEnd(t *testing.T) {
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker", "other")
	w.person(t, nil)
	// The parent waits for "other" only; "worker" finishes meanwhile.
	args, _ := json.Marshal(map[string]any{"room_id": "rm-1", "agent_id": "other", "timeout_s": 30})
	w.llm.queue(sseTools(llmCall{"wo", "WaitAgent", string(args)}), sseText("Diğerini aldım."))
	s := w.start(t, map[string]any{"cli_session_id": w.cli, "approval_mode": "full_auto", "conversation_id": "c1"})
	s.expect(t, "session")
	w.complete(t, "rm-1", "worker")
	time.Sleep(6 * subagentWakeRetry) // retries find the chat busy
	if n := len(w.wakeTurns(t)); n != 0 {
		t.Fatalf("woken while the turn ran: %d", n)
	}
	w.llm.queue(sseTools(waitAgentCall("wa", "rm-1", 0)), sseText("Çalışan da bitti."))
	w.complete(t, "rm-1", "other")
	s.rest(t)

	_, events := w.nextWake(t)
	if got := resultsByCall(events)["wa"]; got.IsError || !strings.Contains(got.Output, `"agent_id":"worker","status":"ok"`) {
		t.Fatalf("the wake turn's WaitAgent: %+v", got)
	}
	users := resumeUserTexts(w.llm.request(t, w.llm.count()-2))
	if prompt := users[len(users)-1]; strings.Contains(prompt, "agent_id other") {
		t.Fatalf("the collected result was named: %q", prompt)
	}
	if w.quiet(t) != 1 {
		t.Fatal("more than one wake turn")
	}
}

// Acceptance 4: two results in the window are one turn; failed wakes; the
// agent's own stop (interrupted) and the parent's close (closed) do not.
func TestResultsAreGatheredAndOnlyOkAndFailedWake(t *testing.T) {
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "a", "b", "c", "d")
	w.person(t, nil)
	w.llm.queue(sseText("Hepsi hazır."))
	ctx := context.Background()
	w.complete(t, "rm-1", "a")
	if _, err := w.rooms.FailResult(ctx, "rm-1", "b", "no result returned", "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.rooms.CloseResult(ctx, "rm-1", "c", room.ResultInterrupted, "stopped", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := w.rooms.CloseResult(ctx, "rm-1", "d", room.ResultClosed, "closed", ""); err != nil {
		t.Fatal(err)
	}
	w.nextWake(t)
	users := resumeUserTexts(w.llm.request(t, w.llm.count()-1))
	prompt := users[len(users)-1]
	if !strings.Contains(prompt, "agent_id a: ok") || !strings.Contains(prompt, "agent_id b: failed") ||
		strings.Contains(prompt, "agent_id c") || strings.Contains(prompt, "agent_id d") {
		t.Fatalf("the wake's message: %q", prompt)
	}
	if w.quiet(t) != 1 {
		t.Fatal("more than one wake turn")
	}
}

// Acceptance 5: a wake turn that never calls WaitAgent: no second wake (the
// result is released to the client's delivery, see the fix 2 tests).
func TestWakeTurnWithoutWaitAgentDoesNotWakeAgain(t *testing.T) {
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker")
	w.person(t, nil)
	w.llm.queue(sseText("Gördüm."))
	w.complete(t, "rm-1", "worker")
	w.nextWake(t)
	if n := w.quiet(t); n != 1 {
		t.Fatalf("%d wake turns, want 1", n)
	}
	if w.resultState(t, "rm-1", "worker") != "released" {
		t.Fatal("the result is not released")
	}
}

// Acceptance 6: five wakes in a row, then none; the person's message counts
// from none again and delivers what was held.
func TestWakeChainLimitAndThePersonsReset(t *testing.T) {
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker")
	w.person(t, nil)
	for i := 1; i <= subagentWakeMaxChain; i++ {
		w.llm.queue(sseText("tur"))
		w.complete(t, "rm-1", "worker")
		w.nextWake(t)
		// The next invite of the same agent: a new result.
		w.invite(t, "rm-1", "worker", "call-again-"+string(rune('a'+i)))
	}
	state, _, _ := w.rooms.WakeState(context.Background(), w.chat)
	if state.Chain != subagentWakeMaxChain {
		t.Fatalf("chain %d", state.Chain)
	}
	before := w.llm.count()
	w.complete(t, "rm-1", "worker")
	if n := w.quiet(t); n != subagentWakeMaxChain || w.llm.count() != before {
		t.Fatalf("a sixth wake: %d turns, %d model calls (before %d)", n, w.llm.count(), before)
	}
	if w.resultState(t, "rm-1", "worker") != "released" {
		t.Fatal("a result the limit stopped was not released to the client")
	}
	if pending := w.sub.pending(w.chat); pending != nil {
		t.Fatalf("the strip shows a wake that will not happen: %v", pending)
	}
	// The person writes: the chain starts over. The released result is the
	// client's: the wake does not send it again.
	w.llm.queue(sseText("Şimdi aldım."))
	w.person(t, nil)
	if state, _, _ = w.rooms.WakeState(context.Background(), w.chat); state.Chain > 1 {
		t.Fatalf("chain after the person wrote: %d", state.Chain)
	}
	if n := w.quiet(t); n != subagentWakeMaxChain {
		t.Fatalf("%d wake turns after the person's turn", n)
	}
	// A new result wakes again.
	w.invite(t, "rm-1", "worker", "call-after")
	w.llm.queue(sseText("Yine."))
	w.complete(t, "rm-1", "worker")
	w.nextWake(t)
}

// Acceptance 7: a gateway that was down when the result came wakes the chat
// when it is up again; a result from before the update (an old row) does not.
func TestWakeSurvivesARestart(t *testing.T) {
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker", "old")
	w.person(t, nil)
	// An old row: collected, as the migration makes every row of an older table.
	w.complete(t, "rm-1", "old")
	row, _, _ := w.rooms.ResultFor(context.Background(), "rm-1", "old")
	if _, err := w.rooms.MarkCollected(context.Background(), []room.ResultKey{row.Key()}); err != nil {
		t.Fatal(err)
	}
	// The gateway goes down; the result is written meanwhile (by a turn that
	// ran on until the end); a new one comes up and scans the table.
	w.sub.Close()
	w.complete(t, "rm-1", "worker")
	w.llm.queue(sseText("Yeniden başladım."))
	fresh := newChatSubagentWake(w.sub.starter, w.logf)
	t.Cleanup(fresh.Close)
	fresh.start()
	_, events := w.nextWake(t)
	if events[len(events)-1].Type != "done" {
		t.Fatalf("wake turn: %s", turnEventTypes(events))
	}
	users := resumeUserTexts(w.llm.request(t, w.llm.count()-1))
	if prompt := users[len(users)-1]; !strings.Contains(prompt, "agent_id worker") || strings.Contains(prompt, "agent_id old") {
		t.Fatalf("the wake's message: %q", prompt)
	}
}

func (w *subagentWakeNative) logf(string, ...any) {}

// Acceptance 8: the wake turn has nobody to answer a card: CronCreate is
// refused without one and ScheduleWakeup refuses. The command outside the cage
// and the goal tools take the same flag (person) from gatewayTurn, which
// TestSubagentResultWakesAnIdleChatOnce pins for this turn.
func TestWakeTurnRefusesWhatNeedsAPerson(t *testing.T) {
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker")
	w.person(t, nil)
	backend := &fakeAutomationBackend{}
	w.deps.Automations = backend
	w.deps.AutomationRunner, w.deps.AutomationTimezone = "desktop", "Europe/Istanbul"
	w.llm.queue(sseTools(
		llmCall{"sched", "ScheduleWakeup", wakeupInput},
		llmCall{"cron", "CronCreate", cronCreateInput},
	), sseText("Tamam."))
	w.complete(t, "rm-1", "worker")
	_, events := w.nextWake(t)
	if n := len(eventsOfTypeTurn(events, "approval_request")); n != 0 {
		t.Fatalf("%d cards in a turn nobody reads", n)
	}
	res := resultsByCall(events)
	if r := res["sched"]; !r.IsError || !strings.Contains(r.Output, "alt ajan sonucu") {
		t.Fatalf("ScheduleWakeup: %+v", r)
	}
	if r := res["cron"]; !r.IsError || len(backend.created) != 0 {
		t.Fatalf("CronCreate in an unattended turn: %+v, %d rules made", r, len(backend.created))
	}
}

// Acceptance 9: AMADEUS_SUBAGENT_WAKE=0 builds nothing; a task, loop or group
// room never wakes; the wake does not take ScheduleWakeup's place.
func TestWakeSwitchOffAndOtherRooms(t *testing.T) {
	t.Run("off", func(t *testing.T) {
		f := newNativeChatFixture(t, WithSubagentWake(false))
		if f.deps.subagentWake != nil {
			t.Fatal("the wake was built with the switch off")
		}
	})
	t.Run("rooms that are not a chat's", func(t *testing.T) {
		w := newSubagentWakeNative(t)
		ctx := context.Background()
		for id, origin := range map[string]string{"rm-session": room.OriginSession, "rm-legacy": ""} {
			if _, err := w.rooms.CreateRoomFrom(ctx, origin, id, "kirke", w.chat, t.TempDir(), 0, 0); err != nil {
				// A chat is in one room only: the second is refused, the first stands.
				continue
			}
			w.invite(t, id, "worker", "call-"+id)
			w.complete(t, id, "worker")
			break
		}
		w.person(t, nil)
		if n := w.quiet(t); n != 0 {
			t.Fatalf("%d wake turns for a room the chat did not open", n)
		}
	})
	t.Run("schedule wakeup stays", func(t *testing.T) {
		w := newSubagentWakeNative(t)
		w.openRoom(t, "rm-1", "worker")
		w.llm.queue(sseTools(llmCall{"w1", "ScheduleWakeup", wakeupInput}), sseText("kuruldu"))
		s := w.start(t, map[string]any{"cli_session_id": w.cli, "approval_mode": "ask", "conversation_id": "c1"})
		s.expect(t, "session")
		card := s.expect(t, "tool_use", "approval_request")[1]
		w.decide(t, card.ApprovalID, "once")
		s.rest(t)
		in, ok, err := w.deps.wakeup.sched.Get(w.chat)
		if err != nil || !ok || in.Kind != chatresume.KindWakeup {
			t.Fatalf("intent %+v %v %v", in, ok, err)
		}
		w.llm.queue(sseText("Sonuç geldi."))
		w.complete(t, "rm-1", "worker")
		w.nextWake(t)
		again, ok, _ := w.deps.wakeup.sched.Get(w.chat)
		if !ok || again.WakeID != in.WakeID || !again.Status.Open() {
			t.Fatalf("the sub-agent wake touched the scheduled one: %+v", again)
		}
	})
}

// A chat that is gone: the wake drops and the result counts as collected.
func TestWakeOfAGoneChatIsDropped(t *testing.T) {
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker")
	w.person(t, nil)
	// Another target in the same chat's record would also drop it; a recipe that
	// names a chat session nobody knows is the simplest "gone".
	state, _, _ := w.rooms.WakeState(context.Background(), w.chat)
	var recipe chatResumeRecipe
	if err := json.Unmarshal(state.Recipe, &recipe); err != nil {
		t.Fatal(err)
	}
	recipe.CLISessionID = "0aa00000-0000-4000-8000-000000000000"
	data, _ := json.Marshal(recipe)
	if err := w.rooms.SaveWakeRecipe(context.Background(), w.chat, data); err != nil {
		t.Fatal(err)
	}
	w.complete(t, "rm-1", "worker")
	deadline := time.Now().Add(5 * time.Second)
	for !w.collected(t, "rm-1", "worker") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !w.collected(t, "rm-1", "worker") || len(w.wakeTurns(t)) != 0 {
		t.Fatalf("collected %v, %d wake turns", w.collected(t, "rm-1", "worker"), len(w.wakeTurns(t)))
	}
}

// The strip: GET shows the pending wake, cancel writes it off and nothing wakes.
func TestWakeStripAndCancel(t *testing.T) {
	w := newSubagentWakeNative(t)
	w.openRoom(t, "rm-1", "worker")
	w.person(t, nil)
	// A busy chat keeps the wake pending: hold a turn open on a wait.
	w.llm.queue(sseTools(waitAgentCall("wa", "rm-1", 2)), sseText("Zaman aşımı."))
	s := w.start(t, map[string]any{"cli_session_id": w.cli, "approval_mode": "full_auto", "conversation_id": "c1"})
	s.expect(t, "session")
	read := func() map[string]any {
		rec := doRequest(t, w.handler, http.MethodGet, "/v1/chat/wakeup?session_id="+w.chat, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET: %d %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := read(); got["subagent"] != nil {
		t.Fatalf("a wake with nothing ready: %v", got)
	}
	w.openRoomAgent(t, "rm-1", "late")
	w.complete(t, "rm-1", "late")
	got, _ := read()["subagent"].(map[string]any)
	if got == nil || got["count"] != float64(1) || got["since"] == "" {
		t.Fatalf("strip state %v", read())
	}
	rec := doRequest(t, w.handler, http.MethodPost, "/v1/chat/wakeup", `{"session_id":"`+w.chat+`","action":"cancel","target":"subagent"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel: %d %s", rec.Code, rec.Body.String())
	}
	if read()["subagent"] != nil || !w.collected(t, "rm-1", "late") {
		t.Fatalf("after cancel: %v", read())
	}
	if rec := doRequest(t, w.handler, http.MethodPost, "/v1/chat/wakeup", `{"session_id":"`+w.chat+`","action":"cancel","target":"subagent"}`, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("a second cancel: %d", rec.Code)
	}
	s.rest(t)
	if n := w.quiet(t); n != 0 {
		t.Fatalf("%d wake turns after a cancel", n)
	}
}

func (w *subagentWakeNative) openRoomAgent(t *testing.T, roomID, agentID string) {
	t.Helper()
	w.invite(t, roomID, agentID, "call-"+agentID)
}
