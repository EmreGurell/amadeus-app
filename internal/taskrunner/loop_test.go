package taskrunner

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRoomClient is an in-memory stand-in for internal/httpapi's real
// RoomClient (taskRunnerRoomClient) - enough to drive dispatchLoopTask,
// pollInFlightLoopTasks and the cancel machinery without a real gateway.
type fakeRoomClient struct {
	mu sync.Mutex

	createErr error
	creates   []RoomCreate
	// rooms holds each room's current snapshot, mutated by tests between
	// poll calls to simulate a turn finishing.
	rooms map[string]RoomSnapshot

	statusErr map[string]error
	closed    []string
	closeErr  error

	// afterCreate runs (outside the lock) right after a successful Create,
	// before returning to the caller - lets a test inject a state change
	// (e.g. another runner taking the task over) exactly between Create
	// succeeding and dispatchLoopTask's subsequent trackLoop+patch, the
	// narrow window a real 409 there would land in.
	afterCreate func()
	// beforeStatusReturn runs (outside the lock) right before Status returns
	// - lets a test simulate a lease loss racing in (a watchdog/heartbeat
	// failure, independent of this call) during the window
	// pollInFlightLoopTasks spends waiting on Status().
	beforeStatusReturn func()
	// nextStartCommitSHA is Amadeus#27 6e-1 - mirrors what the real
	// taskRunnerRoomClient.Create only ever sets on a FRESH worktree
	// (req.WorkDir == ""), never on a continuation, so tests can assert
	// dispatchLoopTask's patch behaves the same way for both.
	nextStartCommitSHA string
}

func newFakeRoomClient() *fakeRoomClient {
	return &fakeRoomClient{rooms: map[string]RoomSnapshot{}, statusErr: map[string]error{}}
}

func (f *fakeRoomClient) Create(_ context.Context, req RoomCreate) (RoomSnapshot, error) {
	f.mu.Lock()
	f.creates = append(f.creates, req)
	if f.createErr != nil {
		f.mu.Unlock()
		return RoomSnapshot{}, f.createErr
	}
	workDir := req.WorkDir
	var startCommitSHA string
	if workDir == "" {
		workDir = "/worktrees/" + req.RoomID
		startCommitSHA = f.nextStartCommitSHA
	}
	snap := RoomSnapshot{ID: req.RoomID, Status: roomStatusOpen, WorkDir: workDir, StartCommitSHA: startCommitSHA}
	f.rooms[req.RoomID] = snap
	f.mu.Unlock()
	if f.afterCreate != nil {
		f.afterCreate()
	}
	return snap, nil
}

func (f *fakeRoomClient) Status(_ context.Context, roomID string) (RoomSnapshot, error) {
	f.mu.Lock()
	if err := f.statusErr[roomID]; err != nil {
		f.mu.Unlock()
		return RoomSnapshot{}, err
	}
	snap, ok := f.rooms[roomID]
	f.mu.Unlock()
	if f.beforeStatusReturn != nil {
		f.beforeStatusReturn()
	}
	if !ok {
		return RoomSnapshot{}, &RoomOpError{Status: 404, Message: "no such room"}
	}
	return snap, nil
}

func (f *fakeRoomClient) Close(_ context.Context, roomID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append(f.closed, roomID)
	if f.closeErr != nil {
		return f.closeErr
	}
	if snap, ok := f.rooms[roomID]; ok && snap.Status == roomStatusOpen {
		snap.Status = roomStatusHardClosed
		f.rooms[roomID] = snap
	}
	return nil
}

// setStatus lets a test simulate a room finishing (or erroring) between poll
// cycles - room.Store's own view after RecordTurnUsage/CloseRoom.
func (f *fakeRoomClient) setStatus(roomID string, snap RoomSnapshot) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rooms[roomID] = snap
}

func (f *fakeRoomClient) createCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.creates)
}

func (f *fakeRoomClient) lastCreate() RoomCreate {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.creates[len(f.creates)-1]
}

func (f *fakeRoomClient) closedRooms() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.closed...)
}

// newLoopTestRunner builds a Runner wired to rooms and pointed at backend,
// without starting Run's poll loop - tests drive processLoop/
// pollInFlightLoopTasks/retryUnresolvedCancels directly for determinism.
func newLoopTestRunner(t *testing.T, backend *fakeBackend, rooms RoomClient) *Runner {
	t.Helper()
	runner, err := New(Config{
		SourceURL: "http://tasks.test", Token: "task-token", RunnerID: "runner-1", RunnerLabel: "sunucu",
		PollInterval: time.Hour, HeartbeatInterval: time.Hour,
		Executor: executorFunc(func(context.Context, Task, ApprovalHooks) (ExecutionResult, error) {
			t.Fatal("loop-mode görevler process() değil processLoop() ile yürütülmeli")
			return ExecutionResult{}, nil
		}),
		HTTPClient: backend.client, Rooms: rooms,
	})
	if err != nil {
		t.Fatal(err)
	}
	return runner
}

func loopTask(id int64, projectID *int64, continueOf *int64) Task {
	return Task{ID: id, Prompt: "coder ve QA ile bitir", SessionID: fmt.Sprintf("loop-%d", id),
		Mode: taskModeLoop, TargetAgentID: "hera", ProjectID: projectID, ContinueOfTaskID: continueOf}
}

func TestProcessLoop_DispatchesRoomAndRecordsWorktree(t *testing.T) {
	projectID := int64(7)
	task := loopTask(1, &projectID, nil)
	backend := newFakeBackend(t, task)
	backend.setProject(7, "~/repos/amadeus")
	rooms := newFakeRoomClient()
	rooms.nextStartCommitSHA = "abc123deadbeef"
	runner := newLoopTestRunner(t, backend, rooms)
	runner.homeDir = "/home/amadeus"

	// claim() is what a real poll cycle does first - mirrors Run()'s own
	// sequence so req.RepoDir sees claim()'s ownership assignment.
	claimed, err := runner.backend.claim(context.Background())
	if err != nil || claimed == nil {
		t.Fatalf("claim: %+v, %v", claimed, err)
	}

	runner.processLoop(context.Background(), *claimed)

	if got := rooms.createCount(); got != 1 {
		t.Fatalf("Create çağrı sayısı = %d, istenen 1", got)
	}
	create := rooms.lastCreate()
	if create.TargetAgentID != "hera" || create.Task != "coder ve QA ile bitir" {
		t.Fatalf("Create isteği = %+v", create)
	}
	if create.RepoDir != "/home/amadeus/repos/amadeus" {
		t.Fatalf("RepoDir expandHome edilmedi: %q", create.RepoDir)
	}
	if create.RoomID != "room-loop-1" {
		t.Fatalf("RoomID = %q, istenen loop-mode sessionID'sinden türetilmiş bir id (room-<session_id>)", create.RoomID)
	}
	if tracked := runner.trackedLoop(1); tracked == nil {
		t.Fatal("görev in-flight olarak işaretlenmedi")
	}
	got := backend.snapshot(1)
	if got.status != "running" || got.worktreePath != "/worktrees/"+create.RoomID {
		t.Fatalf("dispatch sonrası görev = %+v", got)
	}
	// Amadeus#27 6e-1: fresh dispatch must record which branch/commit it
	// actually started from.
	if got.branchName != "room-"+create.RoomID || got.startCommitSHA != "abc123deadbeef" {
		t.Fatalf("branch/commit kaydı = %+v", got)
	}
}

func TestProcessLoop_ContinuesExistingWorktree(t *testing.T) {
	priorID := int64(1)
	task := loopTask(2, nil, &priorID)
	backend := newFakeBackend(t, Task{ID: 1, Mode: taskModeLoop}, task)
	backend.setWorktreePath(1, "/worktrees/task-1")
	rooms := newFakeRoomClient()
	runner := newLoopTestRunner(t, backend, rooms)

	// Advance past task 1 (already "pending" with no owner) so claim() hands
	// out task 2 - this test only cares about task 2's continuation.
	backend.tasks[1].status = "done"

	claimed, err := runner.backend.claim(context.Background())
	if err != nil || claimed == nil || claimed.ID != 2 {
		t.Fatalf("claim: %+v, %v", claimed, err)
	}
	runner.processLoop(context.Background(), *claimed)

	create := rooms.lastCreate()
	if create.WorkDir != "/worktrees/task-1" || create.RepoDir != "" {
		t.Fatalf("continue_of_task_id worktree'i kullanmadı: %+v", create)
	}
	// Amadeus#27 6e-1: a continuation's branch/start commit were already
	// recorded on the ORIGINAL task (id 1) - this task (id 2) must not
	// claim a fresh one just because req.RoomID names a new room.
	if got := backend.snapshot(2); got.branchName != "" || got.startCommitSHA != "" {
		t.Fatalf("continuation branch/commit kaydetti: %+v, istenen boş", got)
	}
}

func TestProcessLoop_MissingWorktreeOnContinuationFailsWithoutDispatch(t *testing.T) {
	priorID := int64(1)
	task := loopTask(2, nil, &priorID)
	backend := newFakeBackend(t, Task{ID: 1, Mode: taskModeLoop}, task)
	// no setWorktreePath: prior task never actually ran.
	backend.tasks[1].status = "done"
	rooms := newFakeRoomClient()
	runner := newLoopTestRunner(t, backend, rooms)

	claimed, err := runner.backend.claim(context.Background())
	if err != nil || claimed == nil || claimed.ID != 2 {
		t.Fatalf("claim: %+v, %v", claimed, err)
	}
	runner.processLoop(context.Background(), *claimed)

	if got := rooms.createCount(); got != 0 {
		t.Fatalf("worktree'i olmayan bir devam görevi Create'e ulaşmamalı, ulaştı: %d kez", got)
	}
	backend.waitStatus(t, 2, "error")
}

func TestPollInFlightLoopTasks_ReportsDoneOnHardClose(t *testing.T) {
	projectID := int64(1)
	task := loopTask(1, &projectID, nil)
	backend := newFakeBackend(t, task)
	backend.setProject(1, "/repo")
	rooms := newFakeRoomClient()
	runner := newLoopTestRunner(t, backend, rooms)

	claimed, _ := runner.backend.claim(context.Background())
	runner.processLoop(context.Background(), *claimed)
	roomID := rooms.lastCreate().RoomID

	// Not finished yet - a poll here must not report anything.
	runner.pollInFlightLoopTasks(context.Background())
	if got := backend.snapshot(1); got.status != "running" {
		t.Fatalf("bitmemiş oda erken raporlandı: %+v", got)
	}

	rooms.setStatus(roomID, RoomSnapshot{ID: roomID, Status: roomStatusHardClosed, LastMessage: "bitti: PR açıldı"})
	runner.pollInFlightLoopTasks(context.Background())

	backend.waitStatus(t, 1, "done")
	got := backend.snapshot(1)
	if got.output != "bitti: PR açıldı" {
		t.Fatalf("done çıktısı = %q", got.output)
	}
	if runner.trackedLoop(1) != nil {
		t.Fatal("raporlanan görev hâlâ in-flight listesinde")
	}
}

func TestPollInFlightLoopTasks_ReportsErrorOnBudgetExceeded(t *testing.T) {
	projectID := int64(1)
	task := loopTask(1, &projectID, nil)
	backend := newFakeBackend(t, task)
	backend.setProject(1, "/repo")
	rooms := newFakeRoomClient()
	runner := newLoopTestRunner(t, backend, rooms)

	claimed, _ := runner.backend.claim(context.Background())
	runner.processLoop(context.Background(), *claimed)
	roomID := rooms.lastCreate().RoomID

	rooms.setStatus(roomID, RoomSnapshot{ID: roomID, Status: roomStatusBudgetExceeded, TotalTurns: 40, TotalCostUSD: 3.01})
	runner.pollInFlightLoopTasks(context.Background())

	backend.waitStatus(t, 1, "error")
	got := backend.snapshot(1)
	if got.errorMessage == "" {
		t.Fatal("bütçe aşımı error_message boş bırakıldı")
	}
}

// Amadeus#27 6g: a graceful shutdown (SIGTERM - Run()'s poll loop exits,
// stopInFlightLeases runs) must report an in-flight loop task's row as an
// explicit, clearly-labelled "error" and close its room - not just stop
// renewing its lease and leave it looking "running" for up to
// TASK_LEASE_MS (5 minutes) until the next claim() sweep notices. Before
// this slice, stopInFlightLeases only ever called stopLease(); this is a
// regression test for that gap.
func TestStopInFlightLeases_ReportsActiveLoopTasksAsErrorAndClosesRooms(t *testing.T) {
	projectID := int64(1)
	task := loopTask(1, &projectID, nil)
	backend := newFakeBackend(t, task)
	backend.setProject(1, "/repo")
	rooms := newFakeRoomClient()
	runner := newLoopTestRunner(t, backend, rooms)

	claimed, _ := runner.backend.claim(context.Background())
	runner.processLoop(context.Background(), *claimed)
	roomID := rooms.lastCreate().RoomID
	if runner.trackedLoop(1) == nil {
		t.Fatal("dispatch sonrası görev in-flight olarak işaretlenmedi")
	}

	runner.stopInFlightLeases()

	got := backend.snapshot(1)
	if got.status != "error" || !strings.Contains(got.errorMessage, "kapanıyor") {
		t.Fatalf("shutdown sonrası görev = %+v, istenen açık bir 'kapanıyor' hata raporu", got)
	}
	if closed := rooms.closedRooms(); len(closed) != 1 || closed[0] != roomID {
		t.Fatalf("closedRooms() = %v, istenen [%s]", closed, roomID)
	}
	if runner.trackedLoop(1) != nil {
		t.Fatal("shutdown sonrası görev hâlâ in-flight listesinde")
	}
}

// Amadeus#27 6g review finding: a shutdown report must make exactly ONE
// bounded attempt, never reportOutcome's multi-attempt retry loop (which
// can run well past the ~11s window the process actually has left to live
// once shutdown starts - see shutdownReportTimeout's own doc comment).
func TestStopInFlightLeases_MakesOnlyOneReportAttemptEvenWhenPatchFails(t *testing.T) {
	projectID := int64(1)
	task := loopTask(1, &projectID, nil)
	backend := newFakeBackend(t, task)
	backend.setProject(1, "/repo")
	rooms := newFakeRoomClient()
	runner := newLoopTestRunner(t, backend, rooms)

	claimed, _ := runner.backend.claim(context.Background())
	runner.processLoop(context.Background(), *claimed)
	// A retryable failure (5xx) on every attempt - reportOutcome's own
	// retry loop would keep trying up to reportAttempts (3) times; a
	// shutdown report must not.
	backend.failPatches(http.StatusInternalServerError, 0)

	runner.stopInFlightLeases()

	if got := backend.patchStatusAttempts("error"); got != 1 {
		t.Fatalf("error PATCH attempts = %d, want exactly 1 (no retry loop at shutdown)", got)
	}
}

// A task another path (a concurrent handleLoopLeaseLoss) already claimed
// and reported must never be double-reported by stopInFlightLeases - the
// same untrackLoop-arbitrates-ownership guarantee pollInFlightLoopTasks
// already relies on.
func TestStopInFlightLeases_SkipsATaskAlreadyUntrackedByAnotherPath(t *testing.T) {
	projectID := int64(1)
	task := loopTask(1, &projectID, nil)
	backend := newFakeBackend(t, task)
	backend.setProject(1, "/repo")
	rooms := newFakeRoomClient()
	runner := newLoopTestRunner(t, backend, rooms)

	claimed, _ := runner.backend.claim(context.Background())
	runner.processLoop(context.Background(), *claimed)

	// Simulate a lease loss racing in and winning first - it untracks and
	// reports on its own, exactly what handleLoopLeaseLoss does.
	tracked := runner.untrackLoop(1)
	if tracked == nil {
		t.Fatal("test setup: task should have been tracked")
	}
	tracked.stopLease()
	runner.reportOutcome(1, taskPatch{Status: "error", ErrorMessage: "kira kaybedildi (test)"})

	// Nothing left in-flight - stopInFlightLeases must be a no-op, never
	// re-reporting or re-closing an already-settled task.
	runner.stopInFlightLeases()

	if closed := rooms.closedRooms(); len(closed) != 0 {
		t.Fatalf("closedRooms() = %v, istenen boş (oda zaten başka bir yoldan kapatılmamıştı)", closed)
	}
	got := backend.snapshot(1)
	if got.errorMessage != "kira kaybedildi (test)" {
		t.Fatalf("errorMessage = %q, shutdown raporu tarafından üzerine yazılmamalıydı", got.errorMessage)
	}
}

func TestDispatchLoopTask_LeaseLostBeforeCreateSkipsRoomCreation(t *testing.T) {
	projectID := int64(1)
	task := loopTask(1, &projectID, nil)
	backend := newFakeBackend(t, task)
	backend.setProject(1, "/repo")
	rooms := newFakeRoomClient()
	runner := newLoopTestRunner(t, backend, rooms)

	claimed, _ := runner.backend.claim(context.Background())
	// Simulate another runner having taken the row over before this one
	// could even ask the backend for the project - dispatchLoopTask must
	// notice via lease.lostOwnership() and never call Create.
	backend.takeOver(1, "someone-else")

	runner.processLoop(context.Background(), *claimed)

	if got := rooms.createCount(); got != 0 {
		t.Fatalf("sahipliği kaybedilmiş bir görev odaya dispatch edilmemeli, edildi: %d kez", got)
	}
}

// TestProcessLoop_OwnershipLostRightAfterCreateDoesNotDoubleStopLease is a
// regression test for a real review finding: a 409 on the WorktreePath patch
// that runs immediately after trackLoop (dispatchLoopTask) used to reach
// taskLease.start's stop-channel close twice - once via dispatchLoopTask's
// own inline lostOwnership cleanup, once via processLoop's fallback
// `else { stopLease() }` after dispatchLoopTask returns an error - and a
// second close on a plain channel panics, taking the whole gateway process
// down with it. taskLease.start's returned closer is now sync.Once-guarded;
// this test's only real assertion is that calling processLoop here does not
// panic, plus that cleanup still leaves the task untracked exactly once.
func TestProcessLoop_OwnershipLostRightAfterCreateDoesNotDoubleStopLease(t *testing.T) {
	projectID := int64(1)
	task := loopTask(1, &projectID, nil)
	backend := newFakeBackend(t, task)
	backend.setProject(1, "/repo")
	rooms := newFakeRoomClient()
	// Simulates another runner taking the row over in the narrow window
	// between Create succeeding and dispatchLoopTask's own WorktreePath
	// patch - a real 409 lands exactly here in production.
	rooms.afterCreate = func() { backend.takeOver(1, "someone-else") }
	runner := newLoopTestRunner(t, backend, rooms)

	claimed, err := runner.backend.claim(context.Background())
	if err != nil || claimed == nil {
		t.Fatalf("claim: %+v, %v", claimed, err)
	}

	runner.processLoop(context.Background(), *claimed) // must not panic

	if tracked := runner.trackedLoop(1); tracked != nil {
		t.Fatal("sahipliği kaybedilen görev hâlâ in-flight olarak işaretli")
	}
}

// TestPollInFlightLoopTasks_LeaseLostDuringStatusCallDoesNotOverwriteReport
// is a regression test for a real review finding: pollInFlightLoopTasks used
// to check lostOwnership() ONCE, before calling the (potentially slow)
// Status(), and report whatever Status() returned unconditionally after -
// if a watchdog/heartbeat failure raced in and called handleLoopLeaseLoss
// (which already wrote its own final "error" status) while Status() was
// still in flight, poll's own report would land right after it and silently
// overwrite that error with "done" (or vice versa) - the real backend's
// ownership check is just runner_id, and both writes come from the SAME
// runner_id, so it accepts either one, last write wins. Poll now re-checks
// lostOwnership() after Status() returns and only reports if it can win the
// untrackLoop claim - this proves the earlier, already-written "error"
// survives instead of being clobbered by the room's own (successful, but
// no longer this runner's business to report) hard_closed status.
func TestPollInFlightLoopTasks_LeaseLostDuringStatusCallDoesNotOverwriteReport(t *testing.T) {
	projectID := int64(1)
	task := loopTask(1, &projectID, nil)
	backend := newFakeBackend(t, task)
	backend.setProject(1, "/repo")
	rooms := newFakeRoomClient()
	runner := newLoopTestRunner(t, backend, rooms)

	claimed, _ := runner.backend.claim(context.Background())
	runner.processLoop(context.Background(), *claimed)
	tracked := runner.trackedLoop(1)
	if tracked == nil {
		t.Fatal("dispatch başarısız, test kurulamadı")
	}
	roomID := rooms.lastCreate().RoomID
	// The room finished successfully - if poll's own stale check were used,
	// this is what it would (wrongly) report.
	rooms.setStatus(roomID, RoomSnapshot{ID: roomID, Status: roomStatusHardClosed, LastMessage: "başarıyla bitti"})

	rooms.beforeStatusReturn = func() {
		tracked.lease.loseOwnership(ownershipExpired, fmt.Errorf("simüle edilen kira kaybı"))
	}

	runner.pollInFlightLoopTasks(context.Background())

	// handleLoopLeaseLoss's own report (triggered synchronously from inside
	// the Status() call above, via loseOwnership) must be the one standing -
	// wait for it since it does its own backend.patch retry loop.
	backend.waitStatus(t, 1, "error")
	if got := backend.snapshot(1); got.status != "error" {
		t.Fatalf("kira kaybı sonrası durum = %q, want error (poll'un kendi raporu üzerine yazmış olabilir)", got.status)
	}
}

func TestRequestLoopCancel_ClosesRoomAndIsIdempotent(t *testing.T) {
	rooms := newFakeRoomClient()
	backend := newFakeBackend(t, loopTask(1, func() *int64 { v := int64(1); return &v }(), nil))
	runner := newLoopTestRunner(t, backend, rooms)

	runner.requestLoopCancel(1, "room-x", "test sebebi")
	runner.waitCancelSettled(t, 1)

	closed := rooms.closedRooms()
	if len(closed) != 1 || closed[0] != "room-x" {
		t.Fatalf("Close çağrıları = %v", closed)
	}
	// A second request for the same task while none is pending any more
	// must be a no-op key collision guard, not a second close - requestLoopCancel
	// only refuses a request already in pendingCancels, and this one already
	// cleared itself on success, so calling again is a fresh, equally valid
	// cancel of the same room (idempotent on the room side via CloseRoom).
	runner.requestLoopCancel(1, "room-x", "ikinci sebep")
	runner.waitCancelSettled(t, 1)
	if got := len(rooms.closedRooms()); got != 2 {
		t.Fatalf("Close ikinci kez çağrılmadı: %d", got)
	}
}

// Amadeus#27 6d-2: loopCreateRequest attempts a fresh clone only when a
// project has a github_url AND this runner has an environmentID to
// authenticate with - otherwise behaviour must be byte-for-byte what it
// was before 6d (a missing repoDir surfaces later, at worktree.Create).

func initBareGitRepoForLoopTest(t *testing.T) string {
	t.Helper()
	run := func(dir string, args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	work := t.TempDir()
	run(work, "init", "-q", "-b", "main")
	run(work, "config", "user.email", "test@example.com")
	run(work, "config", "user.name", "test")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(work, "add", "-A")
	run(work, "commit", "-q", "-m", "initial")

	bare := t.TempDir()
	run(work, "clone", "-q", "--bare", work, bare)
	return bare
}

func TestLoopCreateRequest_ClonesWhenRepoDirMissingGithubURLSetAndEnvironmentConfigured(t *testing.T) {
	bare := initBareGitRepoForLoopTest(t)
	allowedRoot := t.TempDir()
	repoDir := filepath.Join(allowedRoot, "amadeus")

	projectID := int64(7)
	backend := newFakeBackend(t, loopTask(1, &projectID, nil))
	backend.setProject(7, repoDir)
	backend.setProjectGithubURL(7, bare)
	backend.setCloneCredential(7, cloneCredentialView{RepoURL: bare})
	runner := newLoopTestRunner(t, backend, newFakeRoomClient())
	runner.environmentID = "vps-1"
	runner.allowedProjectRoots = []string{allowedRoot}

	req, err := runner.loopCreateRequest(context.Background(), loopTask(1, &projectID, nil))
	if err != nil {
		t.Fatalf("loopCreateRequest: %v", err)
	}
	if req.RepoDir != repoDir {
		t.Fatalf("RepoDir = %q, want %q", req.RepoDir, repoDir)
	}
	if _, err := os.Stat(filepath.Join(repoDir, ".git")); err != nil {
		t.Fatalf("clone did not land at %s: %v", repoDir, err)
	}
	if got := backend.cloneCredentialCallCount(); got != 1 {
		t.Fatalf("clone-credential çağrı sayısı = %d, istenen 1", got)
	}
}

func TestLoopCreateRequest_SkipsCloneWhenRepoDirAlreadyExists(t *testing.T) {
	allowedRoot := t.TempDir()
	repoDir := filepath.Join(allowedRoot, "amadeus")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A directory with no .git is NOT a real repo - Exists must say so, and
	// this test's whole point is confirming the ALREADY-a-repo case is a
	// no-op, so give it one.
	if out, err := exec.Command("git", "init", "-q", repoDir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}

	projectID := int64(7)
	backend := newFakeBackend(t, loopTask(1, &projectID, nil))
	backend.setProject(7, repoDir)
	backend.setProjectGithubURL(7, "https://github.com/a/b.git")
	runner := newLoopTestRunner(t, backend, newFakeRoomClient())
	runner.environmentID = "vps-1"
	runner.allowedProjectRoots = []string{allowedRoot}

	req, err := runner.loopCreateRequest(context.Background(), loopTask(1, &projectID, nil))
	if err != nil {
		t.Fatalf("loopCreateRequest: %v", err)
	}
	if req.RepoDir != repoDir {
		t.Fatalf("RepoDir = %q, want %q", req.RepoDir, repoDir)
	}
	if got := backend.cloneCredentialCallCount(); got != 0 {
		t.Fatalf("clone-credential çağrı sayısı = %d, istenen 0 (repoDir zaten vardı)", got)
	}
}

func TestLoopCreateRequest_SkipsCloneAttemptWhenGithubURLEmpty(t *testing.T) {
	allowedRoot := t.TempDir()
	repoDir := filepath.Join(allowedRoot, "does-not-exist-yet")

	projectID := int64(7)
	backend := newFakeBackend(t, loopTask(1, &projectID, nil))
	backend.setProject(7, repoDir) // no setProjectGithubURL: local-only project
	runner := newLoopTestRunner(t, backend, newFakeRoomClient())
	runner.environmentID = "vps-1"
	runner.allowedProjectRoots = []string{allowedRoot}

	req, err := runner.loopCreateRequest(context.Background(), loopTask(1, &projectID, nil))
	if err != nil {
		t.Fatalf("loopCreateRequest: %v (a local-only project's missing repoDir must surface later, at worktree.Create - not here)", err)
	}
	if req.RepoDir != repoDir {
		t.Fatalf("RepoDir = %q, want %q", req.RepoDir, repoDir)
	}
	if got := backend.cloneCredentialCallCount(); got != 0 {
		t.Fatalf("clone-credential çağrı sayısı = %d, istenen 0 (github_url yok)", got)
	}
}

func TestLoopCreateRequest_SkipsCloneAttemptWhenEnvironmentIDEmpty(t *testing.T) {
	allowedRoot := t.TempDir()
	repoDir := filepath.Join(allowedRoot, "does-not-exist-yet")

	projectID := int64(7)
	backend := newFakeBackend(t, loopTask(1, &projectID, nil))
	backend.setProject(7, repoDir)
	backend.setProjectGithubURL(7, "https://github.com/a/b.git")
	runner := newLoopTestRunner(t, backend, newFakeRoomClient())
	// runner.environmentID left at its zero value - no -center-url/-environment-id.
	runner.allowedProjectRoots = []string{allowedRoot}

	req, err := runner.loopCreateRequest(context.Background(), loopTask(1, &projectID, nil))
	if err != nil {
		t.Fatalf("loopCreateRequest: %v (no environmentID means this gateway cannot authenticate a clone)", err)
	}
	if req.RepoDir != repoDir {
		t.Fatalf("RepoDir = %q, want %q", req.RepoDir, repoDir)
	}
	if got := backend.cloneCredentialCallCount(); got != 0 {
		t.Fatalf("clone-credential çağrı sayısı = %d, istenen 0 (environment_id yok)", got)
	}
}

func TestLoopCreateRequest_RefusesCloneOutsideAllowedRoots(t *testing.T) {
	base := t.TempDir()
	repoDir := filepath.Join(base, "outside-any-allowed-root")

	projectID := int64(7)
	backend := newFakeBackend(t, loopTask(1, &projectID, nil))
	backend.setProject(7, repoDir)
	backend.setProjectGithubURL(7, "https://github.com/a/b.git")
	runner := newLoopTestRunner(t, backend, newFakeRoomClient())
	runner.environmentID = "vps-1"
	// allowedProjectRoots left empty - "cloning disabled", not "unbounded".

	_, err := runner.loopCreateRequest(context.Background(), loopTask(1, &projectID, nil))
	if err == nil {
		t.Fatal("loopCreateRequest: want an error for a target outside every allowed root")
	}
	if got := backend.cloneCredentialCallCount(); got != 0 {
		t.Fatalf("clone-credential çağrı sayısı = %d, istenen 0 (allowlist kontrolü kimlik bilgisi istemeden önce olmalı)", got)
	}
}

func TestLoopCreateRequest_PropagatesCloneCredentialFetchFailure(t *testing.T) {
	allowedRoot := t.TempDir()
	repoDir := filepath.Join(allowedRoot, "amadeus")

	projectID := int64(7)
	backend := newFakeBackend(t, loopTask(1, &projectID, nil))
	backend.setProject(7, repoDir)
	backend.setProjectGithubURL(7, "https://github.com/a/b.git")
	backend.setCloneCredentialErr(http.StatusForbidden)
	runner := newLoopTestRunner(t, backend, newFakeRoomClient())
	runner.environmentID = "vps-1"
	runner.allowedProjectRoots = []string{allowedRoot}

	_, err := runner.loopCreateRequest(context.Background(), loopTask(1, &projectID, nil))
	if err == nil {
		t.Fatal("loopCreateRequest: want an error when the backend refuses the clone credential")
	}
	if !strings.Contains(err.Error(), "ortamı hazırlanamadı") {
		t.Fatalf("err = %v, want it to name project environment preparation", err)
	}
}

// waitCancelSettled blocks until taskID's cancel either succeeded (no longer
// in pendingCancels at all) or gave up (unresolved, not currently in
// flight) - attemptLoopCancel runs on requestLoopCancel's own goroutine, and
// a freshly queued entry starts with inFlight==false too, so "not in
// flight" alone cannot distinguish "not started yet" from "done".
func (r *Runner) waitCancelSettled(t *testing.T, taskID int64) {
	t.Helper()
	deadline := time.Now().Add(waitForDeadline)
	for time.Now().Before(deadline) {
		r.cancelsMu.Lock()
		entry, exists := r.pendingCancels[taskID]
		settled := !exists || (entry.unresolved && !entry.inFlight)
		r.cancelsMu.Unlock()
		if settled {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("görev %d için bekleyen iptal zaman aşımında yerleşmedi", taskID)
}

func TestLoopTaskWallBudgetRequestsRoomCancellation(t *testing.T) {
	projectID := int64(7)
	task := loopTask(1, &projectID, nil)
	backend := newFakeBackend(t, task)
	backend.setProject(7, "/workspace/project")
	rooms := newFakeRoomClient()
	runner := newLoopTestRunner(t, backend, rooms)
	runner.taskMaxWallTime = 40 * time.Millisecond
	claimed, err := runner.backend.claim(context.Background())
	if err != nil || claimed == nil {
		t.Fatalf("claim: %v", err)
	}
	runner.processLoop(context.Background(), *claimed)
	backend.waitStatus(t, task.ID, "error")
	deadline := time.Now().Add(time.Second)
	for len(rooms.closedRooms()) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := rooms.closedRooms(); len(got) != 1 || got[0] != loopRoomID(task.SessionID) {
		t.Fatalf("closed rooms: %v", got)
	}
	if got := backend.snapshot(task.ID); !strings.Contains(got.errorMessage, "süre sınırı") || !strings.Contains(got.errorMessage, "doğrulanmadı") {
		t.Fatalf("budget error: %q", got.errorMessage)
	}
}

func TestLoopBudgetPreservesTerminalRoomNotYetPolled(t *testing.T) {
	projectID := int64(7)
	task := loopTask(1, &projectID, nil)
	backend := newFakeBackend(t, task)
	backend.setProject(7, "/workspace/project")
	rooms := newFakeRoomClient()
	runner := newLoopTestRunner(t, backend, rooms)
	runner.taskMaxWallTime = 60 * time.Millisecond
	claimed, err := runner.backend.claim(context.Background())
	if err != nil || claimed == nil {
		t.Fatalf("claim: %v", err)
	}
	runner.processLoop(context.Background(), *claimed)
	rooms.setStatus(loopRoomID(task.SessionID), RoomSnapshot{Status: roomStatusHardClosed, LastMessage: "finished"})
	backend.waitStatus(t, task.ID, "done")
	if got := backend.snapshot(task.ID); got.output != "finished" {
		t.Fatalf("output = %q", got.output)
	}
	if got := rooms.closedRooms(); len(got) != 0 {
		t.Fatalf("already finished room was canceled: %v", got)
	}
}

func TestShutdownWaitsForBudgetCleanup(t *testing.T) {
	projectID := int64(7)
	task := loopTask(1, &projectID, nil)
	backend := newFakeBackend(t, task)
	backend.setProject(7, "/workspace/project")
	rooms := newFakeRoomClient()
	entered, release := make(chan struct{}), make(chan struct{})
	rooms.beforeStatusReturn = func() { close(entered); <-release }
	runner := newLoopTestRunner(t, backend, rooms)
	runner.taskMaxWallTime = 40 * time.Millisecond
	claimed, err := runner.backend.claim(context.Background())
	if err != nil || claimed == nil {
		t.Fatalf("claim: %v", err)
	}
	runner.processLoop(context.Background(), *claimed)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("cleanup did not start")
	}
	done := make(chan struct{})
	go func() { runner.stopInFlightLeases(); runner.budgetCleanup.Wait(); close(done) }()
	select {
	case <-done:
		t.Fatal("shutdown returned before cleanup")
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("shutdown did not finish")
	}
	if got := backend.snapshot(task.ID); got.status != "error" {
		t.Fatalf("status = %q", got.status)
	}
}
