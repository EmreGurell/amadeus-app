package sessionlog

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func turnCommand(id, session, typ, turnID string) Command {
	return Command{ID: id, SessionID: session, Type: typ,
		Payload: []byte(fmt.Sprintf(`{"turn_id":%q,"prompt":%q}`, turnID, id))}
}

func startedTurn(session, turnID string) []Event {
	return []Event{{SessionID: session, Type: TurnStarted, TurnID: turnID}}
}

func TestEnqueueRefusesATurnIDHeldByAnotherCommand(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if _, err := s.Enqueue(ctx, turnCommand("c1", "s1", "turn.start", "t1"), time.Time{}); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []Command{
		turnCommand("c2", "s1", "turn.start", "t1"),
		turnCommand("c3", "s1", "turn.steer", "t1"),
	} {
		if _, err := s.Enqueue(ctx, cmd, time.Time{}); !errors.Is(err, ErrTurnConflict) {
			t.Fatalf("%s: err = %v, want ErrTurnConflict", cmd.ID, err)
		}
	}
	// The same command again is a replay; another session, and a command
	// that runs no turn, are untouched by the rule.
	if res, err := s.Enqueue(ctx, turnCommand("c1", "s1", "turn.start", "t1"), time.Time{}); err != nil || !res.Replayed {
		t.Fatalf("replay = %+v, %v", res, err)
	}
	if _, err := s.Enqueue(ctx, turnCommand("c4", "s2", "turn.start", "t1"), time.Time{}); err != nil {
		t.Fatalf("other session: %v", err)
	}
	if _, err := s.Enqueue(ctx, turnCommand("c5", "s1", "approval.decide", "t1"), time.Time{}); err != nil {
		t.Fatalf("non-turn command: %v", err)
	}
	// A terminal inbox row still holds its turn id.
	if _, err := s.CancelQueuedTurns(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Enqueue(ctx, turnCommand("c6", "s1", "turn.start", "t1"), time.Time{}); !errors.Is(err, ErrTurnConflict) {
		t.Fatalf("after cancel: err = %v, want ErrTurnConflict", err)
	}
}

func TestDispatchAndEnqueueShareTurnOwnership(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	// A directly streamed turn (no inbox row) holds its id against the queue.
	if _, err := s.Dispatch(ctx, turnCommand("direct", "s1", "turn.start", "t1"), startedTurn("s1", "t1")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Enqueue(ctx, turnCommand("queued", "s1", "turn.start", "t1"), time.Time{}); !errors.Is(err, ErrTurnConflict) {
		t.Fatalf("enqueue after dispatch: err = %v", err)
	}
	// A queued command holds its id against a direct turn, and the worker
	// dispatching that same queued command is not refused.
	if _, err := s.Enqueue(ctx, turnCommand("queued2", "s1", "turn.start", "t2"), time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Dispatch(ctx, turnCommand("direct2", "s1", "turn.start", "t2"), startedTurn("s1", "t2")); !errors.Is(err, ErrTurnConflict) {
		t.Fatalf("dispatch over queued: err = %v", err)
	}
	if res, err := s.Dispatch(ctx, turnCommand("queued2", "s1", "turn.start", "t2"), startedTurn("s1", "t2")); err != nil || res.Replayed {
		t.Fatalf("worker dispatch = %+v, %v", res, err)
	}
	if res, err := s.Dispatch(ctx, turnCommand("queued2", "s1", "turn.start", "t2"), startedTurn("s1", "t2")); err != nil || !res.Replayed {
		t.Fatalf("worker replay = %+v, %v", res, err)
	}
}

// Rows queued before the rule could already share a turn id. The first to
// start owns the turn; the other is refused when the worker dispatches it.
func TestDispatchRefusesALegacyQueuedCommandSharingAStartedTurn(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, cmd := range []Command{
		turnCommand("old-a", "s1", "turn.start", "t1"),
		turnCommand("old-b", "s1", "turn.start", "t1"),
	} {
		cmd = normalizeCommand(cmd)
		if _, err := s.db.ExecContext(ctx, `INSERT INTO command_inbox(
			command_id, session_id, command_type, fingerprint, actor_kind, actor_id,
			origin, payload, available_at_ns, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, cmd.ID, cmd.SessionID, cmd.Type,
			commandFingerprint(cmd), cmd.ActorKind, cmd.ActorID, []byte(cmd.Origin),
			[]byte(cmd.Payload), now.UnixNano(), now.Format(time.RFC3339Nano),
			now.Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Dispatch(ctx, turnCommand("old-a", "s1", "turn.start", "t1"), startedTurn("s1", "t1")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Dispatch(ctx, turnCommand("old-b", "s1", "turn.start", "t1"), startedTurn("s1", "t1")); !errors.Is(err, ErrTurnConflict) {
		t.Fatalf("err = %v, want ErrTurnConflict", err)
	}
}

func TestRoomDispatchRefusesATurnIDHeldByAnotherCommand(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if _, err := s.Enqueue(ctx, turnCommand("c1", "s1", "turn.start", "t1"), time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.EnqueueRoomDispatch(ctx, "task", "call", turnCommand("room", "s1", "turn.start", "t1")); !errors.Is(err, ErrTurnConflict) {
		t.Fatalf("err = %v, want ErrTurnConflict", err)
	}
}

// Enqueue and Dispatch racing for one turn id: exactly one takes it.
func TestConcurrentAcceptanceTakesATurnIDOnce(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	for round := 0; round < 50; round++ {
		session, turn := fmt.Sprintf("s%d", round), fmt.Sprintf("t%d", round)
		errs := make([]error, 3)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			<-start
			_, errs[0] = s.Enqueue(ctx, turnCommand("q-"+session, session, "turn.start", turn), time.Time{})
		}()
		go func() {
			defer wg.Done()
			<-start
			_, errs[1] = s.Enqueue(ctx, turnCommand("steer-"+session, session, "turn.steer", turn), time.Time{})
		}()
		go func() {
			defer wg.Done()
			<-start
			_, errs[2] = s.Dispatch(ctx, turnCommand("d-"+session, session, "turn.start", turn), startedTurn(session, turn))
		}()
		close(start)
		wg.Wait()
		accepted := 0
		for _, err := range errs {
			switch {
			case err == nil:
				accepted++
			case !errors.Is(err, ErrTurnConflict):
				t.Fatalf("round %d: %v", round, err)
			}
		}
		if accepted != 1 {
			t.Fatalf("round %d errs = %v", round, errs)
		}
	}
}

// insertLegacyTurn writes, with raw SQL, what a command accepted before turn
// ids were held per command left behind: its receipt and its events under
// the given turn id, as Dispatch would have committed them.
func insertLegacyTurn(t *testing.T, s *Store, cmd Command, types ...Type) {
	t.Helper()
	ctx := context.Background()
	cmd = normalizeCommand(cmd)
	turnID := commandTurnID(cmd)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var first, last int64
	for _, typ := range types {
		var seq int64
		if err := s.db.QueryRowContext(ctx, `INSERT INTO session_heads(session_id, last_seq)
			VALUES (?, 1) ON CONFLICT(session_id) DO UPDATE SET last_seq = last_seq + 1
			RETURNING last_seq`, cmd.SessionID).Scan(&seq); err != nil {
			t.Fatal(err)
		}
		result, err := s.db.ExecContext(ctx, `INSERT INTO session_events(
			event_id, session_id, seq, type, turn_id, command_id, actor_kind,
			origin, payload, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, '{}', '{}', ?)`,
			fmt.Sprintf("%s-%d", cmd.ID, seq), cmd.SessionID, seq, typ, turnID,
			cmd.ID, cmd.ActorKind, now)
		if err != nil {
			t.Fatal(err)
		}
		last, _ = result.LastInsertId()
		if first == 0 {
			first = last
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO command_receipts(
		command_id, session_id, command_type, fingerprint, first_global_seq,
		last_global_seq, event_count, created_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, cmd.ID, cmd.SessionID, cmd.Type,
		commandFingerprint(cmd), first, last, len(types), now); err != nil {
		t.Fatal(err)
	}
}

// Before the rule, two commands could both commit a receipt and a
// turn.started under one turn id. Replaying the second must not hand it the
// first command's turn (and its end); the first, which started the turn,
// still replays.
func TestDispatchReplayRefusesALegacyCommandSharingAStartedTurn(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	owner := turnCommand("old-a", "s1", "turn.start", "t1")
	other := turnCommand("old-b", "s1", "turn.start", "t1")
	insertLegacyTurn(t, s, owner, TurnStarted)
	insertLegacyTurn(t, s, other, TurnStarted)
	if _, err := s.Append(ctx, Event{SessionID: "s1", Type: TurnCompleted, TurnID: "t1",
		CommandID: owner.ID, ActorKind: ActorServer}); err != nil {
		t.Fatal(err)
	}

	if res, err := s.Dispatch(ctx, other, startedTurn("s1", "t1")); !errors.Is(err, ErrTurnConflict) {
		t.Fatalf("other replay = %+v, %v; want ErrTurnConflict", res, err)
	}
	res, err := s.Dispatch(ctx, owner, startedTurn("s1", "t1"))
	if err != nil || !res.Replayed || len(res.Events) == 0 || res.Events[0].CommandID != owner.ID {
		t.Fatalf("owner replay = %+v, %v", res, err)
	}
}

// The ordinary replay of one command is untouched: its own turn.started
// makes it the owner, and a turn id that was never started passes.
func TestDispatchReplayOfTheSameCommandIsUnchanged(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	cmd := turnCommand("c1", "s1", "turn.start", "t1")
	if res, err := s.Dispatch(ctx, cmd, startedTurn("s1", "t1")); err != nil || res.Replayed {
		t.Fatalf("first = %+v, %v", res, err)
	}
	for i := 0; i < 2; i++ {
		res, err := s.Dispatch(ctx, cmd, startedTurn("s1", "t1"))
		if err != nil || !res.Replayed || len(res.Events) != 1 || res.Events[0].Type != TurnStarted {
			t.Fatalf("replay %d = %+v, %v", i, res, err)
		}
	}
	unstarted := turnCommand("c2", "s1", "turn.steer", "t2")
	insertLegacyTurn(t, s, unstarted, UserMessage)
	if res, err := s.Dispatch(ctx, unstarted, startedTurn("s1", "t2")); err != nil || !res.Replayed {
		t.Fatalf("unstarted replay = %+v, %v", res, err)
	}
}

// openTwoStores opens two Stores on one file, as two processes (or two
// gateways) would: each has its own connection, so SQLite, not the Store's
// single connection, orders their transactions.
func openTwoStores(t *testing.T) (*Store, *Store) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "events.db")
	stores := make([]*Store, 2)
	for i := range stores {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		stores[i] = s
	}
	return stores[0], stores[1]
}

// raceAcrossStores runs both calls at once, n rounds; round is the round's
// index, so every round works on its own session.
func raceAcrossStores(n int, a, b func(round int) error) [][2]error {
	out := make([][2]error, n)
	for round := 0; round < n; round++ {
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); <-start; out[round][0] = a(round) }()
		go func() { defer wg.Done(); <-start; out[round][1] = b(round) }()
		close(start)
		wg.Wait()
	}
	return out
}

// The same command sent twice at once through two connections: one accepts
// it, the other replays it, and neither fails with SQLITE_BUSY.
func TestConcurrentResendAcrossStoresAcceptsOnceAndReplays(t *testing.T) {
	first, second := openTwoStores(t)
	ctx := context.Background()
	const rounds = 30
	cmd := func(round int) Command {
		return turnCommand(fmt.Sprintf("c%d", round), fmt.Sprintf("s%d", round), "turn.start", "t")
	}

	enqueued := make([][2]bool, rounds)
	errs := raceAcrossStores(rounds, func(r int) error {
		res, err := first.Enqueue(ctx, cmd(r), time.Time{})
		enqueued[r][0] = res.Replayed
		return err
	}, func(r int) error {
		res, err := second.Enqueue(ctx, cmd(r), time.Time{})
		enqueued[r][1] = res.Replayed
		return err
	})
	for r := range errs {
		if errs[r][0] != nil || errs[r][1] != nil || enqueued[r][0] == enqueued[r][1] {
			t.Fatalf("enqueue round %d: errs=%v replayed=%v", r, errs[r], enqueued[r])
		}
	}

	dispatched := make([][2]bool, rounds)
	errs = raceAcrossStores(rounds, func(r int) error {
		res, err := first.Dispatch(ctx, cmd(r), startedTurn(fmt.Sprintf("s%d", r), "t"))
		dispatched[r][0] = res.Replayed
		return err
	}, func(r int) error {
		res, err := second.Dispatch(ctx, cmd(r), startedTurn(fmt.Sprintf("s%d", r), "t"))
		dispatched[r][1] = res.Replayed
		return err
	})
	for r := range errs {
		if errs[r][0] != nil || errs[r][1] != nil || dispatched[r][0] == dispatched[r][1] {
			t.Fatalf("dispatch round %d: errs=%v replayed=%v", r, errs[r], dispatched[r])
		}
	}
}

// Two commands with one turn id at once through two connections: exactly
// one is accepted and the other gets ErrTurnConflict, never a generic error.
func TestConcurrentTurnIDAcrossStoresTakesItOnce(t *testing.T) {
	first, second := openTwoStores(t)
	ctx := context.Background()
	const rounds = 30
	check := func(name string, errs [][2]error) {
		t.Helper()
		for r, pair := range errs {
			accepted := 0
			for _, err := range pair {
				switch {
				case err == nil:
					accepted++
				case !errors.Is(err, ErrTurnConflict):
					t.Fatalf("%s round %d: %v", name, r, err)
				}
			}
			if accepted != 1 {
				t.Fatalf("%s round %d: errs=%v", name, r, pair)
			}
		}
	}
	check("enqueue/enqueue", raceAcrossStores(rounds, func(r int) error {
		_, err := first.Enqueue(ctx, turnCommand(fmt.Sprintf("a%d", r), fmt.Sprintf("q%d", r), "turn.start", "t"), time.Time{})
		return err
	}, func(r int) error {
		_, err := second.Enqueue(ctx, turnCommand(fmt.Sprintf("b%d", r), fmt.Sprintf("q%d", r), "turn.steer", "t"), time.Time{})
		return err
	}))
	check("enqueue/dispatch", raceAcrossStores(rounds, func(r int) error {
		session := fmt.Sprintf("d%d", r)
		_, err := first.Enqueue(ctx, turnCommand("queued-"+session, session, "turn.start", "t"), time.Time{})
		return err
	}, func(r int) error {
		session := fmt.Sprintf("d%d", r)
		_, err := second.Dispatch(ctx, turnCommand("direct-"+session, session, "turn.start", "t"), startedTurn(session, "t"))
		return err
	}))
}
