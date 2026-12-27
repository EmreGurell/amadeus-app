package turnbudget

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func alive(t *testing.T, ctx context.Context, duration time.Duration) {
	t.Helper()
	select {
	case <-ctx.Done():
		t.Fatalf("early cancellation: %v", context.Cause(ctx))
	case <-time.After(duration):
	}
}
func expired(t *testing.T, ctx context.Context) {
	t.Helper()
	select {
	case <-ctx.Done():
		if !errors.Is(Error(ctx), ErrTimeout) {
			t.Fatal(context.Cause(ctx))
		}
	case <-time.After(time.Second):
		t.Fatal("budget did not expire")
	}
}
func TestBudgetNestedPause(t *testing.T) {
	ctx, b := New(context.Background())
	defer b.Close()
	b.Pause()
	b.Pause()
	ctx, cancel := WithTimeout(ctx, 60*time.Millisecond)
	defer cancel()
	alive(t, ctx, 90*time.Millisecond)
	b.Resume()
	alive(t, ctx, 90*time.Millisecond)
	b.Resume()
	expired(t, ctx)
}
func TestBudgetPreservesRemainingTime(t *testing.T) {
	ctx, b := New(context.Background())
	defer b.Close()
	ctx, _ = WithTimeout(ctx, 150*time.Millisecond)
	alive(t, ctx, 60*time.Millisecond)
	b.Pause()
	alive(t, ctx, 180*time.Millisecond)
	b.Resume()
	alive(t, ctx, 30*time.Millisecond)
	expired(t, ctx)
}
func TestBudgetExpiresActive(t *testing.T) {
	ctx, b := New(context.Background())
	defer b.Close()
	ctx, _ = WithTimeout(ctx, time.Millisecond)
	expired(t, ctx)
}
func TestBudgetParentCancellationAndClose(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	ctx, b := New(parent)
	b.Pause()
	ctx, _ = WithTimeout(ctx, time.Hour)
	cancel()
	<-ctx.Done()
	b.Resume()
	b.Close()
	if !errors.Is(Error(ctx), context.Canceled) {
		t.Fatal(Error(ctx))
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.closed {
		t.Fatal("timers not closed")
	}
}
func TestBudgetlessTimeout(t *testing.T) {
	ctx, cancel := WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	<-ctx.Done()
	if !errors.Is(Error(ctx), context.DeadlineExceeded) || errors.Is(Error(ctx), ErrTimeout) {
		t.Fatal(Error(ctx))
	}
}

func TestBudgetConcurrentPauses(t *testing.T) {
	ctx, b := New(context.Background())
	defer b.Close()
	var wg sync.WaitGroup
	release := make(chan struct{})
	paused := make(chan struct{}, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); b.Pause(); paused <- struct{}{}; <-release; b.Resume() }()
	}
	for i := 0; i < 8; i++ {
		<-paused
	}
	ctx, _ = WithTimeout(ctx, 20*time.Millisecond)
	alive(t, ctx, 60*time.Millisecond)
	close(release)
	wg.Wait()
	expired(t, ctx)
}
