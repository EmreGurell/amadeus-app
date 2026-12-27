package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/sessionworker"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
	"amadeus/internal/worktree"
)

// workerFixture is a sub-agent room whose worker "coder" owes a result and has
// a worktree of its own (a plain directory here: these tests are about where a
// turn is opened, not about git). The parent's directory is f.workDir.
type workerFixture struct {
	*harnessFixture
	roomID  string
	session string
	wt      string
	fake    *fakeOllama
}

func newWorkerFixture(t *testing.T, coderTurns ...string) *workerFixture {
	t.Helper()
	return newWorkerFixtureWith(t, &fakeOllama{turns: coderTurns})
}

// newWorkerFixtureWith is newWorkerFixture over a fake provider the test set up.
func newWorkerFixtureWith(t *testing.T, fake *fakeOllama) *workerFixture {
	t.Helper()
	f := newRoomHarnessFixture(t, "http://unused.test", fake.start(t))
	tool := inviteForTest(t, f, "s-owner", "pilot")
	res := tool.Execute(context.Background(), json.RawMessage(mustJSONText(t, map[string]any{"agent_id": "coder", "task": "x", "result_schema": json.RawMessage(e2eSchema)})))
	if res.IsError {
		t.Fatal(res.Output)
	}
	roomID := mustRoomIDFor(t, f, "s-owner")
	finishNextCommand(t, f)
	repo, wt, branch, base := linkedWorktreeForTest(t, "coder")
	if _, _, err := f.deps.Engine.Room.PutWorkspace(context.Background(), workspaceRecord(t, roomID, "coder", repo, wt, branch, base)); err != nil {
		t.Fatal(err)
	}
	return &workerFixture{harnessFixture: f, roomID: roomID, session: room.SessionIDFor(roomID, "coder"), wt: wt, fake: fake}
}

// workspaceRecord is what the gateway would write down for a worktree.
func workspaceRecord(t *testing.T, roomID, agent, repo, dir, branch, base string) room.Workspace {
	t.Helper()
	root, common, err := worktree.Identity(dir, repo)
	if err != nil {
		t.Fatal(err)
	}
	return room.Workspace{RoomID: roomID, AgentID: agent, Path: dir, RepoDir: repo, Branch: branch, BaseSHA: base, WorktreeRoot: root, CommonDir: common}
}

// linkedWorktreeForTest makes a repository of its own and a linked worktree of
// it under a real path: what a worker's record points at.
func linkedWorktreeForTest(t *testing.T, agent string) (repo, dir, branch, base string) {
	t.Helper()
	repo = t.TempDir()
	if resolved, err := filepath.EvalSymlinks(repo); err == nil {
		repo = resolved
	}
	gitInTemp(t, repo, "init", "-q", "-b", "main")
	gitInTemp(t, repo, "config", "user.email", "test@example.com")
	gitInTemp(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitInTemp(t, repo, "add", "-A")
	gitInTemp(t, repo, "commit", "-q", "-m", "initial")
	base = gitInTemp(t, repo, "rev-parse", "HEAD")
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	dir = filepath.Join(root, "workers", agent)
	branch = "amadeus/" + agent
	if err := worktree.CreateIsolated(repo, dir, branch, base, filepath.Dir(dir)); err != nil {
		t.Fatal(err)
	}
	return repo, dir, branch, base
}

// queuedWorkDirs is the working directory of every command queued for the session.
func (w *workerFixture) queuedWorkDirs(t *testing.T) []string {
	t.Helper()
	items, err := w.deps.Events.QueuedTurnCommands(context.Background(), w.session)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, item := range items {
		var body struct {
			WorkDir string `json:"workdir"`
		}
		if err := json.Unmarshal(item.Command.Payload, &body); err != nil {
			t.Fatal(err)
		}
		out = append(out, body.WorkDir)
	}
	return out
}

func (w *workerFixture) wantQueuedIn(t *testing.T, what string, n int) {
	t.Helper()
	dirs := w.queuedWorkDirs(t)
	if len(dirs) != n {
		t.Fatalf("%s: %d commands queued (%v), want %d", what, len(dirs), dirs, n)
	}
	for _, dir := range dirs {
		if dir != w.wt {
			t.Fatalf("%s: the turn was queued in %s, want the worktree %s (the parent is %s)", what, dir, w.wt, w.workDir)
		}
	}
}

func TestWorkerDispatchMentionRunsInTheWorktree(t *testing.T) {
	w := newWorkerFixture(t)
	if _, err := tools.PostToRoomAndDispatchWithAgents(context.Background(), w.deps.Engine.Room, w.deps.Engine.RoomDispatcher, nil,
		w.deps.Engine.Agents, w.roomID, "pilot", w.workDir, "@coder bir de şunu yap"); err != nil {
		t.Fatal(err)
	}
	w.wantQueuedIn(t, "mention", 1)
}

func TestWorkerDispatchUserMessageRunsInTheWorktree(t *testing.T) {
	w := newWorkerFixture(t)
	res := w.do(t, http.MethodPost, "/v1/rooms/"+w.roomID+"/messages", `{"message":"@coder durum nedir"}`)
	if res.Code != http.StatusOK && res.Code != http.StatusCreated && res.Code != http.StatusAccepted {
		t.Fatalf("post = %d: %s", res.Code, res.Body.String())
	}
	w.wantQueuedIn(t, "user message", 1)
}

func TestWorkerDispatchResumeAgentRunsInTheWorktree(t *testing.T) {
	w := newWorkerFixture(t)
	ctx := context.Background()
	if _, err := w.deps.Engine.Room.CloseResult(ctx, w.roomID, "coder", room.ResultInterrupted, "stopped", ""); err != nil {
		t.Fatal(err)
	}
	resume := tools.NewResumeAgent(w.deps.Engine.Room, w.deps.Events, w.deps.Engine.RoomDispatcher, w.deps.Engine.Agents, "pilot", "s-owner", w.workDir)
	res := resume.Execute(ctx, json.RawMessage(mustJSONText(t, map[string]any{"room_id": w.roomID, "agent_id": "coder"})))
	if res.IsError {
		t.Fatal(res.Output)
	}
	w.wantQueuedIn(t, "ResumeAgent", 1)
}

func TestWorkerDispatchResultReminderRunsInTheWorktree(t *testing.T) {
	w := newWorkerFixture(t)
	w.deps.settleOwedResult(context.Background(), w.session, "")
	prompts := queuedPrompts(t, w.harnessFixture, w.session)
	if len(prompts) != 1 || !strings.Contains(prompts[0], tools.ReturnResultReminder) {
		t.Fatalf("queued = %q, want the reminder", prompts)
	}
	w.wantQueuedIn(t, "result reminder", 1)
}

// The dispatcher bound to the room store resolves on its own account too: a
// caller that passes the room's directory (the task runner's and the group's
// path) cannot send a worker back to it.
func TestBoundRoomDispatcherResolvesTheWorktreeItself(t *testing.T) {
	w := newWorkerFixture(t)
	d := NewRoomDispatcherWithRooms(w.deps.Events, w.deps.Engine.Room)
	if err := d.Dispatch(context.Background(), "coder", w.session, w.workDir, "p", nil); err != nil {
		t.Fatal(err)
	}
	if once, ok := d.(interface {
		DispatchOnce(context.Context, string, string, string, string, string, []string) (bool, error)
	}); ok {
		if _, err := once.DispatchOnce(context.Background(), "k1", "coder", w.session, w.workDir, "q", nil); err != nil {
			t.Fatal(err)
		}
	}
	w.wantQueuedIn(t, "bound dispatcher", 2)
	// A session that is not a worker keeps the directory it was given.
	if err := d.Dispatch(context.Background(), "pilot", "s-owner", w.workDir, "p", nil); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerDispatchIntoADeletedWorktreeFailsInsteadOfFallingBack(t *testing.T) {
	w := newWorkerFixture(t)
	if err := os.RemoveAll(w.wt); err != nil {
		t.Fatal(err)
	}
	d := NewRoomDispatcherWithRooms(w.deps.Events, w.deps.Engine.Room)
	if err := d.Dispatch(context.Background(), "coder", w.session, w.workDir, "p", nil); err == nil || !strings.Contains(err.Error(), w.wt) {
		t.Fatalf("Dispatch = %v, want an error naming the missing worktree", err)
	}
	if _, err := tools.PostToRoomAndDispatchWithAgents(context.Background(), w.deps.Engine.Room, w.deps.Engine.RoomDispatcher, nil,
		w.deps.Engine.Agents, w.roomID, "pilot", w.workDir, "@coder hi"); err != nil {
		t.Fatal(err)
	}
	if n := len(w.queuedWorkDirs(t)); n != 0 {
		t.Fatalf("%d turns were queued after the worktree was deleted", n)
	}
}

func TestWorkerSteerAndTurnPostedOverHTTPRunInTheWorktree(t *testing.T) {
	w := newWorkerFixture(t)
	ctx := context.Background()
	// An active turn to steer.
	if _, err := w.deps.Events.Dispatch(ctx, sessionlog.Command{
		ID: "cmd-run", SessionID: w.session, Type: "turn.start", ActorKind: sessionlog.ActorClient,
	}, []sessionlog.Event{
		{SessionID: w.session, Type: sessionlog.SessionCreated},
		{SessionID: w.session, TurnID: "turn-run", Type: sessionlog.TurnStarted},
		{SessionID: w.session, TurnID: "turn-run", Type: sessionlog.UserMessage},
	}); err != nil {
		t.Fatal(err)
	}
	body := func(command, turn string) string {
		b, _ := json.Marshal(harnessStreamRequest{
			AgentID: "coder", SessionID: w.session, CommandID: command, TurnID: turn,
			Prompt: "bir de şunu", WorkDir: w.workDir,
		})
		return string(b)
	}
	if res := w.do(t, http.MethodPost, "/v1/harness/turns/turn-run/steer", body("cmd-steer", "turn-steer")); res.Code != http.StatusAccepted {
		t.Fatalf("steer = %d: %s", res.Code, res.Body.String())
	}
	if res := w.do(t, http.MethodPost, "/v1/harness/turns", body("cmd-next", "turn-next")); res.Code != http.StatusAccepted {
		t.Fatalf("turn = %d: %s", res.Code, res.Body.String())
	}
	w.wantQueuedIn(t, "steer and turn", 2)
}

// A command queued before the worktree existed (or with a stale directory) runs
// in the worktree when it is claimed, and a deleted worktree fails the turn
// instead of running it in the parent's directory.
func TestWorkerQueuedTurnIsResolvedAgainWhenItRuns(t *testing.T) {
	w := newWorkerFixture(t, toolTurn("Glob", `{"pattern":"*.txt"}`), finalTurn("tamam"))
	ctx := context.Background()
	marker := filepath.Join(w.wt, "only-in-worktree.txt")
	if err := os.WriteFile(marker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	stale := harnessStreamRequest{
		AgentID: "coder", AccountID: "ollama-coder", SessionID: w.session, CommandID: "cmd-stale", TurnID: "turn-stale",
		Prompt: "work", WorkDir: w.workDir,
	}
	if err := w.deps.executeQueuedTurn(ctx, contractCommand(stale), finalAttempt()); err != nil {
		t.Fatal(err)
	}
	if w.fake.count() != 2 {
		t.Fatalf("model requests = %d, want 2", w.fake.count())
	}
	// The Glob the turn ran listed the worktree's file: that is where it ran.
	var seen bool
	for _, m := range w.fake.request(1).Messages {
		if strings.Contains(m.Content, "only-in-worktree.txt") {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("the turn did not run in the worktree: %+v", w.fake.request(1).Messages)
	}

	if err := os.RemoveAll(w.wt); err != nil {
		t.Fatal(err)
	}
	gone := stale
	gone.CommandID, gone.TurnID = "cmd-gone", "turn-gone"
	err := w.deps.executeQueuedTurn(ctx, contractCommand(gone), finalAttempt())
	if err == nil || !strings.Contains(err.Error(), w.wt) {
		t.Fatalf("executeQueuedTurn = %v, want an error naming the deleted worktree", err)
	}
	if w.fake.count() != 2 {
		t.Fatal("the turn ran against the parent's directory")
	}
}

// The continuation after an approval runs in the worktree: the approved Write
// lands there and not in the directory the parked session had stored.
func TestWorkerApprovalContinuationRunsInTheWorktree(t *testing.T) {
	w := newWorkerFixture(t, finalTurn("devam ettim"))
	ctx := context.Background()
	write := tools.Call{ID: "c1", Name: "Write", Input: json.RawMessage(`{"path":"out.txt","content":"x"}`)}
	messages, err := harness.MarshalMessages([]harness.Message{
		{Role: harness.RoleUser, Content: "yaz"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: write.ID, Name: write.Name, Input: write.Input}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := approval.Classify(write)
	req.ID, req.SessionID = "ap-worker", w.session
	if _, err := w.deps.Events.Dispatch(ctx, sessionlog.Command{
		ID: "cmd-worker", SessionID: w.session, Type: "turn.start", ActorKind: sessionlog.ActorClient,
	}, []sessionlog.Event{
		{SessionID: w.session, Type: sessionlog.SessionCreated},
		{SessionID: w.session, TurnID: "turn-worker", Type: sessionlog.TurnStarted},
		{SessionID: w.session, TurnID: "turn-worker", Type: sessionlog.UserMessage},
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.pending.Save(pending.Session{
		SessionID: w.session, ApprovalID: "ap-worker", AgentID: "coder", AccountID: "ollama-coder",
		Brand: "ollama", Model: "qwen3:8b", WorkDir: w.workDir,
		Messages: messages, PendingCall: write, Request: req,
	}); err != nil {
		t.Fatal(err)
	}
	if res := w.do(t, http.MethodPost, "/v1/harness/approvals/ap-worker", `{"decision":"once"}`); res.Code != http.StatusAccepted {
		t.Fatalf("decision = %d: %s", res.Code, res.Body.String())
	}
	out := filepath.Join(w.wt, "out.txt")
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(out); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the approved Write never landed in the worktree %s", w.wt)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(w.workDir, "out.txt")); err == nil {
		t.Fatal("the approved Write landed in the parent's directory")
	}
}

// --- a bridge (CLI) worker ---

// cwdExecutor is the fake CLI of the harness tests, noting the directory each
// run was started in.
type cwdExecutor struct {
	*fakeHarnessMCPExecutor
	mu   sync.Mutex
	cwds []string
}

func (e *cwdExecutor) RunStream(ctx context.Context, acc accounts.Account, prompt string, args []string, workDir, cliSessionID string, agent *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	e.mu.Lock()
	e.cwds = append(e.cwds, workDir)
	e.mu.Unlock()
	return e.fakeHarnessMCPExecutor.RunStream(ctx, acc, prompt, args, workDir, cliSessionID, agent, onEvent)
}

// A Claude CLI worker is started in its worktree and its MCP tools are rooted
// there, even when the turn was posted with the parent's directory.
func TestBridgeWorkerRunsInTheWorktree(t *testing.T) {
	f, base, agentID, accountID := newCLIAcceptanceFixture(t, "claude", agents.EngineBridge)
	executor := &cwdExecutor{fakeHarnessMCPExecutor: base}
	f.deps.Router = router.New(f.deps.Engine.Accounts, executor, f.deps.Router.Receipts(),
		router.WithAgents(f.deps.Engine.Agents), codexHomesFor(t, accountID))
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	f.deps.Engine.Room = store

	ctx := context.Background()
	if _, err := store.CreateRoom(ctx, "rm-bridge", "boss", "chat-boss", f.workDir, 10, 1); err != nil {
		t.Fatal(err)
	}
	session := room.SessionIDFor("rm-bridge", agentID)
	if _, err := store.Invite(ctx, "rm-bridge", agentID, session, "task"); err != nil {
		t.Fatal(err)
	}
	wrepo, wt, wbranch, wbase := linkedWorktreeForTest(t, "bridge")
	if _, _, err := store.PutWorkspace(ctx, workspaceRecord(t, "rm-bridge", agentID, wrepo, wt, wbranch, wbase)); err != nil {
		t.Fatal(err)
	}

	body, _ := json.Marshal(harnessStreamRequest{
		AgentID: agentID, AccountID: accountID, SessionID: session, CommandID: "cmd-bridge", TurnID: "turn-bridge",
		Prompt: "write the acceptance file", WorkDir: f.workDir,
	})
	if res := f.do(t, http.MethodPost, "/v1/harness/turns", string(body)); res.Code != http.StatusAccepted {
		t.Fatalf("queue = %d: %s", res.Code, res.Body.String())
	}
	workerCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- f.deps.RunWorker(workerCtx, "bridge-worker") }()
	parked := waitForBrokerPending(t, f)
	if res := f.do(t, http.MethodPost, "/v1/harness/approvals/"+parked.ID, `{"decision":"once"}`); res.Code != http.StatusOK {
		cancel()
		t.Fatalf("approval = %d: %s", res.Code, res.Body.String())
	}
	waitForHarnessStatus(t, f, session, "completed")
	stopCLIAcceptanceWorker(t, cancel, done)

	executor.mu.Lock()
	cwds := append([]string(nil), executor.cwds...)
	executor.mu.Unlock()
	if len(cwds) != 1 || cwds[0] != wt {
		t.Fatalf("the CLI was started in %v, want [%s]", cwds, wt)
	}
	if got, err := os.ReadFile(filepath.Join(wt, "cli-approved.txt")); err != nil || string(got) != "approved" {
		t.Fatalf("the MCP Write did not land in the worktree: %q %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(f.workDir, "cli-approved.txt")); err == nil {
		t.Fatal("the MCP Write landed in the parent's directory")
	}
}

func finalAttempt() sessionworker.Attempt { return sessionworker.Attempt{Number: 2, Max: 2} }

// --- the end of a worker records its worktree ---

func gitInTemp(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// realWorkerWorktree gives the worker of f a real git worktree of a repository
// the test made itself, replacing the plain directory newWorkerFixture used.
func (w *workerFixture) realWorktree(t *testing.T, agent string) room.Workspace {
	t.Helper()
	repo, dir, branch, base := linkedWorktreeForTest(t, agent)
	ws := workspaceRecord(t, w.roomID, agent, repo, dir, branch, base)
	stored, _, err := w.deps.Engine.Room.PutWorkspace(context.Background(), ws)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func commitsAhead(t *testing.T, ws room.Workspace) string {
	t.Helper()
	return gitInTemp(t, ws.RepoDir, "rev-list", "--count", ws.BaseSHA+".."+ws.Branch)
}

// A result ending is not a stop: ReturnResult runs inside the worker's turn, so
// no end of a result commits the worktree by itself (the worker's stops do, see
// TestWaitAgentDuringTheWorkersTurnCommitsAfterTheTurnEnds).
func TestNoEndOfAResultCommitsTheWorktreeByItself(t *testing.T) {
	ctx := context.Background()
	w := newWorkerFixtureWithAgent(t, "coder")
	for _, end := range []string{room.ResultOK, room.ResultFailed, room.ResultInterrupted, room.ResultClosed} {
		t.Run(end, func(t *testing.T) {
			agent := "coder-" + end
			ws := w.realWorktree(t, agent)
			if err := os.WriteFile(filepath.Join(ws.Path, "work.txt"), []byte(end), 0o644); err != nil {
				t.Fatal(err)
			}
			if end == room.ResultOK {
				if _, err := w.deps.Engine.Room.CompleteResult(ctx, w.roomID, agent, json.RawMessage(`{"summary":"ok"}`)); err != nil {
					t.Fatal(err)
				}
			} else if _, err := w.deps.Engine.Room.CloseResult(ctx, w.roomID, agent, end, "why", ""); err != nil {
				t.Fatal(err)
			}
			if n := commitsAhead(t, ws); n != "0" {
				t.Fatalf("%s: %s commits on the worker's branch right after the result, want 0", end, n)
			}
			if got, _, _ := w.deps.Engine.Room.WorkspaceFor(ctx, w.roomID, agent); got.State == room.WorkspaceFinished {
				t.Fatalf("%s: the record was finished by the result alone: %+v", end, got)
			}
			// The worker's stop records it.
			w.deps.finalizeWorkerSession(room.SessionIDFor(w.roomID, agent))
			if n := commitsAhead(t, ws); n != "1" {
				t.Fatalf("%s: %s commits after the stop, want 1", end, n)
			}
		})
	}
}

// newWorkerFixtureWithAgent is a room whose owner invited several workers that
// each owe a result; the hook is bound to its room store.
func newWorkerFixtureWithAgent(t *testing.T, prefix string) *workerFixture {
	t.Helper()
	w := newWorkerFixture(t)
	for _, end := range []string{room.ResultOK, room.ResultFailed, room.ResultInterrupted, room.ResultClosed} {
		agent := prefix + "-" + end
		if _, err := w.deps.Engine.Room.Invite(context.Background(), w.roomID, agent, room.SessionIDFor(w.roomID, agent), "t"); err != nil {
			t.Fatal(err)
		}
		if err := w.deps.Engine.Room.DeclareResult(context.Background(), w.roomID, agent, e2eSchema, "h-"+agent); err != nil {
			t.Fatal(err)
		}
	}
	NewRoomDispatcherWithRooms(w.deps.Events, w.deps.Engine.Room)
	return w
}

// A worker without a result_schema has no result row: the end of its turn is
// what records the worktree.
func TestTurnEndCommitsAnIsolatedWorkersWorktree(t *testing.T) {
	w := newWorkerFixtureWithAgent(t, "plain")
	ws := w.realWorktree(t, "plain-ok")
	if err := os.WriteFile(filepath.Join(ws.Path, "work.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.deps.finalizeWorkerSession(room.SessionIDFor(w.roomID, "plain-ok"))
	if n := commitsAhead(t, ws); n != "1" {
		t.Fatalf("commits = %s, want 1", n)
	}
	// Nothing changed since: no second commit.
	w.deps.finalizeWorkerSession(room.SessionIDFor(w.roomID, "plain-ok"))
	if n := commitsAhead(t, ws); n != "1" {
		t.Fatalf("commits = %s after a second end, want still 1", n)
	}
	// A session that is not a worker is left alone.
	w.deps.finalizeWorkerSession("s-owner")
}
