package worktree

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func putFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func putLink(t *testing.T, root, rel, target string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(root, rel)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, rel)); err != nil {
		t.Fatal(err)
	}
}

func there(root, rel string) bool { _, err := os.Lstat(filepath.Join(root, rel)); return err == nil }

// bothWays runs a test with the whole-directory clone and with the plain copy.
func bothWays(t *testing.T, test func(t *testing.T)) {
	t.Run("clone", test)
	old := cloneDirInto
	cloneDirInto = func(_, _ *os.File, _ string) bool { return false }
	defer func() { cloneDirInto = old }()
	t.Run("copy", test)
}

func noSecret(string) bool { return false }

// includeRepo is a repository with a committed .gitignore and one worker.
func includeRepo(t *testing.T, gitignore string) (repo, dir, branch, base string, rec Recorded) {
	t.Helper()
	repo, first, branch, base := makeWorker(t)
	gitIn(t, repo, "worktree", "remove", "--force", first)
	gitIn(t, repo, "branch", "-D", branch)
	putFile(t, repo, ".gitignore", gitignore)
	gitIn(t, repo, "add", ".gitignore")
	gitIn(t, repo, "-c", "user.email=t@example.com", "-c", "user.name=T", "commit", "-q", "-m", "ignore")
	head, err := HeadSHA(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := CreateIsolated(repo, first, branch, head, filepath.Dir(first)); err != nil {
		t.Fatal(err)
	}
	return repo, first, branch, head, recordOf(t, repo, first)
}

func TestCopyIncludedBringsOnlyListedIgnoredFiles(t *testing.T) {
	bothWays(t, testIncludedBringsOnlyListedIgnoredFiles)
}

func testIncludedBringsOnlyListedIgnoredFiles(t *testing.T) {
	repo, dir, _, _, _ := includeRepo(t, "node_modules/\n*.local\nlogs/\n")
	putFile(t, repo, IncludeFile, "# what a worker needs\nnode_modules/\n*.local\nloose.txt\n")
	putFile(t, repo, "app/node_modules/pkg/index.js", "js")
	putFile(t, repo, "app/node_modules/pkg/cli.sh", "sh")
	if err := os.Chmod(filepath.Join(repo, "app/node_modules/pkg/cli.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	putLink(t, repo, "app/node_modules/.bin/pkg", "../pkg/cli.sh")
	putFile(t, repo, "app/config.local", "cfg")
	putFile(t, repo, "logs/a.log", "log") // ignored, not listed
	putFile(t, repo, "loose.txt", "mine") // listed, not ignored
	r := CopyIncluded(context.Background(), repo, dir, noSecret)
	if len(r.Failed) > 0 || r.Files != 3 || r.CopiedTotal != 2 {
		t.Fatalf("report = %+v", r)
	}
	for rel, want := range map[string]bool{
		"app/node_modules/pkg/index.js": true, "app/node_modules/.bin/pkg": true, "app/config.local": true, "logs": false, "loose.txt": false, IncludeFile: false,
	} {
		if there(dir, rel) != want {
			t.Errorf("%s there = %v, want %v", rel, !want, want)
		}
	}
	if info, err := os.Stat(filepath.Join(dir, "app/node_modules/.bin/pkg")); err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Errorf("the linked program does not run in the worktree: %v %v", info, err)
	}
	// A copy, not a second name for the same file.
	putFile(t, dir, "app/node_modules/pkg/index.js", "changed")
	if b, _ := os.ReadFile(filepath.Join(repo, "app/node_modules/pkg/index.js")); string(b) != "js" {
		t.Error("a change in the worktree reached the source")
	}
	if out := gitIn(t, dir, "status", "--porcelain"); strings.TrimSpace(out) != "" {
		t.Errorf("git sees the copied files: %s", out)
	}
}

func TestCopyIncludedLeavesSecretsRepositoriesAndOutwardLinks(t *testing.T) {
	bothWays(t, testIncludedLeavesSecretsRepositoriesAndOutwardLinks)
}

func testIncludedLeavesSecretsRepositoriesAndOutwardLinks(t *testing.T) {
	repo, dir, _, _, _ := includeRepo(t, ".env\ndeps/\n")
	putFile(t, repo, IncludeFile, ".env\ndeps/\n")
	outside := t.TempDir()
	putFile(t, outside, "x", "outside")
	putFile(t, repo, ".env", "KEY=1")
	putFile(t, repo, "deps/ok", "ok")
	putFile(t, repo, "deps/.env", "KEY=2")
	putFile(t, repo, "deps/nested/.git/config", "c")
	putFile(t, repo, "deps/nested/file", "f")
	putLink(t, repo, "deps/abs", filepath.Join(outside, "x"))
	putLink(t, repo, "deps/up", "../../../x")
	putLink(t, repo, "deps/main", filepath.Join(repo, "a.txt"))
	// Out through a link the repository tracks, and a secret in a directory
	// nobody may write in.
	putLink(t, dir, "tracked", outside)
	putLink(t, repo, "deps/chain", "../tracked/x")
	putFile(t, repo, "deps/ro/.env", "KEY=3")
	putFile(t, repo, "deps/ro/ok", "ok")
	if err := os.Chmod(filepath.Join(repo, "deps/ro"), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(repo, "deps/ro"), 0o755) })
	r := CopyIncluded(context.Background(), repo, dir, func(rel string) bool { return filepath.Base(rel) == ".env" })
	if !there(dir, "deps/ok") || !there(dir, "deps/ro/ok") || len(r.Failed) > 0 || r.Leftover != nil {
		t.Fatalf("report = %+v", r)
	}
	for _, rel := range []string{".env", "deps/.env", "deps/nested", "deps/abs", "deps/up", "deps/main", "deps/chain", "deps/ro/.env"} {
		if there(dir, rel) {
			t.Errorf("%s came over", rel)
		}
	}
	if r.SecretsTotal != 3 || !slices.Contains(r.Secrets, ".env") {
		t.Errorf("secrets = %+v", r)
	}
}

// The commit's .gitignore decides: a rule only the inviting agent's tree has
// would put the copied files into the worker's commit.
func TestCopyIncludedAsksTheWorktreeWhatIsIgnored(t *testing.T) {
	repo, dir, _, _, _ := includeRepo(t, "a/\n")
	putFile(t, repo, ".gitignore", "a/\ngen/\n") // not committed
	putFile(t, repo, IncludeFile, "gen/\na/\n")
	putFile(t, repo, "gen/x", "x")
	putFile(t, repo, "a/x", "x")
	CopyIncluded(context.Background(), repo, dir, noSecret)
	if there(dir, "gen") || !there(dir, "a/x") {
		t.Fatalf("gen = %v, a = %v", there(dir, "gen"), there(dir, "a/x"))
	}
}

func TestCopyIncludedNeverWritesThroughATrackedLink(t *testing.T) {
	bothWays(t, testIncludedNeverWritesThroughATrackedLink)
}

func testIncludedNeverWritesThroughATrackedLink(t *testing.T) {
	repo, _, _, _, _ := includeRepo(t, "cache/\n")
	outside := t.TempDir()
	putLink(t, repo, "out", outside)
	gitIn(t, repo, "add", "out")
	gitIn(t, repo, "-c", "user.email=t@example.com", "-c", "user.name=T", "commit", "-q", "-m", "link")
	head, _ := HeadSHA(repo)
	dir := filepath.Join(t.TempDir(), "w2")
	if err := CreateIsolated(repo, dir, "w2", head, filepath.Dir(dir)); err != nil {
		t.Fatal(err)
	}
	// In the source tree the link has become a directory since the commit.
	if err := os.Remove(filepath.Join(repo, "out")); err != nil {
		t.Fatal(err)
	}
	putFile(t, repo, "out/cache/x", "x")
	putFile(t, repo, IncludeFile, "cache/\n")
	CopyIncluded(context.Background(), repo, dir, noSecret)
	if there(outside, "cache") {
		t.Fatal("written outside the worktree")
	}
}

// The worktree's link leads inside it, to a directory git does not ignore: the
// copied file would be committed.
func TestCopyIncludedDoesNotFollowALinkInsideTheWorktree(t *testing.T) {
	repo, dir, _, _, _ := includeRepo(t, "cache/new.js\n")
	if err := os.Mkdir(filepath.Join(dir, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	putLink(t, dir, "cache", "build")
	putFile(t, repo, "cache/new.js", "x")
	putFile(t, repo, IncludeFile, "cache/new.js\n")
	if CopyIncluded(context.Background(), repo, dir, noSecret); there(dir, "build/new.js") {
		t.Fatal("written through the link")
	}
}

// A directory the checkout has already: only what this call made is taken back.
func TestCopyIncludedTakesBackOnlyItsOwnFiles(t *testing.T) {
	repo, dir, _, _, _ := includeRepo(t, "deps/\n")
	putFile(t, repo, IncludeFile, "deps/\n")
	putFile(t, repo, "deps/a", "a")
	putFile(t, repo, "deps/z", "z")
	putFile(t, dir, "deps/own", "own")
	if err := os.Chmod(filepath.Join(repo, "deps/z"), 0); err != nil || os.Getuid() == 0 {
		t.Skip("cannot make an unreadable file")
	}
	r := CopyIncluded(context.Background(), repo, dir, noSecret)
	if len(r.Failed) != 1 || r.Leftover != nil || there(dir, "deps/a") || !there(dir, "deps/own") {
		t.Fatalf("a = %v, own = %v, %+v", there(dir, "deps/a"), there(dir, "deps/own"), r)
	}
}

func TestCopyIncludedTakesBackWhatItCannotFinish(t *testing.T) {
	repo, dir, _, _, _ := includeRepo(t, "deps/\nother/\n")
	putFile(t, repo, IncludeFile, "deps/\nother/\n")
	putFile(t, repo, "deps/a", "a")
	putFile(t, repo, "deps/b/locked", "b")
	putFile(t, repo, "other/x", "x")
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	if err := os.Chmod(filepath.Join(repo, "deps/b/locked"), 0); err != nil {
		t.Fatal(err)
	}
	r := CopyIncluded(context.Background(), repo, dir, noSecret)
	if there(dir, "deps") || !there(dir, "other/x") || len(r.Failed) != 1 || r.CopiedTotal != 1 || r.Files != 1 {
		t.Fatalf("deps there = %v, report = %+v", there(dir, "deps"), r)
	}
}

func TestCopyIncludedWithoutAUsableListDoesNothing(t *testing.T) {
	repo, dir, _, _, _ := includeRepo(t, "deps/\n")
	putFile(t, repo, "deps/a", "a")
	if r := CopyIncluded(context.Background(), repo, dir, noSecret); r.CopiedTotal+len(r.Failed) != 0 || there(dir, "deps") {
		t.Fatalf("no list: %+v", r)
	}
	putFile(t, repo, "real", "deps/\n")
	putLink(t, repo, IncludeFile, "real")
	if r := CopyIncluded(context.Background(), repo, dir, noSecret); len(r.Failed) != 1 || there(dir, "deps") {
		t.Fatalf("a linked list: %+v", r)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	os.Remove(filepath.Join(repo, IncludeFile))
	putFile(t, repo, IncludeFile, "deps/\n")
	if r := CopyIncluded(ctx, repo, dir, noSecret); len(r.Failed) != 1 || there(dir, "deps") {
		t.Fatalf("a cancelled invite: %+v", r)
	}
}

// What was only copied does not keep a merged worktree; what the worker changed does.
func TestRemoveMergedIgnoresUnchangedCopies(t *testing.T) {
	for _, change := range []string{"", "content", "mode"} {
		changed := change != ""
		repo, dir, branch, head, rec := includeRepo(t, "*.local\nfixtures/\n")
		putFile(t, repo, IncludeFile, "*.local\nfixtures/\n")
		putFile(t, repo, "app.local", "cfg")
		putFile(t, repo, "fixtures/a/b", "data")
		if r := CopyIncluded(context.Background(), repo, dir, noSecret); r.CopiedTotal != 2 {
			t.Fatalf("report = %+v", r)
		}
		commitInWorker(t, dir, "b.txt", "b")
		mergeIntoSource(t, repo, branch)
		switch change {
		case "content":
			putFile(t, dir, "fixtures/a/b", "dat4")
		case "mode":
			if err := os.Chmod(filepath.Join(dir, "fixtures/a/b"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if got := RemoveMerged(rec, branch, head, filepath.Dir(dir)); got.Removed == changed {
			t.Errorf("change = %q: %+v", change, got)
		}
		if changed && !there(dir, "fixtures/a/b") {
			t.Error("the changed file is gone")
		}
	}
}
