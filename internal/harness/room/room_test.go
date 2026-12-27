package room

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func ptr(f float64) *float64 { return &f }

func TestGroupKindTitleAndUserInvite(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	created, err := store.CreateRoomWithKind(ctx, "group-1", "amadeus", "group-1.amadeus", t.TempDir(), 40, 3, KindGroup)
	if err != nil {
		t.Fatal(err)
	}
	if created.Kind != KindGroup {
		t.Fatalf("kind = %q, want %q", created.Kind, KindGroup)
	}
	if _, err := store.SystemMessage(ctx, created.ID, CallerUser, "group_created"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Post(ctx, created.ID, CallerUser, "  Yeni   grup için ilk görev  ", nil); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Get(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Title != "Yeni grup için ilk görev" {
		t.Fatalf("title = %q", loaded.Title)
	}

	if _, err := store.InviteUser(ctx, created.ID, "coder", SessionIDFor(created.ID, "coder")); err != nil {
		t.Fatal(err)
	}
	msgs, err := store.Messages(ctx, created.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	invite := msgs[len(msgs)-1]
	if invite.Type != MessageTypeInvite || invite.AgentID != CallerUser || !reflect.DeepEqual(invite.Mentions, []string{"coder"}) {
		t.Fatalf("invite message = %+v", invite)
	}
	if _, err := store.InviteUser(ctx, created.ID, "coder", SessionIDFor(created.ID, "coder")); err != ErrAlreadyParticipant {
		t.Fatalf("duplicate invite error = %v, want ErrAlreadyParticipant", err)
	}
	if err := store.CloseRoom(ctx, created.ID, CallerUser, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InviteUser(ctx, created.ID, "reviewer", SessionIDFor(created.ID, "reviewer")); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("closed invite error = %v, want ErrRoomClosed", err)
	}
}

func TestSystemMessageRejectsDeletedRoomWithoutWritingToTombstone(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, store, "deleted-room", "amadeus")
	if err := store.CloseRoom(ctx, "deleted-room", CallerUser, "finished"); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteRoom(ctx, "deleted-room"); err != nil {
		t.Fatal(err)
	}

	if _, err := store.SystemMessage(ctx, "deleted-room", CallerUser, "invite_dispatch_failed:coder"); !errors.Is(err, ErrRoomNotFound) {
		t.Fatalf("SystemMessage on deleted room = %v, want ErrRoomNotFound", err)
	}
	var messageCount int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM room_messages WHERE room_id = ?`, "deleted-room").Scan(&messageCount); err != nil {
		t.Fatal(err)
	}
	if messageCount != 0 {
		t.Fatalf("message count for deleted room = %d, want 0", messageCount)
	}
}

func TestLegacyRoomKindMigrationMarksEveryExistingRoomAsSubagent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE TABLE rooms (
			id TEXT PRIMARY KEY, created_by_agent_id TEXT NOT NULL, work_dir TEXT NOT NULL,
			status TEXT NOT NULL, close_reason TEXT NOT NULL DEFAULT '', max_turns INTEGER NOT NULL,
			max_cost_usd REAL NOT NULL, total_turns INTEGER NOT NULL DEFAULT 0,
			total_cost_usd REAL NOT NULL DEFAULT 0, created_at TEXT NOT NULL, closed_at TEXT)`,
		`CREATE TABLE room_participants (room_id TEXT NOT NULL, agent_id TEXT NOT NULL, session_id TEXT NOT NULL, joined_at TEXT NOT NULL, left_at TEXT, PRIMARY KEY(room_id, agent_id))`,
		`CREATE TABLE room_messages (room_id TEXT NOT NULL, seq INTEGER NOT NULL, agent_id TEXT NOT NULL, type TEXT NOT NULL, content TEXT NOT NULL, mentions TEXT NOT NULL DEFAULT '[]', created_at TEXT NOT NULL, PRIMARY KEY(room_id, seq))`,
		`INSERT INTO rooms (id, created_by_agent_id, work_dir, status, max_turns, max_cost_usd, created_at) VALUES
			('chat-room', 'amadeus', '/repo', 'open', 40, 3, '2026-10-01T00:00:00Z'),
			('legacy-task', 'amadeus', '/repo', 'open', 40, 3, '2026-10-01T00:00:00Z'),
			('parent-room', 'coder', '/repo', 'open', 40, 3, '2026-10-01T00:00:00Z'),
			('nested', 'coder', '/repo', 'open', 40, 3, '2026-10-01T00:00:00Z')`,
		`INSERT INTO room_participants (room_id, agent_id, session_id, joined_at) VALUES
			('chat-room', 'amadeus', 'chat-12', '2026-10-01T00:00:00Z'),
			('legacy-task', 'amadeus', 'legacy-task.amadeus', '2026-10-01T00:00:00Z'),
			('nested', 'coder', 'parent-room.coder', '2026-10-01T00:00:00Z'),
			('parent-room', 'coder', 'parent-room.coder', '2026-10-01T00:00:00Z')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for id, want := range map[string]string{"chat-room": KindSubagent, "legacy-task": KindSubagent, "parent-room": KindSubagent, "nested": KindSubagent} {
		loaded, err := store.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Kind != want {
			t.Errorf("%s kind = %q, want %q", id, loaded.Kind, want)
		}
		if loaded.Origin != "" {
			t.Errorf("%s origin = %q, want none", id, loaded.Origin)
		}
	}
	// H7.3e-1a fix 1: a room opened since keeps where it was opened from.
	ctx := context.Background()
	if rm, err := store.CreateRoomFrom(ctx, OriginSession, "new", "amadeus", "chat-13", "/repo", 0, 0); err != nil || rm.Origin != OriginSession || rm.Kind != KindSubagent {
		t.Fatalf("created %+v (%v)", rm, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if store, err = Open(path); err != nil {
		t.Fatal(err)
	}
	if rm, err := store.Get(ctx, "new"); err != nil || rm.Origin != OriginSession {
		t.Fatalf("opened again %+v (%v)", rm, err)
	}
	rooms, err := store.ListRooms(ctx, 1)
	if err != nil || len(rooms) != 1 || rooms[0].ID != "new" || rooms[0].Origin != OriginSession {
		t.Fatalf("listed %+v (%v)", rooms, err)
	}
}

// --- ParseMentions ---

func TestParseMentionsFindsKnownShapedIDs(t *testing.T) {
	got := ParseMentions("hazır olduğunda @backend_coder bakabilir misin?")
	want := []string{"backend_coder"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if !looksLikeAgentID(got[0]) {
		t.Fatalf("mention regex and agent id shape drifted apart: %q", got[0])
	}
}

func TestBrandParticipantSessionAndMentionIdentity(t *testing.T) {
	if got, want := SessionIDFor("rm-team", "brand:codex"), "rm-team.~brand-codex"; got != want {
		t.Fatalf("brand session id = %q, want %q", got, want)
	}
	got := ParseMentions("@claude @brand:codex")
	if want := []string{"claude", "brand:codex"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("brand mentions = %v, want %v", got, want)
	}
}

func TestParseMentionsIgnoresEmailShapedText(t *testing.T) {
	// The exact false-positive the quality-gate review flagged: an email
	// address must not be read as a mention of "example".
	got := ParseMentions("bana user@example.com adresinden ulaş")
	if got != nil {
		t.Fatalf("got %v, want no mentions (email, not a mention)", got)
	}
}

func TestParseMentionsAtStartOfMessageCounts(t *testing.T) {
	got := ParseMentions("@qa lütfen bak")
	if !reflect.DeepEqual(got, []string{"qa"}) {
		t.Fatalf("got %v, want [qa]", got)
	}
}

func TestParseMentionsDedupesRepeats(t *testing.T) {
	got := ParseMentions("@qa bakar mısın, @qa acil")
	if !reflect.DeepEqual(got, []string{"qa"}) {
		t.Fatalf("got %v, want deduped [qa]", got)
	}
}

func TestParseMentionsPreservesFirstAppearanceOrder(t *testing.T) {
	got := ParseMentions("@coder ve @qa ikiniz de bakın")
	if !reflect.DeepEqual(got, []string{"coder", "qa"}) {
		t.Fatalf("got %v, want [coder qa]", got)
	}
}

func TestParseMentionsNoMentionsIsNil(t *testing.T) {
	if got := ParseMentions("herhangi bir mention yok burada"); got != nil {
		t.Fatalf("got %v, want nil", got)
	}
}

// --- CreateRoom ---

func TestCreateRoomRegistersCreatorAsParticipant(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()

	rm, err := s.CreateRoom(ctx, "r1", "pilot", "sess-pilot-r1", "wd", 40, 3.0)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	if rm.Status != StatusOpen || rm.MaxTurns != 40 || rm.MaxCostUSD != 3.0 || rm.WorkDir != "wd" {
		t.Fatalf("room = %+v, want open/40/3.0/wd", rm)
	}

	participants, err := s.Participants(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if len(participants) != 1 || participants[0].AgentID != "pilot" || participants[0].SessionID != "sess-pilot-r1" {
		t.Fatalf("participants = %+v, want just pilot", participants)
	}
	if participants[0].LeftAt != nil {
		t.Fatal("creator should not be marked left")
	}
}

func TestCreateRoomRejectsNegativeBudget(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()

	for _, tc := range []struct {
		name  string
		turns int
		cost  float64
	}{
		{"negative turns", -1, 3.0},
		{"negative cost", 40, -0.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.CreateRoom(ctx, "r-"+tc.name, "pilot", "sess", "wd", tc.turns, tc.cost); err == nil {
				t.Fatal("CreateRoom: expected error for a negative budget, got nil")
			}
		})
	}
}

func TestZeroBudgetMeansNoCap(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if _, err := s.CreateRoom(ctx, "r1", "pilot", "sess", "wd", 0, 0); err != nil {
		t.Fatalf("CreateRoom with no cap: %v", err)
	}

	var rm Room
	for i := 0; i < 200; i++ {
		var err error
		rm, err = s.RecordTurnUsage(ctx, "r1", ptr(5.0))
		if err != nil {
			t.Fatal(err)
		}
	}
	if rm.Status != StatusOpen {
		t.Fatalf("status = %q after %d turns and $%.0f, want open (0 = no cap)", rm.Status, rm.TotalTurns, rm.TotalCostUSD)
	}
}

func TestOnlyTheNonZeroCapClosesTheRoom(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	// Turns uncapped, cost capped at $3.
	if _, err := s.CreateRoom(ctx, "cost-only", "pilot", "sess", "wd", 0, 3.0); err != nil {
		t.Fatal(err)
	}
	rm, err := s.RecordTurnUsage(ctx, "cost-only", ptr(3.0))
	if err != nil {
		t.Fatal(err)
	}
	if rm.Status != StatusBudgetExceeded {
		t.Fatalf("cost-only room status = %q, want budget_exceeded", rm.Status)
	}

	// Cost uncapped, turns capped at 2.
	if _, err := s.CreateRoom(ctx, "turns-only", "pilot", "sess", "wd", 2, 0); err != nil {
		t.Fatal(err)
	}
	if rm, err = s.RecordTurnUsage(ctx, "turns-only", ptr(100.0)); err != nil || rm.Status != StatusOpen {
		t.Fatalf("turn 1: room = %+v err = %v, want open (cost has no cap)", rm, err)
	}
	if rm, err = s.RecordTurnUsage(ctx, "turns-only", nil); err != nil || rm.Status != StatusBudgetExceeded {
		t.Fatalf("turn 2: room = %+v err = %v, want budget_exceeded", rm, err)
	}
}

func TestCreateRoomRejectsEmptyWorkDir(t *testing.T) {
	s := newStore(t)
	if _, err := s.CreateRoom(context.Background(), "r1", "pilot", "sess", "", 40, 3.0); err == nil {
		t.Fatal("CreateRoom: expected error for empty work_dir, got nil")
	}
}

// --- Invite / Rejoin ---

func TestInviteAddsParticipantAndWritesInviteMessage(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")

	p, err := s.Invite(ctx, "r1", "backend_coder", "sess-coder-r1", "backendi yaz")
	if err != nil {
		t.Fatalf("Invite: %v", err)
	}
	if p.AgentID != "backend_coder" || p.SessionID != "sess-coder-r1" {
		t.Fatalf("participant = %+v", p)
	}

	msgs, err := s.Messages(ctx, "r1", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Type != MessageTypeInvite || msgs[0].Content != "backendi yaz" || msgs[0].AgentID != "backend_coder" {
		t.Fatalf("messages = %+v, want one invite message", msgs)
	}
}

func TestInvitingExistingParticipantIsNoOp(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")
	if _, err := s.Invite(ctx, "r1", "coder", "sess-coder", "task 1"); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Invite(ctx, "r1", "coder", "sess-coder-again", "task 2"); err != nil {
		t.Fatalf("second Invite: %v", err)
	}

	msgs, _ := s.Messages(ctx, "r1", 0, 0)
	if len(msgs) != 1 {
		t.Fatalf("messages = %+v, want the second invite to be a no-op (no new message)", msgs)
	}
}

func TestInviteIntoClosedRoomFails(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")
	if err := s.CloseRoom(ctx, "r1", "pilot", ""); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Invite(ctx, "r1", "coder", "sess-coder", "task"); err == nil {
		t.Fatal("Invite into a closed room: expected error, got nil")
	}
}

func TestRejoinUnknownParticipantFails(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")

	if err := s.Rejoin(ctx, "r1", "never-invited"); err != ErrNotAParticipant {
		t.Fatalf("Rejoin: got %v, want ErrNotAParticipant", err)
	}
}

func TestMentionAfterLeaveRejoinsAutomatically(t *testing.T) {
	// Amadeus#21 Acceptance Criteria #9: leaving is not permanent.
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")
	if _, err := s.Invite(ctx, "r1", "coder", "sess-coder", "task"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Leave(ctx, "r1", "coder", "işim bitti"); err != nil {
		t.Fatal(err)
	}

	participants, _ := s.Participants(ctx, "r1")
	if p := findParticipant(participants, "coder"); p.LeftAt == nil {
		t.Fatal("coder should be marked left before rejoin")
	}

	if err := s.Rejoin(ctx, "r1", "coder"); err != nil {
		t.Fatalf("Rejoin: %v", err)
	}
	participants, _ = s.Participants(ctx, "r1")
	if p := findParticipant(participants, "coder"); p.LeftAt != nil {
		t.Fatal("coder should be active again after Rejoin")
	}
}

// --- Leave / auto all_left close ---

func TestLeaveKeepsRoomOpenWhileOthersRemain(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")
	if _, err := s.Invite(ctx, "r1", "coder", "sess-coder", "task"); err != nil {
		t.Fatal(err)
	}

	allLeft, err := s.Leave(ctx, "r1", "coder", "bitti")
	if err != nil {
		t.Fatal(err)
	}
	if allLeft {
		t.Fatal("allLeft = true, want false (pilot is still active)")
	}
	rm, _ := s.Get(ctx, "r1")
	if rm.Status != StatusOpen {
		t.Fatalf("Status = %q, want open", rm.Status)
	}
}

func TestLastParticipantLeavingAutoClosesWithAllLeft(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")

	allLeft, err := s.Leave(ctx, "r1", "pilot", "hepsi bitti")
	if err != nil {
		t.Fatal(err)
	}
	if !allLeft {
		t.Fatal("allLeft = false, want true (last participant left)")
	}

	rm, _ := s.Get(ctx, "r1")
	if rm.Status != StatusHardClosed || rm.CloseReason != CloseReasonAllLeft {
		t.Fatalf("room = %+v, want hard_closed/all_left", rm)
	}

	msgs, _ := s.Messages(ctx, "r1", 0, 0)
	last := msgs[len(msgs)-1]
	if last.Type != MessageTypeRoomClosed || last.Content != CloseReasonAllLeft || last.AgentID != "system" {
		t.Fatalf("last message = %+v, want a system room_closed/all_left line", last)
	}
}

func TestLeaveByNonParticipantFails(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")

	if _, err := s.Leave(ctx, "r1", "ghost", "n/a"); err != ErrNotAParticipant {
		t.Fatalf("Leave: got %v, want ErrNotAParticipant", err)
	}
}

// --- Close (hard) ---

func TestCloseByNonOwnerIsRejected(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")
	if _, err := s.Invite(ctx, "r1", "coder", "sess-coder", "task"); err != nil {
		t.Fatal(err)
	}

	if err := s.CloseRoom(ctx, "r1", "coder", ""); err != ErrNotRoomOwner {
		t.Fatalf("Close by non-creator: got %v, want ErrNotRoomOwner", err)
	}
}

func TestCloseByCreatorSucceeds(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")

	if err := s.CloseRoom(ctx, "r1", "pilot", ""); err != nil {
		t.Fatalf("Close: %v", err)
	}
	rm, _ := s.Get(ctx, "r1")
	if rm.Status != StatusHardClosed || rm.CloseReason != CloseReasonManual {
		t.Fatalf("room = %+v, want hard_closed/manual", rm)
	}
}

func TestCloseByUserSentinelSucceeds(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")

	if err := s.CloseRoom(ctx, "r1", CallerUser, ""); err != nil {
		t.Fatalf("Close as user: %v", err)
	}
}

func TestCloseRoomRecordsTheGivenSummary(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")

	if err := s.CloseRoom(ctx, "r1", "pilot", "görev tamamlandı, PR açıldı"); err != nil {
		t.Fatal(err)
	}
	msgs, _ := s.Messages(ctx, "r1", 0, 0)
	last := msgs[len(msgs)-1]
	if last.Content != "görev tamamlandı, PR açıldı" || last.AgentID != "pilot" {
		t.Fatalf("last message = %+v, want the caller's own summary attributed to them", last)
	}
}

func TestReopenRoomReopensManuallyClosedSubagentRoom(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")
	if err := s.CloseRoom(ctx, "r1", "pilot", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReopenRoom(ctx, "r1", "stranger"); !errors.Is(err, ErrNotRoomOwner) {
		t.Fatalf("stranger reopen err = %v, want ErrNotRoomOwner", err)
	}
	reopened, err := s.ReopenRoom(ctx, "r1", "pilot")
	if err != nil || !reopened {
		t.Fatalf("reopen = %v, %v", reopened, err)
	}
	rm, _ := s.Get(ctx, "r1")
	if rm.Status != StatusOpen || rm.CloseReason != "" || rm.ClosedAt != nil {
		t.Fatalf("room after reopen = %+v", rm)
	}
}

func TestReopenRoomLeavesBudgetClosedAndGroupRoomsTerminal(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")
	tx, _ := s.db.BeginTx(ctx, nil)
	if err := closeRoom(ctx, tx, "r1", CloseReasonBudgetExceeded, "", "system", time.Now()); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	if reopened, err := s.ReopenRoom(ctx, "r1", "pilot"); err != nil || reopened {
		t.Fatalf("budget room reopen = %v, %v", reopened, err)
	}
	if _, err := s.CreateRoomWithKind(ctx, "g1", "pilot", "sess-g1", "wd", 0, 0, KindGroup); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseRoom(ctx, "g1", CallerUser, ""); err != nil {
		t.Fatal(err)
	}
	if reopened, err := s.ReopenRoom(ctx, "g1", CallerUser); err != nil || reopened {
		t.Fatalf("group room reopen = %v, %v", reopened, err)
	}
}

func TestCloseRoomFallsBackToReasonWhenSummaryIsEmpty(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")

	if err := s.CloseRoom(ctx, "r1", "pilot", ""); err != nil {
		t.Fatal(err)
	}
	msgs, _ := s.Messages(ctx, "r1", 0, 0)
	last := msgs[len(msgs)-1]
	if last.Content != CloseReasonManual {
		t.Fatalf("last message content = %q, want fallback %q", last.Content, CloseReasonManual)
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")
	if err := s.CloseRoom(ctx, "r1", "pilot", ""); err != nil {
		t.Fatal(err)
	}

	// A second close by someone who is NOT the owner still succeeds: the
	// room is already terminal, there is nothing left to authorize.
	if err := s.CloseRoom(ctx, "r1", "someone-else", ""); err != nil {
		t.Fatalf("second Close: %v, want idempotent success", err)
	}
}

func TestCloseUnknownRoomFails(t *testing.T) {
	s := newStore(t)
	if err := s.CloseRoom(context.Background(), "does-not-exist", CallerUser, ""); err != ErrRoomNotFound {
		t.Fatalf("Close: got %v, want ErrRoomNotFound", err)
	}
}

// --- RecordTurnUsage / budget ---

func TestRecordTurnUsageStaysOpenBelowLimit(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if _, err := s.CreateRoom(ctx, "r1", "pilot", "sess", "wd", 3, 10.0); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		rm, err := s.RecordTurnUsage(ctx, "r1", ptr(1.0))
		if err != nil {
			t.Fatal(err)
		}
		if rm.Status != StatusOpen {
			t.Fatalf("turn %d: status = %q, want open (turns=%d/3)", i+1, rm.Status, rm.TotalTurns)
		}
	}
}

func TestRecordTurnUsageClosesExactlyAtMaxTurns(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if _, err := s.CreateRoom(ctx, "r1", "pilot", "sess", "wd", 3, 100.0); err != nil {
		t.Fatal(err)
	}

	var rm Room
	for i := 0; i < 3; i++ {
		var err error
		rm, err = s.RecordTurnUsage(ctx, "r1", nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	if rm.Status != StatusBudgetExceeded || rm.CloseReason != CloseReasonBudgetExceeded {
		t.Fatalf("after 3rd of 3 turns: room = %+v, want budget_exceeded", rm)
	}
	if rm.TotalTurns != 3 {
		t.Fatalf("TotalTurns = %d, want exactly 3 (the closing turn itself still counts)", rm.TotalTurns)
	}
}

func TestRecordTurnUsageClosesOnCostLimit(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if _, err := s.CreateRoom(ctx, "r1", "pilot", "sess", "wd", 100, 3.0); err != nil {
		t.Fatal(err)
	}

	if _, err := s.RecordTurnUsage(ctx, "r1", ptr(2.0)); err != nil {
		t.Fatal(err)
	}
	rm, err := s.RecordTurnUsage(ctx, "r1", ptr(1.5))
	if err != nil {
		t.Fatal(err)
	}
	if rm.Status != StatusBudgetExceeded || rm.CloseReason != CloseReasonBudgetExceeded {
		t.Fatalf("room = %+v, want budget_exceeded ($3.5 >= $3.0 cap)", rm)
	}
}

func TestRecordTurnUsageHandlesNilCost(t *testing.T) {
	// A brand that reports no cost (e.g. a local model, Amadeus#14) must not
	// crash the accounting - it just contributes 0 to total_cost_usd.
	s := newStore(t)
	ctx := context.Background()
	if _, err := s.CreateRoom(ctx, "r1", "pilot", "sess", "wd", 40, 3.0); err != nil {
		t.Fatal(err)
	}
	rm, err := s.RecordTurnUsage(ctx, "r1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if rm.TotalCostUSD != 0 || rm.TotalTurns != 1 {
		t.Fatalf("room = %+v, want turns=1 cost=0", rm)
	}
}

func TestRecordTurnUsageIsRaceSafeAcrossConcurrentTurns(t *testing.T) {
	// Amadeus#21 Acceptance Criteria #11: two participants' turns finishing
	// at the same instant must not double-count or let the room slip past
	// its cap.
	s := newStore(t)
	ctx := context.Background()
	const turns = 20
	if _, err := s.CreateRoom(ctx, "r1", "pilot", "sess", "wd", turns, 1000.0); err != nil {
		t.Fatal(err)
	}

	errs := make(chan error, turns)
	for i := 0; i < turns; i++ {
		go func() {
			_, err := s.RecordTurnUsage(ctx, "r1", ptr(0.01))
			errs <- err
		}()
	}
	for i := 0; i < turns; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("RecordTurnUsage: %v", err)
		}
	}

	rm, err := s.Get(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if rm.TotalTurns != turns {
		t.Fatalf("TotalTurns = %d, want exactly %d (no lost or double-counted updates)", rm.TotalTurns, turns)
	}
	if rm.Status != StatusBudgetExceeded {
		t.Fatalf("Status = %q, want budget_exceeded once turns reached the cap", rm.Status)
	}
}

func TestRoomStaysOpenPastRecordedTurnsOnceAlreadyManuallyClosed(t *testing.T) {
	// A turn finishing after the room was already manually closed must not
	// resurrect it into budget_exceeded.
	s := newStore(t)
	ctx := context.Background()
	if _, err := s.CreateRoom(ctx, "r1", "pilot", "sess", "wd", 40, 3.0); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseRoom(ctx, "r1", "pilot", ""); err != nil {
		t.Fatal(err)
	}

	rm, err := s.RecordTurnUsage(ctx, "r1", ptr(0.01))
	if err != nil {
		t.Fatal(err)
	}
	if rm.Status != StatusHardClosed || rm.CloseReason != CloseReasonManual {
		t.Fatalf("room = %+v, want to stay hard_closed/manual", rm)
	}
}

// --- Post / transcript ---

func TestPostAssignsMonotonicSeqAndRoundTripsMentions(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")

	m1, err := s.Post(ctx, "r1", "pilot", "@coder başla", []string{"coder"})
	if err != nil {
		t.Fatal(err)
	}
	m2, err := s.Post(ctx, "r1", "pilot", "ikinci mesaj", nil)
	if err != nil {
		t.Fatal(err)
	}
	if m1.Seq != 1 || m2.Seq != 2 {
		t.Fatalf("seqs = %d, %d, want 1, 2", m1.Seq, m2.Seq)
	}

	msgs, err := s.Messages(ctx, "r1", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || !reflect.DeepEqual(msgs[0].Mentions, []string{"coder"}) {
		t.Fatalf("messages = %+v, want first message's mentions to round-trip", msgs)
	}
}

func TestMaxDeliverableSeqMatchesPendingMessageSelection(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if _, err := s.CreateRoom(ctx, "r1", "root", "sess-root", "wd", 40, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Invite(ctx, "r1", "worker", SessionIDFor("r1", "worker"), "iş"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Post(ctx, "r1", "root", "kök mesajı", nil); err != nil {
		t.Fatal(err)
	}
	workerMessage, err := s.Post(ctx, "r1", "worker", "ajan yanıtı", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Post(ctx, "r1", CallerUser, "başka ajana", []string{"worker"}); err != nil {
		t.Fatal(err)
	}
	userMessage, err := s.Post(ctx, "r1", CallerUser, "kök için not", []string{"root"})
	if err != nil {
		t.Fatal(err)
	}

	pending, err := s.ParticipantMessages(ctx, "r1", 0, "root", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 || pending[0].Seq != workerMessage.Seq || pending[1].Seq != userMessage.Seq {
		t.Fatalf("deliverable messages = %+v, want worker seq %d and user seq %d", pending, workerMessage.Seq, userMessage.Seq)
	}
	maxSeq, err := s.MaxDeliverableSeq(ctx, "r1", "root")
	if err != nil {
		t.Fatal(err)
	}
	if maxSeq != userMessage.Seq {
		t.Fatalf("max deliverable seq = %d, want %d", maxSeq, userMessage.Seq)
	}
}

func TestPostToNonOpenRoomFails(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")
	if err := s.CloseRoom(ctx, "r1", "pilot", ""); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Post(ctx, "r1", "pilot", "kimse duymuyor", nil); err == nil {
		t.Fatal("Post to a closed room: expected error, got nil")
	}
}

func TestMessagesAfterSeqPaginates(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")
	for i := 0; i < 3; i++ {
		if _, err := s.Post(ctx, "r1", "pilot", "msg", nil); err != nil {
			t.Fatal(err)
		}
	}

	msgs, err := s.Messages(ctx, "r1", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[0].Seq != 2 {
		t.Fatalf("messages after seq 1 = %+v, want seq 2 and 3", msgs)
	}
}

func TestLastMessageReturnsTheHighestSeq(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")

	if _, found, err := s.LastMessage(ctx, "r1"); err != nil || found {
		t.Fatalf("LastMessage on a fresh room = (found=%v, err=%v), want found=false, err=nil", found, err)
	}

	if _, err := s.Post(ctx, "r1", "pilot", "ilk", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Post(ctx, "r1", "pilot", "son", nil); err != nil {
		t.Fatal(err)
	}

	msg, found, err := s.LastMessage(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if !found || msg.Content != "son" || msg.Seq != 2 {
		t.Fatalf("LastMessage = %+v (found=%v), want seq 2 content \"son\"", msg, found)
	}
}

func TestAgentSummariesSelectFirstInviteAndLatestMessage(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")
	if _, err := s.Invite(ctx, "r1", "coder", "sess-coder", "ilk görev"); err != nil {
		t.Fatal(err)
	}

	// Duplicate invite rows are not written by the public API, but the summary
	// must retain the original task if older room data contains one.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	seq, err := nextSeq(ctx, tx, "r1")
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := insertMessage(ctx, tx, "r1", seq, "coder", MessageTypeInvite, "sonraki görev", nil, "", time.Now()); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Post(ctx, "r1", "coder", "ilk yanıt", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Post(ctx, "r1", "coder", "son yanıt", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Invite(ctx, "r1", "quiet", "sess-quiet", "yanıtsız görev"); err != nil {
		t.Fatal(err)
	}

	summaries, err := s.AgentSummaries(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	coder := summaries["coder"]
	if coder.Task != "ilk görev" || coder.LastMessage != "son yanıt" {
		t.Fatalf("coder summary = %+v, want first task and latest chat message", coder)
	}
	if coder.LastMessageAt.IsZero() || coder.LastActivityAt.Before(coder.LastMessageAt) {
		t.Fatalf("coder timestamps = %+v, want last message and activity times", coder)
	}
	quiet := summaries["quiet"]
	if quiet.Task != "yanıtsız görev" || quiet.LastMessage != "" || !quiet.LastMessageAt.IsZero() || quiet.LastActivityAt.IsZero() {
		t.Fatalf("quiet summary = %+v, want invite activity and no chat message", quiet)
	}
	if _, found := summaries["pilot"]; found {
		t.Fatalf("creator summary unexpectedly present: %+v", summaries["pilot"])
	}
}

// --- NewID / SessionIDFor / RoomForSession ---

func TestNewIDIsUniqueAndPrefixed(t *testing.T) {
	a, b := NewID(), NewID()
	if a == b {
		t.Fatalf("NewID returned the same id twice: %q", a)
	}
	if !strings.HasPrefix(a, "rm-") || !strings.HasPrefix(b, "rm-") {
		t.Fatalf("ids = %q, %q, want rm- prefix", a, b)
	}
}

func TestSessionIDForIsDeterministicAndDistinctPerRoom(t *testing.T) {
	a := SessionIDFor("r1", "coder")
	b := SessionIDFor("r1", "coder")
	if a != b {
		t.Fatalf("SessionIDFor not deterministic: %q != %q", a, b)
	}
	if a == SessionIDFor("r2", "coder") {
		t.Fatal("same agent in a different room must get a different session id")
	}
}

func TestRoomForSessionFindsTheCreatorsRoom(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	rm := mustCreateRoom(t, s, "r1", "pilot")

	roomID, found, err := s.RoomForSession(ctx, "sess-pilot-r1")
	if err != nil {
		t.Fatal(err)
	}
	if !found || roomID != rm.ID {
		t.Fatalf("RoomForSession = %q, %v, want %q, true", roomID, found, rm.ID)
	}
}

func TestListRoomsReturnsMostRecentFirst(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	r1 := mustCreateRoom(t, s, "r1", "pilot")
	time.Sleep(2 * time.Millisecond)
	r2 := mustCreateRoom(t, s, "r2", "coder")
	time.Sleep(2 * time.Millisecond)
	r3 := mustCreateRoom(t, s, "r3", "qa")

	rooms, err := s.ListRooms(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rooms) != 3 {
		t.Fatalf("ListRooms = %d rooms, want 3", len(rooms))
	}
	got := []string{rooms[0].ID, rooms[1].ID, rooms[2].ID}
	want := []string{r3.ID, r2.ID, r1.ID}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ListRooms order = %v, want %v (most recent first)", got, want)
		}
	}
}

func TestListRoomsHonorsLimit(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")
	time.Sleep(2 * time.Millisecond)
	mustCreateRoom(t, s, "r2", "coder")

	rooms, err := s.ListRooms(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rooms) != 1 || rooms[0].ID != "r2" {
		t.Fatalf("ListRooms(limit=1) = %+v, want just r2", rooms)
	}
}

func TestListRoomsOnAnEmptyStoreReturnsEmpty(t *testing.T) {
	s := newStore(t)
	rooms, err := s.ListRooms(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rooms) != 0 {
		t.Fatalf("ListRooms on empty store = %+v, want empty", rooms)
	}
}

func TestDeleteRoomRemovesTranscriptButRetainsTerminalSessionTombstone(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r1", "pilot")
	if _, err := s.Invite(ctx, "r1", "coder", SessionIDFor("r1", "coder"), "yardım et"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Post(ctx, "r1", "pilot", "durum nedir", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseRoom(ctx, "r1", CallerUser, "tamamlandı"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRoom(ctx, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "r1"); err != ErrRoomNotFound {
		t.Fatalf("Get after DeleteRoom: got %v, want ErrRoomNotFound", err)
	}
	rooms, err := s.ListRooms(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rooms) != 0 {
		t.Fatalf("ListRooms after DeleteRoom = %+v, want empty", rooms)
	}
	var messages int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM room_messages WHERE room_id = ?`, "r1").Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if messages != 0 {
		t.Fatalf("message rows after DeleteRoom = %d, want 0", messages)
	}
	var status string
	if err := s.db.QueryRowContext(ctx, `SELECT status FROM rooms WHERE id = ?`, "r1").Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != StatusDeleted {
		t.Fatalf("tombstone status = %q, want %q", status, StatusDeleted)
	}
	roomID, found, err := s.RoomForSession(ctx, "sess-pilot-r1")
	if err != nil {
		t.Fatal(err)
	}
	if !found || roomID != "r1" {
		t.Fatalf("RoomForSession after delete = %q, %v; want r1, true", roomID, found)
	}
}

func TestDeleteOpenRoomFailsWithoutChangingIt(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	mustCreateRoom(t, s, "r-open", "pilot")
	if _, err := s.Post(ctx, "r-open", "pilot", "çalışma sürüyor", nil); err != nil {
		t.Fatal(err)
	}

	if err := s.DeleteRoom(ctx, "r-open"); err != ErrRoomStillOpen {
		t.Fatalf("DeleteRoom: got %v, want ErrRoomStillOpen", err)
	}
	rm, err := s.Get(ctx, "r-open")
	if err != nil {
		t.Fatalf("Get after rejected DeleteRoom: %v", err)
	}
	if rm.Status != StatusOpen {
		t.Fatalf("status after rejected DeleteRoom = %q, want %q", rm.Status, StatusOpen)
	}
	messages, err := s.Messages(ctx, "r-open", 0, 0)
	if err != nil {
		t.Fatalf("Messages after rejected DeleteRoom: %v", err)
	}
	if len(messages) != 1 || messages[0].Content != "çalışma sürüyor" {
		t.Fatalf("messages after rejected DeleteRoom = %+v, want original transcript", messages)
	}
}

func TestDeleteUnknownRoomFails(t *testing.T) {
	s := newStore(t)
	if err := s.DeleteRoom(context.Background(), "does-not-exist"); err != ErrRoomNotFound {
		t.Fatalf("DeleteRoom: got %v, want ErrRoomNotFound", err)
	}
}

func TestRoomForSessionNotFoundIsNotAnError(t *testing.T) {
	s := newStore(t)
	_, found, err := s.RoomForSession(context.Background(), "sess-never-joined-any-room")
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatal("found = true, want false for an ordinary 1:1 session")
	}
}

// --- lifecycle ---

func TestStoreIsUnusableAfterClose(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(context.Background(), "r1"); err != ErrClosed {
		t.Fatalf("Get after Close: got %v, want ErrClosed", err)
	}
}

// --- helpers ---

func mustCreateRoom(t *testing.T, s *Store, id, creator string) Room {
	t.Helper()
	rm, err := s.CreateRoom(context.Background(), id, creator, "sess-"+creator+"-"+id, "wd", 40, 3.0)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	return rm
}

func findParticipant(ps []Participant, agentID string) Participant {
	for _, p := range ps {
		if p.AgentID == agentID {
			return p
		}
	}
	return Participant{}
}

func TestM10105RejoinClosedRoomPreservesMembership(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	mustCreateRoom(t, s, "r", "root")
	if _, err := s.Invite(ctx, "r", "helper", "helper-s", "task"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Leave(ctx, "r", "helper", "done"); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseRoom(ctx, "r", "root", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Rejoin(ctx, "r", "helper"); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("rejoin = %v", err)
	}
	ps, err := s.Participants(ctx, "r")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		if p.AgentID == "helper" && p.LeftAt == nil {
			t.Fatal("rejected rejoin changed membership")
		}
	}
}

func TestM10105MentionRejoinIsAtomicWithPost(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	mustCreateRoom(t, s, "r", "root")
	if _, err := s.Invite(ctx, "r", "helper", "helper-s", "work"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Leave(ctx, "r", "helper", "done"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER reject_post BEFORE INSERT ON room_messages WHEN NEW.type = 'message' BEGIN SELECT RAISE(ABORT, 'fixture rejected post'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PostTurn(ctx, "r", "root", "@helper work", []string{"helper"}, "turn"); err == nil {
		t.Fatal("post should fail")
	}
	ps, _ := s.Participants(ctx, "r")
	for _, p := range ps {
		if p.AgentID == "helper" && p.LeftAt == nil {
			t.Fatal("failed post changed membership")
		}
	}
	if _, err := s.db.Exec(`DROP TRIGGER reject_post`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PostTurn(ctx, "r", "root", "@helper work", []string{"helper"}, "turn"); err != nil {
		t.Fatal(err)
	}
	ps, _ = s.Participants(ctx, "r")
	for _, p := range ps {
		if p.AgentID == "helper" && p.LeftAt != nil {
			t.Fatal("accepted mention did not rejoin participant")
		}
	}
}
