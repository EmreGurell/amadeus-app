package room

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// H6.2c: the shared task board. A chat's board, written by the chat and by the
// workers it invited, under the assignment model: the inviting side hands
// tasks out, a worker only reports on its own.

// sharedFixture is a store with shared tasks on, one chat ("chat-1") that owns
// a sub-agent room with workers "coder" and "tester", and a second chat with
// its own room and worker "other".
type sharedFixture struct {
	s *Store
}

func newSharedFixture(t *testing.T) sharedFixture {
	t.Helper()
	s := newStore(t)
	s.SetSharedTasks(true)
	ctx := context.Background()
	for _, r := range []struct{ id, chat, worker string }{{"rm-1", "chat-1", "coder"}, {"rm-2", "chat-2", "other"}} {
		if _, err := s.CreateRoomFrom(ctx, OriginChat, r.id, "boss", r.chat, t.TempDir(), 0, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Invite(ctx, r.id, r.worker, SessionIDFor(r.id, r.worker), "do it"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Invite(ctx, "rm-1", "tester", SessionIDFor("rm-1", "tester"), "test it"); err != nil {
		t.Fatal(err)
	}
	return sharedFixture{s: s}
}

func (f sharedFixture) tasks(t *testing.T, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		newTestTask(t, f.s, "chat-1", fmt.Sprintf("görev %d", i))
	}
}

func (f sharedFixture) task(t *testing.T, id int64) Task {
	t.Helper()
	tk, err := f.s.BoardTask(context.Background(), "chat-1", id)
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

func (f sharedFixture) set(t *testing.T, id int64, status, owner string) {
	t.Helper()
	if _, err := f.s.UpdateTask(context.Background(), TaskUpdate{BoardID: "chat-1", ID: id, Status: strp(status), Owner: strp(owner)}); err != nil {
		t.Fatal(err)
	}
}

func coderSession() string  { return SessionIDFor("rm-1", "coder") }
func testerSession() string { return SessionIDFor("rm-1", "tester") }

func TestAssignTasksIsAllOrNothingWithReasons(t *testing.T) {
	f := newSharedFixture(t)
	ctx := context.Background()
	f.tasks(t, 6)
	f.set(t, 2, TaskCompleted, "")
	f.set(t, 3, TaskPending, "tester")
	if _, err := f.s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-1", ID: 4, AddBlockedBy: []int64{5}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-1", ID: 6, Status: strp(TaskDeleted)}); err != nil {
		t.Fatal(err)
	}
	_, err := f.s.AssignTasks(ctx, "chat-1", "coder", []int64{1, 2, 3, 4, 6, 9})
	var ae *TaskAssignError
	if !errors.As(err, &ae) || !errors.Is(err, ErrTaskNotAssignable) {
		t.Fatalf("err = %v", err)
	}
	text := err.Error()
	for _, want := range []string{"#2", "tamamlanmış", "#3", "tester", "#4", "#5", "#6", "#9"} {
		if !strings.Contains(text, want) {
			t.Fatalf("error does not say %q: %s", want, text)
		}
	}
	if strings.Contains(text, "#1:") {
		t.Fatalf("task 1 is fine, the error blames it: %s", text)
	}
	// Nothing moved, not even task 1, which was fine on its own.
	if got := f.task(t, 1); got.Status != TaskPending || got.Owner != "" {
		t.Fatalf("task 1 = %+v", got)
	}
	// The same call without the bad ones lands.
	a, err := f.s.AssignTasks(ctx, "chat-1", "coder", []int64{1, 5})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{1, 5} {
		if got := f.task(t, id); got.Status != TaskInProgress || got.Owner != "coder" {
			t.Fatalf("task %d = %+v", id, got)
		}
	}
	if len(a.Changed) != 2 {
		t.Fatalf("changed = %+v", a.Changed)
	}
	// Again for the same agent: allowed; status and owner stay, the stamp is new.
	again, err := f.s.AssignTasks(ctx, "chat-1", "coder", []int64{1})
	if err != nil || len(again.Changed) != 1 || again.Changed[0].PrevStatus != TaskInProgress || again.Changed[0].PrevOwner != "coder" {
		t.Fatalf("re-assign = %+v, %v", again, err)
	}
	if got := f.task(t, 1); got.Status != TaskInProgress || got.Owner != "coder" {
		t.Fatalf("task 1 = %+v", got)
	}
	// Task 4 waited for 5, which is now in progress (still open): still blocked.
	if _, err := f.s.AssignTasks(ctx, "chat-1", "tester", []int64{4}); err == nil || !strings.Contains(err.Error(), "#5") {
		t.Fatalf("blocked task assigned: %v", err)
	}
	// Once 5 is done the blocker is gone.
	f.set(t, 5, TaskCompleted, "coder")
	if _, err := f.s.AssignTasks(ctx, "chat-1", "tester", []int64{4}); err != nil {
		t.Fatal(err)
	}
}

func TestAssignTasksRefusesBadLists(t *testing.T) {
	f := newSharedFixture(t)
	f.tasks(t, 2)
	ctx := context.Background()
	for name, ids := range map[string][]int64{"duplicate": {1, 1}, "empty": {}} {
		if _, err := f.s.AssignTasks(ctx, "chat-1", "coder", ids); err == nil {
			t.Fatalf("%s list accepted", name)
		}
	}
	var many []int64
	for i := int64(1); i <= MaxAssignedTasks+1; i++ {
		many = append(many, i)
	}
	if _, err := f.s.AssignTasks(ctx, "chat-1", "coder", many); err == nil {
		t.Fatal("more than the cap accepted")
	}
	if got := f.task(t, 1); got.Owner != "" {
		t.Fatalf("task 1 = %+v", got)
	}
}

// Acceptance 3: two invites that want the same task, at the same time.
func TestAssignTasksConcurrentOnlyOneWins(t *testing.T) {
	f := newSharedFixture(t)
	f.tasks(t, 3)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := map[string]error{}
	var mu sync.Mutex
	start := make(chan struct{})
	for agent, ids := range map[string][]int64{"coder": {1, 2}, "tester": {2, 3}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := f.s.AssignTasks(ctx, "chat-1", agent, ids)
			mu.Lock()
			errs[agent] = err
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	winners := 0
	for _, err := range errs {
		if err == nil {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("winners = %d, errs = %v", winners, errs)
	}
	winner := "coder"
	if errs["coder"] != nil {
		winner = "tester"
	}
	owned := map[string]int{}
	for id := int64(1); id <= 3; id++ {
		owned[f.task(t, id).Owner]++
	}
	if owned[winner] != 2 || owned[""] != 1 {
		t.Fatalf("owners after the race = %v (winner %s): the loser left a side effect", owned, winner)
	}
}

func TestRevertAssignmentOnlyTouchesWhatItChanged(t *testing.T) {
	f := newSharedFixture(t)
	f.tasks(t, 3)
	ctx := context.Background()
	f.set(t, 3, TaskInProgress, "coder") // already the agent's: stamped again, put back by the revert
	a, err := f.s.AssignTasks(ctx, "chat-1", "coder", []int64{1, 2, 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Changed) != 3 {
		t.Fatalf("changed = %+v", a.Changed)
	}
	// Between the assignment and the revert the worker finished task 2.
	if _, err := f.s.WorkerUpdateTask(ctx, WorkerTaskUpdate{SessionID: coderSession(), ID: 2, Status: strp(TaskCompleted)}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RevertAssignment(ctx, a); err != nil {
		t.Fatal(err)
	}
	if got := f.task(t, 1); got.Status != TaskPending || got.Owner != "" {
		t.Fatalf("task 1 not restored: %+v", got)
	}
	if got := f.task(t, 2); got.Status != TaskCompleted || got.Owner != "coder" {
		t.Fatalf("task 2 changed in between, the revert touched it: %+v", got)
	}
	if got := f.task(t, 3); got.Status != TaskInProgress || got.Owner != "coder" {
		t.Fatalf("task 3 was the agent's before: %+v", got)
	}
}

func TestWorkerUpdatesOnlyItsOwnTasks(t *testing.T) {
	f := newSharedFixture(t)
	f.tasks(t, 5)
	ctx := context.Background()
	f.set(t, 1, TaskInProgress, "coder")
	f.set(t, 2, TaskInProgress, "tester")
	f.set(t, 4, TaskCompleted, "coder")
	if _, err := f.s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-1", ID: 5, Status: strp(TaskDeleted)}); err != nil {
		t.Fatal(err)
	}
	before := map[int64]Task{}
	for id := int64(1); id <= 4; id++ {
		before[id] = f.task(t, id)
	}
	for _, c := range []struct {
		name string
		id   int64
		u    WorkerTaskUpdate
	}{
		{"somebody else's", 2, WorkerTaskUpdate{ID: 2, Status: strp(TaskCompleted)}},
		{"nobody's", 3, WorkerTaskUpdate{ID: 3, Status: strp(TaskInProgress)}},
		{"deleted", 5, WorkerTaskUpdate{ID: 5, Status: strp(TaskCompleted)}},
		{"missing", 9, WorkerTaskUpdate{ID: 9, Status: strp(TaskCompleted)}},
		{"deleted status", 1, WorkerTaskUpdate{ID: 1, Status: strp(TaskDeleted)}},
		{"unknown status", 1, WorkerTaskUpdate{ID: 1, Status: strp("owned")}},
		{"nothing to change", 1, WorkerTaskUpdate{ID: 1}},
		{"note on somebody else's", 2, WorkerTaskUpdate{ID: 2, Note: strp("x")}},
	} {
		c.u.SessionID = coderSession()
		if _, err := f.s.WorkerUpdateTask(ctx, c.u); err == nil {
			t.Fatalf("%s: accepted", c.name)
		}
	}
	for id := int64(1); id <= 4; id++ {
		got := f.task(t, id)
		if got.Status != before[id].Status || got.Owner != before[id].Owner || got.Description != before[id].Description || !got.UpdatedAt.Equal(before[id].UpdatedAt) {
			t.Fatalf("task %d changed by a refused call: %+v -> %+v", id, before[id], got)
		}
	}
	// Its own: done, with a note.
	u, err := f.s.WorkerUpdateTask(ctx, WorkerTaskUpdate{SessionID: coderSession(), ID: 1, Status: strp(TaskCompleted), Note: strp("bitti\ndosya: a.go")})
	if err != nil {
		t.Fatal(err)
	}
	if u.BoardID != "chat-1" || u.AgentID != "coder" || u.Task.Status != TaskCompleted || u.Task.Owner != "coder" {
		t.Fatalf("update = %+v", u)
	}
	if !strings.HasSuffix(f.task(t, 1).Description, "[coder] bitti dosya: a.go") {
		t.Fatalf("description = %q", f.task(t, 1).Description)
	}
}

func TestWorkerNoteIsAppendedAndBounded(t *testing.T) {
	f := newSharedFixture(t)
	ctx := context.Background()
	if _, err := f.s.CreateTask(ctx, NewTask{BoardID: "chat-1", Subject: "a", Description: "ilk açıklama"}); err != nil {
		t.Fatal(err)
	}
	f.set(t, 1, TaskInProgress, "coder")
	long := strings.Repeat("ş", WorkerNoteMaxChars+1)
	if _, err := f.s.WorkerUpdateTask(ctx, WorkerTaskUpdate{SessionID: coderSession(), ID: 1, Note: &long}); err == nil {
		t.Fatal("a note over the limit was accepted")
	}
	if got := f.task(t, 1).Description; got != "ilk açıklama" {
		t.Fatalf("description = %q", got)
	}
	ok := strings.Repeat("ş", WorkerNoteMaxChars)
	if _, err := f.s.WorkerUpdateTask(ctx, WorkerTaskUpdate{SessionID: coderSession(), ID: 1, Note: &ok}); err != nil {
		t.Fatal(err)
	}
	if got := f.task(t, 1).Description; got != "ilk açıklama\n[coder] "+ok {
		t.Fatalf("description = %q", got)
	}
	// The 4000 character cap holds: the next notes fill it, then one is refused whole.
	var refused error
	for i := 0; i < 10 && refused == nil; i++ {
		_, refused = f.s.WorkerUpdateTask(ctx, WorkerTaskUpdate{SessionID: coderSession(), ID: 1, Note: &ok})
	}
	if refused == nil || !strings.Contains(refused.Error(), "4000") {
		t.Fatalf("the description cap never answered: %v", refused)
	}
	if n := len([]rune(f.task(t, 1).Description)); n > TaskDescriptionMaxChars {
		t.Fatalf("description grew to %d characters", n)
	}
}

func TestWorkerPendingHandsTheTaskBack(t *testing.T) {
	f := newSharedFixture(t)
	f.tasks(t, 1)
	f.set(t, 1, TaskInProgress, "coder")
	if _, err := f.s.WorkerUpdateTask(context.Background(), WorkerTaskUpdate{SessionID: coderSession(), ID: 1, Status: strp(TaskPending), Note: strp("takıldım")}); err != nil {
		t.Fatal(err)
	}
	got := f.task(t, 1)
	if got.Status != TaskPending || got.Owner != "" || !strings.Contains(got.Description, "[coder] takıldım") {
		t.Fatalf("task = %+v", got)
	}
	// It is not the worker's any more.
	if _, err := f.s.WorkerUpdateTask(context.Background(), WorkerTaskUpdate{SessionID: coderSession(), ID: 1, Status: strp(TaskCompleted)}); err == nil {
		t.Fatal("a worker finished a task it had handed back")
	}
}

func TestWorkerIdentityComesFromTheSessionAndTheBoardFromTheRoom(t *testing.T) {
	f := newSharedFixture(t)
	ctx := context.Background()
	f.tasks(t, 1)
	newTestTask(t, f.s, "chat-2", "başka sohbetin görevi")
	f.set(t, 1, TaskInProgress, "coder")
	// The other chat's worker sees its own chat's board, never chat-1's.
	b, err := f.s.WorkerBoardTasks(ctx, SessionIDFor("rm-2", "other"))
	if err != nil {
		t.Fatal(err)
	}
	if b.BoardID != "chat-2" || len(b.Tasks) != 1 || b.Tasks[0].Subject != "başka sohbetin görevi" {
		t.Fatalf("board = %+v", b)
	}
	if _, err := f.s.WorkerUpdateTask(ctx, WorkerTaskUpdate{SessionID: SessionIDFor("rm-2", "other"), ID: 1, Status: strp(TaskCompleted)}); err == nil {
		t.Fatal("a worker reached another chat's task")
	}
	if f.task(t, 1).Status != TaskInProgress {
		t.Fatal("chat-1's task changed")
	}
	// Sessions that are not a chat's worker have no board.
	for _, session := range []string{"chat-1", "nobody", ""} {
		if _, err := f.s.WorkerBoardTasks(ctx, session); !errors.Is(err, ErrNotWorker) {
			t.Fatalf("session %q: %v", session, err)
		}
	}
}

func TestOnlyChatSubagentWorkersHaveABoard(t *testing.T) {
	f := newSharedFixture(t)
	ctx := context.Background()
	// A loop room (origin session) and a group room: no board for their members.
	if _, err := f.s.CreateRoomFrom(ctx, OriginSession, "rm-loop", "boss", "loop-1", t.TempDir(), 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Invite(ctx, "rm-loop", "coder", SessionIDFor("rm-loop", "coder"), "loop"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.CreateRoomWithKind(ctx, "rm-group", "boss", "chat-3", t.TempDir(), 0, 0, KindGroup); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Invite(ctx, "rm-group", "coder", SessionIDFor("rm-group", "coder"), "talk"); err != nil {
		t.Fatal(err)
	}
	for _, session := range []string{SessionIDFor("rm-loop", "coder"), SessionIDFor("rm-group", "coder"), "loop-1", "chat-3"} {
		if _, err := f.s.WorkerBoardTasks(ctx, session); !errors.Is(err, ErrNotWorker) {
			t.Fatalf("session %q has a board: %v", session, err)
		}
	}
}

func TestAWorkerWhoLeftOrWhoseRoomClosedCannotWrite(t *testing.T) {
	f := newSharedFixture(t)
	ctx := context.Background()
	f.tasks(t, 2)
	f.set(t, 1, TaskInProgress, "coder")
	f.set(t, 2, TaskInProgress, "tester")
	if _, err := f.s.Leave(ctx, "rm-1", "coder", "bitti"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.WorkerUpdateTask(ctx, WorkerTaskUpdate{SessionID: coderSession(), ID: 1, Status: strp(TaskCompleted)}); !errors.Is(err, ErrWorkerInactive) {
		t.Fatalf("left worker: %v", err)
	}
	if err := f.s.CloseRoom(ctx, "rm-1", "boss", "kapat"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.WorkerUpdateTask(ctx, WorkerTaskUpdate{SessionID: testerSession(), ID: 2, Status: strp(TaskCompleted)}); !errors.Is(err, ErrWorkerInactive) {
		t.Fatalf("worker of a closed room: %v", err)
	}
}

func TestReleaseWhenTheWorkerEndsUp(t *testing.T) {
	for _, status := range []string{ResultFailed, ResultInterrupted, ResultClosed} {
		t.Run(status, func(t *testing.T) {
			f := newSharedFixture(t)
			ctx := context.Background()
			f.tasks(t, 4)
			f.set(t, 1, TaskInProgress, "coder")
			f.set(t, 2, TaskCompleted, "coder")
			f.set(t, 3, TaskInProgress, "tester")
			var told []TaskRelease
			f.s.SetTaskReleaseHook(func(_ context.Context, r TaskRelease) { told = append(told, r) })
			if err := f.s.DeclareResult(ctx, "rm-1", "coder", testSchema, "h"); err != nil {
				t.Fatal(err)
			}
			if changed, err := f.s.CloseResult(ctx, "rm-1", "coder", status, "neden", ""); err != nil || !changed {
				t.Fatalf("close = %v, %v", changed, err)
			}
			if got := f.task(t, 1); got.Status != TaskPending || got.Owner != "" {
				t.Fatalf("in-progress task not released: %+v", got)
			}
			if got := f.task(t, 2); got.Status != TaskCompleted || got.Owner != "coder" {
				t.Fatalf("a completed task was touched: %+v", got)
			}
			if got := f.task(t, 3); got.Status != TaskInProgress || got.Owner != "tester" {
				t.Fatalf("another worker's task was touched: %+v", got)
			}
			if len(told) != 1 || told[0].BoardID != "chat-1" || told[0].AgentID != "coder" || fmt.Sprint(told[0].IDs) != "[1]" {
				t.Fatalf("hook = %+v", told)
			}
			if ids, known := f.s.ReleasedTasks("rm-1", "coder"); !known || fmt.Sprint(ids) != "[1]" {
				t.Fatalf("record = %v, %v", ids, known)
			}
		})
	}
}

func TestReleaseOnLeaveWithoutAResultSchema(t *testing.T) {
	f := newSharedFixture(t)
	f.tasks(t, 2)
	f.set(t, 1, TaskInProgress, "coder")
	f.set(t, 2, TaskInProgress, "coder")
	if _, err := f.s.Leave(context.Background(), "rm-1", "coder", "çıkıyorum"); err != nil {
		t.Fatal(err)
	}
	for id := int64(1); id <= 2; id++ {
		if got := f.task(t, id); got.Status != TaskPending || got.Owner != "" {
			t.Fatalf("task %d = %+v", id, got)
		}
	}
}

func TestRejectedResultThatFailsReleasesToo(t *testing.T) {
	f := newSharedFixture(t)
	ctx := context.Background()
	f.tasks(t, 1)
	f.set(t, 1, TaskInProgress, "coder")
	if err := f.s.DeclareResult(ctx, "rm-1", "coder", testSchema, "h"); err != nil {
		t.Fatal(err)
	}
	if failed, _, err := f.s.RejectResult(ctx, "rm-1", "coder", "{}", "geçersiz", 1); err != nil || !failed {
		t.Fatalf("reject = %v, %v", failed, err)
	}
	if got := f.task(t, 1); got.Status != TaskPending || got.Owner != "" {
		t.Fatalf("task = %+v", got)
	}
}

func TestNothingIsReleasedWhileTheSwitchIsOff(t *testing.T) {
	f := newSharedFixture(t)
	f.s.SetSharedTasks(false)
	f.tasks(t, 1)
	f.set(t, 1, TaskInProgress, "coder") // a free-text owner, as today's TaskUpdate allows
	if _, err := f.s.Leave(context.Background(), "rm-1", "coder", "çıkıyorum"); err != nil {
		t.Fatal(err)
	}
	if got := f.task(t, 1); got.Status != TaskInProgress || got.Owner != "coder" {
		t.Fatalf("the board changed with the switch off: %+v", got)
	}
}

func TestReleaseSkipsTheOwnerAndNonChatRooms(t *testing.T) {
	f := newSharedFixture(t)
	ctx := context.Background()
	f.tasks(t, 1)
	f.set(t, 1, TaskInProgress, "boss")
	// The chat's own agent is the room's owner, not a worker.
	if ids, err := f.s.ReleaseWorkerTasks(ctx, "rm-1", "boss"); err != nil || len(ids) != 0 {
		t.Fatalf("release of the owner = %v, %v", ids, err)
	}
	if got := f.task(t, 1); got.Owner != "boss" || got.Status != TaskInProgress {
		t.Fatalf("task = %+v", got)
	}
}

func TestReassignReleasedGivesBackWhatIsStillFree(t *testing.T) {
	f := newSharedFixture(t)
	ctx := context.Background()
	f.tasks(t, 4)
	for _, id := range []int64{1, 2, 3} {
		f.set(t, id, TaskInProgress, "coder")
	}
	if ids, err := f.s.ReleaseWorkerTasks(ctx, "rm-1", "coder"); err != nil || len(ids) != 3 {
		t.Fatalf("release = %v, %v", ids, err)
	}
	f.set(t, 2, TaskInProgress, "tester") // taken by somebody else meanwhile
	if _, err := f.s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-1", ID: 3, Status: strp(TaskCompleted)}); err != nil {
		t.Fatal(err)
	}
	out, err := f.s.ReassignReleased(ctx, "rm-1", "coder")
	if err != nil {
		t.Fatal(err)
	}
	if !out.Known || fmt.Sprint(out.Assigned) != "[1]" || fmt.Sprint(out.Skipped) != "[2 3]" {
		t.Fatalf("outcome = %+v", out)
	}
	if got := f.task(t, 1); got.Owner != "coder" || got.Status != TaskInProgress {
		t.Fatalf("task 1 = %+v", got)
	}
	if got := f.task(t, 2); got.Owner != "tester" {
		t.Fatalf("task 2 = %+v", got)
	}
	// Used up: a second resume has nothing recorded.
	again, err := f.s.ReassignReleased(ctx, "rm-1", "coder")
	if err != nil || again.Known && len(again.Assigned) != 0 {
		t.Fatalf("second = %+v, %v", again, err)
	}
	// A worker nothing was ever recorded for: unknown, nothing is guessed.
	unknown, err := f.s.ReassignReleased(ctx, "rm-1", "tester")
	if err != nil || unknown.Known || len(unknown.Assigned) != 0 {
		t.Fatalf("unknown = %+v, %v", unknown, err)
	}
}

func TestAgentTasksListsCompletedAndOpen(t *testing.T) {
	f := newSharedFixture(t)
	f.tasks(t, 5)
	f.set(t, 1, TaskInProgress, "coder")
	f.set(t, 2, TaskCompleted, "coder")
	f.set(t, 3, TaskPending, "coder")
	f.set(t, 4, TaskInProgress, "tester")
	done, open, err := f.s.AgentTasks(context.Background(), "rm-1", "coder")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(done) != "[2]" || fmt.Sprint(open) != "[1 3]" {
		t.Fatalf("done %v open %v", done, open)
	}
	done, open, err = f.s.AgentTasks(context.Background(), "rm-1", "nobody")
	if err != nil || len(done) != 0 || len(open) != 0 {
		t.Fatalf("nobody: %v %v %v", done, open, err)
	}
}

func TestStrandedWorkersFindsWorkersThatAreGone(t *testing.T) {
	f := newSharedFixture(t)
	ctx := context.Background()
	f.tasks(t, 3)
	f.set(t, 1, TaskInProgress, "coder")
	f.set(t, 2, TaskInProgress, "tester")
	f.set(t, 3, TaskInProgress, "other") // another chat's worker, other board: not in chat-1's list
	// coder is still active; tester closed its result as interrupted.
	if err := f.s.DeclareResult(ctx, "rm-1", "tester", testSchema, "h"); err != nil {
		t.Fatal(err)
	}
	f.s.SetSharedTasks(false) // so the close does not release by itself
	if _, err := f.s.CloseResult(ctx, "rm-1", "tester", ResultInterrupted, "x", ""); err != nil {
		t.Fatal(err)
	}
	f.s.SetSharedTasks(true)
	list, err := f.s.StrandedWorkers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]StrandedWorker{}
	for _, w := range list {
		got[w.RoomID+"/"+w.AgentID] = w
	}
	if _, ok := got["rm-1/coder"]; ok {
		t.Fatalf("an active worker with no finished result is not stranded: %+v", got)
	}
	if w, ok := got["rm-1/tester"]; !ok || w.SessionID != testerSession() || fmt.Sprint(w.IDs) != "[2]" || !w.Gone {
		t.Fatalf("stranded = %+v", got)
	}
	if ids, err := f.s.ReleaseWorkerTasks(ctx, "rm-1", "tester"); err != nil || fmt.Sprint(ids) != "[2]" {
		t.Fatalf("release = %v, %v", ids, err)
	}
	if list, _ := f.s.StrandedWorkers(ctx); len(list) != 0 {
		t.Fatalf("still stranded: %+v", list)
	}
}

// The release that follows a turn's end belongs to that turn's work: a later
// invite or resume of the same agent is not its to give back.

func (f sharedFixture) stamp(t *testing.T, id int64, at string) {
	t.Helper()
	if _, err := f.s.db.Exec(`UPDATE session_tasks SET updated_at = ? WHERE board_id = 'chat-1' AND id = ?`, at, id); err != nil {
		t.Fatal(err)
	}
}

func TestLateReleaseLeavesWhatALaterInviteHandedOut(t *testing.T) {
	f := newSharedFixture(t)
	ctx := context.Background()
	f.tasks(t, 3)
	f.set(t, 1, TaskInProgress, "coder") // the first invite's work
	endedAt := time.Now()                // the turn ends here
	time.Sleep(2 * time.Millisecond)
	// A new invite: task 1 named again, task 2 new.
	if _, err := f.s.AssignTasks(ctx, "chat-1", "coder", []int64{1, 2}); err != nil {
		t.Fatal(err)
	}
	ids, err := f.s.ReleaseWorkerTasksBefore(ctx, "rm-1", "coder", endedAt)
	if err != nil || len(ids) != 0 {
		t.Fatalf("a late release took %v (%v)", ids, err)
	}
	for _, id := range []int64{1, 2} {
		if got := f.task(t, id); got.Status != TaskInProgress || got.Owner != "coder" {
			t.Fatalf("task %d = %+v", id, got)
		}
	}
	// Without a cutoff (left, room closed, start) everything goes back.
	if ids, err := f.s.ReleaseWorkerTasks(ctx, "rm-1", "coder"); err != nil || fmt.Sprint(ids) != "[1 2]" {
		t.Fatalf("unconditional release = %v, %v", ids, err)
	}
}

func TestLateReleaseTakesTheTurnsOwnTasksAndOnlyThose(t *testing.T) {
	f := newSharedFixture(t)
	ctx := context.Background()
	f.tasks(t, 2)
	f.set(t, 1, TaskInProgress, "coder")
	endedAt := time.Now()
	time.Sleep(2 * time.Millisecond)
	f.set(t, 2, TaskInProgress, "coder") // written after the turn ended
	ids, err := f.s.ReleaseWorkerTasksBefore(ctx, "rm-1", "coder", endedAt)
	if err != nil || fmt.Sprint(ids) != "[1]" {
		t.Fatalf("release = %v, %v", ids, err)
	}
	if got := f.task(t, 2); got.Owner != "coder" {
		t.Fatalf("task 2 = %+v", got)
	}
}

func TestLateReleaseOnATieKeepsTheTask(t *testing.T) {
	f := newSharedFixture(t)
	ctx := context.Background()
	f.tasks(t, 2)
	f.set(t, 1, TaskInProgress, "coder")
	f.set(t, 2, TaskInProgress, "coder")
	endedAt := time.Now()
	f.stamp(t, 1, endedAt.Format(timeFormat))                       // the same instant: a tie
	f.stamp(t, 2, endedAt.Add(-time.Nanosecond).Format(timeFormat)) // just before
	ids, err := f.s.ReleaseWorkerTasksBefore(ctx, "rm-1", "coder", endedAt)
	if err != nil || fmt.Sprint(ids) != "[2]" {
		t.Fatalf("release = %v, %v (a tie must not release the task)", ids, err)
	}
}

func TestTheSameTaskInvitedAgainIsNewWorkAndRevertPutsTheOldStampBack(t *testing.T) {
	f := newSharedFixture(t)
	ctx := context.Background()
	f.tasks(t, 1)
	first, err := f.s.AssignTasks(ctx, "chat-1", "coder", []int64{1})
	if err != nil {
		t.Fatal(err)
	}
	endedAt := time.Now()
	time.Sleep(2 * time.Millisecond)
	again, err := f.s.AssignTasks(ctx, "chat-1", "coder", []int64{1})
	if err != nil || len(again.Changed) != 1 {
		t.Fatalf("again = %+v, %v", again, err)
	}
	if again.Changed[0].PrevUpdatedAt != first.Changed[0].WrittenAt {
		t.Fatalf("the old stamp is not remembered: %+v vs %+v", again.Changed[0], first.Changed[0])
	}
	if ids, _ := f.s.ReleaseWorkerTasksBefore(ctx, "rm-1", "coder", endedAt); len(ids) != 0 {
		t.Fatalf("the new assignment was released: %v", ids)
	}
	// The second invite fails and is reverted: the task is the first work's again.
	if err := f.s.RevertAssignment(ctx, again); err != nil {
		t.Fatal(err)
	}
	if got := f.task(t, 1); got.Status != TaskInProgress || got.Owner != "coder" || got.UpdatedAt.Format(timeFormat) != first.Changed[0].WrittenAt {
		t.Fatalf("task after the revert = %+v", got)
	}
	if ids, _ := f.s.ReleaseWorkerTasksBefore(ctx, "rm-1", "coder", endedAt); fmt.Sprint(ids) != "[1]" {
		t.Fatalf("the first work's task was not released: %v", ids)
	}
}

func TestAnEmptyReleaseNeverReplacesOrCreatesTheRecord(t *testing.T) {
	f := newSharedFixture(t)
	ctx := context.Background()
	f.tasks(t, 1)
	f.set(t, 1, TaskInProgress, "coder")
	if err := f.s.DeclareResult(ctx, "rm-1", "coder", testSchema, "h"); err != nil {
		t.Fatal(err)
	}
	// What closeOwedResult does: release first, then close the pending result,
	// whose own release finds nothing left.
	if ids, err := f.s.ReleaseWorkerTasks(ctx, "rm-1", "coder"); err != nil || len(ids) != 1 {
		t.Fatalf("release = %v, %v", ids, err)
	}
	if changed, err := f.s.CloseResult(ctx, "rm-1", "coder", ResultInterrupted, "x", ""); err != nil || !changed {
		t.Fatalf("close = %v, %v", changed, err)
	}
	if ids, known := f.s.ReleasedTasks("rm-1", "coder"); !known || fmt.Sprint(ids) != "[1]" {
		t.Fatalf("record = %v, %v: the empty second release replaced it", ids, known)
	}
	// A worker that held nothing leaves no record either.
	if ids, err := f.s.ReleaseWorkerTasks(ctx, "rm-1", "tester"); err != nil || len(ids) != 0 {
		t.Fatalf("release = %v, %v", ids, err)
	}
	if _, known := f.s.ReleasedTasks("rm-1", "tester"); known {
		t.Fatal("an empty release created a record")
	}
}

func TestACloseThatRunsLateGivesBackNothingOfALaterInvite(t *testing.T) {
	f := newSharedFixture(t)
	ctx := context.Background()
	f.tasks(t, 2)
	f.set(t, 1, TaskInProgress, "coder")
	if err := f.s.DeclareResult(ctx, "rm-1", "coder", testSchema, "h"); err != nil {
		t.Fatal(err)
	}
	endedAt := time.Now()
	time.Sleep(2 * time.Millisecond)
	if _, err := f.s.AssignTasks(ctx, "chat-1", "coder", []int64{1, 2}); err != nil {
		t.Fatal(err)
	}
	if changed, err := f.s.CloseResultAt(ctx, "rm-1", "coder", ResultFailed, "x", "", endedAt); err != nil || !changed {
		t.Fatalf("close = %v, %v", changed, err)
	}
	for _, id := range []int64{1, 2} {
		if got := f.task(t, id); got.Status != TaskInProgress || got.Owner != "coder" {
			t.Fatalf("task %d = %+v", id, got)
		}
	}
}

func TestHoldingWorkersSaysWhoIsGone(t *testing.T) {
	f := newSharedFixture(t)
	ctx := context.Background()
	f.tasks(t, 2)
	f.set(t, 1, TaskInProgress, "coder")
	f.set(t, 2, TaskInProgress, "tester")
	f.s.SetSharedTasks(false)
	if _, err := f.s.Leave(ctx, "rm-1", "tester", "x"); err != nil {
		t.Fatal(err)
	}
	f.s.SetSharedTasks(true)
	list, err := f.s.HoldingWorkers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gone := map[string]bool{}
	for _, w := range list {
		gone[w.AgentID] = w.Gone
	}
	if len(gone) != 2 || gone["coder"] || !gone["tester"] {
		t.Fatalf("holding = %v", gone)
	}
}

// A turn's close that runs late finds the row a later invite or resume opened:
// that result is still owed and must stay open; the turn's own row closes.
func TestACloseThatRunsLateLeavesALaterResultPending(t *testing.T) {
	ctx := context.Background()
	status := func(f sharedFixture) string {
		t.Helper()
		row, _, err := f.s.ResultFor(ctx, "rm-1", "coder")
		if err != nil {
			t.Fatal(err)
		}
		return row.Status
	}
	t.Run("declared later", func(t *testing.T) {
		f := newSharedFixture(t)
		endedAt := time.Now()
		time.Sleep(2 * time.Millisecond)
		if err := f.s.DeclareResult(ctx, "rm-1", "coder", testSchema, "h"); err != nil {
			t.Fatal(err)
		}
		if changed, err := f.s.CloseResultAt(ctx, "rm-1", "coder", ResultFailed, "x", "", endedAt); err != nil || changed {
			t.Fatalf("close = %v, %v", changed, err)
		}
		if got := status(f); got != ResultPending {
			t.Fatalf("status = %s", got)
		}
	})
	t.Run("resumed later", func(t *testing.T) {
		f := newSharedFixture(t)
		if err := f.s.DeclareResult(ctx, "rm-1", "coder", testSchema, "h"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.CloseResult(ctx, "rm-1", "coder", ResultInterrupted, "x", ""); err != nil {
			t.Fatal(err)
		}
		endedAt := time.Now()
		time.Sleep(2 * time.Millisecond)
		if _, err := f.s.ResumeResult(ctx, "rm-1", "coder"); err != nil {
			t.Fatal(err)
		}
		if changed, err := f.s.CloseResultAt(ctx, "rm-1", "coder", ResultFailed, "x", "", endedAt); err != nil || changed {
			t.Fatalf("close = %v, %v", changed, err)
		}
		if got := status(f); got != ResultPending {
			t.Fatalf("status = %s", got)
		}
	})
	t.Run("its own row, touched by a rejected try after the stop was asked", func(t *testing.T) {
		f := newSharedFixture(t)
		if err := f.s.DeclareResult(ctx, "rm-1", "coder", testSchema, "h"); err != nil {
			t.Fatal(err)
		}
		endedAt := time.Now()
		time.Sleep(2 * time.Millisecond)
		if _, _, err := f.s.RejectResult(ctx, "rm-1", "coder", "", "bad", 5); err != nil {
			t.Fatal(err)
		}
		if changed, err := f.s.CloseResultAt(ctx, "rm-1", "coder", ResultInterrupted, "x", "", endedAt); err != nil || !changed {
			t.Fatalf("close = %v, %v", changed, err)
		}
	})
}

// A resume that could not be queued gives the tasks back AND the record of
// them, so the next resume hands them out again. A newer release wins.
func TestRestoreReleasedPutsTheUsedRecordBackUnlessANewerOneExists(t *testing.T) {
	f := newSharedFixture(t)
	ctx := context.Background()
	f.tasks(t, 2)
	f.set(t, 1, TaskInProgress, "coder")
	if _, err := f.s.ReleaseWorkerTasks(ctx, "rm-1", "coder"); err != nil {
		t.Fatal(err)
	}
	out, err := f.s.ReassignReleased(ctx, "rm-1", "coder")
	if err != nil || len(out.Assigned) != 1 {
		t.Fatalf("out = %+v, %v", out, err)
	}
	if err := f.s.RevertAssignment(ctx, out.Assignment); err != nil {
		t.Fatal(err)
	}
	f.s.RestoreReleased("rm-1", "coder", out)
	if again, err := f.s.ReassignReleased(ctx, "rm-1", "coder"); err != nil || len(again.Assigned) != 1 || again.Assigned[0] != 1 {
		t.Fatalf("second resume = %+v, %v", again, err)
	}
	f.set(t, 2, TaskInProgress, "coder")
	if _, err := f.s.ReleaseWorkerTasks(ctx, "rm-1", "coder"); err != nil {
		t.Fatal(err)
	}
	f.s.RestoreReleased("rm-1", "coder", out)
	if ids, _ := f.s.ReleasedTasks("rm-1", "coder"); len(ids) != 2 {
		t.Fatalf("the newer record was replaced: %v", ids)
	}
}
