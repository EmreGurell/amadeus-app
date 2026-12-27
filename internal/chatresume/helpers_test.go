package chatresume

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeClock is wall time the test sets. Timers fire when the time passes
// their deadline (Set / Advance); nothing waits on real time.
type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	timers  []*fakeTimer
	created chan time.Duration // every NewTimer, when not nil
}

type fakeTimer struct {
	c       chan time.Time
	at      time.Time
	stopped bool
}

func newFakeClock(now time.Time) *fakeClock { return &fakeClock{now: now.UTC()} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) NewTimer(d time.Duration) Timer {
	c.mu.Lock()
	t := &fakeTimer{c: make(chan time.Time, 1), at: c.now.Add(d)}
	if d <= 0 {
		t.c <- c.now
		t.stopped = true
	} else {
		c.timers = append(c.timers, t)
	}
	created := c.created
	c.mu.Unlock()
	if created != nil {
		created <- d
	}
	return fakeTimerHandle{c: c, t: t}
}

func (c *fakeClock) Set(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now.UTC()
	kept := c.timers[:0]
	for _, t := range c.timers {
		if t.stopped {
			continue
		}
		if !t.at.After(c.now) {
			t.c <- c.now
			t.stopped = true
			continue
		}
		kept = append(kept, t)
	}
	c.timers = kept
}

func (c *fakeClock) Advance(d time.Duration) { c.Set(c.Now().Add(d)) }

type fakeTimerHandle struct {
	c *fakeClock
	t *fakeTimer
}

func (h fakeTimerHandle) C() <-chan time.Time { return h.t.c }
func (h fakeTimerHandle) Stop() bool {
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	was := !h.t.stopped
	h.t.stopped = true
	return was
}

// logs collects a scheduler's log lines.
type logs struct {
	mu    sync.Mutex
	lines []string
}

func (l *logs) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logs) joined() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// fires records the fire callback's calls and answers them.
type fires struct {
	mu     sync.Mutex
	calls  []Intent
	times  []time.Time
	clock  *fakeClock
	answer func(Intent) Outcome
}

func (f *fires) fire(_ context.Context, in Intent) Outcome {
	f.mu.Lock()
	f.calls = append(f.calls, in)
	if f.clock != nil {
		f.times = append(f.times, f.clock.Now())
	}
	answer := f.answer
	f.mu.Unlock()
	if answer != nil {
		return answer(in)
	}
	return Fired("turn-fired-" + in.ChatID)
}

func (f *fires) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

var t0 = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func openTest(t *testing.T, dir string, clock *fakeClock, fire FireFunc) (*Scheduler, *logs) {
	t.Helper()
	l := &logs{}
	s, err := Open(dir, Options{Fire: fire, Clock: clock, Logf: l.logf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, l
}

func plan(chat, limit string, retryAt time.Time) Plan {
	return Plan{ChatID: chat, LimitTurnID: limit, RetryAt: retryAt, RetrySource: SourceProvider, Account: "acc-1", Brand: "claude"}
}

func mustArm(t *testing.T, s *Scheduler, p Plan) Intent {
	t.Helper()
	in, err := s.Arm(p)
	if err != nil {
		t.Fatalf("arm %s: %v", p.ChatID, err)
	}
	return in
}

func mustGet(t *testing.T, s *Scheduler, chat string) Intent {
	t.Helper()
	in, ok, err := s.Get(chat)
	if err != nil || !ok {
		t.Fatalf("get %s: ok=%v err=%v", chat, ok, err)
	}
	return in
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
