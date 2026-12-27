package requestlog

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"amadeus/internal/harness"
)

func columns(t *testing.T, db *sql.DB, table string) map[string]bool {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out[n] = true
	}
	return out
}

// A requests.db written before H2.1b has no adapter column. It must open,
// keep every old request readable and exact, and take new requests that do
// carry an adapter.
func TestPreAdapterFileOpensAndMigrates(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "requests.db")

	// Build a real pre-H2.1b file: write two requests, then remove the
	// column, which leaves exactly the old table shape with old rows in it.
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	old1, old2 := baseRequest(conversation(1)), baseRequest(conversation(2))
	record(t, s, "s1", 1, old1)
	id2 := record(t, s, "s1", 2, old2)
	if err := s.RecordResponse(ctx, id2, harness.ResponseRecord{OK: true, Result: harness.ProviderResult{StopReason: harness.StopEndTurn}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE requests DROP COLUMN adapter`); err != nil {
		t.Fatalf("drop column: %v", err)
	}
	if columns(t, s.db, "requests")["adapter"] {
		t.Fatal("setup: adapter column still present")
	}
	s.Close()

	s, err = Open(path)
	if err != nil {
		t.Fatalf("Open old file: %v", err)
	}
	defer s.Close()
	if !columns(t, s.db, "requests")["adapter"] {
		t.Fatal("migration did not add the adapter column")
	}

	// Old rows: readable, exact, adapter empty.
	for seq, want := range map[int64]harness.ProviderRequest{1: old1, 2: old2} {
		got, err := s.Reconstruct(ctx, "s1", seq)
		if err != nil {
			t.Fatalf("Reconstruct old %d: %v", seq, err)
		}
		assertExact(t, "old request", got, want)
		if a, err := s.Adapter(ctx, "s1", seq); err != nil || a != "" {
			t.Fatalf("Adapter(old %d) = %q, %v; want empty", seq, a, err)
		}
	}

	// A new request after the migration records its adapter and still
	// extends the old chain as a delta.
	next := baseRequest(conversation(3))
	if _, err := s.RecordRequest(ctx, harness.RequestRecord{SessionID: "s1", TurnSeq: 3, Adapter: "openai-responses", Request: next}); err != nil {
		t.Fatalf("RecordRequest after migration: %v", err)
	}
	got, err := s.Reconstruct(ctx, "s1", 3)
	if err != nil {
		t.Fatal(err)
	}
	assertExact(t, "new request", got, next)
	list, err := s.List(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].Adapter != "" || list[1].Adapter != "" || list[2].Adapter != "openai-responses" {
		t.Fatalf("List adapters = %q %q %q", list[0].Adapter, list[1].Adapter, list[2].Adapter)
	}
	if !list[1].HasResponse {
		t.Fatal("old response lost")
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM requests WHERE id = (SELECT id FROM requests WHERE seq = 3) AND parent_id != ''`); n != 1 {
		t.Fatal("new request did not reuse the old chain")
	}

	// Opening a migrated file again is a no-op.
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatalf("reopen migrated file: %v", err)
	}
	if a, err := s.Adapter(ctx, "s1", 3); err != nil || a != "openai-responses" {
		t.Fatalf("Adapter after reopen = %q, %v", a, err)
	}
}

func TestAdapterNameRoundTrips(t *testing.T) {
	s := openMem(t)
	ctx := context.Background()
	for i, name := range []string{"anthropic-messages", harness.UnknownProvider, ""} {
		if _, err := s.RecordRequest(ctx, harness.RequestRecord{SessionID: "s", TurnSeq: i + 1, Adapter: name, Request: baseRequest(conversation(i + 1))}); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Adapter(ctx, "s", int64(i+1)); err != nil || got != name {
			t.Fatalf("Adapter(%d) = %q, %v; want %q", i+1, got, err, name)
		}
	}
	if _, err := s.Adapter(ctx, "s", 9); err == nil {
		t.Fatal("Adapter of a missing request succeeded")
	}
}
