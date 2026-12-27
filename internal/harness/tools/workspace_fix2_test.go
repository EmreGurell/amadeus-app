package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/room"
	"amadeus/internal/worktree"
)

// --- 1. the worktree's own root is recorded and compared ---

func TestVerifyWorkspaceNeedsTheRecordedRoot(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a", "coder-b")
	for _, agent := range []string{"coder-a", "coder-b"} {
		if res := f.inviteIso(agent); res.IsError {
			t.Fatal(res.Output)
		}
	}
	a, b := f.workspace("coder-a"), f.workspace("coder-b")
	if a.WorktreeRoot != a.Path || a.CommonDir == "" {
		t.Fatalf("record = %+v, want the root and git dir written down", a)
	}
	if err := verifyWorkspace(a); err != nil {
		t.Fatalf("own worktree: %v", err)
	}
	// Another linked worktree of the same repository standing where a's is.
	bad := a
	bad.WorktreeRoot = b.WorktreeRoot
	if err := verifyWorkspace(bad); err == nil {
		t.Fatal("a record whose root is another worktree's passed")
	}
	bad = a
	bad.Path = b.Path
	if err := verifyWorkspace(bad); err == nil {
		t.Fatal("a path in another worktree passed against a's root")
	}
}

// --- 2. commit and turn share one gate per worker ---

func TestWorkerGateSkipsTheCommitWhileATurnRuns(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	w := f.workspace("coder-a")
	session := room.SessionIDFor(f.roomID(), "coder-a")
	turn := mustBeginWorkerTurn(t, context.Background(), f.store, session)
	writeT(t, filepath.Join(w.Path, "x.txt"), "x")
	if err := FinalizeWorkspace(context.Background(), f.store, f.roomID(), "coder-a"); err != nil {
		t.Fatal(err)
	}
	if n := gitT(t, repo, "rev-list", "--count", w.BaseSHA+".."+w.Branch); n != "0" {
		t.Fatalf("committed under a running turn: %s", n)
	}
	if got := f.workspace("coder-a"); got.State != room.WorkspaceActive {
		t.Fatalf("the record was finished under a running turn: %+v", got)
	}
	if err := turn.Finish(context.Background()); err != nil {
		t.Fatal(err)
	}
	turn.End() // idempotent
	if err := turn.Finish(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := gitT(t, repo, "rev-list", "--count", w.BaseSHA+".."+w.Branch); n != "1" {
		t.Fatalf("commits = %s after the turn ended", n)
	}
	if got := f.workspace("coder-a"); got.State != room.WorkspaceFinished || got.HeadSHA == w.BaseSHA {
		t.Fatalf("record = %+v", got)
	}
	// A session without a worktree has nothing to gate.
	other := mustBeginWorkerTurn(t, context.Background(), f.store, "chat-boss")
	other.End()
	if err := other.Finish(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// A turn started while a commit runs waits for it: nothing it writes can slip
// into that commit or be half in it.
func TestCommitHoldsTheGateAgainstANewTurn(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	w := f.workspace("coder-a")
	session := room.SessionIDFor(f.roomID(), "coder-a")
	writeT(t, filepath.Join(w.Path, "before.txt"), "b")

	inCommit, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	beforeWorkspaceCommit = func() {
		once.Do(func() { close(inCommit) })
		<-release
	}
	t.Cleanup(func() { beforeWorkspaceCommit = nil })

	done := make(chan error, 1)
	go func() { done <- FinalizeWorkspace(context.Background(), f.store, f.roomID(), "coder-a") }()
	select {
	case <-inCommit:
	case <-time.After(10 * time.Second):
		t.Fatal("the commit never started")
	}
	begun := make(chan *WorkerTurn, 1)
	go func() { begun <- mustBeginWorkerTurn(t, context.Background(), f.store, session) }()
	select {
	case <-begun:
		t.Fatal("a turn started while the commit was running")
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	var turn *WorkerTurn
	select {
	case turn = <-begun:
	case <-time.After(10 * time.Second):
		t.Fatal("the turn never started after the commit")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// The turn is on: its first write comes after the commit and stays out of it.
	writeT(t, filepath.Join(w.Path, "after.txt"), "a")
	files := gitT(t, repo, "show", "--name-only", "--format=", w.Branch)
	if !strings.Contains(files, "before.txt") || strings.Contains(files, "after.txt") {
		t.Fatalf("the commit holds %q", files)
	}
	if err := turn.Finish(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := gitT(t, repo, "rev-list", "--count", w.BaseSHA+".."+w.Branch); n != "2" {
		t.Fatalf("commits = %s, want the turn's own at its end", n)
	}
}

// A running turn is pending for the report even when nobody told the report so.
func TestReportSeesAGatedTurnAsPending(t *testing.T) {
	shortPendingWait(t, 100*time.Millisecond)
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	turn := mustBeginWorkerTurn(t, context.Background(), f.store, room.SessionIDFor(f.roomID(), "coder-a"))
	view, err := workspaceReport(context.Background(), f.store, f.roomID(), "coder-a", nil, true)
	if err != nil || view == nil || !view.Pending {
		t.Fatalf("view = %+v %v, want pending", view, err)
	}
	turn.End()
	view, err = workspaceReport(context.Background(), f.store, f.roomID(), "coder-a", nil, true)
	if err != nil || view.Pending {
		t.Fatalf("view = %+v %v, want not pending after the turn", view, err)
	}
}

// --- 4. finished -> active takes a seat ---

func TestFinishedWorkerCannotTakeAFifthSeat(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo)
	for _, agent := range []string{"coder-a", "coder-b", "coder-c", "coder-d"} {
		if res := f.inviteIso(agent); res.IsError {
			t.Fatalf("%s: %s", agent, res.Output)
		}
	}
	ctx := context.Background()
	if err := FinalizeWorkspace(ctx, f.store, f.roomID(), "coder-a"); err != nil {
		t.Fatal(err)
	}
	if res := f.inviteIso("coder-e"); res.IsError {
		t.Fatalf("the seat of the finished worker was not free: %s", res.Output)
	}
	// Four live again: the finished one cannot come back through any path.
	for name, try := range map[string]func() string{
		"plain re-invite": func() string {
			return call(t, f.invite, map[string]any{"agent_id": "coder-a", "task": "again"}).Output
		},
		"isolated re-invite": func() string { return f.inviteIso("coder-a").Output },
		"session turn": func() string {
			_, err := WorkDirForSession(ctx, f.store, room.SessionIDFor(f.roomID(), "coder-a"), "/parent")
			if err == nil {
				return ""
			}
			return err.Error()
		},
		"mention": func() string {
			f.dispatcher.calls = nil
			res, err := PostToRoomAndDispatchTurnWithAgents(ctx, f.store, f.dispatcher, nil, nil, f.roomID(), "boss", repo, "@coder-a back", "")
			if err != nil {
				return err.Error()
			}
			if len(f.dispatcher.calls) != 0 {
				return ""
			}
			return res.DispatchErrors["coder-a"]
		},
	} {
		out := try()
		if !strings.Contains(out, "4") {
			t.Fatalf("%s: %q, want the limit named", name, out)
		}
	}
	if len(f.dispatcher.calls) != 0 {
		t.Fatalf("a turn was opened: %+v", f.dispatcher.calls)
	}
	if got := f.workspace("coder-a"); got.State != room.WorkspaceFinished {
		t.Fatalf("state = %s, want finished", got.State)
	}
	if n, _ := f.store.CountWorkspaces(ctx, f.roomID()); n != 4 {
		t.Fatalf("live worktrees = %d, want 4", n)
	}
}

// --- 5, 6. the undo of a creation ---

// abandonFixture takes a seat and makes the worktree the way InviteAgent does,
// stopping before the invite goes on.
func abandonFixture(t *testing.T, f *isoFixture, agent string) (roomID string, plan *workspacePlan, made room.Workspace) {
	t.Helper()
	if res := call(t, f.invite, map[string]any{"agent_id": "coder-f", "task": "plain"}); res.IsError {
		t.Fatal(res.Output)
	}
	roomID = f.roomID()
	ctx := context.Background()
	plan, res, ok := f.invite.planWorkspace(ctx, roomID, true, agent)
	if !ok {
		t.Fatal(res.Output)
	}
	if _, _, err := f.store.ReserveWorkspace(ctx, plan.reservation(roomID, agent), maxRoomWorktrees); err != nil {
		t.Fatal(err)
	}
	made, err := plan.create(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	return roomID, plan, made
}

func TestAbandonedWorktreeIsTakenBackAndTheSeatReleased(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a", "coder-f")
	roomID, plan, made := abandonFixture(t, f, "coder-a")
	if err := f.invite.abandonWorktree(context.Background(), plan, roomID, "coder-a", true); err != nil {
		t.Fatalf("abandon: %v", err)
	}
	if _, found, _ := f.store.WorkspaceFor(context.Background(), roomID, "coder-a"); found {
		t.Fatal("the seat survived")
	}
	if _, err := os.Lstat(made.Path); err == nil {
		t.Fatal("the worktree survived")
	}
	if out := gitT(t, repo, "branch", "--list", "amadeus/*"); out != "" {
		t.Fatalf("the branch survived: %q", out)
	}
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatalf("a new isolated invite after a clean undo: %s", res.Output)
	}
}

func TestWorktreeThatCannotBeTakenBackKeepsABrokenSeat(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a", "coder-f")
	roomID, plan, made := abandonFixture(t, f, "coder-a")
	gitT(t, repo, "worktree", "lock", made.Path) // `worktree remove --force` refuses a locked worktree
	ctx := context.Background()
	err := f.invite.abandonWorktree(ctx, plan, roomID, "coder-a", true)
	if err == nil {
		t.Fatal("the failed undo was hidden")
	}
	w, found, _ := f.store.WorkspaceFor(ctx, roomID, "coder-a")
	if !found || w.State != room.WorkspaceBroken || w.CommitError == "" || len(w.CommitError) > 300 {
		t.Fatalf("record = %+v %v, want a broken seat with a short reason", w, found)
	}
	if n, _ := f.store.CountWorkspaces(ctx, roomID); n != 0 {
		t.Fatalf("a broken seat counts: %d", n)
	}
	if _, serr := os.Lstat(made.Path); serr != nil {
		t.Fatal("the leftover worktree was deleted by hand")
	}
	res := f.inviteIso("coder-a")
	if !res.IsError || !strings.Contains(res.Output, "önce temizlenmeli") || !strings.Contains(res.Output, made.WorktreeRoot) {
		t.Fatalf("a new isolated invite = %+v, want the cleanup named with its path", res)
	}
	// Nor can the agent be used through the leftover.
	if res := call(t, f.invite, map[string]any{"agent_id": "coder-a", "task": "plain"}); !res.IsError {
		t.Fatalf("a plain invite ran in the leftover: %s", res.Output)
	}
	if _, derr := workDirForAgent(ctx, f.store, roomID, "coder-a", "/parent"); derr == nil {
		t.Fatal("a turn would open in the broken worktree")
	}
}

// --- 7. start-up recovery of the seats a crash left ---

func recoveryFixture(t *testing.T, agent string) (f *isoFixture, roomID string, plan *workspacePlan) {
	t.Helper()
	repo := testRepo(t)
	f = newIsoFixture(t, repo, agent, "coder-f")
	if res := call(t, f.invite, map[string]any{"agent_id": "coder-f", "task": "plain"}); res.IsError {
		t.Fatal(res.Output)
	}
	roomID = f.roomID()
	plan, res, ok := f.invite.planWorkspace(context.Background(), roomID, true, agent)
	if !ok {
		t.Fatal(res.Output)
	}
	if _, _, err := f.store.ReserveWorkspace(context.Background(), plan.reservation(roomID, agent), maxRoomWorktrees); err != nil {
		t.Fatal(err)
	}
	return f, roomID, plan
}

// The crash point: the worktree was added, ActivateWorkspace was not called.
func TestRecoveryTakesBackAWorktreeThatWasNeverActivated(t *testing.T) {
	f, roomID, plan := recoveryFixture(t, "coder-a")
	if err := worktree.CreateIsolated(plan.repoRoot, plan.dir, plan.branch, plan.baseSHA, plan.base); err != nil {
		t.Fatal(err)
	}
	if err := RecoverWorkspaces(context.Background(), f.store, f.cfg, nil); err != nil {
		t.Fatalf("recovery: %v", err)
	}
	if _, found, _ := f.store.WorkspaceFor(context.Background(), roomID, "coder-a"); found {
		t.Fatal("the seat survived the recovery")
	}
	if _, err := os.Lstat(plan.dir); err == nil {
		t.Fatal("the worktree survived")
	}
	if out := gitT(t, f.repo, "branch", "--list", "amadeus/*"); out != "" {
		t.Fatalf("the branch survived: %q", out)
	}
	if out := gitT(t, f.repo, "worktree", "list", "--porcelain"); strings.Count(out, "worktree ") != 1 {
		t.Fatalf("worktrees: %s", out)
	}
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatalf("an invite after the recovery: %s", res.Output)
	}
}

// The crash came before the directory: only the branch (and the seat) are left.
func TestRecoveryDropsASeatWhoseDirectoryWasNeverMade(t *testing.T) {
	f, roomID, plan := recoveryFixture(t, "coder-a")
	gitT(t, f.repo, "branch", plan.branch, plan.baseSHA)
	if err := RecoverWorkspaces(context.Background(), f.store, f.cfg, nil); err != nil {
		t.Fatalf("recovery: %v", err)
	}
	if _, found, _ := f.store.WorkspaceFor(context.Background(), roomID, "coder-a"); found {
		t.Fatal("the seat survived")
	}
	if out := gitT(t, f.repo, "branch", "--list", "amadeus/*"); out != "" {
		t.Fatalf("the orphan branch survived: %q", out)
	}
}

// A seat the recovery cannot clean becomes a broken record, never a silent drop;
// a directory outside the workers directory is not touched at all.
func TestRecoveryKeepsWhatItCannotCleanAsBroken(t *testing.T) {
	t.Run("locked", func(t *testing.T) {
		f, roomID, plan := recoveryFixture(t, "coder-a")
		if err := worktree.CreateIsolated(plan.repoRoot, plan.dir, plan.branch, plan.baseSHA, plan.base); err != nil {
			t.Fatal(err)
		}
		gitT(t, f.repo, "worktree", "lock", plan.dir)
		_ = RecoverWorkspaces(context.Background(), f.store, f.cfg, nil)
		w, found, _ := f.store.WorkspaceFor(context.Background(), roomID, "coder-a")
		if !found || w.State != room.WorkspaceBroken || w.CommitError == "" {
			t.Fatalf("record = %+v %v", w, found)
		}
		if _, err := os.Lstat(plan.dir); err != nil {
			t.Fatal("the locked worktree was deleted")
		}
	})
	t.Run("outside the workers directory", func(t *testing.T) {
		f, roomID, plan := recoveryFixture(t, "coder-a")
		// The settings moved the workers directory since the crash.
		f.cfg.WorkersDir = filepath.Join(t.TempDir(), "elsewhere")
		if err := os.MkdirAll(plan.dir, 0o755); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(plan.dir, "keep.txt")
		writeT(t, marker, "mine")
		_ = RecoverWorkspaces(context.Background(), f.store, f.cfg, nil)
		w, found, _ := f.store.WorkspaceFor(context.Background(), roomID, "coder-a")
		if !found || w.State != room.WorkspaceBroken {
			t.Fatalf("record = %+v %v", w, found)
		}
		if readT(t, marker) != "mine" {
			t.Fatal("a directory outside the workers directory was touched")
		}
	})
}

// --- 8. the source repository is itself a linked worktree ---

func TestIsolatedInviteFromALinkedWorktreeSource(t *testing.T) {
	main := testRepo(t)
	linked := filepath.Join(t.TempDir(), "parent-wt")
	if resolved, err := filepath.EvalSymlinks(filepath.Dir(linked)); err == nil {
		linked = filepath.Join(resolved, "parent-wt")
	}
	gitT(t, main, "worktree", "add", "-q", "-b", "parent-branch", linked)
	f := newIsoFixture(t, linked, "coder-a")
	res := f.inviteIso("coder-a")
	if res.IsError {
		t.Fatalf("invite from a linked worktree: %s", res.Output)
	}
	w := f.workspace("coder-a")
	if err := verifyWorkspace(w); err != nil {
		t.Fatalf("the worker's worktree is refused: %v", err)
	}
	wantCommon, _ := filepath.EvalSymlinks(filepath.Join(main, ".git"))
	if w.CommonDir != wantCommon {
		t.Fatalf("common dir = %q, want %q", w.CommonDir, wantCommon)
	}
	writeT(t, filepath.Join(w.Path, "x.txt"), "x")
	if err := FinalizeWorkspace(context.Background(), f.store, f.roomID(), "coder-a"); err != nil {
		t.Fatal(err)
	}
	if n := gitT(t, main, "rev-list", "--count", w.BaseSHA+".."+w.Branch); n != "1" {
		t.Fatalf("commits = %s", n)
	}
	if dir, err := workDirForAgent(context.Background(), f.store, f.roomID(), "coder-a", "/parent"); err != nil || dir != w.Path {
		t.Fatalf("dir = %q %v", dir, err)
	}
}
