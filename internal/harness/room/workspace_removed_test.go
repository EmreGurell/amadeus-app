package room

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

func removedFixture(t *testing.T) (*Store, context.Context) {
	t.Helper()
	s, _ := openGoalStore(t)
	ctx := context.Background()
	if _, err := s.CreateRoom(ctx, "rm1", "amadeus", "chat-1", "/parent", 10, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Invite(ctx, "rm1", "coder", SessionIDFor("rm1", "coder"), "task"); err != nil {
		t.Fatal(err)
	}
	return s, ctx
}

func TestMarkWorkspaceRemovedOnlyFromUsableStates(t *testing.T) {
	s, ctx := removedFixture(t)
	if _, _, err := s.PutWorkspace(ctx, testWorkspace("rm1", "coder")); err != nil {
		t.Fatal(err)
	}
	for _, from := range []string{WorkspaceActive, WorkspaceFinished} {
		if err := s.SetWorkspaceState(ctx, "rm1", "coder", from, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE room_workspaces SET state = ?`, from); err != nil {
			t.Fatal(err)
		}
		if err := s.MarkWorkspaceRemoved(ctx, "rm1", "coder"); err != nil {
			t.Fatalf("from %s: %v", from, err)
		}
		w, _, _ := s.WorkspaceFor(ctx, "rm1", "coder")
		if w.State != WorkspaceRemoved {
			t.Fatalf("from %s: state %s", from, w.State)
		}
		if err := s.MarkWorkspaceRemoved(ctx, "rm1", "coder"); err != nil {
			t.Fatalf("twice: %v", err)
		}
	}
	for _, from := range []string{WorkspaceCreating, WorkspaceBroken} {
		if _, err := s.db.ExecContext(ctx, `UPDATE room_workspaces SET state = ?`, from); err != nil {
			t.Fatal(err)
		}
		if err := s.MarkWorkspaceRemoved(ctx, "rm1", "coder"); err == nil {
			t.Fatalf("a %s record must not be marked removed", from)
		}
		if w, _, _ := s.WorkspaceFor(ctx, "rm1", "coder"); w.State != from {
			t.Fatalf("%s record changed to %s", from, w.State)
		}
	}
}

func TestRemovedWorkspaceTakesNoSeatAndIsReplacedByANewOne(t *testing.T) {
	s, ctx := removedFixture(t)
	if _, _, err := s.PutWorkspace(ctx, testWorkspace("rm1", "coder")); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkWorkspaceRemoved(ctx, "rm1", "coder"); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CountWorkspaces(ctx, "rm1"); n != 0 {
		t.Fatalf("a removed record counts: %d", n)
	}
	fresh := testWorkspace("rm1", "coder")
	fresh.BaseSHA = "def456"
	fresh.Path = "/work/workers/new"
	fresh.WorktreeRoot = "/work/workers/new"
	seat, taken, err := s.ReserveWorkspace(ctx, fresh, 4)
	if err != nil || !taken {
		t.Fatalf("reserve over a removed record: %+v %v %v", seat, taken, err)
	}
	if seat.State != WorkspaceCreating || seat.BaseSHA != "def456" || seat.Path != "/work/workers/new" || seat.HeadSHA != "def456" || seat.CommitError != "" {
		t.Fatalf("the seat is not the new worktree: %+v", seat)
	}
	if _, err := s.ActivateWorkspace(ctx, "rm1", "coder", "/work/workers/new"); err != nil {
		t.Fatal(err)
	}
}

func TestReserveOverARemovedRecordStillObeysTheLimit(t *testing.T) {
	s, ctx := removedFixture(t)
	if _, _, err := s.PutWorkspace(ctx, testWorkspace("rm1", "coder")); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkWorkspaceRemoved(ctx, "rm1", "coder"); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"a", "b"} {
		if _, _, err := s.PutWorkspace(ctx, testWorkspace("rm1", a)); err != nil {
			t.Fatal(err)
		}
	}
	_, _, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", "coder"), 2)
	if !errors.Is(err, ErrWorkspaceLimit) {
		t.Fatalf("limit: %v", err)
	}
	if w, _, _ := s.WorkspaceFor(ctx, "rm1", "coder"); w.State != WorkspaceRemoved {
		t.Fatalf("the removed record changed to %s", w.State)
	}
}

// A failed re-invite gives its seat back, but the worker stays a removed one: a
// worker that was a member before must never end up with no record, since it
// would then run in the inviting agent's directory.
func TestReleasingAReinviteSeatLeavesTheRemovedRecord(t *testing.T) {
	s, ctx := removedFixture(t)
	if _, _, err := s.PutWorkspace(ctx, testWorkspace("rm1", "coder")); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkWorkspaceRemoved(ctx, "rm1", "coder"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", "coder"), 4); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseWorkspace(ctx, "rm1", "coder"); err != nil {
		t.Fatal(err)
	}
	if w, found, _ := s.WorkspaceFor(ctx, "rm1", "coder"); !found || w.State != WorkspaceRemoved {
		t.Fatalf("after the release: %+v found=%v", w, found)
	}
	// Same for what a crashed re-invite left (settled at start).
	if _, _, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", "coder"), 4); err != nil {
		t.Fatal(err)
	}
	if err := s.DropUnsettledWorkspace(ctx, "rm1", "coder"); err != nil {
		t.Fatal(err)
	}
	if w, found, _ := s.WorkspaceFor(ctx, "rm1", "coder"); !found || w.State != WorkspaceRemoved {
		t.Fatalf("after the settle: %+v found=%v", w, found)
	}
}

// A seat of a worker that was never a member (the first invite failed) still goes.
func TestReleasingAFirstInviteSeatDeletesTheRecord(t *testing.T) {
	s, ctx := removedFixture(t)
	if _, _, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", "stranger"), 4); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseWorkspace(ctx, "rm1", "stranger"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := s.WorkspaceFor(ctx, "rm1", "stranger"); found {
		t.Fatal("the seat of a never-invited worker must go")
	}
}

func TestCleanupCandidatesCarryTheRoomAndMembership(t *testing.T) {
	s, ctx := removedFixture(t)
	if _, err := s.Invite(ctx, "rm1", "gone", SessionIDFor("rm1", "gone"), "task"); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"coder", "gone", "orphan"} {
		if _, _, err := s.PutWorkspace(ctx, testWorkspace("rm1", a)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.FinishWorkspace(ctx, "rm1", "coder", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Leave(ctx, "rm1", "gone", "closed"); err != nil {
		t.Fatal(err)
	}
	// A removed and a creating record are no candidates.
	if _, _, err := s.PutWorkspace(ctx, testWorkspace("rm1", "done")); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkWorkspaceRemoved(ctx, "rm1", "done"); err != nil {
		t.Fatal(err)
	}
	got, err := s.CleanupCandidates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byAgent := map[string]WorkspaceCandidate{}
	for _, c := range got {
		byAgent[c.AgentID] = c
	}
	if len(byAgent) != 3 {
		t.Fatalf("candidates: %+v", got)
	}
	if c := byAgent["coder"]; c.RoomStatus != StatusOpen || c.Left || c.State != WorkspaceFinished {
		t.Fatalf("coder: %+v", c)
	}
	if c := byAgent["gone"]; !c.Left {
		t.Fatalf("gone: %+v", c)
	}
	if c := byAgent["orphan"]; c.Left || c.RoomStatus != StatusOpen {
		t.Fatalf("orphan (never a member): %+v", c)
	}
	if err := s.CloseRoom(ctx, "rm1", "amadeus", "bye"); err != nil {
		t.Fatalf("close: %v", err)
	}
	got, _ = s.CleanupCandidates(ctx)
	for _, c := range got {
		if c.RoomStatus == StatusOpen {
			t.Fatalf("room status not carried: %+v", c)
		}
	}
}

// A database made by H6.2a has room_workspaces without prev_state: opening it adds
// the column, keeps the rows, and the removed handling works on it.
func TestH62aWorkspaceTableGainsPrevState(t *testing.T) {
	s, path := openGoalStore(t)
	ctx := context.Background()
	if _, err := s.CreateRoom(ctx, "rm1", "amadeus", "chat-1", "/parent", 10, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Invite(ctx, "rm1", "coder", SessionIDFor("rm1", "coder"), "task"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PutWorkspace(ctx, testWorkspace("rm1", "coder")); err != nil {
		t.Fatal(err)
	}
	s.Close()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE room_workspaces DROP COLUMN prev_state`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err = Open(path)
	if err != nil {
		t.Fatalf("opening the H6.2a database: %v", err)
	}
	defer s.Close()
	w, found, err := s.WorkspaceFor(ctx, "rm1", "coder")
	if err != nil || !found || w.Branch != testWorkspace("rm1", "coder").Branch {
		t.Fatalf("the H6.2a row changed: %+v %v %v", w, found, err)
	}
	if err := s.MarkWorkspaceRemoved(ctx, "rm1", "coder"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", "coder"), 4); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseWorkspace(ctx, "rm1", "coder"); err != nil {
		t.Fatal(err)
	}
	if w, _, _ := s.WorkspaceFor(ctx, "rm1", "coder"); w.State != WorkspaceRemoved {
		t.Fatalf("after the migration: %s", w.State)
	}
}

// Nothing but a new reservation brings a removed record back.
func TestRemovedWorkspaceIsNotRevivedByAStateChange(t *testing.T) {
	s, ctx := removedFixture(t)
	if _, _, err := s.PutWorkspace(ctx, testWorkspace("rm1", "coder")); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkWorkspaceRemoved(ctx, "rm1", "coder"); err != nil {
		t.Fatal(err)
	}
	_ = s.SetWorkspaceState(ctx, "rm1", "coder", WorkspaceActive, "")
	_ = s.FinishWorkspace(ctx, "rm1", "coder", "x", "")
	if _, err := s.ReactivateWorkspace(ctx, "rm1", "coder", 4); err == nil {
		t.Fatal("a removed worktree must not reactivate")
	}
	if w, _, _ := s.WorkspaceFor(ctx, "rm1", "coder"); w.State != WorkspaceRemoved {
		t.Fatalf("state %s", w.State)
	}
}
