package worktree

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestRepoRootAndSubdir(t *testing.T) {
	repo := initLocalRepo(t, "a.txt", "x")
	sub := filepath.Join(repo, "pkg", "inner")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	root, rel, err := RepoRoot(sub)
	if err != nil {
		t.Fatalf("RepoRoot: %v", err)
	}
	want, _ := filepath.EvalSymlinks(repo)
	if root != want || rel != filepath.Join("pkg", "inner") {
		t.Fatalf("root=%q rel=%q, want %q and pkg/inner", root, rel, want)
	}
	if _, _, err := RepoRoot(t.TempDir()); !errors.Is(err, ErrNotRepo) {
		t.Fatalf("plain dir: err = %v, want ErrNotRepo", err)
	}
}

func TestHeadSHAEmptyRepo(t *testing.T) {
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	if _, err := HeadSHA(dir); !errors.Is(err, ErrNoHead) {
		t.Fatalf("empty repo: err = %v, want ErrNoHead", err)
	}
	repo := initLocalRepo(t, "a.txt", "x")
	sha, err := HeadSHA(repo)
	if err != nil || len(sha) != 40 {
		t.Fatalf("HeadSHA = %q, %v", sha, err)
	}
}

func TestDirtyFilesListsAndCaps(t *testing.T) {
	repo := initLocalRepo(t, "a.txt", "x")
	names, total, err := DirtyFiles(repo, 20)
	if err != nil || total != 0 || len(names) != 0 {
		t.Fatalf("clean repo: %v %d %v", names, total, err)
	}
	for i := 0; i < 25; i++ {
		if err := os.WriteFile(filepath.Join(repo, "f"+string(rune('a'+i))+".txt"), []byte("n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	names, total, err = DirtyFiles(repo, 20)
	if err != nil {
		t.Fatal(err)
	}
	if total != 26 || len(names) != 20 {
		t.Fatalf("total=%d names=%d, want 26 and 20", total, len(names))
	}
}

func TestCreateIsolatedUsesSeparateDirAndBranch(t *testing.T) {
	repo := initLocalRepo(t, "a.txt", "x")
	base, err := HeadSHA(repo)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "workers", "room1-agent")
	start := time.Now()
	if err := CreateIsolated(repo, dir, "amadeus/room1-agent", base, filepath.Dir(dir)); err != nil {
		t.Fatalf("CreateIsolated: %v", err)
	}
	t.Logf("worktree creation took %s", time.Since(start))
	if got := currentBranch(t, dir); got != "amadeus/room1-agent" {
		t.Fatalf("branch = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.txt")); err != nil {
		t.Fatalf("checkout missing file: %v", err)
	}
	// The same branch cannot be created twice.
	otherDir := filepath.Join(t.TempDir(), "other")
	if err := CreateIsolated(repo, otherDir, "amadeus/room1-agent", base, filepath.Dir(otherDir)); err == nil {
		t.Fatal("second CreateIsolated on the same branch succeeded")
	}
}

func TestCreateIsolatedDoesNotRunHooks(t *testing.T) {
	repo := initLocalRepo(t, "a.txt", "x")
	marker := filepath.Join(t.TempDir(), "hook-ran")
	hook := "#!/bin/sh\ntouch " + marker + "\n"
	for _, name := range []string{"post-checkout", "pre-commit", "commit-msg", "post-commit"} {
		p := filepath.Join(repo, ".git", "hooks", name)
		if err := os.WriteFile(p, []byte(hook), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	base, _ := HeadSHA(repo)
	dir := filepath.Join(t.TempDir(), "w")
	if err := CreateIsolated(repo, dir, "amadeus/h", base, filepath.Dir(dir)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("n"), 0o644); err != nil {
		t.Fatal(err)
	}
	committed, err := CommitAll(dir, "msg")
	if err != nil || !committed {
		t.Fatalf("CommitAll = %v, %v", committed, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a repository hook ran")
	}
}

func TestCommitAllNoChangeMakesNoCommit(t *testing.T) {
	repo := initLocalRepo(t, "a.txt", "x")
	base, _ := HeadSHA(repo)
	dir := filepath.Join(t.TempDir(), "w")
	if err := CreateIsolated(repo, dir, "amadeus/c", base, filepath.Dir(dir)); err != nil {
		t.Fatal(err)
	}
	committed, err := CommitAll(dir, "msg")
	if err != nil || committed {
		t.Fatalf("clean tree: committed=%v err=%v", committed, err)
	}
	if n := commitCount(t, dir); n != 1 {
		t.Fatalf("commit count = %d, want 1", n)
	}
}

func TestStatsCountsCommitsAndFiles(t *testing.T) {
	repo := initLocalRepo(t, "a.txt", "x")
	base, _ := HeadSHA(repo)
	dir := filepath.Join(t.TempDir(), "w")
	if err := CreateIsolated(repo, dir, "amadeus/s", base, filepath.Dir(dir)); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"one.txt", "two.txt"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := CommitAll(dir, "work"); err != nil {
		t.Fatal(err)
	}
	st, err := Stats(dir, base, "refs/heads/amadeus/s")
	if err != nil {
		t.Fatal(err)
	}
	if st.CommitsAhead != 1 || st.FilesChanged != 2 || st.HeadSHA == base || len(st.HeadSHA) != 40 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestRemoveRollsBackCreation(t *testing.T) {
	repo := initLocalRepo(t, "a.txt", "x")
	base, _ := HeadSHA(repo)
	dir := filepath.Join(t.TempDir(), "w")
	if err := CreateIsolated(repo, dir, "amadeus/r", base, filepath.Dir(dir)); err != nil {
		t.Fatal(err)
	}
	if err := RemoveCreated(repo, dir, "amadeus/r", base, filepath.Dir(dir)); err != nil {
		t.Fatalf("RemoveCreated: %v", err)
	}
	if Exists(dir) {
		t.Fatal("worktree dir still exists")
	}
	if out := gitIn(t, repo, "branch", "--list", "amadeus/r"); out != "" {
		t.Fatalf("branch survived: %q", out)
	}
}

// --- review fixes (H6.2a round 1) ---

// recordOf is what the gateway writes down about a worktree it made.
func recordOf(t *testing.T, repo, dir string) Recorded {
	t.Helper()
	root, common, err := Identity(dir, repo)
	if err != nil {
		t.Fatalf("Identity: %v", err)
	}
	return Recorded{Path: dir, Root: root, RepoDir: repo, CommonDir: common}
}

func makeWorker(t *testing.T) (repo, dir, branch, base string) {
	t.Helper()
	repo = initLocalRepo(t, "a.txt", "x")
	if resolved, err := filepath.EvalSymlinks(repo); err == nil {
		repo = resolved
	}
	base, _ = HeadSHA(repo)
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	dir = filepath.Join(root, "workers", "w")
	branch = "amadeus/w"
	if err := CreateIsolated(repo, dir, branch, base, filepath.Dir(dir)); err != nil {
		t.Fatal(err)
	}
	return repo, dir, branch, base
}

func TestVerifyLinkedAcceptsTheWorkersOwnWorktree(t *testing.T) {
	repo, dir, _, _ := makeWorker(t)
	rec := recordOf(t, repo, dir)
	if err := VerifyLinked(rec); err != nil {
		t.Fatalf("own worktree: %v", err)
	}
	sub := filepath.Join(dir, "deep", "er")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	subRec := rec
	subRec.Path = sub
	if err := VerifyLinked(subRec); err != nil {
		t.Fatalf("a subdirectory of it: %v", err)
	}
}

func TestVerifyLinkedRejectsWhatWasPutInItsPlace(t *testing.T) {
	repo, dir, _, _ := makeWorker(t)
	rec := recordOf(t, repo, dir)
	with := func(path string) Recorded { r := rec; r.Path = path; return r }
	// 1. The main checkout itself.
	if err := VerifyLinked(with(repo)); err == nil {
		t.Fatal("the main checkout passed as a linked worktree")
	}
	// 2. A symlink to the main checkout where the worktree was.
	moved := dir + ".moved"
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repo, dir); err != nil {
		t.Fatal(err)
	}
	if err := VerifyLinked(with(dir)); err == nil {
		t.Fatal("a symlink to the main repository passed")
	}
	// 3. A symlink to the real worktree is still a symlink.
	os.Remove(dir)
	if err := os.Symlink(moved, dir); err != nil {
		t.Fatal(err)
	}
	if err := VerifyLinked(with(dir)); err == nil {
		t.Fatal("a symlink to the worktree passed")
	}
	// 4. A symlink in the middle of the path.
	os.Remove(dir)
	link := filepath.Join(filepath.Dir(filepath.Dir(dir)), "viaLink")
	if err := os.Symlink(filepath.Dir(moved), link); err != nil {
		t.Fatal(err)
	}
	if err := VerifyLinked(with(filepath.Join(link, filepath.Base(moved)))); err == nil {
		t.Fatal("a path through a symlinked directory passed")
	}
	// 5. A directory that is gone.
	if err := VerifyLinked(with(filepath.Join(t.TempDir(), "nothing"))); err == nil {
		t.Fatal("a missing directory passed")
	}
}

func TestVerifyLinkedRejectsAWorktreeOfAnotherRepository(t *testing.T) {
	repo, dir, _, _ := makeWorker(t)
	otherRepo, otherDir, _, _ := makeWorker(t)
	_ = otherRepo
	rec := recordOf(t, repo, dir)
	rec.Path = otherDir
	if err := VerifyLinked(rec); err == nil {
		t.Fatal("another repository's worktree passed")
	}
	plain := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(plain); err == nil {
		plain = resolved
	}
	rec.Path = plain
	if err := VerifyLinked(rec); err == nil {
		t.Fatal("a directory outside any repository passed")
	}
}

// Anything that was there before is left alone when a creation is refused.
func TestCreateIsolatedLeavesWhatWasThereAlone(t *testing.T) {
	repo := initLocalRepo(t, "a.txt", "x")
	base, _ := HeadSHA(repo)
	root := t.TempDir()
	dir := filepath.Join(root, "workers", "w")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(keep, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CreateIsolated(repo, dir, "amadeus/w", base, filepath.Dir(dir)); err == nil {
		t.Fatal("an existing directory was taken over")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("the existing directory was touched: %v", err)
	}
	if out := gitIn(t, repo, "branch", "--list", "amadeus/w"); out != "" {
		t.Fatalf("a branch was made anyway: %q", out)
	}
	// An existing branch (pointing elsewhere) is left alone too.
	gitIn(t, repo, "branch", "amadeus/b", base)
	if err := CreateIsolated(repo, filepath.Join(root, "workers", "b"), "amadeus/b", base, filepath.Join(root, "workers")); err == nil {
		t.Fatal("an existing branch was taken over")
	}
	if out := gitIn(t, repo, "branch", "--list", "amadeus/b"); out == "" {
		t.Fatal("the existing branch was deleted")
	}
	// A path outside the base is refused before anything happens.
	if err := CreateIsolated(repo, filepath.Join(root, "elsewhere"), "amadeus/e", base, filepath.Join(root, "workers")); err == nil {
		t.Fatal("a path outside the base was accepted")
	}
}

// The undo of a creation takes back only what the call's own worktree record
// proves it made: the worktree through git (no deleting by hand), the branch only
// while it still points at the commit it started on.
func TestRemoveOwnedTakesBackOnlyTheCallsWorktree(t *testing.T) {
	repo := initLocalRepo(t, "a.txt", "x")
	base, _ := HeadSHA(repo)
	root := t.TempDir()
	workers := filepath.Join(root, "workers")
	dir := filepath.Join(workers, "w")
	if err := addWorktree(repo, dir, "amadeus/w", base, true); err != nil {
		t.Fatal(err)
	}
	if err := removeOwned(repo, dir, "amadeus/w", base, workers, true); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if Exists(dir) {
		t.Fatal("the directory survived")
	}
	if out := gitIn(t, repo, "branch", "--list", "amadeus/w"); out != "" {
		t.Fatalf("the branch survived: %q", out)
	}
	if out := gitIn(t, repo, "worktree", "list", "--porcelain"); containsLine(out, dir) {
		t.Fatalf("the worktree record survived: %s", out)
	}
	// A branch that moved on is somebody's work: kept.
	dir2 := filepath.Join(workers, "w2")
	if err := addWorktree(repo, dir2, "amadeus/w2", base, true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, "n.txt"), []byte("n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CommitAll(dir2, "work"); err != nil {
		t.Fatal(err)
	}
	if err := removeOwned(repo, dir2, "amadeus/w2", base, workers, true); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if out := gitIn(t, repo, "branch", "--list", "amadeus/w2"); out == "" {
		t.Fatal("a branch that had moved was deleted")
	}
	// Outside the base nothing is deleted.
	outside := t.TempDir()
	marker := filepath.Join(outside, "x")
	if err := os.WriteFile(marker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := removeOwned(repo, outside, "amadeus/none", base, workers, true); err == nil {
		t.Fatal("a removal outside the base reported success")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("a directory outside the base was removed")
	}
	// A symlink in the place of the directory is not followed.
	target := t.TempDir()
	keep := filepath.Join(target, "keep")
	if err := os.WriteFile(keep, []byte("k"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(workers, "linked")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := removeOwned(repo, link, "amadeus/none", base, workers, false); err == nil {
		t.Fatal("a symlink was accepted as the call's directory")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("the symlink's target was touched")
	}
}

// The undo does not prune the repository: the stale record of some other
// worktree (its directory gone) is not this call's to drop.
func TestFailedCreationDoesNotPruneOtherWorktreeRecords(t *testing.T) {
	repo := initLocalRepo(t, "a.txt", "x")
	base, _ := HeadSHA(repo)
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	workers := filepath.Join(root, "workers")
	other := filepath.Join(workers, "other")
	if err := CreateIsolated(repo, other, "amadeus/other", base, workers); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(other); err != nil { // the record is now stale
		t.Fatal(err)
	}
	err := CreateIsolated(repo, filepath.Join(workers, "w"), "amadeus/w", "0123456789012345678901234567890123456789", workers)
	if err == nil {
		t.Fatal("a missing start commit was accepted")
	}
	if out := gitIn(t, repo, "worktree", "list", "--porcelain"); !containsLine(out, other) {
		t.Fatalf("the other worktree's record was pruned: %s", out)
	}
	if out := gitIn(t, repo, "branch", "--list", "amadeus/other"); out == "" {
		t.Fatal("the other worktree's branch was deleted")
	}
}

// What appears between the check and `git worktree add` (a directory, a branch
// of somebody else) makes the call fail and is left exactly as it is.
func TestCreateIsolatedNeverTakesBackWhatAppearedMeanwhile(t *testing.T) {
	t.Run("directory", func(t *testing.T) {
		repo := initLocalRepo(t, "a.txt", "x")
		base, _ := HeadSHA(repo)
		workers := filepath.Join(t.TempDir(), "workers")
		dir := filepath.Join(workers, "w")
		keep := filepath.Join(dir, "keep.txt")
		beforeAdd = func() {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Error(err)
			}
			if err := os.WriteFile(keep, []byte("theirs"), 0o644); err != nil {
				t.Error(err)
			}
		}
		t.Cleanup(func() { beforeAdd = nil })
		if err := CreateIsolated(repo, dir, "amadeus/w", base, workers); err == nil {
			t.Fatal("a directory that appeared was taken over")
		}
		if got, err := os.ReadFile(keep); err != nil || string(got) != "theirs" {
			t.Fatalf("the directory was touched: %q %v", got, err)
		}
		if out := gitIn(t, repo, "branch", "--list", "amadeus/w"); out != "" {
			t.Fatalf("a branch was left: %q", out)
		}
	})
	t.Run("branch", func(t *testing.T) {
		repo := initLocalRepo(t, "a.txt", "x")
		base, _ := HeadSHA(repo)
		workers := filepath.Join(t.TempDir(), "workers")
		dir := filepath.Join(workers, "w")
		beforeAdd = func() { gitIn(t, repo, "branch", "amadeus/w", base) }
		t.Cleanup(func() { beforeAdd = nil })
		err := CreateIsolated(repo, dir, "amadeus/w", base, workers)
		if err == nil {
			t.Fatal("a branch that appeared was taken over")
		}
		if out := gitIn(t, repo, "branch", "--list", "amadeus/w"); out == "" {
			t.Fatalf("somebody else's branch is not listed: creation said %v; refs now: %q", err, gitIn(t, repo, "for-each-ref"))
		}
	})
}

// A worktree that cannot be taken away (locked here) is an error the caller sees.
func TestRemoveCreatedReportsWhatItCouldNotTakeBack(t *testing.T) {
	repo, dir, branch, base := makeWorker(t)
	gitIn(t, repo, "worktree", "lock", dir)
	err := RemoveCreated(repo, dir, branch, base, filepath.Dir(dir))
	if err == nil {
		t.Fatal("a locked worktree was reported as removed")
	}
	if !Exists(dir) {
		t.Fatal("the locked worktree was deleted by hand")
	}
	gitIn(t, repo, "worktree", "unlock", dir)
	if err := RemoveCreated(repo, dir, branch, base, filepath.Dir(dir)); err != nil {
		t.Fatalf("after the unlock: %v", err)
	}
}

// --- review fixes (H6.2a round 2) ---

// A linked worktree of the same repository standing where the recorded path is
// (here nested in the recorded worktree) is not the worker's own: the worktree's
// root is recorded and compared.
func TestVerifyLinkedRequiresTheRecordedWorktreeRoot(t *testing.T) {
	repo, dir, _, base := makeWorker(t)
	rec := recordOf(t, repo, dir)
	nested := filepath.Join(dir, "nested")
	if err := CreateIsolated(repo, nested, "amadeus/nested", base, dir); err != nil {
		t.Fatal(err)
	}
	bad := rec
	bad.Path = nested
	if err := VerifyLinked(bad); err == nil {
		t.Fatal("another linked worktree of the same repository passed as the worker's own")
	}
	// A directory of the other worktree that is not nested but recorded with
	// someone else's root fails as well.
	other := filepath.Join(filepath.Dir(dir), "w-other")
	if err := CreateIsolated(repo, other, "amadeus/other", base, filepath.Dir(dir)); err != nil {
		t.Fatal(err)
	}
	bad.Path = other
	if err := VerifyLinked(bad); err == nil {
		t.Fatal("a sibling worktree passed")
	}
	if err := VerifyLinked(rec); err != nil {
		t.Fatalf("the real one: %v", err)
	}
	empty := rec
	empty.Root = ""
	if err := VerifyLinked(empty); err == nil {
		t.Fatal("a record without a root passed")
	}
}

// The source repository may itself be a linked worktree: its .git is a file, the
// common directory comes from git.
func TestIdentityAndVerifyWorkWhenTheSourceIsALinkedWorktree(t *testing.T) {
	repo, parent, _, base := makeWorker(t)
	worker := filepath.Join(filepath.Dir(parent), "child")
	if err := CreateIsolated(parent, worker, "amadeus/child", base, filepath.Dir(parent)); err != nil {
		t.Fatal(err)
	}
	root, common, err := Identity(worker, parent)
	if err != nil {
		t.Fatal(err)
	}
	wantCommon, _ := filepath.EvalSymlinks(filepath.Join(repo, ".git"))
	if common != wantCommon || root != worker {
		t.Fatalf("identity = %q %q, want %q %q", root, common, worker, wantCommon)
	}
	if err := VerifyLinked(Recorded{Path: worker, Root: root, RepoDir: parent, CommonDir: common}); err != nil {
		t.Fatalf("a worktree made from a linked worktree: %v", err)
	}
}

func containsLine(out, path string) bool {
	for _, line := range splitLines(out) {
		if line == "worktree "+path {
			return true
		}
	}
	return false
}

func splitLines(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == '\n' {
			out = append(out, cur)
			cur = ""
			continue
		}
		cur += string(r)
	}
	return append(out, cur)
}

// A failed add (here: a commit that does not exist) leaves nothing behind.
func TestCreateIsolatedFailureLeavesNothing(t *testing.T) {
	repo := initLocalRepo(t, "a.txt", "x")
	root := t.TempDir()
	dir := filepath.Join(root, "workers", "w")
	err := CreateIsolated(repo, dir, "amadeus/w", "0123456789012345678901234567890123456789", filepath.Dir(dir))
	if err == nil {
		t.Fatal("a missing start commit was accepted")
	}
	if Exists(dir) {
		t.Fatal("a directory was left")
	}
	if out := gitIn(t, repo, "branch", "--list", "amadeus/w"); out != "" {
		t.Fatalf("a branch was left: %q", out)
	}
}

func TestCurrentBranchAndTip(t *testing.T) {
	repo, dir, branch, base := makeWorker(t)
	if got, err := CurrentBranch(dir); err != nil || got != branch {
		t.Fatalf("branch = %q %v", got, err)
	}
	if tip, err := BranchTip(repo, branch); err != nil || tip != base {
		t.Fatalf("tip = %q %v", tip, err)
	}
	gitIn(t, dir, "checkout", "-q", "--detach")
	if got, err := CurrentBranch(dir); err != nil || got != "" {
		t.Fatalf("detached = %q %v, want empty", got, err)
	}
}

// The inherited GIT_TERMINAL_PROMPT is replaced, not joined by a second entry.
func TestSafeGitHasOneTerminalPromptEntry(t *testing.T) {
	t.Setenv("GIT_TERMINAL_PROMPT", "1")
	cmd, cancel := safeGit("status")
	defer cancel()
	var seen []string
	for _, kv := range cmd.Env {
		if strings.HasPrefix(kv, "GIT_TERMINAL_PROMPT=") {
			seen = append(seen, kv)
		}
	}
	if len(seen) != 1 || seen[0] != "GIT_TERMINAL_PROMPT=0" {
		t.Fatalf("GIT_TERMINAL_PROMPT entries = %v, want exactly [GIT_TERMINAL_PROMPT=0]", seen)
	}
}

// The directory deleted by hand: the worktree record and the branch still go.
func TestRemoveCreatedWhenTheDirectoryIsAlreadyGone(t *testing.T) {
	repo, dir, branch, base := makeWorker(t)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := RemoveCreated(repo, dir, branch, base, filepath.Dir(dir)); err != nil {
		t.Fatalf("RemoveCreated: %v", err)
	}
	if out := gitIn(t, repo, "worktree", "list", "--porcelain"); containsLine(out, dir) {
		t.Fatalf("the record survived: %s", out)
	}
	if out := gitIn(t, repo, "branch", "--list", branch); out != "" {
		t.Fatalf("the branch survived: %q", out)
	}
}

// A path that now holds a worktree on ANOTHER branch is not the call's: neither
// rollback nor startup recovery may remove it (its uncommitted files would go).
func TestRemoveOwnedLeavesAnotherBranchsWorktreeAtThePath(t *testing.T) {
	repo := initLocalRepo(t, "a.txt", "x")
	base, _ := HeadSHA(repo)
	workers := filepath.Join(t.TempDir(), "workers")
	dir := filepath.Join(workers, "w")
	if err := addWorktree(repo, dir, "someone/else", base, true); err != nil {
		t.Fatal(err)
	}
	unsaved := filepath.Join(dir, "unsaved.txt")
	if err := os.WriteFile(unsaved, []byte("work"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := removeOwned(repo, dir, "amadeus/w", base, workers, true); err == nil {
		t.Fatal("a worktree on another branch was taken for the call's own")
	}
	if _, err := os.Stat(unsaved); err != nil {
		t.Fatal("another worktree's uncommitted file was removed")
	}
	if out := gitIn(t, repo, "branch", "--list", "someone/else"); out == "" {
		t.Fatal("the other branch was deleted")
	}
}
