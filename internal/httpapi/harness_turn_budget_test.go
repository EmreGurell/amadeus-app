package httpapi

import (
	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/sessionworker"
	"amadeus/internal/knowledgegraph"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
	"amadeus/internal/turnbudget"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type budgetTimeoutCLI struct{ fakeHarnessCLIExecutor }

func (f *budgetTimeoutCLI) RunStream(ctx context.Context, _ accounts.Account, _ string, _ []string, _ string, _ string, _ *agents.Agent, _ func(router.StreamEvent)) (router.Result, error) {
	ctx, cancel := turnbudget.WithTimeout(ctx, time.Millisecond)
	defer cancel()
	<-ctx.Done()
	return router.Result{}, turnbudget.Error(ctx)
}
func TestQueuedBudgetTimeoutFailsFirstAttempt(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	if err := f.deps.Engine.Accounts.Add(accounts.Account{ID: "cli", Brand: "claude", Command: "claude", Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "worker", Name: "Worker", Brand: "claude", AccountID: "cli", Engine: agents.EngineBridge}); err != nil {
		t.Fatal(err)
	}
	f.deps.Router = router.New(f.deps.Engine.Accounts, &budgetTimeoutCLI{}, receipt.NewWriter(t.TempDir()), router.WithAgents(f.deps.Engine.Agents))
	body := harnessStreamRequest{AgentID: "worker", AccountID: "cli", SessionID: "s", CommandID: "c", TurnID: "t", Prompt: "test", WorkDir: f.workDir}
	payload, _ := json.Marshal(body)
	err := f.deps.executeQueuedTurn(context.Background(), sessionlog.Command{ID: "c", SessionID: "s", Type: "turn.start", Payload: payload}, sessionworker.Attempt{Number: 1, Max: 3})
	if !errors.Is(err, turnbudget.ErrTimeout) || !sessionworker.IsPermanent(err) {
		t.Fatalf("timeout classification: %v", err)
	}
	assertBudgetTerminals(t, f.events, "s", "t", 1)
	events, _ := f.events.EventsForTurns(context.Background(), []sessionlog.TurnRef{{SessionID: "s", TurnID: "t"}})
	for _, e := range events {
		if e.Type == sessionlog.TurnFailed && !strings.Contains(string(e.Payload), "hareketsizlik süresi") {
			t.Fatalf("missing timeout reason: %s", e.Payload)
		}
	}
}
func assertBudgetTerminals(t *testing.T, store *sessionlog.Store, sessionID, turnID string, want int) {
	t.Helper()
	events, err := store.EventsForTurns(context.Background(), []sessionlog.TurnRef{{SessionID: sessionID, TurnID: turnID}})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		if e.Type == sessionlog.TurnFailed || e.Type == sessionlog.TurnInterrupted || e.Type == sessionlog.TurnCompleted {
			n++
		}
	}
	if n != want {
		t.Fatalf("terminal count %d, want %d", n, want)
	}
}
func TestQueuedTerminalSafetyNet(t *testing.T) {
	for _, state := range []string{"nil", "terminal", "waiting", "pending", "not-started"} {
		t.Run(state, func(t *testing.T) {
			f := newHarnessFixture(t, "http://127.0.0.1:1")
			ctx := context.Background()
			if state != "not-started" {
				if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: "s", TurnID: "t", Type: sessionlog.TurnStarted}); err != nil {
					t.Fatal(err)
				}
			}
			if state == "terminal" {
				if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: "s", TurnID: "t", Type: sessionlog.TurnCompleted}); err != nil {
					t.Fatal(err)
				}
			}
			if state == "waiting" {
				if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: "s", TurnID: "t", ItemID: "a", Type: sessionlog.ApprovalAsked}); err != nil {
					t.Fatal(err)
				}
			}
			if state == "pending" {
				if err := f.pending.Save(pending.Session{SessionID: "s", ApprovalID: "a", Request: approval.Request{ID: "a"}}); err != nil {
					t.Fatal(err)
				}
			}
			recorder := newHarnessEventRecorder(f.events, "s", "t", "cli")
			recorder.deferFailure = true
			for i := 0; i < 2; i++ {
				if err := f.deps.ensureQueuedTurnTerminal(harnessStreamRequest{SessionID: "s", TurnID: "t"}, recorder); err != nil {
					t.Fatal(err)
				}
			}
			want := 0
			if state == "nil" || state == "terminal" {
				want = 1
			}
			assertBudgetTerminals(t, f.events, "s", "t", want)
		})
	}
}

func TestQueuedTimeoutClassificationAndFailure(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	ctx, b := turnbudget.New(context.Background())
	defer b.Close()
	ctx, _ = turnbudget.WithTimeout(ctx, time.Millisecond)
	<-ctx.Done()
	recorder := newHarnessEventRecorder(f.events, "s", "t", "cli")
	recorder.deferFailure = true
	if err := queuedTurnError(ctx, nil); err != nil {
		t.Fatalf("late timeout changed successful result: %v", err)
	}
	err := queuedTurnError(ctx, context.Canceled)
	if !sessionworker.IsPermanent(err) || !errors.Is(err, turnbudget.ErrTimeout) {
		t.Fatal(err)
	}
	recorder.deferFailure = false
	if err := recorder.Fail(context.Background(), err); err != nil {
		t.Fatal(err)
	}
	if err := f.deps.ensureQueuedTurnTerminal(harnessStreamRequest{SessionID: "s", TurnID: "t"}, recorder); err != nil {
		t.Fatal(err)
	}
	assertBudgetTerminals(t, f.events, "s", "t", 1)
	wrapped := queuedTurnError(context.Background(), errors.Join(errors.New("transport"), turnbudget.ErrTimeout))
	if !sessionworker.IsPermanent(wrapped) || !errors.Is(wrapped, turnbudget.ErrTimeout) {
		t.Fatal(wrapped)
	}
	temporary := errors.New("network")
	if queuedTurnError(context.Background(), temporary) != temporary {
		t.Fatal("temporary error changed")
	}
}

func TestQueuedFinalEarlyErrorClosesStartedTurn(t *testing.T) {
	for _, final := range []bool{false, true} {
		t.Run(map[bool]string{false: "retry", true: "final"}[final], func(t *testing.T) {
			f := newHarnessFixture(t, "http://127.0.0.1:1")
			if _, err := f.events.Append(context.Background(), sessionlog.Event{SessionID: "s", TurnID: "t", Type: sessionlog.TurnStarted, CommandID: "c"}); err != nil {
				t.Fatal(err)
			}
			payload, _ := json.Marshal(harnessStreamRequest{AgentID: "missing", SessionID: "s", TurnID: "t", CommandID: "c", WorkDir: f.workDir})
			number := 1
			if final {
				number = 2
			}
			err := f.deps.executeQueuedTurn(context.Background(), sessionlog.Command{ID: "c", SessionID: "s", Type: "turn.start", Payload: payload}, sessionworker.Attempt{Number: number, Max: 2})
			if err == nil {
				t.Fatal("expected resolve failure")
			}
			want := 0
			if final {
				want = 1
			}
			assertBudgetTerminals(t, f.events, "s", "t", want)
		})
	}
}

func TestRecorderFailedWriteIsNotTerminal(t *testing.T) {
	for _, kind := range []string{"complete", "interrupt", "fail", "stream-error"} {
		t.Run(kind, func(t *testing.T) {
			store, err := sessionlog.OpenMemory()
			if err != nil {
				t.Fatal(err)
			}
			store.Close()
			recorder := newHarnessEventRecorder(store, "s", "t", "cli")
			switch kind {
			case "complete":
				err = recorder.Complete(context.Background())
			case "interrupt":
				err = recorder.Interrupt(context.Background())
			case "fail":
				err = recorder.Fail(context.Background(), errors.New("failure"))
			case "stream-error":
				err = recorder.Record(context.Background(), router.StreamEvent{Type: "error"})
			}
			if err == nil || recorder.Terminal() {
				t.Fatal("failed append marked terminal")
			}
		})
	}
}

// Keep the budget alive after a successful executor return so post-turn refresh
// reproduces the late timeout without making the executor itself fail.
type budgetSuccessCLI struct {
	fakeHarnessCLIExecutor
	calls int
}

func (f *budgetSuccessCLI) RunStream(ctx context.Context, _ accounts.Account, _ string, _ []string, _ string, _ string, _ *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	f.calls++
	turnbudget.WithTimeout(ctx, time.Second)
	onEvent(router.StreamEvent{Type: "done", CLISessionID: "provider-session"})
	return router.Result{ExitCode: 0}, nil
}

type lateBudgetGraph struct {
	fakeHarnessKnowledgeGraph
	calls   int
	expired bool
}

func (f *lateBudgetGraph) Refresh(ctx context.Context, _ string) (knowledgegraph.Freshness, error) {
	f.calls++
	if f.calls == 2 {
		<-ctx.Done()
		f.expired = errors.Is(turnbudget.Error(ctx), turnbudget.ErrTimeout)
		return knowledgegraph.Freshness{}, ctx.Err()
	}
	return knowledgegraph.Freshness{Mode: "incremental"}, nil
}

func TestQueuedSuccessfulTurnSurvivesLateBudgetTimeout(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	if err := f.deps.Engine.Accounts.Add(accounts.Account{ID: "cli", Brand: "claude", Command: "claude", Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "worker", Name: "Worker", Brand: "claude", AccountID: "cli", Engine: agents.EngineBridge}); err != nil {
		t.Fatal(err)
	}
	executor := &budgetSuccessCLI{}
	graph := &lateBudgetGraph{}
	f.deps.Router = router.New(f.deps.Engine.Accounts, executor, receipt.NewWriter(t.TempDir()), router.WithAgents(f.deps.Engine.Agents))
	f.deps.Engine.KnowledgeGraph = graph
	payload, err := json.Marshal(harnessStreamRequest{AgentID: "worker", AccountID: "cli", SessionID: "s", CommandID: "c", TurnID: "t", Prompt: "test", WorkDir: f.workDir})
	if err != nil {
		t.Fatal(err)
	}
	cmd := sessionlog.Command{ID: "c", SessionID: "s", Type: "turn.start", Payload: payload}
	if err := f.deps.executeQueuedTurn(context.Background(), cmd, sessionworker.Attempt{Number: 1, Max: 3}); err != nil {
		t.Fatalf("successful turn failed: %v", err)
	}
	if !graph.expired {
		t.Fatal("budget did not expire during post-turn refresh")
	}
	projection, err := f.events.ReadProjection(context.Background(), "s")
	if err != nil || projection.Status != "completed" {
		t.Fatalf("projection: %v, error: %v", projection, err)
	}
	events, err := f.events.EventsForTurns(context.Background(), []sessionlog.TurnRef{{SessionID: "s", TurnID: "t"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Type == sessionlog.TurnFailed {
			t.Fatal("successful turn recorded turn.failed")
		}
	}
	assertBudgetTerminals(t, f.events, "s", "t", 1)
	if err := f.deps.executeQueuedTurn(context.Background(), cmd, sessionworker.Attempt{Number: 2, Max: 3}); err != nil {
		t.Fatalf("completed command replay failed: %v", err)
	}
	if executor.calls != 1 {
		t.Fatalf("executor ran %d times, want 1", executor.calls)
	}
}
