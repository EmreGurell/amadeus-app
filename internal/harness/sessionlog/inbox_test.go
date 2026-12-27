package sessionlog

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestInboxIsIdempotentAndPreservesSessionOrder(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	first := Command{ID: "c1", SessionID: "s1", Type: "turn.start", Payload: []byte(`{"n":1}`)}
	for _, cmd := range []Command{first, {ID: "c2", SessionID: "s1", Type: "turn.start"}, {ID: "c3", SessionID: "s2", Type: "turn.start"}} {
		if _, err := s.Enqueue(ctx, cmd, now); err != nil {
			t.Fatal(err)
		}
	}
	replay, err := s.Enqueue(ctx, first, now)
	if err != nil || !replay.Replayed {
		t.Fatalf("replay = %+v, err=%v", replay, err)
	}
	first.Payload = []byte(`{"n":2}`)
	if _, err := s.Enqueue(ctx, first, now); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("conflicting enqueue = %v", err)
	}

	claim1, err := s.ClaimNext(ctx, "worker-a", now, time.Minute)
	if err != nil || claim1.Item.Command.ID != "c1" {
		t.Fatalf("claim1 = %+v, err=%v", claim1, err)
	}
	claim2, err := s.ClaimNext(ctx, "worker-b", now, time.Minute)
	if err != nil || claim2.Item.Command.ID != "c3" {
		t.Fatalf("claim2 = %+v, err=%v", claim2, err)
	}
	if _, err := s.ClaimNext(ctx, "worker-c", now, time.Minute); !errors.Is(err, ErrInboxEmpty) {
		t.Fatalf("same-session second command claimed early: %v", err)
	}
	if err := s.Finish(ctx, claim1, nil); err != nil {
		t.Fatal(err)
	}
	claim3, err := s.ClaimNext(ctx, "worker-c", now, time.Minute)
	if err != nil || claim3.Item.Command.ID != "c2" {
		t.Fatalf("claim3 = %+v, err=%v", claim3, err)
	}
}

func TestExpiredLeaseIsReclaimedAndFencesOldOwner(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := s.Enqueue(ctx, Command{ID: "c1", SessionID: "s1", Type: "turn.start"}, now); err != nil {
		t.Fatal(err)
	}
	old, err := s.ClaimNext(ctx, "worker-old", now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimNext(ctx, "worker-new", now.Add(30*time.Second), time.Minute); !errors.Is(err, ErrInboxEmpty) {
		t.Fatalf("live lease was stolen: %v", err)
	}
	fresh, err := s.ClaimNext(ctx, "worker-new", now.Add(2*time.Minute), time.Minute)
	if err != nil || fresh.Generation <= old.Generation || fresh.Item.Attempts != 2 {
		t.Fatalf("reclaimed = %+v, err=%v", fresh, err)
	}
	if err := s.Finish(ctx, old, nil); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale owner finished work: %v", err)
	}
	if err := s.Finish(ctx, fresh, nil); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentClaimHasExactlyOneWinner(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := s.Enqueue(ctx, Command{ID: "only", SessionID: "s1", Type: "turn.start"}, now); err != nil {
		t.Fatal(err)
	}
	const workers = 20
	var wg sync.WaitGroup
	results := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.ClaimNext(ctx, NewID(), now, time.Minute)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	winners := 0
	for err := range results {
		if err == nil {
			winners++
		} else if !errors.Is(err, ErrInboxEmpty) {
			t.Fatalf("unexpected claim error: %v", err)
		}
	}
	if winners != 1 {
		t.Fatalf("claim winners = %d, want 1", winners)
	}
}

func TestCancelQueuedTurnReportsSQLiteBusyForRetry(t *testing.T) {
	ctx := context.Background()
	databasePath := filepath.Join(t.TempDir(), "inbox.sqlite")
	cancelStore, err := open("file:" + databasePath + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(0)&_pragma=foreign_keys(on)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cancelStore.Close(); err != nil {
			t.Errorf("close cancel store: %v", err)
		}
	})
	lockStore, err := Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lockStore.Close(); err != nil {
			t.Errorf("close lock store: %v", err)
		}
	})
	if _, err := cancelStore.Enqueue(ctx, Command{
		ID: "busy-command", SessionID: "busy-session", Type: "turn.start",
		Payload: []byte(`{"turn_id":"busy-turn"}`),
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	lock, err := lockStore.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock.ExecContext(ctx, `UPDATE command_inbox SET last_error = 'test lock' WHERE command_id = ?`, "busy-command"); err != nil {
		_ = lock.Rollback()
		t.Fatal(err)
	}
	_, cancelled, err := cancelStore.CancelQueuedTurn(ctx, "busy-turn")
	if cancelled || !errors.Is(err, ErrInboxBusy) {
		t.Fatalf("cancel under writer lock = cancelled:%v err:%v, want retryable inbox busy", cancelled, err)
	}
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	command, cancelled, err := cancelStore.CancelQueuedTurn(ctx, "busy-turn")
	if err != nil || !cancelled || command.ID != "busy-command" {
		t.Fatalf("cancel after writer unlock = command:%+v cancelled:%v err:%v", command, cancelled, err)
	}
}

func TestCancelQueuedTurnRecordsInterruptionInSameTransaction(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	command := Command{
		ID: "atomic-cancel-command", SessionID: "atomic-cancel-session", Type: "turn.start",
		Payload: []byte(`{"turn_id":"atomic-cancel-turn"}`),
	}
	if _, err := s.Enqueue(ctx, command, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_turn_interrupted
		BEFORE INSERT ON session_events WHEN NEW.type = 'turn.interrupted'
		BEGIN SELECT RAISE(ABORT, 'test interruption failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, cancelled, err := s.CancelQueuedTurn(ctx, "atomic-cancel-turn"); err == nil || cancelled {
		t.Fatalf("cancel with event failure = cancelled:%v err:%v", cancelled, err)
	}
	queued, err := s.QueuedTurnCommands(ctx, command.SessionID)
	if err != nil || len(queued) != 1 || queued[0].Command.ID != command.ID {
		t.Fatalf("queue after failed transaction = %+v, err=%v", queued, err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER reject_turn_interrupted`); err != nil {
		t.Fatal(err)
	}

	cancelledCommand, cancelled, err := s.CancelQueuedTurn(ctx, "atomic-cancel-turn")
	if err != nil || !cancelled || cancelledCommand.ID != command.ID {
		t.Fatalf("cancel after event trigger removal = command:%+v cancelled:%v err:%v", cancelledCommand, cancelled, err)
	}
	if queued, err := s.QueuedTurnCommands(ctx, command.SessionID); err != nil || len(queued) != 0 {
		t.Fatalf("queue after successful transaction = %+v, err=%v", queued, err)
	}
	events, err := s.After(ctx, command.SessionID, 0, 10)
	if err != nil || len(events) != 1 || events[0].Type != TurnInterrupted || events[0].TurnID != "atomic-cancel-turn" {
		t.Fatalf("cancelled turn events = %+v, err=%v", events, err)
	}
	projection, err := s.ReadProjection(ctx, command.SessionID)
	if err != nil || projection.ActiveTurnID != "" || projection.Status != "interrupted" {
		t.Fatalf("cancelled turn projection = %+v, err=%v", projection, err)
	}
}

func TestRenewAndRetryRequireCurrentFence(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := s.Enqueue(ctx, Command{ID: "c1", SessionID: "s1", Type: "turn.start"}, now); err != nil {
		t.Fatal(err)
	}
	claim, err := s.ClaimNext(ctx, "worker", now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	renewed, err := s.Renew(ctx, claim, now.Add(30*time.Second), time.Minute)
	if err != nil || !renewed.LeaseUntil.Equal(now.Add(90*time.Second)) {
		t.Fatalf("renewed = %+v, err=%v", renewed, err)
	}
	available := now.Add(2 * time.Minute)
	if err := s.Retry(ctx, renewed, available, errors.New("temporary")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimNext(ctx, "other", now.Add(time.Minute), time.Minute); !errors.Is(err, ErrInboxEmpty) {
		t.Fatalf("retry claimed before available_at: %v", err)
	}
	retried, err := s.ClaimNext(ctx, "other", available, time.Minute)
	if err != nil || retried.Item.Attempts != 2 || retried.Item.LastError != "temporary" {
		t.Fatalf("retried = %+v, err=%v", retried, err)
	}
}

func TestM10105Hotfix1EnqueueConflictReturnsDurableItem(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	cmd := Command{ID: "stable-key", SessionID: "s", Type: "turn.start", Payload: []byte(`{"task":"original"}`)}
	original, err := s.Enqueue(ctx, cmd, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	cmd.Payload = []byte(`{"task":"retry context"}`)
	result, err := s.Enqueue(ctx, cmd, time.Time{})
	if !errors.Is(err, ErrCommandConflict) || !result.Replayed || result.Item.Seq != original.Item.Seq || result.Item.Status != "queued" || string(result.Item.Command.Payload) != `{"task":"original"}` {
		t.Fatalf("conflict must expose unchanged durable command: result=%+v err=%v", result, err)
	}
}
