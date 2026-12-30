package sessionworker

import (
	"amadeus/internal/harness/approval"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/harness/sessionlog"
)

func testStore(t *testing.T) *sessionlog.Store {
	t.Helper()
	store, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func testWorker(t *testing.T, store *sessionlog.Store, execute Executor, attempts int) *Worker {
	t.Helper()
	worker, err := New(Config{
		Store: store, OwnerID: "worker-1", Execute: execute,
		LeaseTTL: 60 * time.Millisecond, PollInterval: time.Millisecond,
		RetryDelay: time.Millisecond, MaxAttempts: attempts,
	})
	if err != nil {
		t.Fatal(err)
	}
	return worker
}

func enqueue(t *testing.T, store *sessionlog.Store, id string) {
	t.Helper()
	_, err := store.Enqueue(context.Background(), sessionlog.Command{
		ID: id, SessionID: "session-1", Type: "turn.start",
	}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRunOnceCompletesACommand(t *testing.T) {
	store := testStore(t)
	enqueue(t, store, "command-1")
	var got string
	worker := testWorker(t, store, func(_ context.Context, cmd sessionlog.Command, _ Attempt) error {
		got = cmd.ID
		return nil
	}, 1)
	if err := worker.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got != "command-1" {
		t.Fatalf("executed %q", got)
	}
	if err := worker.RunOnce(context.Background()); !errors.Is(err, sessionlog.ErrInboxEmpty) {
		t.Fatalf("completed command remained claimable: %v", err)
	}
}

func TestRunRetriesThenCompletes(t *testing.T) {
	store := testStore(t)
	enqueue(t, store, "command-1")
	var calls atomic.Int32
	worker := testWorker(t, store, func(_ context.Context, _ sessionlog.Command, attempt Attempt) error {
		if attempt.Number < 1 || attempt.Max != 2 {
			t.Fatalf("attempt = %+v", attempt)
		}
		if calls.Add(1) == 1 {
			return errors.New("temporary")
		}
		return nil
	}, 2)
	if err := worker.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := worker.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("execute calls = %d, want 2", calls.Load())
	}
}

func TestHeartbeatKeepsLongCommandOwned(t *testing.T) {
	store := testStore(t)
	enqueue(t, store, "command-1")
	started := make(chan struct{})
	release := make(chan struct{})
	worker := testWorker(t, store, func(context.Context, sessionlog.Command, Attempt) error {
		close(started)
		<-release
		return nil
	}, 1)
	done := make(chan error, 1)
	go func() { done <- worker.RunOnce(context.Background()) }()
	<-started
	time.Sleep(100 * time.Millisecond)
	if _, err := store.ClaimNext(context.Background(), "worker-2", time.Now(), time.Minute); !errors.Is(err, sessionlog.ErrInboxEmpty) {
		t.Fatalf("heartbeat lease was stolen: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRunStopsCleanlyWhenIdle(t *testing.T) {
	store := testStore(t)
	worker := testWorker(t, store, func(context.Context, sessionlog.Command, Attempt) error { return nil }, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPermanentErrorIsNotRetried(t *testing.T) {
	store := testStore(t)
	enqueue(t, store, "permanent")
	cause := errors.New("timeout")
	worker := testWorker(t, store, func(context.Context, sessionlog.Command, Attempt) error { return Permanent(cause) }, 3)
	if !errors.Is(Permanent(cause), cause) {
		t.Fatal("cause lost")
	}
	if err := worker.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if err := worker.RunOnce(context.Background()); !errors.Is(err, sessionlog.ErrInboxEmpty) {
		t.Fatalf("permanent command retried: %v", err)
	}
	replay, err := store.Enqueue(context.Background(), sessionlog.Command{ID: "permanent", SessionID: "session-1", Type: "turn.start"}, time.Time{})
	if err != nil || replay.Item.Status != "failed" || replay.Item.Attempts != 1 {
		t.Fatalf("failed command: %+v %v", replay, err)
	}
}

func TestM10105ApprovalWaitDoesNotBlockOtherSessions(t *testing.T) {
	store := testStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, c := range []sessionlog.Command{{ID: "first", SessionID: "s1", Type: "turn.start"}, {ID: "same", SessionID: "s1", Type: "turn.start"}, {ID: "other", SessionID: "s2", Type: "turn.start"}} {
		if _, err := store.Enqueue(ctx, c, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	broker := approval.NewBroker()
	asked := make(chan struct{})
	other := make(chan struct{})
	same := make(chan struct{})
	defer broker.Attach("s1", func(approval.Request) { close(asked) })()
	worker := testWorker(t, store, func(ctx context.Context, c sessionlog.Command, _ Attempt) error {
		switch c.ID {
		case "first":
			_, err := broker.Ask(ctx, approval.Request{ID: "permission", SessionID: "s1"})
			return err
		case "other":
			close(other)
		case "same":
			close(same)
		}
		return nil
	}, 1)
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-asked:
	case <-time.After(time.Second):
		t.Fatal("no approval")
	}
	select {
	case <-other:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("approval blocked independent session")
	}
	select {
	case <-same:
		t.Fatal("same session overlapped")
	default:
	}
	if err := broker.Decide("permission", approval.DecisionOnce); err != nil {
		t.Fatal(err)
	}
	select {
	case <-same:
	case <-time.After(time.Second):
		t.Fatal("same session never resumed")
	}
}

// A turn that waits for sub-agents gives its lane back: with N lanes and N such
// turns parked, the sub-agents' own turns must still be claimed and run.
func TestYieldFreesALaneWhileATurnWaits(t *testing.T) {
	store := testStore(t)
	const lanes = 2
	for _, id := range []string{"parent-1", "parent-2", "child-1", "child-2"} {
		if _, err := store.Enqueue(context.Background(), sessionlog.Command{
			ID: id, SessionID: "session-" + id, Type: "turn.start",
		}, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	childrenDone := make(chan struct{}, lanes)
	release := make(chan struct{})
	var parentsWaiting atomic.Int32
	worker, err := New(Config{
		Store: store, OwnerID: "worker-1", Concurrency: lanes,
		LeaseTTL: time.Second, PollInterval: time.Millisecond, RetryDelay: time.Millisecond, MaxAttempts: 1,
		Execute: func(ctx context.Context, cmd sessionlog.Command, _ Attempt) error {
			if cmd.ID[:6] == "parent" {
				resume := Yield(ctx)
				defer resume()
				parentsWaiting.Add(1)
				select {
				case <-release:
				case <-ctx.Done():
				}
				return nil
			}
			childrenDone <- struct{}{}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	for i := 0; i < lanes; i++ {
		select {
		case <-childrenDone:
		case <-time.After(3 * time.Second):
			t.Fatalf("child %d never ran while %d parents waited: the lanes are held", i, parentsWaiting.Load())
		}
	}
	close(release)
	cancel()
	<-done
}

func TestYieldWithoutAWorkerIsANoop(t *testing.T) {
	Yield(context.Background())()
}

// Two levels of waiting (a loop room's owner waits for children that wait for
// their own): every level's lane must be given back, including the lanes a
// Yield itself started, or the pool fills with waiters and nothing can run.
func TestNestedYieldDoesNotDeadlock(t *testing.T) {
	store := testStore(t)
	const lanes = 2
	ids := []string{"parent-1", "parent-2", "child-1", "child-2", "leaf-1", "leaf-2"}
	for _, id := range ids {
		if _, err := store.Enqueue(context.Background(), sessionlog.Command{
			ID: id, SessionID: "session-" + id, Type: "turn.start",
		}, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	finished := map[string]chan struct{}{}
	for _, id := range ids {
		finished[id] = make(chan struct{})
	}
	waitFor := map[string]string{"parent-1": "child-1", "parent-2": "child-2", "child-1": "leaf-1", "child-2": "leaf-2"}
	var pool *lanePool
	var poolMu sync.Mutex
	worker, err := New(Config{
		Store: store, OwnerID: "worker-1", Concurrency: lanes,
		LeaseTTL: time.Second, PollInterval: time.Millisecond, RetryDelay: time.Millisecond, MaxAttempts: 1,
		Execute: func(ctx context.Context, cmd sessionlog.Command, _ Attempt) error {
			defer close(finished[cmd.ID])
			poolMu.Lock()
			pool, _ = ctx.Value(yieldKey{}).(*lanePool)
			poolMu.Unlock()
			if next, waits := waitFor[cmd.ID]; waits {
				resume := Yield(ctx)
				defer resume()
				select {
				case <-finished[next]:
				case <-ctx.Done():
				}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	for _, id := range []string{"parent-1", "parent-2"} {
		select {
		case <-finished[id]:
		case <-time.After(3 * time.Second):
			t.Fatalf("%s never finished: nested waits hold every lane", id)
		}
	}
	// Once the work is over the pool is back to its base lanes.
	poolMu.Lock()
	p := pool
	poolMu.Unlock()
	deadline := time.Now().Add(2 * time.Second)
	for p.extra.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := p.extra.Load(); got != 0 {
		t.Fatalf("%d extra lanes still running after the work ended", got)
	}
	cancel()
	<-done
}

// Past the cap Yield refuses (nil), so a caller never waits without a lane freed.
func TestYieldRefusesPastTheCap(t *testing.T) {
	old := maxYieldLanes
	maxYieldLanes = 1
	defer func() { maxYieldLanes = old }()
	store := testStore(t)
	enqueue(t, store, "cmd-1")
	got := make(chan [2]bool, 1)
	worker := testWorker(t, store, func(ctx context.Context, _ sessionlog.Command, _ Attempt) error {
		first := Yield(ctx)
		second := Yield(ctx)
		got <- [2]bool{first != nil, second != nil}
		if first != nil {
			first()
		}
		return nil
	}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	select {
	case r := <-got:
		if !r[0] || r[1] {
			t.Fatalf("first/second yield granted = %v, want true/false", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("command never ran")
	}
	cancel()
	<-done
}

// Seen live: after the machine slept, a lease ran out under a running command,
// the lane returned "session lease lost" and the gateway had no worker left.
// The lane goes on, and the half-run command is closed, never run again.
func TestRunSurvivesALostLeaseAndDoesNotRerunTheCommand(t *testing.T) {
	store := testStore(t)
	enqueue(t, store, "command-1")
	var firstRuns atomic.Int32
	lost := make(chan string, 4)
	second := make(chan struct{})
	worker, err := New(Config{
		Store: store, OwnerID: "worker-1",
		Execute: func(ctx context.Context, cmd sessionlog.Command, _ Attempt) error {
			if cmd.ID == "command-1" {
				firstRuns.Add(1)
				// Stall past the lease with the heartbeat unable to keep it: the
				// clock a sleeping machine wakes up to.
				<-ctx.Done()
				return ctx.Err()
			}
			close(second)
			return nil
		},
		OnLeaseLost:  func(cmd sessionlog.Command) { lost <- cmd.ID },
		LeaseTTL:     60 * time.Millisecond,
		PollInterval: time.Millisecond, RetryDelay: time.Millisecond, MaxAttempts: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	// Another owner's claim after expiry is what a lost lease looks like; here
	// the lease is simply made to be over by taking it for a moment.
	deadline := time.Now().Add(2 * time.Second)
	for firstRuns.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if err := store.ExpireLeasesForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-lost:
		if id != "command-1" {
			t.Fatalf("lost %q", id)
		}
	case err := <-done:
		t.Fatalf("the worker stopped after a lost lease: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("the lost lease was never noticed")
	}
	if _, err := store.Enqueue(context.Background(), sessionlog.Command{ID: "command-2", SessionID: "session-1", Type: "turn.start"}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-second:
	case err := <-done:
		t.Fatalf("the worker stopped: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("the next command of the same session never ran")
	}
	time.Sleep(150 * time.Millisecond) // well past the lease: a reclaim would have happened
	if n := firstRuns.Load(); n != 1 {
		t.Fatalf("the half-run command ran %d times", n)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

// The restart path is unchanged: a command left running by ANOTHER owner (a
// gateway that died) is still picked up and run.
func TestAnotherOwnersExpiredCommandStillRuns(t *testing.T) {
	store := testStore(t)
	enqueue(t, store, "command-1")
	if _, err := store.ClaimNext(context.Background(), "dead-gateway:1", time.Now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := store.ExpireLeasesForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	ran, lost := false, false
	worker, err := New(Config{
		Store: store, OwnerID: "worker-1",
		Execute:     func(context.Context, sessionlog.Command, Attempt) error { ran = true; return nil },
		OnLeaseLost: func(sessionlog.Command) { lost = true },
		LeaseTTL:    time.Second, PollInterval: time.Millisecond, RetryDelay: time.Millisecond, MaxAttempts: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !ran || lost {
		t.Fatalf("ran=%v lost=%v", ran, lost)
	}
}

// A command the gateway says can resume (a turn waiting on a saved approval)
// is not closed after a lost lease: it runs again.
func TestAResumableCommandRunsAgainAfterALostLease(t *testing.T) {
	store := testStore(t)
	enqueue(t, store, "command-1")
	var runs atomic.Int32
	var lost atomic.Int32
	worker, err := New(Config{
		Store: store, OwnerID: "worker-1",
		Execute: func(ctx context.Context, _ sessionlog.Command, _ Attempt) error {
			if runs.Add(1) == 1 {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		},
		OnLeaseLost:   func(sessionlog.Command) { lost.Add(1) },
		KeepForResume: func(sessionlog.Command) bool { return true },
		LeaseTTL:      60 * time.Millisecond, PollInterval: time.Millisecond, RetryDelay: time.Millisecond, MaxAttempts: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for runs.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if err := store.ExpireLeasesForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for runs.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if runs.Load() != 2 || lost.Load() != 0 {
		t.Fatalf("runs=%d lost=%d", runs.Load(), lost.Load())
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

// Seen on CI: another lane of the same worker picks the command up to close it
// just before the lane that ran it gives it up. The turn is still reported.
func TestALostLeaseHeldByAnotherLaneIsReported(t *testing.T) {
	store := testStore(t)
	enqueue(t, store, "command-1")
	var lost atomic.Int32
	started := make(chan struct{})
	worker, err := New(Config{
		Store: store, OwnerID: "worker-1",
		Execute: func(ctx context.Context, _ sessionlog.Command, _ Attempt) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		},
		OnLeaseLost: func(sessionlog.Command) { lost.Add(1) },
		LeaseTTL:    60 * time.Millisecond, PollInterval: time.Millisecond, RetryDelay: time.Millisecond, MaxAttempts: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- worker.RunOnce(context.Background()) }()
	<-started
	if err := store.ExpireLeasesForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimNext(context.Background(), "worker-1/2", time.Now(), time.Minute); err != nil {
		t.Fatalf("the other lane could not take the command: %v", err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the lost lease was never noticed")
	}
	if lost.Load() != 1 {
		t.Fatalf("reported %d times, want 1", lost.Load())
	}
}

// A command another owner took over is theirs: the lane that lost it does not
// end its turn.
func TestALostLeaseTakenByAnotherOwnerIsNotReported(t *testing.T) {
	store := testStore(t)
	enqueue(t, store, "command-1")
	var lost atomic.Int32
	started := make(chan struct{})
	worker, err := New(Config{
		Store: store, OwnerID: "worker-1",
		Execute: func(ctx context.Context, _ sessionlog.Command, _ Attempt) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		},
		OnLeaseLost: func(sessionlog.Command) { lost.Add(1) },
		LeaseTTL:    60 * time.Millisecond, PollInterval: time.Millisecond, RetryDelay: time.Millisecond, MaxAttempts: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- worker.RunOnce(context.Background()) }()
	<-started
	if err := store.ExpireLeasesForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimNext(context.Background(), "other-gateway:9", time.Now(), time.Minute); err != nil {
		t.Fatalf("the other owner could not take the command: %v", err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, sessionlog.ErrLeaseLost) {
			t.Fatalf("RunOnce: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the lost lease was never noticed")
	}
	if lost.Load() != 0 {
		t.Fatal("the turn of a command another owner holds was reported lost")
	}
}
