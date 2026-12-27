package worktree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// workerForRemoval is makeWorker plus what RemoveMerged is called with.
func workerForRemoval(t *testing.T) (repo, dir, branch, base string, rec Recorded) {
	t.Helper()
	repo, dir, branch, base = makeWorker(t)
	rec = recordOf(t, repo, dir)
	return repo, dir, branch, base, rec
}

func commitInWorker(t *testing.T, dir, file, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "-c", "user.email=w@example.com", "-c", "user.name=W", "commit", "-q", "-m", "work "+file)
}

func mergeIntoSource(t *testing.T, repo, branch string) {
	t.Helper()
	gitIn(t, repo, "-c", "user.email=t@example.com", "-c", "user.name=T", "merge", "--no-edit", "--no-ff", branch)
}

func branchExists(repo, branch string) bool {
	_, err := refTip(repo, "refs/heads/"+branch)
	return err == nil
}

// sourceSnapshot is everything RemoveMerged must leave alone in the source repo.
func sourceSnapshot(t *testing.T, repo string) string {
	t.Helper()
	return strings.Join([]string{
		gitIn(t, repo, "rev-parse", "HEAD"),
		gitIn(t, repo, "rev-parse", "--abbrev-ref", "HEAD"),
		gitIn(t, repo, "ls-files", "-s"),
		gitIn(t, repo, "status", "--porcelain", "--untracked-files=all"),
		gitIn(t, repo, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/main", "refs/heads/keep*"),
	}, "\n--\n")
}

func TestRemoveMergedRemovesAMergedCleanWorktree(t *testing.T) {
	repo, dir, branch, base, rec := workerForRemoval(t)
	commitInWorker(t, dir, "b.txt", "b")
	mergeIntoSource(t, repo, branch)
	gitIn(t, repo, "branch", "keep-me")
	before := sourceSnapshot(t, repo)
	got := RemoveMerged(rec, branch, base, filepath.Dir(dir))
	if !got.Removed || got.Reason != "" {
		t.Fatalf("a merged clean worktree must go: %+v", got)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("directory still there: %v", err)
	}
	if branchExists(repo, branch) {
		t.Fatal("branch still there")
	}
	if after := sourceSnapshot(t, repo); after != before {
		t.Fatalf("source repo changed:\n%s\n---\n%s", before, after)
	}
	if registeredFor(repo, dir, "") {
		t.Fatal("git still lists the worktree")
	}
}

func TestRemoveMergedRemovesAWorktreeThatDidNoWork(t *testing.T) {
	repo, dir, branch, base, rec := workerForRemoval(t)
	got := RemoveMerged(rec, branch, base, filepath.Dir(dir))
	if !got.Removed {
		t.Fatalf("a worktree without commits must go: %+v", got)
	}
	if branchExists(repo, branch) {
		t.Fatal("branch still there")
	}
}

func writeIn(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Ignored files that a build or an editor makes again do not keep a worktree.
func TestRemoveMergedReproducibleIgnoredFilesDoNotCount(t *testing.T) {
	repo, dir, branch, base, rec := workerForRemoval(t)
	commitInWorker(t, dir, ".gitignore", "build/\nnode_modules/\n.DS_Store\n*.pyc\n*.tsbuildinfo\ntarget/\n")
	mergeIntoSource(t, repo, branch)
	for _, rel := range []string{"build/out.bin", "node_modules/x/index.js", ".DS_Store", "pkg/a.pyc", "tsconfig.tsbuildinfo", "target/debug/app"} {
		writeIn(t, dir, rel, "x")
	}
	if got := RemoveMerged(rec, branch, base, filepath.Dir(dir)); !got.Removed {
		t.Fatalf("reproducible ignored output must not keep a worktree: %+v", got)
	}
}

// Any other ignored file may be somebody's data: the worktree stays.
func TestRemoveMergedKeepsIgnoredUserFiles(t *testing.T) {
	cases := []struct {
		name, rel string
	}{
		{"env file", ".env.local"},
		{"data file", "data.db"},
		{"file in an ignored directory that is not on the list", "scratch/notes.txt"},
		{"directory that only looks like a build directory", "distant/x.bin"},
		{"pyc-like name", "a.pyc.bak"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo, dir, branch, base, rec := workerForRemoval(t)
			commitInWorker(t, dir, ".gitignore", ".env*\ndata.db\nscratch/\ndistant/\na.pyc.bak\n")
			mergeIntoSource(t, repo, branch)
			writeIn(t, dir, c.rel, "mine")
			before := sourceSnapshot(t, repo)
			got := RemoveMerged(rec, branch, base, filepath.Dir(dir))
			assertKept(t, repo, dir, branch, got, before)
			if _, err := os.Lstat(filepath.Join(dir, c.rel)); err != nil {
				t.Fatalf("the ignored file was touched: %v", err)
			}
		})
	}
}

func TestRemoveMergedNamesAtMostThreeIgnoredFiles(t *testing.T) {
	repo, dir, branch, base, rec := workerForRemoval(t)
	commitInWorker(t, dir, ".gitignore", "*.secret\n")
	mergeIntoSource(t, repo, branch)
	for _, n := range []string{"a.secret", "b.secret", "c.secret", "d.secret", "e.secret"} {
		writeIn(t, dir, n, "s")
	}
	got := RemoveMerged(rec, branch, base, filepath.Dir(dir))
	if got.Removed {
		t.Fatalf("must keep: %+v", got)
	}
	if n := strings.Count(got.Reason, ".secret"); n != 3 {
		t.Fatalf("the reason must name 3 files, named %d: %s", n, got.Reason)
	}
	if strings.Contains(got.Reason, dir) {
		t.Fatalf("the reason holds an absolute path: %s", got.Reason)
	}
}

// An ignored directory with a repository inside is somebody's work.
func TestRemoveMergedKeepsAWorktreeWithANestedRepository(t *testing.T) {
	repo, dir, branch, base, rec := workerForRemoval(t)
	commitInWorker(t, dir, ".gitignore", "vendor/\n")
	mergeIntoSource(t, repo, branch)
	inner := filepath.Join(dir, "vendor", "lib")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, inner, "init", "-q")
	before := sourceSnapshot(t, repo)
	got := RemoveMerged(rec, branch, base, filepath.Dir(dir))
	assertKept(t, repo, dir, branch, got, before)
}

// A worktree with an installed submodule is kept.
func TestRemoveMergedKeepsAWorktreeWithASubmodule(t *testing.T) {
	repo, dir, branch, base, rec := workerForRemoval(t)
	other := initLocalRepo(t, "o.txt", "o")
	gitIn(t, dir, "-c", "protocol.file.allow=always", "submodule", "add", "-q", other, "sub")
	gitIn(t, dir, "-c", "user.email=w@example.com", "-c", "user.name=W", "commit", "-q", "-m", "add submodule")
	mergeIntoSource(t, repo, branch)
	before := sourceSnapshot(t, repo)
	got := RemoveMerged(rec, branch, base, filepath.Dir(dir))
	assertKept(t, repo, dir, branch, got, before)
}

// kept asserts nothing was touched: worktree, branch tip and source repo.
func assertKept(t *testing.T, repo, dir, branch string, got Removal, before string) {
	t.Helper()
	if got.Removed || got.Reason == "" {
		t.Fatalf("must be kept with a reason: %+v", got)
	}
	if _, err := os.Lstat(dir); err != nil {
		t.Fatalf("kept worktree directory is gone: %v", err)
	}
	if !branchExists(repo, branch) {
		t.Fatal("kept branch is gone")
	}
	if after := sourceSnapshot(t, repo); after != before {
		t.Fatalf("source repo changed:\n%s\n---\n%s", before, after)
	}
}

func TestRemoveMergedKeepsWhatIsNotSafe(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, repo, dir, branch string)
	}{
		{"modified tracked file", func(t *testing.T, repo, dir, branch string) {
			commitInWorker(t, dir, "b.txt", "b")
			mergeIntoSource(t, repo, branch)
			if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("changed"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"untracked file", func(t *testing.T, repo, dir, branch string) {
			if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"untracked file in a new directory", func(t *testing.T, repo, dir, branch string) {
			if err := os.MkdirAll(filepath.Join(dir, "d", "e"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "d", "e", "n.txt"), []byte("n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"staged change", func(t *testing.T, repo, dir, branch string) {
			if err := os.WriteFile(filepath.Join(dir, "s.txt"), []byte("s"), 0o644); err != nil {
				t.Fatal(err)
			}
			gitIn(t, dir, "add", "s.txt")
		}},
		{"commit that is not merged", func(t *testing.T, repo, dir, branch string) {
			commitInWorker(t, dir, "b.txt", "b")
		}},
		{"merged into another branch, not into HEAD", func(t *testing.T, repo, dir, branch string) {
			commitInWorker(t, dir, "b.txt", "b")
			gitIn(t, repo, "checkout", "-q", "-b", "keep-other")
			mergeIntoSource(t, repo, branch)
			gitIn(t, repo, "checkout", "-q", "main")
		}},
		{"squash merge is not recognized", func(t *testing.T, repo, dir, branch string) {
			commitInWorker(t, dir, "b.txt", "b")
			gitIn(t, repo, "merge", "--squash", branch)
			gitIn(t, repo, "-c", "user.email=t@example.com", "-c", "user.name=T", "commit", "-q", "-m", "squashed")
		}},
		{"HEAD on another branch", func(t *testing.T, repo, dir, branch string) {
			gitIn(t, dir, "checkout", "-q", "-b", "keep-elsewhere")
		}},
		{"detached HEAD", func(t *testing.T, repo, dir, branch string) {
			gitIn(t, dir, "checkout", "-q", "--detach")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo, dir, branch, base, rec := workerForRemoval(t)
			c.setup(t, repo, dir, branch)
			before := sourceSnapshot(t, repo)
			got := RemoveMerged(rec, branch, base, filepath.Dir(dir))
			assertKept(t, repo, dir, branch, got, before)
		})
	}
}

func TestRemoveMergedKeepsASymlinkedWorktree(t *testing.T) {
	repo, dir, branch, base, rec := workerForRemoval(t)
	link := filepath.Join(filepath.Dir(dir), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	rec.Path = link
	before := sourceSnapshot(t, repo)
	got := RemoveMerged(rec, branch, base, filepath.Dir(dir))
	assertKept(t, repo, dir, branch, got, before)
	if _, err := os.Lstat(link); err != nil {
		t.Fatal("the symlink was touched")
	}
}

func TestRemoveMergedKeepsTheWorktreeOfAnotherRepository(t *testing.T) {
	repo, dir, branch, base, rec := workerForRemoval(t)
	otherRepo, otherDir, otherBranch, otherBase := makeWorker(t)
	_ = otherBase
	// The record names the other repository's worktree.
	other := recordOf(t, otherRepo, otherDir)
	rec.Path, rec.Root = other.Path, other.Root
	before := sourceSnapshot(t, repo)
	got := RemoveMerged(rec, branch, base, filepath.Dir(dir))
	assertKept(t, repo, dir, branch, got, before)
	if _, err := os.Lstat(otherDir); err != nil || !branchExists(otherRepo, otherBranch) {
		t.Fatal("another repository's worktree was touched")
	}
}

func TestRemoveMergedKeepsTheMainCheckout(t *testing.T) {
	repo, dir, branch, base, rec := workerForRemoval(t)
	rec.Path, rec.Root = repo, repo
	before := sourceSnapshot(t, repo)
	got := RemoveMerged(rec, "main", base, filepath.Dir(dir))
	if got.Removed {
		t.Fatalf("the main checkout must never go: %+v", got)
	}
	if _, err := os.Lstat(filepath.Join(repo, ".git")); err != nil {
		t.Fatal("main checkout touched")
	}
	if after := sourceSnapshot(t, repo); after != before {
		t.Fatal("source repo changed")
	}
	_ = branch
}

func TestRemoveMergedKeepsWorktreesOutsideTheBase(t *testing.T) {
	repo, dir, branch, base, rec := workerForRemoval(t)
	before := sourceSnapshot(t, repo)
	got := RemoveMerged(rec, branch, base, t.TempDir())
	assertKept(t, repo, dir, branch, got, before)
}

// A branch that moves on after it was judged merged is not deleted.
func TestRemoveMergedNeverDeletesABranchThatMovedOn(t *testing.T) {
	repo, dir, branch, base, rec := workerForRemoval(t)
	commitInWorker(t, dir, "b.txt", "b")
	mergeIntoSource(t, repo, branch)
	beforeRemove = func() { commitInWorker(t, dir, "late.txt", "late") }
	defer func() { beforeRemove = nil }()
	got := RemoveMerged(rec, branch, base, filepath.Dir(dir))
	if got.Removed || got.Reason == "" {
		t.Fatalf("a branch that moved on must stay: %+v", got)
	}
	if !branchExists(repo, branch) {
		t.Fatal("the branch with the late commit was deleted")
	}
	if tip, _ := refTip(repo, "refs/heads/"+branch); tip == "" {
		t.Fatal("no tip")
	}
	if out := gitIn(t, repo, "log", "--format=%s", "-1", "refs/heads/"+branch); !strings.Contains(out, "late.txt") {
		t.Fatalf("late commit lost: %s", out)
	}
}

// The merge is judged against the branch the source HEAD is on, read once. If
// that moves between the check and the removal the worktree may go (it was
// clean), but the branch stays unless the new state still holds the work.
func TestRemoveMergedKeepsTheBranchWhenTheSourceMovesAway(t *testing.T) {
	cases := []struct {
		name string
		move func(t *testing.T, repo string)
	}{
		{"source switches to another branch", func(t *testing.T, repo string) {
			gitIn(t, repo, "checkout", "-q", "-b", "keep-other", "HEAD~1")
		}},
		{"source branch is moved back", func(t *testing.T, repo string) {
			gitIn(t, repo, "reset", "-q", "--hard", "HEAD~1")
		}},
		{"source HEAD becomes detached", func(t *testing.T, repo string) {
			gitIn(t, repo, "checkout", "-q", "--detach")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo, dir, branch, base, rec := workerForRemoval(t)
			commitInWorker(t, dir, "b.txt", "b")
			mergeIntoSource(t, repo, branch)
			workTip, _ := refTip(repo, "refs/heads/"+branch)
			beforeRemove = func() { c.move(t, repo) }
			defer func() { beforeRemove = nil }()
			got := RemoveMerged(rec, branch, base, filepath.Dir(dir))
			if got.Removed || got.Reason == "" {
				t.Fatalf("the branch must stay: %+v", got)
			}
			if tip, _ := refTip(repo, "refs/heads/"+branch); tip != workTip {
				t.Fatalf("the worker branch moved or went: %q", tip)
			}
		})
	}
}

// A source branch that only moves forward keeps the work reachable: still removed.
func TestRemoveMergedRetriesWhenTheSourceBranchAdvances(t *testing.T) {
	repo, dir, branch, base, rec := workerForRemoval(t)
	commitInWorker(t, dir, "b.txt", "b")
	mergeIntoSource(t, repo, branch)
	beforeRemove = func() {
		writeIn(t, repo, "later.txt", "l")
		gitIn(t, repo, "add", "later.txt")
		gitIn(t, repo, "-c", "user.email=t@example.com", "-c", "user.name=T", "commit", "-q", "-m", "later")
	}
	defer func() { beforeRemove = nil }()
	if got := RemoveMerged(rec, branch, base, filepath.Dir(dir)); !got.Removed {
		t.Fatalf("a source that moved forward still holds the work: %+v", got)
	}
	if branchExists(repo, branch) {
		t.Fatal("branch still there")
	}
}

// A source with a detached HEAD proves nothing: keep, and never delete the branch
// the source stands on.
func TestRemoveMergedKeepsWhenTheSourceHeadIsDetached(t *testing.T) {
	repo, dir, branch, base, rec := workerForRemoval(t)
	gitIn(t, repo, "checkout", "-q", "--detach")
	before := sourceSnapshot(t, repo)
	got := RemoveMerged(rec, branch, base, filepath.Dir(dir))
	assertKept(t, repo, dir, branch, got, before)
}

// The branch is deleted in one transaction that also verifies the source branch.
func TestUpdateRefTransactionRefusesAMovedSourceBranch(t *testing.T) {
	repo, _, branch, _, _ := workerForRemoval(t)
	tip, _ := refTip(repo, "refs/heads/"+branch)
	if err := deleteBranchTx(repo, "main", "0000000000000000000000000000000000000001", branch, tip); err == nil {
		t.Fatal("a wrong source tip must fail the transaction")
	}
	if !branchExists(repo, branch) {
		t.Fatal("the worker branch went although the verify failed")
	}
}

// A removal that stopped half way (directory gone, branch left) is finished by
// the next call; a finished one stays finished.
func TestRemoveMergedIsRepeatable(t *testing.T) {
	repo, dir, branch, base, rec := workerForRemoval(t)
	commitInWorker(t, dir, "b.txt", "b")
	mergeIntoSource(t, repo, branch)
	gitIn(t, repo, "worktree", "remove", dir)
	if !branchExists(repo, branch) {
		t.Fatal("setup: the branch must be there")
	}
	if got := RemoveMerged(rec, branch, base, filepath.Dir(dir)); !got.Removed {
		t.Fatalf("the second half must finish: %+v", got)
	}
	if branchExists(repo, branch) {
		t.Fatal("branch still there")
	}
	if got := RemoveMerged(rec, branch, base, filepath.Dir(dir)); !got.Removed {
		t.Fatalf("a finished removal stays finished: %+v", got)
	}
}

// With the directory gone and an unmerged branch, the branch is kept.
func TestRemoveMergedKeepsAnUnmergedBranchWhenTheDirectoryIsGone(t *testing.T) {
	repo, dir, branch, base, rec := workerForRemoval(t)
	commitInWorker(t, dir, "b.txt", "b")
	gitIn(t, repo, "worktree", "remove", dir)
	got := RemoveMerged(rec, branch, base, filepath.Dir(dir))
	if got.Removed || !branchExists(repo, branch) {
		t.Fatalf("unmerged work must be kept: %+v", got)
	}
}

// Another worktree of the same repository that stands at the path now is not ours.
func TestRemoveMergedLeavesAnotherBranchsWorktreeAtThePath(t *testing.T) {
	repo, dir, branch, base, rec := workerForRemoval(t)
	gitIn(t, repo, "worktree", "remove", dir)
	gitIn(t, repo, "worktree", "add", "-b", "keep-intruder", dir, "main")
	got := RemoveMerged(rec, branch, base, filepath.Dir(dir))
	if got.Removed {
		t.Fatalf("must not remove: %+v", got)
	}
	if _, err := os.Lstat(dir); err != nil || !branchExists(repo, "keep-intruder") {
		t.Fatal("the intruder was touched")
	}
}

// What appears between the checks and the removal is seen by the last look: a
// new ignored user file, or the directory swapped for something else.
func TestRemoveMergedLooksAgainRightBeforeTheRemoval(t *testing.T) {
	t.Run("ignored user file", func(t *testing.T) {
		repo, dir, branch, base, rec := workerForRemoval(t)
		commitInWorker(t, dir, ".gitignore", ".env.local\n")
		mergeIntoSource(t, repo, branch)
		beforeRemove = func() { writeIn(t, dir, ".env.local", "S=1") }
		defer func() { beforeRemove = nil }()
		if got := RemoveMerged(rec, branch, base, filepath.Dir(dir)); got.Removed {
			t.Fatalf("removed over a new user file: %+v", got)
		}
		if _, err := os.Stat(filepath.Join(dir, ".env.local")); err != nil {
			t.Fatal("the user file is gone")
		}
	})
	t.Run("directory swapped for a symlink", func(t *testing.T) {
		repo, dir, branch, base, rec := workerForRemoval(t)
		commitInWorker(t, dir, "b.txt", "b")
		mergeIntoSource(t, repo, branch)
		moved := dir + "-moved"
		beforeRemove = func() {
			if err := os.Rename(dir, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, dir); err != nil {
				t.Fatal(err)
			}
		}
		defer func() { beforeRemove = nil }()
		if got := RemoveMerged(rec, branch, base, filepath.Dir(dir)); got.Removed {
			t.Fatalf("removed through a symlink: %+v", got)
		}
		if _, err := os.Stat(filepath.Join(moved, "b.txt")); err != nil {
			t.Fatal("the moved directory lost its files")
		}
	})
}
