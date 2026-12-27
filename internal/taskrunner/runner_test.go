package taskrunner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/harness/approval"
)

func TestRunnerClaimExecuteReport(t *testing.T) {
	backend := newFakeBackend(t, Task{ID: 1, Prompt: "işi yap", RequestedAgentID: "hera", SessionID: "s1", Mode: "single", PreApproved: []string{"Bash:go test"}})
	executor := executorFunc(func(_ context.Context, task Task, _ ApprovalHooks) (ExecutionResult, error) {
		if task.PreApproved[0] != "Bash:go test" {
			t.Fatalf("pre_approved = %v", task.PreApproved)
		}
		return ExecutionResult{Output: "bitti", AccountID: "claude-1", WorktreePath: "/srv/amadeus/work/verified-task-1"}, nil
	})
	runner := newTestRunner(t, backend, executor, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	done := runAsync(runner, ctx)
	backend.waitStatus(t, 1, "done")
	cancel()
	waitDone(t, done)

	task := backend.snapshot(1)
	if task.output != "bitti" || task.accountID != "claude-1" || task.assignedAgentID != "hera" || task.worktreePath != "/srv/amadeus/work/verified-task-1" {
		t.Fatalf("rapor = %+v", task)
	}
	stats := backend.stats()
	if stats.lastClaim.Runner != RunnerServer || stats.lastClaim.Label != "sunucu" {
		t.Fatalf("claim = %+v", stats.lastClaim)
	}
	if stats.authorization != "Bearer task-token" {
		t.Fatalf("Authorization = %q", stats.authorization)
	}
}

func TestTaskDecodesAutomationModelTargetFields(t *testing.T) {
	var task Task
	err := json.Unmarshal([]byte(`{"id":19,"target_brand":"codex","model":"gpt-5-codex","requested_account_id":"codex-2","effort":"ultra","fast":true}`), &task)
	if err != nil {
		t.Fatal(err)
	}
	if task.TargetBrand != "codex" || task.Model != "gpt-5-codex" || task.RequestedAccountID != "codex-2" || task.Effort != "ultra" || !task.Fast {
		t.Fatalf("decoded model target = %+v", task)
	}
}

func TestUnsupportedReasonAllowsPersonaFreeModelTaskWithoutRooms(t *testing.T) {
	projectID := int64(7)
	runner := &Runner{}
	task := Task{
		Mode: taskModeLoop, TargetBrand: "claude", Model: "claude-opus-4-1-20250805",
		ProjectID: &projectID,
	}
	if reason := runner.unsupportedReason(task); reason != "" {
		t.Fatalf("unsupportedReason = %q, want model task accepted without rooms", reason)
	}
}

func TestRunnerWaitsOnEmptyQueue(t *testing.T) {
	backend := newFakeBackend(t)
	var executions atomic.Int32
	runner := newTestRunner(t, backend, executorFunc(func(context.Context, Task, ApprovalHooks) (ExecutionResult, error) {
		executions.Add(1)
		return ExecutionResult{}, nil
	}), time.Hour)
	runner.pollInterval = 10 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Millisecond)
	defer cancel()
	runner.Run(ctx)
	if stats := backend.stats(); stats.claims < 2 || executions.Load() != 0 {
		t.Fatalf("claim=%d execution=%d", stats.claims, executions.Load())
	}
}

func TestRunnerContinuesAfterTaskError(t *testing.T) {
	backend := newFakeBackend(t,
		Task{ID: 1, Prompt: "bozuk", RequestedAgentID: "hera", SessionID: "s1", Mode: "single"},
		Task{ID: 2, Prompt: "sağlam", RequestedAgentID: "hades", SessionID: "s2", Mode: "single"},
	)
	runner := newTestRunner(t, backend, executorFunc(func(_ context.Context, task Task, _ ApprovalHooks) (ExecutionResult, error) {
		if task.ID == 1 {
			return ExecutionResult{}, errors.New("model çöktü")
		}
		return ExecutionResult{Output: "ikinci bitti", AccountID: "codex-1"}, nil
	}), time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	done := runAsync(runner, ctx)
	backend.waitStatus(t, 2, "done")
	cancel()
	waitDone(t, done)
	if first := backend.snapshot(1); first.status != "error" || first.errorMessage != "model çöktü" {
		t.Fatalf("ilk görev = %+v", first)
	}
}

func TestRunnerHeartbeatContinuesWhileApprovalIsPaused(t *testing.T) {
	if DefaultHeartbeatInterval != TaskLeaseDuration/2 {
		t.Fatalf("heartbeat = %s, lease yarısı = %s", DefaultHeartbeatInterval, TaskLeaseDuration/2)
	}
	backend := newFakeBackend(t, Task{ID: 1, Prompt: "yaz", RequestedAgentID: "hera", SessionID: "s1", Mode: "single"})
	waiting := make(chan struct{})
	approved := make(chan struct{})
	executor := executorFunc(func(_ context.Context, _ Task, hooks ApprovalHooks) (ExecutionResult, error) {
		req := approval.Request{ID: "ap-1", SessionID: "s1"}
		hooks.Waiting(req)
		close(waiting)
		<-approved
		hooks.Resolved(req)
		return ExecutionResult{Output: "onaydan sonra bitti", AccountID: "claude-1"}, nil
	})
	runner := newTestRunner(t, backend, executor, 10*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	done := runAsync(runner, ctx)
	select {
	case <-waiting:
	case <-time.After(time.Second):
		t.Fatal("onay bekleme durumu başlamadı")
	}
	backend.waitHeartbeatCount(t, 2)
	backend.waitStatus(t, 1, "paused")
	if got := backend.snapshot(1); got.status != "paused" || got.output != approvalPendingPrefix+"ap-1" {
		t.Fatalf("onay bekleyen görev = %+v", got)
	}
	if claimed := backend.claimAs(t, "competitor"); claimed != nil {
		t.Fatalf("paused görev ikinci kez claim edildi: %+v", claimed)
	}
	close(approved)
	backend.waitStatus(t, 1, "done")
	cancel()
	waitDone(t, done)
	stats := backend.stats()
	if stats.heartbeatSuccess < 2 {
		t.Fatalf("onay sırasında başarılı heartbeat = %d/%d", stats.heartbeatSuccess, stats.heartbeats)
	}
	if !backend.sawStatus("paused") || !backend.sawStatus("running") {
		t.Fatalf("durum geçişleri = %v", stats.statusPatches)
	}
}

func TestRunnerCancellationReportsActiveTask(t *testing.T) {
	backend := newFakeBackend(t, Task{ID: 1, Prompt: "uzun", RequestedAgentID: "hera", SessionID: "s1", Mode: "single"})
	started := make(chan struct{})
	executor := executorFunc(func(ctx context.Context, _ Task, _ ApprovalHooks) (ExecutionResult, error) {
		close(started)
		<-ctx.Done()
		return ExecutionResult{}, ctx.Err()
	})
	runner := newTestRunner(t, backend, executor, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	done := runAsync(runner, ctx)
	<-started
	cancel()
	waitDone(t, done)
	got := backend.snapshot(1)
	if got.status != "error" || got.errorMessage != shutdownErrorMessage {
		t.Fatalf("iptal edilen görev = %+v", got)
	}
}

func TestRunnerReleasesUnsupportedTasksWithoutExecuting(t *testing.T) {
	projectID := int64(1)
	for _, tc := range []struct {
		name  string
		task  Task
		rooms RoomClient // nil = no room subsystem configured
		want  string
	}{
		{"ajan yok", Task{ID: 1, Prompt: "sınıflandır", SessionID: "s1", Mode: "single"}, nil, unsupportedAgentReason},
		{"bilinmeyen mode", Task{ID: 1, Prompt: "?", SessionID: "s1", Mode: "garbage"}, nil, unsupportedModeReason},
		{"loop ama oda alt sistemi yok", Task{ID: 1, Prompt: "orkestre et", SessionID: "s1", Mode: "loop", TargetAgentID: "hera", ProjectID: &projectID}, nil, unsupportedRoomsReason},
		{"loop ama target_agent_id yok", Task{ID: 1, Prompt: "orkestre et", SessionID: "s1", Mode: "loop", ProjectID: &projectID}, &fakeRoomClient{}, unsupportedAgentReason},
		{"loop ama project_id/continue_of_task_id yok", Task{ID: 1, Prompt: "orkestre et", SessionID: "s1", Mode: "loop", TargetAgentID: "hera"}, &fakeRoomClient{}, unsupportedLoopTargetReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := newFakeBackend(t, tc.task)
			var executions atomic.Int32
			runner := newTestRunner(t, backend, executorFunc(func(context.Context, Task, ApprovalHooks) (ExecutionResult, error) {
				executions.Add(1)
				return ExecutionResult{}, nil
			}), time.Hour)
			runner.rooms = tc.rooms
			runner.pollInterval = time.Hour
			ctx, cancel := context.WithCancel(context.Background())
			done := runAsync(runner, ctx)
			backend.waitOutput(t, 1, tc.want)
			cancel()
			waitDone(t, done)
			if got := backend.snapshot(1); got.status != "pending" || executions.Load() != 0 {
				t.Fatalf("görev=%+v execution=%d", got, executions.Load())
			}
		})
	}
}

func TestLoadOrCreateRunnerIDPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "harness", "task-runner-id")
	first, err := LoadOrCreateRunnerID(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := LoadOrCreateRunnerID(path)
	if err != nil {
		t.Fatal(err)
	}
	if first == "" || first != second || !strings.HasPrefix(first, "server-") {
		t.Fatalf("runner id: first=%q second=%q", first, second)
	}
}

type executorFunc func(context.Context, Task, ApprovalHooks) (ExecutionResult, error)

func (f executorFunc) Execute(ctx context.Context, task Task, hooks ApprovalHooks) (ExecutionResult, error) {
	return f(ctx, task, hooks)
}

func newTestRunner(t *testing.T, backend *fakeBackend, executor Executor, heartbeat time.Duration) *Runner {
	t.Helper()
	runner, err := New(Config{
		SourceURL: "http://tasks.test", Token: "task-token", RunnerID: "runner-1", RunnerLabel: "sunucu",
		PollInterval: time.Hour, HeartbeatInterval: heartbeat, Executor: executor, HTTPClient: backend.client,
	})
	if err != nil {
		t.Fatal(err)
	}
	return runner
}

func runAsync(runner *Runner, ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() { defer close(done); runner.Run(ctx) }()
	return done
}

func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("runner durmadı")
	}
}

type fakeTask struct {
	Task
	status, owner, output, accountID, assignedAgentID, errorMessage, worktreePath string
	// branchName/startCommitSHA are Amadeus#27 6e-1.
	branchName, startCommitSHA string
}

type claimRecord struct{ RunnerID, Label, Runner, EnvironmentID string }

type fakeBackend struct {
	t        *testing.T
	client   *http.Client
	mu       sync.Mutex
	tasks    map[int64]*fakeTask
	projects map[int64]string // project id -> repo_path, for loop-mode getProject
	// projectGithubURLs/cloneCredentials/cloneCredentialErr are Amadeus#27
	// 6d-2: a project with a github_url may need POST /projects/:id/
	// clone-credential served before its worktree can be created.
	projectGithubURLs    map[int64]string
	cloneCredentials     map[int64]cloneCredentialView
	cloneCredentialErr   int
	cloneCredentialCalls []int64
	order                []int64
	claimCount           int
	heartbeatCount       int
	heartbeatSuccess     int
	heartbeatTimes       []time.Time
	statusPatches        []string
	lastClaim            claimRecord
	authorization        string
	// Failure injection (QA-1). heartbeatFailures counts down forced 5xx
	// answers; -1 keeps failing. heartbeatGate, when set, holds every
	// heartbeat until it is closed - a backend that accepts the request and
	// never answers. patchFailStatus forces that status on every PATCH.
	heartbeatFailures int
	heartbeatGate     chan struct{}
	patchGate         chan struct{}
	patchFailStatus   int
	// patchFailAfter lets this many PATCHes through before patchFailStatus
	// starts applying - so a test can fail only the final report while the
	// assignment patch (the runner's first ownership check) still succeeds.
	patchFailAfter  int
	patchAttempts   []taskPatch
	rejectedPatches int
}

func newFakeBackend(t *testing.T, tasks ...Task) *fakeBackend {
	t.Helper()
	b := &fakeBackend{
		t: t, tasks: make(map[int64]*fakeTask), projects: make(map[int64]string),
		projectGithubURLs: make(map[int64]string), cloneCredentials: make(map[int64]cloneCredentialView),
	}
	for _, task := range tasks {
		b.tasks[task.ID] = &fakeTask{Task: task, status: "pending"}
		b.order = append(b.order, task.ID)
	}
	// Served on its own goroutine and abandoned when the request's context
	// ends, the way a real transport behaves - otherwise a client-side
	// timeout could never cut a stalled backend call short, and the bound
	// this test suite checks would be untestable.
	b.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		answered := make(chan *http.Response, 1)
		go func() {
			recorder := httptest.NewRecorder()
			b.serveHTTP(recorder, req)
			answered <- recorder.Result()
		}()
		select {
		case resp := <-answered:
			return resp, nil
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	})}
	return b
}

func (b *fakeBackend) serveHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.authorization = r.Header.Get("Authorization")
	if r.URL.Path == "/tasks/claim" {
		b.handleClaim(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/projects/") {
		if strings.HasSuffix(r.URL.Path, "/clone-credential") {
			var id int64
			if _, err := fmt.Sscanf(r.URL.Path, "/projects/%d/clone-credential", &id); err != nil {
				http.NotFound(w, r)
				return
			}
			b.handleCloneCredential(w, r, id)
			return
		}
		var id int64
		if _, err := fmt.Sscanf(r.URL.Path, "/projects/%d", &id); err != nil {
			http.NotFound(w, r)
			return
		}
		b.handleGetProject(w, id)
		return
	}
	var id int64
	if _, err := fmt.Sscanf(r.URL.Path, "/tasks/%d", &id); err != nil {
		http.NotFound(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/heartbeat") {
		b.handleHeartbeat(w, r, id)
		return
	}
	if r.Method == http.MethodGet {
		b.handleGetTask(w, id)
		return
	}
	b.handlePatch(w, r, id)
}

func (b *fakeBackend) handleGetTask(w http.ResponseWriter, id int64) {
	task := b.tasks[id]
	if task == nil {
		http.Error(w, "task not found", http.StatusNotFound)
		return
	}
	writeFakeJSON(w, map[string]any{"id": id, "worktree_path": task.worktreePath, "status": task.status})
}

func (b *fakeBackend) handleGetProject(w http.ResponseWriter, id int64) {
	repoPath, ok := b.projects[id]
	if !ok {
		http.Error(w, "project not found", http.StatusNotFound)
		return
	}
	writeFakeJSON(w, map[string]any{"id": id, "repo_path": repoPath, "github_url": b.projectGithubURLs[id]})
}

func (b *fakeBackend) handleCloneCredential(w http.ResponseWriter, r *http.Request, id int64) {
	b.cloneCredentialCalls = append(b.cloneCredentialCalls, id)
	if b.cloneCredentialErr != 0 {
		http.Error(w, "clone credential rejected", b.cloneCredentialErr)
		return
	}
	cred, ok := b.cloneCredentials[id]
	if !ok {
		http.Error(w, "no clone credential configured for this test", http.StatusNotFound)
		return
	}
	var body struct {
		EnvironmentID string `json:"environment_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	writeFakeJSON(w, cred)
}

func (b *fakeBackend) handleClaim(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RunnerID      string `json:"runner_id"`
		Label         string `json:"runner_label"`
		Runner        string `json:"runner"`
		EnvironmentID string `json:"environment_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	b.claimCount++
	b.lastClaim = claimRecord(body)
	for _, id := range b.order {
		task := b.tasks[id]
		if task.status != "pending" {
			continue
		}
		task.status, task.owner = "running", body.RunnerID
		writeFakeJSON(w, task.Task)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (b *fakeBackend) handleHeartbeat(w http.ResponseWriter, r *http.Request, id int64) {
	b.heartbeatCount++
	b.heartbeatTimes = append(b.heartbeatTimes, time.Now())
	if gate := b.heartbeatGate; gate != nil {
		// Hold the request without holding the backend lock, so the rest of
		// the fake keeps serving while this call hangs.
		b.mu.Unlock()
		<-gate
		b.mu.Lock()
	}
	if b.heartbeatFailures != 0 {
		if b.heartbeatFailures > 0 {
			b.heartbeatFailures--
		}
		http.Error(w, "backend unreachable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		RunnerID string `json:"runner_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	// Mirrors tasks.service.ts: a renewal is accepted only for a running task
	// still held by the same runner.
	if task := b.tasks[id]; task == nil || task.status != "running" || task.owner != body.RunnerID {
		http.Error(w, "not running or not owned", http.StatusConflict)
		return
	}
	b.heartbeatSuccess++
	writeFakeJSON(w, map[string]any{"id": id})
}

func (b *fakeBackend) handlePatch(w http.ResponseWriter, r *http.Request, id int64) {
	var patch taskPatch
	_ = json.NewDecoder(r.Body).Decode(&patch)
	b.patchAttempts = append(b.patchAttempts, patch)
	if gate := b.patchGate; gate != nil {
		b.mu.Unlock()
		<-gate
		b.mu.Lock()
	}
	if b.patchFailStatus != 0 && len(b.patchAttempts) > b.patchFailAfter {
		http.Error(w, "patch rejected", b.patchFailStatus)
		return
	}
	task := b.tasks[id]
	if task == nil || task.owner != patch.RunnerID {
		b.rejectedPatches++
		http.Error(w, "wrong owner", http.StatusConflict)
		return
	}
	if patch.Status != "" {
		task.status = patch.Status
		b.statusPatches = append(b.statusPatches, patch.Status)
	}
	if patch.Output != nil {
		task.output = *patch.Output
	}
	if patch.AccountID != "" {
		task.accountID = patch.AccountID
	}
	if patch.AssignedAgentID != "" {
		task.assignedAgentID = patch.AssignedAgentID
	}
	if patch.ErrorMessage != "" {
		task.errorMessage = patch.ErrorMessage
	}
	if patch.WorktreePath != "" {
		task.worktreePath = patch.WorktreePath
	}
	if patch.BranchName != "" {
		task.branchName = patch.BranchName
	}
	if patch.StartCommitSHA != "" {
		task.startCommitSHA = patch.StartCommitSHA
	}
	writeFakeJSON(w, map[string]any{"id": id})
}

// takeOver is the backend handing a running task to another runner after its
// lease expired - what tasks.service.ts's claim does to a stale row.
func (b *fakeBackend) takeOver(id int64, runnerID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tasks[id].owner = runnerID
}

// setProject registers a project's repo_path for GET /projects/:id, used by
// loop-mode tasks whose ProjectID (not ContinueOfTaskID) selects a fresh
// worktree.
func (b *fakeBackend) setProject(id int64, repoPath string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.projects[id] = repoPath
}

// setProjectGithubURL is Amadeus#27 6d-2: a project whose repoDir might not
// exist locally yet, so loopCreateRequest may attempt projectenv.Ensure.
func (b *fakeBackend) setProjectGithubURL(id int64, githubURL string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.projectGithubURLs[id] = githubURL
}

func (b *fakeBackend) setCloneCredential(id int64, cred cloneCredentialView) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cloneCredentials[id] = cred
}

func (b *fakeBackend) setCloneCredentialErr(status int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cloneCredentialErr = status
}

func (b *fakeBackend) cloneCredentialCallCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.cloneCredentialCalls)
}

// setWorktreePath seeds a task's live worktree_path directly, standing in
// for a prior run of the poller having already recorded it - used to set up
// a continue_of_task_id lookup without running the whole prior task.
func (b *fakeBackend) setWorktreePath(id int64, path string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tasks[id].worktreePath = path
}

// failHeartbeats forces the next count renewals to fail; -1 never recovers.
func (b *fakeBackend) failHeartbeats(count int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.heartbeatFailures = count
}

// hangHeartbeats accepts renewals and never answers them until the returned
// channel is closed.
func (b *fakeBackend) hangHeartbeats() chan struct{} {
	gate := make(chan struct{})
	b.mu.Lock()
	defer b.mu.Unlock()
	b.heartbeatGate = gate
	return gate
}

// hangEverything makes both renewals and status writes accept the request and
// never answer - the shape that used to push the ownership verdict past the
// backend's own reclaim moment.
func (b *fakeBackend) hangEverything() chan struct{} {
	gate := make(chan struct{})
	b.mu.Lock()
	defer b.mu.Unlock()
	b.heartbeatGate = gate
	b.patchGate = gate
	return gate
}

// expireLease puts a claimed task back in the claimable set, the way a
// backend that re-dispatches an expired running task would.
func (b *fakeBackend) expireLease(id int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tasks[id].status = "pending"
}

// recordNewOwnerResult is the runner that took the task over writing its
// result, so a test can prove the old owner never overwrites it.
func (b *fakeBackend) recordNewOwnerResult(id int64, status, output string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	task := b.tasks[id]
	task.status, task.output = status, output
}

func (b *fakeBackend) patchStatusAttempts(status string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return countPatches(b.patchAttempts, status)
}

func (b *fakeBackend) failPatches(status, after int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.patchFailStatus = status
	b.patchFailAfter = after
}

func (b *fakeBackend) heartbeatAttempts() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.heartbeatCount
}

func (b *fakeBackend) rejected() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.rejectedPatches
}

func (b *fakeBackend) donePatchAttempts() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return countPatches(b.patchAttempts, "done")
}

// stats is a locked snapshot of the counters. Reading the fields directly
// races the transport goroutine, which outlives an abandoned call.
type backendStats struct {
	claims, heartbeats, heartbeatSuccess int
	statusPatches                        []string
	lastClaim                            claimRecord
	authorization                        string
}

func (b *fakeBackend) stats() backendStats {
	b.mu.Lock()
	defer b.mu.Unlock()
	return backendStats{
		claims: b.claimCount, heartbeats: b.heartbeatCount, heartbeatSuccess: b.heartbeatSuccess,
		statusPatches: append([]string(nil), b.statusPatches...),
		lastClaim:     b.lastClaim, authorization: b.authorization,
	}
}

func (b *fakeBackend) snapshot(id int64) fakeTask {
	b.mu.Lock()
	defer b.mu.Unlock()
	return *b.tasks[id]
}

func (b *fakeBackend) waitStatus(t *testing.T, id int64, status string) {
	t.Helper()
	b.waitFor(t, func() bool { return b.tasks[id].status == status })
}

func (b *fakeBackend) waitOutput(t *testing.T, id int64, output string) {
	t.Helper()
	b.waitFor(t, func() bool { return b.tasks[id].output == output })
}

func (b *fakeBackend) waitHeartbeatCount(t *testing.T, count int) {
	t.Helper()
	b.waitFor(t, func() bool { return b.heartbeatCount >= count })
}

// waitForDeadline is generous on purpose: some of these tests drive a real
// subprocess, and the whole suite runs its packages in parallel.
const waitForDeadline = 5 * time.Second

func (b *fakeBackend) waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitForDeadline)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		ok := condition()
		b.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("backend durumu zamanında değişmedi")
}

func (b *fakeBackend) claimAs(t *testing.T, runnerID string) *Task {
	t.Helper()
	body := fmt.Sprintf(`{"runner_id":%q,"runner_label":"rakip","runner":"server"}`, runnerID)
	req, err := http.NewRequest(http.MethodPost, "http://tasks.test/tasks/claim", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return nil
	}
	var task Task
	if err := json.NewDecoder(resp.Body).Decode(&task); err != nil {
		t.Fatal(err)
	}
	return &task
}

func (b *fakeBackend) sawStatus(status string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, got := range b.statusPatches {
		if got == status {
			return true
		}
	}
	return false
}

func writeFakeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestSingleTaskWallBudgetCancelsApprovalAndReportsError(t *testing.T) {
	backend := newFakeBackend(t, Task{ID: 1, Prompt: "work", RequestedAgentID: "agent", SessionID: "budget", Mode: "single"})
	executor := executorFunc(func(ctx context.Context, _ Task, hooks ApprovalHooks) (ExecutionResult, error) {
		hooks.Waiting(approval.Request{ID: "approval", SessionID: "budget"})
		<-ctx.Done()
		return ExecutionResult{Output: "partial"}, ctx.Err()
	})
	runner := newTestRunner(t, backend, executor, 5*time.Millisecond)
	runner.taskMaxWallTime = 40 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := runAsync(runner, ctx)
	backend.waitStatus(t, 1, "error")
	cancel()
	waitDone(t, done)
	got := backend.snapshot(1)
	if !strings.Contains(got.errorMessage, "görev süre sınırı aşıldı") || got.output != "partial" {
		t.Fatalf("budget outcome: status=%s error=%q output=%q", got.status, got.errorMessage, got.output)
	}
}

func TestRunnerClaimKindAndEnvironment(t *testing.T) {
	backend := newFakeBackend(t)
	executor := executorFunc(func(context.Context, Task, ApprovalHooks) (ExecutionResult, error) { return ExecutionResult{}, nil })
	runner, err := New(Config{SourceURL: "http://tasks.test", HTTPClient: backend.client, RunnerID: "desktop-fixture", RunnerLabel: "PC", RunnerKind: RunnerDesktop, EnvironmentID: "pc-fixture", Executor: executor})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.backend.claim(context.Background()); err != nil {
		t.Fatal(err)
	}
	claim := backend.stats().lastClaim
	if claim.Runner != RunnerDesktop || claim.EnvironmentID != "pc-fixture" {
		t.Fatalf("claim = %+v", claim)
	}
	_, err = New(Config{SourceURL: "http://tasks.test", HTTPClient: backend.client, RunnerID: "fixture", RunnerLabel: "PC", RunnerKind: "invalid", Executor: executor})
	if err == nil {
		t.Fatal("invalid runner kind accepted")
	}
}
