package room

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
)

// H6.1d: "collected" says whether a terminal result already reached the parent
// (through WaitAgent) or was written off; only an uncollected one of a main
// chat's sub-agent room may wake the chat.

// chatResultRoom is a sub-agent room opened from the main chat "chat-1" with
// "worker" invited under a schema.
func chatResultRoom(t *testing.T, store *Store, roomID, origin string) {
	t.Helper()
	ctx := context.Background()
	if _, err := store.CreateRoomFrom(ctx, origin, roomID, "boss", "chat-1", t.TempDir(), 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Invite(ctx, roomID, "worker", SessionIDFor(roomID, "worker"), "do it"); err != nil {
		t.Fatal(err)
	}
}

func candidateKeys(t *testing.T, store *Store) []ResultKey {
	t.Helper()
	list, err := store.UncollectedResults(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var keys []ResultKey
	for _, c := range list {
		if c.ChatID != "chat-1" {
			t.Fatalf("candidate of chat %q", c.ChatID)
		}
		keys = append(keys, c.Result.Key())
	}
	return keys
}

func TestUncollectedResultsAreTerminalOkOrFailedOfAChatRoom(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	chatResultRoom(t, store, "rm-chat", OriginChat)
	if err := store.DeclareResult(ctx, "rm-chat", "worker", testSchema, "t1"); err != nil {
		t.Fatal(err)
	}
	if got := candidateKeys(t, store); len(got) != 0 {
		t.Fatalf("a pending result is a candidate: %v", got)
	}
	if _, err := store.CompleteResult(ctx, "rm-chat", "worker", json.RawMessage(`{"summary":"x"}`)); err != nil {
		t.Fatal(err)
	}
	row, _, _ := store.ResultFor(ctx, "rm-chat", "worker")
	if row.Collected {
		t.Fatalf("a new result starts uncollected: %+v", row)
	}
	got := candidateKeys(t, store)
	if len(got) != 1 || got[0] != row.Key() {
		t.Fatalf("candidates %v, want %v", got, row.Key())
	}
	// Reading the candidate does not collect it.
	if again := candidateKeys(t, store); len(again) != 1 {
		t.Fatalf("second read: %v", again)
	}

	// failed counts; interrupted and closed do not (the parent did those itself).
	for status, want := range map[string]int{ResultFailed: 1, ResultInterrupted: 0, ResultClosed: 0} {
		id := "rm-" + status
		chatResultRoom(t, store, id, OriginChat)
		if err := store.DeclareResult(ctx, id, "worker", testSchema, "t"); err != nil {
			t.Fatal(err)
		}
		if _, err := store.CloseResult(ctx, id, "worker", status, "why", ""); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, k := range candidateKeys(t, store) {
			if k.RoomID == id {
				n++
			}
		}
		if n != want {
			t.Fatalf("%s: %d candidates, want %d", status, n, want)
		}
	}
}

func TestUncollectedResultsLeaveOutOtherRooms(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	// A room opened from a session (a task or loop), one with no origin
	// (written before origins), a group, and a closed room.
	chatResultRoom(t, store, "rm-session", OriginSession)
	chatResultRoom(t, store, "rm-legacy", "")
	chatResultRoom(t, store, "rm-closed", OriginChat)
	for _, id := range []string{"rm-session", "rm-legacy", "rm-closed"} {
		if err := store.DeclareResult(ctx, id, "worker", testSchema, "t"); err != nil {
			t.Fatal(err)
		}
		if _, err := store.CompleteResult(ctx, id, "worker", json.RawMessage(`{"summary":"x"}`)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.CloseRoom(ctx, "rm-closed", "boss", "done"); err != nil {
		t.Fatal(err)
	}
	if got := candidateKeys(t, store); len(got) != 0 {
		t.Fatalf("candidates %v, want none", got)
	}
}

func TestMarkCollectedIsExactToTheInvite(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	chatResultRoom(t, store, "rm-chat", OriginChat)
	if err := store.DeclareResultFor(ctx, "rm-chat", "worker", testSchema, "t1", "call-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteResult(ctx, "rm-chat", "worker", json.RawMessage(`{"summary":"x"}`)); err != nil {
		t.Fatal(err)
	}
	row, _, _ := store.ResultFor(ctx, "rm-chat", "worker")
	stale := row.Key()
	stale.InviteRef = "call-0"
	if n, err := store.MarkCollected(ctx, []ResultKey{stale}); err != nil || n != 0 {
		t.Fatalf("a key of another invite collected %d (%v)", n, err)
	}
	stale = row.Key()
	stale.Attempt = 3
	if n, err := store.MarkCollected(ctx, []ResultKey{stale}); err != nil || n != 0 {
		t.Fatalf("a key of another attempt collected %d (%v)", n, err)
	}
	if n, err := store.MarkCollected(ctx, []ResultKey{row.Key()}); err != nil || n != 1 {
		t.Fatalf("collected %d (%v), want 1", n, err)
	}
	if n, _ := store.MarkCollected(ctx, []ResultKey{row.Key()}); n != 0 {
		t.Fatalf("collected twice: %d", n)
	}
	if got := candidateKeys(t, store); len(got) != 0 {
		t.Fatalf("a collected result is a candidate: %v", got)
	}
	// A new invite is a new result: uncollected again once it finishes.
	if err := store.DeclareResultFor(ctx, "rm-chat", "worker", testSchema, "t2", "call-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteResult(ctx, "rm-chat", "worker", json.RawMessage(`{"summary":"y"}`)); err != nil {
		t.Fatal(err)
	}
	if got := candidateKeys(t, store); len(got) != 1 {
		t.Fatalf("new invite's result: %v", got)
	}
}

func TestMarkCollectedLeavesAPendingRowAlone(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	chatResultRoom(t, store, "rm-chat", OriginChat)
	if err := store.DeclareResult(ctx, "rm-chat", "worker", testSchema, "t1"); err != nil {
		t.Fatal(err)
	}
	row, _, _ := store.ResultFor(ctx, "rm-chat", "worker")
	if n, _ := store.MarkCollected(ctx, []ResultKey{row.Key()}); n != 0 {
		t.Fatalf("a pending result was collected")
	}
	if _, err := store.CompleteResult(ctx, "rm-chat", "worker", json.RawMessage(`{"summary":"x"}`)); err != nil {
		t.Fatal(err)
	}
	if got := candidateKeys(t, store); len(got) != 1 {
		t.Fatalf("candidates %v", got)
	}
}

func TestResumedResultIsUncollectedAgain(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	chatResultRoom(t, store, "rm-chat", OriginChat)
	if err := store.DeclareResult(ctx, "rm-chat", "worker", testSchema, "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.FailResult(ctx, "rm-chat", "worker", "boom", ""); err != nil {
		t.Fatal(err)
	}
	row, _, _ := store.ResultFor(ctx, "rm-chat", "worker")
	if n, _ := store.MarkCollected(ctx, []ResultKey{row.Key()}); n != 1 {
		t.Fatal("not collected")
	}
	if _, err := store.ResumeResult(ctx, "rm-chat", "worker"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteResult(ctx, "rm-chat", "worker", json.RawMessage(`{"summary":"x"}`)); err != nil {
		t.Fatal(err)
	}
	got := candidateKeys(t, store)
	if len(got) != 1 || got[0].Attempt != 1 {
		t.Fatalf("after resume: %v", got)
	}
}

func TestMarkChatCollectedWritesOffEveryCandidateOfTheChat(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	chatResultRoom(t, store, "rm-chat", OriginChat)
	if err := store.DeclareResult(ctx, "rm-chat", "worker", testSchema, "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteResult(ctx, "rm-chat", "worker", json.RawMessage(`{"summary":"x"}`)); err != nil {
		t.Fatal(err)
	}
	if n, err := store.MarkChatCollected(ctx, "chat-2"); err != nil || n != 0 {
		t.Fatalf("another chat: %d %v", n, err)
	}
	if n, err := store.MarkChatCollected(ctx, "chat-1"); err != nil || n != 1 {
		t.Fatalf("the chat: %d %v", n, err)
	}
	if got := candidateKeys(t, store); len(got) != 0 {
		t.Fatalf("candidates %v", got)
	}
}

// A table made before the column: its rows count as collected, so the update
// does not wake chats about old results; rows written after it start uncollected.
func TestCollectedMigrationTreatsOldRowsAsCollected(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "rooms.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	chatResultRoom(t, store, "rm-old", OriginChat)
	if err := store.DeclareResult(ctx, "rm-old", "worker", testSchema, "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteResult(ctx, "rm-old", "worker", json.RawMessage(`{"summary":"x"}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE room_results DROP COLUMN collected`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	again, err := Open(path)
	if err != nil {
		t.Fatalf("opening a table without collected: %v", err)
	}
	defer again.Close()
	row, found, _ := again.ResultFor(ctx, "rm-old", "worker")
	if !found || !row.Collected || row.Status != ResultOK {
		t.Fatalf("old row = %+v %v", row, found)
	}
	if got := candidateKeys(t, again); len(got) != 0 {
		t.Fatalf("an old result is a candidate: %v", got)
	}
	chatResultRoom(t, again, "rm-new", OriginChat)
	if err := again.DeclareResult(ctx, "rm-new", "worker", testSchema, "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := again.CompleteResult(ctx, "rm-new", "worker", json.RawMessage(`{"summary":"y"}`)); err != nil {
		t.Fatal(err)
	}
	if got := candidateKeys(t, again); len(got) != 1 || got[0].RoomID != "rm-new" {
		t.Fatalf("new result: %v", got)
	}
}

func TestWakeStateKeepsTheRecipeAndCountsTheChain(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	if _, found, err := store.WakeState(ctx, "chat-1"); err != nil || found {
		t.Fatalf("empty: %v %v", found, err)
	}
	if err := store.SaveWakeRecipe(ctx, "chat-1", json.RawMessage(`{"cli_session_id":"a"}`)); err != nil {
		t.Fatal(err)
	}
	if n, err := store.BumpWakeChain(ctx, "chat-1"); err != nil || n != 1 {
		t.Fatalf("bump: %d %v", n, err)
	}
	if n, _ := store.BumpWakeChain(ctx, "chat-1"); n != 2 {
		t.Fatalf("bump 2: %d", n)
	}
	// A newer recipe replaces the old and leaves the chain.
	if err := store.SaveWakeRecipe(ctx, "chat-1", json.RawMessage(`{"cli_session_id":"b"}`)); err != nil {
		t.Fatal(err)
	}
	state, found, err := store.WakeState(ctx, "chat-1")
	if err != nil || !found || state.Chain != 2 || string(state.Recipe) != `{"cli_session_id":"b"}` {
		t.Fatalf("state %+v %v %v", state, found, err)
	}
	if err := store.ResetWakeChain(ctx, "chat-1"); err != nil {
		t.Fatal(err)
	}
	if state, _, _ := store.WakeState(ctx, "chat-1"); state.Chain != 0 {
		t.Fatalf("after reset: %+v", state)
	}
	// A bump with no state kept yet starts one without a recipe.
	if n, err := store.BumpWakeChain(ctx, "chat-9"); err != nil || n != 1 {
		t.Fatalf("bump of a new chat: %d %v", n, err)
	}
	if err := store.SaveWakeRecipe(ctx, "", json.RawMessage(`{}`)); err == nil {
		t.Fatal("an empty chat id was kept")
	}
}

// H6.1d fix 1: with the wake on, a result message is the wake's to deliver and
// stays out of the pending list the client hands the model; SendMessage
// messages stay.
func TestParticipantMessagesCanLeaveOutResultMessages(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	chatResultRoom(t, store, "rm-chat", OriginChat)
	if err := store.DeclareResult(ctx, "rm-chat", "worker", testSchema, "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Post(ctx, "rm-chat", "worker", "plain note", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteResult(ctx, "rm-chat", "worker", json.RawMessage(`{"summary":"x"}`)); err != nil {
		t.Fatal(err)
	}
	all, err := store.ParticipantMessages(ctx, "rm-chat", 0, "boss", 10)
	if err != nil || len(all) != 2 {
		t.Fatalf("default: %v %v", all, err)
	}
	some, err := store.ParticipantMessagesFiltered(ctx, "rm-chat", 0, "boss", 10, true)
	if err != nil || len(some) != 1 || some[0].Type != MessageTypeMessage {
		t.Fatalf("filtered: %+v %v", some, err)
	}
}

// One shared count of automatic turns: a claim past the bound is refused and a
// failed start gives its claim back.
func TestClaimWakeChainIsBoundedAndGivenBack(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	for i := 1; i <= 3; i++ {
		n, ok, err := store.ClaimWakeChain(ctx, "chat-1", 3)
		if err != nil || !ok || n != i {
			t.Fatalf("claim %d: %d %v %v", i, n, ok, err)
		}
	}
	if n, ok, err := store.ClaimWakeChain(ctx, "chat-1", 3); err != nil || ok || n != 0 {
		t.Fatalf("a fourth claim: %d %v %v", n, ok, err)
	}
	if err := store.ReleaseWakeChain(ctx, "chat-1"); err != nil {
		t.Fatal(err)
	}
	if n, ok, _ := store.ClaimWakeChain(ctx, "chat-1", 3); !ok || n != 3 {
		t.Fatalf("after a release: %d %v", n, ok)
	}
	state, _, _ := store.WakeState(ctx, "chat-1")
	if state.Chain != 3 {
		t.Fatalf("chain %d", state.Chain)
	}
}
