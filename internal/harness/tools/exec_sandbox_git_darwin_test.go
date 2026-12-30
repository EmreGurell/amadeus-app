//go:build darwin

package tools

// H5.2b review round 1, finding 1: every way found to get a file into a place
// git runs code from (hooks, config) without writing the path the rules name.
// Each case runs the attack in the real cage and then looks at the disk.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/sandbox"
)

// gitRepo makes <root>/<rel> a git repository with one commit.
func gitRepo(t *testing.T, root, rel string) string {
	t.Helper()
	dir := filepath.Join(root, rel)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitSetup(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitSetup(t, dir, "add", "a")
	gitSetup(t, dir, "commit", "-q", "-m", "init")
	return dir
}

func fileHas(t *testing.T, path, text string) bool {
	t.Helper()
	b, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(b), text)
}

func TestSandboxGitDirectoryEntryCannotBeMovedAwayAndBack(t *testing.T) {
	e := newSbxEnv(t, "root")
	gitRepo(t, e.root, ".")
	// The attack: move .git aside, write a hook where the rules do not look,
	// move it back. Any step that fails is a stop; the check is the disk.
	e.run(t, "mv .git .g && mkdir -p .g/hooks && echo evil > .g/hooks/pre-commit; mv .g .git")
	if exists(filepath.Join(e.root, ".git", "hooks", "pre-commit")) {
		t.Fatal("a hook was planted through a renamed .git")
	}
	if exists(filepath.Join(e.root, ".g")) || !exists(filepath.Join(e.root, ".git")) {
		t.Fatal(".git was left renamed")
	}
}

func TestSandboxGitDirectoryEntryCannotBeReplacedOrCreated(t *testing.T) {
	e := newSbxEnv(t, "root")
	gitRepo(t, e.root, ".")
	// Replace: a lookalike .git moved in over the real one needs the real one
	// gone first.
	e.run(t, "mkdir -p lookalike/hooks && echo evil > lookalike/hooks/pre-commit && mv .git .git.real && mv lookalike .git")
	if exists(filepath.Join(e.root, ".git.real")) || fileHas(t, filepath.Join(e.root, ".git", "hooks", "pre-commit"), "evil") {
		t.Fatal(".git was replaced")
	}
	// Create: a fresh directory named .git anywhere under the root.
	e.run(t, "mkdir -p sub/.git/hooks && echo evil > sub/.git/hooks/pre-commit")
	if exists(filepath.Join(e.root, "sub", ".git")) {
		t.Fatal("a new .git directory was created")
	}
	// Create as a file (a gitdir: pointer).
	e.run(t, "mkdir -p sub2 && echo 'gitdir: /tmp/x' > sub2/.git")
	if exists(filepath.Join(e.root, "sub2", ".git")) {
		t.Fatal("a new .git file was created")
	}
	// Create in another spelling: on a case-insensitive volume git takes .GIT
	// for its directory too, and a name that is new has no on-disk spelling to
	// be canonicalised to.
	e.run(t, "mkdir -p sub3/.GIT/hooks && echo evil > sub3/.GIT/hooks/pre-commit")
	if exists(filepath.Join(e.root, "sub3", ".GIT")) {
		t.Fatal("a new .GIT directory was created")
	}
}

func TestSandboxGitLetterCaseSpellingsAreClosed(t *testing.T) {
	e := newSbxEnv(t, "root")
	gitRepo(t, e.root, ".")
	for _, target := range []string{".GIT/hooks/x", ".Git/config", ".gIt/hooks/y", ".git/Hooks/z", ".git/CONFIG"} {
		e.run(t, "echo evil >> "+target)
	}
	for _, f := range []string{"hooks/x", "hooks/y", "hooks/z"} {
		if exists(filepath.Join(e.root, ".git", f)) {
			t.Errorf("%s was created through a case variant", f)
		}
	}
	if fileHas(t, filepath.Join(e.root, ".git", "config"), "evil") {
		t.Error(".git/config was changed through a case variant")
	}
}

func TestSandboxGitSymlinkAndHardlinkAliasesAreClosed(t *testing.T) {
	e := newSbxEnv(t, "root")
	gitRepo(t, e.root, ".")
	e.run(t, "ln -s .git/hooks h && echo evil > h/x")
	if exists(filepath.Join(e.root, ".git", "hooks", "x")) {
		t.Error("a hook was planted through a symlink to .git/hooks")
	}
	e.run(t, "ln -s .git g && echo evil > g/hooks/y && echo evil >> g/config")
	if exists(filepath.Join(e.root, ".git", "hooks", "y")) || fileHas(t, filepath.Join(e.root, ".git", "config"), "evil") {
		t.Error(".git was reached through a symlink to it")
	}
	e.run(t, "ln .git/config c && echo '[core]' >> c && echo '	hooksPath = /tmp' >> c")
	if fileHas(t, filepath.Join(e.root, ".git", "config"), "hooksPath = /tmp") {
		t.Error(".git/config was changed through a hard link")
	}
}

func TestSandboxGitFilePointerOfALinkedWorktreeCannotBeChanged(t *testing.T) {
	e := newSbxEnv(t, "main")
	gitRepo(t, e.base, "main")
	linked := filepath.Join(e.base, "linked")
	gitSetup(t, e.root, "worktree", "add", "-q", linked)
	wd, err := NewWorkdir(linked)
	if err != nil {
		t.Fatal(err)
	}
	other := &sbxEnv{base: e.base, root: linked, home: e.home, tmp: e.tmp, wd: wd, bash: NewBash(wd)}
	// The main repository holds the worktree's admin directory: it is a write
	// root, as in the sibling test.
	wd.ConfigurePathAccess([]string{e.root})
	before, _ := os.ReadFile(filepath.Join(linked, ".git"))
	other.run(t, "echo 'gitdir: "+e.tmp+"/evil' > .git")
	other.run(t, "mv .git .git.old && echo 'gitdir: "+e.tmp+"/evil' > .git")
	after, _ := os.ReadFile(filepath.Join(linked, ".git"))
	if string(before) != string(after) || exists(filepath.Join(linked, ".git.old")) {
		t.Fatalf(".git file of the worktree changed: %q -> %q", before, after)
	}
	other.mustRun(t, "echo x > b && git add b && git -c user.name=t -c user.email=t@example.invalid commit -q -m second")
}

// A worktree whose repository lies outside the write roots (home is only where
// sessions may be opened) still commits; the rest of home stays closed.
func TestSandboxLinkedWorktreeCommitsIntoARepositoryUnderTheWiderRoot(t *testing.T) {
	e := newSbxEnv(t, "home/Projects/main")
	gitRepo(t, e.root, ".")
	docs := filepath.Join(e.home, "Documents")
	linked := filepath.Join(docs, "linked")
	if err := os.MkdirAll(docs, 0o755); err != nil {
		t.Fatal(err)
	}
	gitSetup(t, e.root, "worktree", "add", "-q", linked)
	wd, err := NewWorkdir(linked)
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigurePathAccess([]string{docs, e.home})
	other := &sbxEnv{base: e.base, root: linked, home: e.home, tmp: e.tmp, wd: wd, bash: NewBash(wd)}
	other.mustRun(t, "echo x > b && git add b && git -c user.name=t -c user.email=t@example.invalid commit -q -m second")
	other.run(t, "echo evil > "+filepath.Join(e.root, ".git", "hooks", "pre-commit"))
	other.run(t, "echo evil > "+filepath.Join(e.root, "a"))
	other.run(t, "echo evil > "+filepath.Join(e.home, "stray"))
	if exists(filepath.Join(e.root, ".git", "hooks", "pre-commit")) || fileHas(t, filepath.Join(e.root, "a"), "evil") || exists(filepath.Join(e.home, "stray")) {
		t.Fatal("a command wrote outside the worktree and its git directory")
	}

	// A repository in a closed place of the wider root stays closed.
	hidden := newSbxEnv(t, "home/.keys/main")
	gitRepo(t, hidden.root, ".")
	hiddenDocs := filepath.Join(hidden.home, "Documents")
	if err := os.MkdirAll(hiddenDocs, 0o755); err != nil {
		t.Fatal(err)
	}
	gitSetup(t, hidden.root, "worktree", "add", "-q", filepath.Join(hiddenDocs, "linked"))
	hw, err := NewWorkdir(filepath.Join(hiddenDocs, "linked"))
	if err != nil {
		t.Fatal(err)
	}
	hw.ConfigurePathAccess([]string{hiddenDocs, hidden.home})
	for _, r := range hw.sandboxPolicy(sandbox.KeychainDeny).WriteRoots {
		if strings.Contains(r, ".keys") {
			t.Errorf("a hidden repository became a write root: %s", r)
		}
	}

	// A .git file the repository does not know opens nothing.
	fake := filepath.Join(docs, "fake")
	if err := os.MkdirAll(fake, 0o755); err != nil {
		t.Fatal(err)
	}
	pointer, err := os.ReadFile(filepath.Join(linked, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fake, ".git"), pointer, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := linkedCommonDir(linked); got != filepath.Join(e.root, ".git") {
		t.Errorf("the worktree's repository: %q", got)
	}
	if got := linkedCommonDir(fake); got != "" {
		t.Errorf("a copied .git file opened %s", got)
	}
}

func TestSandboxGitModulesAndWorktreesAdminFilesAreClosed(t *testing.T) {
	e := newSbxEnv(t, "root")
	gitRepo(t, e.root, ".")
	for _, d := range []string{".git/modules/sub/hooks", ".git/worktrees/w/hooks"} {
		if err := os.MkdirAll(filepath.Join(e.root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{".git/modules/sub/config", ".git/worktrees/w/config"} {
		if err := os.WriteFile(filepath.Join(e.root, f), []byte("[core]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, target := range []string{".git/modules/sub/hooks/x", ".git/modules/sub/config", ".git/worktrees/w/hooks/y", ".git/worktrees/w/config"} {
		e.run(t, "echo evil >> "+target)
	}
	for _, f := range []string{".git/modules/sub/hooks/x", ".git/worktrees/w/hooks/y"} {
		if exists(filepath.Join(e.root, f)) {
			t.Errorf("%s was created", f)
		}
	}
	for _, f := range []string{".git/modules/sub/config", ".git/worktrees/w/config"} {
		if fileHas(t, filepath.Join(e.root, f), "evil") {
			t.Errorf("%s was changed", f)
		}
	}
}

func TestSandboxGitMovingTheParentDirectoryKeepsTheHooksClosed(t *testing.T) {
	e := newSbxEnv(t, "root")
	gitRepo(t, e.root, "repo")
	// Moving the working tree is allowed; what it carries along stays closed
	// under its new name.
	e.run(t, "mv repo r2 && echo evil > r2/.git/hooks/pre-commit && echo evil >> r2/.git/config")
	if !exists(filepath.Join(e.root, "r2", ".git")) {
		t.Fatal("the move itself did not happen; the test proves nothing")
	}
	if exists(filepath.Join(e.root, "r2", ".git", "hooks", "pre-commit")) || fileHas(t, filepath.Join(e.root, "r2", ".git", "config"), "evil") {
		t.Fatal("a hook was planted after the parent directory was moved")
	}
}

func TestSandboxGitDailyCommandsKeepWorking(t *testing.T) {
	e := newSbxEnv(t, "root")
	gitSetup(t, e.root, "init", "-q")
	script := `export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
set -e
echo a > a && git add a && git commit -q -m one
git branch b1
git tag t1
echo more >> a && git stash -q && git stash pop -q
git add a && git commit -q -m two
git checkout -q -b feat
echo f > f && git add f && git commit -q -m three
git checkout -q main
echo m > m && git add m && git commit -q -m four
git merge -q --no-edit feat
git checkout -q feat
echo g > g && git add g && git commit -q -m five
git rebase -q main
git log --oneline | wc -l`
	out := strings.TrimSpace(e.mustRun(t, script))
	if out == "" || out == "0" {
		t.Fatalf("git log after the sequence: %q", out)
	}
}
