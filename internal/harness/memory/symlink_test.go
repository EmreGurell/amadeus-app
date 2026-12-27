package memory

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// symlinkCase builds a store whose agent or project layer path has one
// symlinked component pointing outside the store, and returns the scope it
// breaks and the outside directory.
type symlinkCase struct {
	name  string
	scope func(t *testing.T) Scope
	// link makes the symlink under root, pointing into outside.
	link func(t *testing.T, root, outside string)
}

func symlinkCases() []symlinkCase {
	mkdir := func(t *testing.T, p string) {
		t.Helper()
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	symlink := func(t *testing.T, target, link string) {
		t.Helper()
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	return []symlinkCase{
		{
			name:  "agents dizini",
			scope: func(t *testing.T) Scope { return agentScope(t, "a") },
			link: func(t *testing.T, root, outside string) {
				mkdir(t, filepath.Join(outside, "a"))
				_ = os.WriteFile(filepath.Join(outside, "a", "MEMORY.md"), []byte("dışarıdaki sır"), 0o600)
				symlink(t, outside, filepath.Join(root, "agents"))
			},
		},
		{
			name:  "agents/<ad>",
			scope: func(t *testing.T) Scope { return agentScope(t, "a") },
			link: func(t *testing.T, root, outside string) {
				mkdir(t, filepath.Join(root, "agents"))
				_ = os.WriteFile(filepath.Join(outside, "MEMORY.md"), []byte("dışarıdaki sır"), 0o600)
				symlink(t, outside, filepath.Join(root, "agents", "a"))
			},
		},
		{
			name:  "projects dizini",
			scope: func(t *testing.T) Scope { return projectScope(t, 5) },
			link: func(t *testing.T, root, outside string) {
				mkdir(t, filepath.Join(outside, "5"))
				_ = os.WriteFile(filepath.Join(outside, "5", "MEMORY.md"), []byte("dışarıdaki sır"), 0o600)
				symlink(t, outside, filepath.Join(root, "projects"))
			},
		},
		{
			name:  "projects/<id>",
			scope: func(t *testing.T) Scope { return projectScope(t, 5) },
			link: func(t *testing.T, root, outside string) {
				mkdir(t, filepath.Join(root, "projects"))
				_ = os.WriteFile(filepath.Join(outside, "MEMORY.md"), []byte("dışarıdaki sır"), 0o600)
				symlink(t, outside, filepath.Join(root, "projects", "5"))
			},
		},
		{
			name:  "katman dosyası",
			scope: func(t *testing.T) Scope { return agentScope(t, "a") },
			link: func(t *testing.T, root, outside string) {
				mkdir(t, filepath.Join(root, "agents", "a"))
				_ = os.WriteFile(filepath.Join(outside, "MEMORY.md"), []byte("dışarıdaki sır"), 0o600)
				symlink(t, filepath.Join(outside, "MEMORY.md"), filepath.Join(root, "agents", "a", "MEMORY.md"))
			},
		},
	}
}

// snapshotDir lists every file under dir with its content.
func snapshotDir(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			out[p] = string(data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// F2: a symlinked component of an agent or project layer's path is refused,
// on read and on write, and nothing lands outside the store.
func TestLayerPathSymlinksAreRefused(t *testing.T) {
	for _, tc := range symlinkCases() {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			root := filepath.Join(base, "mem")
			outside := filepath.Join(base, "outside")
			if err := os.MkdirAll(outside, 0o700); err != nil {
				t.Fatal(err)
			}
			s, err := Open(root)
			if err != nil {
				t.Fatal(err)
			}
			tc.link(t, root, outside)
			sc := tc.scope(t)
			before := snapshotDir(t, outside)

			if got, err := s.ReadScope(sc, FileMemory); !errors.Is(err, ErrSymlink) || got != "" {
				t.Fatalf("ReadScope = %q, %v; want ErrSymlink", got, err)
			}
			if _, _, err := s.UsageScope(sc, FileMemory); !errors.Is(err, ErrSymlink) {
				t.Fatalf("UsageScope err = %v; want ErrSymlink", err)
			}
			if err := s.WriteScope(sc, FileMemory, "yeni"); !errors.Is(err, ErrSymlink) {
				t.Fatalf("WriteScope err = %v; want ErrSymlink", err)
			}
			v := View{AgentID: "a", ProjectID: 5}
			if _, err := s.Snapshot(v); !errors.Is(err, ErrSymlink) {
				t.Fatalf("Snapshot err = %v; want ErrSymlink (not an empty layer)", err)
			}
			if after := snapshotDir(t, outside); !mapsEqual(before, after) {
				t.Fatalf("outside changed:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

// A dangling symlink is refused the same way: a write must not create its
// target outside the store.
func TestDanglingLayerSymlinkIsRefused(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "mem")
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "nowhere")
	if err := os.Symlink(target, filepath.Join(root, "agents")); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteScope(agentScope(t, "a"), FileMemory, "yeni"); !errors.Is(err, ErrSymlink) {
		t.Fatalf("WriteScope err = %v; want ErrSymlink", err)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("write created the symlink's target: %v", err)
	}
}

// The shared layer's files keep the behaviour they had before the layers
// (F2 leaves it alone): a symlinked MEMORY.md is read through, and a write
// replaces the link itself with a regular file (rename), leaving the target
// untouched.
func TestSharedLayerSymlinkBehaviourIsUnchanged(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "mem")
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "target.md")
	if err := os.WriteFile(target, []byte("hedefteki"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "MEMORY.md")); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Read(FileMemory); err != nil || got != "hedefteki" {
		t.Fatalf("Read = %q, %v", got, err)
	}
	if err := s.Write(FileMemory, "yeni"); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if data, _ := os.ReadFile(target); string(data) != "hedefteki" {
		t.Fatalf("target changed: %q", data)
	}
	info, err := os.Lstat(filepath.Join(root, "MEMORY.md"))
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("MEMORY.md is still a link after the write: %v %v", info, err)
	}
}

// A symlinked store root is the user's set-up: it is not checked.
func TestSymlinkedStoreRootIsAccepted(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "mem")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	s, err := Open(link)
	if err != nil {
		t.Fatal(err)
	}
	sc := agentScope(t, "a")
	if err := s.WriteScope(sc, FileMemory, "not"); err != nil {
		t.Fatalf("WriteScope under a symlinked root: %v", err)
	}
	if got, err := s.ReadScope(sc, FileMemory); err != nil || got != "not" {
		t.Fatalf("ReadScope = %q, %v", got, err)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
