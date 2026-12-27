package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/turnregistry"
)

// H7.3e-1a fix round 1.

// newChat is another main chat of the gateway: its session.
func (f *deliveryFixture) newChat(t *testing.T, heartbeat string) string {
	t.Helper()
	rec, err := f.sessions.acquire(chatStreamRequest{AgentID: "pilot", SessionID: heartbeat}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.sessions.release(rec) })
	return rec.ID
}

// roomOf is the room session is in.
func (f *deliveryFixture) roomOf(t *testing.T, session string) string {
	t.Helper()
	id, found, err := f.rooms.RoomForSession(context.Background(), session)
	if err != nil || !found {
		t.Fatalf("room of %s: %v (%v)", session, found, err)
	}
	return id
}

// The session id of /v1/mcp is the client's own claim: a room opened from there
// is no chat's, whether the id it names is made up or a real chat's.
func TestRoomOpenedFromRawMCPHasNoDeliveryTools(t *testing.T) {
	for _, real := range []bool{false, true} {
		t.Run(fmt.Sprintf("real chat %v", real), func(t *testing.T) {
			f := newDeliveryFixture(t)
			session := "chat-sahte"
			if real {
				session = f.newChat(t, "raw-root")
			}
			w := f.do(t, http.MethodPost, "/v1/mcp?session="+session+"&workdir="+f.workDir+"&agent_id=pilot",
				`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"InviteAgent","arguments":{"agent_id":"coder","task":"iş"}}}`)
			if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"isError":true`) {
				t.Fatalf("invite %d %s", w.Code, w.Body.String())
			}
			f.roomID = f.roomOf(t, session)
			f.run(t, "coder", "t1")
			if got := offeredDeliveries(f.nativeTools(0)); len(got) != 0 {
				t.Fatalf("offered %v", got)
			}
		})
	}
}

// A room whose owner only looks like a chat, however it was opened.
func TestRoomOfAnUnknownChatHasNoDeliveryTools(t *testing.T) {
	f := newDeliveryFixture(t)
	f.open(t, "rm-unknown", "chat-sahte", room.KindSubagent)
	f.roomID = "rm-unknown"
	f.run(t, "coder", "t1")
	if got := offeredDeliveries(f.nativeTools(0)); len(got) != 0 {
		t.Fatalf("offered %v", got)
	}
}

// The room a Claude chat's own turn opens has them, also once the gateway holds
// nothing of the chat in memory.
func TestRoomOpenedByAChatTurnHasTheDeliveryTools(t *testing.T) {
	f := newDeliveryFixture(t)
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{"InviteAgent", `{"agent_id":"coder","task":"iş"}`}}})
	if w := f.do(t, http.MethodPost, "/v1/chat/stream", `{"brand":"claude","prompt":"x","session_id":"turn-root"}`); w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"is_error":true`) {
		t.Fatalf("chat %d %s", w.Code, w.Body.String())
	}
	rooms, err := f.rooms.ListRooms(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	f.roomID = ""
	for _, rm := range rooms {
		if rm.ID != "rm-delivery" {
			f.roomID = rm.ID
			if rm.Origin != room.OriginChat {
				t.Fatalf("origin %q", rm.Origin)
			}
		}
	}
	if f.roomID == "" {
		t.Fatal("the turn opened no room")
	}
	// As after a restart: the chat is on disk alone.
	f.sessions.forgetRecords()
	f.run(t, "coder", "t1")
	if got := offeredDeliveries(f.nativeTools(0)); !slices.Equal(got, deliveryTools) {
		t.Fatalf("offered %v", got)
	}
}

// The same of a native chat, whose record on disk is an alias alone.
func TestRoomOpenedByANativeChatTurnHasTheDeliveryTools(t *testing.T) {
	f := newNativeChatFixture(t)
	withPlanStore(t, f)
	// InviteAgent refuses without a dispatcher (H6.1e); this test is about the
	// room's origin, not the invitee's turn, so the dispatch goes nowhere.
	f.deps.Engine.RoomDispatcher = noopRoomDispatcher{}
	f.llm.queue(sseTools(llmCall{"c_i", "InviteAgent", `{"agent_id":"medea","task":"iş"}`}), sseText("bitti"))
	s := f.start(t, map[string]any{"approval_mode": "full_auto"})
	for !slices.ContainsFunc(s.events, func(ev turnregistry.Event) bool { return ev.Type == "done" }) {
		if ev := s.next(t); ev.Type == "approval_request" {
			f.decide(t, ev.ApprovalID, "once")
		}
	}
	rooms, err := f.deps.Engine.Room.ListRooms(context.Background(), 0)
	if err != nil || len(rooms) != 1 || rooms[0].Origin != room.OriginChat {
		t.Fatalf("rooms %+v (%v)", rooms, err)
	}
	f.sessions.forgetRecords()
	if d, err := f.deps.subagentDelivery(context.Background(), room.SessionIDFor(rooms[0].ID, "medea"), "t1"); err != nil || d == nil {
		t.Fatalf("delivery %v (%v)", d, err)
	}
}

// noopRoomDispatcher accepts every dispatch and runs nothing.
type noopRoomDispatcher struct{}

func (noopRoomDispatcher) Dispatch(context.Context, string, string, string, string, []string) error {
	return nil
}

func (s *ChatStreamSessions) forgetRecords() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.records)
}

// files writes n files of their own contents and returns calls sending them
// five at a time.
func (f *deliveryFixture) sendCalls(t *testing.T, prefix string, n int) []goalBridgeCall {
	t.Helper()
	var names []string
	for i := range n {
		name := fmt.Sprintf("%s%d.md", prefix, i)
		writeSendFile(t, filepath.Join(f.workDir, name), "# "+name+"\n")
		names = append(names, name)
	}
	var calls []goalBridgeCall
	for part := range slices.Chunk(names, tools.SendFileCallMax) {
		calls = append(calls, goalBridgeCall{tools.ToolSendFileToUser, sendFileArgs(t, "", part...)})
	}
	return calls
}

func pageCalls(t *testing.T, prefix string, n int) []goalBridgeCall {
	t.Helper()
	var calls []goalBridgeCall
	for i := range n {
		calls = append(calls, goalBridgeCall{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": fmt.Sprintf("<p>%s%d</p>", prefix, i)})})
	}
	return calls
}

// script queues one attempt's calls on both engines; failed ends it with an
// error.
func (f *deliveryFixture) script(failed bool, calls ...goalBridgeCall) {
	turn := goalBridgeTurn{calls: calls}
	for _, c := range calls {
		f.model.turns = append(f.model.turns, toolTurn(c.name, c.input))
	}
	if failed {
		turn.end = "fail"
		f.model.turns = append(f.model.turns, `{"error":"model bozuk"}`+"\n")
	} else {
		f.model.turns = append(f.model.turns, finalTurn("tamam"))
	}
	f.cli.queue(turn)
}

// The turn's bounds hold across its attempts: what an attempt that failed sent
// counts, what is only repeated does not count again.
func TestRetriedTurnKeepsItsBounds(t *testing.T) {
	for _, agent := range []string{"coder", "brand:claude"} {
		for _, kind := range []string{"files", "pages"} {
			t.Run(agent+" "+kind, func(t *testing.T) {
				f := newDeliveryFixture(t)
				first, extra, refusal := f.sendCalls(t, "a", tools.SendFileTurnMax), f.sendCalls(t, "yeni", 1)[0], "bu turda en çok 10 dosya"
				if kind == "pages" {
					first, extra, refusal = pageCalls(t, "a", tools.ArtifactTurnMax), pageCalls(t, "yeni", 1)[0], "bu turda en çok 10 artifact"
				}
				f.script(true, first...)
				f.script(false, append(slices.Clone(first), extra)...)
				cmd := f.command(t, agent, f.session(agent), "t1")
				if err := <-f.attempt(t, cmd, 1, 3); err == nil {
					t.Fatal("the first attempt did not fail")
				}
				if sent := deliveriesOf(t, f.log(t, f.session(agent))); len(sent) != len(first) {
					t.Fatalf("first attempt sent %d", len(sent))
				}
				if err := <-f.attempt(t, cmd, 2, 3); err != nil {
					t.Fatal(err)
				}
				events := f.log(t, f.session(agent))
				out := toolOutputs(t, events)[len(first):]
				for i, r := range out[:len(first)] {
					if r.IsError {
						t.Fatalf("repeated call %d: %s", i+1, r.Output)
					}
				}
				if last := out[len(first)]; !last.IsError || !strings.Contains(last.Output, refusal) {
					t.Fatalf("one more %+v", last)
				}
				if sent := deliveriesOf(t, events); len(sent) != len(first) {
					t.Fatalf("%d sent, want %d", len(sent), len(first))
				}
			})
		}
	}
}

// The second attempt repeats nothing: its first new delivery is already one too
// many.
func TestRetriedTurnCountsTheFailedAttempt(t *testing.T) {
	for _, agent := range []string{"coder", "brand:claude"} {
		for _, kind := range []string{"files", "pages"} {
			t.Run(agent+" "+kind, func(t *testing.T) {
				f := newDeliveryFixture(t)
				first, extra, refusal := f.sendCalls(t, "a", tools.SendFileTurnMax), f.sendCalls(t, "yeni", 1)[0], "bu turda en çok 10 dosya"
				if kind == "pages" {
					first, extra, refusal = pageCalls(t, "a", tools.ArtifactTurnMax), pageCalls(t, "yeni", 1)[0], "bu turda en çok 10 artifact"
				}
				f.script(true, first...)
				f.script(false, extra)
				cmd := f.command(t, agent, f.session(agent), "t1")
				if err := <-f.attempt(t, cmd, 1, 3); err == nil {
					t.Fatal("the first attempt did not fail")
				}
				if err := <-f.attempt(t, cmd, 2, 3); err != nil {
					t.Fatal(err)
				}
				events := f.log(t, f.session(agent))
				out := toolOutputs(t, events)
				if last := out[len(out)-1]; len(out) != len(first)+1 || !last.IsError || !strings.Contains(last.Output, refusal) {
					t.Fatalf("%d results, one more %+v", len(out), last)
				}
				if sent := deliveriesOf(t, events); len(sent) != len(first) {
					t.Fatalf("%d sent, want %d", len(sent), len(first))
				}
			})
		}
	}
}

// A repeated delivery that sends nothing takes nothing of the room's hour.
func TestRepeatedDeliveryDoesNotSpendTheHour(t *testing.T) {
	for _, kind := range []string{"files", "pages"} {
		t.Run(kind, func(t *testing.T) {
			f := newDeliveryFixture(t)
			make := func(prefix string) []goalBridgeCall {
				if kind == "pages" {
					return pageCalls(t, prefix, tools.ArtifactTurnMax)
				}
				return f.sendCalls(t, prefix, tools.SendFileTurnMax)
			}
			a, b, c := make("a"), make("b"), make("c")
			f.script(true, a...)
			f.script(true, a...)
			f.script(false, a...)
			f.script(false, b...)
			f.script(false, c...)
			agent := "brand:claude"
			cmd := f.command(t, agent, f.session(agent), "t1")
			for n := 1; n <= 3; n++ {
				if err := <-f.attempt(t, cmd, n, 3); (err == nil) != (n == 3) {
					t.Fatalf("attempt %d: %v", n, err)
				}
			}
			// 10 of the hour's 30 are gone: two more full turns fit.
			f.run(t, agent, "t2")
			events := f.run(t, agent, "t3")
			for i, r := range toolOutputs(t, events) {
				if r.IsError {
					t.Fatalf("call %d: %s", i+1, r.Output)
				}
			}
			if sent := deliveriesOf(t, events); len(sent) != 3*len(a) {
				t.Fatalf("%d sent, want %d", len(sent), 3*len(a))
			}
		})
	}
}

// An update back to a page an earlier attempt showed is made when this attempt
// put another in its place since.
func TestRetriedUpdateAfterANewVersionIsMade(t *testing.T) {
	f := newDeliveryFixture(t)
	agent := "brand:claude"
	publish := goalBridgeCall{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": "<p>A</p>"})}
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{publish}, end: "fail"})
	cmd := f.command(t, agent, f.session(agent), "t1")
	if err := <-f.attempt(t, cmd, 1, 3); err == nil {
		t.Fatal("the first attempt did not fail")
	}
	id := deliveriesOf(t, f.log(t, f.session(agent)))[0].ArtifactID
	update := func(page string) goalBridgeCall {
		return goalBridgeCall{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": page, "action": "update", "artifact_id": id})}
	}
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{publish, update("<p>B</p>"), update("<p>A</p>")}})
	if err := <-f.attempt(t, cmd, 2, 3); err != nil {
		t.Fatal(err)
	}
	sent := deliveriesOf(t, f.log(t, f.session(agent)))
	if len(sent) != 3 || sent[2].Version != 3 || sent[2].ArtifactID != id {
		t.Fatalf("sent %+v", sent)
	}
	checkStoredPage(t, f.store, sent[2].AttachmentID, "<p>A</p>")
}

// closeRoom closes the fixture's room, as the person does before deleting it.
func (f *deliveryFixture) closeRoom(t *testing.T) {
	t.Helper()
	if err := f.rooms.CloseRoom(context.Background(), f.roomID, room.CallerUser, ""); err != nil {
		t.Fatal(err)
	}
}

// Deleting a room stops its sub-agents' turns and waits for them.
func TestRoomDeleteStopsItsRunningTurns(t *testing.T) {
	f := newDeliveryFixture(t)
	writeSendFile(t, filepath.Join(f.workDir, "rapor.md"), "# Rapor\n")
	waiting := make(chan struct{})
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{tools.ToolSendFileToUser, sendFileArgs(t, "", "rapor.md")}}, end: "hang", waiting: waiting})
	agent := "brand:claude"
	done := f.attempt(t, f.command(t, agent, f.session(agent), "t1"), 1, 3)
	<-waiting
	// An open room is refused and its turn goes on.
	if w := f.do(t, http.MethodDelete, "/v1/rooms/"+f.roomID, ""); w.Code != http.StatusConflict || !f.deps.sessionBusy(f.session(agent)) {
		t.Fatalf("an open room: %d %s", w.Code, w.Body.String())
	}
	f.closeRoom(t)
	if w := f.do(t, http.MethodDelete, "/v1/rooms/"+f.roomID, ""); w.Code != http.StatusOK {
		t.Fatalf("delete %d %s", w.Code, w.Body.String())
	}
	if f.deps.sessionBusy(f.session(agent)) {
		t.Fatal("the turn is still running after the room was deleted")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := countHarnessEvents(f.log(t, f.session(agent)), sessionlog.TurnInterrupted); n != 1 {
		t.Fatalf("%d turn.interrupted", n)
	}
	if n := storedAttachments(t, f.store); n != 0 {
		t.Fatalf("%d stored", n)
	}
}

// A turn that does not stop does not hold the deletion for ever, and delivers
// nothing afterwards.
func TestDeletedRoomTakesNoDelivery(t *testing.T) {
	f := newDeliveryFixture(t)
	fired := make(chan time.Time)
	close(fired)
	f.deps.deliveryClock.after = func(time.Duration) (<-chan time.Time, func()) { return fired, func() {} }
	ctx := context.Background()
	d, req, recorder := f.boundDelivery(t, "t1")
	defer d.open(recorderSink(ctx, recorder))()
	if !f.deps.startSession(f.session("coder")) {
		t.Fatal("busy")
	}
	defer f.deps.finishSession(f.session("coder"))
	stored, err := req.Files.Store("once.txt", strings.NewReader("önce"))
	if err != nil {
		t.Fatal(err)
	}
	f.closeRoom(t)
	if w := f.do(t, http.MethodDelete, "/v1/rooms/"+f.roomID, ""); w.Code != http.StatusOK {
		t.Fatalf("delete %d %s", w.Code, w.Body.String())
	}
	if err := req.Files.Publish(ctx, tools.FileDelivery{ID: "fil_1", Files: []tools.SentFile{stored}, At: time.Now()}); err == nil {
		t.Error("a file stored before the deletion was published after it")
	}
	if _, err := req.Files.Store("sonra.txt", strings.NewReader("sonra")); err == nil {
		t.Error("a file was stored for a deleted room")
	}
	if _, err := req.Artifacts.Store("", "Sayfa", strings.NewReader("<p>x</p>")); err == nil {
		t.Error("a page was stored for a deleted room")
	}
	if err := req.Notices.Publish(ctx, tools.Notice{ID: "ntc_1", Message: "haber", At: time.Now()}); err == nil {
		t.Error("a notice of a deleted room was published")
	}
	if n := storedAttachments(t, f.store); n != 0 {
		t.Errorf("%d stored", n)
	}
	if sent := deliveriesOf(t, f.log(t, f.session("coder"))); len(sent) != 0 {
		t.Errorf("sent %+v", sent)
	}
}

// A copy let through right before the room was deleted, and written while it is,
// is gone with the rest: the clean up waits for it.
func TestRoomDeleteWaitsForACopyBeingWritten(t *testing.T) {
	f := newDeliveryFixture(t)
	_, req, _ := f.boundDelivery(t, "t1")
	f.closeRoom(t)
	started, release := make(chan struct{}), make(chan struct{})
	deletes := &f.deps.roomDeletes
	var written, early atomic.Bool
	deletes.writing = func() func() {
		close(started)
		<-release
		return func() { written.Store(true) }
	}
	deletes.removing = func() { early.Store(!written.Load()) }
	stored := make(chan error, 1)
	go func() {
		_, err := req.Files.Store("a.txt", strings.NewReader("içerik"))
		stored <- err
	}()
	<-started
	deleted := make(chan int, 1)
	go func() { deleted <- f.do(t, http.MethodDelete, "/v1/rooms/"+f.roomID, "").Code }()
	// The copy is let go once the deletion waits for it (no new reader gets in
	// then) or, were there nothing to wait for, once it is over.
	code := 0
	for waits := false; code == 0 && !waits; runtime.Gosched() {
		select {
		case code = <-deleted:
		default:
			if waits = !deletes.mu.TryRLock(); !waits {
				deletes.mu.RUnlock()
			}
		}
	}
	close(release)
	if err := <-stored; err != nil {
		t.Fatal(err)
	}
	if code == 0 {
		code = <-deleted
	}
	if early.Load() {
		t.Error("the room was removed while the copy was being written")
	}
	if n := storedAttachments(t, f.store); code != http.StatusOK || n != 0 {
		t.Fatalf("delete %d, %d stored", code, n)
	}
}

// askTimer is the deliveries' timer in a test's hands.
type askTimer struct {
	started chan time.Duration
	fire    chan time.Time
	stopped chan struct{}
}

func (f *deliveryFixture) holdAskTimer() *askTimer {
	a := &askTimer{started: make(chan time.Duration, 4), fire: make(chan time.Time), stopped: make(chan struct{}, 4)}
	f.deps.deliveryClock.after = func(d time.Duration) (<-chan time.Time, func()) {
		a.started <- d
		return a.fire, func() { a.stopped <- struct{}{} }
	}
	return a
}

// A delivery's card nobody answers in ten minutes is a refusal, and the turn
// goes on: the card the tool opens itself and an ask rule's, on both engines.
func TestUnansweredDeliveryCardEnds(t *testing.T) {
	for _, agent := range []string{"coder", "brand:claude", "brand:codex"} {
		for _, card := range []string{"file", "rule"} {
			t.Run(agent+" "+card, func(t *testing.T) {
				f := newDeliveryFixture(t)
				timer := f.holdAskTimer()
				call := goalBridgeCall{tools.ToolSendFileToUser, sendFileArgs(t, "", f.outside)}
				if card == "rule" {
					f.deps.Engine.Rules = askRules(t)
					call = goalBridgeCall{tools.ToolArtifact, artifactArgs(t, map[string]any{"html": "<p>x</p>"})}
				}
				f.script(false, call)
				done := f.attempt(t, f.command(t, agent, f.session(agent), "t1"), 1, 1)
				asked := waitForBrokerPending(t, f.harnessFixture)
				select {
				case d := <-timer.started:
					if d != 10*time.Minute {
						t.Fatalf("waits %s", d)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("the card waits without an end")
				}
				timer.fire <- time.Time{}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				events := f.log(t, f.session(agent))
				if out := toolOutputs(t, events); len(out) != 1 || !out[0].IsError || !strings.Contains(out[0].Output, "onay zaman aşımı") {
					t.Fatalf("result %+v", out)
				}
				if n := countHarnessEvents(events, sessionlog.TurnCompleted); n != 1 || len(deliveriesOf(t, events)) != 0 || storedAttachments(t, f.store) != 0 {
					t.Fatalf("%d completed, sent %+v", n, deliveriesOf(t, events))
				}
				// The card is closed, once and for good.
				closed := 0
				for _, ev := range events {
					if ev.Type == sessionlog.ApprovalDecided && ev.ItemID == asked.ID {
						closed++
						if !strings.Contains(string(ev.Payload), `"canceled"`) || !strings.Contains(string(ev.Payload), "approval_timeout") {
							t.Fatalf("closed as %s", ev.Payload)
						}
					}
				}
				if _, err := f.pending.Load(f.session(agent)); closed != 1 || len(f.broker.Pending()) != 0 || !errors.Is(err, pending.ErrNotFound) {
					t.Fatalf("closed %d times, %d waiting, on disk: %v", closed, len(f.broker.Pending()), err)
				}
				if w := f.do(t, http.MethodPost, "/v1/harness/approvals/"+asked.ID, `{"decision":"once"}`); w.Code == http.StatusOK || w.Code == http.StatusAccepted {
					t.Fatalf("a late answer %d %s", w.Code, w.Body.String())
				}
			})
		}
	}
}

// An answer in time is an answer, and ends the timer; another tool's card of
// the same turn has none.
func TestOnlyDeliveryCardsHaveAnEnd(t *testing.T) {
	for _, agent := range []string{"coder", "brand:claude"} {
		t.Run(agent, func(t *testing.T) {
			f := newDeliveryFixture(t)
			timer := f.holdAskTimer()
			f.script(false, goalBridgeCall{tools.ToolSendFileToUser, sendFileArgs(t, "", f.outside)},
				goalBridgeCall{"Write", `{"path":"a.txt","content":"x"}`})
			done := f.attempt(t, f.command(t, agent, f.session(agent), "t1"), 1, 1)
			answer := func(tool, decision string) {
				t.Helper()
				asked := waitForBrokerPending(t, f.harnessFixture)
				if asked.Tool != tool {
					t.Fatalf("asked for %s, want %s", asked.Tool, tool)
				}
				if w := f.do(t, http.MethodPost, "/v1/harness/approvals/"+asked.ID, `{"decision":"`+decision+`"}`); w.Code != http.StatusOK {
					t.Fatalf("decision %d %s", w.Code, w.Body.String())
				}
			}
			answer(tools.ToolSendFileToUser, "once")
			<-timer.stopped
			answer("Write", "deny")
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if n := len(timer.started); n != 1 {
				t.Fatalf("%d timers, want the file card's alone", n)
			}
			if sent := deliveriesOf(t, f.log(t, f.session(agent))); len(sent) != 1 {
				t.Fatalf("sent %+v", sent)
			}
		})
	}
}
