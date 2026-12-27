package router

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	"amadeus/internal/receipt"
)

func TestStreamCandidateApprovalIsFirstEventAndStopsFailover(t *testing.T) {
	exec := newFakeStreamExecutor()
	exec.byAccount["claude-1"] = Result{ExitCode: 1, Stderr: "rate limit exceeded"}
	r := New(testPool(t), exec, receipt.NewWriter(t.TempDir()))
	cleaned := false
	var events []StreamEvent
	err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", PrepareCandidate: func(_ context.Context, c StreamCandidate) (PreparedStream, error) {
		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); c.OnEvent(StreamEvent{Type: "approval_request"}) }()
		}
		wg.Wait()
		return PreparedStream{Args: []string{"prepared"}, WorkDir: c.WorkDir, Cleanup: func() { cleaned = true }}, nil
	}}, func(e StreamEvent) { events = append(events, e) })
	if err != nil || !cleaned || len(exec.calls) != 1 || len(events) != 21 || events[20].Type != "error" {
		t.Fatalf("err=%v calls=%v events=%v cleanup=%v", err, exec.calls, events, cleaned)
	}
}

func TestStreamCandidateCleanupBeforeRetryAndNoopParity(t *testing.T) {
	for _, prepare := range []bool{false, true} {
		exec := newFakeStreamExecutor()
		exec.byAccount["claude-1"] = Result{ExitCode: 1, Stderr: "rate limit exceeded"}
		exec.eventsByAccount["claude-2"] = []StreamEvent{{Type: "done"}}
		r := New(testPool(t), exec, receipt.NewWriter(t.TempDir()))
		var phases []string
		req := StreamRequest{Brand: "claude", Args: []string{"--model", "sonnet"}}
		if prepare {
			req.PrepareCandidate = func(_ context.Context, c StreamCandidate) (PreparedStream, error) {
				phases = append(phases, "prepare "+c.Account.ID)
				return PreparedStream{Args: c.Args, WorkDir: c.WorkDir, Cleanup: func() { phases = append(phases, "cleanup "+c.Account.ID) }}, nil
			}
		}
		var events []StreamEvent
		if err := r.RouteStream(context.Background(), req, func(e StreamEvent) { events = append(events, e) }); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(exec.calls, []string{"claude-1", "claude-2"}) || !reflect.DeepEqual(exec.lastArgs, req.Args) || len(events) != 1 || events[0].Type != "done" {
			t.Fatalf("nil/noop parity: %+v %+v %+v", exec.calls, exec.lastArgs, events)
		}
		if prepare && !reflect.DeepEqual(phases, []string{"prepare claude-1", "cleanup claude-1", "prepare claude-2", "cleanup claude-2"}) {
			t.Fatal(phases)
		}
	}
}

func TestStreamCandidatePreparationErrorDoesNotSpawn(t *testing.T) {
	exec := newFakeStreamExecutor()
	r := New(testPool(t), exec, receipt.NewWriter(t.TempDir()))
	want := errors.New("policy conflict")
	cleaned := false
	err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", PrepareCandidate: func(context.Context, StreamCandidate) (PreparedStream, error) {
		return PreparedStream{Cleanup: func() { cleaned = true }}, want
	}}, func(StreamEvent) { t.Fatal("unexpected event") })
	if !errors.Is(err, want) || len(exec.calls) != 0 || !cleaned {
		t.Fatalf("%v %v %v", err, exec.calls, cleaned)
	}
}
