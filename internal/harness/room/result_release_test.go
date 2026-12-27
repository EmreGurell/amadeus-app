package room

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// H6.1d fix round 2: a result the gateway cannot hand to the parent is released
// to the client's delivery (collected = 2); a collected one (1) never is.

func completedChatResult(t *testing.T, store *Store, roomID string) Result {
	t.Helper()
	ctx := context.Background()
	chatResultRoom(t, store, roomID, OriginChat)
	if err := store.DeclareResult(ctx, roomID, "worker", testSchema, "t-"+roomID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteResult(ctx, roomID, "worker", json.RawMessage(`{"summary":"x"}`)); err != nil {
		t.Fatal(err)
	}
	row, _, err := store.ResultFor(ctx, roomID, "worker")
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func resultMessages(t *testing.T, store *Store, roomID string, after int, wakeOwns bool) []Message {
	t.Helper()
	list, err := store.ParticipantMessagesFiltered(context.Background(), roomID, after, "boss", 20, wakeOwns)
	if err != nil {
		t.Fatal(err)
	}
	var out []Message
	for _, m := range list {
		if m.Type == MessageTypeResult {
			out = append(out, m)
		}
	}
	return out
}

func TestReleaseResultsLeavesThemUncollectedForTheWakeButDeliverable(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	row := completedChatResult(t, store, "rm-1")
	if got := resultMessages(t, store, "rm-1", 0, true); len(got) != 0 {
		t.Fatalf("a result the wake owns is delivered: %+v", got)
	}
	n, err := store.ReleaseResults(ctx, []ResultKey{row.Key()})
	if err != nil || n != 1 {
		t.Fatalf("release = %d, %v", n, err)
	}
	after, _, _ := store.ResultFor(ctx, "rm-1", "worker")
	if !after.Released || after.Collected {
		t.Fatalf("state after release: %+v", after)
	}
	if got := candidateKeys(t, store); len(got) != 0 {
		t.Fatalf("a released result wakes again: %v", got)
	}
	got := resultMessages(t, store, "rm-1", 0, true)
	if len(got) != 1 || !strings.Contains(got[0].Content, `"summary":"x"`) {
		t.Fatalf("released result in the client's delivery: %+v", got)
	}
	// Releasing twice changes nothing.
	if n, _ := store.ReleaseResults(ctx, []ResultKey{row.Key()}); n != 0 {
		t.Fatalf("second release changed %d", n)
	}
}

// The released result reaches past a delivered seq that moved on (a later
// SendMessage was acked) and is delivered once, not again after its ack.
func TestReleasedResultIsDeliveredEvenWhenTheDeliveredSeqPassedTheOriginal(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	row := completedChatResult(t, store, "rm-1")
	later, err := store.Post(ctx, "rm-1", "worker", "bir not", nil)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := store.ReleaseResults(ctx, []ResultKey{row.Key()}); err != nil || n != 1 {
		t.Fatalf("release = %d, %v", n, err)
	}
	got := resultMessages(t, store, "rm-1", later.Seq, true)
	if len(got) != 1 {
		t.Fatalf("released result after delivered seq %d: %+v", later.Seq, got)
	}
	if again := resultMessages(t, store, "rm-1", got[0].Seq, true); len(again) != 0 {
		t.Fatalf("delivered twice: %+v", again)
	}
}

func TestReleaseResultsIsExactAndSkipsCollected(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	row := completedChatResult(t, store, "rm-1")
	stale := row.Key()
	stale.Attempt++
	if n, _ := store.ReleaseResults(ctx, []ResultKey{stale}); n != 0 {
		t.Fatalf("a key of another attempt released %d", n)
	}
	if n, _ := store.MarkCollected(ctx, []ResultKey{row.Key()}); n != 1 {
		t.Fatal("not collected")
	}
	if n, _ := store.ReleaseResults(ctx, []ResultKey{row.Key()}); n != 0 {
		t.Fatalf("a collected result was released (%d)", n)
	}
	if got := resultMessages(t, store, "rm-1", 0, true); len(got) != 0 {
		t.Fatalf("collected result delivered: %+v", got)
	}
}

// Without the wake a collected result is still kept out of the client's
// delivery for good (restart, switch off); an uncollected one is delivered.
func TestCollectedResultIsNeverDeliveredToTheClient(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	collected := completedChatResult(t, store, "rm-a")
	open := completedChatResult(t, store, "rm-b")
	if n, _ := store.MarkCollected(ctx, []ResultKey{collected.Key()}); n != 1 {
		t.Fatal("not collected")
	}
	if got := resultMessages(t, store, "rm-a", 0, false); len(got) != 0 {
		t.Fatalf("wake off: a collected result is delivered: %+v", got)
	}
	if got := resultMessages(t, store, "rm-b", 0, false); len(got) != 1 {
		t.Fatalf("wake off: an uncollected result is lost: %+v (%v)", got, open.Key())
	}
}

func TestWakeFailuresAreCountedPerResult(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	row := completedChatResult(t, store, "rm-1")
	for i := 1; i <= 2; i++ {
		if err := store.NoteWakeFailure(ctx, []ResultKey{row.Key()}); err != nil {
			t.Fatal(err)
		}
		list, _ := store.UncollectedResults(ctx)
		if len(list) != 1 || list[0].Tries != i {
			t.Fatalf("tries after %d failures: %+v", i, list)
		}
	}
}

func TestWakeTriesSurviveAReopenAndRestartOnANewInvite(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "rooms.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	row := completedChatResult(t, store, "rm-1")
	if err := store.NoteWakeFailure(ctx, []ResultKey{row.Key()}); err != nil {
		t.Fatal(err)
	}
	store.Close()
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	list, _ := again.UncollectedResults(ctx)
	if len(list) != 1 || list[0].Tries != 1 {
		t.Fatalf("after a restart: %+v", list)
	}
	if _, err := again.CloseResult(ctx, "rm-1", "worker", ResultFailed, "x", ""); err != nil {
		t.Fatal(err)
	}
}

// The new columns appear on a table made before them.
func TestReleaseColumnsMigrate(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "rooms.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	completedChatResult(t, store, "rm-1")
	store.Close()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, col := range []string{"result_seq", "wake_tries"} {
		if _, err := db.Exec(`ALTER TABLE room_results DROP COLUMN ` + col); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	again, err := Open(path)
	if err != nil {
		t.Fatalf("opening a table without the columns: %v", err)
	}
	defer again.Close()
	row := completedChatResult(t, again, "rm-2")
	if got := resultMessages(t, again, "rm-2", 0, true); len(got) != 0 {
		t.Fatalf("new result delivered while the wake owns it: %+v", got)
	}
	if n, err := again.ReleaseResults(ctx, []ResultKey{row.Key()}); err != nil || n != 1 {
		t.Fatalf("release on a migrated table: %d %v", n, err)
	}
}
