package sessionlog

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
)

func appendForCleanup(t *testing.T, s *Store, typ Type, session, turn, item string) Event {
	t.Helper()
	e, err := s.Append(context.Background(), Event{SessionID: session, TurnID: turn, ItemID: item, Type: typ})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func cleanupProjection(t *testing.T, s *Store, session string) Projection {
	t.Helper()
	p, err := s.ReadProjection(context.Background(), session)
	if err != nil {
		t.Fatal(err)
	}
	events, err := s.After(context.Background(), session, 0, 5000)
	if err != nil {
		t.Fatal(err)
	}
	rebuilt, err := Project(events)
	if err != nil || rebuilt != p {
		t.Fatalf("persisted=%+v replay=%+v err=%v", p, rebuilt, err)
	}
	return p
}

func TestTerminalTurnClosesApprovals(t *testing.T) {
	for _, typ := range []Type{TurnCompleted, TurnInterrupted, TurnFailed} {
		for _, count := range []int{1, 2} {
			t.Run(string(typ)+string(rune('0'+count)), func(t *testing.T) {
				s := newStore(t)
				appendForCleanup(t, s, TurnStarted, "s", "t", "")
				for i := 0; i < count; i++ {
					appendForCleanup(t, s, ApprovalAsked, "s", "t", string(rune('a'+i)))
				}
				terminal := appendForCleanup(t, s, typ, "s", "t", "")
				p := cleanupProjection(t, s, "s")
				if p.PendingApprovals != 0 || p.ActiveTurnID != "" || !isTerminalStatus(p.Status) || p.LastSeq != terminal.Seq {
					t.Fatalf("terminal projection: %+v", p)
				}
				assertClosureEvents(t, s, terminal, count)
			})
		}
	}
}

func assertClosureEvents(t *testing.T, s *Store, terminal Event, count int) {
	t.Helper()
	events, err := s.After(context.Background(), terminal.SessionID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, e := range events {
		if e.Type != ApprovalDecided {
			continue
		}
		var payload map[string]string
		if err := json.Unmarshal(e.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if seen[e.ItemID] || e.ActorKind != ActorServer || e.TurnID != terminal.TurnID ||
			e.Seq >= terminal.Seq || e.CausationEventID != terminal.EventID ||
			payload["decision"] != approvalCanceled || payload["reason"] != string(terminal.Type) {
			t.Fatalf("invalid closure: %+v", e)
		}
		seen[e.ItemID] = true
	}
	if len(seen) != count {
		t.Fatalf("closures=%v want %d", seen, count)
	}
}

func TestTerminalCleanupIsIdempotentAndScopedToTurnAndSession(t *testing.T) {
	s := newStore(t)
	appendForCleanup(t, s, TurnStarted, "s", "t", "")
	appendForCleanup(t, s, ApprovalAsked, "s", "t", "answered")
	appendForCleanup(t, s, ApprovalDecided, "s", "t", "answered")
	appendForCleanup(t, s, ApprovalAsked, "s", "t", "open")
	appendForCleanup(t, s, ApprovalAsked, "s", "other-turn", "other")
	appendForCleanup(t, s, ApprovalAsked, "other-session", "t", "open")
	appendForCleanup(t, s, TurnCompleted, "s", "t", "")
	appendForCleanup(t, s, TurnCompleted, "s", "t", "")
	events, err := s.After(context.Background(), "s", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	decisions := map[string]int{}
	for _, e := range events {
		if e.Type == ApprovalDecided {
			decisions[e.ItemID]++
		}
	}
	if decisions["answered"] != 1 || decisions["open"] != 1 || len(decisions) != 2 {
		t.Fatalf("decisions=%v", decisions)
	}
	if p := cleanupProjection(t, s, "s"); p.PendingApprovals != 1 || p.Status != "completed" {
		t.Fatalf("projection=%+v", p)
	}
	if p := cleanupProjection(t, s, "other-session"); p.PendingApprovals != 1 {
		t.Fatalf("other session=%+v", p)
	}
	appendForCleanup(t, s, ApprovalDecided, "s", "t", "open")
	if p := cleanupProjection(t, s, "s"); p.Status != "completed" || p.PendingApprovals != 1 {
		t.Fatalf("duplicate decision resurrected terminal turn: %+v", p)
	}
}

func TestTerminalCleanupRollsBackWithTerminalEvent(t *testing.T) {
	s := newStore(t)
	appendForCleanup(t, s, TurnStarted, "s", "t", "")
	appendForCleanup(t, s, ApprovalAsked, "s", "t", "a")
	appendForCleanup(t, s, ApprovalAsked, "s", "t", "b")
	before := cleanupProjection(t, s, "s")
	_, err := s.db.Exec(`CREATE TRIGGER fail_terminal BEFORE INSERT ON session_events
		WHEN NEW.type = 'turn.failed' BEGIN SELECT RAISE(ABORT, 'terminal write failed'); END`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(context.Background(), Event{SessionID: "s", TurnID: "t", Type: TurnFailed}); err == nil {
		t.Fatal("expected terminal insertion failure")
	}
	if after := cleanupProjection(t, s, "s"); after != before {
		t.Fatalf("partial commit: before=%+v after=%+v", before, after)
	}
	terminal := appendForCleanup(t, s, TurnCompleted, "s", "t", "")
	assertClosureEvents(t, s, terminal, 2)
}

func TestTerminalCleanupAlsoRunsInsideDispatch(t *testing.T) {
	s := newStore(t)
	appendForCleanup(t, s, ApprovalAsked, "s", "t", "a")
	cmd := Command{ID: "terminal", SessionID: "s", Type: "turn.interrupt"}
	planned := []Event{{Type: TurnInterrupted, TurnID: "t"}}
	first, err := s.Dispatch(context.Background(), cmd, planned)
	if err != nil {
		t.Fatal(err)
	}
	assertClosureEvents(t, s, first.Events[0], 1)
	retry, err := s.Dispatch(context.Background(), cmd, planned)
	if err != nil || !retry.Replayed || len(retry.Events) != len(first.Events) {
		t.Fatalf("retry=%+v err=%v", retry, err)
	}
	if p := cleanupProjection(t, s, "s"); p.PendingApprovals != 0 || p.Status != "interrupted" {
		t.Fatalf("projection=%+v", p)
	}
}

func TestTerminalCleanupSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	appendForCleanup(t, s, TurnStarted, "s", "t", "")
	appendForCleanup(t, s, ApprovalAsked, "s", "t", "a")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if p := cleanupProjection(t, s, "s"); p.PendingApprovals != 1 {
		t.Fatalf("restart retired resumable approval: %+v", p)
	}
	terminal := appendForCleanup(t, s, TurnInterrupted, "s", "t", "")
	assertClosureEvents(t, s, terminal, 1)
	if p := cleanupProjection(t, s, "s"); p.PendingApprovals != 0 {
		t.Fatalf("restart interrupt: %+v", p)
	}
}

func TestM10105UnfinishedTurnSurvivesProjectionMovingOn(t *testing.T) {
	s := newStore(t)
	appendForCleanup(t, s, TurnStarted, "s", "old", "")
	appendForCleanup(t, s, TurnStarted, "s", "new", "")
	appendForCleanup(t, s, TurnCompleted, "s", "new", "")
	refs, err := s.UnfinishedTurns(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 || refs[0].TurnID != "old" {
		t.Fatalf("unfinished = %+v, want old", refs)
	}
}
