package httpapi

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func makeDir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", path, err)
	}
	return path
}

func TestValidateWorkdirAllowsDirectoryUnderRoot(t *testing.T) {
	root := t.TempDir()
	child := makeDir(t, filepath.Join(root, "project"))

	got, err := validateWorkdir(child, []string{root})
	if err != nil {
		t.Fatalf("validateWorkdir: %v", err)
	}
	want, err := filepath.EvalSymlinks(child)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	if got != want {
		t.Errorf("workdir = %q, want %q", got, want)
	}
}

func TestValidateWorkdirRejectsOutsideRootAndTraversal(t *testing.T) {
	parent := t.TempDir()
	root := makeDir(t, filepath.Join(parent, "allowed"))
	outside := makeDir(t, filepath.Join(parent, "outside"))

	for _, workDir := range []string{outside, filepath.Join(root, "..", "outside")} {
		if _, err := validateWorkdir(workDir, []string{root}); !errors.Is(err, errWorkdirOutsideRoots) {
			t.Errorf("validateWorkdir(%q) error = %v, want outside-roots error", workDir, err)
		}
	}
}

func TestValidateWorkdirRejectsSymlinkEscapingRoot(t *testing.T) {
	parent := t.TempDir()
	root := makeDir(t, filepath.Join(parent, "allowed"))
	outside := makeDir(t, filepath.Join(parent, "outside"))
	link := filepath.Join(root, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	if _, err := validateWorkdir(link, []string{root}); !errors.Is(err, errWorkdirOutsideRoots) {
		t.Fatalf("validateWorkdir(symlink) error = %v, want outside-roots error", err)
	}
}

func TestValidateWorkdirRejectsPrefixTrap(t *testing.T) {
	parent := t.TempDir()
	root := makeDir(t, filepath.Join(parent, "amadeus"))
	prefixTrap := makeDir(t, filepath.Join(parent, "amadeus-evil"))

	if _, err := validateWorkdir(prefixTrap, []string{root}); !errors.Is(err, errWorkdirOutsideRoots) {
		t.Fatalf("validateWorkdir(prefix trap) error = %v, want outside-roots error", err)
	}
}

func TestValidateWorkdirPreservesUnrestrictedDevelopmentMode(t *testing.T) {
	workDir := t.TempDir()
	if _, err := validateWorkdir(workDir, nil); err != nil {
		t.Fatalf("validateWorkdir with empty roots: %v", err)
	}
}

func TestValidateWorkdirHidesExistenceWhenRestricted(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(t.TempDir(), "missing")

	if _, err := validateWorkdir(missing, []string{root}); !errors.Is(err, errWorkdirOutsideRoots) {
		t.Fatalf("restricted missing workdir error = %v, want outside-roots error", err)
	}
	if _, err := validateWorkdir(missing, nil); !errors.Is(err, errWorkdirNotDirectory) {
		t.Fatalf("unrestricted missing workdir error = %v, want not-directory error", err)
	}
}

// With "~/Documents,~" the wider root opens ordinary folders only, whatever the
// client's own folder picker checked.
func TestValidateWorkdirWideRootKeepsHiddenAndSystemFoldersClosed(t *testing.T) {
	home := t.TempDir()
	docs := makeDir(t, filepath.Join(home, "Documents"))
	roots := []string{docs, home}
	for rel, open := range map[string]bool{"": false, ".codex": false, "Library/Mail": false, "Projects/a": true, "Documents": true, "Documents/.x": true} {
		if _, err := validateWorkdir(makeDir(t, filepath.Join(home, rel)), roots); (err == nil) != open {
			t.Errorf("%q: %v, want open %v", rel, err, open)
		}
	}
	if err := os.Symlink(filepath.Join(home, ".codex"), filepath.Join(docs, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := validateWorkdir(filepath.Join(docs, "link"), roots); err == nil {
		t.Error("a link in Documents opened a hidden folder")
	}
}
