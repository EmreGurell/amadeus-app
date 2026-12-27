package room

import (
	"context"
	"path/filepath"
	"testing"
)

// H2.9d fix 1: a chat's ToolSearch decision (deferred external tools or not)
// is recorded once and survives a reopen; the first record holds.
func TestSessionToolSearchDecisionSurvivesAReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rooms.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, recorded, err := s.SessionToolSearch(ctx, "chat-a"); err != nil || recorded {
		t.Fatalf("unknown session: recorded=%v err=%v", recorded, err)
	}
	if err := s.SetSessionToolSearch(ctx, "chat-a", true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionToolSearch(ctx, "chat-b", false); err != nil {
		t.Fatal(err)
	}
	// A second record does not change the first: the decision is made once.
	if err := s.SetSessionToolSearch(ctx, "chat-a", false); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for id, want := range map[string]bool{"chat-a": true, "chat-b": false} {
		deferred, recorded, err := s.SessionToolSearch(ctx, id)
		if err != nil || !recorded || deferred != want {
			t.Fatalf("%s: deferred=%v recorded=%v err=%v", id, deferred, recorded, err)
		}
	}
	if err := s.SetSessionToolSearch(ctx, "", true); err == nil {
		t.Fatal("an empty session id accepted")
	}
}
