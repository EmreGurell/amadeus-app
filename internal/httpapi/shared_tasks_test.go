package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// H6.2c: the shared board's gateway side: the tasks event of a worker's
// change, the releases a stopped, failed or vanished worker causes.

const sharedBoardChat = "shared-chat"

// sharedTasksFixture is a delivery fixture with the shared board on and a chat
// room "rm-shared" (owner session sharedBoardChat) with worker "reader" who
// holds task 1.
type sharedTasksFixture struct {
	*deliveryFixture
	mu   sync.Mutex
	seen []router.StreamEvent
}

func newSharedTasksFixture(t *testing.T) *sharedTasksFixture {
	t.Helper()
	f := &sharedTasksFixture{deliveryFixture: newDeliveryFixture(t)}
	f.deps.EnableSharedTasks()
	ctx := context.Background()
	if _, err := f.rooms.CreateRoomFrom(ctx, room.OriginChat, "rm-shared", "pilot", sharedBoardChat, f.workDir, 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.rooms.Invite(ctx, "rm-shared", "reader", room.SessionIDFor("rm-shared", "reader"), "görev"); err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{"bir", "iki"} {
		if _, err := f.rooms.CreateTask(ctx, room.NewTask{BoardID: sharedBoardChat, Subject: subject}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.rooms.AssignTasks(ctx, sharedBoardChat, "reader", []int64{1}); err != nil {
		t.Fatal(err)
	}
	detach := f.deps.goals.attach(sharedBoardChat, func(ev router.StreamEvent) {
		f.mu.Lock()
		f.seen = append(f.seen, ev)
		f.mu.Unlock()
	})
	t.Cleanup(detach)
	return f
}

func (f *sharedTasksFixture) queueReader(t *testing.T) {
	t.Helper()
	if err := NewRoomDispatcher(f.events, f.deps.Engine.Accounts).Dispatch(context.Background(), "reader", f.readerSession(), f.workDir, "çalış", nil); err != nil {
		t.Fatal(err)
	}
}

func (f *sharedTasksFixture) readerSession() string { return room.SessionIDFor("rm-shared", "reader") }

func (f *sharedTasksFixture) task(t *testing.T, id int64) room.Task {
	t.Helper()
	tk, err := f.rooms.BoardTask(context.Background(), sharedBoardChat, id)
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

func (f *sharedTasksFixture) taskEvents() []router.StreamEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.seen)
}

func (f *sharedTasksFixture) wantReleased(t *testing.T, why string) {
	t.Helper()
	if tk := f.task(t, 1); tk.Status != room.TaskPending || tk.Owner != "" {
		t.Fatalf("%s: task 1 = %s/%q, want pending and free", why, tk.Status, tk.Owner)
	}
}

func (f *sharedTasksFixture) wantHeld(t *testing.T, why string) {
	t.Helper()
	if tk := f.task(t, 1); tk.Status != room.TaskInProgress || tk.Owner != "reader" {
		t.Fatalf("%s: task 1 = %s/%q, want in_progress by reader", why, tk.Status, tk.Owner)
	}
}

func TestSharedTasksEnableTurnsTheBoardsHooksOn(t *testing.T) {
	f := newSharedTasksFixture(t)
	if f.deps.Engine.SharedTasks == nil || !f.deps.Engine.Room.SharedTasks() {
		t.Fatal("EnableSharedTasks left the engine or the store off")
	}
}

func TestSharedTasksWorkerChangeReachesTheChatStream(t *testing.T) {
	f := newSharedTasksFixture(t)
	board, err := f.rooms.BoardTasks(context.Background(), sharedBoardChat)
	if err != nil {
		t.Fatal(err)
	}
	f.deps.Engine.SharedTasks.Changed(context.Background(), sharedBoardChat, tools.TaskChange{
		Kind: tools.TaskChangeUpdated, Tasks: tools.NewTaskBoard(board), Message: "[reader] Görev #1 tamamlandı"})
	evs := f.taskEvents()
	if len(evs) != 1 || evs[0].Type != chatEventTasks || evs[0].Message != "[reader] Görev #1 tamamlandı" {
		t.Fatalf("events = %+v", evs)
	}
}

func TestSharedTasksReleaseTellsTheChat(t *testing.T) {
	f := newSharedTasksFixture(t)
	if err := f.rooms.DeclareResultFor(context.Background(), "rm-shared", "reader", e2eSchema, "task-1", "call-1"); err != nil {
		t.Fatal(err)
	}
	f.deps.closeOwedResult(context.Background(), f.readerSession(), "t1", room.ResultFailed, errors.New("boom"))
	f.wantReleased(t, "failed result")
	evs := f.taskEvents()
	if len(evs) == 0 || evs[len(evs)-1].Type != chatEventTasks {
		t.Fatalf("no tasks event after the release: %+v", evs)
	}
}

func TestSharedTasksStopSessionReleasesAWorkerWithoutAResultRow(t *testing.T) {
	f := newSharedTasksFixture(t)
	f.queueReader(t)
	f.wantHeld(t, "before the stop")
	if _, err := f.deps.StopSession(context.Background(), f.readerSession()); err != nil {
		t.Fatal(err)
	}
	f.wantReleased(t, "StopSession")
}

func TestSharedTasksFailedTurnReleasesWithoutAResultRow(t *testing.T) {
	f := newSharedTasksFixture(t)
	f.deps.closeOwedResult(context.Background(), f.readerSession(), "t1", room.ResultFailed, errors.New("provider down"))
	f.wantReleased(t, "failed turn")
}

func TestSharedTasksLeavesCompletedTasksAlone(t *testing.T) {
	f := newSharedTasksFixture(t)
	done := room.TaskCompleted
	if _, err := f.rooms.UpdateTask(context.Background(), room.TaskUpdate{BoardID: sharedBoardChat, ID: 1, Status: &done}); err != nil {
		t.Fatal(err)
	}
	f.deps.closeOwedResult(context.Background(), f.readerSession(), "t1", room.ResultInterrupted, nil)
	if tk := f.task(t, 1); tk.Status != room.TaskCompleted {
		t.Fatalf("completed task touched: %+v", tk)
	}
}

func TestSharedTasksOffNeverReleases(t *testing.T) {
	f := newDeliveryFixture(t)
	ctx := context.Background()
	if _, err := f.rooms.CreateRoomFrom(ctx, room.OriginChat, "rm-off", "pilot", "off-chat", f.workDir, 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.rooms.Invite(ctx, "rm-off", "reader", room.SessionIDFor("rm-off", "reader"), "görev"); err != nil {
		t.Fatal(err)
	}
	tk, err := f.rooms.CreateTask(ctx, room.NewTask{BoardID: "off-chat", Subject: "x"})
	if err != nil {
		t.Fatal(err)
	}
	st, owner := room.TaskInProgress, "reader"
	if _, err := f.rooms.UpdateTask(ctx, room.TaskUpdate{BoardID: "off-chat", ID: tk.ID, Status: &st, Owner: &owner}); err != nil {
		t.Fatal(err)
	}
	f.deps.closeOwedResult(ctx, room.SessionIDFor("rm-off", "reader"), "t1", room.ResultFailed, errors.New("x"))
	f.deps.ReconcileOwedResults(ctx)
	got, err := f.rooms.BoardTask(ctx, "off-chat", tk.ID)
	if err != nil || got.Status != room.TaskInProgress || got.Owner != "reader" {
		t.Fatalf("flag off changed the board: %+v %v", got, err)
	}
}

// strand is the state a restart finds: the worker's result failed, the task
// is the worker's again (the release that came with the failure was lost).
func (f *sharedTasksFixture) strand(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := f.rooms.DeclareResultFor(ctx, "rm-shared", "reader", e2eSchema, "task-1", "call-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.rooms.CloseResult(ctx, "rm-shared", "reader", room.ResultFailed, "boom", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.rooms.AssignTasks(ctx, sharedBoardChat, "reader", []int64{1}); err != nil {
		t.Fatal(err)
	}
	f.wantHeld(t, "stranded setup")
}

func TestSharedTasksStartReleasesTheStrandedAndKeepsTheLive(t *testing.T) {
	f := newSharedTasksFixture(t)
	f.strand(t)
	f.queueReader(t)
	f.deps.ReconcileOwedResults(context.Background())
	f.wantHeld(t, "worker with a queued turn")
}

func TestSharedTasksStartReleasesAWorkerWithoutATurn(t *testing.T) {
	f := newSharedTasksFixture(t)
	f.strand(t)
	f.deps.ReconcileOwedResults(context.Background())
	f.wantReleased(t, "start sweep")
}

// Acceptance 6: the native main chat opens a task, invites a worker with
// task_ids, the worker (built the way a worker turn is) completes it, and the
// chat sees it: the tasks events, GET /v1/chat/tasks, the release on a stop.
func TestSharedTasksEndToEndOnTheNativeChat(t *testing.T) {
	f := newNativeChatFixture(t)
	withPlanStore(t, f)
	f.deps.EnableSharedTasks()
	f.deps.Engine.RoomDispatcher = NewRoomDispatcher(f.events, f.deps.Engine.Accounts)
	f.llm.queue(sseTools(
		llmCall{"c1", "TaskCreate", `{"subject":"Şemayı yaz","description":"tablo"}`},
		llmCall{"c2", "InviteAgent", `{"agent_id":"medea","task":"Şemayı yaz","task_ids":[1]}`},
	), sseText("verdim"))
	session, _, events := f.runTurn(t, map[string]any{"prompt": "işi dağıt", "approval_mode": "full_auto", "conversation_id": "c1"})
	results := resultsByCall(events)
	for _, id := range []string{"c1", "c2"} {
		if r := results[id]; r.IsError {
			t.Fatalf("%s: %s", id, r.Output)
		}
	}
	if got := getTasks(t, f, "session_id="+session.SessionID).Tasks; len(got) != 1 || got[0].Status != room.TaskInProgress || got[0].Owner != "medea" {
		t.Fatalf("board after the invite: %+v", got)
	}
	taskEvents := eventsOfTypeTurn(events, chatEventTasks)
	if len(taskEvents) < 2 {
		t.Fatalf("tasks events in the chat's turn = %d, want the create and the assignment", len(taskEvents))
	}

	// The worker's side: the registry its turn would be built with.
	var seen []router.StreamEvent
	var mu sync.Mutex
	detach := f.deps.goals.attach(session.SessionID, func(ev router.StreamEvent) {
		mu.Lock()
		seen = append(seen, ev)
		mu.Unlock()
	})
	defer detach()
	roomID, found, err := f.deps.Engine.Room.RoomForSession(context.Background(), session.SessionID)
	if err != nil || !found {
		t.Fatalf("the chat's room: %q %v %v", roomID, found, err)
	}
	built, err := f.deps.Engine.Build(engine.Request{SessionID: room.SessionIDFor(roomID, "medea"), AgentID: "medea", WorkDir: f.workDir, ApprovalMode: agents.ApprovalModeAsk})
	if err != nil {
		t.Fatal(err)
	}
	update, ok := built.Registry.Get(tools.ToolTaskUpdate)
	if !ok {
		t.Fatal("the worker has no TaskUpdate")
	}
	if res := update.Execute(context.Background(), json.RawMessage(`{"taskId":"1","status":"completed","note":"yazdım"}`)); res.IsError {
		t.Fatal(res.Output)
	}
	if got := getTasks(t, f, "session_id="+session.SessionID).Tasks; len(got) != 1 || got[0].Status != room.TaskCompleted {
		t.Fatalf("board after the worker: %+v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0].Type != chatEventTasks || !strings.Contains(seen[0].Message, "medea") {
		t.Fatalf("the chat's stream got %+v, want one tasks event naming the worker", seen)
	}
}

// A release that runs late belongs to the turn it speaks for: tasks a later
// InviteAgent or ResumeAgent handed the same worker are not its to give back.

func TestSharedTasksLateInterruptAfterANewInviteKeepsTheNewTasks(t *testing.T) {
	f := newSharedTasksFixture(t)
	ctx := context.Background()
	endedAt := time.Now() // the old turn ends; the worker holds task 1
	time.Sleep(2 * time.Millisecond)
	// The new invite names task 1 again and adds task 2.
	if _, err := f.rooms.AssignTasks(ctx, sharedBoardChat, "reader", []int64{1, 2}); err != nil {
		t.Fatal(err)
	}
	f.deps.closeOwedResultAt(ctx, f.readerSession(), "old-turn", room.ResultInterrupted, nil, endedAt)
	f.wantHeld(t, "late interrupt after a new invite")
	if tk := f.task(t, 2); tk.Status != room.TaskInProgress || tk.Owner != "reader" {
		t.Fatalf("task 2 = %s/%q", tk.Status, tk.Owner)
	}
}

func TestSharedTasksLateFailureAfterResumeAgentKeepsTheReassignedTasks(t *testing.T) {
	f := newSharedTasksFixture(t)
	ctx := context.Background()
	endedAt := time.Now()
	time.Sleep(2 * time.Millisecond)
	// The worker is stopped (released and remembered), then resumed: its tasks
	// are handed back (what ResumeAgent does).
	f.deps.closeOwedResultAt(ctx, f.readerSession(), "t1", room.ResultInterrupted, nil, time.Now())
	f.wantReleased(t, "the stop")
	out, err := f.rooms.ReassignReleased(ctx, "rm-shared", "reader")
	if err != nil || len(out.Assigned) != 1 {
		t.Fatalf("reassign = %+v, %v", out, err)
	}
	// The failure of the OLD turn only now gets round to its release.
	f.deps.closeOwedResultAt(ctx, f.readerSession(), "t1", room.ResultFailed, errors.New("late"), endedAt)
	f.wantHeld(t, "late failure after ResumeAgent")
}

// The start's sweep for a worker without a result row: only the last turn's end
// tells whether it will ever finish its tasks.
func TestSharedTasksStartSweepLooksAtTheWorkersLastTurn(t *testing.T) {
	ask := func(f *sharedTasksFixture, t *testing.T, evs ...sessionlog.Event) {
		t.Helper()
		for _, e := range evs {
			e.SessionID = f.readerSession()
			if _, err := f.events.Append(context.Background(), e); err != nil {
				t.Fatal(err)
			}
		}
	}
	started := sessionlog.Event{TurnID: "t1", Type: sessionlog.TurnStarted}
	for _, c := range []struct {
		name string
		do   func(f *sharedTasksFixture, t *testing.T)
		held bool
	}{
		{"failed", func(f *sharedTasksFixture, t *testing.T) {
			ask(f, t, started, sessionlog.Event{TurnID: "t1", Type: sessionlog.TurnFailed})
		}, false},
		{"interrupted", func(f *sharedTasksFixture, t *testing.T) {
			ask(f, t, started, sessionlog.Event{TurnID: "t1", Type: sessionlog.TurnInterrupted})
		}, false},
		{"completed", func(f *sharedTasksFixture, t *testing.T) {
			ask(f, t, started, sessionlog.Event{TurnID: "t1", Type: sessionlog.TurnCompleted})
		}, true},
		{"queued", func(f *sharedTasksFixture, t *testing.T) {
			ask(f, t, started, sessionlog.Event{TurnID: "t1", Type: sessionlog.TurnFailed})
			f.queueReader(t)
		}, true},
		{"awaiting approval", func(f *sharedTasksFixture, t *testing.T) {
			ask(f, t, started, sessionlog.Event{TurnID: "t1", ItemID: "card", Type: sessionlog.ApprovalAsked})
		}, true},
		{"no turn at all", func(f *sharedTasksFixture, t *testing.T) {}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newSharedTasksFixture(t)
			f.wantHeld(t, "setup")
			c.do(f, t)
			f.deps.ReconcileOwedResults(context.Background())
			if c.held {
				f.wantHeld(t, "start sweep, "+c.name)
			} else {
				f.wantReleased(t, "start sweep, "+c.name)
			}
		})
	}
}

// Both switches on (-task-tools and -shared-tasks): the chat has one set of
// Task tools, registered once, whose descriptions say the board is shared with
// the agents it invites; InviteAgent has task_ids.
func TestSharedTasksTogetherWithTaskToolsRegistersTheChatsToolsOnceAndSaysShared(t *testing.T) {
	f := newSharedTasksFixture(t)
	f.deps.TaskTools = true
	host := chatTaskHost(f.deps, "main-both")
	if host == nil || !host.Shared || !host.NoTodoWrite {
		t.Fatalf("the chat's host = %+v", host)
	}
	built, err := f.deps.Engine.Build(engine.Request{SessionID: "main-both", AgentID: "reader", WorkDir: f.workDir,
		MainChat: true, Tasks: host, ApprovalMode: agents.ApprovalModeAsk})
	if err != nil {
		t.Fatal(err)
	}
	names := built.Registry.Names()
	for _, n := range []string{tools.ToolTaskCreate, tools.ToolTaskGet, tools.ToolTaskList, tools.ToolTaskUpdate} {
		count := 0
		for _, got := range names {
			if got == n {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("%s registered %d times: %v", n, count, names)
		}
		tool, _ := built.Registry.Get(n)
		d := tool.Schema().Description
		if !strings.Contains(d, "shared") || !strings.Contains(d, "task_ids") || strings.Contains(d, "TodoWrite") {
			t.Fatalf("%s: description = %s", n, d)
		}
	}
	if slices.Contains(names, tools.ToolTodoWrite) {
		t.Fatalf("TodoWrite is still offered: %v", names)
	}
	invite, ok := built.Registry.Get(tools.ToolInviteAgent)
	if !ok || !strings.Contains(string(invite.Schema().Parameters), "task_ids") {
		t.Fatal("InviteAgent has no task_ids")
	}
	// -task-tools alone: the host says nothing about sharing.
	f.deps.Engine.Room.SetSharedTasks(false)
	if h := chatTaskHost(f.deps, "main-alone"); h == nil || h.Shared {
		t.Fatalf("host without -shared-tasks = %+v", h)
	}
}
