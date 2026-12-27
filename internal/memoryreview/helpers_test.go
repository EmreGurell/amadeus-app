package memoryreview

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/memory"
)

// fakeClock is a clock tests move by hand.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	at      time.Time
	f       func()
	stopped bool
	fired   bool
	c       *fakeClock
}

func (t *fakeTimer) Stop() bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	was := !t.stopped && !t.fired
	t.stopped = true
	return was
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, f func()) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{at: c.now.Add(d), f: f, c: c}
	c.timers = append(c.timers, t)
	return t
}

// Advance moves the clock and runs, in order, the timers that came due.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	target := c.now.Add(d)
	c.mu.Unlock()
	for {
		c.mu.Lock()
		var next *fakeTimer
		for _, t := range c.timers {
			if !t.stopped && !t.fired && !t.at.After(target) && (next == nil || t.at.Before(next.at)) {
				next = t
			}
		}
		if next == nil {
			c.now = target
			c.mu.Unlock()
			return
		}
		next.fired = true
		if next.at.After(c.now) {
			c.now = next.at
		}
		c.mu.Unlock()
		next.f()
	}
}

// pending is how many timers are set.
func (c *fakeClock) pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, t := range c.timers {
		if !t.stopped && !t.fired {
			n++
		}
	}
	return n
}

// fakeBackend is a Backend the tests script.
type fakeBackend struct {
	mu          sync.Mutex
	view        memory.View
	resolveErr  error
	msgs        []Message
	msgErr      error
	answer      string
	completeErr error
	// block, when set, is waited on inside Complete (or the context).
	block chan struct{}
	// ignoreCtx makes Complete return its answer even when cancelled.
	ignoreCtx bool

	resolves, messages, completes int
	inFlight, maxInFlight         int
	lastPrompt, lastSystem        string
	lastTurns                     map[string]bool
	suggested                     []string
}

func (b *fakeBackend) Resolve(ctx context.Context, job Job) (Target, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.resolves++
	if b.resolveErr != nil {
		return Target{}, b.resolveErr
	}
	return Target{View: b.view, AccountID: "acc", Brand: "claude", Model: "m"}, nil
}

func (b *fakeBackend) Writable(Job) (memory.View, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.view, !b.view.ReadOnly && !b.view.Isolated
}

func (b *fakeBackend) Messages(ctx context.Context, job Job, turns map[string]bool) ([]Message, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.messages++
	b.lastTurns = turns
	return append([]Message(nil), b.msgs...), b.msgErr
}

func (b *fakeBackend) Complete(ctx context.Context, t Target, system, prompt string) (string, error) {
	b.mu.Lock()
	b.completes++
	b.inFlight++
	b.maxInFlight = max(b.maxInFlight, b.inFlight)
	b.lastPrompt, b.lastSystem = prompt, system
	block, ignore := b.block, b.ignoreCtx
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.inFlight--
		b.mu.Unlock()
	}()
	if block != nil {
		if ignore {
			<-block
		} else {
			select {
			case <-block:
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.answer, b.completeErr
}

func (b *fakeBackend) Suggest(_ Job, task Task) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.suggested = append(b.suggested, task.Title)
}

func (b *fakeBackend) counts() (resolves, messages, completes int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.resolves, b.messages, b.completes
}

// rig is a service over a real memory store in a temp directory.
type rig struct {
	t     *testing.T
	dir   string
	clock *fakeClock
	be    *fakeBackend
	mem   *memory.Store
	svc   *Service
}

const evidenceText = "her zaman Türkçe yanıt istiyorum"

func defaultMessages() []Message {
	return []Message{
		{Role: RoleUser, Text: "Merhaba. Ben her zaman Türkçe yanıt istiyorum, lütfen unutma."},
		{Role: RoleAssistant, Text: "Tamam, Türkçe yazacağım."},
	}
}

func newRig(t *testing.T) *rig {
	t.Helper()
	base := t.TempDir()
	mem, err := memory.Open(base + "/memory")
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, dir: base + "/memory-review", clock: newFakeClock(), mem: mem,
		be: &fakeBackend{view: memory.View{AgentID: "a1", ProjectID: 7}, msgs: defaultMessages(), answer: `{"edits":[]}`}}
	r.svc = r.newService()
	r.svc.Start()
	t.Cleanup(func() { r.svc.Close() })
	return r
}

func (r *rig) newService() *Service {
	return New(Config{Dir: r.dir, Backend: r.be, Memory: r.mem, Clock: r.clock, Logf: func(string, ...any) {}})
}

// restart closes the service and opens a new one on the same directory.
func (r *rig) restart() {
	r.t.Helper()
	r.svc.Flush()
	r.svc.Close()
	r.svc = r.newService()
	r.svc.Start()
	r.t.Cleanup(func() { r.svc.Close() })
}

func (r *rig) job(chat string) Job {
	return Job{ChatID: chat, Kind: KindBridge, ConversationID: "conv-" + chat, AgentID: "a1", ProjectID: 7, AccountID: "acc", Brand: "claude"}
}

// person runs n person turns in chat, each started and finished.
func (r *rig) person(chat string, n int) {
	r.t.Helper()
	for i := 0; i < n; i++ {
		r.svc.TurnStarted(chat)
		r.svc.TurnFinished(chat, &Counted{Job: r.job(chat), TurnID: fmt.Sprintf("%s-t%d-%d", chat, i, time.Now().UnixNano())})
	}
}

// settle waits until no review is in flight.
func (r *rig) settle() {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		r.svc.mu.Lock()
		busy := r.svc.busy
		r.svc.mu.Unlock()
		if !busy {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatal("review did not finish")
		}
		time.Sleep(time.Millisecond)
	}
}

// waitFor polls cond.
func (r *rig) waitFor(what string, cond func() bool) {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			r.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func (r *rig) chatState(chat string) chatState {
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	if cs := r.svc.state.Chats[chat]; cs != nil {
		return *cs
	}
	return chatState{}
}

func (r *rig) last() *Last {
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	if r.svc.state.Last == nil {
		return nil
	}
	l := *r.svc.state.Last
	return &l
}

func (r *rig) read(sc memory.Scope, f memory.File) string {
	r.t.Helper()
	s, err := r.mem.ReadScope(sc, f)
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

func answerJSON(edits ...rawEdit) string {
	b, _ := json.Marshal(struct {
		Edits []rawEdit `json:"edits"`
	}{Edits: append([]rawEdit{}, edits...)})
	return string(b)
}

func addEdit(scope, file, text string) rawEdit {
	return rawEdit{Scope: scope, File: file, Action: "add", Text: text, Evidence: evidenceText}
}
