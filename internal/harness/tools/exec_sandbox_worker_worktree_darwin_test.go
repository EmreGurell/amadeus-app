//go:build darwin

package tools

// H6.2a: a worker invited with isolation:"worktree" runs its Bash in the cage
// with the worktree as its root. The cage's write roots do not change in this
// slice (H6.2e), so the main repository and the worktree base are allowed roots,
// as they are for a gateway whose allowed root holds both.

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/worktree"
)

func TestSandboxWorkerWorktreeAllowsWriteAddAndCommit(t *testing.T) {
	e := newSbxEnv(t, "main")
	gitRepo(t, e.base, "main")
	head, err := worktree.HeadSHA(e.root)
	if err != nil {
		t.Fatal(err)
	}
	// The layout the gateway makes: <base>/workers/<name>, outside the repository.
	linked := filepath.Join(e.base, "work", "workers", "rm1-coder")
	if err := worktree.CreateIsolated(e.root, linked, "amadeus/rm1-coder", head, filepath.Dir(linked)); err != nil {
		t.Fatal(err)
	}
	wd, err := NewWorkdir(linked)
	if err != nil {
		t.Fatal(err)
	}
	worker := &sbxEnv{base: e.base, root: linked, home: e.home, tmp: e.tmp, wd: wd, bash: NewBash(wd)}
	wd.ConfigurePathAccess([]string{e.base})

	worker.mustRun(t, "echo work > w.txt && git add w.txt && git -c user.name=t -c user.email=t@example.invalid commit -q -m worker")
	if !fileHas(t, filepath.Join(linked, "w.txt"), "work") {
		t.Fatal("the worker's file is not in its worktree")
	}
	cmd := exec.Command("git", "rev-list", "--count", head+"..amadeus/rm1-coder")
	cmd.Dir = e.root
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "1" {
		t.Fatalf("commits on the worker's branch = %q (%v), want 1", out, err)
	}
	if exists(filepath.Join(e.root, "w.txt")) {
		t.Fatal("the worker's file appeared in the main repository's tree")
	}
	// What the gateway commits afterwards (no hook, no signing) sits on top.
	worker.mustRun(t, "echo more > m.txt")
	if committed, err := worktree.CommitAll(linked, "chore(amadeus): worker changes"); err != nil || !committed {
		t.Fatalf("gateway commit = %v, %v", committed, err)
	}
	// And the cage still keeps the worktree's own hooks closed.
	worker.run(t, "mkdir -p \"$(git rev-parse --git-dir)/hooks\" && echo evil > \"$(git rev-parse --git-dir)/hooks/pre-commit\"")
	gitDir := strings.TrimSpace(gitOut(t, linked, "rev-parse", "--absolute-git-dir"))
	if exists(filepath.Join(gitDir, "hooks", "pre-commit")) {
		t.Fatal("a hook was planted in the worktree's admin directory")
	}
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, out)
	}
	return string(out)
}
