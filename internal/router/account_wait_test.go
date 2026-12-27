package router

import (
	"context"
	"errors"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/receipt"
)

// TestNextRetryAtFalseWhenNoAccountWouldEverHelp locks in 1b's own fail-fast
// guarantee: an empty pool (no claude account exists at all, not merely one
// cooling down) must never look waitable - the pre-1b immediate
// ErrNoAvailableAccount depends on this.
func TestNextRetryAtFalseWhenNoAccountWouldEverHelp(t *testing.T) {
	r := New(accounts.New(), &fakeExecutor{}, receipt.NewWriter(t.TempDir()))
	if _, ok := r.nextRetryAt("claude", "", false); ok {
		t.Fatal("nextRetryAt: ok = true, want false (no claude account exists at all)")
	}
}

// TestAwaitAccountRecoveryFailsFastWhenNothingWouldHelp is nextRetryAt's own
// guarantee observed through the function that actually blocks callers -
// must return ErrNoAvailableAccount immediately, never sleep first.
func TestAwaitAccountRecoveryFailsFastWhenNothingWouldHelp(t *testing.T) {
	r := New(accounts.New(), &fakeExecutor{}, receipt.NewWriter(t.TempDir()))
	start := time.Now()
	err := r.awaitAccountRecovery(context.Background(), "claude", "", false, nil)
	if !errors.Is(err, ErrNoAvailableAccount) {
		t.Fatalf("err = %v, want ErrNoAvailableAccount", err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("blocked for %v, want an immediate return", elapsed)
	}
}

// TestRouteWaitsThenRecoversWhenAllAccountsRateLimited is 1b's core
// contract: every candidate exhausted no longer fails the call - Route
// blocks until a cooldown lifts and completes normally, with no caller-side
// retry needed.
func TestRouteWaitsThenRecoversWhenAllAccountsRateLimited(t *testing.T) {
	pool := testPool(t) // claude-1, claude-2, codex-1
	exec := &sequencedStreamExecutor{results: map[string][]Result{
		"claude-1": {{Stderr: "rate limit", ExitCode: 1}, {Stdout: "hi", ExitCode: 0}},
		"claude-2": {{Stderr: "rate limit", ExitCode: 1}, {Stdout: "hi", ExitCode: 0}},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()),
		WithCooldown(20*time.Millisecond),
		WithAccountWaitPollInterval(5*time.Millisecond))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := r.Route(ctx, Request{Brand: "claude", Prompt: "hi", WaitForAccount: true})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if resp.AccountID != "claude-1" && resp.AccountID != "claude-2" {
		t.Fatalf("resp.AccountID = %q, want claude-1 or claude-2", resp.AccountID)
	}
	if len(exec.calls) < 3 {
		t.Fatalf("calls = %v, want at least 3 (both rate-limited once, one succeeds on retry)", exec.calls)
	}
	for _, id := range exec.calls {
		if id == "codex-1" {
			t.Fatalf("calls = %v, codex-1 must never be tried (1a's same-provider rule)", exec.calls)
		}
	}
}

// TestRouteWaitCancelledByContext: 1b's cancellation contract - a caller
// that cancels ctx while Route is waiting on an exhausted brand gets
// context.Canceled back promptly, not the long cooldown it was waiting out.
func TestRouteWaitCancelledByContext(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stderr: "rate limit", ExitCode: 1},
		"claude-2": {Stderr: "rate limit", ExitCode: 1},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithCooldown(time.Hour))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, routeErr := r.Route(ctx, Request{Brand: "claude", Prompt: "hi", WaitForAccount: true})
		done <- routeErr
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Route did not return after ctx was cancelled")
	}
}

// TestRouteStreamEmitsWaitingAccountEventOnce covers 1b's visibility half:
// RouteStream must announce the wait via a single "waiting_account" event
// (not one per poll tick - awaitAccountRecovery's own doc comment) and then
// complete normally once the cooldown lifts.
func TestRouteStreamEmitsWaitingAccountEventOnce(t *testing.T) {
	pool := testPool(t)
	exec := &sequencedStreamExecutor{results: map[string][]Result{
		"claude-1": {{Stderr: "rate limit", ExitCode: 1}, {Stdout: "hi", ExitCode: 0}},
		"claude-2": {{Stderr: "rate limit", ExitCode: 1}, {Stdout: "hi", ExitCode: 0}},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()),
		WithCooldown(20*time.Millisecond),
		WithAccountWaitPollInterval(5*time.Millisecond))

	onEvent, got := collectEvents()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.RouteStream(ctx, StreamRequest{Brand: "claude", Prompt: "hi", WaitForAccount: true}, onEvent); err != nil {
		t.Fatalf("RouteStream: %v", err)
	}

	waitingCount := 0
	for _, e := range *got {
		if e.Type == "waiting_account" {
			waitingCount++
			if e.Brand != "claude" {
				t.Fatalf("waiting_account.Brand = %q, want claude", e.Brand)
			}
			if e.RetryAt.IsZero() {
				t.Fatal("waiting_account.RetryAt is zero")
			}
		}
	}
	if waitingCount != 1 {
		t.Fatalf("waiting_account events = %d, want exactly 1: %+v", waitingCount, *got)
	}
}

// sequencedStreamExecutor is sequencedExecutor's RunStream counterpart -
// fakeStreamExecutor's static byAccount map can't express a candidate whose
// rate limit actually lifts between attempts.
type sequencedStreamExecutor struct {
	results map[string][]Result
	calls   []string
	callNum map[string]int
}

func (f *sequencedStreamExecutor) RunStream(_ context.Context, a accounts.Account, _ string, _ []string, _ string, _ string, _ *agents.Agent, _ func(StreamEvent)) (Result, error) {
	return f.next(a.ID)
}

// Run satisfies Executor - New requires it even though RouteStream only
// ever calls RunStream (via the StreamExecutor type assertion). Never
// exercised by this test.
func (f *sequencedStreamExecutor) Run(_ context.Context, a accounts.Account, _ string, _ []string, _ string, _ *agents.Agent) (Result, error) {
	return f.next(a.ID)
}

func (f *sequencedStreamExecutor) next(accountID string) (Result, error) {
	f.calls = append(f.calls, accountID)
	if f.callNum == nil {
		f.callNum = map[string]int{}
	}
	i := f.callNum[accountID]
	f.callNum[accountID]++
	seq := f.results[accountID]
	if len(seq) == 0 {
		return Result{}, nil
	}
	if i >= len(seq) {
		i = len(seq) - 1
	}
	return seq[i], nil
}
