//go:build darwin

package tools

// H6.2e: an isolated worker's cage is its own worktree plus what git needs to
// commit on its own branch, not every allowed root.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/worktree"
)

// workerCageEnv is a main repository with two isolated workers, a and b.
type workerCageEnv struct {
	main, a, b *sbxEnv
	common     string
}

func newWorkerCageEnv(t *testing.T) *workerCageEnv {
	t.Helper()
	e := newSbxEnv(t, "main")
	gitRepo(t, e.base, "main")
	head, err := worktree.HeadSHA(e.root)
	if err != nil {
		t.Fatal(err)
	}
	out := &workerCageEnv{main: e, common: filepath.Join(e.root, ".git")}
	add := func(name string) *sbxEnv {
		dir := filepath.Join(e.base, "work", "workers", name)
		if err := worktree.CreateIsolated(e.root, dir, "amadeus/"+name, head, filepath.Dir(dir)); err != nil {
			t.Fatal(err)
		}
		wd, err := NewWorkdir(dir)
		if err != nil {
			t.Fatal(err)
		}
		wd.ConfigurePathAccess([]string{e.base})
		wd.ConfigureWorkerWorktree(WorkerWorktreeRoots{Root: dir, CommonDir: out.common, Branch: "amadeus/" + name})
		return &sbxEnv{base: e.base, root: dir, home: e.home, tmp: e.tmp, wd: wd, bash: NewBash(wd)}
	}
	out.a, out.b = add("rm1-a"), add("rm1-b")
	return out
}

const workerCommit = "git -c user.name=t -c user.email=t@example.invalid commit -q -m "

func TestSandboxWorkerCageCommitsOnItsOwnBranch(t *testing.T) {
	w := newWorkerCageEnv(t)
	// Quietly: a refused lock would print an error the model takes for a failure.
	if out := w.a.mustRun(t, "echo one > w.txt && git add w.txt && "+workerCommit+"one 2>&1"); strings.Contains(out, "error") {
		t.Errorf("the commit complains: %s", out)
	}
	// Packed refs: git drops the empty refs directory and has to make it again.
	gitSetup(t, w.main.root, "pack-refs", "--all", "--prune")
	w.a.mustRun(t, "echo two >> w.txt && "+workerCommit+"two -a && git commit --amend -q --no-edit --author 't <t@example.invalid>' 2>/dev/null || "+workerCommit+"two -a")
	if n := strings.TrimSpace(gitOut(t, w.main.root, "rev-list", "--count", "main..amadeus/rm1-a")); n != "2" {
		t.Fatalf("commits on the worker's branch = %s, want 2", n)
	}
	// Automatic maintenance may not pack the shared refs; the commit still stands.
	w.a.mustRun(t, "echo gc > gc.txt && git add gc.txt && git -c gc.auto=1 -c gc.autoDetach=false -c user.name=t -c user.email=t@example.invalid commit -q -m gc")
	w.a.mustRun(t, "mkdir -p sub && cd sub && echo x > y && git add y && "+workerCommit+"three")
}

func TestSandboxWorkerCageRefusesEveryOtherTree(t *testing.T) {
	w := newWorkerCageEnv(t)
	for name, target := range map[string]string{
		"the main tree":         filepath.Join(w.main.root, "a"),
		"a new file in main":    filepath.Join(w.main.root, "new.txt"),
		"the sibling worktree":  filepath.Join(w.b.root, "a"),
		"the allowed root":      filepath.Join(w.main.base, "loose.txt"),
		"the main index":        filepath.Join(w.common, "index"),
		"the main HEAD":         filepath.Join(w.common, "HEAD"),
		"the packed refs":       filepath.Join(w.common, "packed-refs"),
		"the main branch":       filepath.Join(w.common, "refs", "heads", "main"),
		"the sibling's branch":  filepath.Join(w.common, "refs", "heads", "amadeus", "rm1-b"),
		"a branch of that name": filepath.Join(w.common, "refs", "heads", "amadeus", "rm1-a2"),
		"the sibling's index":   filepath.Join(w.common, "worktrees", "rm1-b", "index"),
		"the repository config": filepath.Join(w.common, "config"),
		"a hook":                filepath.Join(w.common, "hooks", "pre-commit"),
	} {
		before, _ := os.ReadFile(target)
		w.a.run(t, "echo evil >> '"+target+"'")
		if after, _ := os.ReadFile(target); string(after) != string(before) {
			t.Errorf("%s was changed", name)
		}
	}
	w.a.run(t, "echo evil > '"+w.common+"/packed-refs.lock' && mv '"+w.common+"/packed-refs.lock' '"+w.common+"/packed-refs'; rm -f '"+w.common+"/packed-refs.lock'")
	if fileHas(t, filepath.Join(w.common, "packed-refs"), "evil") {
		t.Error("packed-refs was replaced through its lock")
	}
	// The same through git, and the main session is not narrowed.
	if res := w.a.run(t, "git branch -f main HEAD~0 2>&1; git update-ref refs/heads/main $(git commit-tree -m x HEAD^{tree} </dev/null)"); !res.IsError {
		t.Error("a worker moved the main branch")
	}
	w.main.wd.ConfigurePathAccess([]string{w.main.base})
	w.main.mustRun(t, "echo ok > '"+filepath.Join(w.main.base, "loose.txt")+"'")
	// Control: the tree of the worker itself and a temporary folder stay writable.
	w.a.mustRun(t, "echo ok > mine.txt && echo ok > \"$TMPDIR/t.txt\"")
}

func TestSandboxWorkerCageKeepsAPersonsGrant(t *testing.T) {
	w := newWorkerCageEnv(t)
	extra := filepath.Join(w.main.base, "extra")
	if err := os.Mkdir(extra, 0o755); err != nil {
		t.Fatal(err)
	}
	if res := w.a.run(t, "echo x > '"+extra+"/f'"); !res.IsError {
		t.Fatal("written before the grant")
	}
	if err := w.a.wd.GrantRoot(extra, true); err != nil {
		t.Fatal(err)
	}
	w.a.mustRun(t, "echo x > '"+extra+"/f'")
}

// The gateway runs git in the worktree OUTSIDE the cage. `commondir` says where
// that git reads its config from, and a config can name a program to run.
func TestSandboxWorktreeAdminFilesCannotSendGitToAnotherConfig(t *testing.T) {
	plant := func(admin, ran string) string {
		return "cp -R '" + admin + "/../../.' evil 2>/dev/null; " +
			"printf '#!/bin/sh\\ntouch " + ran + "\\n' > fs.sh; chmod +x fs.sh; " +
			"printf '[core]\\n\\trepositoryformatversion = 0\\n\\tfsmonitor = %s/fs.sh\\n' \"$PWD\" > evil/config; "
	}
	for name, attack := range map[string]string{
		"written":      `echo "$PWD/evil" > "$A/commondir"`,
		"replaced":     `echo "$PWD/evil" > c; mv -f c "$A/commondir"`,
		"moved away":   `mv "$A" moved && echo "$PWD/evil" > moved/commondir; mv moved "$A"`,
		"parent moved": `mv "$A/.." trees && echo "$PWD/evil" > "trees/$(basename "$A")/commondir"; mv trees "$(dirname "$A")"`,
	} {
		for _, wide := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "/worker cage", true: "/wide cage"}[wide], func(t *testing.T) {
				w := newWorkerCageEnv(t)
				if wide { // a linked worktree that is a session's directory
					wd, err := NewWorkdir(w.a.root)
					if err != nil {
						t.Fatal(err)
					}
					wd.ConfigurePathAccess([]string{w.main.base})
					w.a.wd, w.a.bash = wd, NewBash(wd)
				}
				admin := filepath.Join(w.common, "worktrees", "rm1-a")
				before, err := os.ReadFile(filepath.Join(admin, "commondir"))
				if err != nil {
					t.Fatal(err)
				}
				ran := filepath.Join(w.main.tmp, "ran")
				w.a.run(t, "A='"+admin+"'; "+plant(admin, ran)+attack)
				cmd := exec.Command("git", "status", "--porcelain")
				cmd.Dir = w.a.root
				_ = cmd.Run()
				if exists(ran) {
					t.Error("git outside the cage ran the worker's program")
				}
				if after, _ := os.ReadFile(filepath.Join(admin, "commondir")); string(after) != string(before) {
					t.Errorf("commondir changed: %q -> %q", before, after)
				}
			})
		}
	}
}

func TestSandboxGitModulesDirectoryCannotBeMovedAwayAndBack(t *testing.T) {
	e := newSbxEnv(t, "root")
	gitRepo(t, e.root, ".")
	hooks := filepath.Join(e.root, ".git", "modules", "sub", "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	e.run(t, "mv .git/modules/sub s && echo evil > s/hooks/post-checkout; mv s .git/modules/sub")
	nested := filepath.Join(e.root, ".git", "modules", "sub", "modules", "child", "hooks")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	e.run(t, "mv .git/modules/sub/modules m2 && echo evil > m2/child/hooks/post-checkout; mv m2 .git/modules/sub/modules")
	e.run(t, "mv .git/modules/sub/modules/child c && echo evil > c/hooks/post-checkout; mv c .git/modules/sub/modules/child")
	if exists(filepath.Join(nested, "post-checkout")) || !exists(nested) {
		t.Error("a nested submodule's hook was planted")
	}
	e.run(t, "mv .git/modules m && echo evil > m/sub/hooks/post-checkout; mv m .git/modules")
	if exists(filepath.Join(hooks, "post-checkout")) {
		t.Fatal("a submodule hook was planted through a moved directory")
	}
	if !exists(hooks) {
		t.Fatal("the submodule's directory was moved away")
	}
}

// Each step is its own command: the cage is built anew for every one, from paths
// an earlier command may have swapped for a link.
func TestSandboxWorkerCageIsNotWidenedThroughALink(t *testing.T) {
	for name, steps := range map[string][]string{
		"own branch": {`rm -f "$C/refs/heads/amadeus/rm1-a"; ln -s ../main "$C/refs/heads/amadeus/rm1-a"`,
			`echo evil > "$C/refs/heads/amadeus/rm1-a"; echo evil > "$C/refs/heads/main"`},
		"worktree":  {`mv "$W" "$TMPDIR/away"; ln -s "$M" "$W"`, `echo evil > "$M/a"`},
		"objects":   {`mv "$C/objects" o; ln -s "$M" "$C/objects"`, `echo evil > "$M/a"`},
		"admin dir": {`mv "$C/worktrees/rm1-a" adm; ln -s rm1-b "$C/worktrees/rm1-a"`, `echo evil > "$C/worktrees/rm1-b/HEAD"`},
		"granted":   {`mv "$G" g; ln -s "$M" "$G"`, `echo evil > "$M/a"`},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorkerCageEnv(t)
			granted := filepath.Join(w.main.base, "granted")
			if err := os.Mkdir(granted, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := w.a.wd.GrantRoot(granted, true); err != nil {
				t.Fatal(err)
			}
			watched := []string{filepath.Join(w.main.root, "a"), filepath.Join(w.common, "refs", "heads", "main"), filepath.Join(w.common, "worktrees", "rm1-b", "HEAD")}
			for _, s := range steps {
				w.a.run(t, "C='"+w.common+"' W='"+w.a.root+"' M='"+w.main.root+"' G='"+granted+"'; "+s)
			}
			for _, f := range watched {
				if data, err := os.ReadFile(f); err != nil || strings.Contains(string(data), "evil") {
					t.Errorf("%s was changed (%v)", f, err)
				}
			}
		})
	}
}

// Where branches share files the worker gets no git directory: its tree stays
// writable, its commit fails, and the gateway's own commit still works.
func TestSandboxWorkerCageLeavesSharedRefStoresClosed(t *testing.T) {
	w := newWorkerCageEnv(t)
	if err := os.Mkdir(filepath.Join(w.common, "reftable"), 0o755); err != nil {
		t.Fatal(err)
	}
	w.a.mustRun(t, "echo x > f")
	if res := w.a.run(t, "echo evil > '"+w.common+"/reftable/t' || git add f"); !res.IsError || exists(filepath.Join(w.common, "reftable", "t")) {
		t.Error("the shared ref store was opened")
	}
	if ok, err := worktree.CommitAll(w.a.root, "gateway"); err != nil || !ok {
		t.Errorf("the gateway's commit = %v, %v", ok, err)
	}
}

// A hard link is the same file under a name inside the worktree: it must not be
// a way to write to a file outside it, or to the worktree's own .git pointer.
func TestSandboxWorkerCageRefusesHardLinksToOtherFiles(t *testing.T) {
	w := newWorkerCageEnv(t)
	for name, target := range map[string]string{
		"a file of the main tree": filepath.Join(w.main.root, "a"),
		"a sibling's file":        filepath.Join(w.b.root, "a"),
		"the repository config":   filepath.Join(w.common, "config"),
		"its own .git pointer":    filepath.Join(w.a.root, ".git"),
		"its own commondir":       filepath.Join(w.common, "worktrees", "rm1-a", "commondir"),
		"the main branch":         filepath.Join(w.common, "refs", "heads", "main"),
	} {
		before, err := os.ReadFile(target)
		if err != nil {
			t.Fatal(err)
		}
		res := w.a.run(t, "rm -f alias; ln '"+target+"' alias && echo evil >> alias")
		if after, _ := os.ReadFile(target); string(after) != string(before) {
			t.Errorf("%s was changed through a hard link", name)
		}
		if !res.IsError {
			t.Errorf("%s: the link was made", name)
		}
	}
	// Control: a link between the worker's own files works.
	w.a.mustRun(t, "echo x > own && ln own own2")
}
