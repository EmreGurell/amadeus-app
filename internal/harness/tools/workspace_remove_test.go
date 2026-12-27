package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/harness/room"
)

// noTurn says the worker has no running or queued turn.
func noTurn(context.Context, string) (bool, error) { return false, nil }

// removalFixture is an isolated worker whose branch holds one commit.
func removalFixture(t *testing.T) (*isoFixture, room.Workspace) {
	t.Helper()
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a", "coder-b")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	w := f.workspace("coder-a")
	writeT(t, filepath.Join(w.Path, "work.txt"), "work\n")
	if err := FinalizeWorkspace(context.Background(), f.store, f.roomID(), "coder-a"); err != nil {
		t.Fatal(err)
	}
	return f, f.workspace("coder-a")
}

func (f *isoFixture) remove(agent string) RemoveOutcome {
	f.t.Helper()
	return RemoveWorkspace(context.Background(), f.store, f.cfg.workersDir(), f.roomID(), agent, noTurn)
}

func (f *isoFixture) mergeWorker(w room.Workspace) {
	f.t.Helper()
	gitT(f.t, f.repo, "-c", "user.email=t@example.com", "-c", "user.name=T", "merge", "--no-edit", "--no-ff", w.Branch)
}

func (f *isoFixture) parentSnapshot() string {
	f.t.Helper()
	return strings.Join([]string{
		gitT(f.t, f.repo, "rev-parse", "HEAD"),
		gitT(f.t, f.repo, "symbolic-ref", "HEAD"),
		gitT(f.t, f.repo, "ls-files", "-s"),
		gitT(f.t, f.repo, "status", "--porcelain", "--untracked-files=all"),
		gitT(f.t, f.repo, "branch", "--list", "main", "keep*"),
	}, "\n--\n")
}

func TestRemoveWorkspaceRemovesAMergedCleanWorktree(t *testing.T) {
	f, w := removalFixture(t)
	f.mergeWorker(w)
	writeT(t, filepath.Join(f.repo, "parent-dirty.txt"), "the parent's own, unrelated change\n")
	gitT(t, f.repo, "branch", "keep-me")
	before := f.parentSnapshot()
	out := f.remove("coder-a")
	if !out.Found || !out.Removed || out.KeptReason != "" || out.Branch != w.Branch {
		t.Fatalf("outcome %+v", out)
	}
	if _, err := os.Lstat(w.WorktreeRoot); !os.IsNotExist(err) {
		t.Fatalf("directory still there: %v", err)
	}
	if got := gitT(t, f.repo, "branch", "--list", w.Branch); got != "" {
		t.Fatalf("branch still there: %s", got)
	}
	if f.workspace("coder-a").State != room.WorkspaceRemoved {
		t.Fatal("the record is not removed")
	}
	if after := f.parentSnapshot(); after != before {
		t.Fatalf("the parent repository changed:\n%s\n---\n%s", before, after)
	}
	if got := readT(t, filepath.Join(f.repo, "parent-dirty.txt")); got != "the parent's own, unrelated change\n" {
		t.Fatalf("the parent's dirty file changed: %q", got)
	}
	// Asking again changes nothing and still says removed.
	if again := f.remove("coder-a"); !again.Removed {
		t.Fatalf("second call: %+v", again)
	}
}

func TestRemoveWorkspaceRemovesAWorkerThatDidNothing(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	f.inviteIso("coder-a")
	if out := f.remove("coder-a"); !out.Removed {
		t.Fatalf("a worker without work: %+v", out)
	}
}

func TestRemoveWorkspaceKeepsWhatIsNotMerged(t *testing.T) {
	f, w := removalFixture(t)
	out := f.remove("coder-a")
	if out.Removed || out.KeptReason == "" || out.Branch != w.Branch {
		t.Fatalf("unmerged work must be kept with a reason: %+v", out)
	}
	if _, err := os.Lstat(w.Path); err != nil {
		t.Fatal("the worktree is gone")
	}
	if got := f.workspace("coder-a"); got.State == room.WorkspaceRemoved {
		t.Fatalf("record %+v", got)
	}
}

// What the worker wrote after its last commit is committed to its branch (the
// work is recorded, not lost) and, being unmerged, kept.
func TestRemoveWorkspaceRecordsUncommittedWorkAndKeepsIt(t *testing.T) {
	f, w := removalFixture(t)
	f.mergeWorker(w)
	writeT(t, filepath.Join(w.Path, "late.txt"), "late\n")
	out := f.remove("coder-a")
	if out.Removed {
		t.Fatalf("a worktree with fresh work must stay: %+v", out)
	}
	if got := gitT(t, f.repo, "show", w.Branch+":late.txt"); got != "late" {
		t.Fatalf("the late file is not on the branch: %q", got)
	}
}

func TestRemoveWorkspaceKeepsAWorkerThatCannotBeCommitted(t *testing.T) {
	f, w := removalFixture(t)
	f.mergeWorker(w)
	writeT(t, filepath.Join(w.Path, "late.txt"), "late\n")
	gitDir := gitT(t, w.Path, "rev-parse", "--absolute-git-dir")
	writeT(t, filepath.Join(gitDir, "index.lock"), "")
	out := f.remove("coder-a")
	if out.Removed || out.KeptReason == "" {
		t.Fatalf("%+v", out)
	}
	if got := readT(t, filepath.Join(w.Path, "late.txt")); got != "late\n" {
		t.Fatal("the uncommitted file was lost")
	}
}

func TestRemoveWorkspaceKeepsAWorkerOnAnotherBranch(t *testing.T) {
	f, w := removalFixture(t)
	f.mergeWorker(w)
	gitT(t, w.Path, "checkout", "-q", "--detach")
	if out := f.remove("coder-a"); out.Removed || out.KeptReason == "" {
		t.Fatalf("detached HEAD: %+v", out)
	}
	gitT(t, w.Path, "checkout", "-q", "-b", "elsewhere")
	if out := f.remove("coder-a"); out.Removed || out.KeptReason == "" {
		t.Fatalf("other branch: %+v", out)
	}
}

func TestRemoveWorkspaceKeepsAReplacedPath(t *testing.T) {
	f, w := removalFixture(t)
	f.mergeWorker(w)
	other := f.workspace("coder-a")
	moved := w.WorktreeRoot + "-real"
	if err := os.Rename(w.WorktreeRoot, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, w.WorktreeRoot); err != nil {
		t.Fatal(err)
	}
	out := f.remove("coder-a")
	if out.Removed || out.KeptReason == "" {
		t.Fatalf("a symlink in place of the worktree: %+v", out)
	}
	if _, err := os.Lstat(moved); err != nil {
		t.Fatal("the target of the symlink was touched")
	}
	_ = other
}

func TestRemoveWorkspaceKeepsAWorktreeOutsideTheWorkersDirectory(t *testing.T) {
	f, w := removalFixture(t)
	f.mergeWorker(w)
	out := RemoveWorkspace(context.Background(), f.store, t.TempDir(), f.roomID(), "coder-a", noTurn)
	if out.Removed || out.KeptReason == "" {
		t.Fatalf("%+v", out)
	}
	if _, err := os.Lstat(w.Path); err != nil {
		t.Fatal("touched")
	}
	if out := RemoveWorkspace(context.Background(), f.store, "", f.roomID(), "coder-a", noTurn); out.Removed {
		t.Fatalf("no workers directory: %+v", out)
	}
}

func TestRemoveWorkspaceKeepsAWorkerWithATurn(t *testing.T) {
	f, w := removalFixture(t)
	f.mergeWorker(w)
	session := room.SessionIDFor(f.roomID(), "coder-a")
	// A turn the gateway runs holds the gate.
	turn := mustBeginWorkerTurn(t, context.Background(), f.store, session)
	if out := f.remove("coder-a"); out.Removed || out.KeptReason == "" {
		t.Fatalf("running turn: %+v", out)
	}
	turn.End()
	// A turn in the queue does not hold the gate; the log says it is there.
	queued := func(context.Context, string) (bool, error) { return true, nil }
	if out := RemoveWorkspace(context.Background(), f.store, f.cfg.workersDir(), f.roomID(), "coder-a", queued); out.Removed || out.KeptReason == "" {
		t.Fatalf("queued turn: %+v", out)
	}
	failing := func(context.Context, string) (bool, error) { return false, errors.New("log unreadable") }
	if out := RemoveWorkspace(context.Background(), f.store, f.cfg.workersDir(), f.roomID(), "coder-a", failing); out.Removed {
		t.Fatalf("unreadable log: %+v", out)
	}
	if out := RemoveWorkspace(context.Background(), f.store, f.cfg.workersDir(), f.roomID(), "coder-a", nil); out.Removed {
		t.Fatalf("no way to know about turns: %+v", out)
	}
	if _, err := os.Lstat(w.Path); err != nil {
		t.Fatal("the worktree went")
	}
	if out := f.remove("coder-a"); !out.Removed {
		t.Fatalf("once the turn is over: %+v", out)
	}
}

func TestRemoveWorkspaceWithoutAWorktreeFindsNothing(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a", "coder-b")
	f.inviteIso("coder-a")
	if out := f.remove("coder-b"); out.Found || out.Removed {
		t.Fatalf("%+v", out)
	}
}

// A removal that stopped after the directory went finishes on the next call.
func TestRemoveWorkspaceFinishesAHalfDoneRemoval(t *testing.T) {
	f, w := removalFixture(t)
	f.mergeWorker(w)
	gitT(t, f.repo, "worktree", "remove", w.WorktreeRoot)
	if out := f.remove("coder-a"); !out.Removed {
		t.Fatalf("%+v", out)
	}
	if got := gitT(t, f.repo, "branch", "--list", w.Branch); got != "" {
		t.Fatal("branch left")
	}
	if f.workspace("coder-a").State != room.WorkspaceRemoved {
		t.Fatal("not marked")
	}
}

// --- what a removed worker may do ---

func removedFixture(t *testing.T) (*isoFixture, room.Workspace) {
	t.Helper()
	f, w := removalFixture(t)
	f.mergeWorker(w)
	if out := f.remove("coder-a"); !out.Removed {
		t.Fatalf("setup: %+v", out)
	}
	return f, w
}

func assertRemovedError(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: no error for a removed worker", what)
	}
	if !strings.Contains(err.Error(), "temizlendi") || !strings.Contains(err.Error(), `isolation: "worktree"`) {
		t.Fatalf("%s: the error does not say what to do: %v", what, err)
	}
}

func TestRemovedWorkerNeverFallsBackToTheParentDirectory(t *testing.T) {
	f, w := removedFixture(t)
	ctx := context.Background()
	dir, err := workDirForAgent(ctx, f.store, f.roomID(), "coder-a", f.repo)
	assertRemovedError(t, "workDirForAgent", err)
	if dir != "" {
		t.Fatalf("dir %q", dir)
	}
	dir, err = WorkDirForSession(ctx, f.store, room.SessionIDFor(f.roomID(), "coder-a"), f.repo)
	assertRemovedError(t, "WorkDirForSession", err)
	if dir != "" {
		t.Fatalf("dir %q", dir)
	}
	turn, err := BeginWorkerTurn(ctx, f.store, room.SessionIDFor(f.roomID(), "coder-a"))
	assertRemovedError(t, "BeginWorkerTurn", err)
	if turn != nil {
		t.Fatal("a turn was opened")
	}
	// Finishing a removed worker is a no-op, not an error and not a commit.
	if err := FinalizeWorkspace(ctx, f.store, f.roomID(), "coder-a"); err != nil {
		t.Fatalf("FinalizeWorkspace: %v", err)
	}
	if _, err := os.Lstat(w.WorktreeRoot); !os.IsNotExist(err) {
		t.Fatal("finalizing brought the directory back")
	}
	// A plain invite is refused too.
	res := call(t, f.invite, map[string]any{"agent_id": "coder-a", "task": "again"})
	if !res.IsError || !strings.Contains(res.Output, "temizlendi") {
		t.Fatalf("plain invite: %v %s", res.IsError, res.Output)
	}
	// A mention is not dispatched anywhere.
	before := len(f.dispatcher.calls)
	posted, perr := PostToRoomAndDispatchTurnWithAgents(ctx, f.store, f.dispatcher, nil, f.invite.agents, f.roomID(), "boss", f.repo, "@coder-a hello", "", "")
	if perr == nil && len(posted.DispatchFailed) == 0 {
		t.Fatalf("a mention reached a removed worker: %+v", posted)
	}
	if len(f.dispatcher.calls) != before {
		t.Fatal("the dispatcher was called for a removed worker")
	}
}

// The row also protects a worker when the switch is off.
func TestRemovedWorkerWithTheSwitchOffStillNeverFallsBack(t *testing.T) {
	f, _ := removedFixture(t)
	f.invite.worktrees = nil
	res := call(t, f.invite, map[string]any{"agent_id": "coder-a", "task": "again"})
	if !res.IsError || !strings.Contains(res.Output, "temizlendi") {
		t.Fatalf("%v %s", res.IsError, res.Output)
	}
}

func TestIsolatedReinviteAfterRemovalMakesAFreshWorktreeFromTheParentsHead(t *testing.T) {
	f, w := removedFixture(t)
	head := gitT(t, f.repo, "rev-parse", "HEAD")
	res := f.inviteIso("coder-a")
	if res.IsError {
		t.Fatal(res.Output)
	}
	got := f.workspace("coder-a")
	if got.State != room.WorkspaceActive || got.BaseSHA != head || got.Branch != w.Branch || got.Path != w.Path {
		t.Fatalf("workspace %+v (old %+v), want a new one from %s on the same branch name", got, w, head)
	}
	if readT(t, filepath.Join(got.Path, "work.txt")) != "work\n" {
		t.Fatal("the fresh worktree lacks the merged work")
	}
	if err := verifyWorkspace(got); err != nil {
		t.Fatal(err)
	}
	if dir, err := workDirForAgent(context.Background(), f.store, f.roomID(), "coder-a", f.repo); err != nil || dir != got.Path {
		t.Fatalf("dir %q %v", dir, err)
	}
}

func TestReinviteAfterRemovalTakesASeatLikeANewWorktree(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a", "coder-b", "coder-c", "coder-d", "coder-e")
	for _, a := range []string{"coder-a", "coder-b", "coder-c", "coder-d"} {
		if res := f.inviteIso(a); res.IsError {
			t.Fatal(res.Output)
		}
	}
	if out := f.remove("coder-a"); !out.Removed {
		t.Fatalf("%+v", out)
	}
	if res := f.inviteIso("coder-e"); res.IsError {
		t.Fatalf("a freed seat: %s", res.Output)
	}
	if res := f.inviteIso("coder-a"); !res.IsError {
		t.Fatal("five live worktrees")
	}
	if f.workspace("coder-a").State != room.WorkspaceRemoved {
		t.Fatal("a refused re-invite changed the removed record")
	}
}

// --- the race of a removal and a new turn ---

func TestRemovalAndANewTurnNeverBothHappen(t *testing.T) {
	// One subtest per round: the in-memory room stores of a test share one database
	// until the test ends.
	for i := 0; i < 15; i++ {
		t.Run("round", func(t *testing.T) {
			f, w := removalFixture(t)
			f.mergeWorker(w)
			session := room.SessionIDFor(f.roomID(), "coder-a")
			var wg sync.WaitGroup
			var out RemoveOutcome
			var turn *WorkerTurn
			var turnErr error
			wg.Add(2)
			go func() { defer wg.Done(); out = f.remove("coder-a") }()
			go func() { defer wg.Done(); turn, turnErr = BeginWorkerTurn(context.Background(), f.store, session) }()
			wg.Wait()
			switch {
			case turnErr != nil && out.Removed:
				assertRemovedError(t, "turn after removal", turnErr)
			case turnErr == nil && !out.Removed:
				if _, err := os.Lstat(w.Path); err != nil {
					t.Fatal("the turn runs but its directory is gone")
				}
				turn.End()
			default:
				t.Fatalf("turn error %v, removed %v (%s): a turn on a removed worktree, or a refused turn with nothing removed", turnErr, out.Removed, out.KeptReason)
			}
		})
	}
}

// --- startup: a worker whose turn was cut short by a stop of the gateway ---

func TestRecoverActiveWorkspacesCommitsWhatAStoppedTurnLeft(t *testing.T) {
	f, w := removalFixture(t)
	// The turn was running when the gateway stopped: the row is active, work uncommitted.
	if err := f.store.SetWorkspaceState(context.Background(), f.roomID(), "coder-a", room.WorkspaceActive, ""); err != nil {
		t.Fatal(err)
	}
	writeT(t, filepath.Join(w.Path, "cut.txt"), "cut\n")
	n, err := RecoverActiveWorkspaces(context.Background(), f.store, nil)
	if err != nil || n != 1 {
		t.Fatalf("recovered %d: %v", n, err)
	}
	got := f.workspace("coder-a")
	if got.State != room.WorkspaceFinished || got.CommitError != "" {
		t.Fatalf("record %+v", got)
	}
	if gitT(t, f.repo, "show", w.Branch+":cut.txt") != "cut" {
		t.Fatal("not committed")
	}
}

func TestRecoverActiveWorkspacesNotesACommitErrorAndGoesOn(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a", "coder-b")
	for _, a := range []string{"coder-a", "coder-b"} {
		f.inviteIso(a)
	}
	a, b := f.workspace("coder-a"), f.workspace("coder-b")
	writeT(t, filepath.Join(a.Path, "x.txt"), "x")
	writeT(t, filepath.Join(gitT(t, a.Path, "rev-parse", "--absolute-git-dir"), "index.lock"), "")
	writeT(t, filepath.Join(b.Path, "y.txt"), "y")
	n, err := RecoverActiveWorkspaces(context.Background(), f.store, nil)
	if err != nil {
		t.Fatalf("a commit error must not fail the start: %v", err)
	}
	if n != 2 {
		t.Fatalf("recovered %d", n)
	}
	if got := f.workspace("coder-a"); got.State != room.WorkspaceFinished || got.CommitError == "" {
		t.Fatalf("a: %+v", got)
	}
	if got := f.workspace("coder-b"); got.State != room.WorkspaceFinished || got.CommitError != "" {
		t.Fatalf("b: %+v", got)
	}
}

func TestRecoverActiveWorkspacesWaitsForTheGate(t *testing.T) {
	f, w := removalFixture(t)
	if err := f.store.SetWorkspaceState(context.Background(), f.roomID(), "coder-a", room.WorkspaceActive, ""); err != nil {
		t.Fatal(err)
	}
	writeT(t, filepath.Join(w.Path, "cut.txt"), "cut\n")
	turn := mustBeginWorkerTurn(t, context.Background(), f.store, room.SessionIDFor(f.roomID(), "coder-a"))
	// A turn already running (a new one started ahead of the recovery): the
	// recovery does not commit under it.
	if _, err := RecoverActiveWorkspaces(context.Background(), f.store, nil); err != nil {
		t.Fatal(err)
	}
	if got := gitT(t, w.Path, "status", "--porcelain"); !strings.Contains(got, "cut.txt") {
		t.Fatalf("the recovery committed under a running turn: %q", got)
	}
	turn.End()
}

// --- the sweep ---

func sweepFixture(t *testing.T) (*isoFixture, room.Workspace) {
	t.Helper()
	f, w := removalFixture(t)
	f.mergeWorker(w)
	return f, w
}

func countingRemove(t *testing.T) *int32 {
	t.Helper()
	var n int32
	orig := removeWorkspaceFn
	removeWorkspaceFn = func(ctx context.Context, store *room.Store, dir, roomID, agentID string, hasTurn TurnProbe) RemoveOutcome {
		atomic.AddInt32(&n, 1)
		return orig(ctx, store, dir, roomID, agentID, hasTurn)
	}
	t.Cleanup(func() { removeWorkspaceFn = orig })
	return &n
}

func TestSweepDoesNothingWithoutRows(t *testing.T) {
	store := newRoomStore(t)
	n := countingRemove(t)
	rep, err := SweepWorkspaces(context.Background(), store, t.TempDir(), time.Now(), noTurn)
	if err != nil || rep.Tried != 0 || atomic.LoadInt32(n) != 0 {
		t.Fatalf("%+v %v %d", rep, err, atomic.LoadInt32(n))
	}
}

func TestSweepLeavesAnOpenRoomsFreshWorkerAloneAndTakesItAfter24Hours(t *testing.T) {
	f, w := sweepFixture(t)
	n := countingRemove(t)
	updated := f.workspace("coder-a").UpdatedAt
	rep, err := SweepWorkspaces(context.Background(), f.store, f.cfg.workersDir(), updated.Add(23*time.Hour), noTurn)
	if err != nil || rep.Tried != 0 || atomic.LoadInt32(n) != 0 {
		t.Fatalf("23 hours: %+v %v", rep, err)
	}
	if _, err := os.Lstat(w.Path); err != nil {
		t.Fatal("removed early")
	}
	rep, err = SweepWorkspaces(context.Background(), f.store, f.cfg.workersDir(), updated.Add(25*time.Hour), noTurn)
	if err != nil || rep.Tried != 1 || rep.Removed != 1 {
		t.Fatalf("25 hours: %+v %v", rep, err)
	}
	if f.workspace("coder-a").State != room.WorkspaceRemoved {
		t.Fatal("not removed")
	}
}

func TestSweepNeverTouchesAnActiveWorkerOfAnOpenRoom(t *testing.T) {
	f, _ := sweepFixture(t)
	if err := f.store.SetWorkspaceState(context.Background(), f.roomID(), "coder-a", room.WorkspaceActive, ""); err != nil {
		t.Fatal(err)
	}
	n := countingRemove(t)
	rep, _ := SweepWorkspaces(context.Background(), f.store, f.cfg.workersDir(), time.Now().Add(100*time.Hour), noTurn)
	if rep.Tried != 0 || atomic.LoadInt32(n) != 0 {
		t.Fatalf("%+v", rep)
	}
}

func TestSweepTakesAClosedRoomsWorkersAtOnce(t *testing.T) {
	f, w := sweepFixture(t)
	if err := f.store.CloseRoom(context.Background(), f.roomID(), "boss", "done"); err != nil {
		t.Fatal(err)
	}
	rep, err := SweepWorkspaces(context.Background(), f.store, f.cfg.workersDir(), time.Now(), noTurn)
	if err != nil || rep.Removed != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	if _, err := os.Lstat(w.Path); !os.IsNotExist(err) {
		t.Fatal("still there")
	}
}

func TestSweepTakesAWorkerWhoLeftAtOnceButKeepsUnmergedWork(t *testing.T) {
	f, w := removalFixture(t) // not merged
	if _, err := f.store.Leave(context.Background(), f.roomID(), "coder-a", "closed"); err != nil {
		t.Fatal(err)
	}
	rep, _ := SweepWorkspaces(context.Background(), f.store, f.cfg.workersDir(), time.Now(), noTurn)
	if rep.Tried != 1 || rep.Removed != 0 || rep.Kept != 1 {
		t.Fatalf("%+v", rep)
	}
	if _, err := os.Lstat(w.Path); err != nil {
		t.Fatal("unmerged work removed")
	}
	f.mergeWorker(w)
	rep, _ = SweepWorkspaces(context.Background(), f.store, f.cfg.workersDir(), time.Now(), noTurn)
	if rep.Removed != 1 {
		t.Fatalf("after the merge: %+v", rep)
	}
}

func TestSweepStopsWhenTheContextEnds(t *testing.T) {
	f, _ := sweepFixture(t)
	if err := f.store.CloseRoom(context.Background(), f.roomID(), "boss", "done"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rep, _ := SweepWorkspaces(ctx, f.store, f.cfg.workersDir(), time.Now(), noTurn)
	if rep.Tried != 0 {
		t.Fatalf("%+v", rep)
	}
}

// --- orphans ---

func TestOrphanWorktreeDirectoriesAreCountedAndNeverTouched(t *testing.T) {
	f, w := removalFixture(t)
	base := f.cfg.workersDir()
	orphan := filepath.Join(base, "no-record-here")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	writeT(t, filepath.Join(orphan, "keep.txt"), "k")
	n, err := CountOrphanWorktrees(context.Background(), f.store, base)
	if err != nil || n != 1 {
		t.Fatalf("orphans %d %v", n, err)
	}
	if readT(t, filepath.Join(orphan, "keep.txt")) != "k" {
		t.Fatal("touched")
	}
	if _, err := os.Lstat(w.Path); err != nil {
		t.Fatal("recorded worktree touched")
	}
	if n, err := CountOrphanWorktrees(context.Background(), f.store, filepath.Join(base, "missing")); err != nil || n != 0 {
		t.Fatalf("a missing base: %d %v", n, err)
	}
}

// --- what the reports and CloseAgent say ---

func TestReportsShowARemovedWorkerAsRemoved(t *testing.T) {
	f, w := removedFixture(t)
	view, err := workspaceReport(context.Background(), f.store, f.roomID(), "coder-a", nil, false)
	if err != nil || view == nil {
		t.Fatalf("%+v %v", view, err)
	}
	if !view.Removed || view.Branch != w.Branch || view.CommitError != "" || view.Pending {
		t.Fatalf("view %+v", view)
	}
}

type removingControl struct {
	stopped bool
	remove  func(ctx context.Context, roomID, agentID string) RemoveOutcome
}

func (c *removingControl) StopSession(context.Context, string) (bool, error) { return c.stopped, nil }
func (c *removingControl) RemoveWorkspace(ctx context.Context, roomID, agentID string) RemoveOutcome {
	return c.remove(ctx, roomID, agentID)
}

type closeResult struct {
	Closed      bool `json:"closed"`
	Interrupted bool `json:"interrupted"`
	Workspace   *struct {
		Removed    bool   `json:"removed"`
		KeptReason string `json:"kept_reason"`
		Branch     string `json:"branch"`
	} `json:"workspace"`
}

func closeCall(t *testing.T, f *isoFixture, control AgentControl, agent string) (Result, closeResult) {
	t.Helper()
	tool := NewCloseAgent(f.store, nil, control, "boss", "chat-boss")
	res := call(t, tool, map[string]any{"room_id": f.roomID(), "agent_id": agent})
	var out closeResult
	if !res.IsError {
		if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
			t.Fatalf("closeAgent output %q: %v", res.Output, err)
		}
	}
	return res, out
}

func TestCloseAgentReportsTheWorkspaceItRemovedOrKept(t *testing.T) {
	f, w := removalFixture(t)
	// Unmerged: kept, and the parent is told which branch holds the work.
	var asked int
	control := &removingControl{remove: func(ctx context.Context, roomID, agentID string) RemoveOutcome {
		asked++
		return RemoveWorkspace(ctx, f.store, f.cfg.workersDir(), roomID, agentID, noTurn)
	}}
	res, out := closeCall(t, f, control, "coder-a")
	if res.IsError || !out.Closed || out.Workspace == nil || out.Workspace.Removed || out.Workspace.KeptReason == "" || out.Workspace.Branch != w.Branch {
		t.Fatalf("kept: %s", res.Output)
	}
	// Closing twice is harmless and the removal is tried again; merged now.
	f.mergeWorker(w)
	res, out = closeCall(t, f, control, "coder-a")
	if res.IsError || out.Workspace == nil || !out.Workspace.Removed || out.Workspace.KeptReason != "" || out.Workspace.Branch != w.Branch {
		t.Fatalf("removed: %s", res.Output)
	}
	if asked != 2 {
		t.Fatalf("asked %d times", asked)
	}
}

// An agent without a worktree gets the answer it always got, byte for byte.
func TestCloseAgentWithoutAWorktreeAnswersAsBefore(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a", "coder-b")
	f.inviteIso("coder-a")
	if res := call(t, f.invite, map[string]any{"agent_id": "coder-b", "task": "shared"}); res.IsError {
		t.Fatal(res.Output)
	}
	control := &removingControl{stopped: true, remove: func(ctx context.Context, roomID, agentID string) RemoveOutcome {
		return RemoveWorkspace(ctx, f.store, f.cfg.workersDir(), roomID, agentID, noTurn)
	}}
	res, _ := closeCall(t, f, control, "coder-b")
	if res.IsError || res.Output != `{"closed":true,"interrupted":true}` {
		t.Fatalf("%q", res.Output)
	}
	// A control that cannot remove anything still tells which branch holds the work.
	res, out := closeCall(t, f, &stopOnly{}, "coder-a")
	if res.IsError || out.Workspace == nil || out.Workspace.Removed || out.Workspace.KeptReason == "" || out.Workspace.Branch == "" {
		t.Fatalf("%q", res.Output)
	}
}

type stopOnly struct{}

func (stopOnly) StopSession(context.Context, string) (bool, error) { return false, nil }

// --- the start barrier: gates are taken (database only) before any turn can start ---

// A turn that comes while the recovery commits waits for it and then sees the
// recovered work on the branch, never the stale tree.
func TestStartupGatesHoldATurnUntilTheRecoveryCommitted(t *testing.T) {
	f, w := removalFixture(t)
	if err := f.store.SetWorkspaceState(context.Background(), f.roomID(), "coder-a", room.WorkspaceActive, ""); err != nil {
		t.Fatal(err)
	}
	writeT(t, filepath.Join(w.Path, "cut.txt"), "cut\n")
	gates, err := ReserveStartupGates(context.Background(), f.store)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	var turn *WorkerTurn
	var turnErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		close(started)
		turn, turnErr = BeginWorkerTurn(context.Background(), f.store, room.SessionIDFor(f.roomID(), "coder-a"))
	}()
	<-started
	select {
	case <-done:
		t.Fatal("a turn began while the recovery still held the gate")
	case <-time.After(150 * time.Millisecond):
	}
	if n, err := RecoverActiveWorkspaces(context.Background(), f.store, gates); err != nil || n != 1 {
		t.Fatalf("recovered %d: %v", n, err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the turn never started after the recovery")
	}
	if turnErr != nil {
		t.Fatal(turnErr)
	}
	defer turn.End()
	if gitT(t, f.repo, "show", w.Branch+":cut.txt") != "cut" {
		t.Fatal("the turn started before the recovery commit landed")
	}
}

// Every gate is let go when the recovery stops early (cancel), so no turn waits for ever.
func TestStartupGatesAreReleasedWhenTheRecoveryIsCancelled(t *testing.T) {
	f, _ := removalFixture(t)
	if err := f.store.SetWorkspaceState(context.Background(), f.roomID(), "coder-a", room.WorkspaceActive, ""); err != nil {
		t.Fatal(err)
	}
	gates, err := ReserveStartupGates(context.Background(), f.store)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = RecoverActiveWorkspaces(ctx, f.store, gates)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if turn, err := BeginWorkerTurn(context.Background(), f.store, room.SessionIDFor(f.roomID(), "coder-a")); err == nil {
			turn.End()
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the gate stayed held after a cancelled recovery")
	}
}

// The held gate is let go after the worker's own commit, one by one, and a second
// release does nothing.
func TestStartupGatesReleaseOneByOne(t *testing.T) {
	f, _ := removalFixture(t)
	if err := f.store.SetWorkspaceState(context.Background(), f.roomID(), "coder-a", room.WorkspaceActive, ""); err != nil {
		t.Fatal(err)
	}
	gates, err := ReserveStartupGates(context.Background(), f.store)
	if err != nil {
		t.Fatal(err)
	}
	if !gates.Holds(f.roomID(), "coder-a") {
		t.Fatal("the active worker's gate was not reserved")
	}
	gates.Release(f.roomID(), "coder-a")
	gates.Release(f.roomID(), "coder-a")
	gates.ReleaseAll()
	if gates.Holds(f.roomID(), "coder-a") {
		t.Fatal("still held")
	}
	var nilGates *StartupGates
	nilGates.Release("r", "a")
	nilGates.ReleaseAll()
}

// A raw commit error carries no absolute path into the record.
func TestShortErrorMasksAbsolutePaths(t *testing.T) {
	err := errors.New("worktree doğrulanamadı: /Users/someone/work/workers/w is a symlink; ayrıca \"/var/x/y.lock\" var (exit status 128)")
	got := shortError(err)
	if strings.Contains(got, "/Users") || strings.Contains(got, "/var/x") {
		t.Fatalf("absolute path leaked: %s", got)
	}
	if !strings.Contains(got, "<worktree>") || !strings.Contains(got, "exit status 128") {
		t.Fatalf("masked text lost its meaning: %s", got)
	}
}
