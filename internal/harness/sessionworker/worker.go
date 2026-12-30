// Package sessionworker runs durable harness commands independently from the
// client connection that enqueued them.
package sessionworker

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"amadeus/internal/harness/sessionlog"
)

type permanentError struct{ error }

func (e permanentError) Unwrap() error { return e.error }
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err}
}
func IsPermanent(err error) bool { var target permanentError; return errors.As(err, &target) }

type Attempt struct {
	Number int
	Max    int
	// Claim is the inbox claim this attempt runs under. An executor that
	// writes to the store on the turn's behalf while it runs (absorbing
	// queued steers, H2.8a) passes it along so the store can refuse an
	// attempt whose lease has been lost.
	Claim sessionlog.Claim
}

func (a Attempt) Final() bool { return a.Number >= a.Max }

type Executor func(context.Context, sessionlog.Command, Attempt) error

type Config struct {
	Store    *sessionlog.Store
	OwnerID  string
	Execute  Executor
	OnFinish func(sessionlog.Command)
	// OnLeaseLost is called for a command this worker closed as failed because
	// its lease was lost under it (the command will not run again).
	OnLeaseLost func(sessionlog.Command)
	// KeepForResume says a command whose lease was lost may be run again
	// instead of being closed: one whose second run is known to pick up where
	// the first stopped (a turn waiting on a saved approval).
	KeepForResume func(sessionlog.Command) bool
	LeaseTTL      time.Duration
	PollInterval  time.Duration
	RetryDelay    time.Duration
	MaxAttempts   int
	Concurrency   int
}

// lanePool is what Yield needs to add a lane to a running Run.
type lanePool struct {
	w     *Worker
	ctx   context.Context
	wg    *sync.WaitGroup
	next  atomic.Int64
	extra atomic.Int64
}

type yieldKey struct{}

// maxYieldLanes bounds the extra lanes Yield may have running at once. Waiting
// turns are already bounded by the session count; this is the hard stop for a
// runaway tree of waits. A variable for tests.
var maxYieldLanes int64 = 64

// Yield gives the calling turn's lane back for as long as the turn only waits
// (WaitAgent waiting for sub-agents whose turns need a lane themselves). It
// starts one extra lane that is itself a pool member, so the turn it runs may
// yield in turn; the returned resume stops that lane once its current command
// is done, so the pool is briefly larger after a wait, never smaller.
//
// A context that does not come from a Worker's run yields nothing and returns a
// no-op resume. When maxYieldLanes extra lanes are already running it returns
// nil: the caller must not wait, because no lane could be freed for it.
func Yield(ctx context.Context) (resume func()) {
	pool, ok := ctx.Value(yieldKey{}).(*lanePool)
	if !ok || pool.ctx.Err() != nil {
		return func() {}
	}
	if pool.extra.Add(1) > maxYieldLanes {
		pool.extra.Add(-1)
		return nil
	}
	stop := make(chan struct{})
	lane := *pool.w
	lane.pool = pool
	lane.ownerID = fmt.Sprintf("%s/x%d", pool.w.ownerID, pool.next.Add(1))
	// The parent lane is still counted in wg, so Add never races Run's Wait.
	pool.wg.Add(1)
	go func() {
		defer pool.wg.Done()
		defer pool.extra.Add(-1)
		_ = lane.run(pool.ctx, stop)
	}()
	var once sync.Once
	return func() { once.Do(func() { close(stop) }) }
}

type Worker struct {
	pool    *lanePool
	store   *sessionlog.Store
	ownerID string
	// baseOwner is the worker's own id, which every lane's ownerID starts with.
	baseOwner     string
	execute       Executor
	onFinish      func(sessionlog.Command)
	onLeaseLost   func(sessionlog.Command)
	keepForResume func(sessionlog.Command) bool
	leaseTTL      time.Duration
	pollInterval  time.Duration
	retryDelay    time.Duration
	maxAttempts   int
	concurrency   int
}

func New(config Config) (*Worker, error) {
	if config.Store == nil || config.Execute == nil || config.OwnerID == "" {
		return nil, errors.New("sessionworker: store, owner_id and executor are required")
	}
	if config.LeaseTTL <= 0 || config.PollInterval <= 0 || config.RetryDelay < 0 || config.MaxAttempts <= 0 {
		return nil, errors.New("sessionworker: invalid timing or retry configuration")
	}
	if config.Concurrency <= 0 {
		config.Concurrency = 4
	}
	return &Worker{
		store: config.Store, ownerID: config.OwnerID, baseOwner: config.OwnerID, execute: config.Execute,
		onFinish: config.OnFinish, onLeaseLost: config.OnLeaseLost, keepForResume: config.KeepForResume,
		leaseTTL: config.LeaseTTL, pollInterval: config.PollInterval,
		retryDelay: config.RetryDelay, maxAttempts: config.MaxAttempts, concurrency: config.Concurrency,
	}, nil
}

// Each lane has its own lease owner; ClaimNext serializes commands within a session.
func (w *Worker) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan error, w.concurrency)
	var wg sync.WaitGroup
	pool := &lanePool{w: w, ctx: ctx, wg: &wg}
	for i := 0; i < w.concurrency; i++ {
		lane := *w
		lane.pool = pool
		lane.ownerID = fmt.Sprintf("%s/%d", w.ownerID, i)
		wg.Add(1)
		go func() { defer wg.Done(); results <- lane.run(ctx, nil) }()
	}
	err := <-results
	cancel()
	wg.Wait()
	for i := 1; i < w.concurrency; i++ {
		if next := <-results; err == nil {
			err = next
		}
	}
	return err
}

// run claims commands until ctx ends or stop closes (stop is nil for a base lane).
func (w *Worker) run(ctx context.Context, stop <-chan struct{}) error {
	for {
		select {
		case <-stop:
			return nil
		default:
		}
		err := w.RunOnce(ctx)
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		// A lost lease (it ran out while the machine slept, or another owner took
		// the session) ends that one command, whose run was cancelled by the
		// heartbeat and which RunOnce closed as failed (leaseLost). The lane goes
		// on: returning here left the gateway with no worker until its next start.
		if errors.Is(err, sessionlog.ErrLeaseLost) {
			log.Printf("sessionworker: a command's lease was lost; the lane continues")
		} else if !errors.Is(err, sessionlog.ErrInboxEmpty) {
			return err
		}
		timer := time.NewTimer(w.pollInterval)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return nil
		case <-stop:
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

func (w *Worker) RunOnce(ctx context.Context) error {
	claim, err := w.store.ClaimNext(ctx, w.ownerID, time.Now(), w.leaseTTL)
	if err != nil {
		return err
	}
	if w.ownLane(claim.PreviousOwner) && !w.resumable(claim.Item.Command) {
		// A half-run command of this same worker (any of its lanes), back after
		// its lease ran out while the machine slept: it is closed, not run a
		// second time. Another owner's leftover (a gateway that died) is the
		// restart path and runs as before. OnLeaseLost is left to the lane that
		// ran it, once its executor has returned (leaseLost): its heartbeat
		// fails on the changed generation.
		if err := w.store.Finish(ctx, claim, errLeaseLostWhileRunning); err != nil {
			return w.leaseLost(claim, fmt.Errorf("sessionworker: finish: %w", err))
		}
		log.Printf("sessionworker: a command whose lease was lost was closed without running again")
		return nil
	}
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	if w.pool != nil {
		runCtx = context.WithValue(runCtx, yieldKey{}, w.pool)
	}
	heartbeatDone := make(chan error, 1)
	stopHeartbeat := make(chan struct{})
	go w.heartbeat(runCtx, claim, stopHeartbeat, heartbeatDone, cancelRun)

	runErr := w.execute(runCtx, claim.Item.Command, Attempt{
		Number: claim.Item.Attempts,
		Max:    w.maxAttempts,
		Claim:  claim,
	})
	close(stopHeartbeat)
	heartbeatErr := <-heartbeatDone
	if heartbeatErr != nil {
		return w.leaseLost(claim, heartbeatErr)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if runErr != nil && !IsPermanent(runErr) && claim.Item.Attempts < w.maxAttempts {
		return w.leaseLost(claim, w.store.Retry(ctx, claim, time.Now().Add(w.retryDelay), runErr))
	}
	if err := w.store.Finish(ctx, claim, runErr); err != nil {
		return w.leaseLost(claim, fmt.Errorf("sessionworker: finish: %w", err))
	}
	if w.onFinish != nil {
		w.onFinish(claim.Item.Command)
	}
	return nil
}

var errLeaseLostWhileRunning = errors.New("lease lost while the command ran")

// ownLane says owner is this worker, in any of its lanes.
func (w *Worker) ownLane(owner string) bool {
	return owner != "" && (owner == w.baseOwner || strings.HasPrefix(owner, w.baseOwner+"/"))
}

// resumable says the command may run again after a lost lease (KeepForResume).
func (w *Worker) resumable(cmd sessionlog.Command) bool {
	return w.keepForResume != nil && w.keepForResume(cmd)
}

// leaseLost passes err through; when it is a lost lease it first closes the
// command as failed, so the store does not hand a half-run turn out again, and
// tells OnLeaseLost. It runs after the executor has returned, so whatever the
// executor wrote on its way out is already there. A resumable command is left
// to be claimed and run again.
func (w *Worker) leaseLost(claim sessionlog.Claim, err error) error {
	if !errors.Is(err, sessionlog.ErrLeaseLost) || w.resumable(claim.Item.Command) {
		return err
	}
	closed, holder, abandonErr := w.store.Abandon(context.Background(), claim, errLeaseLostWhileRunning.Error())
	if abandonErr != nil {
		log.Printf("sessionworker: a command with a lost lease could not be closed: %v", abandonErr)
	}
	// Not closed means another owner holds the command now and its turn is
	// theirs to end. Another lane of this worker is no such owner: it has only
	// picked the command up to close it (RunOnce) and leaves the report to us.
	if (closed || w.ownLane(holder)) && w.onLeaseLost != nil {
		w.onLeaseLost(claim.Item.Command)
	}
	return err
}

func (w *Worker) heartbeat(ctx context.Context, claim sessionlog.Claim, stop <-chan struct{}, done chan<- error, cancel context.CancelFunc) {
	interval := w.leaseTTL / 3
	if interval <= 0 {
		interval = time.Nanosecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			done <- nil
			return
		case <-ctx.Done():
			done <- nil
			return
		case now := <-ticker.C:
			var err error
			claim, err = w.store.Renew(context.Background(), claim, now, w.leaseTTL)
			if err != nil {
				cancel()
				done <- fmt.Errorf("sessionworker: renew: %w", err)
				return
			}
		}
	}
}
