package sessionlog

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestPendingApprovalEventsKeepOriginalWaitAndDeduplicateID(t *testing.T) {
	store, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	first := time.Now().Add(-12 * time.Minute)
	for _, created := range []time.Time{first, time.Now()} {
		if _, err := store.Append(ctx, Event{SessionID: "s", TurnID: "t", ItemID: "permission", Type: ApprovalAsked,
			Payload: json.RawMessage(`{"tool":"bash","summary":"go build"}`), CreatedAt: created}); err != nil {
			t.Fatal(err)
		}
	}
	pending, err := store.PendingApprovalEvents(ctx, "s")
	if err != nil || len(pending) != 1 || !pending[0].CreatedAt.Equal(first) {
		t.Fatal("replayed permission duplicated or restarted its wait")
	}
	if _, err := store.Append(ctx, Event{SessionID: "s", TurnID: "t", ItemID: "permission", Type: ApprovalDecided}); err != nil {
		t.Fatal(err)
	}
	pending, err = store.PendingApprovalEvents(ctx, "s")
	if err != nil || len(pending) != 0 {
		t.Fatal("resolved permission remained pending")
	}
}
