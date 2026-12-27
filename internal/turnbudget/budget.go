// Package turnbudget limits CLI inactivity, excluding human approval waits.
package turnbudget

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// A turn has no total time limit: long work that keeps producing activity runs
// as long as it needs, and a wait for a person's approval is not counted.
// Only silence ends a turn.
const DefaultInactivityTimeout = 10 * time.Minute

var ErrTimeout = errors.New("tur zaman aşımına uğradı")

type contextKey struct{}

type Budget struct {
	mu                  sync.Mutex
	cancel              context.CancelCauseFunc
	active              *time.Timer
	stopParent          func() bool
	remaining, duration time.Duration
	started             time.Time
	pauses              int
	configured, closed  bool
}

// New attaches one budget to a turn. The executor selects the inactivity duration.
func New(parent context.Context) (context.Context, *Budget) {
	ctx, cancel := context.WithCancelCause(parent)
	b := &Budget{cancel: cancel}
	b.mu.Lock()
	b.stopParent = context.AfterFunc(parent, b.Close)
	b.mu.Unlock()
	return context.WithValue(ctx, contextKey{}, b), b
}

// WithTimeout preserves ordinary executor timeouts for callers without a budget.
func WithTimeout(ctx context.Context, duration time.Duration) (context.Context, context.CancelFunc) {
	b, ok := ctx.Value(contextKey{}).(*Budget)
	if !ok {
		return context.WithTimeout(ctx, duration)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.configured && !b.closed {
		b.configured = true
		b.duration, b.remaining = duration, duration
		if b.pauses == 0 {
			b.startLocked()
		}
	}
	return ctx, func() {}
}

// WithInactivityTimeout also gives standalone streaming executors a resettable
// budget. Blocking callers retain WithTimeout's ordinary deadline semantics.
func WithInactivityTimeout(ctx context.Context, duration time.Duration) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Value(contextKey{}).(*Budget); ok {
		return WithTimeout(ctx, duration)
	}
	ctx, b := New(ctx)
	ctx, _ = WithTimeout(ctx, duration)
	return ctx, b.Close
}

// Activity is called at the raw CLI transport boundary, including heartbeat and
// unrendered provider events. Normalizing may intentionally discard those events.
func Activity(ctx context.Context) {
	b, ok := ctx.Value(contextKey{}).(*Budget)
	if !ok {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || !b.configured {
		return
	}
	b.remaining = b.duration
	if b.pauses == 0 {
		b.startLocked()
	}
}

func (b *Budget) startLocked() {
	b.started = time.Now()
	if b.active != nil {
		b.active.Reset(b.remaining)
		return
	}
	b.active = time.AfterFunc(b.remaining, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		// Stop may race an already queued callback. A pause or reset invalidates it.
		if b.pauses == 0 && time.Since(b.started) >= b.remaining {
			b.expireLocked(fmt.Errorf("%w: hareketsizlik süresi %g dk", ErrTimeout, b.duration.Minutes()))
		}
	})
}

func (b *Budget) expireLocked(err error) {
	if b.closed {
		return
	}
	b.closed = true
	if b.active != nil {
		b.active.Stop()
	}
	b.cancel(err)
}

func (b *Budget) Pause() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	if b.pauses == 0 && b.configured {
		b.active.Stop()
		b.remaining -= time.Since(b.started)
		if b.remaining <= 0 {
			b.expireLocked(fmt.Errorf("%w: hareketsizlik süresi %g dk", ErrTimeout, b.duration.Minutes()))
			return
		}
	}
	b.pauses++
}

func (b *Budget) Resume() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.pauses == 0 {
		return
	}
	b.pauses--
	if b.pauses == 0 && b.configured {
		b.startLocked()
	}
}

func (b *Budget) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopParent != nil {
		b.stopParent()
	}
	b.expireLocked(context.Canceled)
}

// Error retains the timeout sentinel through subprocess and transport errors.
func Error(ctx context.Context) error {
	if cause := context.Cause(ctx); errors.Is(cause, ErrTimeout) {
		return cause
	}
	return ctx.Err()
}
