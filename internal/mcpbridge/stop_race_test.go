package mcpbridge

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"amadeus/internal/agents"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func setHook(t *testing.T, hook *func(), fn func()) {
	t.Helper()
	*hook = fn
	t.Cleanup(func() { *hook = nil })
}

func (f *fakeSession) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func toolSession(name string) *fakeSession {
	return &fakeSession{tools: []*mcp.Tool{{Name: name, InputSchema: map[string]any{"type": "object"}}}}
}

// A binding whose connect succeeds at the very moment the turn stops: the
// result is in hand when the stop lands. Prepare fails with the stop and the
// just-opened session is closed, not handed back.
func TestPrepareClosesSessionThatConnectedAsTheTurnStopped(t *testing.T) {
	table := skillTable(t, mcpSkill("only", simplePolicy()))
	agent := agents.Agent{ID: "a", SkillIDs: []string{"only"}}
	opened := toolSession("read_thing")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	setHook(t, &testHookConnectResult, cancel)

	m, err := prepare(ctx, PrepareRequest{Agent: agent, Skills: table},
		dialerFor(t, map[string]*fakeSession{"only": opened}))
	if err == nil {
		m.Close()
		t.Fatal("prepare succeeded after the turn stopped")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the turn's stop (context.Canceled)", err)
	}
	if m != nil {
		t.Fatal("prepare returned a Mediation with its error")
	}
	if !opened.isClosed() {
		t.Fatal("session opened as the turn stopped was left open")
	}
}

// The same with two bindings: the first one's session, already kept, is
// closed too.
func TestPrepareClosesEarlierSessionsWhenTheLastConnectMeetsTheStop(t *testing.T) {
	table := skillTable(t, mcpSkill("first", simplePolicy()), mcpSkill("second", simplePolicy()))
	agent := agents.Agent{ID: "a", SkillIDs: []string{"first", "second"}}
	first, second := toolSession("read_thing"), toolSession("other_thing")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var results atomic.Int32 // the two connects run together
	setHook(t, &testHookConnectResult, func() {
		if results.Add(1) == 2 {
			cancel()
		}
	})

	_, err := prepare(ctx, PrepareRequest{Agent: agent, Skills: table},
		dialerFor(t, map[string]*fakeSession{"first": first, "second": second}))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if !first.isClosed() || !second.isClosed() {
		t.Fatalf("first closed=%v second closed=%v, want both closed", first.isClosed(), second.isClosed())
	}
}

// The turn stops after every binding connected, before Prepare returns: no
// Mediation, every session closed.
func TestPrepareChecksTheStopBeforeReturning(t *testing.T) {
	table := skillTable(t, mcpSkill("first", simplePolicy()), mcpSkill("second", simplePolicy()))
	agent := agents.Agent{ID: "a", SkillIDs: []string{"first", "second"}}
	first, second := toolSession("read_thing"), toolSession("other_thing")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	setHook(t, &testHookPrepared, cancel)

	m, err := prepare(ctx, PrepareRequest{Agent: agent, Skills: table},
		dialerFor(t, map[string]*fakeSession{"first": first, "second": second}))
	if !errors.Is(err, context.Canceled) || m != nil {
		t.Fatalf("prepare = (%v, %v), want (nil, context.Canceled)", m, err)
	}
	if !first.isClosed() || !second.isClosed() {
		t.Fatalf("first closed=%v second closed=%v, want both closed", first.isClosed(), second.isClosed())
	}
}

// The connect limit running out just as the result arrives: a limit error
// (context.DeadlineExceeded), the session closed.
func TestConnectBindingClosesSessionWhenItsLimitRanOutWithTheResult(t *testing.T) {
	opened := toolSession("read_thing")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	setHook(t, &testHookConnectResult, func() { cancel(errOwnLimit) })

	sess, _, err := connectBinding(ctx, func(context.Context, string, map[string]any) (session, error) {
		return opened, nil
	}, "only", nil)
	if sess != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("connectBinding = (%v, %v), want (nil, context.DeadlineExceeded)", sess, err)
	}
	if !opened.isClosed() {
		t.Fatal("session left open")
	}
}
