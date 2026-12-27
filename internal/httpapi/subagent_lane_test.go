package httpapi

import (
	"context"
	"testing"
	"time"

	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/sessionworker"
)

// A queued turn that waits for sub-agents frees its lane through the session
// id alone (the bridge's tool call has no worker context of its own); a session
// that is not on a lane gets a no-op.
func TestYieldLaneFreesTheLaneOfAQueuedTurnBySession(t *testing.T) {
	d := &HarnessDeps{}
	d.YieldLane("nobody")()

	store, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, id := range []string{"parent", "child"} {
		if _, err := store.Enqueue(context.Background(), sessionlog.Command{ID: id, SessionID: "s-" + id, Type: "turn.start"}, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	childRan := make(chan struct{})
	release := make(chan struct{})
	worker, err := sessionworker.New(sessionworker.Config{
		Store: store, OwnerID: "w", Concurrency: 1, LeaseTTL: time.Second, PollInterval: time.Millisecond, MaxAttempts: 1,
		Execute: func(ctx context.Context, cmd sessionlog.Command, _ sessionworker.Attempt) error {
			if cmd.ID == "child" {
				close(childRan)
				return nil
			}
			defer d.trackLane(cmd.SessionID, ctx)()
			defer d.YieldLane(cmd.SessionID)()
			<-release
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	select {
	case <-childRan:
	case <-time.After(3 * time.Second):
		t.Fatal("the only lane stayed with the waiting parent turn")
	}
	close(release)
	cancel()
	<-done
}
