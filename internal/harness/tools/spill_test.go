package tools

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSpillRootSweepsOldFilesAndEmptySessionDirs(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	old := now.Add(-8 * 24 * time.Hour)
	recent := now.Add(-1 * time.Hour)

	mk := func(rel string, mtime time.Time) string {
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		return path
	}
	staleOnly := mk("eski/bash-1.log", old)
	mixedOld := mk("karisik/bash-1.log", old)
	mixedNew := mk("karisik/bash-2.log", recent)
	fresh := mk("yeni/bash-1.log", recent)
	for _, d := range []string{"eski", "karisik", "yeni"} {
		_ = os.Chtimes(filepath.Join(dir, d), old, old)
	}
	// An empty but recent session dir (a session that just started) stays.
	if err := os.Mkdir(filepath.Join(dir, "bos-yeni"), 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := openSpillRoot(dir, now, SpillRetention); err != nil {
		t.Fatal(err)
	}
	for path, wantExists := range map[string]bool{
		staleOnly: false, filepath.Dir(staleOnly): false,
		mixedOld: false, mixedNew: true,
		fresh: true, filepath.Join(dir, "bos-yeni"): true,
	} {
		_, err := os.Stat(path)
		if exists := err == nil; exists != wantExists {
			t.Errorf("%s exists = %v, want %v", path, exists, wantExists)
		}
	}
	if runtime.GOOS != "windows" {
		info, _ := os.Stat(dir)
		if info.Mode().Perm() != 0o700 {
			t.Fatalf("root mode %v, want 0700", info.Mode().Perm())
		}
	}
}

func TestSpillSessionNamesNeverCollide(t *testing.T) {
	long := strings.Repeat("x", 5000)
	ids := []string{
		"abc", "ABC", "Abc", "a/b", "a_b", "a b", "a\\b", "a-b", "a.b",
		// A safe-looking id equal to another id's rewritten name.
		spillSessionName("a b"), spillSessionName("ABC"),
		"..", ".", "...", "anon-x", "anon", "çğü", "c?g?u", "ÇĞÜ",
		long, long + "y", long[:4999] + "y",
	}
	seen := map[string]string{}
	for _, id := range ids {
		name := spillSessionName(id)
		// Case-insensitive file systems (macOS, Windows) fold names.
		key := strings.ToLower(name)
		if other, dup := seen[key]; dup && other != id {
			t.Fatalf("%.40q and %.40q share spill dir %q", id, other, name)
		}
		if name == "." || name == ".." || strings.HasPrefix(name, ".") || filepath.Base(name) != name {
			t.Fatalf("unsafe dir name %q for %.40q", name, id)
		}
		if len(name) > 100 {
			t.Fatalf("name for %.40q is %d bytes", id, len(name))
		}
		sum := sha256.Sum256([]byte(id))
		if !strings.HasSuffix(name, "-"+hex.EncodeToString(sum[:12])) {
			t.Fatalf("name %q for %.40q lacks the hash of the original id", name, id)
		}
		if spillSessionName(id) != name {
			t.Fatalf("name for %.40q is not stable", id)
		}
		seen[key] = id
	}
	if a, b := spillSessionName(""), spillSessionName(""); a == b || a == "" || strings.HasPrefix(a, ".") {
		t.Fatalf("id-less sessions: %q, %q", a, b)
	}
}

// TestSpillRecreatesSessionDirRemovedBySweep: `amadeus chat` and the gateway
// share one spill root, and either one's startup sweep may remove an empty,
// old-looking session directory the other is still using. The next spill
// must recreate it rather than lose the output.
func TestSpillRecreatesSessionDirRemovedBySweep(t *testing.T) {
	root, err := OpenSpillRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target, err := root.Session("canli")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(target.Dir); err != nil {
		t.Fatal(err)
	}
	f, err := openSpillFile(target, "bash")
	if err != nil {
		t.Fatalf("spill after the session dir was removed: %v", err)
	}
	f.write([]byte("veri"))
	if err := f.close(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(f.path); string(got) != "veri" || filepath.Dir(f.path) != target.Dir {
		t.Fatalf("spill file %s = %q", f.path, got)
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Lstat(target.Dir); info.Mode().Perm() != 0o700 {
			t.Fatalf("recreated dir mode %v, want 0700", info.Mode().Perm())
		}
	}
}

// TestSpillRefusesSessionDirReplacedBySymlink: a session dir swapped for a
// symlink is not written through, whether or not it points somewhere real.
func TestSpillRefusesSessionDirReplacedBySymlink(t *testing.T) {
	root, err := OpenSpillRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target, err := root.Session("canli")
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()
	if err := os.Remove(target.Dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, target.Dir); err != nil {
		t.Skipf("symlink: %v", err)
	}
	if f, err := openSpillFile(target, "bash"); err == nil {
		f.close()
		t.Fatalf("spill wrote through a symlinked session dir: %s", f.path)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("files appeared behind the symlink: %v", entries)
	}
	// A target whose dir is not directly under the root is never created.
	stray := SpillTarget{Dir: filepath.Join(root.Dir(), "a", "b"), root: root.Dir()}
	if f, err := openSpillFile(stray, "bash"); err == nil {
		f.close()
		t.Fatal("spill created a dir outside the root's session level")
	}
}
