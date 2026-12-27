package sessionlog

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Reproduce pre-OA-08 storage: a terminal event and projection without closure
// events. Going through Append with the terminal type would repair the fixture.
func legacyTerminal(t *testing.T, s *Store, session, turn string, typ Type) {
	t.Helper()
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	e := normalizeEvent(Event{SessionID: session, TurnID: turn, Type: AssistantMessage})
	if err := appendEvent(ctx, tx, &e); err != nil {
		t.Fatal(err)
	}
	e.Type = typ
	if _, err := tx.ExecContext(ctx, `UPDATE session_events SET type = ? WHERE event_id = ?`, typ, e.EventID); err != nil {
		t.Fatal(err)
	}
	if err := applyProjection(ctx, tx, e); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func repairFixture(t *testing.T) (string, *Store) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "events.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for _, typ := range []Type{TurnCompleted, TurnInterrupted, TurnFailed} {
		session := string(typ)
		appendForCleanup(t, s, TurnStarted, session, "old-turn", "")
		appendForCleanup(t, s, ApprovalAsked, session, "old-turn", "a")
		appendForCleanup(t, s, ApprovalAsked, session, "old-turn", "b")
		legacyTerminal(t, s, session, "old-turn", typ)
	}
	appendForCleanup(t, s, TurnStarted, string(TurnCompleted), "new-turn", "")
	appendForCleanup(t, s, ApprovalAsked, string(TurnCompleted), "new-turn", "still-live")
	appendForCleanup(t, s, TurnStarted, "restartable", "paused", "")
	appendForCleanup(t, s, ApprovalAsked, "restartable", "paused", "resume-me")
	return path, s
}

func TestRepairStaleApprovalsPreviewApplyAndRepeat(t *testing.T) {
	path, s := repairFixture(t)
	before := cleanupProjection(t, s, string(TurnCompleted))
	preview, err := RepairStaleApprovals(context.Background(), path, false)
	if err != nil || len(preview) != 6 {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	if got := cleanupProjection(t, s, string(TurnCompleted)); got != before {
		t.Fatalf("preview wrote state: %+v", got)
	}
	closed, err := RepairStaleApprovals(context.Background(), path, true)
	if err != nil || len(closed) != 6 {
		t.Fatalf("apply=%+v err=%v", closed, err)
	}
	for _, e := range closed {
		if e.Seq == 0 || e.GlobalSeq == 0 || e.CausationEventID == "" || e.ActorKind != ActorServer {
			t.Fatalf("closure metadata=%+v", e)
		}
	}
	assertRepairedState(t, s)
	again, err := RepairStaleApprovals(context.Background(), path, true)
	if err != nil || len(again) != 0 {
		t.Fatalf("repeat=%+v err=%v", again, err)
	}
	assertRepairedState(t, s)
}

func assertRepairedState(t *testing.T, s *Store) {
	t.Helper()
	for _, status := range []string{"interrupted", "failed"} {
		p := cleanupProjection(t, s, "turn."+status)
		if p.Status != status || p.ActiveTurnID != "" || p.PendingApprovals != 0 {
			t.Fatalf("repair resurrected terminal session: %+v", p)
		}
	}
	if p := cleanupProjection(t, s, string(TurnCompleted)); p.PendingApprovals != 1 || p.ActiveTurnID != "new-turn" || p.Status != "waiting_approval" {
		t.Fatalf("repair touched later live turn: %+v", p)
	}
	if p := cleanupProjection(t, s, "restartable"); p.PendingApprovals != 1 || p.ActiveTurnID != "paused" {
		t.Fatalf("repair touched restartable approval: %+v", p)
	}
}

func TestRepairStaleApprovalsRollsBackAllSessions(t *testing.T) {
	path, s := repairFixture(t)
	_, err := s.db.Exec(`CREATE TRIGGER fail_repair BEFORE INSERT ON session_events
		WHEN NEW.type = 'approval.decided' AND NEW.session_id = 'turn.failed'
		BEGIN SELECT RAISE(ABORT, 'repair write failed'); END`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RepairStaleApprovals(context.Background(), path, true); err == nil {
		t.Fatal("expected repair insertion failure")
	}
	preview, err := RepairStaleApprovals(context.Background(), path, false)
	if err != nil || len(preview) != 6 {
		t.Fatalf("repair partially committed: remaining=%d err=%v", len(preview), err)
	}
	for _, typ := range []Type{TurnCompleted, TurnInterrupted, TurnFailed} {
		cleanupProjection(t, s, string(typ))
	}
}

func TestRepairDoesNotCreateMissingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.db")
	for _, apply := range []bool{false, true} {
		if _, err := RepairStaleApprovals(context.Background(), path, apply); err == nil {
			t.Fatal("expected missing database error")
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("repair created database: %v", err)
	}
}
