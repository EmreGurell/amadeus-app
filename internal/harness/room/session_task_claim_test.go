package room

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

// H6.2d: a worker takes a free task by setting it in_progress.

func claim(f sharedFixture, session string, id int64) (WorkerUpdated, error) {
	return f.s.WorkerUpdateTask(context.Background(), WorkerTaskUpdate{SessionID: session, ID: id, Status: strp(TaskInProgress)})
}

func TestWorkerClaimsAFreeTaskInOneWrite(t *testing.T) {
	f := newSharedFixture(t)
	f.tasks(t, 2)
	note := "başladım"
	got, err := f.s.WorkerUpdateTask(context.Background(), WorkerTaskUpdate{SessionID: coderSession(), ID: 1, Status: strp(TaskInProgress), Note: &note})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Claimed || got.Task.Owner != "coder" || got.Task.Status != TaskInProgress {
		t.Fatalf("claim = %+v", got)
	}
	tk := f.task(t, 1)
	if tk.Owner != "coder" || tk.Status != TaskInProgress || !strings.Contains(tk.Description, "[coder] başladım") {
		t.Fatalf("stored = %+v", tk)
	}
	// Its own task again is no claim.
	again, err := claim(f, coderSession(), 1)
	if err != nil || again.Claimed {
		t.Fatalf("own task: %+v, %v", again, err)
	}
	if o := f.task(t, 2); o.Owner != "" || o.Status != TaskPending {
		t.Fatalf("task 2 moved: %+v", o)
	}
}

func TestWorkerClaimRefusals(t *testing.T) {
	f := newSharedFixture(t)
	ctx := context.Background()
	f.tasks(t, 6)
	// 2 is blocked by 1 (pending, open); 3 is the chat's own work; 4 is the
	// tester's; 5 is done.
	if _, err := f.s.UpdateTask(ctx, TaskUpdate{BoardID: "chat-1", ID: 2, AddBlockedBy: []int64{1}}); err != nil {
		t.Fatal(err)
	}
	f.set(t, 3, TaskInProgress, "")
	f.set(t, 4, TaskInProgress, "tester")
	f.set(t, 5, TaskCompleted, "")
	cases := []struct {
		name string
		id   int64
		upd  WorkerTaskUpdate
		is   error
		want []string
	}{
		{"blocked", 2, WorkerTaskUpdate{Status: strp(TaskInProgress)}, ErrTaskNotClaimable, []string{"#2", "#1"}},
		{"chat's own work", 3, WorkerTaskUpdate{Status: strp(TaskInProgress)}, ErrTaskNotClaimable, []string{"#3", "sohbetin kendi işi"}},
		{"somebody else's", 4, WorkerTaskUpdate{Status: strp(TaskInProgress)}, ErrTaskNotYours, []string{"#4", "tester"}},
		{"done", 5, WorkerTaskUpdate{Status: strp(TaskInProgress)}, ErrTaskNotYours, []string{"#5"}},
		{"complete a free task", 1, WorkerTaskUpdate{Status: strp(TaskCompleted)}, ErrTaskNotYours, []string{"#1"}},
		{"pending on a free task", 1, WorkerTaskUpdate{Status: strp(TaskPending)}, ErrTaskNotYours, []string{"#1"}},
		{"note only on a free task", 1, WorkerTaskUpdate{Note: strp("selam")}, ErrTaskNotYours, []string{"#1"}},
		{"any update of the chat's own work", 3, WorkerTaskUpdate{Status: strp(TaskCompleted)}, ErrTaskNotClaimable, []string{"#3"}},
	}
	for _, c := range cases {
		before := f.task(t, c.id)
		c.upd.SessionID, c.upd.ID = coderSession(), c.id
		_, err := f.s.WorkerUpdateTask(ctx, c.upd)
		if !errors.Is(err, c.is) {
			t.Fatalf("%s: err = %v", c.name, err)
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Fatalf("%s: %q not in %q", c.name, w, err)
			}
		}
		if after := f.task(t, c.id); after.Owner != before.Owner || after.Status != before.Status || after.Description != before.Description || !after.UpdatedAt.Equal(before.UpdatedAt) {
			t.Fatalf("%s wrote: %+v -> %+v", c.name, before, after)
		}
	}
}

func TestWorkerClaimsOneTaskAtATime(t *testing.T) {
	f := newSharedFixture(t)
	f.tasks(t, 3)
	if _, err := claim(f, coderSession(), 1); err != nil {
		t.Fatal(err)
	}
	_, err := claim(f, coderSession(), 2)
	if !errors.Is(err, ErrTaskNotClaimable) || !strings.Contains(err.Error(), "#2") || !strings.Contains(err.Error(), "#1") {
		t.Fatalf("second claim: %v", err)
	}
	if f.task(t, 2).Owner != "" {
		t.Fatal("the refused claim wrote")
	}
	// Another worker has its own limit; assigned tasks may be several.
	if _, err := claim(f, testerSession(), 2); err != nil {
		t.Fatalf("tester: %v", err)
	}
	if _, err := f.s.AssignTasks(context.Background(), "chat-1", "tester", []int64{3}); err != nil {
		t.Fatal(err)
	}
	// Handing the first back frees the limit.
	if _, err := f.s.WorkerUpdateTask(context.Background(), WorkerTaskUpdate{SessionID: coderSession(), ID: 1, Status: strp(TaskPending)}); err != nil {
		t.Fatal(err)
	}
	if _, err := claim(f, coderSession(), 3); !errors.Is(err, ErrTaskNotYours) {
		t.Fatalf("3 is the tester's: %v", err)
	}
	if _, err := claim(f, coderSession(), 1); err != nil {
		t.Fatalf("after handing back: %v", err)
	}
}

func TestWorkerClaimNeedsAnActiveWorker(t *testing.T) {
	f := newSharedFixture(t)
	f.tasks(t, 1)
	if _, err := f.s.Leave(context.Background(), "rm-1", "coder", "bitti"); err != nil {
		t.Fatal(err)
	}
	if _, err := claim(f, coderSession(), 1); !errors.Is(err, ErrWorkerInactive) {
		t.Fatalf("left worker: %v", err)
	}
	if _, err := claim(f, SessionIDFor("rm-2", "other"), 1); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("other chat's worker sees chat-2's board: %v", err)
	}
}

func TestClaimedTaskBehavesLikeAnAssignedOne(t *testing.T) {
	f := newSharedFixture(t)
	f.tasks(t, 1)
	ctx := context.Background()
	if _, err := claim(f, coderSession(), 1); err != nil {
		t.Fatal(err)
	}
	if _, open, err := f.s.AgentTasks(ctx, "rm-1", "coder"); err != nil || len(open) != 1 || open[0] != 1 {
		t.Fatalf("AgentTasks open = %v, %v", open, err)
	}
	ids, err := f.s.ReleaseWorkerTasks(ctx, "rm-1", "coder")
	if err != nil || len(ids) != 1 {
		t.Fatalf("release = %v, %v", ids, err)
	}
	if got := f.task(t, 1); got.Owner != "" || got.Status != TaskPending {
		t.Fatalf("after release: %+v", got)
	}
	out, err := f.s.ReassignReleased(ctx, "rm-1", "coder")
	if err != nil || len(out.Assigned) != 1 {
		t.Fatalf("resume reassign = %+v, %v", out, err)
	}
	// The release cutoff: a claim stamped after the turn's end survives it.
	f.set(t, 1, TaskPending, "")
	before := f.task(t, 1).UpdatedAt
	if _, err := claim(f, coderSession(), 1); err != nil {
		t.Fatal(err)
	}
	if ids, err := f.s.ReleaseWorkerTasksBefore(ctx, "rm-1", "coder", before); err != nil || len(ids) != 0 {
		t.Fatalf("a late release took the new claim: %v, %v", ids, err)
	}
}

func TestTwoWorkersClaimingOneTaskExactlyOneWins(t *testing.T) {
	f := newSharedFixture(t)
	for round := 0; round < 25; round++ {
		id := int64(round + 1)
		newTestTask(t, f.s, "chat-1", "yarış")
		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make([]error, 2)
		for i, sess := range []string{coderSession(), testerSession()} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, errs[i] = claim(f, sess, id)
			}()
		}
		close(start)
		wg.Wait()
		wins := 0
		for i, err := range errs {
			if err == nil {
				wins++
				continue
			}
			if !errors.Is(err, ErrTaskNotYours) {
				t.Fatalf("loser %d: %v", i, err)
			}
		}
		if wins != 1 {
			t.Fatalf("round %d: %d winners (%v)", round, wins, errs)
		}
		owner := f.task(t, id).Owner
		for i, err := range errs {
			if err != nil && !strings.Contains(err.Error(), owner) {
				t.Fatalf("loser %d does not name the owner %q: %v", i, owner, err)
			}
		}
		// Done, so the winner may claim again next round.
		f.set(t, id, TaskCompleted, owner)
	}
}
