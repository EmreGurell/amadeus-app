//go:build darwin

package engine

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"amadeus/internal/callerenv"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sandbox"
	"amadeus/internal/harness/tools"
	"amadeus/internal/worktree"
)

// H6.2e: the engine narrows the cage for the session the room record calls an
// isolated worker, and for no other session.
func TestWorkerCageFollowsTheRoomRecord(t *testing.T) {
	sandbox.Configure(sandbox.Config{Mode: sandbox.Strict})
	t.Cleanup(func() { sandbox.Configure(sandbox.Config{}) })
	if st, why := sandbox.Status(); st != sandbox.StateOn {
		t.Skipf("SKIP-SANDBOX: no cage can be built here: %s", why)
	}
	// Outside every temporary folder the cage opens.
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", filepath.Join(base, "tmp"))
	repo := filepath.Join(base, "repo")
	for _, d := range []string{repo, filepath.Join(base, "tmp")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "init"}} {
		runGitForCage(t, repo, args...)
	}
	head, err := worktree.HeadSHA(repo)
	if err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(base, "workers", "rm1-coder")
	if err := worktree.CreateIsolated(repo, wt, "amadeus/rm1-coder", head, filepath.Dir(wt)); err != nil {
		t.Fatal(err)
	}
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx := context.Background()
	if _, err := store.CreateRoomFrom(ctx, room.OriginChat, "rm1", "hera", "chat-1", repo, 0, 0); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"coder", "plain"} {
		if _, err := store.Invite(ctx, "rm1", agent, room.SessionIDFor("rm1", agent), "task"); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := store.PutWorkspace(ctx, room.Workspace{RoomID: "rm1", AgentID: "coder", Path: wt, RepoDir: repo,
		Branch: "amadeus/rm1-coder", BaseSHA: head, WorktreeRoot: wt, CommonDir: filepath.Join(repo, ".git")}); err != nil {
		t.Fatal(err)
	}
	d := &Deps{Room: store, AllowedWorkdirRoots: []string{base}}
	write := func(agent, dir, target string) bool {
		session := room.SessionIDFor("rm1", agent)
		b, err := d.BuildBridge(Request{SessionID: session, AgentID: agent, WorkDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		bash, ok := b.Registry.Get(tools.ToolBash)
		if !ok {
			t.Fatal("no Bash tool")
		}
		input, _ := json.Marshal(map[string]any{"command": "echo x > '" + target + "'"})
		return !bash.Execute(callerenv.WithSession(ctx, session), input).IsError
	}
	if !write("coder", wt, filepath.Join(wt, "own")) {
		t.Error("an isolated worker cannot write in its worktree")
	}
	if write("coder", wt, filepath.Join(repo, "main")) {
		t.Error("an isolated worker wrote in the main tree")
	}
	if !write("plain", repo, filepath.Join(base, "loose")) {
		t.Error("a worker without a worktree lost the allowed roots")
	}
	if other := filepath.Join(base, "WORKERS", "rm1-coder"); dirWithin(other, wt) && !write("coder", other, filepath.Join(wt, "own2")) {
		t.Error("another spelling of the worktree was refused")
	}
	if _, err := d.BuildBridge(Request{SessionID: room.SessionIDFor("rm1", "coder"), AgentID: "coder", WorkDir: repo}); err == nil {
		t.Error("a worker's session was built on the main tree")
	}
	store.Close()
	if _, err := d.BuildBridge(Request{SessionID: room.SessionIDFor("rm1", "coder"), AgentID: "coder", WorkDir: wt}); err == nil {
		t.Error("a record that cannot be read must end the build, not open the wide cage")
	}
}

func runGitForCage(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, out)
	}
}
