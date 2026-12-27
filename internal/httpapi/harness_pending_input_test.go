package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/router"
)

// Gateway tests for H2.8a: a steer posted while a native turn runs is taken
// into that same turn. "While it runs" is built with barriers - a model
// request the fake holds, or a tool call parked on an approval - never with
// timing.

// heldOllama is a fake Ollama whose answers are scripted per request index
// and any request of which can be held until the test releases it.
type heldOllama struct {
	mu       sync.Mutex
	requests []fakeOllamaRequest
	answer   func(idx int) (int, string)
	entered  map[int]chan struct{}
	release  map[int]chan struct{}
}

func newHeldOllama(answer func(idx int) (int, string), hold ...int) *heldOllama {
	o := &heldOllama{answer: answer, entered: map[int]chan struct{}{}, release: map[int]chan struct{}{}}
	for _, idx := range hold {
		o.entered[idx], o.release[idx] = make(chan struct{}), make(chan struct{})
	}
	return o
}

func (o *heldOllama) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/show" {
			// The adapter's context length lookup (K1): not a model request.
			http.NotFound(w, r)
			return
		}
		var request fakeOllamaRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		o.mu.Lock()
		idx := len(o.requests)
		o.requests = append(o.requests, request)
		entered, release := o.entered[idx], o.release[idx]
		o.mu.Unlock()
		if entered != nil {
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		status, body := o.answer(idx)
		if status != http.StatusOK {
			http.Error(w, body, status)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(func() {
		o.mu.Lock()
		for idx, ch := range o.release {
			select {
			case <-ch:
			default:
				close(ch)
			}
			delete(o.release, idx)
		}
		o.mu.Unlock()
		srv.Close()
	})
	return srv.URL
}

func (o *heldOllama) waitEntered(t *testing.T, idx int) {
	t.Helper()
	select {
	case <-o.entered[idx]:
	case <-time.After(5 * time.Second):
		t.Fatalf("request %d never arrived", idx)
	}
}

func (o *heldOllama) let(idx int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if ch, ok := o.release[idx]; ok {
		close(ch)
		delete(o.release, idx)
	}
}

func (o *heldOllama) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.requests)
}

func (o *heldOllama) request(idx int) fakeOllamaRequest {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.requests[idx]
}

// script answers request i with turns[i], "bitti" after them.
func script(turns ...string) func(int) (int, string) {
	return func(idx int) (int, string) {
		if idx < len(turns) {
			return http.StatusOK, turns[idx]
		}
		return http.StatusOK, finalTurn("bitti")
	}
}

func startWorker(t *testing.T, f *harnessFixture) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.deps.RunWorker(ctx, "pending-input-worker") }()
	return func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

func turnBody(f *harnessFixture, session, commandID, turnID, prompt string, extra ...string) string {
	b := fmt.Sprintf(`{"prompt":%q,"session_id":%q,"command_id":%q,"turn_id":%q,"agent_id":"hera","workdir":%q`,
		prompt, session, commandID, turnID, f.workDir)
	for _, e := range extra {
		b += "," + e
	}
	return b + "}"
}

func postTurn(t *testing.T, f *harnessFixture, body string) {
	t.Helper()
	if w := f.do(t, http.MethodPost, "/v1/harness/turns", body); w.Code != http.StatusAccepted {
		t.Fatalf("turn = %d: %s", w.Code, w.Body.String())
	}
}

func postSteer(t *testing.T, f *harnessFixture, activeTurn, body string) harnessTurnResponse {
	t.Helper()
	w := f.do(t, http.MethodPost, "/v1/harness/turns/"+activeTurn+"/steer", body)
	if w.Code != http.StatusAccepted {
		t.Fatalf("steer = %d: %s", w.Code, w.Body.String())
	}
	var resp harnessTurnResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

type loggedUser struct {
	turnID, commandID, content, steerTurnID string
}

func userMessages(t *testing.T, f *harnessFixture, session string) []loggedUser {
	t.Helper()
	events, err := f.events.After(context.Background(), session, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	var out []loggedUser
	for _, e := range events {
		if e.Type != sessionlog.UserMessage {
			continue
		}
		var p struct {
			Content     string `json:"content"`
			SteerTurnID string `json:"steer_turn_id"`
		}
		_ = json.Unmarshal(e.Payload, &p)
		out = append(out, loggedUser{e.TurnID, e.CommandID, p.Content, p.SteerTurnID})
	}
	return out
}

func eventTypes(t *testing.T, f *harnessFixture, session string) []string {
	t.Helper()
	events, err := f.events.After(context.Background(), session, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range events {
		out = append(out, string(e.Type))
	}
	return out
}

func inboxStatus(t *testing.T, f *harnessFixture, commandID string) string {
	t.Helper()
	replay, err := f.events.Enqueue(context.Background(), sessionlog.Command{ID: commandID, SessionID: "probe-never-used", Type: "probe"}, time.Time{})
	if err == nil && !replay.Replayed {
		t.Fatalf("probe for %s inserted a new command", commandID)
	}
	return replay.Item.Status
}

// waitInboxStatus waits for a command to reach status: the worker finishes
// the inbox row just after the turn's terminal event.
func waitInboxStatus(t *testing.T, f *harnessFixture, commandID, status string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := inboxStatus(t, f, commandID)
		if st == status {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s = %q, want %q", commandID, st, status)
		}
		time.Sleep(time.Millisecond)
	}
}

func lastWire(req fakeOllamaRequest, back int) (string, string) {
	m := req.Messages[len(req.Messages)-1-back]
	return m.Role, m.Content
}

// Criterion (end to end): a steer posted while a native queued turn's tool
// call is in progress is answered 202, lands in that turn's next model
// request right after the tool result, starts no turn of its own, is in the
// session log under the running turn in order, leaves the queue empty, and
// is in the saved conversation. Re-posting it changes nothing.
func TestSteerJoinsTheRunningNativeTurnAtTheToolBoundary(t *testing.T) {
	fake := newHeldOllama(script(
		toolTurn("Write", `{"path":"a.txt","content":"x"}`),
		finalTurn("tamam, önce lint"),
	), 1)
	f := newHarnessFixture(t, fake.start(t))
	stop := startWorker(t, f)
	defer stop()

	postTurn(t, f, turnBody(f, "s-mid", "cmd-run", "turn-run", "dosyayı yaz ve testleri koş"))
	parked := waitForBrokerPending(t, f) // the Write call is in progress
	steer := turnBody(f, "s-mid", "cmd-steer", "turn-steer", "dur, önce lint")
	resp := postSteer(t, f, "turn-run", steer)
	if resp.Status != "queued" || resp.Replayed || resp.TurnID != "turn-steer" || resp.CommandID != "cmd-steer" {
		t.Fatalf("steer response = %+v", resp)
	}
	if w := f.do(t, http.MethodPost, "/v1/harness/approvals/"+parked.ID, `{"decision":"once"}`); w.Code != http.StatusOK {
		t.Fatalf("approval = %d: %s", w.Code, w.Body.String())
	}
	fake.waitEntered(t, 1) // the request after the tool: the steer is absorbed

	// Same command id again while the turn still runs: same 202, a replay;
	// no new command and no second message.
	again := postSteer(t, f, "turn-run", steer)
	if !again.Replayed || again.Status != sessionlog.StatusAbsorbed || again.TurnID != "turn-steer" {
		t.Fatalf("replayed steer = %+v", again)
	}
	fake.let(1)
	waitForCompletedTurns(t, f.events, "s-mid", 1)

	if fake.count() != 2 {
		t.Fatalf("model requests = %d, want 2", fake.count())
	}
	if role, content := lastWire(fake.request(1), 0); role != "user" || content != "dur, önce lint" {
		t.Fatalf("second request ends with %s %q", role, content)
	}
	if role, _ := lastWire(fake.request(1), 1); role != "tool" {
		t.Fatalf("the steer does not follow the tool result: %+v", fake.request(1).Messages)
	}

	users := userMessages(t, f, "s-mid")
	want := []loggedUser{
		{"turn-run", "cmd-run", "dosyayı yaz ve testleri koş", ""},
		{"turn-run", "cmd-steer", "dur, önce lint", "turn-steer"},
	}
	if fmt.Sprint(users) != fmt.Sprint(want) {
		t.Fatalf("user.message events = %+v", users)
	}
	types := eventTypes(t, f, "s-mid")
	if got := strings.Join(types, ","); !strings.Contains(got, "tool.completed,user.message,assistant.message,turn.completed") {
		t.Fatalf("event order = %s", got)
	}
	for _, typ := range []string{"turn.started", "turn.completed"} {
		if n := countOf(types, typ); n != 1 {
			t.Fatalf("%s × %d, want 1 (no turn for the steer): %v", typ, n, types)
		}
	}
	if _, started, _ := f.events.TurnStartedAt(context.Background(), "s-mid", "turn-steer"); started {
		t.Fatal("the absorbed steer's turn started")
	}
	if q, _ := f.events.QueuedTurnCommands(context.Background(), "s-mid"); len(q) != 0 {
		t.Fatalf("queue = %+v", q)
	}
	if st := inboxStatus(t, f, "cmd-steer"); st != sessionlog.StatusAbsorbed {
		t.Fatalf("steer status = %q", st)
	}
	saved, err := f.conversations.Load("s-mid")
	if err != nil {
		t.Fatal(err)
	}
	if !containsMessage(saved, harness.Message{Role: harness.RoleUser, Content: "dur, önce lint", MidTurn: true}) {
		t.Fatalf("saved conversation = %+v", saved)
	}
	if _, err := f.events.ClaimNext(context.Background(), "probe", time.Now(), time.Minute); err != sessionlog.ErrInboxEmpty {
		t.Fatalf("something is still claimable after the replay: %v", err)
	}
}

func waitForCompletedTurnsOrDump(t *testing.T, f *harnessFixture, session string, turns int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		p, err := f.events.ReadProjection(context.Background(), session)
		if err == nil && p.Status == "completed" && p.Turns == turns {
			return
		}
		time.Sleep(time.Millisecond)
	}
	events, _ := f.events.After(context.Background(), session, 0, 500)
	for _, e := range events {
		t.Logf("%s %s %s %s", e.Type, e.TurnID, e.CommandID, e.Payload)
	}
	t.Fatalf("%s: %d turns did not complete", session, turns)
}

func countOf(list []string, s string) int {
	n := 0
	for _, x := range list {
		if x == s {
			n++
		}
	}
	return n
}

func containsMessage(msgs []harness.Message, want harness.Message) bool {
	for _, m := range msgs {
		if m.Role == want.Role && m.Content == want.Content && m.MidTurn == want.MidTurn && len(m.ToolCalls) == 0 {
			return true
		}
	}
	return false
}

// Turn end: a steer posted while the model writes its final answer keeps the
// turn going. The answer streamed so far is in the log before the steer.
// (Replaces the pre-H2.8a expectation in TestHarnessSteerRunsAsNextDurableTurn
// for a steer that qualifies.)
func TestSteerJoinsAtTurnEndAfterTheStreamedAnswer(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("ilk cevap"), finalTurn("ikinci cevap")), 0)
	f := newHarnessFixture(t, fake.start(t))
	stop := startWorker(t, f)
	defer stop()

	postTurn(t, f, turnBody(f, "s-end", "cmd-run", "turn-run", "ilk işi yap"))
	fake.waitEntered(t, 0)
	postSteer(t, f, "turn-run", turnBody(f, "s-end", "cmd-steer", "turn-steer", "bir şey daha"))
	fake.let(0)
	waitForCompletedTurns(t, f.events, "s-end", 1)

	if fake.count() != 2 {
		t.Fatalf("model requests = %d", fake.count())
	}
	if role, content := lastWire(fake.request(1), 1); role != "assistant" || content != "ilk cevap" {
		t.Fatalf("second request = %+v", fake.request(1).Messages)
	}
	got := strings.Join(eventTypes(t, f, "s-end"), ",")
	if want := "session.created,turn.started,user.message,assistant.message,user.message,assistant.message,turn.completed"; got != want {
		t.Fatalf("events\n got %s\nwant %s", got, want)
	}
}

// Qualification: a steer that would not run like the running turn (here:
// another working directory) stays queued and runs as the next turn; and a
// qualifying steer behind it waits too - nothing overtakes. A room delivery
// in the queue blocks the same way.
func TestSteersThatCannotJoinStayQueuedInOrder(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("ilk"), finalTurn("ikinci"), finalTurn("üçüncü"), finalTurn("dördüncü")), 0)
	f := newHarnessFixture(t, fake.start(t))
	stop := startWorker(t, f)
	defer stop()

	other := t.TempDir()
	postTurn(t, f, turnBody(f, "s-order", "cmd-run", "turn-run", "başla"))
	fake.waitEntered(t, 0)
	postSteer(t, f, "turn-run", strings.Replace(turnBody(f, "s-order", "cmd-elsewhere", "turn-elsewhere", "başka dizinde bak"), f.workDir, other, 1))
	postSteer(t, f, "turn-run", turnBody(f, "s-order", "cmd-behind", "turn-behind", "arkada bekleyen"))
	fake.let(0)
	waitForCompletedTurns(t, f.events, "s-order", 3)

	users := userMessages(t, f, "s-order")
	want := []loggedUser{
		{"turn-run", "cmd-run", "başla", ""},
		{"turn-elsewhere", "cmd-elsewhere", "başka dizinde bak", ""},
		{"turn-behind", "cmd-behind", "arkada bekleyen", ""},
	}
	if fmt.Sprint(users) != fmt.Sprint(want) {
		t.Fatalf("user.message events = %+v", users)
	}
	for _, id := range []string{"cmd-elsewhere", "cmd-behind"} {
		waitInboxStatus(t, f, id, "completed")
	}
}

func TestRoomDeliveryIsNeverAbsorbed(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("ilk"), finalTurn("oda"), finalTurn("steer")), 0)
	f := newHarnessFixture(t, fake.start(t))
	stop := startWorker(t, f)
	defer stop()

	postTurn(t, f, turnBody(f, "s-room", "cmd-run", "turn-run", "başla"))
	fake.waitEntered(t, 0)
	// What roomDispatcher enqueues: a turn.start from the server.
	roomPayload := turnBody(f, "s-room", "room-command-x", "room-turn-x", "odadan mesaj")
	if _, err := f.events.Enqueue(context.Background(), sessionlog.Command{
		ID: "room-command-x", SessionID: "s-room", Type: "turn.start", ActorKind: sessionlog.ActorServer, ActorID: "hera",
		Origin: mustJSON(map[string]any{"transport": "room"}), Payload: json.RawMessage(roomPayload),
	}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	postSteer(t, f, "turn-run", turnBody(f, "s-room", "cmd-steer", "turn-steer", "steer"))
	fake.let(0)
	waitForCompletedTurnsOrDump(t, f, "s-room", 3)
	users := userMessages(t, f, "s-room")
	if len(users) != 3 || users[1].turnID != "room-turn-x" || users[2].turnID != "turn-steer" {
		t.Fatalf("user.message events = %+v", users)
	}
}

// A CLI or bridge turn that cannot take input mid-run leaves a steer queued,
// and it runs as the next turn, exactly as before: Codex always (no input
// channel, H2.8b), and Claude when its executor has none - the fake executor
// here does not implement router.InputStreamExecutor. Claude turns that can
// take input are covered in harness_cli_input_test.go.
func TestTurnsThatCannotTakeInputLeaveSteersQueued(t *testing.T) {
	for _, tc := range []struct {
		brand  string
		engine agents.EngineMode
	}{
		{brand: "claude", engine: agents.EngineBridge},
		{brand: "codex", engine: agents.EngineCLI},
	} {
		t.Run(tc.brand, func(t *testing.T) {
			f, _, agentID, accountID := newCLIAcceptanceFixture(t, tc.brand, tc.engine)
			body, cancel, workerDone := queueCLIAcceptance(t, f, agentID, accountID, "approve")
			first := waitForBrokerPending(t, f)
			steer := harnessStreamRequest{AgentID: agentID, AccountID: accountID, SessionID: "cli-approve",
				CommandID: "cli-steer", TurnID: "cli-steer-turn", Prompt: "write the acceptance file", WorkDir: f.workDir}
			payload, _ := json.Marshal(steer)
			postSteer(t, f, "cli-turn-approve", string(payload))
			if w := f.do(t, http.MethodPost, "/v1/harness/approvals/"+first.ID, `{"decision":"once"}`); w.Code != http.StatusOK {
				cancel()
				t.Fatalf("approval = %d", w.Code)
			}
			// The steer runs as its own turn and asks again.
			deadline := time.Now().Add(5 * time.Second)
			for {
				pending := f.broker.Pending()
				if len(pending) == 1 && pending[0].ID != first.ID {
					if w := f.do(t, http.MethodPost, "/v1/harness/approvals/"+pending[0].ID, `{"decision":"once"}`); w.Code != http.StatusOK {
						cancel()
						t.Fatalf("second approval = %d", w.Code)
					}
					break
				}
				if time.Now().After(deadline) {
					cancel()
					t.Fatal("the steer never ran as a turn")
				}
				time.Sleep(time.Millisecond)
			}
			waitForCompletedTurns(t, f.events, "cli-approve", 2)
			waitInboxStatus(t, f, "cli-steer", "completed")
			stopCLIAcceptanceWorker(t, cancel, workerDone)
			_ = body
			users := userMessages(t, f, "cli-approve")
			if len(users) != 2 || users[1].turnID != "cli-steer-turn" || users[1].commandID != "cli-steer" {
				t.Fatalf("user.message events = %+v", users)
			}
		})
	}
}

// No loss on retry: a turn that absorbed a steer and then failed on a
// non-final attempt is run again by the worker; the new attempt hands the
// steer to the model again, and the log keeps one user.message for it.
func TestRetriedTurnHandsAbsorbedSteersBackWithoutASecondEvent(t *testing.T) {
	fake := newHeldOllama(func(idx int) (int, string) {
		switch idx {
		case 0:
			return http.StatusOK, finalTurn("ilk cevap")
		case 1:
			return http.StatusBadRequest, `{"error":"geçersiz istek"}` // not retried by the loop
		case 2:
			return http.StatusOK, finalTurn("yeniden ilk cevap")
		default:
			return http.StatusOK, finalTurn("steer cevabı")
		}
	}, 0)
	f := newHarnessFixture(t, fake.start(t))
	stop := startWorker(t, f)
	defer stop()

	postTurn(t, f, turnBody(f, "s-retry", "cmd-run", "turn-run", "başla"))
	fake.waitEntered(t, 0)
	postSteer(t, f, "turn-run", turnBody(f, "s-retry", "cmd-steer", "turn-steer", "bunu da yap"))
	fake.let(0)
	waitForCompletedTurns(t, f.events, "s-retry", 1)

	if fake.count() != 4 {
		t.Fatalf("model requests = %d, want 4", fake.count())
	}
	if role, content := lastWire(fake.request(1), 0); role != "user" || content != "bunu da yap" {
		t.Fatalf("first attempt did not get the steer: %+v", fake.request(1).Messages)
	}
	if role, content := lastWire(fake.request(2), 0); role != "user" || content != "başla" {
		t.Fatalf("second attempt starts with %s %q", role, content)
	}
	if role, content := lastWire(fake.request(3), 0); role != "user" || content != "bunu da yap" {
		t.Fatalf("second attempt did not get the steer again: %+v", fake.request(3).Messages)
	}
	users := userMessages(t, f, "s-retry")
	if n := 0; true {
		for _, u := range users {
			if u.commandID == "cmd-steer" {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("steer user.message × %d, want 1: %+v", n, users)
		}
	}
	types := eventTypes(t, f, "s-retry")
	if countOf(types, "turn.failed") != 0 || countOf(types, "turn.completed") != 1 {
		t.Fatalf("events = %v", types)
	}
	saved, _ := f.conversations.Load("s-retry")
	n := 0
	for _, m := range saved {
		if m.Content == "bunu da yap" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("saved conversation has the steer %d times: %+v", n, saved)
	}
}

// Interrupt: a steer absorbed into a turn goes with the turn - in the log,
// not in a saved conversation - like the turn's own prompt.
func TestInterruptedTurnTakesItsAbsorbedSteerWithIt(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("ilk cevap"), finalTurn("hiç gelmeyecek")), 0, 1)
	f := newHarnessFixture(t, fake.start(t))
	stop := startWorker(t, f)
	defer stop()

	postTurn(t, f, turnBody(f, "s-int", "cmd-run", "turn-run", "başla"))
	fake.waitEntered(t, 0)
	postSteer(t, f, "turn-run", turnBody(f, "s-int", "cmd-steer", "turn-steer", "bunu da yap"))
	fake.let(0)
	fake.waitEntered(t, 1) // the steer is in this request
	if w := f.do(t, http.MethodPost, "/v1/harness/turns/turn-run/interrupt?cancel_queued=1", ""); w.Code != http.StatusAccepted {
		t.Fatalf("interrupt = %d: %s", w.Code, w.Body.String())
	}
	waitForHarnessStatus(t, f, "s-int", "interrupted")
	if st := inboxStatus(t, f, "cmd-steer"); st != sessionlog.StatusAbsorbed {
		t.Fatalf("steer = %q", st)
	}
	users := userMessages(t, f, "s-int")
	if len(users) != 2 || users[1].turnID != "turn-run" {
		t.Fatalf("users = %+v", users)
	}
	if _, err := f.conversations.Load("s-int"); err == nil {
		t.Fatal("an interrupted turn saved its conversation")
	}
	// The absorbed command is not queued work any more: interrupting it by
	// its own turn id finds nothing.
	if w := f.do(t, http.MethodPost, "/v1/harness/turns/turn-steer/interrupt?cancel_queued=1", ""); w.Code != http.StatusConflict {
		t.Fatalf("interrupt absorbed = %d: %s", w.Code, w.Body.String())
	}
}

// A steer that arrives after the turn's last boundary (the model's final
// answer was in and nothing was waiting) stays queued and becomes the next
// turn; one after the turn ended is refused with 409 as before.
func TestSteerAfterTheLastBoundaryRunsAsTheNextTurn(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("tek cevap"), finalTurn("sonraki tur")))
	f := newHarnessFixture(t, fake.start(t))
	posted := make(chan struct{})
	var once sync.Once
	afterPendingInputPoll = func(turnID string, delivered int) {
		if turnID != "turn-run" || delivered != 0 {
			return
		}
		once.Do(func() {
			postSteer(t, f, "turn-run", turnBody(f, "s-late", "cmd-late", "turn-late", "geç kaldım"))
			close(posted)
		})
	}
	t.Cleanup(func() { afterPendingInputPoll = nil })
	stop := startWorker(t, f)
	defer stop()

	postTurn(t, f, turnBody(f, "s-late", "cmd-run", "turn-run", "başla"))
	<-posted
	waitForCompletedTurns(t, f.events, "s-late", 2)
	users := userMessages(t, f, "s-late")
	if len(users) != 2 || users[1].turnID != "turn-late" {
		t.Fatalf("users = %+v", users)
	}
	if w := f.do(t, http.MethodPost, "/v1/harness/turns/turn-run/steer", turnBody(f, "s-late", "cmd-after", "turn-after", "bitti mi")); w.Code != http.StatusConflict {
		t.Fatalf("steer after the turn = %d", w.Code)
	}
}

// The directly streamed native turn takes steers the same way.
func TestStreamedNativeTurnTakesSteers(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("ilk"), finalTurn("ikinci")), 0)
	f := newHarnessFixture(t, fake.start(t))
	streamed := make(chan string, 1)
	go func() {
		w := f.do(t, http.MethodPost, "/v1/harness/stream", turnBody(f, "s-stream", "cmd-run", "turn-run", "başla"))
		streamed <- w.Body.String()
	}()
	fake.waitEntered(t, 0)
	postSteer(t, f, "turn-run", turnBody(f, "s-stream", "cmd-steer", "turn-steer", "akarken yazdım"))
	fake.let(0)
	body := <-streamed
	var types []string
	var userEvent string
	for _, ev := range decodeEvents(t, body) {
		types = append(types, ev.Type)
		if ev.Type == "user_message" {
			userEvent = ev.Delta + "|" + ev.InputID
		}
	}
	if got := strings.Join(types, ","); got != "text,user_message,text,done" {
		t.Fatalf("stream = %s", got)
	}
	if userEvent != "akarken yazdım|cmd-steer" {
		t.Fatalf("user_message = %q", userEvent)
	}
	users := userMessages(t, f, "s-stream")
	if len(users) != 2 || users[1].turnID != "turn-run" || users[1].commandID != "cmd-steer" {
		t.Fatalf("users = %+v", users)
	}
	if p, _ := f.events.ReadProjection(context.Background(), "s-stream"); p.Turns != 1 || p.Status != "completed" {
		t.Fatalf("projection = %+v", p)
	}
}

func TestSteerJoinsRunningTurnRules(t *testing.T) {
	dir := t.TempDir()
	running := harnessStreamRequest{AgentID: "hera", AccountID: "acc", Model: "m", SessionID: "s", WorkDir: dir, TurnID: "run"}
	cmd := func(mut func(*harnessStreamRequest), cmdMut func(*sessionlog.Command)) sessionlog.Command {
		steer := harnessStreamRequest{AgentID: "hera", AccountID: "acc", Model: "m", SessionID: "s", WorkDir: dir + "/", Prompt: "dur", TurnID: "x"}
		if mut != nil {
			mut(&steer)
		}
		payload, _ := json.Marshal(steer)
		c := sessionlog.Command{ID: "c", SessionID: "s", Type: "turn.steer", ActorKind: sessionlog.ActorClient, Payload: payload,
			Origin: json.RawMessage(`{"transport":"http","target_turn_id":"run"}`)}
		if cmdMut != nil {
			cmdMut(&c)
		}
		return c
	}
	if _, ok := steerJoinsRunningTurn(running, cmd(nil, nil)); !ok {
		t.Fatal("a matching steer was refused")
	}
	for name, c := range map[string]sessionlog.Command{
		"other agent":        cmd(func(s *harnessStreamRequest) { s.AgentID = "zeus" }, nil),
		"other account":      cmd(func(s *harnessStreamRequest) { s.AccountID = "acc2" }, nil),
		"other model":        cmd(func(s *harnessStreamRequest) { s.Model = "m2" }, nil),
		"other workdir":      cmd(func(s *harnessStreamRequest) { s.WorkDir = t.TempDir() }, nil),
		"attachments":        cmd(func(s *harnessStreamRequest) { s.Attachments = json.RawMessage(`[{"id":"a"}]`) }, nil),
		"pre-approved":       cmd(func(s *harnessStreamRequest) { s.PreApproved = []string{"Bash:go"} }, nil),
		"own turn cap":       cmd(func(s *harnessStreamRequest) { s.MaxTurns = 7 }, nil),
		"inherited mode":     cmd(func(s *harnessStreamRequest) { s.InheritedApprovalMode = agents.ApprovalMode("full_auto") }, nil),
		"empty prompt":       cmd(func(s *harnessStreamRequest) { s.Prompt = "  " }, nil),
		"server actor":       cmd(nil, func(c *sessionlog.Command) { c.ActorKind = sessionlog.ActorServer }),
		"turn.start":         cmd(nil, func(c *sessionlog.Command) { c.Type = "turn.start" }),
		"other session":      cmd(nil, func(c *sessionlog.Command) { c.SessionID = "s2" }),
		"undecodable":        cmd(nil, func(c *sessionlog.Command) { c.Payload = json.RawMessage(`[]`) }),
		"payload other sess": cmd(func(s *harnessStreamRequest) { s.SessionID = "s2" }, nil),
		"other target turn": cmd(nil, func(c *sessionlog.Command) {
			c.Origin = json.RawMessage(`{"transport":"http","target_turn_id":"older"}`)
		}),
		"no target (legacy)": cmd(nil, func(c *sessionlog.Command) { c.Origin = json.RawMessage(`{"transport":"http"}`) }),
	} {
		if _, ok := steerJoinsRunningTurn(running, c); ok {
			t.Errorf("%s: joined", name)
		}
	}
	if _, ok := steerJoinsRunningTurn(running, cmd(func(s *harnessStreamRequest) { s.MaxTurns = 0 }, nil)); !ok {
		t.Error("max_turns 0 refused")
	}
	// A steer that names no account or model joins whatever the running turn
	// runs on (the desktop's steer against a room delivery pinned to an
	// account).
	for name, c := range map[string]sessionlog.Command{
		"no account":          cmd(func(s *harnessStreamRequest) { s.AccountID = "" }, nil),
		"no model":            cmd(func(s *harnessStreamRequest) { s.Model = "" }, nil),
		"no account or model": cmd(func(s *harnessStreamRequest) { s.AccountID, s.Model = "", "" }, nil),
	} {
		if _, ok := steerJoinsRunningTurn(running, c); !ok {
			t.Errorf("%s: refused", name)
		}
	}
	// A model the endpoint filled in is not the steer's own wish.
	filled := cmd(func(s *harnessStreamRequest) { s.Model = "m2" }, func(c *sessionlog.Command) {
		c.Origin = json.RawMessage(`{"transport":"http","target_turn_id":"run","model_filled":true}`)
	})
	if _, ok := steerJoinsRunningTurn(running, filled); !ok {
		t.Error("a steer whose model the endpoint filled in was refused")
	}
	// One that names what the running turn left to the agent's default does
	// not: the default is not known here.
	defaults := running
	defaults.AccountID, defaults.Model = "", ""
	if _, ok := steerJoinsRunningTurn(defaults, cmd(func(s *harnessStreamRequest) { s.Model = "" }, nil)); ok {
		t.Error("a steer naming an account joined a turn that stores none")
	}
	if _, ok := steerJoinsRunningTurn(defaults, cmd(func(s *harnessStreamRequest) { s.AccountID = "" }, nil)); ok {
		t.Error("a steer naming a model joined a turn that stores none")
	}
	if _, ok := steerJoinsRunningTurn(defaults, cmd(func(s *harnessStreamRequest) { s.AccountID, s.Model = "", "" }, nil)); !ok {
		t.Error("a bare steer was refused by a turn that stores no account or model")
	}
}

// The recorder does not write a user_message event: the absorbing
// transaction already did. It only closes the assistant text before it.
func TestRecorderDoesNotRecordUserMessageTwice(t *testing.T) {
	store, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	r := newHarnessEventRecorder(store, "s", "turn", "acc")
	for _, ev := range []router.StreamEvent{
		{Type: "text", Delta: "yarım"},
		{Type: "user_message", Delta: "dur", InputID: "cmd"},
		{Type: "user_message", Delta: "ikinci", InputID: "cmd2"},
	} {
		if err := r.Record(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	events, _ := store.After(ctx, "s", 0, 10)
	if len(events) != 1 || events[0].Type != sessionlog.AssistantMessage {
		t.Fatalf("events = %+v", events)
	}
}

// The path the desktop really takes (subagents-view.tsx): the running turn is
// a room delivery - a turn.start the server enqueued, carrying grants and an
// inherited approval mode of its own - and the steer is the client's bare
// body: session, agent, the room's workdir and the prompt, no model or
// account. It joins the running room turn. The delivery here also names an
// account, as a brand participant's does (an agent's own delivery names
// none): the real desktop showed, 2026-11-21, that such an account kept the
// steer queued.
func TestDesktopSteerJoinsARunningRoomDeliveredTurn(t *testing.T) {
	fake := newHeldOllama(script(finalTurn("ilk cevap"), finalTurn("ikinci cevap")), 0)
	f := newHarnessFixture(t, fake.start(t))
	stop := startWorker(t, f)
	defer stop()

	roomPayload := turnBody(f, "s-roomrun", "room-command-run", "room-turn-run", "odadan gelen görev",
		`"pre_approved":["Read"]`, `"inherited_approval_mode":"auto"`, `"account_id":"ollama-1"`)
	if _, err := f.events.Enqueue(context.Background(), sessionlog.Command{
		ID: "room-command-run", SessionID: "s-roomrun", Type: "turn.start", ActorKind: sessionlog.ActorServer, ActorID: "hera",
		Origin: mustJSON(map[string]any{"transport": "room"}), Payload: json.RawMessage(roomPayload),
	}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	fake.waitEntered(t, 0)
	desktopBody := fmt.Sprintf(`{"session_id":"s-roomrun","agent_id":"hera","workdir":%q,"prompt":"şuna da bak","command_id":"cmd-desktop","turn_id":"turn-desktop"}`, f.workDir)
	postSteer(t, f, "room-turn-run", desktopBody)
	fake.let(0)
	waitForCompletedTurnsOrDump(t, f, "s-roomrun", 1)

	if fake.count() != 2 {
		t.Fatalf("model requests = %d, want 2", fake.count())
	}
	if role, content := lastWire(fake.request(1), 0); role != "user" || content != "şuna da bak" {
		t.Fatalf("second request ends with %s %q", role, content)
	}
	users := userMessages(t, f, "s-roomrun")
	if len(users) != 2 || users[1] != (loggedUser{"room-turn-run", "cmd-desktop", "şuna da bak", "turn-desktop"}) {
		t.Fatalf("user.message events = %+v", users)
	}
	if st := inboxStatus(t, f, "cmd-desktop"); st != sessionlog.StatusAbsorbed {
		t.Fatalf("steer status = %q", st)
	}
}
