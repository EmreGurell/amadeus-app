package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
)

// waitCommits polls until the worker's branch holds want commits ahead of its base.
func waitCommits(t *testing.T, ws room.Workspace, want string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if n := commitsAhead(t, ws); n == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("commits on %s = %s, want %s", ws.Branch, commitsAhead(t, ws), want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func streamBody(w *workerFixture, turn string) string {
	b, _ := json.Marshal(map[string]string{
		"prompt": "yap", "session_id": w.session, "turn_id": turn, "agent_id": "coder", "account_id": "ollama-coder", "workdir": w.workDir,
	})
	return string(b)
}

// --- 3. a turn posted straight to /v1/harness/stream ends with a commit ---

func TestDirectStreamTurnEndCommitsAnIsolatedWorker(t *testing.T) {
	w := newWorkerFixture(t, finalTurn("bitti"))
	ws, _, _ := w.deps.Engine.Room.WorkspaceFor(context.Background(), w.roomID, "coder")
	if err := os.WriteFile(filepath.Join(ws.Path, "streamed.txt"), []byte("s"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := w.do(t, http.MethodPost, "/v1/harness/stream", streamBody(w, "turn-direct"))
	if res.Code != http.StatusOK {
		t.Fatalf("stream = %d: %s", res.Code, res.Body.String())
	}
	if n := commitsAhead(t, ws); n != "1" {
		t.Fatalf("commits after the streamed turn = %s, want 1", n)
	}
	got, _, _ := w.deps.Engine.Room.WorkspaceFor(context.Background(), w.roomID, "coder")
	if got.State != room.WorkspaceFinished || got.HeadSHA == ws.BaseSHA {
		t.Fatalf("record = %+v", got)
	}
	if files := gitInTemp(t, ws.RepoDir, "show", "--name-only", "--format=", ws.Branch); !strings.Contains(files, "streamed.txt") {
		t.Fatalf("the commit holds %q", files)
	}
}

// An interrupted direct stream records the partial work as well.
func TestDirectStreamInterruptedTurnCommitsItsPartialWork(t *testing.T) {
	fake := &fakeOllama{turns: []string{finalTurn("never")}, started: make(chan struct{}), release: make(chan struct{}), blockFirst: true}
	w := newWorkerFixtureWith(t, fake)
	t.Cleanup(fake.unblock)
	ws, _, _ := w.deps.Engine.Room.WorkspaceFor(context.Background(), w.roomID, "coder")
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- w.do(t, http.MethodPost, "/v1/harness/stream", streamBody(w, "turn-direct-stop")) }()
	select {
	case <-fake.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the streamed turn never reached the provider")
	}
	if err := os.WriteFile(filepath.Join(ws.Path, "half.txt"), []byte("h"), 0o644); err != nil {
		t.Fatal(err)
	}
	if n := commitsAhead(t, ws); n != "0" {
		t.Fatalf("committed under a running stream: %s", n)
	}
	if stop := w.do(t, http.MethodPost, "/v1/harness/turns/turn-direct-stop/interrupt", ""); stop.Code != http.StatusAccepted {
		t.Fatalf("interrupt = %d: %s", stop.Code, stop.Body.String())
	}
	fake.unblock()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("the interrupted stream never ended")
	}
	if n := commitsAhead(t, ws); n != "1" {
		t.Fatalf("commits after the interrupt = %s, want 1", n)
	}
}

// --- 3. the continuation after an approval ends with a commit ---

func TestApprovalContinuationTurnEndCommitsTheWorker(t *testing.T) {
	w := newWorkerFixture(t, finalTurn("devam ettim"))
	ctx := context.Background()
	ws, _, _ := w.deps.Engine.Room.WorkspaceFor(ctx, w.roomID, "coder")
	write := tools.Call{ID: "c1", Name: "Write", Input: json.RawMessage(`{"path":"out.txt","content":"x"}`)}
	messages, err := harness.MarshalMessages([]harness.Message{
		{Role: harness.RoleUser, Content: "yaz"},
		{Role: harness.RoleAssistant, ToolCalls: []harness.ToolCall{{ID: write.ID, Name: write.Name, Input: write.Input}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := approval.Classify(write)
	req.ID, req.SessionID = "ap-commit", w.session
	if _, err := w.deps.Events.Dispatch(ctx, sessionlog.Command{
		ID: "cmd-commit", SessionID: w.session, Type: "turn.start", ActorKind: sessionlog.ActorClient,
	}, []sessionlog.Event{
		{SessionID: w.session, Type: sessionlog.SessionCreated},
		{SessionID: w.session, TurnID: "turn-commit", Type: sessionlog.TurnStarted},
		{SessionID: w.session, TurnID: "turn-commit", Type: sessionlog.UserMessage},
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.pending.Save(pending.Session{
		SessionID: w.session, ApprovalID: "ap-commit", AgentID: "coder", AccountID: "ollama-coder",
		Brand: "ollama", Model: "qwen3:8b", WorkDir: w.workDir,
		Messages: messages, PendingCall: write, Request: req,
	}); err != nil {
		t.Fatal(err)
	}
	// Parked on the approval: nothing is committed.
	if n := commitsAhead(t, ws); n != "0" {
		t.Fatalf("committed while the approval waits: %s", n)
	}
	if res := w.do(t, http.MethodPost, "/v1/harness/approvals/ap-commit", `{"decision":"once"}`); res.Code != http.StatusAccepted {
		t.Fatalf("decision = %d: %s", res.Code, res.Body.String())
	}
	waitCommits(t, ws, "1")
	if files := gitInTemp(t, ws.RepoDir, "show", "--name-only", "--format=", ws.Branch); !strings.Contains(files, "out.txt") {
		t.Fatalf("the commit holds %q, want the approved Write", files)
	}
	// The commit shows before the record is written: wait for the record too, or
	// the cleanup closes the store under the turn's end.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if got, _, err := w.deps.Engine.Room.WorkspaceFor(ctx, w.roomID, "coder"); err == nil && got.State == room.WorkspaceFinished {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the record never became finished")
		}
	}
}

// --- 2. a turn started during a commit waits for it ---

// A commit that is slow (a repository-configured fsmonitor command, which no
// hook switch stops) holds the worker's gate: the next turn is not even sent to
// the model until the commit is over, so what it writes cannot fall into it.
func TestTurnStartedDuringACommitWaitsForIt(t *testing.T) {
	var e *isoE2E
	var mu sync.Mutex
	var firstWrites, secondStarts []time.Time
	child := &scriptedOllama{respond: func(idx int, req fakeOllamaRequest) string {
		w, found, err := e.deps.Engine.Room.WorkspaceFor(context.Background(), mustRoomID(t, e.harnessFixture), "coder")
		if err != nil || !found {
			t.Errorf("no workspace: %v %v", found, err)
			return finalTurn("x")
		}
		mu.Lock()
		defer mu.Unlock()
		switch idx {
		case 0:
			_ = os.WriteFile(filepath.Join(w.Path, "first.txt"), []byte("1"), 0o644)
			firstWrites = append(firstWrites, time.Now())
		case 1:
			secondStarts = append(secondStarts, time.Now())
			_ = os.WriteFile(filepath.Join(w.Path, "second.txt"), []byte("2"), 0o644)
		}
		return finalTurn("tamam")
	}}
	parent := &scriptedOllama{respond: func(idx int, req fakeOllamaRequest) string {
		if idx == 0 {
			return toolTurn("InviteAgent", mustJSONText(t, isoInvite(false)))
		}
		return finalTurn("tamam")
	}}
	e = newIsoE2E(t, parent, child)
	startParentTurn(t, e.harnessFixture)
	w := waitWorkspace(t, e)
	// The first turn is over once its commit lands; before that, make commits slow.
	waitCommits(t, w, "1")
	script := filepath.Join(t.TempDir(), "slow-fsmonitor.sh")
	gate := filepath.Join(t.TempDir(), "release")
	entered := filepath.Join(t.TempDir(), "entered")
	body := fmt.Sprintf("#!/bin/sh\ntouch %q\nwhile [ ! -e %q ]; do sleep 0.05; done\nprintf 'x\\0'\n", entered, gate)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	gitInTemp(t, w.Path, "config", "core.fsmonitor", script)
	_ = os.WriteFile(filepath.Join(w.Path, "dirty-for-commit.txt"), []byte("d"), 0o644)
	// A manual end-of-turn commit (as StopSession would run) is the slow one.
	commitDone := make(chan struct{})
	go func() {
		defer close(commitDone)
		e.deps.finalizeWorkerSession(room.SessionIDFor(w.RoomID, "coder"))
	}()
	waitForFile(t, entered)
	// While it runs, a turn is sent to the worker.
	if _, err := tools.PostToRoomAndDispatchWithAgents(context.Background(), e.deps.Engine.Room, e.deps.Engine.RoomDispatcher, nil,
		e.deps.Engine.Agents, w.RoomID, "pilot", e.repo, "@coder bir daha"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	mu.Lock()
	started := len(secondStarts)
	mu.Unlock()
	if started != 0 {
		t.Fatal("the second turn reached the model while the commit still ran")
	}
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	<-commitDone
	waitCommits(t, w, "3")
	if files := gitInTemp(t, e.repo, "log", "--name-only", "--format=%s", w.BaseSHA+".."+w.Branch); strings.Count(files, "second.txt") != 1 {
		t.Fatalf("history = %q", files)
	}
	// The commit that was running did not take the second turn's file.
	first := gitInTemp(t, e.repo, "show", "--name-only", "--format=", w.Branch+"~1")
	if strings.Contains(first, "second.txt") {
		t.Fatalf("the slow commit holds the second turn's file: %q", first)
	}
}

func waitWorkspace(t *testing.T, e *isoE2E) room.Workspace {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if id, ok, err := e.deps.Engine.Room.RoomForSession(context.Background(), "s-pilot"); err == nil && ok {
			if w, found, err := e.deps.Engine.Room.WorkspaceFor(context.Background(), id, "coder"); err == nil && found && w.State != room.WorkspaceCreating {
				return w
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the worker never got a worktree")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never appeared", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// --- 9. a commit that fails does not stop the result ---

// A real worker turn whose commit is forced to fail (a lock file in the
// worktree's git dir): the result still reaches the room's record and the
// parent's WaitAgent, and the failure shows as workspace.commit_error.
func TestFailedCommitOfARealWorkerTurnStillDeliversTheResult(t *testing.T) {
	var e *isoE2E
	child := &scriptedOllama{respond: func(idx int, req fakeOllamaRequest) string {
		w, found, err := e.deps.Engine.Room.WorkspaceFor(context.Background(), mustRoomID(t, e.harnessFixture), "coder")
		if err != nil || !found {
			t.Errorf("no workspace: %v %v", found, err)
			return finalTurn("x")
		}
		if idx == 0 {
			_ = os.WriteFile(filepath.Join(w.Path, "work.txt"), []byte("w"), 0o644)
			gitDir := gitInTemp(t, w.Path, "rev-parse", "--absolute-git-dir")
			_ = os.WriteFile(filepath.Join(gitDir, "index.lock"), nil, 0o644)
			return toolTurn("ReturnResult", `{"summary":"hazır","n":1}`)
		}
		return finalTurn("bitti")
	}}
	parent := &scriptedOllama{}
	parent.respond = parentScript(t, []map[string]any{isoInvite(true)}, map[string]any{"timeout_s": 30, "agent_id": "coder"})
	e = newIsoE2E(t, parent, child)
	startParentTurn(t, e.harnessFixture)
	parent.waitCalls(t, 3)

	entry := firstResult(t, waitAnswer(t, parent, 2))
	ws, _ := entry["workspace"].(map[string]any)
	if entry["status"] != "ok" || ws == nil {
		t.Fatalf("entry = %v", entry)
	}
	if msg, _ := ws["commit_error"].(string); msg == "" || len(msg) > 300 {
		t.Logf("record now: %+v", e.workspace(t))
		t.Fatalf("workspace = %v, want a short commit_error", ws)
	}
	// The result itself is in the room's record, delivered all the same.
	rec, found, err := e.deps.Engine.Room.ResultFor(context.Background(), mustRoomID(t, e.harnessFixture), "coder")
	if err != nil || !found || rec.Status != room.ResultOK {
		t.Fatalf("persisted result = %+v %v %v", rec, found, err)
	}
	stored := e.workspace(t)
	if stored.CommitError == "" || stored.State != room.WorkspaceFinished {
		t.Fatalf("record = %+v", stored)
	}
	if n := e.commitsOnBranch(t, stored); n != "0" {
		t.Fatalf("a commit was made through the lock: %s", n)
	}
}
