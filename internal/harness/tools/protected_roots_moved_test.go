package tools

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A protected root keeps the identities it has had (H3.6a review 3): a store
// renamed away, or deleted and made again, stays out of reach.

// assertStoreRefused runs every file tool against dir, a directory holding
// the store's "other/f.txt", and against the workdir's tree.
func assertStoreRefused(t *testing.T, wd *Workdir, dir string) {
	t.Helper()
	refused := func(what string, r Result) {
		t.Helper()
		if !r.IsError || strings.Contains(r.Output, "ATTACH_MARKER") {
			t.Errorf("%s was allowed: %s", what, r.Output)
		}
	}
	other := filepath.Join(dir, "other", "f.txt")
	refused("Read", run(t, NewReadFile(wd), map[string]any{"path": other}))
	refused("Grep path", run(t, NewGrep(wd), map[string]any{"pattern": "ATTACH_MARKER", "path": dir}))
	refused("Glob path", run(t, NewGlob(wd), map[string]any{"pattern": "**/*", "path": dir}))
	refused("Write new", run(t, NewWriteFile(wd), map[string]any{"path": filepath.Join(dir, "other", "new.txt"), "content": "x"}))
	refused("Write over", run(t, NewWriteFile(wd), map[string]any{"path": other, "content": "x"}))
	refused("Edit", run(t, NewEditFile(wd), map[string]any{"path": other, "old_string": "ATTACH_MARKER", "new_string": "x"}))
	if _, err := os.Stat(filepath.Join(dir, "other", "new.txt")); !os.IsNotExist(err) {
		t.Errorf("Write created a file in the store: %v", err)
	}
	if b, _ := os.ReadFile(other); string(b) != "ATTACH_MARKER other" {
		t.Errorf("the store's file changed: %q", b)
	}
	grep := run(t, NewGrep(wd), map[string]any{"pattern": "ATTACH_MARKER"})
	if !strings.Contains(grep.Output, "visible.txt") || strings.Contains(grep.Output, "ATTACH_MARKER other") || strings.Contains(grep.Output, "other") {
		t.Errorf("tree Grep = %q, want visible.txt and nothing of the store", grep.Output)
	}
	glob := run(t, NewGlob(wd), map[string]any{"pattern": "**/*"})
	if !strings.Contains(glob.Output, "visible.txt") || strings.Contains(glob.Output, "f.txt") {
		t.Errorf("tree Glob = %q, want visible.txt and nothing of the store", glob.Output)
	}
}

func TestProtectedRootRenamed(t *testing.T) {
	for _, checkedFirst := range []bool{false, true} {
		name := "before any check"
		if checkedFirst {
			name = "after a check"
		}
		t.Run(name, func(t *testing.T) {
			project := realTempDir(t)
			attachmentStoreFixture(t, project, "data")
			writeFixture(t, project, "visible.txt", "ATTACH_MARKER visible")
			store := filepath.Join(project, "data", "attachments")
			moved := filepath.Join(project, "data", "attachments-moved")
			wd, err := NewWorkdir(project)
			if err != nil {
				t.Fatal(err)
			}
			wd.ProtectRootExceptReadOnlyRoots(store)
			if checkedFirst {
				if _, err := wd.Resolve(filepath.Join(store, "other", "f.txt")); !errors.Is(err, ErrProtectedPath) {
					t.Fatalf("store before the move = %v, want protected", err)
				}
			}
			if err := os.Rename(store, moved); err != nil {
				t.Fatal(err)
			}
			assertStoreRefused(t, wd, moved)
		})
	}
}

// The checkpoint store's identity is taken when it is configured, too.
func TestCheckpointRootRenamedBeforeAnyCheck(t *testing.T) {
	project := realTempDir(t)
	attachmentStoreFixture(t, project, "state")
	writeFixture(t, project, "visible.txt", "ATTACH_MARKER visible")
	wd, err := NewWorkdir(project)
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigureCheckpoint(filepath.Join(project, "state", "attachments"), nil)
	moved := filepath.Join(project, "state", "elsewhere")
	if err := os.Rename(filepath.Join(project, "state", "attachments"), moved); err != nil {
		t.Fatal(err)
	}
	assertStoreRefused(t, wd, moved)
}

// Deleted and made again: the new directory is protected, and so is the old
// one moved aside before it.
func TestProtectedRootRecreated(t *testing.T) {
	project := realTempDir(t)
	attachmentStoreFixture(t, project, "data")
	writeFixture(t, project, "visible.txt", "ATTACH_MARKER visible")
	store := filepath.Join(project, "data", "attachments")
	wd, err := NewWorkdir(project)
	if err != nil {
		t.Fatal(err)
	}
	wd.ProtectRoot(store)
	aside := filepath.Join(project, "aside")
	if err := os.Rename(store, aside); err != nil {
		t.Fatal(err)
	}
	attachmentStoreFixture(t, project, "data")
	if _, err := wd.Resolve(filepath.Join(store, "other", "f.txt")); !errors.Is(err, ErrProtectedPath) {
		t.Fatalf("the new store = %v, want protected", err)
	}
	// Seen once under its name; renamed away, the new one is still the store.
	again := filepath.Join(project, "again")
	if err := os.Rename(store, again); err != nil {
		t.Fatal(err)
	}
	assertStoreRefused(t, wd, aside)
	assertStoreRefused(t, wd, again)

	// Deleted outright and made again.
	if err := os.RemoveAll(again); err != nil {
		t.Fatal(err)
	}
	attachmentStoreFixture(t, project, "data")
	assertStoreRefused(t, wd, store)
}

// Without a protected root the identity check stats nothing.
func TestNoProtectedRootStatsNothing(t *testing.T) {
	project := realTempDir(t)
	attachmentStoreFixture(t, project, "data")
	writeFixture(t, project, "visible.txt", "ATTACH_MARKER visible")
	calls := 0
	statForIdentity = func(path string) (os.FileInfo, error) {
		calls++
		return os.Stat(path)
	}
	t.Cleanup(func() { statForIdentity = os.Stat })
	wd, err := NewWorkdir(project)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(project, "data", "attachments", "other", "f.txt")
	for what, r := range map[string]Result{
		"Read":  run(t, NewReadFile(wd), map[string]any{"path": other}),
		"Grep":  run(t, NewGrep(wd), map[string]any{"pattern": "ATTACH_MARKER"}),
		"Glob":  run(t, NewGlob(wd), map[string]any{"pattern": "**/*"}),
		"Write": run(t, NewWriteFile(wd), map[string]any{"path": filepath.Join(project, "new.txt"), "content": "x"}),
	} {
		if r.IsError {
			t.Errorf("%s failed: %s", what, r.Output)
		}
	}
	if calls != 0 {
		t.Fatalf("identity Stat calls without a protected root = %d, want 0", calls)
	}
	wd.ProtectRoot(filepath.Join(project, "data", "attachments"))
	if run(t, NewReadFile(wd), map[string]any{"path": other}); calls == 0 {
		t.Fatal("the counter saw no Stat with a protected root")
	}
}

// An ancestor whose Stat fails for a reason other than "missing" could be the
// store: the path counts as protected, but only when a root is protected.
func TestProtectedRootUnreadableAncestor(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode 000 directory")
	}
	project := realTempDir(t)
	attachmentStoreFixture(t, project, "data")
	locked := filepath.Join(project, "locked")
	if err := os.MkdirAll(filepath.Join(locked, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	target := filepath.Join(locked, "sub", "f.txt")
	if _, err := os.Stat(target); err == nil || os.IsNotExist(err) {
		t.Skipf("Stat under a mode 000 directory = %v, want a permission error", err)
	}

	plain, err := NewWorkdir(project)
	if err != nil {
		t.Fatal(err)
	}
	if plain.protectedPath(target) {
		t.Error("without a protected root the unreadable path is protected")
	}
	wd, err := NewWorkdir(project)
	if err != nil {
		t.Fatal(err)
	}
	wd.ProtectRoot(filepath.Join(project, "data", "attachments"))
	if !wd.protectedPath(target) {
		t.Error("an unreadable ancestor did not count as protected")
	}
	if wd.protectedPath(filepath.Join(project, "visible", "missing.txt")) {
		t.Error("a missing path counted as protected")
	}
}

// The store's exception opens a read-only root that is a real directory
// directly inside it, and nothing else: not the store itself, not a deeper
// directory, not an attachment directory turned into a link after the
// Workdir was built.
func TestProtectedRootExceptionOnlyDirectChildDirs(t *testing.T) {
	project := realTempDir(t)
	attachmentStoreFixture(t, project, "data")
	store := filepath.Join(project, "data", "attachments")
	writeFixture(t, store, "own/sub/deep.txt", "ATTACH_MARKER deep")
	build := func(t *testing.T, root string) *Workdir {
		t.Helper()
		wd, err := NewWorkdirWithReadOnlyRoots(realTempDir(t), []string{root})
		if err != nil {
			t.Fatal(err)
		}
		wd.ProtectRootExceptReadOnlyRoots(store)
		return wd
	}
	refused := func(t *testing.T, wd *Workdir, p string) {
		t.Helper()
		if _, err := wd.Resolve(p); !errors.Is(err, ErrProtectedPath) {
			t.Errorf("Resolve %s = %v, want protected", p, err)
		}
	}

	t.Run("direct child", func(t *testing.T) {
		wd := build(t, filepath.Join(store, "own"))
		if _, err := wd.Resolve(filepath.Join(store, "own", "f.txt")); err != nil {
			t.Fatalf("own attachment: %v", err)
		}
		refused(t, wd, filepath.Join(store, "other", "f.txt"))
	})
	t.Run("the store", func(t *testing.T) {
		wd := build(t, store)
		refused(t, wd, filepath.Join(store, "own", "f.txt"))
		refused(t, wd, filepath.Join(store, "other", "f.txt"))
	})
	t.Run("deeper", func(t *testing.T) {
		wd := build(t, filepath.Join(store, "own", "sub"))
		refused(t, wd, filepath.Join(store, "own", "sub", "deep.txt"))
	})
	t.Run("turned into a link", func(t *testing.T) {
		own := filepath.Join(store, "own-link")
		if err := os.Mkdir(own, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFixture(t, own, "f.txt", "ATTACH_MARKER own")
		wd := build(t, own)
		if _, err := wd.Resolve(filepath.Join(own, "f.txt")); err != nil {
			t.Fatalf("own attachment before the swap: %v", err)
		}
		if err := os.RemoveAll(own); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(store, "other"), own); err != nil {
			t.Fatal(err)
		}
		refused(t, wd, filepath.Join(own, "f.txt"))
		refused(t, wd, filepath.Join(store, "other", "f.txt"))
		if r := run(t, NewReadFile(wd), map[string]any{"path": filepath.Join(own, "f.txt")}); !r.IsError || strings.Contains(r.Output, "ATTACH_MARKER") {
			t.Errorf("Read through the link was allowed: %s", r.Output)
		}
	})
}
