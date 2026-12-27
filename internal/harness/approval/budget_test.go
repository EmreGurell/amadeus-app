package approval

import (
	"context"
	"errors"
	"sync"
	"testing"
)

type trackedBudget struct {
	mu              sync.Mutex
	pauses, resumes int
}

func (b *trackedBudget) Pause()  { b.mu.Lock(); defer b.mu.Unlock(); b.pauses++ }
func (b *trackedBudget) Resume() { b.mu.Lock(); defer b.mu.Unlock(); b.resumes++ }
func TestAskBudgetEveryReturn(t *testing.T) {
	for _, decision := range []bool{true, false} {
		t.Run(map[bool]string{true: "decision", false: "cancellation"}[decision], func(t *testing.T) {
			b := NewBroker()
			budget := &trackedBudget{}
			detach := b.AttachBudget("s", budget)
			defer detach()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { _, err := b.Ask(ctx, Request{ID: "a", SessionID: "s"}); done <- err }()
			waitForPending(t, b, 1)
			budget.mu.Lock()
			p, r := budget.pauses, budget.resumes
			budget.mu.Unlock()
			if p != 1 || r != 0 {
				t.Fatalf("during wait %d/%d", p, r)
			}
			if decision {
				if err := b.Decide("a", DecisionDeny); err != nil {
					t.Fatal(err)
				}
			} else {
				cancel()
			}
			err := <-done
			if !decision && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			budget.mu.Lock()
			defer budget.mu.Unlock()
			if budget.pauses != 1 || budget.resumes != 1 {
				t.Fatal("unbalanced budget")
			}
		})
	}
}
func TestAttachBudgetGenerationAndInvalidRequests(t *testing.T) {
	b := NewBroker()
	old, new := &trackedBudget{}, &trackedBudget{}
	detach := b.AttachBudget("s", old)
	detachNew := b.AttachBudget("s", new)
	defer detachNew()
	detach()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = b.Ask(ctx, Request{ID: "a", SessionID: "s"})
	_, _ = b.Ask(ctx, Request{SessionID: "s"})
	if old.pauses != 0 || new.pauses != 1 || new.resumes != 1 {
		t.Fatal("generation or invalid request touched budget")
	}
}

func TestAskDuplicateDoesNotPauseBudget(t *testing.T) {
	b := NewBroker()
	budget := &trackedBudget{}
	detach := b.AttachBudget("s", budget)
	defer detach()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := b.Ask(ctx, Request{ID: "a", SessionID: "s"}); done <- err }()
	waitForPending(t, b, 1)
	if _, err := b.Ask(ctx, Request{ID: "a", SessionID: "s"}); err == nil {
		t.Fatal("duplicate accepted")
	}
	cancel()
	<-done
	if budget.pauses != 1 || budget.resumes != 1 {
		t.Fatal("duplicate changed pause count")
	}
}
