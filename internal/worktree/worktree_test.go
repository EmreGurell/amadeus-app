package worktree

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// initLocalRepo creates a real git repo (not bare) with one commit
// containing a file with the given content - same convention as
// internal/memory/vaultsync's test helper.
func initLocalRepo(t *testing.T, filename, content string) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, filename), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", filename, err)
	}
	run("add", filename)
	run("commit", "-q", "-m", "initial")
	return dir
}

func commitCount(t *testing.T, dir string) int {
	t.Helper()
	cmd := exec.Command("git", "rev-list", "--count", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git rev-list --count: %v", err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("parse commit count %q: %v", out, err)
	}
	return n
}

func currentBranch(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("git", "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git rev-parse --abbrev-ref HEAD: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func TestCreateChecksOutNewBranchWithRepoContent(t *testing.T) {
	repo := initLocalRepo(t, "hello.md", "v1")
	baseDir := filepath.Join(t.TempDir(), "work")

	path, err := Create(repo, baseDir, "task-1", "HEAD")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if path != filepath.Join(baseDir, "task-1") {
		t.Fatalf("path = %q, want %s/task-1", path, baseDir)
	}
	if got, err := os.ReadFile(filepath.Join(path, "hello.md")); err != nil || string(got) != "v1" {
		t.Fatalf("hello.md in worktree = %q, %v, want v1", got, err)
	}
	if got := currentBranch(t, path); got != "task-1" {
		t.Fatalf("branch = %q, want task-1", got)
	}
}

func TestResolveRefReturnsTheCurrentHEADSHA(t *testing.T) {
	repo := initLocalRepo(t, "hello.md", "v1")

	sha, err := ResolveRef(repo, "HEAD")
	if err != nil {
		t.Fatalf("ResolveRef: %v", err)
	}
	if len(sha) != 40 {
		t.Fatalf("sha = %q, want a 40-char full commit SHA", sha)
	}

	// A second commit moves HEAD - the SHA resolved before it must stay
	// the exact commit it named, proving it captured a fixed point rather
	// than something that would silently track repo's moving state.
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "hello.md"), []byte("v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("commit", "-q", "-am", "second")

	newSHA, err := ResolveRef(repo, "HEAD")
	if err != nil {
		t.Fatalf("ResolveRef after second commit: %v", err)
	}
	if newSHA == sha {
		t.Fatal("HEAD did not move after a new commit - test setup is broken")
	}
	if reResolved, err := ResolveRef(repo, sha); err != nil || reResolved != sha {
		t.Fatalf("ResolveRef(%q) = %q, %v - the original SHA must still resolve to itself", sha, reResolved, err)
	}
}

func TestResolveRefErrorsOnAnUnknownRef(t *testing.T) {
	repo := initLocalRepo(t, "hello.md", "v1")

	if _, err := ResolveRef(repo, "not-a-real-ref"); err == nil {
		t.Fatal("ResolveRef: want an error for an unresolvable ref")
	}
}

func TestExists(t *testing.T) {
	repo := initLocalRepo(t, "hello.md", "v1")
	baseDir := filepath.Join(t.TempDir(), "work")
	path, err := Create(repo, baseDir, "task-2", "HEAD")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if !Exists(path) {
		t.Fatalf("Exists(%q) = false, want true for a real worktree", path)
	}
	if Exists(filepath.Join(baseDir, "never-created")) {
		t.Fatalf("Exists on a never-created path = true, want false")
	}
}

func TestCommitProgressNoOpWhenClean(t *testing.T) {
	repo := initLocalRepo(t, "hello.md", "v1")
	baseDir := filepath.Join(t.TempDir(), "work")
	path, err := Create(repo, baseDir, "task-3", "HEAD")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	before := commitCount(t, path)

	if err := CommitProgress(path, "loop: round 1"); err != nil {
		t.Fatalf("CommitProgress on a clean worktree: %v", err)
	}

	if after := commitCount(t, path); after != before {
		t.Fatalf("commit count = %d, want unchanged %d (clean worktree shouldn't commit)", after, before)
	}
}

func TestCommitProgressCommitsRealChanges(t *testing.T) {
	repo := initLocalRepo(t, "hello.md", "v1")
	baseDir := filepath.Join(t.TempDir(), "work")
	path, err := Create(repo, baseDir, "task-4", "HEAD")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	before := commitCount(t, path)

	if err := os.WriteFile(filepath.Join(path, "new.txt"), []byte("coder wrote this"), 0o644); err != nil {
		t.Fatalf("write new.txt: %v", err)
	}
	if err := CommitProgress(path, "loop: round 1"); err != nil {
		t.Fatalf("CommitProgress: %v", err)
	}

	if after := commitCount(t, path); after != before+1 {
		t.Fatalf("commit count = %d, want %d", after, before+1)
	}
	cmd := exec.Command("git", "log", "-1", "--pretty=%s")
	cmd.Dir = path
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git log: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != "loop: round 1" {
		t.Fatalf("commit message = %q, want %q", got, "loop: round 1")
	}
}

func TestCommitProgressMultipleRoundsProduceMultipleCommits(t *testing.T) {
	repo := initLocalRepo(t, "hello.md", "v1")
	baseDir := filepath.Join(t.TempDir(), "work")
	path, err := Create(repo, baseDir, "task-5", "HEAD")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	before := commitCount(t, path)

	for i := 1; i <= 3; i++ {
		fname := filepath.Join(path, "round"+strconv.Itoa(i)+".txt")
		if err := os.WriteFile(fname, []byte("progress"), 0o644); err != nil {
			t.Fatalf("write round %d file: %v", i, err)
		}
		if err := CommitProgress(path, "loop: round "+strconv.Itoa(i)); err != nil {
			t.Fatalf("CommitProgress round %d: %v", i, err)
		}
	}

	if after := commitCount(t, path); after != before+3 {
		t.Fatalf("commit count = %d, want %d (one per round)", after, before+3)
	}
}
