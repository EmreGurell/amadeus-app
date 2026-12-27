package taskrunner

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"
)

// This test is driven by the backend's synthetic cross-process integration
// fixture. Normal Go test runs skip it; no real server or account is used.
func TestS7NativeSchedulerRunnerFixture(t *testing.T) {
	url := os.Getenv("AMADEUS_S7_FIXTURE_URL")
	if url == "" {
		t.Skip("synthetic scheduler fixture not configured")
	}
	started := make(chan struct{}, 1)
	runner, err := New(Config{SourceURL: url, Token: "synthetic-token", RunnerID: "fixture-runner", RunnerLabel: "fixture",
		PollInterval: 10 * time.Millisecond, HeartbeatInterval: time.Second,
		Executor: executorFunc(func(context.Context, Task, ApprovalHooks) (ExecutionResult, error) {
			started <- struct{}{}
			return ExecutionResult{Output: "synthetic result"}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { runner.Run(ctx); close(done) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("runner did not execute scheduled task")
	}
	for ctx.Err() == nil {
		response, err := http.Get(url + "/fixture/status")
		if err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				cancel()
				<-done
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("backend did not record runner outcome")
}
