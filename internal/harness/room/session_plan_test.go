package room

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// H5.1f: a chat's plan mode outlives its turn and the gateway: it is kept on
// disk beside the chat's approval mode, set with who put it there and why,
// and cleared by the approval of a plan or the person.
func TestSessionPlanModeSurvivesAReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rooms.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if p, err := s.SessionPlanMode(ctx, "chat-a"); err != nil || p.On {
		t.Fatalf("unknown session = %+v, %v", p, err)
	}
	before := time.Now().Add(-time.Second)
	if err := s.SetSessionPlanMode(ctx, "chat-a", PlanSourceModel, "geniş değişiklik"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionApprovalMode(ctx, "chat-a", "full_auto"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// The gateway starts again: the same file.
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p, err := s.SessionPlanMode(ctx, "chat-a")
	if err != nil || !p.On || p.Source != PlanSourceModel || p.Reason != "geniş değişiklik" || p.UpdatedAt.Before(before) {
		t.Fatalf("after reopen %+v, %v", p, err)
	}
	if mode, _ := s.SessionApprovalMode(ctx, "chat-a"); mode != "full_auto" {
		t.Fatalf("the approval mode moved: %q", mode)
	}
	// The person turns it on again: the source is theirs now.
	if err := s.SetSessionPlanMode(ctx, "chat-a", PlanSourceUser, ""); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.SessionPlanMode(ctx, "chat-a"); !p.On || p.Source != PlanSourceUser || p.Reason != "" {
		t.Fatalf("overwrite %+v", p)
	}
	if err := s.ClearSessionPlanMode(ctx, "chat-a"); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.SessionPlanMode(ctx, "chat-a"); p.On {
		t.Fatalf("clear lost: %+v", p)
	}
	// Clearing twice, or a chat that never had it, is no error.
	if err := s.ClearSessionPlanMode(ctx, "chat-a"); err != nil {
		t.Fatal(err)
	}
	if mode, _ := s.SessionApprovalMode(ctx, "chat-a"); mode != "full_auto" {
		t.Fatalf("clearing plan mode touched the approval mode: %q", mode)
	}
}

func TestSessionPlanModeRefusesBadInput(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "rooms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if err := s.SetSessionPlanMode(ctx, "", PlanSourceUser, ""); err == nil {
		t.Fatal("empty session accepted")
	}
	if err := s.SetSessionPlanMode(ctx, "chat-a", "someone", ""); err == nil {
		t.Fatal("unknown source accepted")
	}
	if p, _ := s.SessionPlanMode(ctx, "chat-a"); p.On {
		t.Fatal("a refused write was kept")
	}
}
