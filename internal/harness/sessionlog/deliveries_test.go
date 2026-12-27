package sessionlog

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// H7.3e-1a: a sub-agent's deliveries are kept, read back by turn and by
// session, and change no status.
func TestDeliveriesAreKeptAndReadBack(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "events.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	add := func(session, turn, item string, typ Type, payload string) {
		t.Helper()
		if _, err := s.Append(ctx, Event{SessionID: session, TurnID: turn, ItemID: item, Type: typ, Payload: json.RawMessage(payload)}); err != nil {
			t.Fatal(err)
		}
	}
	add("a", "t1", "", TurnStarted, `{}`)
	add("a", "t1", "ntc_1", UserNotice, `{"id":"ntc_1","source":{"kind":"agent","id":"coder","name":"Coder"}}`)
	add("a", "t1", "", AssistantMessage, `{"content":"x"}`)
	add("a", "t1", "snt_1", UserFile, `{"id":"snt_1"}`)
	add("a", "t2", "", TurnStarted, `{}`)
	add("a", "t2", "uar_1", UserArtifact, `{"id":"uar_1"}`)
	add("b", "t1", "ntc_2", UserNotice, `{"id":"ntc_2"}`)
	before, err := s.ReadProjection(ctx, "a")
	if err != nil || before.Status != "running" || before.ActiveTurnID != "t2" || before.PendingApprovals != 0 {
		t.Fatalf("projection %+v (%v)", before, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// Opened again: the index is there already, the events are as they were.
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	turn, err := s.TurnDeliveries(ctx, "a", "t1")
	if err != nil || len(turn) != 2 || turn[0].ItemID != "ntc_1" || turn[1].ItemID != "snt_1" || !strings.Contains(string(turn[0].Payload), `"name":"Coder"`) {
		t.Fatalf("turn %+v (%v)", turn, err)
	}
	if last, found, err := s.LastDelivery(ctx, "a"); err != nil || !found || last.ItemID != "uar_1" || last.Type != UserArtifact {
		t.Fatalf("last %+v %v (%v)", last, found, err)
	}
	if _, found, err := s.LastDelivery(ctx, "nobody"); err != nil || found {
		t.Fatalf("a session without any: %v (%v)", found, err)
	}
	all, err := s.After(ctx, "a", 0, 100)
	if err != nil || len(all) != 6 {
		t.Fatalf("replay %+v (%v)", all, err)
	}
	if p, err := Project(all); err != nil || p.Status != "running" || p.ActiveTurnID != "t2" {
		t.Fatalf("projected %+v (%v)", p, err)
	}

	for _, q := range []struct {
		clause, index string
		args          []any
	}{
		{lastDeliveryClause, "INDEX idx_session_events_deliveries (session_id=?)", []any{"a"}},
		{turnDeliveriesClause, "INDEX idx_session_events_turn_deliveries (session_id=? AND turn_id=?)", []any{"a", "t1", TurnDeliveriesMax}},
	} {
		if plan := queryPlan(t, s, q.clause, q.args...); !strings.Contains(plan, q.index) || strings.Contains(plan, "TEMP B-TREE") {
			t.Fatalf("plan %s", plan)
		}
	}
}

func queryPlan(t *testing.T, s *Store, clause string, args ...any) string {
	t.Helper()
	rows, err := s.db.QueryContext(context.Background(), `EXPLAIN QUERY PLAN SELECT payload FROM session_events `+clause, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	plan := ""
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan += detail + "\n"
	}
	return plan
}

// H7.3e-1a fix 1: a turn's deliveries are read up to a bound, the first ones.
func TestTurnDeliveriesAreBounded(t *testing.T) {
	ctx := context.Background()
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for i := range TurnDeliveriesMax + 6 {
		if _, err := s.Append(ctx, Event{SessionID: "a", TurnID: "t1", ItemID: fmt.Sprint(i), Type: UserNotice, Payload: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	turn, err := s.TurnDeliveries(ctx, "a", "t1")
	if err != nil || len(turn) != 64 || turn[0].ItemID != "0" || turn[63].ItemID != "63" {
		t.Fatalf("%d read (%v)", len(turn), err)
	}
}

// What opening a log from before the delivery indexes costs: a measurement, not
// a check, so it runs only when asked for (AMADEUS_MEASURE=1).
func TestMeasureOpenBuildsTheDeliveryIndexes(t *testing.T) {
	if os.Getenv("AMADEUS_MEASURE") == "" {
		t.Skip("AMADEUS_MEASURE is not set")
	}
	const total = 500_000
	path := filepath.Join(t.TempDir(), "events.db")
	open := func() (*Store, time.Duration) {
		t.Helper()
		start := time.Now()
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return s, time.Since(start)
	}
	s, _ := open()
	if _, err := s.db.Exec(`WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i + 1 < ?)
		INSERT INTO session_events (event_id, actor_kind, origin, session_id, seq, turn_id, item_id, type, payload, created_at)
		SELECT 'e' || i, 'agent', '{}', 's' || (i / 1000), i % 1000 + 1, 't' || (i / 50), 'i' || i,
			CASE WHEN i % 100 = 0 THEN 'user_notice' ELSE 'assistant.message' END,
			'{"content":"' || hex(zeroblob(256)) || '"}', '2026-12-10T00:00:00Z' FROM n`, total); err != nil {
		t.Fatal(err)
	}
	for _, index := range []string{"idx_session_events_deliveries", "idx_session_events_turn_deliveries"} {
		if _, err := s.db.Exec(`DROP INDEX ` + index); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, first := open()
	_ = s.Close()
	s, again := open()
	_ = s.Close()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d events, %d MB: first open %s (both indexes built), next %s", total, info.Size()>>20, first, again)
}
