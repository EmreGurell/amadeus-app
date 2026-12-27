package httpapi

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/room"
	"amadeus/internal/taskrunner"
	"amadeus/internal/worktree"
)

// fakeTaskRunnerDispatcher is a lightweight tools.RoomDispatcher stand-in - a
// real room.Store (in-memory sqlite) is cheap enough to use directly, but
// spinning up the full engine/harness fixture (newRoomHarnessFixture) just to
// prove taskRunnerRoomClient calls Create/Dispatch/Get with the right
// arguments would be testing the engine a second time, not this adapter.
type fakeTaskRunnerDispatcher struct {
	err   error
	calls []dispatchArgs
}

type dispatchArgs struct {
	AgentID, SessionID, WorkDir, Prompt string
	PreApproved                         []string
}

func (f *fakeTaskRunnerDispatcher) Dispatch(_ context.Context, agentID, sessionID, workDir, prompt string, preApproved []string) error {
	f.calls = append(f.calls, dispatchArgs{agentID, sessionID, workDir, prompt, preApproved})
	return f.err
}

func newTaskRunnerRoomsFixture(t *testing.T) (*taskRunnerRoomClient, *RoomsDeps, *fakeTaskRunnerDispatcher) {
	t.Helper()
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatalf("room.OpenMemory: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{ID: "coder", Name: "Coder", Brand: "claude", Engine: agents.EngineNative}); err != nil {
		t.Fatalf("agent Add: %v", err)
	}

	dispatcher := &fakeTaskRunnerDispatcher{}
	rooms := &RoomsDeps{
		Store: store, Dispatcher: dispatcher, Agents: agentTable,
		WorktreeBaseDir: t.TempDir(), MaxTurns: room.DefaultMaxTurns, MaxCostUSD: room.DefaultMaxCostUSD,
	}
	client := NewTaskRunnerRoomClient(rooms, []string{rooms.WorktreeBaseDir}).(*taskRunnerRoomClient)
	return client, rooms, dispatcher
}

func TestTaskRunnerRoomClient_CreateDispatchesAndReturnsSnapshot(t *testing.T) {
	client, _, dispatcher := newTaskRunnerRoomsFixture(t)
	ctx := context.Background()

	snap, err := client.Create(ctx, taskrunner.RoomCreate{
		TargetAgentID: "coder", Task: "bitir", RoomID: "room-1", RepoDir: testGitRepo(t),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if snap.ID != "room-1" || snap.Status != "open" {
		t.Fatalf("snapshot = %+v", snap)
	}
	if len(dispatcher.calls) != 1 || dispatcher.calls[0].AgentID != "coder" || dispatcher.calls[0].Prompt != "bitir" {
		t.Fatalf("dispatch çağrıları = %+v", dispatcher.calls)
	}
}

// Amadeus#27 6e-1: a fresh worktree's StartCommitSHA must be the repo's
// REAL current HEAD, not a literal "HEAD" that would go stale.
func TestTaskRunnerRoomClient_CreateRecordsTheRealStartCommitSHA(t *testing.T) {
	client, _, _ := newTaskRunnerRoomsFixture(t)
	repoDir := testGitRepo(t)
	wantSHA, err := worktree.ResolveRef(repoDir, "HEAD")
	if err != nil {
		t.Fatalf("ResolveRef: %v", err)
	}

	snap, err := client.Create(context.Background(), taskrunner.RoomCreate{
		TargetAgentID: "coder", Task: "bitir", RoomID: "room-1", RepoDir: repoDir,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if snap.StartCommitSHA != wantSHA {
		t.Fatalf("StartCommitSHA = %q, want %q (repo's real HEAD)", snap.StartCommitSHA, wantSHA)
	}
	if len(snap.StartCommitSHA) != 40 {
		t.Fatalf("StartCommitSHA = %q, want a full 40-char SHA", snap.StartCommitSHA)
	}
}

func TestTaskRunnerRoomClient_CreateRejectsUnknownAgent(t *testing.T) {
	client, _, _ := newTaskRunnerRoomsFixture(t)
	_, err := client.Create(context.Background(), taskrunner.RoomCreate{
		TargetAgentID: "no-such-agent", Task: "bitir", RoomID: "room-1", RepoDir: testGitRepo(t),
	})
	assertRoomOpStatus(t, err, 400)
}

func TestTaskRunnerRoomClient_CreateOnExistingWorkDirSkipsWorktree(t *testing.T) {
	client, rooms, dispatcher := newTaskRunnerRoomsFixture(t)
	// continue_of_task_id's WorkDir is a PRIOR room's own worktree, which by
	// construction already lives under WorktreeBaseDir - a workdir outside
	// every allowed root is rejected regardless of continuation, and that is
	// covered separately (validateWorkdir's own tests), not this adapter's.
	existing := filepath.Join(rooms.WorktreeBaseDir, "continuation")
	if err := os.MkdirAll(existing, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// validateWorkdir resolves symlinks (macOS's /var -> /private/var among
	// them), so the string it returns need not equal the input verbatim -
	// resolve the same way here rather than asserting exact string identity.
	resolvedExisting, err := filepath.EvalSymlinks(existing)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}

	snap, err := client.Create(context.Background(), taskrunner.RoomCreate{
		TargetAgentID: "coder", Task: "devam et", RoomID: "room-2", WorkDir: existing,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if snap.WorkDir != resolvedExisting {
		t.Fatalf("WorkDir = %q, istenen %q (var olan dizin aynen kullanılmalı)", snap.WorkDir, resolvedExisting)
	}
	if dispatcher.calls[0].WorkDir != resolvedExisting {
		t.Fatalf("dispatch WorkDir = %q", dispatcher.calls[0].WorkDir)
	}
	// Amadeus#27 6e-1: a continuation names a PRIOR worktree that already
	// had its start commit recorded on the task that first created it -
	// this call must not claim a (wrong) fresh one.
	if snap.StartCommitSHA != "" {
		t.Fatalf("StartCommitSHA = %q on a continuation, want empty", snap.StartCommitSHA)
	}
}

func TestTaskRunnerRoomClient_CreateExpandsHomeForExistingWorkDir(t *testing.T) {
	client, _, dispatcher := newTaskRunnerRoomsFixture(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	client.allowedWorkdirRoots = []string{home}
	workDir := filepath.Join(home, "Documents", "amadeus")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	want, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}

	snap, err := client.Create(context.Background(), taskrunner.RoomCreate{
		TargetAgentID: "coder", Task: "devam et", RoomID: "room-home", WorkDir: "~/Documents/amadeus",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if snap.WorkDir != want || !filepath.IsAbs(snap.WorkDir) {
		t.Fatalf("WorkDir = %q, want absolute %q", snap.WorkDir, want)
	}
	if len(dispatcher.calls) != 1 || dispatcher.calls[0].WorkDir != want {
		t.Fatalf("dispatch calls = %+v, want resolved workdir %q", dispatcher.calls, want)
	}
}

func TestTaskRunnerRoomClient_StatusAndCloseReportNotFound(t *testing.T) {
	client, _, _ := newTaskRunnerRoomsFixture(t)
	if _, err := client.Status(context.Background(), "ghost"); !isRoomOpNotFound(err) {
		t.Fatalf("Status(ghost) hata = %v, istenen 404", err)
	}
	if err := client.Close(context.Background(), "ghost"); !isRoomOpNotFound(err) {
		t.Fatalf("Close(ghost) hata = %v, istenen 404", err)
	}
}

func TestTaskRunnerRoomClient_CloseIsIdempotentAndStatusReflectsIt(t *testing.T) {
	client, _, _ := newTaskRunnerRoomsFixture(t)
	if _, err := client.Create(context.Background(), taskrunner.RoomCreate{
		TargetAgentID: "coder", Task: "bitir", RoomID: "room-3", RepoDir: testGitRepo(t),
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := client.Close(context.Background(), "room-3"); err != nil {
		t.Fatalf("ilk Close: %v", err)
	}
	if err := client.Close(context.Background(), "room-3"); err != nil {
		t.Fatalf("ikinci Close (idempotent olmalı): %v", err)
	}
	snap, err := client.Status(context.Background(), "room-3")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if snap.Status != "hard_closed" {
		t.Fatalf("Status.Status = %q", snap.Status)
	}
}

func TestTaskRunnerRoomClient_NilRoomsIsNotReady(t *testing.T) {
	client := NewTaskRunnerRoomClient(nil, nil)
	_, err := client.Create(context.Background(), taskrunner.RoomCreate{TargetAgentID: "x", Task: "y", RoomID: "z", RepoDir: "/tmp"})
	assertRoomOpStatus(t, err, 503)
}

func assertRoomOpStatus(t *testing.T, err error, want int) {
	t.Helper()
	var opErr *taskrunner.RoomOpError
	if err == nil {
		t.Fatal("hata beklenmişti, nil döndü")
	}
	if !asRoomOpError(err, &opErr) {
		t.Fatalf("beklenen *taskrunner.RoomOpError, gelen: %v (%T)", err, err)
	}
	if opErr.Status != want {
		t.Fatalf("Status = %d, istenen %d (%s)", opErr.Status, want, opErr.Message)
	}
}

func isRoomOpNotFound(err error) bool {
	var opErr *taskrunner.RoomOpError
	return asRoomOpError(err, &opErr) && opErr.Status == 404
}

func asRoomOpError(err error, target **taskrunner.RoomOpError) bool {
	op, ok := err.(*taskrunner.RoomOpError)
	if ok {
		*target = op
	}
	return ok
}
