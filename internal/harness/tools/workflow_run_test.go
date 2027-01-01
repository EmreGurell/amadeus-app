package tools

import (
	"context"
	"testing"

	"amadeus/internal/harness/room"
)

// Whatever moment a stop comes at, what it says and what is kept agree: a run
// that says it was stopped wakes nobody.
func TestStoppedWorkflowRunNeverWakes(t *testing.T) {
	ctx := context.Background()
	runs := &WorkflowRuns{Store: newRoomStore(t)}
	for i := range 60 {
		run, err := runs.start(ctx, "chat-1", "x", func(context.Context) Result {
			for range i * 2000 {
				_ = ctx.Err()
			}
			return Ok("{}")
		})
		if err != nil {
			t.Fatal(err)
		}
		stopped := runs.StopChat("chat-1")
		<-run.done
		row, found, err := runs.Store.WorkflowRunFor(ctx, "chat-1", run.id)
		if err != nil || !found || (row.Status == room.ResultInterrupted) != stopped {
			t.Fatalf("stopped %v, row %+v, %v", stopped, row, err)
		}
	}
	if _, _, ok := runs.Running("chat-1"); ok {
		t.Fatal("still running")
	}
}

func TestWorkflowRunSurvivesAPanic(t *testing.T) {
	runs := &WorkflowRuns{Store: newRoomStore(t)}
	run, err := runs.start(context.Background(), "chat-1", "x", func(context.Context) Result { panic("x") })
	if err != nil {
		t.Fatal(err)
	}
	<-run.done
	if row, _, _ := runs.Store.WorkflowRunFor(context.Background(), "chat-1", run.id); row.Status != room.ResultFailed {
		t.Fatalf("%+v", row)
	}
}
