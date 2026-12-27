package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
)

func cleanupRecorder(t *testing.T) (*harnessEventRecorder, *sessionlog.Store) {
	t.Helper()
	s, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.Append(context.Background(), sessionlog.Event{
		SessionID: "s", TurnID: "t", Type: sessionlog.TurnStarted,
	}); err != nil {
		t.Fatal(err)
	}
	return newHarnessEventRecorder(s, "s", "t", "provider"), s
}

func TestHarnessApprovalCleanupAfterTimeoutCancelAndChannelLoss(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, errors.New("approval channel lost")} {
		t.Run(cause.Error(), func(t *testing.T) {
			recorder, store := cleanupRecorder(t)
			audit := filepath.Join(t.TempDir(), "approvals.jsonl")
			gate := approval.NewGate(approval.AskerFunc(func(ctx context.Context, req approval.Request) (approval.Decision, error) {
				if err := recorder.Record(context.Background(), approvalEvent(req)); err != nil {
					t.Fatal(err)
				}
				return approval.DecisionDeny, cause
			}), approval.WithAudit(audit))
			out := gate.Evaluate(context.Background(), "s", "ap-cancel", tools.Call{
				Name: "Write", Input: json.RawMessage(`{"path":"a.txt","content":"never write"}`),
			})
			if out.Allowed || out.Decision != approval.DecisionDeny {
				t.Fatalf("gate outcome=%+v", out)
			}
			if err := recorder.Complete(context.Background()); err != nil {
				t.Fatal(err)
			}
			assertHarnessApprovalCleanup(t, store, "completed", 1)
			data, err := os.ReadFile(audit)
			if err != nil {
				t.Fatal(err)
			}
			var record approval.Record
			if err := json.Unmarshal(data, &record); err != nil || record.Decision != approval.DecisionDeny || record.Reason != cause.Error() {
				t.Fatalf("audit=%+v err=%v", record, err)
			}
		})
	}
}

func TestHarnessApprovalCleanupOnUserInterruptWithParallelApprovals(t *testing.T) {
	recorder, store := cleanupRecorder(t)
	broker := approval.NewBroker()
	asked := make(chan error, 2)
	detach := broker.Attach("s", func(req approval.Request) {
		asked <- recorder.Record(context.Background(), approvalEvent(req))
	})
	defer detach()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan approval.Outcome, 2)
	gate := approval.NewGate(broker)
	for _, id := range []string{"ap-one", "ap-two"} {
		go func(id string) {
			done <- gate.Evaluate(ctx, "s", id, tools.Call{
				Name: "Write", Input: json.RawMessage(`{"path":"a.txt","content":"never write"}`),
			})
		}(id)
	}
	for range 2 {
		select {
		case err := <-asked:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("approval was not published")
		}
	}
	deps := &HarnessDeps{Events: store}
	deps.registerTurn("t", cancel)
	defer deps.unregisterTurn("t")
	interruptCleanupTurn(t, deps)
	for range 2 {
		if out := <-done; out.Allowed || out.Decision != approval.DecisionDeny {
			t.Fatalf("interrupted gate=%+v", out)
		}
	}
	if err := recorder.Interrupt(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertHarnessApprovalCleanup(t, store, "interrupted", 2)
	if len(broker.Pending()) != 0 {
		t.Fatal("broker retained canceled approvals")
	}
}

func TestHarnessApprovalCleanupAfterBrokerDeadline(t *testing.T) {
	recorder, store := cleanupRecorder(t)
	broker := approval.NewBroker()
	detach := broker.Attach("s", func(req approval.Request) {
		if err := recorder.Record(context.Background(), approvalEvent(req)); err != nil {
			t.Fatal(err)
		}
	})
	defer detach()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	gate := approval.NewGate(broker)
	out := gate.Evaluate(ctx, "s", "ap-timeout", tools.Call{
		Name: "Write", Input: json.RawMessage(`{"path":"a.txt","content":"never write"}`),
	})
	if out.Allowed || out.Decision != approval.DecisionDeny || len(broker.Pending()) != 0 {
		t.Fatalf("timed-out approval=%+v", out)
	}
	if err := recorder.Fail(context.Background(), ctx.Err()); err != nil {
		t.Fatal(err)
	}
	assertHarnessApprovalCleanup(t, store, "failed", 1)
}

func interruptCleanupTurn(t *testing.T, deps *HarnessDeps) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/harness/turns/t/interrupt", nil)
	req.SetPathValue("turn_id", "t")
	w := httptest.NewRecorder()
	handleHarnessInterrupt(w, req, deps)
	if w.Code != http.StatusAccepted {
		t.Fatalf("interrupt=%d: %s", w.Code, w.Body.String())
	}
}

func TestHarnessApprovalCleanupOnRestartedPendingInterrupt(t *testing.T) {
	recorder, store := cleanupRecorder(t)
	pendingStore, err := pending.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	request := approval.Request{ID: "ap-restarted", SessionID: "s"}
	if err := pendingStore.Save(pending.Session{SessionID: "s", ApprovalID: request.ID, Request: request}); err != nil {
		t.Fatal(err)
	}
	if err := recorder.Record(context.Background(), approvalEvent(request)); err != nil {
		t.Fatal(err)
	}
	interruptCleanupTurn(t, &HarnessDeps{Events: store, Pending: pendingStore})
	assertHarnessApprovalCleanup(t, store, "interrupted", 1)
	if _, err := pendingStore.ByApproval(request.ID); !errors.Is(err, pending.ErrNotFound) {
		t.Fatalf("pending approval not retired: %v", err)
	}
}

func assertHarnessApprovalCleanup(t *testing.T, store *sessionlog.Store, status string, want int) {
	t.Helper()
	p, err := store.ReadProjection(context.Background(), "s")
	if err != nil || p.Status != status || p.ActiveTurnID != "" || p.PendingApprovals != 0 {
		t.Fatalf("projection=%+v err=%v", p, err)
	}
	events, err := store.After(context.Background(), "s", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if got := countHarnessEvents(events, sessionlog.ApprovalDecided); got != want {
		t.Fatalf("approval closures=%d want=%d", got, want)
	}
}
