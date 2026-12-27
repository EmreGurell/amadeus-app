package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/room"
)

// --- 1. the worker's directory is verified at every use ---

// A worktree directory that was swapped for a symlink to the main repository is
// never used: no turn opens in it, nothing is committed there, the invite is
// refused.
func TestSymlinkedWorktreeIsNeverUsedNorCommitted(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	w := f.workspace("coder-a")
	if err := os.Rename(w.Path, w.Path+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repo, w.Path); err != nil {
		t.Fatal(err)
	}
	writeT(t, filepath.Join(repo, "dirty.txt"), "the parent's own work\n")
	headBefore := gitT(t, repo, "rev-parse", "HEAD")
	ctx := context.Background()

	if dir, err := workDirForAgent(ctx, f.store, f.roomID(), "coder-a", "/parent"); err == nil || dir != "" {
		t.Fatalf("a turn would open in %q (err %v)", dir, err)
	}
	if dir, err := WorkDirForSession(ctx, f.store, room.SessionIDFor(f.roomID(), "coder-a"), "/parent"); err == nil || dir != "" {
		t.Fatalf("a session turn would open in %q (err %v)", dir, err)
	}
	if err := FinalizeWorkspace(ctx, f.store, f.roomID(), "coder-a"); err == nil {
		t.Fatal("FinalizeWorkspace accepted the swapped directory")
	}
	if got := gitT(t, repo, "rev-parse", "HEAD"); got != headBefore {
		t.Fatalf("the main repository got a commit: %s -> %s", headBefore, got)
	}
	if out := gitT(t, repo, "status", "--porcelain"); !strings.Contains(out, "dirty.txt") {
		t.Fatalf("the parent's change was committed or lost: %q", out)
	}
	// Invites into it, isolated or not, are refused.
	for _, in := range []map[string]any{
		{"agent_id": "coder-a", "task": "again", "isolation": "worktree"},
		{"agent_id": "coder-a", "task": "again"},
	} {
		if res := call(t, f.invite, in); !res.IsError {
			t.Fatalf("invite %v ran in the swapped directory: %s", in, res.Output)
		}
	}
	// WaitAgent shows why instead of the main repository's numbers.
	ws := waitWorkspaces(t, call(t, f.wait, map[string]any{"room_id": f.roomID(), "agent_id": "coder-a", "timeout_s": 0}))["coder-a"]
	if ws == nil || ws.CommitError == "" || ws.CommitsAhead != 0 {
		t.Fatalf("workspace = %+v", ws)
	}
}

// A worktree reached through a symlinked parent directory is refused as well.
func TestWorktreePathThroughASymlinkedDirectoryIsRefused(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	w := f.workspace("coder-a")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Dir(w.Path), link); err != nil {
		t.Fatal(err)
	}
	via := w
	via.Path = filepath.Join(link, filepath.Base(w.Path))
	if err := verifyWorkspace(via); err == nil {
		t.Fatal("a path through a symlink was accepted")
	}
	if err := verifyWorkspace(w); err != nil {
		t.Fatalf("the real path was refused: %v", err)
	}
}

// A worker invited from a subdirectory keeps working there, verified.
func TestWorkDirOfASubdirectoryWorkerIsStillAccepted(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, filepath.Join(repo, "pkg"), "coder-a")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	w := f.workspace("coder-a")
	got, err := workDirForAgent(context.Background(), f.store, f.roomID(), "coder-a", "/parent")
	if err != nil || got != w.Path || !strings.HasSuffix(got, string(filepath.Separator)+"pkg") {
		t.Fatalf("dir = %q %v", got, err)
	}
}

// --- 2. the base lies outside the repository ---

func TestWorkersDirInsideTheRepositoryIsRefused(t *testing.T) {
	cases := map[string]func(t *testing.T, repo string, cfg *WorkerWorktrees){
		"explicit dir inside the repo": func(t *testing.T, repo string, cfg *WorkerWorktrees) {
			cfg.WorkersDir = filepath.Join(repo, "wt")
		},
		"the repo itself": func(t *testing.T, repo string, cfg *WorkerWorktrees) {
			cfg.WorkersDir = repo
		},
		"base dir inside the repo (default workers)": func(t *testing.T, repo string, cfg *WorkerWorktrees) {
			cfg.BaseDir = filepath.Join(repo, "work")
		},
		"a symlink that leads into the repo": func(t *testing.T, repo string, cfg *WorkerWorktrees) {
			inner := filepath.Join(repo, "pkg")
			link := filepath.Join(t.TempDir(), "viaLink")
			if err := os.Symlink(inner, link); err != nil {
				t.Fatal(err)
			}
			cfg.WorkersDir = filepath.Join(link, "workers")
		},
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			repo := testRepo(t)
			f := newIsoFixture(t, repo, "coder-a")
			set(t, repo, f.invite.worktrees)
			res := f.inviteIso("coder-a")
			if !res.IsError || !strings.Contains(res.Output, "-worker-worktree-dir") {
				t.Fatalf("res = %+v, want a refusal that names the setting", res)
			}
			if rooms, _ := f.store.ListRooms(context.Background(), 0); len(rooms) != 0 {
				t.Fatalf("a room was left: %+v", rooms)
			}
			if out := gitT(t, repo, "status", "--porcelain"); out != "" {
				t.Fatalf("the repository was written to: %q", out)
			}
			if out := gitT(t, repo, "branch", "--list", "amadeus/*"); out != "" {
				t.Fatalf("a worker branch was made: %q", out)
			}
			for _, d := range []string{"wt", "work"} {
				if _, err := os.Stat(filepath.Join(repo, d)); err == nil {
					t.Fatalf("%s was created inside the repository", d)
				}
			}
		})
	}
}

// A dir of its own outside the repository is used as given, through a symlink
// too, and the worktree's real path lies under it.
func TestWorkersDirOutsideTheRepositoryIsUsed(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	real := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(real); err == nil {
		real = resolved
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	f.invite.worktrees.WorkersDir = filepath.Join(link, "mine")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	w := f.workspace("coder-a")
	if !strings.HasPrefix(w.Path, filepath.Join(real, "mine")+string(filepath.Separator)) {
		t.Fatalf("the worktree is at %s, want it under %s", w.Path, filepath.Join(real, "mine"))
	}
	if err := verifyWorkspace(w); err != nil {
		t.Fatal(err)
	}
}

// A dir that ValidateDir resolves to somewhere else than under the base is taken back.
func TestWorktreeResolvedOutsideTheBaseIsRolledBack(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	elsewhere := t.TempDir()
	f.invite.worktrees.ValidateDir = func(string) (string, error) { return elsewhere, nil }
	res := f.inviteIso("coder-a")
	if !res.IsError || !strings.Contains(res.Output, "altında değil") {
		t.Fatalf("res = %+v", res)
	}
	if n, _ := f.store.CountWorkspaces(context.Background(), "x"); n != 0 {
		t.Fatal("a seat was left")
	}
	if out := gitT(t, repo, "branch", "--list", "amadeus/*"); out != "" {
		t.Fatalf("a worker branch survived: %q", out)
	}
	if entries, _ := os.ReadDir(filepath.Join(f.cfg.BaseDir, "workers")); len(entries) != 0 {
		t.Fatalf("worktree dirs left: %v", entries)
	}
}

// --- 4. the limit is taken atomically ---

func TestConcurrentIsolatedInvitesNeverPassTheLimit(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo)
	// The room exists first: five invites at once into one room.
	if res := call(t, f.invite, map[string]any{"agent_id": "coder-f", "task": "plain"}); res.IsError {
		t.Fatal(res.Output)
	}
	agents := []string{"coder-a", "coder-b", "coder-c", "coder-d", "coder-e"}
	results := make([]Result, len(agents))
	var wg sync.WaitGroup
	for i, agent := range agents {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = f.inviteIso(agent)
		}()
	}
	wg.Wait()
	ok := 0
	for i, res := range results {
		if !res.IsError {
			ok++
			continue
		}
		if !strings.Contains(res.Output, "en çok 4") {
			t.Fatalf("%s failed for another reason: %s", agents[i], res.Output)
		}
	}
	if ok != 4 {
		t.Fatalf("%d isolated invites succeeded, want 4", ok)
	}
	if n, _ := f.store.CountWorkspaces(context.Background(), f.roomID()); n != 4 {
		t.Fatalf("records = %d", n)
	}
	if out := gitT(t, repo, "branch", "--list", "amadeus/*"); strings.Count(out, "amadeus/") != 4 {
		t.Fatalf("branches: %q", out)
	}
}

// --- 5. a creation that fails takes back what it made ---

func TestFailedCreationGivesTheSeatBackAndLeavesNothing(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	// The workers dir cannot be made: its parent is a file.
	blocker := filepath.Join(t.TempDir(), "file")
	writeT(t, blocker, "x")
	f.invite.worktrees.WorkersDir = filepath.Join(blocker, "workers")
	res := f.inviteIso("coder-a")
	if !res.IsError {
		t.Fatalf("res = %+v", res)
	}
	if rooms, _ := f.store.ListRooms(context.Background(), 0); len(rooms) != 0 {
		t.Fatalf("a room was left: %+v", rooms)
	}
	if out := gitT(t, repo, "branch", "--list", "amadeus/*"); out != "" {
		t.Fatalf("a worker branch was left: %q", out)
	}
	// Fixed, the same invite goes through: no seat was left taken.
	f.invite.worktrees.WorkersDir = ""
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatalf("retry: %s", res.Output)
	}
}

func TestRefusedDirectoryGivesTheSeatBack(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	f.invite.worktrees.ValidateDir = func(string) (string, error) { return "", os.ErrPermission }
	if res := f.inviteIso("coder-a"); !res.IsError {
		t.Fatal("refused dir accepted")
	}
	rows, err := f.store.CountWorkspaces(context.Background(), "anything")
	if err != nil || rows != 0 {
		t.Fatalf("%d %v", rows, err)
	}
	f.invite.worktrees.ValidateDir = func(d string) (string, error) { return filepath.EvalSymlinks(d) }
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatalf("retry after the refusal: %s", res.Output)
	}
	w := f.workspace("coder-a")
	if w.State != room.WorkspaceActive {
		t.Fatalf("state = %s", w.State)
	}
}

// --- 6. HEAD that left the recorded branch ---

func TestFinalizeDoesNotCommitWhenHeadLeftTheBranch(t *testing.T) {
	for name, leave := range map[string]func(t *testing.T, dir string){
		"detached":       func(t *testing.T, dir string) { gitT(t, dir, "checkout", "-q", "--detach") },
		"another branch": func(t *testing.T, dir string) { gitT(t, dir, "checkout", "-q", "-b", "elsewhere") },
	} {
		t.Run(name, func(t *testing.T) {
			repo := testRepo(t)
			f := newIsoFixture(t, repo, "coder-a")
			if res := f.inviteIso("coder-a"); res.IsError {
				t.Fatal(res.Output)
			}
			w := f.workspace("coder-a")
			leave(t, w.Path)
			writeT(t, filepath.Join(w.Path, "work.txt"), "w")
			err := FinalizeWorkspace(context.Background(), f.store, f.roomID(), "coder-a")
			if err == nil || !strings.Contains(err.Error(), "kayıtlı dalda değil") {
				t.Fatalf("err = %v, want the mismatch named", err)
			}
			if name == "detached" && !strings.Contains(err.Error(), "detached") {
				t.Fatalf("err = %v, want detached HEAD named", err)
			}
			if name != "detached" && !strings.Contains(err.Error(), "elsewhere") {
				t.Fatalf("err = %v, want the real branch named", err)
			}
			if n := gitT(t, repo, "rev-list", "--count", w.BaseSHA+".."+w.Branch); n != "0" {
				t.Fatalf("the recorded branch has %s commits", n)
			}
			if out := gitT(t, w.Path, "status", "--porcelain"); !strings.Contains(out, "work.txt") {
				t.Fatalf("the change was committed anyway: %q", out)
			}
			got := f.workspace("coder-a")
			if got.HeadSHA != w.BaseSHA {
				t.Fatalf("head = %s, want the recorded branch's tip %s", got.HeadSHA, w.BaseSHA)
			}
			ws := waitWorkspaces(t, call(t, f.wait, map[string]any{"room_id": f.roomID(), "agent_id": "coder-a", "timeout_s": 0}))["coder-a"]
			if ws == nil || ws.CommitError == "" || ws.HeadSHA != w.BaseSHA || ws.CommitsAhead != 0 {
				t.Fatalf("workspace = %+v", ws)
			}
		})
	}
}

// A worker that committed on its own branch itself needs no commit of ours, and
// its head is recorded.
func TestFinalizeAcceptsAWorkerThatCommittedItself(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	w := f.workspace("coder-a")
	writeT(t, filepath.Join(w.Path, "own.txt"), "o")
	gitT(t, w.Path, "add", "-A")
	gitT(t, w.Path, "commit", "-q", "-m", "mine")
	if err := FinalizeWorkspace(context.Background(), f.store, f.roomID(), "coder-a"); err != nil {
		t.Fatal(err)
	}
	if n := gitT(t, repo, "rev-list", "--count", w.BaseSHA+".."+w.Branch); n != "1" {
		t.Fatalf("commits = %s, want only the worker's own", n)
	}
	if got := f.workspace("coder-a"); got.HeadSHA != gitT(t, repo, "rev-parse", w.Branch) {
		t.Fatalf("head not recorded: %+v", got)
	}
}

// --- 3. commit only after the worker stopped ---

// The commit does not run on the cancelled context of an interrupted turn.
func TestFinalizeCommitsEvenWithACancelledContext(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	w := f.workspace("coder-a")
	writeT(t, filepath.Join(w.Path, "partial.txt"), "half")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := FinalizeWorkspace(ctx, f.store, f.roomID(), "coder-a"); err != nil {
		t.Fatal(err)
	}
	if n := gitT(t, repo, "rev-list", "--count", w.BaseSHA+".."+w.Branch); n != "1" {
		t.Fatalf("commits = %s", n)
	}
	if got := f.workspace("coder-a"); got.State != room.WorkspaceFinished {
		t.Fatalf("state = %s", got.State)
	}
}

type liveFunc func() string

func (l liveFunc) Live(context.Context, room.Participant, room.AgentSummary) (string, error) {
	return l(), nil
}

// isoWaitFixture is a worker invited with a result_schema whose result is ok.
func isoWaitFixture(t *testing.T, live AgentLiveState) (*isoFixture, Tool, room.Workspace) {
	t.Helper()
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	res := call(t, f.invite, map[string]any{"agent_id": "coder-a", "task": "t", "isolation": "worktree", "result_schema": json.RawMessage(summarySchema)})
	if res.IsError {
		t.Fatal(res.Output)
	}
	if _, err := f.store.CompleteResult(context.Background(), f.roomID(), "coder-a", json.RawMessage(`{"summary":"done"}`)); err != nil {
		t.Fatal(err)
	}
	wait := NewWaitAgentWith(f.store, WaitAgentOptions{Live: live, WorkerWorktrees: true}, "boss", "chat-boss")
	return f, wait, f.workspace("coder-a")
}

func shortPendingWait(t *testing.T, wait time.Duration) {
	t.Helper()
	oldWait, oldPoll := workspacePendingWait, workspacePollEvery
	workspacePendingWait, workspacePollEvery = wait, 10*time.Millisecond
	t.Cleanup(func() { workspacePendingWait, workspacePollEvery = oldWait, oldPoll })
}

// A final result whose worker still runs its turn is not committed: WaitAgent
// waits, then answers pending instead of a head that is about to move.
func TestWaitAgentDoesNotCommitWhileTheWorkersTurnRuns(t *testing.T) {
	shortPendingWait(t, 150*time.Millisecond)
	f, wait, w := isoWaitFixture(t, liveFunc(func() string { return "working" }))
	writeT(t, filepath.Join(w.Path, "half.txt"), "h")
	start := time.Now()
	res := call(t, wait, map[string]any{"room_id": f.roomID(), "agent_id": "coder-a", "timeout_s": 0})
	ws := waitWorkspaces(t, res)["coder-a"]
	if ws == nil || !ws.Pending || ws.HeadSHA != "" || ws.CommitError != "" {
		t.Fatalf("workspace = %+v\n%s", ws, res.Output)
	}
	if time.Since(start) < 140*time.Millisecond {
		t.Fatalf("answered after %s without waiting for the turn", time.Since(start))
	}
	if n := gitT(t, f.repo, "rev-list", "--count", w.BaseSHA+".."+w.Branch); n != "0" {
		t.Fatalf("a commit was made under a running worker (%s)", n)
	}
	if out := gitT(t, w.Path, "status", "--porcelain"); !strings.Contains(out, "half.txt") {
		t.Fatalf("status = %q", out)
	}
}

// The turn ends while WaitAgent waits: the end of the turn commits (what the
// worker wrote last included), WaitAgent only sees the result and says nothing
// about pending.
func TestWaitAgentSeesTheCommitOfATurnEndThatHappensWhileItWaits(t *testing.T) {
	shortPendingWait(t, 5*time.Second)
	f, wait, w := isoWaitFixture(t, liveFunc(func() string { return "done" }))
	turn := mustBeginWorkerTurn(t, context.Background(), f.store, room.SessionIDFor(f.roomID(), "coder-a"))
	writeT(t, filepath.Join(w.Path, "early.txt"), "e")
	go func() {
		time.Sleep(100 * time.Millisecond)
		// The worker writes once more after its result, then the turn ends and
		// the turn-end path commits.
		_ = os.WriteFile(filepath.Join(w.Path, "late.txt"), []byte("l"), 0o644)
		_ = turn.Finish(context.Background())
	}()
	res := call(t, wait, map[string]any{"room_id": f.roomID(), "agent_id": "coder-a", "timeout_s": 0})
	ws := waitWorkspaces(t, res)["coder-a"]
	if ws == nil || ws.Pending || ws.CommitsAhead != 1 || ws.FilesChanged != 2 || ws.CommitError != "" {
		t.Fatalf("workspace = %+v\n%s", ws, res.Output)
	}
	if out := gitT(t, f.repo, "show", "--name-only", "--format=", w.Branch); !strings.Contains(out, "early.txt") || !strings.Contains(out, "late.txt") {
		t.Fatalf("the commit holds %q", out)
	}
}

// A report never commits, running worker or idle one; a running worker's
// workspace says pending instead of numbers that are about to move.
func TestWorkspaceReportNeverCommits(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	if res := f.inviteIso("coder-a"); res.IsError {
		t.Fatal(res.Output)
	}
	w := f.workspace("coder-a")
	writeT(t, filepath.Join(w.Path, "x.txt"), "x")
	ctx := context.Background()
	busy := func(context.Context) bool { return true }
	for _, wait := range []bool{false, true} {
		shortPendingWait(t, 50*time.Millisecond)
		view, err := workspaceReport(ctx, f.store, f.roomID(), "coder-a", busy, wait)
		if err != nil || view == nil || !view.Pending || view.CommitsAhead != 0 || view.HeadSHA != "" || view.Branch != w.Branch {
			t.Fatalf("busy (wait=%v): view = %+v %v", wait, view, err)
		}
	}
	idle := func(context.Context) bool { return false }
	view, err := workspaceReport(ctx, f.store, f.roomID(), "coder-a", idle, false)
	if err != nil || view.Pending || view.CommitsAhead != 0 {
		t.Fatalf("idle view = %+v %v", view, err)
	}
	if n := gitT(t, repo, "rev-list", "--count", w.BaseSHA+".."+w.Branch); n != "0" {
		t.Fatalf("a report committed: %s", n)
	}
	if got := f.workspace("coder-a"); got.State != room.WorkspaceActive {
		t.Fatalf("a report changed the record: %+v", got)
	}
	// ListAgents and WaitAgent are readers as well.
	for _, tl := range []Tool{f.list, f.wait} {
		call(t, tl, map[string]any{"room_id": f.roomID(), "agent_id": "coder-a", "timeout_s": 0})
	}
	if n := gitT(t, repo, "rev-list", "--count", w.BaseSHA+".."+w.Branch); n != "0" {
		t.Fatalf("a tool call committed: %s", n)
	}
}

// --- 7. isolation: null ---

func TestIsolationNullIsRefusedWhileTheSwitchIsOff(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	f.invite.worktrees = nil
	for _, raw := range []string{
		`{"agent_id":"coder-a","task":"t","isolation":null}`,
		`{"agent_id":"coder-a","task":"t","isolation":"worktree"}`,
		`{"agent_id":"coder-a","task":"t","isolation":""}`,
	} {
		res := f.invite.Execute(context.Background(), json.RawMessage(raw))
		if !res.IsError || !strings.Contains(res.Output, "kapalı") {
			t.Fatalf("%s -> %+v, want the refusal", raw, res)
		}
	}
	if rooms, _ := f.store.ListRooms(context.Background(), 0); len(rooms) != 0 {
		t.Fatalf("a room was left: %+v", rooms)
	}
	if len(f.dispatcher.calls) != 0 {
		t.Fatal("a turn was dispatched")
	}
}

func TestIsolationNullMeansNotGivenWhileTheSwitchIsOn(t *testing.T) {
	repo := testRepo(t)
	f := newIsoFixture(t, repo, "coder-a")
	res := f.invite.Execute(context.Background(), json.RawMessage(`{"agent_id":"coder-a","task":"t","isolation":null}`))
	if res.IsError {
		t.Fatalf("null was refused: %s", res.Output)
	}
	if _, found, _ := f.store.WorkspaceFor(context.Background(), f.roomID(), "coder-a"); found {
		t.Fatal("null made a worktree")
	}
	if len(f.dispatcher.calls) != 1 || f.dispatcher.calls[0].workDir != repo {
		t.Fatalf("dispatches = %+v, want one in the parent's directory", f.dispatcher.calls)
	}
	// Any other value is still refused.
	for _, raw := range []string{`{"agent_id":"coder-a","task":"t","isolation":5}`, `{"agent_id":"coder-a","task":"t","isolation":"copy"}`} {
		if res := f.invite.Execute(context.Background(), json.RawMessage(raw)); !res.IsError {
			t.Fatalf("%s accepted", raw)
		}
	}
}

var _ = fmt.Sprint
