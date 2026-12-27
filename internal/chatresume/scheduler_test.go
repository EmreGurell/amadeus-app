package chatresume

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"amadeus/internal/router"
)

func TestRetrySourcesMatchTheRouter(t *testing.T) {
	for got, want := range map[string]string{
		SourceProvider: router.RetrySourceProvider, SourceUsageWindow: router.RetrySourceUsageWindow,
		SourceRetryAfter: router.RetrySourceRetryAfter, SourceEstimate: router.RetrySourceEstimate,
	} {
		if got != want {
			t.Errorf("%q != router's %q", got, want)
		}
	}
	if TrustedSource(router.RetrySourceEstimate) {
		t.Error("the estimate is trusted")
	}
}

// startLoop starts s with a hook that reports each time the clock's loop has
// finished a pass and is about to wait.
func startLoop(t *testing.T, s *Scheduler) <-chan struct{} {
	t.Helper()
	passes := make(chan struct{}, 16)
	s.waiting = func() { passes <- struct{}{} }
	// A poke left by an Arm before Start is dropped: the first pass sees
	// everything anyway. Left in place, the loop could take it and start a
	// second pass while the test sets the fake clock, and arm its timer from
	// the new time with a wait reckoned from the old one: it would never fire.
	select {
	case <-s.kick:
	default:
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	return passes
}

func awaitPass(t *testing.T, passes <-chan struct{}) {
	t.Helper()
	select {
	case <-passes:
	case <-time.After(5 * time.Second):
		t.Fatal("the clock did not wake")
	}
}

func TestClockRebuildsFromTheDirectoryAndFires(t *testing.T) {
	dir := t.TempDir()
	clock := newFakeClock(t0)
	first, _ := openTest(t, dir, clock, nil)
	in := mustArm(t, first, plan("c1", "turn-1", t0.Add(time.Hour)))
	_ = first.Close()

	f := &fires{}
	s, _ := openTest(t, dir, clock, f.fire)
	if got := mustGet(t, s, "c1"); got.Revision != in.Revision || got.Status != StatusArmed {
		t.Fatalf("rebuilt: %+v", got)
	}
	passes := startLoop(t, s)
	awaitPass(t, passes)
	clock.Set(in.FireAt)
	awaitPass(t, passes)
	if f.count() != 1 || mustGet(t, s, "c1").Status != StatusFired {
		t.Fatalf("fires %d, %+v", f.count(), mustGet(t, s, "c1"))
	}
}

func TestClockPollsWithoutAnyIntent(t *testing.T) {
	clock := newFakeClock(t0)
	clock.created = make(chan time.Duration, 16)
	s, _ := openTest(t, t.TempDir(), clock, (&fires{}).fire)
	passes := startLoop(t, s)
	awaitPass(t, passes)
	if d := <-clock.created; d != PollInterval {
		t.Fatalf("first wait %v, want the poll", d)
	}
	// An intent armed later wakes the loop, which then waits for its time.
	in := mustArm(t, s, plan("c1", "turn-1", t0.Add(40*time.Second)))
	awaitPass(t, passes)
	if d := <-clock.created; d != in.FireAt.Sub(t0) {
		t.Fatalf("wait %v, want until %v", d, in.FireAt)
	}
}

func TestNoFireAfterClose(t *testing.T) {
	clock := newFakeClock(t0)
	f := &fires{}
	s, _ := openTest(t, t.TempDir(), clock, f.fire)
	in := mustArm(t, s, plan("c1", "turn-1", t0.Add(time.Hour)))
	passes := startLoop(t, s)
	awaitPass(t, passes)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	clock.Set(in.FireAt)
	s.wake()
	if f.count() != 0 {
		t.Fatal("fired after Close")
	}
	if _, err := s.Arm(plan("c2", "turn-2", clock.Now().Add(time.Hour))); !errors.Is(err, ErrClosed) {
		t.Fatalf("arm after close: %v", err)
	}
	if _, err := s.CancelForChat("c1", ReasonNewTurn); !errors.Is(err, ErrClosed) {
		t.Fatalf("cancel after close: %v", err)
	}
	if _, err := s.List(); !errors.Is(err, ErrClosed) {
		t.Fatalf("list after close: %v", err)
	}
	if _, _, err := s.Get("c1"); !errors.Is(err, ErrClosed) {
		t.Fatalf("get after close: %v", err)
	}
	if err := s.Start(); !errors.Is(err, ErrClosed) {
		t.Fatalf("start after close: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	var none *Scheduler
	if err := none.Close(); err != nil || !none.Passive() {
		t.Fatal("nil scheduler")
	}
}

func TestCloseWaitsForARunningFire(t *testing.T) {
	dir := t.TempDir()
	clock := newFakeClock(t0)
	entered := make(chan struct{})
	release := make(chan struct{})
	f := &fires{answer: func(Intent) Outcome {
		close(entered)
		<-release
		return Fired("turn-2")
	}}
	s, _ := openTest(t, dir, clock, f.fire)
	in := mustArm(t, s, plan("c1", "turn-1", t0.Add(time.Hour)))
	passes := startLoop(t, s)
	awaitPass(t, passes)
	clock.Set(in.FireAt)
	<-entered
	closed := make(chan struct{})
	go func() { _ = s.Close(); close(closed) }()
	select {
	case <-closed:
		t.Fatal("Close did not wait for the running fire")
	default:
	}
	close(release)
	<-closed
	reopened, _ := openTest(t, dir, clock, nil)
	if got := mustGet(t, reopened, "c1"); got.Status != StatusFired {
		t.Fatalf("the running fire's result was not written: %+v", got)
	}
}

func TestCloseGivesUpOnAStuckFire(t *testing.T) {
	dir := t.TempDir()
	clock := newFakeClock(t0)
	entered := make(chan struct{})
	release := make(chan struct{})
	var gotCtx context.Context
	f := &fires{answer: func(in Intent) Outcome {
		close(entered)
		<-release
		return Fired("turn-2")
	}}
	s, _ := openTest(t, dir, clock, func(ctx context.Context, in Intent) Outcome { gotCtx = ctx; return f.fire(ctx, in) })
	in := mustArm(t, s, plan("c1", "turn-1", t0.Add(time.Hour)))
	passes := startLoop(t, s)
	awaitPass(t, passes)
	clock.Set(in.FireAt)
	<-entered
	clock.mu.Lock()
	clock.created = make(chan time.Duration, 1)
	clock.mu.Unlock()
	closed := make(chan struct{})
	go func() { _ = s.Close(); close(closed) }()
	if d := <-clock.created; d != CloseWait {
		t.Fatalf("close waits %v", d)
	}
	clock.Advance(CloseWait)
	<-closed
	if gotCtx.Err() == nil {
		t.Fatal("the stuck fire's context was not cancelled")
	}
	// Still firing on disk: the next start fails it as interrupted.
	reopened, _ := openTest(t, dir, clock, nil)
	if got := mustGet(t, reopened, "c1"); got.Status != StatusFiring {
		t.Fatalf("on disk: %+v", got)
	}
	close(release)
	<-s.done
}

func TestStartPrunesOldFinalIntentsOnly(t *testing.T) {
	dir := t.TempDir()
	old := t0.Add(-KeepFinished - 24*time.Hour)
	clock := newFakeClock(old)
	seed, _ := openTest(t, dir, clock, (&fires{}).fire)
	done := mustArm(t, seed, plan("done", "turn-1", old.Add(time.Hour)))
	waiting := mustArm(t, seed, plan("waiting", "turn-2", old.Add(time.Hour)))
	recent := mustArm(t, seed, plan("recent", "turn-3", old.Add(time.Hour)))
	if _, err := seed.CancelForChat("done", "user"); err != nil {
		t.Fatal(err)
	}
	// Blocked a month ago and never decided: still open.
	clock.Set(waiting.FireAt)
	seed.mu.Lock()
	cur := seed.intents["waiting"]
	if _, err := seed.setLocked(cur, StatusBlocked, clock.Now(), nil); err != nil {
		t.Fatal(err)
	}
	seed.mu.Unlock()
	_ = seed.Close()
	recentChange := recent
	recentChange.Status, recentChange.Revision = StatusCancelled, recent.Revision+1
	recentChange.ChangedAt = t0.Add(-24 * time.Hour)
	if err := seed.store.write(recentChange); err != nil {
		t.Fatal(err)
	}
	_ = done

	clock.Set(t0)
	s, _ := openTest(t, dir, clock, (&fires{}).fire)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Get("done"); ok {
		t.Fatal("an old final intent was kept")
	}
	if _, err := os.Stat(filepath.Join(dir, fileKey("done")+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("its file: %v", err)
	}
	if got := mustGet(t, s, "waiting"); got.Status != StatusBlocked {
		t.Fatalf("an open intent was pruned or changed: %+v", got)
	}
	if got := mustGet(t, s, "recent"); got.Status != StatusCancelled {
		t.Fatalf("a recent final intent was pruned: %+v", got)
	}
}

// Passive (nothing wired to fire): even a due intent, an interrupted one and
// an old final one are left exactly as they are.
func TestPassiveSchedulerChangesNothing(t *testing.T) {
	dir := t.TempDir()
	old := t0.Add(-KeepFinished - 24*time.Hour)
	clock := newFakeClock(old)
	seed, _ := openTest(t, dir, clock, nil)
	mustArm(t, seed, plan("final", "turn-1", old.Add(time.Hour)))
	if _, err := seed.CancelForChat("final", "user"); err != nil {
		t.Fatal(err)
	}
	clock.Set(t0)
	due := mustArm(t, seed, plan("due", "turn-2", t0.Add(time.Hour)))
	firing := mustArm(t, seed, plan("firing", "turn-3", t0.Add(time.Hour)))
	firing.Status, firing.Revision = StatusFiring, firing.Revision+1
	if err := seed.store.write(firing); err != nil {
		t.Fatal(err)
	}
	_ = seed.Close()
	snapshot := func() map[string][]byte {
		out := map[string][]byte{}
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			out[e.Name()] = readFile(t, filepath.Join(dir, e.Name()))
		}
		return out
	}
	before := snapshot()

	s, _ := openTest(t, dir, clock, nil)
	if !s.Passive() {
		t.Fatal("not passive")
	}
	passes := startLoop(t, s)
	awaitPass(t, passes)
	clock.Set(due.FireAt)
	clock.Advance(PollInterval)
	awaitPass(t, passes)
	clock.Advance(3 * time.Hour)
	awaitPass(t, passes)
	if list, err := s.List(); err != nil || len(list) != 3 {
		t.Fatalf("list: %v, %v", list, err)
	}
	_ = s.Close()
	after := snapshot()
	if len(after) != len(before) {
		t.Fatalf("files %d -> %d", len(before), len(after))
	}
	for name, data := range before {
		if !bytes.Equal(after[name], data) {
			t.Fatalf("%s changed", name)
		}
	}
}
