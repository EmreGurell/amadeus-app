package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/room"
	"amadeus/internal/harness/tools"
)

// isoE2E is a real engine, real queue and real worker with a scripted model:
// the parent's InviteAgent makes an isolated worker whose turns run for real.
type isoE2E struct {
	*harnessFixture
	repo string
}

func newIsoE2E(t *testing.T, parent, child *scriptedOllama) *isoE2E {
	t.Helper()
	f := newRoomHarnessFixture(t, parent.start(t), child.start(t))
	gitInTemp(t, f.workDir, "init", "-q", "-b", "main")
	gitInTemp(t, f.workDir, "config", "user.email", "test@example.com")
	gitInTemp(t, f.workDir, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(f.workDir, "a.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitInTemp(t, f.workDir, "add", "-A")
	gitInTemp(t, f.workDir, "commit", "-q", "-m", "initial")
	base := t.TempDir()
	root := filepath.Dir(base)
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	f.deps.Engine.WorkerWorktrees = &tools.WorkerWorktrees{BaseDir: filepath.Join(base, "work"), ValidateDir: WorkdirValidator([]string{root})}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = f.deps.RunWorker(ctx, "iso-worker") }()
	t.Cleanup(func() { cancel(); <-done })
	return &isoE2E{harnessFixture: f, repo: f.workDir}
}

func (e *isoE2E) workspace(t *testing.T) room.Workspace {
	t.Helper()
	w, found, err := e.deps.Engine.Room.WorkspaceFor(context.Background(), mustRoomID(t, e.harnessFixture), "coder")
	if err != nil || !found {
		t.Fatalf("no workspace: %v %v", found, err)
	}
	return w
}

func (e *isoE2E) commitsOnBranch(t *testing.T, w room.Workspace) string {
	t.Helper()
	return gitInTemp(t, e.repo, "rev-list", "--count", w.BaseSHA+".."+w.Branch)
}

func isoInvite(withSchema bool) map[string]any {
	in := map[string]any{"agent_id": "coder", "task": "write files", "isolation": "worktree"}
	if withSchema {
		in["result_schema"] = json.RawMessage(e2eSchema)
	}
	return in
}

// The worker calls ReturnResult and then writes one more file in the SAME turn;
// the parent's WaitAgent holds the final result meanwhile. Nothing is committed
// until the turn has ended, and the one commit then holds both files.
func TestWaitAgentDuringTheWorkersTurnCommitsAfterTheTurnEnds(t *testing.T) {
	var e *isoE2E
	reached, gate := make(chan struct{}), make(chan struct{})
	var once sync.Once
	write := func(name string) {
		w, found, err := e.deps.Engine.Room.WorkspaceFor(context.Background(), mustRoomID(t, e.harnessFixture), "coder")
		if err != nil || !found {
			t.Errorf("the worker has no workspace: %v %v", found, err)
			return
		}
		if err := os.WriteFile(filepath.Join(w.Path, name), []byte(name), 0o644); err != nil {
			t.Error(err)
		}
	}
	child := &scriptedOllama{respond: func(idx int, req fakeOllamaRequest) string {
		if idx == 0 {
			write("early.txt")
			return toolTurn("ReturnResult", `{"summary":"hazır","n":2}`)
		}
		close(reached)
		<-gate
		write("late.txt")
		return finalTurn("bitti")
	}}
	parent := &scriptedOllama{}
	parent.respond = parentScript(t, []map[string]any{isoInvite(true)}, map[string]any{"timeout_s": 30, "agent_id": "coder"})
	e = newIsoE2E(t, parent, child)
	// After the servers exist: cleanups run last-in first-out, and a server
	// cannot close while a handler waits on the gate.
	t.Cleanup(func() { once.Do(func() { close(gate) }) })
	startParentTurn(t, e.harnessFixture)

	select {
	case <-reached:
	case <-time.After(20 * time.Second):
		t.Fatal("the worker never got past ReturnResult")
	}
	parent.waitCalls(t, 2)
	time.Sleep(600 * time.Millisecond) // WaitAgent now holds the final result and waits for the turn
	w := e.workspace(t)
	if n := e.commitsOnBranch(t, w); n != "0" {
		t.Fatalf("%s commit(s) on the worker's branch while its turn still runs", n)
	}
	once.Do(func() { close(gate) })
	parent.waitCalls(t, 3)

	entry := firstResult(t, waitAnswer(t, parent, 2))
	ws, _ := entry["workspace"].(map[string]any)
	if entry["status"] != "ok" || ws == nil || ws["pending"] == true || ws["commits_ahead"] != float64(1) || ws["files_changed"] != float64(2) {
		t.Fatalf("entry = %v", entry)
	}
	if n := e.commitsOnBranch(t, w); n != "1" {
		t.Fatalf("%s commits on the branch, want exactly 1", n)
	}
	files := gitInTemp(t, e.repo, "show", "--name-only", "--format=", w.Branch)
	if !strings.Contains(files, "early.txt") || !strings.Contains(files, "late.txt") {
		t.Fatalf("the commit holds %q, want the file written after ReturnResult too", files)
	}
}

// A worker that is interrupted mid-turn has its partial work committed, with a
// result_schema or without one.
func TestInterruptedWorkerHasItsPartialWorkCommitted(t *testing.T) {
	for _, withSchema := range []bool{true, false} {
		name := "without schema"
		if withSchema {
			name = "with schema"
		}
		t.Run(name, func(t *testing.T) {
			var e *isoE2E
			reached, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			child := &scriptedOllama{respond: func(idx int, req fakeOllamaRequest) string {
				w, found, err := e.deps.Engine.Room.WorkspaceFor(context.Background(), mustRoomID(t, e.harnessFixture), "coder")
				if err != nil || !found {
					t.Errorf("no workspace: %v %v", found, err)
				} else if err := os.WriteFile(filepath.Join(w.Path, "partial.txt"), []byte("half"), 0o644); err != nil {
					t.Error(err)
				}
				close(reached)
				<-release
				return finalTurn("never seen")
			}}
			parent := &scriptedOllama{respond: func(idx int, req fakeOllamaRequest) string {
				if idx == 0 {
					return toolTurn("InviteAgent", mustJSONText(t, isoInvite(withSchema)))
				}
				return finalTurn("tamam")
			}}
			e = newIsoE2E(t, parent, child)
			t.Cleanup(func() { once.Do(func() { close(release) }) })
			startParentTurn(t, e.harnessFixture)
			select {
			case <-reached:
			case <-time.After(20 * time.Second):
				t.Fatal("the worker's turn never started")
			}
			w := e.workspace(t)
			if n := e.commitsOnBranch(t, w); n != "0" {
				t.Fatalf("committed before the stop: %s", n)
			}
			stopped, err := e.deps.StopSession(context.Background(), room.SessionIDFor(mustRoomID(t, e.harnessFixture), "coder"))
			if err != nil || !stopped {
				t.Fatalf("StopSession = %v %v", stopped, err)
			}
			if n := e.commitsOnBranch(t, w); n != "1" {
				t.Fatalf("%s commits after the interrupt, want 1", n)
			}
			if files := gitInTemp(t, e.repo, "show", "--name-only", "--format=", w.Branch); !strings.Contains(files, "partial.txt") {
				t.Fatalf("the commit holds %q", files)
			}
			got := e.workspace(t)
			if got.State != room.WorkspaceFinished || got.HeadSHA == w.BaseSHA {
				t.Fatalf("record = %+v", got)
			}
		})
	}
}
