package gwtemp

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestDirIsPrivateAndInsideTheTempDirectory(t *testing.T) {
	base := t.TempDir()
	t.Setenv("TMPDIR", base)
	t.Cleanup(Cleanup)
	dir, err := Dir()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(dir) != resolved(t, base) && filepath.Dir(dir) != base {
		t.Errorf("%s is not directly under %s", dir, base)
	}
	if !strings.HasPrefix(filepath.Base(dir), "amadeus-gw-") {
		t.Errorf("unexpected name %q", dir)
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("want a 0700 directory, got %v %v", info, err)
	}
	again, _ := Dir()
	if again != dir {
		t.Errorf("Dir() is not stable: %s then %s", dir, again)
	}
	if Path() != dir {
		t.Errorf("Path() = %q, want %q", Path(), dir)
	}
}

func TestDirIsRecreatedWhenItIsGoneOrTheTempDirectoryMoved(t *testing.T) {
	t.Cleanup(Cleanup)
	t.Setenv("TMPDIR", t.TempDir())
	first, _ := Dir()
	other := t.TempDir()
	t.Setenv("TMPDIR", other)
	second, err := Dir()
	if err != nil || second == first || !strings.HasPrefix(second, resolved(t, other)) && !strings.HasPrefix(second, other) {
		t.Fatalf("after TMPDIR moved: %q (first %q): %v", second, first, err)
	}
	if err := os.RemoveAll(second); err != nil {
		t.Fatal(err)
	}
	third, err := Dir()
	if err != nil || !exists(third) {
		t.Fatalf("a removed directory was not recreated: %q %v", third, err)
	}
}

func TestCleanupRemovesTheDirectoryAndPathGoesEmpty(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir, _ := Dir()
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	Cleanup()
	if exists(dir) || Path() != "" {
		t.Fatalf("after Cleanup: exists=%v path=%q", exists(dir), Path())
	}
}

func TestInitSweepsDirectoriesOfDeadProcessesOnly(t *testing.T) {
	base := t.TempDir()
	t.Setenv("TMPDIR", base)
	t.Cleanup(Cleanup)
	dead := filepath.Join(base, "amadeus-gw-"+strconv.Itoa(deadPID(t))+"-abc")
	live := filepath.Join(base, "amadeus-gw-"+strconv.Itoa(os.Getpid())+"-abc")
	unrelated := filepath.Join(base, "amadeus-gw-notapid")
	for _, d := range []string{dead, live, unrelated} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Init(false); err != nil {
		t.Fatal(err)
	}
	if exists(dead) {
		t.Error("the directory of a dead process was kept")
	}
	if !exists(live) || !exists(unrelated) {
		t.Error("a live or unrecognised directory was removed")
	}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func resolved(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// deadPID returns a pid no process has: a child that was started and waited.
func deadPID(t *testing.T) int {
	t.Helper()
	return startAndReap(t)
}
