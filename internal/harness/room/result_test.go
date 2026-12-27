package room

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testSchema = `{"properties":{"summary":{"type":"string"}},"required":["summary"],"type":"object"}`

// resultRoom opens a subagent room owned by "boss" with "worker" invited.
func resultRoom(t *testing.T, store *Store) (roomID, workerSession string) {
	t.Helper()
	ctx := context.Background()
	roomID = "rm-result"
	if _, err := store.CreateRoom(ctx, roomID, "boss", "chat-1", t.TempDir(), 0, 0); err != nil {
		t.Fatal(err)
	}
	workerSession = SessionIDFor(roomID, "worker")
	if _, err := store.Invite(ctx, roomID, "worker", workerSession, "do it"); err != nil {
		t.Fatal(err)
	}
	return roomID, workerSession
}

func TestResultLifecycleOK(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	roomID, session := resultRoom(t, store)

	if err := store.DeclareResult(ctx, roomID, "worker", testSchema, "task-1"); err != nil {
		t.Fatal(err)
	}
	got, found, err := store.ResultForSession(ctx, session)
	if err != nil || !found {
		t.Fatalf("ResultForSession: %v %v", found, err)
	}
	if got.Status != ResultPending || got.Schema != testSchema || got.RoomID != roomID || got.AgentID != "worker" {
		t.Fatalf("pending row = %+v", got)
	}
	if _, found, _ := store.ResultForSession(ctx, "chat-1"); found {
		t.Fatal("the room owner's own session must not own a result row")
	}

	changed := store.ResultsChanged()
	msg, err := store.CompleteResult(ctx, roomID, "worker", json.RawMessage(`{"summary":"done"}`))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	case <-time.After(time.Second):
		t.Fatal("ResultsChanged did not fire on completion")
	}
	if msg.Type != MessageTypeResult || msg.AgentID != "worker" || !strings.Contains(msg.Content, `{"summary":"done"}`) {
		t.Fatalf("result message = %+v", msg)
	}
	got, _, _ = store.ResultFor(ctx, roomID, "worker")
	if got.Status != ResultOK || string(got.Value) != `{"summary":"done"}` {
		t.Fatalf("ok row = %+v", got)
	}
	if _, err := store.CompleteResult(ctx, roomID, "worker", json.RawMessage(`{"summary":"again"}`)); !errors.Is(err, ErrResultClosed) {
		t.Fatalf("second completion error = %v, want ErrResultClosed", err)
	}

	// The room's own transcript carries it as a typed message, and the main
	// chat's polling (ParticipantMessages) sees it too.
	all, err := store.Messages(ctx, roomID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var seen bool
	for _, m := range all {
		if m.Type == MessageTypeResult {
			seen = true
		}
	}
	if !seen {
		t.Fatal("no result message in the transcript")
	}
	polled, err := store.ParticipantMessages(ctx, roomID, 0, "boss", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(polled) != 1 || polled[0].Type != MessageTypeResult {
		t.Fatalf("polling saw %+v, want the one result message", polled)
	}
	if max, err := store.MaxDeliverableSeq(ctx, roomID, "boss"); err != nil || max != polled[0].Seq {
		t.Fatalf("MaxDeliverableSeq = %d (%v), want %d", max, err, polled[0].Seq)
	}
	// A result is not chat: it never becomes the agent's "last message".
	summaries, _ := store.AgentSummaries(ctx, roomID)
	if summaries["worker"].LastMessage != "" {
		t.Fatalf("last_message = %q, a result must not count as one", summaries["worker"].LastMessage)
	}
}

func TestDeclareResultRules(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	roomID, _ := resultRoom(t, store)

	if err := store.DeclareResult(ctx, roomID, "worker", testSchema, "t1"); err != nil {
		t.Fatal(err)
	}
	// The same invite again is harmless.
	if err := store.DeclareResult(ctx, roomID, "worker", testSchema, "t1"); err != nil {
		t.Fatalf("idempotent declare: %v", err)
	}
	other := `{"properties":{"x":{"type":"string"}},"type":"object"}`
	if err := store.DeclareResult(ctx, roomID, "worker", other, "t1"); !errors.Is(err, ErrResultSchemaDiffers) {
		t.Fatalf("different schema, same invite: %v", err)
	}
	if err := store.DeclareResult(ctx, roomID, "worker", testSchema, "t2"); !errors.Is(err, ErrResultPending) {
		t.Fatalf("new task while the result is pending: %v", err)
	}
	// Once it is finished a new invite starts a new result: one invite, one result.
	if _, err := store.CompleteResult(ctx, roomID, "worker", json.RawMessage(`{"summary":"a"}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.DeclareResult(ctx, roomID, "worker", other, "t2"); err != nil {
		t.Fatalf("re-declare after finish: %v", err)
	}
	got, _, _ := store.ResultFor(ctx, roomID, "worker")
	if got.Status != ResultPending || got.Schema != other || got.TaskHash != "t2" || len(got.Value) != 0 || got.Invalid != 0 || got.Reminders != 0 {
		t.Fatalf("reset row = %+v", got)
	}
}

func TestRejectResultFailsOnTheSecondInvalidCall(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	roomID, _ := resultRoom(t, store)
	if err := store.DeclareResult(ctx, roomID, "worker", testSchema, "t1"); err != nil {
		t.Fatal(err)
	}
	failed, count, err := store.RejectResult(ctx, roomID, "worker", `{"summary":1}`, "$.summary: expected string, got integer", 2)
	if err != nil || failed || count != 1 {
		t.Fatalf("first rejection = %v %d %v", failed, count, err)
	}
	if row, _, _ := store.ResultFor(ctx, roomID, "worker"); row.Status != ResultPending || row.Invalid != 1 {
		t.Fatalf("after the first rejection: %+v", row)
	}
	partial := `{"summary":` + strings.Repeat("9", 40<<10) + `}`
	failed, count, err = store.RejectResult(ctx, roomID, "worker", partial, "$.summary: expected string, got integer", 2)
	if err != nil || !failed || count != 2 {
		t.Fatalf("second rejection = %v %d %v", failed, count, err)
	}
	row, _, _ := store.ResultFor(ctx, roomID, "worker")
	if row.Status != ResultFailed || !strings.Contains(row.Error, "expected string") {
		t.Fatalf("failed row = %+v", row)
	}
	if len(row.Partial) > MaxPartialBytes || len(row.Partial) < MaxPartialBytes-4 {
		t.Fatalf("partial must be cut to 16 KiB, is %d bytes", len(row.Partial))
	}
	if _, err := store.CompleteResult(ctx, roomID, "worker", json.RawMessage(`{"summary":"late"}`)); !errors.Is(err, ErrResultClosed) {
		t.Fatalf("completing a failed result: %v", err)
	}
	msgs, _ := store.Messages(ctx, roomID, 0, 0)
	last := msgs[len(msgs)-1]
	if last.Type != MessageTypeResult || !strings.Contains(last.Content, "Sonuç alınamadı") {
		t.Fatalf("a failed result is still announced in the room: %+v", last)
	}
}

func TestFailResultAndReminderClaim(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	roomID, _ := resultRoom(t, store)
	if err := store.DeclareResult(ctx, roomID, "worker", testSchema, "t1"); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.ClaimReminder(ctx, roomID, "worker"); err != nil || !ok {
		t.Fatalf("first claim = %v %v", ok, err)
	}
	if ok, err := store.ClaimReminder(ctx, roomID, "worker"); err != nil || ok {
		t.Fatalf("a reminder is sent at most once, second claim = %v %v", ok, err)
	}
	if changed, err := store.FailResult(ctx, roomID, "worker", "no result returned", "last words"); err != nil || !changed {
		t.Fatalf("FailResult = %v %v", changed, err)
	}
	if changed, _ := store.FailResult(ctx, roomID, "worker", "again", ""); changed {
		t.Fatal("a closed result cannot fail again")
	}
	row, _, _ := store.ResultFor(ctx, roomID, "worker")
	if row.Status != ResultFailed || row.Error != "no result returned" || row.Partial != "last words" || row.Reminders != 1 {
		t.Fatalf("row = %+v", row)
	}
	if ok, _ := store.ClaimReminder(ctx, roomID, "worker"); ok {
		t.Fatal("no reminder for a closed result")
	}
}

func TestCompleteResultNeedsAnOpenRoomAndADeclaration(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	roomID, _ := resultRoom(t, store)
	if _, err := store.CompleteResult(ctx, roomID, "worker", json.RawMessage(`{}`)); !errors.Is(err, ErrResultNotDeclared) {
		t.Fatalf("no declaration: %v", err)
	}
	if err := store.DeclareResult(ctx, roomID, "worker", testSchema, "t1"); err != nil {
		t.Fatal(err)
	}
	if err := store.CloseRoom(ctx, roomID, "boss", "stop"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteResult(ctx, roomID, "worker", json.RawMessage(`{"summary":"x"}`)); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("closed room: %v", err)
	}
}

func TestResultSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "rooms.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	roomID, session := resultRoom(t, store)
	if err := store.DeclareResult(ctx, roomID, "worker", testSchema, "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteResult(ctx, roomID, "worker", json.RawMessage(`{"summary":"kalıcı"}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	row, found, err := reopened.ResultForSession(ctx, session)
	if err != nil || !found || row.Status != ResultOK || string(row.Value) != `{"summary":"kalıcı"}` || row.Schema != testSchema {
		t.Fatalf("after reopen: %+v %v %v", row, found, err)
	}
}

// A database written before room_results existed (and before the kind, origin,
// turn_id and delivery columns) opens, keeps every old row, and then takes a
// result.
func TestResultMigrationFromOldDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old-rooms.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		`CREATE TABLE rooms (
			id TEXT PRIMARY KEY, created_by_agent_id TEXT NOT NULL, work_dir TEXT NOT NULL,
			status TEXT NOT NULL, close_reason TEXT NOT NULL DEFAULT '', max_turns INTEGER NOT NULL,
			max_cost_usd REAL NOT NULL, total_turns INTEGER NOT NULL DEFAULT 0,
			total_cost_usd REAL NOT NULL DEFAULT 0, created_at TEXT NOT NULL, closed_at TEXT)`,
		`CREATE TABLE room_participants (room_id TEXT NOT NULL, agent_id TEXT NOT NULL, session_id TEXT NOT NULL, joined_at TEXT NOT NULL, left_at TEXT, PRIMARY KEY(room_id, agent_id))`,
		`CREATE TABLE room_messages (room_id TEXT NOT NULL, seq INTEGER NOT NULL, agent_id TEXT NOT NULL, type TEXT NOT NULL, content TEXT NOT NULL, mentions TEXT NOT NULL DEFAULT '[]', created_at TEXT NOT NULL, PRIMARY KEY(room_id, seq))`,
		`CREATE TABLE session_approval_modes (session_id TEXT PRIMARY KEY, mode TEXT NOT NULL, updated_at TEXT NOT NULL)`,
		`INSERT INTO rooms (id, created_by_agent_id, work_dir, status, close_reason, max_turns, max_cost_usd, total_turns, total_cost_usd, created_at, closed_at) VALUES
			('rm-old-open', 'amadeus', '/work/a', 'open', '', 0, 0, 3, 0.42, '2026-11-01T10:00:00Z', NULL),
			('rm-old-done', 'amadeus', '/work/b', 'hard_closed', 'manual', 40, 3, 7, 1.5, '2026-10-01T10:00:00Z', '2026-10-01T11:00:00Z')`,
		`INSERT INTO room_participants (room_id, agent_id, session_id, joined_at, left_at) VALUES
			('rm-old-open', 'amadeus', 'chat-7', '2026-11-01T10:00:00Z', NULL),
			('rm-old-open', 'coder', 'rm-old-open.coder', '2026-11-01T10:00:01Z', NULL),
			('rm-old-done', 'amadeus', 'chat-3', '2026-10-01T10:00:00Z', '2026-10-01T11:00:00Z')`,
		`INSERT INTO room_messages (room_id, seq, agent_id, type, content, mentions, created_at) VALUES
			('rm-old-open', 1, 'amadeus', 'invite', 'fix the bug', '["coder"]', '2026-11-01T10:00:01Z'),
			('rm-old-open', 2, 'coder', 'message', 'on it', '[]', '2026-11-01T10:05:00Z'),
			('rm-old-open', 3, 'coder', 'message', 'çözüldü: ğüşiöç', '["amadeus"]', '2026-11-01T10:30:00Z'),
			('rm-old-done', 1, 'user', 'message', 'hello', '[]', '2026-10-01T10:00:00Z')`,
		`INSERT INTO session_approval_modes (session_id, mode, updated_at) VALUES ('chat-7', 'full_auto', '2026-11-01T10:00:00Z')`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(path)
	if err != nil {
		t.Fatalf("opening the old database: %v", err)
	}
	defer store.Close()
	rooms, err := store.ListRooms(ctx, 0)
	if err != nil || len(rooms) != 2 {
		t.Fatalf("rooms = %d (%v), want both old rooms", len(rooms), err)
	}
	msgs, err := store.Messages(ctx, "rm-old-open", 0, 0)
	if err != nil || len(msgs) != 3 || msgs[2].Content != "çözüldü: ğüşiöç" {
		t.Fatalf("old messages changed: %+v %v", msgs, err)
	}
	if mode, err := store.SessionApprovalMode(ctx, "chat-7"); err != nil || mode != "full_auto" {
		t.Fatalf("session table changed: %q %v", mode, err)
	}
	// An old room takes a declared result and keeps working.
	if err := store.DeclareResult(ctx, "rm-old-open", "coder", testSchema, "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteResult(ctx, "rm-old-open", "coder", json.RawMessage(`{"summary":"ok"}`)); err != nil {
		t.Fatal(err)
	}
	if row, found, _ := store.ResultForSession(ctx, "rm-old-open.coder"); !found || row.Status != ResultOK {
		t.Fatalf("row = %+v %v", row, found)
	}
	// And a second open of the migrated file is a no-op.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if row, found, _ := again.ResultFor(ctx, "rm-old-open", "coder"); !found || row.Status != ResultOK {
		t.Fatalf("second open lost the result: %+v", row)
	}
}

func TestParticipantForSession(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	roomID, session := resultRoom(t, store)
	p, found, err := store.ParticipantForSession(ctx, session)
	if err != nil || !found || p.RoomID != roomID || p.AgentID != "worker" {
		t.Fatalf("participant = %+v %v %v", p, found, err)
	}
	if _, found, _ := store.ParticipantForSession(ctx, "nope"); found {
		t.Fatal("unknown session found")
	}
}

func TestDeleteRoomDropsItsResults(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	roomID, _ := resultRoom(t, store)
	if err := store.DeclareResult(ctx, roomID, "worker", testSchema, "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteResult(ctx, roomID, "worker", json.RawMessage(`{"summary":"x"}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.CloseRoom(ctx, roomID, "boss", "done"); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteRoom(ctx, roomID); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := store.ResultFor(ctx, roomID, "worker"); found {
		t.Fatal("a deleted room keeps no result")
	}
}

// The same invite call played again (a replayed turn) must not reopen a result
// that is finished or in progress; a really new invite replaces the old one.
func TestDeclareResultReplayOfTheSameCallKeepsTheResult(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	roomID, _ := resultRoom(t, store)

	if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t1", "call-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteResult(ctx, roomID, "worker", json.RawMessage(`{"summary":"done"}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t1", "call-1"); err != nil {
		t.Fatalf("replay of the same call: %v", err)
	}
	row, _, _ := store.ResultFor(ctx, roomID, "worker")
	if row.Status != ResultOK || string(row.Value) != `{"summary":"done"}` {
		t.Fatalf("a replay reopened the finished result: %+v", row)
	}

	// A failed one stays failed for a replay too.
	if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t2", "call-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.FailResult(ctx, roomID, "worker", "no result returned", "p"); err != nil {
		t.Fatal(err)
	}
	if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t2", "call-2"); err != nil {
		t.Fatal(err)
	}
	if row, _, _ := store.ResultFor(ctx, roomID, "worker"); row.Status != ResultFailed {
		t.Fatalf("a replay reopened the failed result: %+v", row)
	}

	// A new call (new id, same agent, same room) replaces the earlier result.
	if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t3", "call-3"); err != nil {
		t.Fatal(err)
	}
	row, _, _ = store.ResultFor(ctx, roomID, "worker")
	if row.Status != ResultPending || row.Error != "" || row.Reminders != 0 {
		t.Fatalf("a new invite must open a fresh pending result: %+v", row)
	}
}

func TestReminderStatesAreClaimedThenSent(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	roomID, _ := resultRoom(t, store)
	if err := store.DeclareResult(ctx, roomID, "worker", testSchema, "t1"); err != nil {
		t.Fatal(err)
	}
	if sent, err := store.MarkReminderSent(ctx, roomID, "worker"); err != nil || sent {
		t.Fatalf("nothing is claimed yet, so nothing can be marked sent: %v %v", sent, err)
	}
	if ok, _ := store.ClaimReminder(ctx, roomID, "worker"); !ok {
		t.Fatal("first claim must win")
	}
	if row, _, _ := store.ResultFor(ctx, roomID, "worker"); row.Reminders != ReminderClaimed {
		t.Fatalf("claimed row = %+v", row)
	}
	if ok, _ := store.ClaimReminder(ctx, roomID, "worker"); ok {
		t.Fatal("a second claim must lose")
	}
	if sent, err := store.MarkReminderSent(ctx, roomID, "worker"); err != nil || !sent {
		t.Fatalf("mark sent: %v %v", sent, err)
	}
	if row, _, _ := store.ResultFor(ctx, roomID, "worker"); row.Reminders != ReminderSent {
		t.Fatalf("sent row = %+v", row)
	}
	pending, err := store.PendingResults(ctx)
	if err != nil || len(pending) != 1 || pending[0].AgentID != "worker" {
		t.Fatalf("PendingResults = %+v, %v", pending, err)
	}
}

// The table is created once, in its final shape: an invite call id is
// mandatory, so there is no "old row without one" to treat specially.
func TestResultTableRequiresAnInviteRef(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	roomID, _ := resultRoom(t, store)
	if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t1", ""); err == nil {
		t.Fatal("a declaration without an invite ref must be refused")
	}
	_, err := store.db.ExecContext(ctx, `INSERT INTO room_results (room_id, agent_id, schema, task_hash, status, invite_ref, created_at, updated_at)
		VALUES (?, 'worker', '{}', 'h', 'pending', '', 'x', 'x')`, roomID)
	if err == nil {
		t.Fatal("the table accepted an empty invite_ref")
	}
}

// The same call again with another schema or task is a caller bug that would
// otherwise pass as a replay: it is an error, the same call with the same
// content is a no-op, whatever state the result is in.
func TestDeclareResultSameRefDifferentContentIsAnError(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	roomID, _ := resultRoom(t, store)
	other := `{"type":"object","properties":{"x":{"type":"string"}}}`
	if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t1", "call-1"); err != nil {
		t.Fatal(err)
	}
	if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t1", "call-1"); err != nil {
		t.Fatalf("the same call with the same content must be a no-op: %v", err)
	}
	if err := store.DeclareResultFor(ctx, roomID, "worker", other, "t1", "call-1"); !errors.Is(err, ErrResultInviteRefReused) {
		t.Fatalf("same call, other schema = %v", err)
	}
	if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t2", "call-1"); !errors.Is(err, ErrResultInviteRefReused) {
		t.Fatalf("same call, other task = %v", err)
	}
	if _, err := store.CompleteResult(ctx, roomID, "worker", json.RawMessage(`{"summary":"ok"}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t1", "call-1"); err != nil {
		t.Fatalf("a replay after the result came must change nothing: %v", err)
	}
	if err := store.DeclareResultFor(ctx, roomID, "worker", other, "t1", "call-1"); !errors.Is(err, ErrResultInviteRefReused) {
		t.Fatalf("same call, other schema after the result = %v", err)
	}
	if row, _, _ := store.ResultFor(ctx, roomID, "worker"); row.Status != ResultOK {
		t.Fatalf("the replay reset the result: %+v", row)
	}
}

// An interrupted result is closed for good, and a new invite (a new call) may
// open the agent again: it is not "pending".
func TestInterruptedResultCanBeInvitedAgain(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	roomID, _ := resultRoom(t, store)
	if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t1", "call-1"); err != nil {
		t.Fatal(err)
	}
	changed, err := store.CloseResult(ctx, roomID, "worker", ResultInterrupted, "the turn was stopped", "half done")
	if err != nil || !changed {
		t.Fatalf("close: %v %v", changed, err)
	}
	row, _, _ := store.ResultFor(ctx, roomID, "worker")
	if row.Status != ResultInterrupted || row.Partial != "half done" {
		t.Fatalf("row = %+v", row)
	}
	if again, err := store.CloseResult(ctx, roomID, "worker", ResultFailed, "late", ""); err != nil || again {
		t.Fatalf("a closed result must stay as it is: %v %v", again, err)
	}
	if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t2", "call-2"); err != nil {
		t.Fatalf("a new invite after an interruption: %v", err)
	}
	if row, _, _ := store.ResultFor(ctx, roomID, "worker"); row.Status != ResultPending {
		t.Fatalf("row = %+v, want pending again", row)
	}
}

func TestCloseResultCanCloseAPendingResultAsClosed(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	roomID, _ := resultRoom(t, store)
	if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t1", "call-1"); err != nil {
		t.Fatal(err)
	}
	if changed, err := store.CloseResult(ctx, roomID, "worker", ResultClosed, "closed by the inviting agent", ""); err != nil || !changed {
		t.Fatalf("close: %v %v", changed, err)
	}
	// Once closed, a late interruption must not relabel it.
	if changed, err := store.CloseResult(ctx, roomID, "worker", ResultInterrupted, "late", ""); err != nil || changed {
		t.Fatalf("a closed row must stay closed: %v %v", changed, err)
	}
	row, _, _ := store.ResultFor(ctx, roomID, "worker")
	if row.Status != ResultClosed {
		t.Fatalf("row = %+v", row)
	}
	// A new invite opens it again, as after any closed result.
	if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t2", "call-2"); err != nil {
		t.Fatal(err)
	}
}

func TestResumeResultReopensAStoppedResultUnderTheSameInvite(t *testing.T) {
	ctx := context.Background()
	for _, status := range []string{ResultInterrupted, ResultFailed} {
		t.Run(status, func(t *testing.T) {
			store := newStore(t)
			roomID, _ := resultRoom(t, store)
			if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t1", "call-1"); err != nil {
				t.Fatal(err)
			}
			if _, _, err := store.RejectResult(ctx, roomID, "worker", `{"x":1}`, "bad", 5); err != nil {
				t.Fatal(err)
			}
			if _, err := store.ClaimReminder(ctx, roomID, "worker"); err != nil {
				t.Fatal(err)
			}
			if _, err := store.CloseResult(ctx, roomID, "worker", status, "stopped", "half"); err != nil {
				t.Fatal(err)
			}
			before, _, _ := store.ResultFor(ctx, roomID, "worker")
			changed := store.ResultsChanged()
			row, err := store.ResumeResult(ctx, roomID, "worker")
			if err != nil {
				t.Fatal(err)
			}
			if row.Status != ResultPending || row.Attempt != before.Attempt+1 || row.Reminders != ReminderNone ||
				row.Invalid != 0 || row.Error != "" || row.Partial != "" || row.InviteRef != "call-1" || row.Schema != testSchema || row.TaskHash != "t1" {
				t.Fatalf("resumed row = %+v (before %+v)", row, before)
			}
			select {
			case <-changed:
			case <-time.After(time.Second):
				t.Fatal("ResultsChanged did not fire on resume")
			}
			// The same invite call replayed leaves the resumed row alone.
			if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t1", "call-1"); err != nil {
				t.Fatal(err)
			}
			if again, _, _ := store.ResultFor(ctx, roomID, "worker"); again.Status != ResultPending || again.Attempt != row.Attempt {
				t.Fatalf("a replayed invite changed the resumed row: %+v", again)
			}
			// It can be finished now.
			if _, err := store.CompleteResult(ctx, roomID, "worker", json.RawMessage(`{"summary":"done"}`)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestResumeResultRefusesWhatIsNotStopped(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	roomID, _ := resultRoom(t, store)
	if _, err := store.ResumeResult(ctx, roomID, "worker"); !errors.Is(err, ErrResultNotDeclared) {
		t.Fatalf("no row: %v", err)
	}
	if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t1", "call-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteResult(ctx, roomID, "worker", json.RawMessage(`{"summary":"done"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResumeResult(ctx, roomID, "worker"); !errors.Is(err, ErrResultClosed) {
		t.Fatalf("ok row: %v", err)
	}
	if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t2", "call-2"); err != nil {
		t.Fatal(err)
	}
	// A pending row is not stopped: it is still owed, and a second resume
	// must not reopen what the first one reopened.
	if _, err := store.ResumeResult(ctx, roomID, "worker"); !errors.Is(err, ErrResultNotStopped) {
		t.Fatalf("pending row: %v", err)
	}
	if row, _, _ := store.ResultFor(ctx, roomID, "worker"); row.Attempt != 0 {
		t.Fatalf("a refused resume raised the attempt: %+v", row)
	}
	if _, err := store.CloseResult(ctx, roomID, "worker", ResultClosed, "closed", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResumeResult(ctx, roomID, "worker"); !errors.Is(err, ErrResultClosed) {
		t.Fatalf("closed row: %v", err)
	}
}

func TestResultAttemptColumnIsAddedToAnEarlierTable(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "rooms.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	roomID, _ := resultRoom(t, store)
	if err := store.DeclareResultFor(ctx, roomID, "worker", testSchema, "t1", "call-1"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	// Drop the column the way an H6.1a-era table lacks it.
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE room_results DROP COLUMN attempt`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	again, err := Open(path)
	if err != nil {
		t.Fatalf("opening a table without attempt: %v", err)
	}
	defer again.Close()
	row, found, _ := again.ResultFor(ctx, roomID, "worker")
	if !found || row.Attempt != 0 || row.Status != ResultPending {
		t.Fatalf("row = %+v %v", row, found)
	}
}
