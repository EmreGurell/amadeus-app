package tools

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// H5.1e fix 1: the harness state directory as a whole is closed to every
// write the file tools make (ResolveForCreate: Write and Edit), and the gate
// learns it through ProtectedStatePath. Reading is unchanged. The one opening
// is the Workdir's own root when it lies in the scratch directory (a chat's
// folder, the way ProtectRootExceptWorkdirIn opens the chat records).
func TestStateRootRefusesWritesButNotReads(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(base, "harness")
	scratch := filepath.Join(state, "chat-stream", "workspaces")
	own := filepath.Join(scratch, "chat-1")
	other := filepath.Join(scratch, "chat-2")
	for _, d := range []string{filepath.Join(state, "pending"), own, other} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	pendingFile := filepath.Join(state, "pending", "a.json")
	if err := os.WriteFile(pendingFile, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("workdir holding the state dir", func(t *testing.T) {
		wd, err := NewWorkdir(base)
		if err != nil {
			t.Fatal(err)
		}
		wd.ProtectStateRootForWrites(state, scratch)
		for _, p := range []string{"harness/pending/new.json", "harness/pending/a.json", "harness/x", "harness", "harness/chat-stream/workspaces/chat-1/x"} {
			if _, err := wd.ResolveForCreate(p); !errors.Is(err, ErrProtectedPath) {
				t.Errorf("ResolveForCreate(%s) = %v, want ErrProtectedPath", p, err)
			}
			if !wd.ProtectedStatePath(filepath.Join(base, p)) {
				t.Errorf("ProtectedStatePath(%s) = false", p)
			}
		}
		if _, err := wd.Resolve("harness/pending/a.json"); err != nil {
			t.Errorf("Resolve for reading: %v", err)
		}
		if _, err := wd.ResolveForCreate("notes.txt"); err != nil {
			t.Errorf("a write beside the state dir: %v", err)
		}
		if wd.ProtectedStatePath(filepath.Join(base, "notes.txt")) {
			t.Error("a path beside the state dir is protected")
		}
	})
	t.Run("through a symlink", func(t *testing.T) {
		wd, err := NewWorkdir(base)
		if err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(base, "kisayol")
		if err := os.Symlink(filepath.Join(state, "pending"), link); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(link) })
		wd.ProtectStateRootForWrites(state, scratch)
		if _, err := wd.ResolveForCreate("kisayol/new.json"); !errors.Is(err, ErrProtectedPath) {
			t.Errorf("a write through a link = %v, want ErrProtectedPath", err)
		}
	})
	t.Run("the chat's own folder", func(t *testing.T) {
		wd, err := NewWorkdir(own)
		if err != nil {
			t.Fatal(err)
		}
		wd.ProtectStateRootForWrites(state, scratch)
		for _, p := range []string{"notes.txt", "a/b/c.txt", filepath.Join(own, "x.txt")} {
			if _, err := wd.ResolveForCreate(p); err != nil {
				t.Errorf("ResolveForCreate(%s) in its own folder: %v", p, err)
			}
		}
		if wd.ProtectedStatePath(filepath.Join(own, "x.txt")) {
			t.Error("the own folder is protected")
		}
		for _, p := range []string{filepath.Join(other, "x.txt"), pendingFile} {
			if !wd.ProtectedStatePath(p) {
				t.Errorf("ProtectedStatePath(%s) = false from a chat's folder", p)
			}
		}
	})
	t.Run("a workdir elsewhere in the state dir opens nothing", func(t *testing.T) {
		wd, err := NewWorkdir(filepath.Join(state, "pending"))
		if err != nil {
			t.Fatal(err)
		}
		wd.ProtectStateRootForWrites(state, scratch)
		if _, err := wd.ResolveForCreate("new.json"); !errors.Is(err, ErrProtectedPath) {
			t.Errorf("ResolveForCreate = %v, want ErrProtectedPath", err)
		}
	})
	t.Run("empty is a no-op", func(t *testing.T) {
		wd, err := NewWorkdir(base)
		if err != nil {
			t.Fatal(err)
		}
		wd.ProtectStateRootForWrites("", "")
		if _, err := wd.ResolveForCreate("harness/x"); err != nil {
			t.Errorf("ResolveForCreate = %v", err)
		}
	})
}
