package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// The checkpoint root and another protected root (the media store) are
// independent: configuring checkpoints, before or after, never unprotects
// the other one, and a new checkpoint root replaces only the old one.
func TestConfigureCheckpointKeepsProtectedRoots(t *testing.T) {
	work := t.TempDir()
	for _, d := range []string{"media", "cp1", "cp2"} {
		if err := os.MkdirAll(filepath.Join(work, d), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, d, "f"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	wd, err := NewWorkdir(work)
	if err != nil {
		t.Fatal(err)
	}
	protected := func(dir string) bool {
		_, err := wd.Resolve(filepath.Join(dir, "f"))
		return errors.Is(err, ErrProtectedPath)
	}
	wd.ProtectRoot(filepath.Join(work, "media"))
	wd.ConfigureCheckpoint(filepath.Join(work, "cp1"), nil)
	if !protected("media") || !protected("cp1") {
		t.Fatalf("media %v, cp1 %v: both must be protected", protected("media"), protected("cp1"))
	}
	wd.ConfigureCheckpoint(filepath.Join(work, "cp2"), nil)
	if !protected("media") || protected("cp1") || !protected("cp2") {
		t.Fatalf("after a new checkpoint root: media %v, cp1 %v, cp2 %v", protected("media"), protected("cp1"), protected("cp2"))
	}
	wd.ConfigureCheckpoint("", nil)
	if !protected("media") || protected("cp2") {
		t.Fatalf("after checkpoints off: media %v, cp2 %v", protected("media"), protected("cp2"))
	}
}

// The attachment store (ProtectRootExceptReadOnlyRoots): a read-only root
// inside it, a turn's own attachment directory, stays readable and nothing
// else of the store does - not another attachment's directory, not the store
// root, not through a symlink out of the opened directory, not even with a
// grant over the store's parent. Writes stay refused. A read-only root equal
// to the store opens nothing.
func TestProtectRootExceptReadOnlyRoots(t *testing.T) {
	// Resolved: a grant is refused for a root that is not its own real path
	// (macOS's /var).
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(project, "attachments")
	for _, d := range []string{"own", "other"} {
		if err := os.MkdirAll(filepath.Join(store, d), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"f.txt", ".metadata.json"} {
			if err := os.WriteFile(filepath.Join(store, d, name), []byte(d), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(store, "loose"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(store, "other", "f.txt"), filepath.Join(store, "own", "link")); err != nil {
		t.Fatal(err)
	}

	wd, err := NewWorkdirWithReadOnlyRoots(t.TempDir(), []string{filepath.Join(store, "own")})
	if err != nil {
		t.Fatal(err)
	}
	wd.ProtectRootExceptReadOnlyRoots(store)
	if _, err := wd.Resolve(filepath.Join(store, "own", "f.txt")); err != nil {
		t.Fatalf("own attachment: %v", err)
	}
	for _, p := range []string{
		filepath.Join(store, "other", "f.txt"),
		filepath.Join(store, "other", ".metadata.json"),
		filepath.Join(store, "loose"),
		store,
		filepath.Join(store, "own", "link"),
	} {
		if _, err := wd.Resolve(p); !errors.Is(err, ErrProtectedPath) {
			t.Errorf("Resolve %s = %v, want protected", p, err)
		}
	}
	if _, err := wd.ResolveForCreate(filepath.Join(store, "own", "new.txt")); err == nil {
		t.Error("a write inside the opened directory was allowed")
	}
	if _, err := wd.ResolveForCreate(filepath.Join(store, "other", "new.txt")); !errors.Is(err, ErrProtectedPath) {
		t.Errorf("a write elsewhere in the store = %v, want protected", err)
	}

	// A grant over the store's parent (fs_access) opens nothing of it, the
	// turn's own directory neither when it is no read-only root of the turn.
	granted, err := NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	granted.ProtectRootExceptReadOnlyRoots(store)
	granted.ConfigurePathAccess([]string{filepath.Dir(project)})
	if err := granted.GrantRoot(project, true); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(store, "own", "f.txt"), filepath.Join(store, "other", "f.txt")} {
		if _, err := granted.Resolve(p); !errors.Is(err, ErrProtectedPath) {
			t.Errorf("granted Resolve %s = %v, want protected", p, err)
		}
	}
	if _, err := granted.Resolve(filepath.Join(project, "attachments-not")); errors.Is(err, ErrProtectedPath) {
		t.Errorf("a sibling of the store is protected: %v", err)
	}

	// The same opening on ProtectRoot (the media store) does not exist.
	plain, err := NewWorkdirWithReadOnlyRoots(t.TempDir(), []string{filepath.Join(store, "own")})
	if err != nil {
		t.Fatal(err)
	}
	plain.ProtectRoot(store)
	if _, err := plain.Resolve(filepath.Join(store, "own", "f.txt")); !errors.Is(err, ErrProtectedPath) {
		t.Errorf("ProtectRoot opened a read-only root: %v", err)
	}

	// A read-only root that is the store itself opens nothing of it.
	whole, err := NewWorkdirWithReadOnlyRoots(t.TempDir(), []string{store})
	if err != nil {
		t.Fatal(err)
	}
	whole.ProtectRootExceptReadOnlyRoots(store)
	if _, err := whole.Resolve(filepath.Join(store, "own", "f.txt")); !errors.Is(err, ErrProtectedPath) {
		t.Errorf("a read-only root equal to the store opened it: %v", err)
	}

	// A one-time call grant (ForContext) keeps the opening and the rest.
	ctx, done := wd.CallContext(context.Background(), "call-1")
	defer done()
	wd.ConfigurePathAccess([]string{filepath.Dir(project)})
	elsewhere, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := wd.GrantCallRoot(elsewhere, false, "call-1"); err != nil {
		t.Fatal(err)
	}
	scoped := wd.ForContext(ctx)
	if _, err := scoped.Resolve(filepath.Join(store, "own", "f.txt")); err != nil {
		t.Errorf("scoped own attachment: %v", err)
	}
	if _, err := scoped.Resolve(filepath.Join(store, "other", "f.txt")); !errors.Is(err, ErrProtectedPath) {
		t.Errorf("scoped other attachment = %v, want protected", err)
	}
}
