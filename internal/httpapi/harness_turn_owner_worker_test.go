package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/conversation"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"

	_ "modernc.org/sqlite"
)

// Before turn ids were held per command, two queued commands could carry one
// turn id. The worker must ask who owns the turn before anything it does can
// write under that id or decide from the turn's state: the command that
// started the turn first owns it; the other ends permanently and writes
// nothing. These tests build that old state with raw SQL (enqueue now refuses
// it) and run the real worker.

// useLegacyEventLog moves the fixture onto a file-backed event log and opens
// a second, raw connection to the same file.
func useLegacyEventLog(t *testing.T, f *harnessFixture) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "events.db")
	store, err := sessionlog.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	f.events, f.deps.Events = store, store
	if f.deps.Engine != nil && f.deps.Engine.RoomDispatcher != nil {
		f.deps.Engine.RoomDispatcher = NewRoomDispatcher(store)
	}
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return raw
}

// startTurnAs starts turn under commandID the way the worker does
// (dispatchHarnessTurn): its receipt, turn.started and user.message.
func startTurnAs(t *testing.T, f *harnessFixture, body string) {
	t.Helper()
	var req harnessStreamRequest
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatal(err)
	}
	if _, err := dispatchHarnessTurn(context.Background(), f.events, "turn.start", req); err != nil {
		t.Fatal(err)
	}
}

// insertLegacyCommand writes a queued turn.start straight into the inbox,
// skipping the turn-owner check enqueue applies today.
func insertLegacyCommand(t *testing.T, raw *sql.DB, commandID, sessionID, transport, body string) {
	t.Helper()
	now := time.Now().UTC()
	if _, err := raw.Exec(`INSERT INTO command_inbox(
		command_id, session_id, command_type, fingerprint, actor_kind, actor_id,
		origin, payload, available_at_ns, created_at, updated_at
	) VALUES (?, ?, 'turn.start', 'legacy', 'client', '', ?, ?, ?, ?, ?)`,
		commandID, sessionID, []byte(fmt.Sprintf(`{"transport":%q}`, transport)), []byte(body),
		now.UnixNano(), now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
}

// enqueueAs queues the turn's owner through the normal path.
func enqueueAs(t *testing.T, f *harnessFixture, commandID, sessionID, transport, body string) {
	t.Helper()
	if _, err := f.events.Enqueue(context.Background(), sessionlog.Command{
		ID: commandID, SessionID: sessionID, Type: "turn.start", ActorKind: sessionlog.ActorClient,
		Origin: json.RawMessage(fmt.Sprintf(`{"transport":%q}`, transport)), Payload: json.RawMessage(body),
	}, time.Time{}); err != nil {
		t.Fatal(err)
	}
}

func inboxAttempts(t *testing.T, raw *sql.DB, commandID string) (int, string) {
	t.Helper()
	var attempts int
	var lastError string
	if err := raw.QueryRow(`SELECT attempts, last_error FROM command_inbox WHERE command_id = ?`,
		commandID).Scan(&attempts, &lastError); err != nil {
		t.Fatal(err)
	}
	return attempts, lastError
}

// closedRoomSession opens a room for pilot and closes it, so a room
// command for its session reaches the worker's closed-room branch.
func closedRoomSession(t *testing.T, f *harnessFixture, roomID string) string {
	t.Helper()
	ctx := context.Background()
	sessionID := room.SessionIDFor(roomID, "pilot")
	if _, err := f.deps.Engine.Room.CreateRoom(ctx, roomID, "pilot", sessionID, f.workDir, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := f.deps.Engine.Room.CloseRoom(ctx, roomID, room.CallerUser, ""); err != nil {
		t.Fatal(err)
	}
	return sessionID
}

func roomTurnBody(f *harnessFixture, session, commandID, turnID, prompt string) string {
	return fmt.Sprintf(`{"prompt":%q,"session_id":%q,"command_id":%q,"turn_id":%q,"agent_id":"pilot","workdir":%q}`,
		prompt, session, commandID, turnID, f.workDir)
}

// waitingApproval leaves turnID of sessionID waiting on an approval: its
// durable approval.asked and the paused session on disk.
func waitingApproval(t *testing.T, f *harnessFixture, sessionID, turnID, approvalID string) {
	t.Helper()
	call := tools.Call{ID: "c1", Name: "Write", Input: json.RawMessage(`{"path":"a.txt","content":"x"}`)}
	req := approval.Classify(call)
	req.ID, req.SessionID = approvalID, sessionID
	if _, err := f.events.Append(context.Background(), sessionlog.Event{
		SessionID: sessionID, TurnID: turnID, ItemID: approvalID,
		Type: sessionlog.ApprovalAsked, Payload: mustJSON(approvalEvent(req)),
	}); err != nil {
		t.Fatal(err)
	}
	savePausedWriteSession(t, f, sessionID, approvalID, "x")
}

func wantNoConversation(t *testing.T, f *harnessFixture, sessionID string) {
	t.Helper()
	if messages, err := f.conversations.Load(sessionID); !errors.Is(err, conversation.ErrNotFound) {
		t.Fatalf("conversation = %+v, %v; want none", messages, err)
	}
}

func TestQueuedNonOwnerInAClosedRoomWritesNothingAndFailsPermanently(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{}).start(t), (&fakeOllama{}).start(t))
	raw := useLegacyEventLog(t, f)
	session := closedRoomSession(t, f, "room-legacy-a")
	startTurnAs(t, f, roomTurnBody(f, session, "cmd-owner", "turn-x", "bir"))
	insertLegacyCommand(t, raw, "cmd-other", session, "room", roomTurnBody(f, session, "cmd-other", "turn-x", "iki"))
	before := eventTypes(t, f, session)

	stop := startWorkerAttempts(t, f, 3)
	defer stop()
	waitInboxStatus(t, f, "cmd-other", "failed")

	if got := eventTypes(t, f, session); len(got) != len(before) || countOf(got, "turn.failed") != 0 {
		t.Fatalf("events %v -> %v", before, got)
	}
	if attempts, lastError := inboxAttempts(t, raw, "cmd-other"); attempts != 1 {
		t.Fatalf("attempts = %d (%s), want 1", attempts, lastError)
	}
	wantNoConversation(t, f, session)
}

func TestQueuedOwnerInAClosedRoomStillEndsItsTurn(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{}).start(t), (&fakeOllama{}).start(t))
	raw := useLegacyEventLog(t, f)
	session := closedRoomSession(t, f, "room-legacy-c")
	body := roomTurnBody(f, session, "cmd-owner", "turn-x", "bir")
	startTurnAs(t, f, body)
	enqueueAs(t, f, "cmd-owner", session, "room", body)
	insertLegacyCommand(t, raw, "cmd-other", session, "room", roomTurnBody(f, session, "cmd-other", "turn-x", "iki"))

	stop := startWorkerAttempts(t, f, 3)
	defer stop()
	waitInboxStatus(t, f, "cmd-owner", "failed")
	waitInboxStatus(t, f, "cmd-other", "failed")

	events, err := f.events.After(context.Background(), session, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	failed := 0
	for _, ev := range events {
		if ev.Type == sessionlog.TurnFailed {
			failed++
			if ev.TurnID != "turn-x" {
				t.Fatalf("turn.failed under %q", ev.TurnID)
			}
		}
	}
	if failed != 1 {
		t.Fatalf("turn.failed = %d, want 1 (the owner's): %v", failed, eventTypes(t, f, session))
	}
	if attempts, _ := inboxAttempts(t, raw, "cmd-owner"); attempts != 1 {
		t.Fatalf("owner attempts = %d, want 1", attempts)
	}
}

func TestQueuedNonOwnerOfATurnWaitingApprovalIsNotASuccess(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))
	raw := useLegacyEventLog(t, f)
	const session = "s-legacy-b"
	startTurnAs(t, f, turnBody(f, session, "cmd-owner", "turn-x", "bir"))
	waitingApproval(t, f, session, "turn-x", "ap-legacy")
	insertLegacyCommand(t, raw, "cmd-other", session, "http", turnBody(f, session, "cmd-other", "turn-x", "iki"))
	before := eventTypes(t, f, session)

	stop := startWorkerAttempts(t, f, 3)
	defer stop()
	waitInboxStatus(t, f, "cmd-other", "failed")

	if got := eventTypes(t, f, session); len(got) != len(before) {
		t.Fatalf("events %v -> %v", before, got)
	}
	if attempts, lastError := inboxAttempts(t, raw, "cmd-other"); attempts != 1 {
		t.Fatalf("attempts = %d (%s), want 1", attempts, lastError)
	}
	if _, err := f.pending.Load(session); err != nil {
		t.Fatalf("paused session gone: %v", err)
	}
	wantNoConversation(t, f, session)
}

func TestQueuedOwnerOfATurnWaitingApprovalStillWaits(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))
	raw := useLegacyEventLog(t, f)
	const session = "s-legacy-owner"
	body := turnBody(f, session, "cmd-owner", "turn-x", "bir")
	startTurnAs(t, f, body)
	waitingApproval(t, f, session, "turn-x", "ap-owner")
	enqueueAs(t, f, "cmd-owner", session, "http", body)
	insertLegacyCommand(t, raw, "cmd-other", session, "http", turnBody(f, session, "cmd-other", "turn-x", "iki"))
	before := eventTypes(t, f, session)

	stop := startWorkerAttempts(t, f, 3)
	defer stop()
	waitInboxStatus(t, f, "cmd-owner", "completed")
	waitInboxStatus(t, f, "cmd-other", "failed")

	if got := eventTypes(t, f, session); len(got) != len(before) {
		t.Fatalf("events %v -> %v", before, got)
	}
	if _, err := f.pending.Load(session); err != nil {
		t.Fatalf("paused session gone: %v", err)
	}
}
