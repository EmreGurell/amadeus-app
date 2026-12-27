package room

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

// A file or a page has no text of its own: the room's preview, its sender and
// time with it, stays on the message before. A notice is its own preview.
func TestFilesAndPagesDoNotTakeTheRoomsPreview(t *testing.T) {
	s := openFile(t)
	ctx := context.Background()
	if _, err := s.CreateRoomWithKind(ctx, "g", "a", "g.a", t.TempDir(), 0, 0, KindGroup); err != nil {
		t.Fatal(err)
	}
	said, err := s.Post(ctx, "g", "a", "bitti, rapor ekte", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, messageType := range []string{MessageTypeUserFile, MessageTypeUserArtifact} {
		if err := s.PostDelivery(ctx, "g", "b", "t1", messageType, "", json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
		last, found, err := s.LastMessage(ctx, "g")
		if err != nil || !found || last.Seq != said.Seq || last.Content != said.Content || last.AgentID != "a" || !last.CreatedAt.Equal(said.CreatedAt) {
			t.Fatalf("after a %s: %+v (%v)", messageType, last, err)
		}
	}
	if err := s.PostDelivery(ctx, "g", "b", "t1", MessageTypeUserNotice, "haber", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	last, _, err := s.LastMessage(ctx, "g")
	if err != nil || last.Type != MessageTypeUserNotice || last.Content != "haber" || last.AgentID != "b" {
		t.Fatalf("after a notice: %+v (%v)", last, err)
	}
}

// A group's participants run at the same time: their deliveries do not turn one
// another away.
func TestDeliveriesAtOnceAreAllKept(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "rooms.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	if _, err := s.CreateRoomWithKind(ctx, "g", "a", "g.a", t.TempDir(), 0, 0, KindGroup); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			turn := fmt.Sprintf("t%d", i)
			if err := s.PostDelivery(ctx, "g", "a", turn, MessageTypeUserNotice, "haber", json.RawMessage(`{"id":"`+turn+`"}`)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	messages, err := s.Messages(ctx, "g", 0, 0)
	if err != nil || len(messages) != 40 {
		t.Fatalf("%d messages (%v)", len(messages), err)
	}
	for _, m := range messages {
		if string(m.Delivery) != `{"id":"`+m.TurnID+`"}` {
			t.Fatalf("seq %d of %s has %s", m.Seq, m.TurnID, m.Delivery)
		}
	}
}
