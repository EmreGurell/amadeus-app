package sessionlog

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestM10105Hotfix3CallBindingFailureRollsBackQueue(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	// Fail the call record after the inbox INSERT. Neither half of this
	// durable unit may survive a failed transaction.
	if _, err := s.db.Exec(`CREATE TRIGGER fail_room_call BEFORE INSERT ON room_dispatch_calls BEGIN SELECT RAISE(ABORT, 'test interruption'); END`); err != nil {
		t.Fatal(err)
	}
	cmd := Command{ID: "command", SessionID: "session", Type: "turn.start"}
	if _, _, err := s.EnqueueRoomDispatch(ctx, "task", "call", cmd); err == nil {
		t.Fatal("expected injected binding failure")
	}
	queued, err := s.QueuedTurnCommands(ctx, "session")
	if err != nil || len(queued) != 0 {
		t.Fatalf("failed unit left runnable commands: count=%d err=%v", len(queued), err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER fail_room_call`); err != nil {
		t.Fatal(err)
	}
	result, recorded, err := s.EnqueueRoomDispatch(ctx, "task", "call", cmd)
	if err != nil || result.Replayed || recorded {
		t.Fatalf("retry must complete missing unit: replay=%v recorded=%v err=%v", result.Replayed, recorded, err)
	}
}

func TestM10105Hotfix3ConcurrentCallsBindOneCommandAcrossConnections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.db")
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	ctx := context.Background()
	const callers = 8
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := []*Store{first, second}[i%2]
			_, _, err := s.EnqueueRoomDispatch(ctx, "task", fmt.Sprintf("call-%d", i), Command{ID: fmt.Sprintf("cmd-%d", i), SessionID: "s", Type: "turn.start"})
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	queued, err := first.QueuedTurnCommands(ctx, "s")
	if err != nil || len(queued) != 1 {
		t.Fatalf("queue=%d err=%v", len(queued), err)
	}
	claim, err := first.ClaimNext(ctx, "worker", time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Finish(ctx, claim, nil); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < callers; i++ {
		result, recorded, err := second.EnqueueRoomDispatch(ctx, "task", fmt.Sprintf("call-%d", i), Command{ID: fmt.Sprintf("retry-%d", i), SessionID: "s", Type: "turn.start"})
		if err != nil || !result.Replayed || result.Item.Command.ID != claim.Item.Command.ID || recorded {
			t.Fatalf("terminal alias retry changed command: result=%+v recorded=%v err=%v", result, recorded, err)
		}
	}
	if err := second.RecordRoomDispatchMessage(ctx, claim.Item.Command.ID); err != nil {
		t.Fatal(err)
	}
	result, recorded, err := first.EnqueueRoomDispatch(ctx, "task", "call-0", Command{ID: "never-queued", SessionID: "s", Type: "turn.start"})
	if err != nil || !recorded || !result.Replayed {
		t.Fatalf("message acknowledgement lost: recorded=%v err=%v", recorded, err)
	}
	queued, err = first.QueuedTurnCommands(ctx, "s")
	if err != nil || len(queued) != 0 {
		t.Fatalf("retries created commands: count=%d err=%v", len(queued), err)
	}
}
