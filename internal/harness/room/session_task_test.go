package room

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func newTestTask(t *testing.T, s *Store, board, subject string) Task {
	t.Helper()
	task, err := s.CreateTask(context.Background(), NewTask{BoardID: board, Subject: subject})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func taskIDs(list []Task) []int64 {
	out := make([]int64, len(list))
	for i, t := range list {
		out[i] = t.ID
	}
	return out
}

// Ids grow within a board, are never reused after a delete, and every board
// counts its own; a deleted task leaves the list and cannot be read or
// updated (acceptance 3 and 6).
func TestSessionTasksIDsAndBoards(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	a1 := newTestTask(t, s, "chat-a", "Şemayı yaz")
	a2 := newTestTask(t, s, "chat-a", "Testleri yaz")
	b1 := newTestTask(t, s, "chat-b", "Başka sohbet")
	if a1.ID != 1 || a2.ID != 2 || b1.ID != 1 {
		t.Fatalf("ids = %d, %d, %d; want 1, 2 and 1 on the other board", a1.ID, a2.ID, b1.ID)
	}
	if a1.Status != TaskPending || a1.BoardID != "chat-a" || a1.CreatedAt.IsZero() {
		t.Fatalf("new task = %+v", a1)
	}
	if _, err := s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 2, Status: strp(TaskDeleted)}); err != nil {
		t.Fatal(err)
	}
	a3 := newTestTask(t, s, "chat-a", "Üçüncü")
	if a3.ID != 3 {
		t.Fatalf("id after a delete = %d, want 3 (never reused)", a3.ID)
	}
	list, err := s.BoardTasks(ctx, "chat-a")
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(taskIDs(list)); got != "[1 3]" {
		t.Fatalf("board ids = %s, want [1 3]", got)
	}
	if _, err := s.BoardTask(ctx, "chat-a", 2); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("reading a deleted task: %v, want ErrTaskNotFound", err)
	}
	if _, err := s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 2, Status: strp(TaskPending)}); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("updating a deleted task: %v, want ErrTaskNotFound", err)
	}
	// The other board sees none of it.
	other, err := s.BoardTasks(ctx, "chat-b")
	if err != nil {
		t.Fatal(err)
	}
	if len(other) != 1 || other[0].Subject != "Başka sohbet" {
		t.Fatalf("other board = %+v", other)
	}
	if _, err := s.BoardTask(ctx, "chat-b", 3); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("another board's id: %v, want ErrTaskNotFound", err)
	}
}

func TestSessionTaskUpdateFields(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	newTestTask(t, s, "chat-a", "İlk")
	got, err := s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 1, Status: strp(TaskInProgress),
		Subject: strp("Yeni konu"), Description: strp("ayrıntı"), ActiveForm: strp("Yazılıyor"), Owner: strp("hera")})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != TaskInProgress || got.Subject != "Yeni konu" || got.Description != "ayrıntı" || got.ActiveForm != "Yazılıyor" || got.Owner != "hera" {
		t.Fatalf("updated = %+v", got)
	}
	if !got.UpdatedAt.After(got.CreatedAt) && !got.UpdatedAt.Equal(got.CreatedAt) {
		t.Fatalf("updated_at %v before created_at %v", got.UpdatedAt, got.CreatedAt)
	}
	// Two tasks in progress at once are allowed (owners, H6.2).
	newTestTask(t, s, "chat-a", "İkinci")
	if _, err := s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 2, Status: strp(TaskInProgress)}); err != nil {
		t.Fatalf("a second in_progress: %v", err)
	}
}

// Acceptance 4: dependencies both ways, the open blockers, and the refusals.
func TestSessionTaskDependencies(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	for _, subject := range []string{"bir", "iki", "üç", "dört"} {
		newTestTask(t, s, "chat-a", subject)
	}
	// 3 is blocked by 1 and 2; 1 blocks 4.
	if _, err := s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 3, AddBlockedBy: []int64{1, 2}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 1, AddBlocks: []int64{4}}); err != nil {
		t.Fatal(err)
	}
	list, _ := s.BoardTasks(ctx, "chat-a")
	byID := map[int64]Task{}
	for _, task := range list {
		byID[task.ID] = task
	}
	if got := fmt.Sprint(byID[3].BlockedBy, byID[1].Blocks, byID[2].Blocks, byID[4].BlockedBy); got != "[1 2] [3 4] [3] [1]" {
		t.Fatalf("edges = %s", got)
	}
	if got := fmt.Sprint(OpenBlockers(byID[3], list)); got != "[1 2]" {
		t.Fatalf("open blockers of 3 = %s", got)
	}
	// 1 completed: no longer blocks; 2 deleted: no longer blocks either.
	s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 1, Status: strp(TaskCompleted)})
	s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 2, Status: strp(TaskDeleted)})
	list, _ = s.BoardTasks(ctx, "chat-a")
	for _, task := range list {
		if task.ID == 3 || task.ID == 4 {
			if b := OpenBlockers(task, list); len(b) != 0 {
				t.Fatalf("task %d still blocked by %v", task.ID, b)
			}
		}
	}
	// Adding an edge twice keeps one.
	if got, err := s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 4, AddBlockedBy: []int64{1}}); err != nil || fmt.Sprint(got.BlockedBy) != "[1]" {
		t.Fatalf("repeat edge: %v %v", got.BlockedBy, err)
	}

	cases := []struct {
		name string
		u    TaskUpdate
		want error
	}{
		{"self blocked by", TaskUpdate{BoardID: "chat-a", ID: 3, AddBlockedBy: []int64{3}}, ErrTaskSelfDependency},
		{"self blocks", TaskUpdate{BoardID: "chat-a", ID: 3, AddBlocks: []int64{3}}, ErrTaskSelfDependency},
		{"unknown blocker", TaskUpdate{BoardID: "chat-a", ID: 3, AddBlockedBy: []int64{99}}, ErrTaskNotFound},
		{"deleted blocker", TaskUpdate{BoardID: "chat-a", ID: 3, AddBlockedBy: []int64{2}}, ErrTaskNotFound},
		// 3 is blocked by 1; 1 blocked by 3 closes a loop, either way it is said.
		{"cycle blocked by", TaskUpdate{BoardID: "chat-a", ID: 1, AddBlockedBy: []int64{3}}, ErrTaskCycle},
		{"cycle blocks", TaskUpdate{BoardID: "chat-a", ID: 3, AddBlocks: []int64{1}}, ErrTaskCycle},
	}
	for _, c := range cases {
		before, _ := s.BoardTasks(ctx, "chat-a")
		if _, err := s.UpdateTask(ctx, c.u); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
		after, _ := s.BoardTasks(ctx, "chat-a")
		if fmt.Sprint(before) != fmt.Sprint(after) {
			t.Errorf("%s: a refused update changed the board", c.name)
		}
	}
	// A longer loop: 5 blocked by 4, 4 blocked by 1 (above) - 1 blocked by 5 closes it.
	newTestTask(t, s, "chat-a", "beş")
	if _, err := s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 5, AddBlockedBy: []int64{4}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 1, AddBlockedBy: []int64{5}}); !errors.Is(err, ErrTaskCycle) {
		t.Fatalf("three-step loop: %v", err)
	}
}

// Acceptance 5: limits and bad input, each a plain error, nothing written.
func TestSessionTaskLimits(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	long := func(n int) string { return strings.Repeat("ş", n) }
	bad := []NewTask{
		{BoardID: "", Subject: "x"},
		{BoardID: "chat-a", Subject: "   "},
		{BoardID: "chat-a", Subject: long(TaskSubjectMaxChars + 1)},
		{BoardID: "chat-a", Subject: "x", Description: long(TaskDescriptionMaxChars + 1)},
		{BoardID: "chat-a", Subject: "x", ActiveForm: long(TaskActiveFormMaxChars + 1)},
	}
	for i, n := range bad {
		if _, err := s.CreateTask(ctx, n); err == nil {
			t.Errorf("bad task %d was created", i)
		}
	}
	if _, err := s.CreateTask(ctx, NewTask{BoardID: "chat-a", Subject: long(TaskSubjectMaxChars), Description: long(TaskDescriptionMaxChars)}); err != nil {
		t.Fatalf("at the limits: %v", err)
	}
	if _, err := s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 1, Status: strp("done")}); !errors.Is(err, ErrTaskInvalid) {
		t.Fatalf("unknown status: %v", err)
	}
	if _, err := s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 1, Subject: strp("")}); !errors.Is(err, ErrTaskInvalid) {
		t.Fatalf("empty subject: %v", err)
	}
	if _, err := s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 1, Owner: strp(long(TaskOwnerMaxChars + 1))}); !errors.Is(err, ErrTaskInvalid) {
		t.Fatalf("long owner: %v", err)
	}
	if _, err := s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 1}); !errors.Is(err, ErrTaskInvalid) {
		t.Fatalf("an update that changes nothing: %v", err)
	}
	if _, err := s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 42, Status: strp(TaskCompleted)}); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	for i := 2; i <= TaskBoardMax; i++ {
		newTestTask(t, s, "chat-a", fmt.Sprintf("görev %d", i))
	}
	if _, err := s.CreateTask(ctx, NewTask{BoardID: "chat-a", Subject: "fazla"}); !errors.Is(err, ErrTaskBoardFull) {
		t.Fatalf("task %d: %v, want ErrTaskBoardFull", TaskBoardMax+1, err)
	}
	// A deleted task makes room.
	s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 7, Status: strp(TaskDeleted)})
	if task, err := s.CreateTask(ctx, NewTask{BoardID: "chat-a", Subject: "yer açıldı"}); err != nil || task.ID != TaskBoardMax+1 {
		t.Fatalf("after a delete: %+v %v", task, err)
	}
}

// Acceptance 10: the board outlives a reopen; a database from before the
// table opens and gains it.
func TestSessionTasksSurviveAReopen(t *testing.T) {
	s, path := openGoalStore(t)
	ctx := context.Background()
	newTestTask(t, s, "chat-a", "bir")
	newTestTask(t, s, "chat-a", "iki")
	if _, err := s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 2, AddBlockedBy: []int64{1}, Status: strp(TaskInProgress), ActiveForm: strp("İkinci yapılıyor")}); err != nil {
		t.Fatal(err)
	}
	want, _ := s.BoardTasks(ctx, "chat-a")
	s.Close()
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	got, err := s2.BoardTasks(ctx, "chat-a")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Fatalf("after reopen\n got %+v\nwant %+v", got, want)
	}
	if task := newTestTask(t, s2, "chat-a", "üç"); task.ID != 3 {
		t.Fatalf("id after reopen = %d", task.ID)
	}
}

func TestSessionTasksOpenAnOldDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rooms.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE session_tasks`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if task := newTestTask(t, s, "chat-a", "bir"); task.ID != 1 {
		t.Fatalf("id = %d", task.ID)
	}
}

// Acceptance 12: parallel updates of one task all land, and parallel creates
// get distinct ids.
func TestSessionTasksConcurrentWrites(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	const n = 20
	for i := 0; i <= n; i++ {
		newTestTask(t, s, "chat-a", fmt.Sprintf("g%d", i))
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2*n)
	for i := 2; i <= n+1; i++ {
		wg.Add(2)
		go func(id int64) {
			defer wg.Done()
			_, err := s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-a", ID: 1, AddBlockedBy: []int64{id}})
			errs <- err
		}(int64(i))
		go func() {
			defer wg.Done()
			_, err := s.CreateTask(ctx, NewTask{BoardID: "chat-a", Subject: "paralel"})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	one, err := s.BoardTask(ctx, "chat-a", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(one.BlockedBy) != n {
		t.Fatalf("blocked by %d tasks, want %d: %v", len(one.BlockedBy), n, one.BlockedBy)
	}
	list, _ := s.BoardTasks(ctx, "chat-a")
	seen := map[int64]bool{}
	for _, task := range list {
		if seen[task.ID] {
			t.Fatalf("id %d twice", task.ID)
		}
		seen[task.ID] = true
		if task.ID >= 2 && task.ID <= n+1 && fmt.Sprint(task.Blocks) != "[1]" {
			t.Fatalf("task %d blocks %v, want [1]", task.ID, task.Blocks)
		}
	}
	if len(list) != 2*n+1 {
		t.Fatalf("%d tasks, want %d", len(list), 2*n+1)
	}
}
