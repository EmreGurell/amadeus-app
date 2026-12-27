package tools

import (
	"context"
	"strings"
	"sync"
	"time"

	"amadeus/internal/agents"
)

// ExploreIDPrefix starts the identity of every search worker: explore-<random>.
// The identity is made up per search and never written to the agent table;
// where a real agent has the same id, the real agent wins (ExploreIDFree).
const ExploreIDPrefix = "explore-"

// ExploreMaxParallel is how many searches one chat may have running.
const ExploreMaxParallel = 3

// IsExploreWorker is the one definition of a search worker: the id has the
// worker's shape AND the agent table has no record under it. A real agent that
// happens to be called explore-foo is an ordinary agent everywhere. A nil table
// knows no real agent.
func IsExploreWorker(table *agents.Table, id string) bool {
	if !strings.HasPrefix(id, ExploreIDPrefix) {
		return false
	}
	if table != nil {
		if _, real := table.Resolve(id); real {
			return false
		}
	}
	return true
}

// The classes of a worker turn's failure that are the account's or its
// connection's fault, the way the code already types them: harness.FailoverClass
// (a typed ProviderError), the router's structured usage limit and the Claude
// CLI's authentication_failed. The strings are harness.Failover*'s; tools cannot
// import harness, so the gateway converts.
const (
	ExploreFailRateLimited     = "rate_limited"
	ExploreFailQuotaExhausted  = "quota_exhausted"
	ExploreFailPaymentRequired = "payment_required"
	ExploreFailAuth            = "auth"
	// ExploreFailAccountGone: the chosen account was inactive or missing when
	// the worker's turn started.
	ExploreFailAccountGone = "account_unavailable"
)

// ExploreFailure is the class of a worker turn's failure and the server's own
// wait hint (0: none).
type ExploreFailure struct {
	Class      string
	RetryAfter time.Duration
}

// ExploreGate is what the gateway keeps for the searches in flight, across the
// per-turn registries: how many each chat has running, which worker sessions
// belong to a search that is alive in this process, and whether a worker ran out
// of steps. A worker turn that finds its session not live (the gateway
// restarted while it ran) is closed, never run again.
type ExploreGate struct {
	mu      sync.Mutex
	perChat map[string]int
	live    map[string]*exploreLive
	// cutWait bounds how long Forget waits for calls in flight.
	cutWait time.Duration
	// bg tracks the cleanups that run after a successful search (Go); quit ends
	// their waits when the gateway shuts down (Shutdown); closed refuses new ones.
	bg     sync.WaitGroup
	quit   chan struct{}
	closed bool
}

type exploreLive struct {
	steps     int
	exhausted bool
	// done is set once the worker handed its result in: its turn is left to end
	// by itself, and it can make no further tool call.
	done bool
	// failure is how the gateway classified the worker's turn failure, set
	// where the turn's error is born and read by the Explore call.
	failure *ExploreFailure
	// ctx is the one every tool call of the worker runs under; the cut-off
	// cancels it. inflight counts the calls that were let through and have not
	// returned; drained, when set, is closed as the last one returns.
	ctx      context.Context
	cancel   context.CancelFunc
	inflight int
	drained  chan struct{}
}

// exploreCutWait is how long the cut-off waits for calls already in flight to
// come back after their context was cancelled.
const exploreCutWait = 2 * time.Second

// NewExploreGate returns an empty gate.
func NewExploreGate() *ExploreGate {
	return &ExploreGate{perChat: map[string]int{}, live: map[string]*exploreLive{}, cutWait: exploreCutWait, quit: make(chan struct{})}
}

// Finish says the worker owning workerSessionID handed its result in. The search
// stays live (its turn is still ending and the gateway still answers for it), but
// every tool call it makes from now on is refused, ReturnResult included. It
// reports whether the search was live.
func (g *ExploreGate) Finish(workerSessionID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	s, ok := g.live[workerSessionID]
	if ok {
		s.done = true
	}
	return ok
}

// Done reports whether the worker has handed its result in (Finish).
func (g *ExploreGate) Done(workerSessionID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	s, ok := g.live[workerSessionID]
	return ok && s.done
}

// Go runs a cleanup in the background, tracked by the gate: Wait waits for it and
// Shutdown ends its waits. fn gets the channel Shutdown closes. It reports false,
// running nothing, once the gate is shut down: the caller then cleans up on the
// spot, so nothing is started that nobody waits for.
func (g *ExploreGate) Go(fn func(quit <-chan struct{})) bool {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return false
	}
	g.bg.Add(1)
	g.mu.Unlock()
	go func() {
		defer g.bg.Done()
		fn(g.quit)
	}()
	return true
}

// Wait returns when every background cleanup has finished.
func (g *ExploreGate) Wait() { g.bg.Wait() }

// Shutdown ends the waits of the background cleanups (each stops its worker at
// once) and waits up to wait for them to finish. No new cleanup is started
// after it.
func (g *ExploreGate) Shutdown(wait time.Duration) {
	g.mu.Lock()
	if !g.closed {
		g.closed = true
		close(g.quit)
	}
	g.mu.Unlock()
	done := make(chan struct{})
	go func() { g.bg.Wait(); close(done) }()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

// Acquire takes one of the chat's ExploreMaxParallel places; ok is false when
// all are taken. release gives the place back.
func (g *ExploreGate) Acquire(chatSessionID string) (release func(), ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.perChat[chatSessionID] >= ExploreMaxParallel {
		return nil, false
	}
	g.perChat[chatSessionID]++
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			if g.perChat[chatSessionID]--; g.perChat[chatSessionID] <= 0 {
				delete(g.perChat, chatSessionID)
			}
		})
	}, true
}

// exploreWaitKey marks a call that waits for a place rather than being told the
// chat is busy: the one a Workflow script makes.
type exploreWaitKey struct{}

// exploreWaitPoll is how often a waiting call looks for a free place.
const exploreWaitPoll = 50 * time.Millisecond

// acquireWait is Acquire that waits for a place until ctx ends.
func (g *ExploreGate) acquireWait(ctx context.Context, chatSessionID string) (release func(), ok bool) {
	tick := time.NewTicker(exploreWaitPoll)
	defer tick.Stop()
	for ctx.Err() == nil {
		if release, ok = g.Acquire(chatSessionID); ok {
			return release, true
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	return nil, false
}

// Running is how many searches the chat has in flight.
func (g *ExploreGate) Running(chatSessionID string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.perChat[chatSessionID]
}

// MarkLive says the search owning workerSessionID is alive in this process.
func (g *ExploreGate) MarkLive(workerSessionID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	g.live[workerSessionID] = &exploreLive{ctx: ctx, cancel: cancel}
}

// Forget ends the search's life in this process: the live mark goes (a call
// that has not started is refused from now on), the context every call runs
// under is cancelled, and the calls already in flight are given a short, bounded
// time to come back. Their results are discarded either way (exploreLease.end).
// The wait is outside the gate's lock, so a call that reads the gate while it
// winds down cannot block the cut-off.
func (g *ExploreGate) Forget(workerSessionID string) {
	g.mu.Lock()
	s, ok := g.live[workerSessionID]
	delete(g.live, workerSessionID)
	var drained chan struct{}
	if ok {
		s.cancel()
		if s.inflight > 0 {
			s.drained = make(chan struct{})
			drained = s.drained
		}
	}
	wait := g.cutWait
	g.mu.Unlock()
	if drained == nil {
		return
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-drained:
	case <-timer.C:
	}
}

// exploreLease is one tool call of a live search, let through. Its context is
// cancelled when the search is cut off, and its result is dropped then.
type exploreLease struct {
	g      *ExploreGate
	s      *exploreLive
	cancel context.CancelFunc
	stop   func() bool
}

// lease lets one call of the worker run: it fails when the search is not live
// (the check and the count are one step under the gate's lock, so a cut-off
// cannot slip between them) and hands back the context the call runs on.
func (g *ExploreGate) lease(workerSessionID string, parent context.Context) (*exploreLease, context.Context, bool) {
	if g == nil {
		return nil, nil, false
	}
	g.mu.Lock()
	s, ok := g.live[workerSessionID]
	if !ok || s.done {
		g.mu.Unlock()
		return nil, nil, false
	}
	s.inflight++
	g.mu.Unlock()
	ctx, cancel := context.WithCancel(parent)
	return &exploreLease{g: g, s: s, cancel: cancel, stop: context.AfterFunc(s.ctx, cancel)}, ctx, true
}

// end gives the lease back and returns the result to hand on: an error when the
// search was cut off meanwhile, whatever the tool made of its cancelled context.
func (l *exploreLease) end(res Result) Result {
	cut := l.s.ctx.Err() != nil
	l.stop()
	l.cancel()
	l.g.mu.Lock()
	l.s.inflight--
	if l.s.inflight == 0 && l.s.drained != nil {
		close(l.s.drained)
		l.s.drained = nil
	}
	l.g.mu.Unlock()
	if cut {
		return Fail(ClassDenied, "arama bitti: araç çağrısı iptal edildi, sonucu atıldı.")
	}
	return res
}

// Live reports whether workerSessionID belongs to a search alive in this process.
func (g *ExploreGate) Live(workerSessionID string) bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	_, ok := g.live[workerSessionID]
	return ok
}

// NoteFailure records the class of the failure of the search owning
// workerSessionID. Only a search alive in this process is recorded; the first
// class stays.
func (g *ExploreGate) NoteFailure(workerSessionID string, f ExploreFailure) {
	if g == nil || f.Class == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if s, ok := g.live[workerSessionID]; ok && s.failure == nil {
		s.failure = &f
	}
}

// Failure is the recorded class of the worker's failure, if any.
func (g *ExploreGate) Failure(workerSessionID string) (ExploreFailure, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if s, ok := g.live[workerSessionID]; ok && s.failure != nil {
		return *s.failure, true
	}
	return ExploreFailure{}, false
}

// step counts one tool call of the worker and says whether it may run: never
// once the search is over (the worker could not be stopped, or the gateway
// restarted), and not past the limit, which it records.
func (g *ExploreGate) step(workerSessionID string, limit int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	s, ok := g.live[workerSessionID]
	if !ok {
		return false
	}
	s.steps++
	if limit > 0 && s.steps > limit {
		s.exhausted = true
		return false
	}
	return true
}

// StepsExhausted reports whether the worker was refused a call for want of steps.
func (g *ExploreGate) StepsExhausted(workerSessionID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	s, ok := g.live[workerSessionID]
	return ok && s.exhausted
}
