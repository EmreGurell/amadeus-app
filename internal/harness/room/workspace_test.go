package room

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func testWorkspace(roomID, agentID string) Workspace {
	return Workspace{
		RoomID: roomID, AgentID: agentID, Path: "/work/workers/" + roomID + "-" + agentID,
		RepoDir: "/repo", Branch: "amadeus/" + roomID + "-" + agentID, BaseSHA: "abc123",
		WorktreeRoot: "/work/workers/" + roomID + "-" + agentID, CommonDir: "/repo/.git",
	}
}

func TestWorkspaceRecordRoundTripAndFallback(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	if _, err := s.CreateRoom(ctx, "rm1", "amadeus", "chat-1", "/parent", 10, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Invite(ctx, "rm1", "coder", SessionIDFor("rm1", "coder"), "task"); err != nil {
		t.Fatal(err)
	}

	// No record: the fallback comes back untouched.
	got, err := s.WorkDirFor(ctx, "rm1", "coder", "/parent")
	if err != nil || got != "/parent" {
		t.Fatalf("no record: %q %v, want the fallback", got, err)
	}

	w, created, err := s.PutWorkspace(ctx, testWorkspace("rm1", "coder"))
	if err != nil || !created {
		t.Fatalf("PutWorkspace: %+v %v %v", w, created, err)
	}
	if w.State != WorkspaceActive || w.HeadSHA != "abc123" || w.CreatedAt.IsZero() {
		t.Fatalf("defaults wrong: %+v", w)
	}
	got, err = s.WorkDirFor(ctx, "rm1", "coder", "/parent")
	if err != nil || got != w.Path {
		t.Fatalf("with record: %q %v, want %q", got, err, w.Path)
	}
	// Another agent of the same room and the same agent of another room keep the fallback.
	for _, c := range [][2]string{{"rm1", "other"}, {"rm2", "coder"}} {
		if got, _ := s.WorkDirFor(ctx, c[0], c[1], "/parent"); got != "/parent" {
			t.Fatalf("%v got %q, want the fallback", c, got)
		}
	}
	// By session id, the form the dispatch paths have.
	if got, err := s.WorkDirForSession(ctx, SessionIDFor("rm1", "coder"), "/parent"); err != nil || got != w.Path {
		t.Fatalf("WorkDirForSession = %q %v", got, err)
	}
	if got, _ := s.WorkDirForSession(ctx, "chat-xyz", "/parent"); got != "/parent" {
		t.Fatalf("a session outside any record = %q", got)
	}
}

func TestPutWorkspaceKeepsTheFirstRecord(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	first, _, err := s.PutWorkspace(ctx, testWorkspace("rm1", "coder"))
	if err != nil {
		t.Fatal(err)
	}
	again := testWorkspace("rm1", "coder")
	again.Path, again.Branch = "/elsewhere", "other"
	got, created, err := s.PutWorkspace(ctx, again)
	if err != nil || created {
		t.Fatalf("second put: created=%v err=%v", created, err)
	}
	if got.Path != first.Path || got.Branch != first.Branch {
		t.Fatalf("the record changed: %+v", got)
	}
	n, err := s.CountWorkspaces(ctx, "rm1")
	if err != nil || n != 1 {
		t.Fatalf("count = %d %v", n, err)
	}
}

func TestWorkspaceStateAndHead(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	if _, _, err := s.PutWorkspace(ctx, testWorkspace("rm1", "coder")); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWorkspaceState(ctx, "rm1", "coder", WorkspaceFinished, "def456"); err != nil {
		t.Fatal(err)
	}
	w, found, err := s.WorkspaceFor(ctx, "rm1", "coder")
	if err != nil || !found || w.State != WorkspaceFinished || w.HeadSHA != "def456" {
		t.Fatalf("after finish: %+v %v %v", w, found, err)
	}
	// An empty head leaves the recorded one alone.
	if err := s.SetWorkspaceState(ctx, "rm1", "coder", WorkspaceActive, ""); err != nil {
		t.Fatal(err)
	}
	w, _, _ = s.WorkspaceFor(ctx, "rm1", "coder")
	if w.State != WorkspaceActive || w.HeadSHA != "def456" {
		t.Fatalf("after reactivation: %+v", w)
	}
	if err := s.SetWorkspaceState(ctx, "rm1", "coder", "bogus", ""); err == nil {
		t.Fatal("an unknown state was accepted")
	}
	list, err := s.WorkspacesFor(ctx, "rm1")
	if err != nil || len(list) != 1 {
		t.Fatalf("WorkspacesFor = %+v %v", list, err)
	}
}

// An old rooms.db has no room_workspaces table: opening it adds the table and
// touches nothing else; a room without a record behaves exactly as before.
func TestOldDatabaseGainsWorkspaceTable(t *testing.T) {
	s, path := openGoalStore(t)
	ctx := context.Background()
	if _, err := s.CreateRoom(ctx, "rm-old", "amadeus", "amadeus-session", "/repo", 10, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Invite(ctx, "rm-old", "coder", SessionIDFor("rm-old", "coder"), "task"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE room_workspaces`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err = Open(path)
	if err != nil {
		t.Fatalf("opening the old database: %v", err)
	}
	defer s.Close()
	rm, err := s.Get(ctx, "rm-old")
	if err != nil || rm.WorkDir != "/repo" {
		t.Fatalf("old room changed: %+v %v", rm, err)
	}
	parts, err := s.Participants(ctx, "rm-old")
	if err != nil || len(parts) != 2 {
		t.Fatalf("participants changed: %+v %v", parts, err)
	}
	if got, err := s.WorkDirFor(ctx, "rm-old", "coder", rm.WorkDir); err != nil || got != "/repo" {
		t.Fatalf("old room workdir = %q %v", got, err)
	}
	// A record survives a reopen.
	if _, _, err := s.PutWorkspace(ctx, testWorkspace("rm-old", "coder")); err != nil {
		t.Fatal(err)
	}
	s.Close()
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if got, _ := again.WorkDirFor(ctx, "rm-old", "coder", "/repo"); got != testWorkspace("rm-old", "coder").Path {
		t.Fatalf("record lost over a reopen: %q", got)
	}
}

// Five invites at once into a room with room for four: the count and the seat
// are one transaction, so exactly four succeed.
func TestReserveWorkspaceIsAtomicAtTheLimit(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	results := make([]error, 5)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, results[i] = s.ReserveWorkspace(ctx, testWorkspace("rm1", fmt.Sprintf("w%d", i)), 4)
		}()
	}
	wg.Wait()
	ok, limited := 0, 0
	for _, err := range results {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrWorkspaceLimit):
			limited++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if ok != 4 || limited != 1 {
		t.Fatalf("%d reserved, %d refused; want 4 and 1", ok, limited)
	}
	if n, _ := s.CountWorkspaces(ctx, "rm1"); n != 4 {
		t.Fatalf("count = %d", n)
	}
}

// Only active and creating worktrees fill the limit: a finished one does not.
func TestWorkspaceLimitCountsOnlyLiveOnes(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	for i := 0; i < 4; i++ {
		if _, _, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", fmt.Sprintf("w%d", i)), 4); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", "w4"), 4); !errors.Is(err, ErrWorkspaceLimit) {
		t.Fatalf("fifth = %v, want the limit", err)
	}
	// A seat that is still being made counts; once activated and finished it does not.
	if _, err := s.ActivateWorkspace(ctx, "rm1", "w0", "/real/w0"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWorkspaceState(ctx, "rm1", "w0", WorkspaceFinished, "h"); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CountWorkspaces(ctx, "rm1"); n != 3 {
		t.Fatalf("count = %d, want 3 (the finished one is not live)", n)
	}
	if _, _, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", "w4"), 4); err != nil {
		t.Fatalf("a seat freed by a finished worker was refused: %v", err)
	}
	// The same worker asking again gets its record, no second seat.
	got, created, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", "w4"), 4)
	if err != nil || created || got.AgentID != "w4" {
		t.Fatalf("again: %+v %v %v", got, created, err)
	}
}

func TestReleaseOnlyDropsACreatingSeat(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	if _, _, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", "a"), 4); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ActivateWorkspace(ctx, "rm1", "a", "/real/a"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseWorkspace(ctx, "rm1", "a"); err != nil {
		t.Fatal(err)
	}
	if w, found, _ := s.WorkspaceFor(ctx, "rm1", "a"); !found || w.Path != "/real/a" || w.State != WorkspaceActive {
		t.Fatalf("an active record was released: %+v %v", w, found)
	}
	if _, _, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", "b"), 4); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseWorkspace(ctx, "rm1", "b"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := s.WorkspaceFor(ctx, "rm1", "b"); found {
		t.Fatal("the creating seat survived its release")
	}
}

// A crash between the seat and the worktree leaves a creating row. Opening the
// store keeps it (git has to be asked what was made: tools.RecoverWorkspaces does
// that, with the repository); it is listed for that and counts against the room.
func TestOpenKeepsCreatingSeatsForTheRecovery(t *testing.T) {
	s, path := openGoalStore(t)
	ctx := context.Background()
	for _, id := range []string{"gone", "kept"} {
		if _, _, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", id), 4); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", "active"), 4); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ActivateWorkspace(ctx, "rm1", "active", "/nowhere/active"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	creating, err := again.UnsettledWorkspaces(ctx)
	if err != nil || len(creating) != 2 {
		t.Fatalf("creating = %+v %v, want the two seats", creating, err)
	}
	if _, found, _ := again.WorkspaceFor(ctx, "rm1", "active"); !found {
		t.Fatal("an active record was dropped")
	}
}

// --- review fixes (H6.2a round 2) ---

func TestWorkspaceRecordCarriesItsRootAndGitDir(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	w, _, err := s.PutWorkspace(ctx, testWorkspace("rm1", "coder"))
	if err != nil {
		t.Fatal(err)
	}
	if w.WorktreeRoot != "/work/workers/rm1-coder" || w.CommonDir != "/repo/.git" {
		t.Fatalf("record = %+v", w)
	}
	for name, mutate := range map[string]func(*Workspace){
		"no root":   func(w *Workspace) { w.WorktreeRoot = "" },
		"no common": func(w *Workspace) { w.CommonDir = "" },
	} {
		bad := testWorkspace("rm1", "other")
		mutate(&bad)
		if _, _, err := s.ReserveWorkspace(ctx, bad, 4); err == nil {
			t.Fatalf("%s: a reservation without it was accepted", name)
		}
		if _, _, err := s.PutWorkspace(ctx, bad); err == nil {
			t.Fatalf("%s: a record without it was accepted", name)
		}
	}
}

// finished -> active takes a seat like a new worktree does.
func TestReactivateWorkspaceTakesASeat(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	for _, id := range []string{"a", "b", "c", "d"} {
		if _, _, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", id), 4); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ActivateWorkspace(ctx, "rm1", id, "/real/"+id); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetWorkspaceState(ctx, "rm1", "a", WorkspaceFinished, ""); err != nil {
		t.Fatal(err)
	}
	// The freed seat is taken by a fifth worker.
	if _, _, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", "e"), 4); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ActivateWorkspace(ctx, "rm1", "e", "/real/e"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReactivateWorkspace(ctx, "rm1", "a", 4); !errors.Is(err, ErrWorkspaceLimit) {
		t.Fatalf("reactivation with four live = %v, want the limit", err)
	}
	if w, _, _ := s.WorkspaceFor(ctx, "rm1", "a"); w.State != WorkspaceFinished {
		t.Fatalf("the refused worker's state changed: %+v", w)
	}
	// A seat frees up: it goes through. An active one is a no-op that takes no seat.
	if err := s.SetWorkspaceState(ctx, "rm1", "b", WorkspaceFinished, ""); err != nil {
		t.Fatal(err)
	}
	w, err := s.ReactivateWorkspace(ctx, "rm1", "a", 4)
	if err != nil || w.State != WorkspaceActive {
		t.Fatalf("reactivation = %+v %v", w, err)
	}
	if _, err := s.ReactivateWorkspace(ctx, "rm1", "a", 4); err != nil {
		t.Fatalf("an active worker asked again: %v", err)
	}
	if n, _ := s.CountWorkspaces(ctx, "rm1"); n != 4 {
		t.Fatalf("count = %d, want 4", n)
	}
	if _, err := s.ReactivateWorkspace(ctx, "rm1", "nobody", 4); err == nil {
		t.Fatal("a worker without a record was reactivated")
	}
}

func TestReactivationsAtOnceNeverPassTheLimit(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	for _, id := range []string{"a", "b", "c", "d", "e", "f"} {
		if _, _, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", id), 4); err != nil {
			if errors.Is(err, ErrWorkspaceLimit) {
				// Make room first: finish the earlier ones.
				for _, old := range []string{"a", "b"} {
					_ = s.SetWorkspaceState(ctx, "rm1", old, WorkspaceFinished, "")
				}
				if _, _, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", id), 4); err != nil {
					t.Fatal(err)
				}
			} else {
				t.Fatal(err)
			}
		}
		if _, err := s.ActivateWorkspace(ctx, "rm1", id, "/real/"+id); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"a", "b", "c", "d", "e", "f"} {
		_ = s.SetWorkspaceState(ctx, "rm1", id, WorkspaceFinished, "")
	}
	var wg sync.WaitGroup
	results := make([]error, 6)
	for i, id := range []string{"a", "b", "c", "d", "e", "f"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, results[i] = s.ReactivateWorkspace(ctx, "rm1", id, 4)
		}()
	}
	wg.Wait()
	ok := 0
	for _, err := range results {
		if err == nil {
			ok++
		} else if !errors.Is(err, ErrWorkspaceLimit) {
			t.Fatal(err)
		}
	}
	if n, _ := s.CountWorkspaces(ctx, "rm1"); ok != 4 || n != 4 {
		t.Fatalf("%d reactivated, count %d; want 4", ok, n)
	}
}

// A seat whose worktree could not be taken back stays as a broken record: not
// counted, not usable, with the reason.
func TestBrokenWorkspaceIsKeptButNotCounted(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	if _, _, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", "a"), 4); err != nil {
		t.Fatal(err)
	}
	if err := s.BreakWorkspace(ctx, "rm1", "a", "git worktree remove: locked"); err != nil {
		t.Fatal(err)
	}
	w, found, _ := s.WorkspaceFor(ctx, "rm1", "a")
	if !found || w.State != WorkspaceBroken || !strings.Contains(w.CommitError, "locked") {
		t.Fatalf("record = %+v %v", w, found)
	}
	if n, _ := s.CountWorkspaces(ctx, "rm1"); n != 0 {
		t.Fatalf("count = %d, a broken record must not fill the room", n)
	}
	// Release does not drop it, reservation hands it back, reactivation refuses it.
	if err := s.ReleaseWorkspace(ctx, "rm1", "a"); err != nil {
		t.Fatal(err)
	}
	if got, created, err := s.ReserveWorkspace(ctx, testWorkspace("rm1", "a"), 4); err != nil || created || got.State != WorkspaceBroken {
		t.Fatalf("reserve over a broken record = %+v %v %v", got, created, err)
	}
	if _, err := s.ReactivateWorkspace(ctx, "rm1", "a", 4); err == nil {
		t.Fatal("a broken worktree was reactivated")
	}
	if _, err := s.ActivateWorkspace(ctx, "rm1", "a", "/x"); err == nil {
		t.Fatal("a broken worktree was activated")
	}
}

func TestFinishWorkspaceRecordsTheCommitError(t *testing.T) {
	s, _ := openGoalStore(t)
	ctx := context.Background()
	if _, _, err := s.PutWorkspace(ctx, testWorkspace("rm1", "coder")); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishWorkspace(ctx, "rm1", "coder", "h1", "index.lock exists"); err != nil {
		t.Fatal(err)
	}
	w, _, _ := s.WorkspaceFor(ctx, "rm1", "coder")
	if w.State != WorkspaceFinished || w.HeadSHA != "h1" || w.CommitError != "index.lock exists" {
		t.Fatalf("record = %+v", w)
	}
	if err := s.FinishWorkspace(ctx, "rm1", "coder", "h2", ""); err != nil {
		t.Fatal(err)
	}
	if w, _, _ = s.WorkspaceFor(ctx, "rm1", "coder"); w.CommitError != "" || w.HeadSHA != "h2" {
		t.Fatalf("the error was not cleared: %+v", w)
	}
}
