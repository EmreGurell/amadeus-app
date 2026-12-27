package room

import (
	"context"
	"testing"
)

func TestSessionApprovalModeRoundTripAndClear(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if mode, err := s.SessionApprovalMode(ctx, "chat-a"); err != nil || mode != "" {
		t.Fatalf("unknown session = %q, %v; want empty", mode, err)
	}
	if err := s.SetSessionApprovalMode(ctx, "chat-a", "full_auto"); err != nil {
		t.Fatal(err)
	}
	if mode, _ := s.SessionApprovalMode(ctx, "chat-a"); mode != "full_auto" {
		t.Fatalf("mode = %q", mode)
	}
	if err := s.SetSessionApprovalMode(ctx, "chat-a", "ask"); err != nil {
		t.Fatal(err)
	}
	if mode, _ := s.SessionApprovalMode(ctx, "chat-a"); mode != "ask" {
		t.Fatalf("overwrite lost: %q", mode)
	}
	if err := s.SetSessionApprovalMode(ctx, "chat-a", ""); err != nil {
		t.Fatal(err)
	}
	if mode, _ := s.SessionApprovalMode(ctx, "chat-a"); mode != "" {
		t.Fatalf("clear lost: %q", mode)
	}
}

func TestOwnerSessionAndOwnedParticipants(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if _, err := s.CreateRoom(ctx, "rm-1", "pilot", "chat-owner", "/w", 0, 0); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"coder", "brand:claude"} {
		if _, err := s.Invite(ctx, "rm-1", id, SessionIDFor("rm-1", id), "task"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.CreateRoom(ctx, "rm-2", "pilot", "chat-other", "/w", 0, 0); err != nil {
		t.Fatal(err)
	}
	owner, found, err := s.OwnerSession(ctx, "rm-1")
	if err != nil || !found || owner != "chat-owner" {
		t.Fatalf("owner = %q, %v, %v", owner, found, err)
	}
	if _, found, _ := s.OwnerSession(ctx, "rm-missing"); found {
		t.Fatal("missing room has an owner")
	}
	got, err := s.OwnedParticipantSessions(ctx, "chat-owner")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"rm-1.coder": true, "rm-1.~brand-claude": true}
	if len(got) != len(want) {
		t.Fatalf("owned sessions = %v", got)
	}
	for _, id := range got {
		if !want[id] {
			t.Fatalf("unexpected session %q in %v", id, got)
		}
	}
}

func TestDeleteRoomForgetsTheOwnersApprovalMode(t *testing.T) {
	s, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if _, err := s.CreateRoom(ctx, "rm-d", "pilot", "chat-owner", "/w", 0, 0); err != nil {
		t.Fatal(err)
	}
	for session, mode := range map[string]string{"chat-owner": "full_auto", "chat-other": "full_auto"} {
		if err := s.SetSessionApprovalMode(ctx, session, mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CloseRoom(ctx, "rm-d", "pilot", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRoom(ctx, "rm-d"); err != nil {
		t.Fatal(err)
	}
	if mode, _ := s.SessionApprovalMode(ctx, "chat-owner"); mode != "" {
		t.Fatalf("deleted room's owner kept mode %q", mode)
	}
	if mode, _ := s.SessionApprovalMode(ctx, "chat-other"); mode != "full_auto" {
		t.Fatalf("another conversation's mode was dropped: %q", mode)
	}
}
