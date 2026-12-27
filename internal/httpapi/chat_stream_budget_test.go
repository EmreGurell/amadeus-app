package httpapi

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
	"amadeus/internal/turnbudget"
)

type chatBudgetExecutor struct {
	fakeExecutor
	run func(context.Context, func(router.StreamEvent)) (router.Result, error)
}

func (e *chatBudgetExecutor) RunStream(ctx context.Context, _ accounts.Account, _ string, _ []string, _ string, _ string, _ *agents.Agent, emit func(router.StreamEvent)) (router.Result, error) {
	return e.run(ctx, emit)
}

func TestChatStreamBudgetApprovalAndTimeout(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("approval bridge requires local TCP: %v", err)
	}
	listener.Close()
	for _, started := range []bool{false, true} {
		t.Run(map[bool]string{false: "before-first-event", true: "after-first-event"}[started], func(t *testing.T) {
			f := newHarnessFixture(t, "http://127.0.0.1:1")
			t.Cleanup(func() { f.events.Close() })
			sessions, err := NewChatStreamSessions(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			const activeLimit = 80 * time.Millisecond
			exec := &chatBudgetExecutor{}
			exec.run = func(ctx context.Context, emit func(router.StreamEvent)) (router.Result, error) {
				ctx, cancel := turnbudget.WithTimeout(ctx, activeLimit)
				defer cancel()
				if started {
					emit(router.StreamEvent{Type: "text", Message: "working"})
				}
				sessions.mu.Lock()
				var rec *chatSession
				for _, candidate := range sessions.records {
					if candidate.active {
						rec = candidate
						break
					}
				}
				sessions.mu.Unlock()
				if rec == nil {
					t.Fatal("missing chat session")
				}
				if rec.ID == "heartbeat" {
					t.Fatal("budget must use bridge identity")
				}
				// Ask synchronously publishes after parking the budget. The notifier can
				// wait past the active limit without a scheduler race before Pause.
				detach := f.deps.Broker.Attach(rec.ID, func(req approval.Request) {
					select {
					case <-ctx.Done():
						t.Error("approval wait consumed active budget")
					case <-time.After(2 * activeLimit):
					}
					if err := f.deps.Broker.Decide(req.ID, approval.DecisionDeny); err != nil {
						t.Error(err)
					}
				})
				defer detach()
				if _, err := f.deps.Broker.Ask(ctx, approval.Request{ID: "budget-approval", SessionID: rec.ID}); err != nil {
					t.Error(err)
				}
				if ctx.Err() != nil {
					t.Error("budget expired before decision")
				}
				// Later executor attempts must keep the configured duration.
				ctx, _ = turnbudget.WithTimeout(ctx, 10*time.Minute)
				select {
				case <-ctx.Done():
				case <-time.After(5 * activeLimit):
					t.Fatal("budget was reset")
				}
				if !errors.Is(turnbudget.Error(ctx), turnbudget.ErrTimeout) {
					t.Error("timeout cause lost")
				}
				return router.Result{}, context.Canceled
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(`{"brand":"claude","session_id":"heartbeat","prompt":"test"}`))
			handleChatStream(rec, req, testRouter(t, exec), chatStreamDeps{harness: f.deps, sessions: sessions})
			if !strings.Contains(rec.Body.String(), "tur zaman aşımına uğradı: hareketsizlik süresi") {
				t.Fatalf("missing Turkish timeout reason: %s", rec.Body.String())
			}
			if started && !strings.Contains(rec.Body.String(), `"type":"error"`) {
				t.Fatal("missing stream error event")
			}
			if !started && rec.Code != http.StatusInternalServerError {
				t.Fatalf("status=%d", rec.Code)
			}
		})
	}
}

func TestChatStreamBudgetStatelessTimeout(t *testing.T) {
	for _, started := range []bool{false, true} {
		t.Run(map[bool]string{false: "before-first-event", true: "after-first-event"}[started], func(t *testing.T) {
			exec := &chatBudgetExecutor{run: func(ctx context.Context, emit func(router.StreamEvent)) (router.Result, error) {
				ctx, cancel := turnbudget.WithTimeout(ctx, time.Millisecond)
				defer cancel()
				if started {
					emit(router.StreamEvent{Type: "text", Message: "working"})
				}
				<-ctx.Done()
				if !errors.Is(turnbudget.Error(ctx), turnbudget.ErrTimeout) {
					t.Error("chat budget missing")
				}
				return router.Result{}, context.Canceled
			}}
			pool := accounts.New()
			if err := pool.Add(accounts.Account{ID: "stateless", Brand: "gemini", Command: "gemini", Active: true}); err != nil {
				t.Fatal(err)
			}
			r := router.New(pool, exec, receipt.NewWriter(t.TempDir()))
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(`{"brand":"gemini","prompt":"test"}`))
			handleChatStream(rec, req, r, chatStreamDeps{})
			if !strings.Contains(rec.Body.String(), "tur zaman aşımına uğradı: hareketsizlik süresi") {
				t.Fatalf("missing timeout reason: %s", rec.Body.String())
			}
			if started && !strings.Contains(rec.Body.String(), `"type":"error"`) {
				t.Fatal("missing error event")
			}
		})
	}
}

func TestChatStreamBudgetSharedAcrossFailover(t *testing.T) {
	var first context.Context
	calls := 0
	exec := &chatBudgetExecutor{run: func(ctx context.Context, emit func(router.StreamEvent)) (router.Result, error) {
		calls++
		ctx, cancel := turnbudget.WithTimeout(ctx, 80*time.Millisecond)
		defer cancel()
		if calls == 1 {
			first = ctx
			return router.Result{ExitCode: 1, Stderr: "rate limit exceeded"}, nil
		}
		if ctx != first {
			t.Error("failover replaced turn context")
		}
		ctx, _ = turnbudget.WithTimeout(ctx, 10*time.Minute)
		emit(router.StreamEvent{Type: "text", Delta: "working"})
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
			t.Fatal("failover reset active budget")
		}
		return router.Result{}, context.Canceled
	}}
	pool := accounts.New()
	for _, id := range []string{"first", "second"} {
		if err := pool.Add(accounts.Account{ID: id, Brand: "gemini", Command: "gemini", Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	r := router.New(pool, exec, receipt.NewWriter(t.TempDir()))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(`{"brand":"gemini","prompt":"test"}`))
	handleChatStream(rec, req, r, chatStreamDeps{})
	if calls != 2 {
		t.Fatalf("attempts=%d", calls)
	}
	if !strings.Contains(rec.Body.String(), "tur zaman aşımına uğradı: hareketsizlik süresi") {
		t.Fatal("missing timeout reason")
	}
}
