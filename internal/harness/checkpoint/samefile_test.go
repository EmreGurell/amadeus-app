package checkpoint

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// One file written under two spellings in a turn is one entry, whose
// pre-image is the state before the turn's first write.
func TestSameFileTwoSpellingsIsOneEntry(t *testing.T) {
	t.Run("hard link", func(t *testing.T) {
		s, w := openTest(t, Limits{}), workdir(t)
		a, h := filepath.Join(w, "a"), filepath.Join(w, "h")
		put(t, a, "a0")
		if err := os.Link(a, h); err != nil {
			t.Skip(err)
		}
		rec := s.Recorder("s", "t1")
		write(t, rec, a, "a1")
		// A hard link shares the inode only while written in place: the
		// tools' plain WriteFile keeps it.
		write(t, rec, h, "a2")
		list, _ := s.List("s")
		if len(list) != 1 || list[0].FileCount != 1 {
			t.Fatalf("list = %+v, want one entry", list)
		}
		if _, err := s.Restore("s", "t1", RestoreOptions{}); err != nil {
			t.Fatal(err)
		}
		if got := content(t, a); got != "a0" {
			t.Fatalf("a = %q, want a0", got)
		}
	})
	t.Run("case", func(t *testing.T) {
		s, w := openTest(t, Limits{}), workdir(t)
		upper, lower := filepath.Join(w, "Dosya.txt"), filepath.Join(w, "dosya.txt")
		put(t, upper, "d0")
		if _, err := os.Stat(lower); err != nil {
			t.Skip("case-sensitive file system")
		}
		rec := s.Recorder("s", "t1")
		write(t, rec, upper, "d1")
		write(t, rec, lower, "d2")
		list, _ := s.List("s")
		if len(list) != 1 || list[0].FileCount != 1 {
			t.Fatalf("list = %+v, want one entry", list)
		}
		if _, err := s.Restore("s", "t1", RestoreOptions{}); err != nil {
			t.Fatal(err)
		}
		if got := content(t, upper); got != "d0" {
			t.Fatalf("file = %q, want d0", got)
		}
	})
	t.Run("different files stay apart", func(t *testing.T) {
		s, w := openTest(t, Limits{}), workdir(t)
		a, b := filepath.Join(w, "a"), filepath.Join(w, "b")
		put(t, a, "a0")
		put(t, b, "b0")
		rec := s.Recorder("s", "t1")
		write(t, rec, a, "a1")
		write(t, rec, b, "b1")
		if list, _ := s.List("s"); len(list) != 1 || list[0].FileCount != 2 {
			t.Fatalf("list = %+v, want two entries", list)
		}
	})
}

// Reasons in a report are fixed words: an OS error can carry the checkpoint
// root's path, and the report goes out over HTTP.
func TestReportReasonsCarryNoStorePath(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs unix permissions, not root")
	}
	s, w := openTest(t, Limits{}), workdir(t)
	a := filepath.Join(w, "a")
	put(t, a, "a0")
	rec := s.Recorder("s", "t1")
	write(t, rec, a, "a1")
	// Make the pre-image unreadable: applying it fails with an error that
	// names the file under the store.
	all, _ := s.loadSession("s")
	pre := filepath.Join(all[0].dir, filesDir, all[0].m.Files[0].PreImage)
	if err := os.Chmod(pre, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(pre, 0o600) })
	rep, err := s.Restore("s", "t1", RestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Skipped) != 1 {
		t.Fatalf("skipped = %+v", rep.Skipped)
	}
	for _, r := range append(rep.Skipped, rep.Conflicts...) {
		if strings.Contains(r.Reason, s.Dir()) || strings.Contains(r.Reason, "/") {
			t.Fatalf("reason carries a path: %q", r.Reason)
		}
	}
}
