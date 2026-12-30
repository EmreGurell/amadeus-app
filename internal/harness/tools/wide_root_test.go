package tools

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClosedInWideRoot(t *testing.T) {
	home := realOrClean(t.TempDir())
	docs := filepath.Join(home, "Documents")
	for _, d := range []string{docs, filepath.Join(home, "Projects")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	both := []string{docs, home}
	for rel, want := range map[string]bool{
		".": true, ".codex": true, ".amadeus/x": true, "Library": true, "library/Mail": true, "AppData/x": true,
		"Projects": false, "Projects/.hidden": false, "Documents/a": false, "Librarys": false,
	} {
		if got := ClosedInWideRoot(both, home, filepath.Join(home, rel)); got != want {
			t.Errorf("%s: %v, want %v", rel, got, want)
		}
	}
	if ClosedInWideRoot(both, docs, docs) || ClosedInWideRoot([]string{home}, home, home) {
		t.Error("a root that holds no other closes nothing")
	}

	if roots := []string{docs, "/"}; !ClosedInWideRoot(roots, "/", "/Library") || !ClosedInWideRoot(roots, "/", "/Library/Mail/x") || ClosedInWideRoot(roots, "/", "/opt/x") {
		t.Error("the file system's root as the wide one")
	}

	// The file tools' way out of the session's folder.
	w, err := NewWorkdir(filepath.Join(home, "Projects"))
	if err != nil {
		t.Fatal(err)
	}
	w.ConfigurePathAccess(both)
	for _, name := range []string{".codex", "Library", "Pictures"} {
		if err := os.MkdirAll(filepath.Join(home, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, open := range map[string]bool{".codex": false, "Library": false, "Pictures": true} {
		if err := w.checkAllowedRoot(filepath.Join(home, name)); (err == nil) != open {
			t.Errorf("access to %s: %v", name, err)
		}
	}
}

// A consistent pair of .git and gitdir files names a "worktree" of a folder
// that is no repository: it opens nothing.
func TestLinkedCommonDirWantsARepository(t *testing.T) {
	home := realOrClean(t.TempDir())
	root, admin := filepath.Join(home, "Documents", "p"), filepath.Join(home, "worktrees", "x")
	for _, d := range []string{root, admin, filepath.Join(home, "objects")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, text := range map[string]string{
		filepath.Join(root, ".git"): "gitdir: " + admin, filepath.Join(admin, "gitdir"): filepath.Join(root, ".git"), filepath.Join(home, "HEAD"): "x",
	} {
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := linkedCommonDir(root); got != "" {
		t.Fatalf("a forged worktree opened %s", got)
	}
}
