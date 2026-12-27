package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// trackedWorkdir is a Workdir whose session records reads in m.
func trackedWorkdir(t *testing.T, root string, m *FileStateManager, session string) *Workdir {
	t.Helper()
	w, err := NewWorkdir(root)
	if err != nil {
		t.Fatal(err)
	}
	w.ConfigureFiles(FileScope{Manager: m, Session: session})
	return w
}

func newTracked(t *testing.T) (*Workdir, string) {
	t.Helper()
	root := t.TempDir()
	w := trackedWorkdir(t, root, NewFileStateManager(), "s1")
	return w, w.Root()
}

func edit(t *testing.T, w *Workdir, path, old, new string) Result {
	t.Helper()
	return run(t, NewEditFile(w), map[string]any{"path": path, "old_string": old, "new_string": new})
}

func read(t *testing.T, w *Workdir, path string) Result {
	t.Helper()
	return run(t, NewReadFile(w), map[string]any{"path": path})
}

func write(t *testing.T, w *Workdir, path, content string) Result {
	t.Helper()
	return run(t, NewWriteFile(w), map[string]any{"path": path, "content": content})
}

func wantClass(t *testing.T, res Result, class string) {
	t.Helper()
	if !res.IsError || !strings.HasPrefix(res.Output, class+":") {
		t.Fatalf("result = %q (error=%v), want class %s", res.Output, res.IsError, class)
	}
}

func wantOK(t *testing.T, res Result) {
	t.Helper()
	if res.IsError {
		t.Fatalf("unexpected failure: %s", res.Output)
	}
}

func wantFile(t *testing.T, abs, want string) {
	t.Helper()
	got, err := os.ReadFile(abs)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("file = %q, want %q", got, want)
	}
}

// H2.5 acceptance criterion: an Edit on an unread file is refused and leaves
// it alone; after a Read the same Edit goes through.
func TestEditRefusesUnreadFileThenAllowsAfterRead(t *testing.T) {
	w, root := newTracked(t)
	abs := writeFixture(t, root, "r.go", "package r\n\nconst x = 1\n")

	res := edit(t, w, "r.go", "const x = 1", "const x = 2")
	wantClass(t, res, ClassNotRead)
	if res.Output != "not_read: r.go bu oturumda okunmadı; önce Read ile oku" {
		t.Fatalf("message = %q", res.Output)
	}
	wantFile(t, abs, "package r\n\nconst x = 1\n")

	wantOK(t, read(t, w, "r.go"))
	wantOK(t, edit(t, w, "r.go", "const x = 1", "const x = 2"))
	wantFile(t, abs, "package r\n\nconst x = 2\n")
}

func TestUnreadCheckComesBeforeMatching(t *testing.T) {
	w, root := newTracked(t)
	writeFixture(t, root, "r.go", "alpha\n")
	wantClass(t, edit(t, w, "r.go", "yok boyle bir metin", "x"), ClassNotRead)
	wantOK(t, read(t, w, "r.go"))
	wantClass(t, edit(t, w, "r.go", "yok boyle bir metin", "x"), ClassNoMatch)
}

func TestEditOfMissingFileStaysNotFound(t *testing.T) {
	w, _ := newTracked(t)
	wantClass(t, edit(t, w, "yok.go", "a", "b"), ClassNotFound)
}

func TestWhatCountsAsRead(t *testing.T) {
	w, root := newTracked(t)
	var lines strings.Builder
	for i := 1; i <= 300; i++ {
		fmt.Fprintf(&lines, "satir %d\n", i)
	}
	abs := writeFixture(t, root, "uzun.txt", lines.String())

	// A partial read counts.
	wantOK(t, run(t, NewReadFile(w), map[string]any{"path": "uzun.txt", "offset": 10, "limit": 2}))
	wantOK(t, edit(t, w, "uzun.txt", "satir 299\n", "SATIR 299\n"))
	_ = abs

	// A binary summary does not.
	writeFixture(t, root, "bin.dat", "a\x00b\x00c")
	if res := read(t, w, "bin.dat"); res.IsError || !strings.Contains(res.Output, "ikili dosya") {
		t.Fatalf("binary read = %q", res.Output)
	}
	wantClass(t, edit(t, w, "bin.dat", "b", "x"), ClassNotRead)

	// Grep does not.
	writeFixture(t, root, "g.txt", "bulunacak\n")
	wantOK(t, run(t, NewGrep(w), map[string]any{"pattern": "bulunacak", "output_mode": "content"}))
	wantClass(t, edit(t, w, "g.txt", "bulunacak", "x"), ClassNotRead)

	// A failed Read (offset past the end), a directory and a missing file do not.
	writeFixture(t, root, "k.txt", "bir\n")
	wantClass(t, run(t, NewReadFile(w), map[string]any{"path": "k.txt", "offset": 50}), ClassInvalidInput)
	wantClass(t, edit(t, w, "k.txt", "bir", "x"), ClassNotRead)
	wantClass(t, read(t, w, "."), ClassInvalidInput)
	wantClass(t, read(t, w, "yok.txt"), ClassNotFound)
	if n := w.Files().size(); n != 1 {
		t.Fatalf("%d files recorded, want only the one real Read", n)
	}
}

func TestEmptyFileReadCounts(t *testing.T) {
	w, root := newTracked(t)
	abs := writeFixture(t, root, "bos.txt", "")
	wantClass(t, write(t, w, "bos.txt", "x"), ClassNotRead)
	wantOK(t, read(t, w, "bos.txt"))
	wantOK(t, write(t, w, "bos.txt", "x"))
	wantFile(t, abs, "x")
}

func TestStaleFileIsRefusedUntilReread(t *testing.T) {
	w, root := newTracked(t)
	abs := writeFixture(t, root, "r.go", "const x = 1\n")
	wantOK(t, read(t, w, "r.go"))

	// Someone else edits the file.
	if err := os.WriteFile(abs, []byte("const x = 1\nconst y = 7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := edit(t, w, "r.go", "const x = 1", "const x = 2")
	wantClass(t, res, ClassStaleFile)
	if res.Output != "stale_file: r.go son okumandan sonra değişti; Read ile yeniden oku" {
		t.Fatalf("message = %q", res.Output)
	}
	wantFile(t, abs, "const x = 1\nconst y = 7\n")

	wantOK(t, read(t, w, "r.go"))
	wantOK(t, edit(t, w, "r.go", "const x = 1", "const x = 2"))
	wantFile(t, abs, "const x = 2\nconst y = 7\n")
}

func TestTouchWithoutContentChangeIsNotStale(t *testing.T) {
	w, root := newTracked(t)
	abs := writeFixture(t, root, "r.go", "const x = 1\n")
	wantOK(t, read(t, w, "r.go"))
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(abs, later, later); err != nil {
		t.Fatal(err)
	}
	// Rewritten with identical bytes (git checkout, a no-op formatter).
	if err := os.WriteFile(abs, []byte("const x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantOK(t, edit(t, w, "r.go", "const x = 1", "const x = 2"))
}

func TestSameSizeSameMtimeDifferentContentIsStale(t *testing.T) {
	w, root := newTracked(t)
	abs := writeFixture(t, root, "r.go", "const x = 1\n")
	info, _ := os.Stat(abs)
	wantOK(t, read(t, w, "r.go"))
	if err := os.WriteFile(abs, []byte("const x = 9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(abs, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	wantClass(t, edit(t, w, "r.go", "const x = 9", "const x = 2"), ClassStaleFile)
	wantFile(t, abs, "const x = 9\n")
}

func TestReplacedFileWithSameBytesIsNotStale(t *testing.T) {
	w, root := newTracked(t)
	abs := writeFixture(t, root, "r.go", "const x = 1\n")
	wantOK(t, read(t, w, "r.go"))
	// `git checkout` style: a new file (new inode) with the same content.
	tmp := abs + ".tmp"
	if err := os.WriteFile(tmp, []byte("const x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, abs); err != nil {
		t.Fatal(err)
	}
	wantOK(t, edit(t, w, "r.go", "const x = 1", "const x = 2"))
}

func TestPartialReadCoversWholeFileDigest(t *testing.T) {
	w, root := newTracked(t)
	// Larger than the sniff block and the line buffer, with a BOM: the digest
	// Read takes while streaming must equal the one Edit takes of the bytes.
	var b strings.Builder
	b.WriteString("\xEF\xBB\xBF")
	for i := 0; i < 5000; i++ {
		fmt.Fprintf(&b, "line %d çğ\n", i)
	}
	b.WriteString(strings.Repeat("x", 300_000) + "\n")
	abs := writeFixture(t, root, "buyuk.txt", b.String())
	wantOK(t, run(t, NewReadFile(w), map[string]any{"path": "buyuk.txt", "offset": 1, "limit": 1}))
	wantOK(t, edit(t, w, "buyuk.txt", "line 4999 çğ", "line 4999 ok"))
	if got, _ := os.ReadFile(abs); !strings.Contains(string(got), "line 4999 ok") {
		t.Fatal("edit did not land")
	}
}

func TestConsecutiveEditsNeedNoReread(t *testing.T) {
	w, root := newTracked(t)
	abs := writeFixture(t, root, "r.go", "a\nb\nc\n")
	wantOK(t, read(t, w, "r.go"))
	wantOK(t, edit(t, w, "r.go", "a", "A"))
	wantOK(t, edit(t, w, "r.go", "b", "B"))
	wantOK(t, edit(t, w, "r.go", "c", "C"))
	wantFile(t, abs, "A\nB\nC\n")
}

func TestWriteThenEditAndEditThenWrite(t *testing.T) {
	w, root := newTracked(t)
	abs := writeFixture(t, root, "r.go", "eski\n")
	wantOK(t, read(t, w, "r.go"))
	wantOK(t, write(t, w, "r.go", "yeni\nikinci\n"))
	wantOK(t, edit(t, w, "r.go", "yeni", "YENI")) // Write -> Edit
	wantOK(t, write(t, w, "r.go", "son\n"))       // Edit -> Write
	wantFile(t, abs, "son\n")

	// A file the session created needs no Read either.
	wantOK(t, write(t, w, "olusan.txt", "bir\n"))
	wantOK(t, edit(t, w, "olusan.txt", "bir", "iki"))
}

func TestWriteRules(t *testing.T) {
	w, root := newTracked(t)
	abs := writeFixture(t, root, "var.txt", "kullanicinin\n")

	wantClass(t, write(t, w, "var.txt", "ezilecek\n"), ClassNotRead)
	wantFile(t, abs, "kullanicinin\n")

	wantOK(t, read(t, w, "var.txt"))
	if err := os.WriteFile(abs, []byte("kullanici sonradan degistirdi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantClass(t, write(t, w, "var.txt", "ezilecek\n"), ClassStaleFile)
	wantFile(t, abs, "kullanici sonradan degistirdi\n")

	wantOK(t, read(t, w, "var.txt"))
	wantOK(t, write(t, w, "var.txt", "tamam\n"))

	// New files, including in new directories, are free.
	wantOK(t, write(t, w, "yeni/alt/dosya.txt", "x\n"))
	wantFile(t, filepath.Join(root, "yeni/alt/dosya.txt"), "x\n")
}

func TestWriteRecreatesDeletedFile(t *testing.T) {
	w, root := newTracked(t)
	abs := writeFixture(t, root, "r.txt", "bir\n")
	wantOK(t, read(t, w, "r.txt"))
	if err := os.Remove(abs); err != nil {
		t.Fatal(err)
	}
	wantOK(t, write(t, w, "r.txt", "iki\n"))
	wantFile(t, abs, "iki\n")
	wantOK(t, edit(t, w, "r.txt", "iki", "uc"))
}

func TestWriteRefusesFileThatAppearedAfterTheCheck(t *testing.T) {
	// The exclusive create is what closes the window between "no such file"
	// and the write; drive it directly.
	w, root := newTracked(t)
	abs := filepath.Join(root, "yarisan.txt")
	writeFixture(t, root, "yarisan.txt", "baskasi yazdi\n")
	err := w.commit(fileCommit{abs: abs, content: []byte("ezme\n"), exclusive: true})
	if err == nil || !os.IsExist(err) {
		t.Fatalf("commit over an appeared file = %v, want exists", err)
	}
	wantFile(t, abs, "baskasi yazdi\n")
}

func TestPathSpellingsFindTheSameRecord(t *testing.T) {
	w, root := newTracked(t)
	abs := writeFixture(t, root, "d/r.txt", "bir\n")

	// Relative read, absolute edit.
	wantOK(t, read(t, w, "d/r.txt"))
	wantOK(t, edit(t, w, abs, "bir", "iki"))
	// Unclean relative spelling.
	wantOK(t, edit(t, w, "./d/../d/r.txt", "iki", "uc"))

	// Through a symlink.
	if err := os.Symlink(filepath.Join(root, "d"), filepath.Join(root, "link")); err != nil {
		t.Skipf("symlink: %v", err)
	}
	wantOK(t, edit(t, w, "link/r.txt", "uc", "dort"))
	other := writeFixture(t, root, "d/o.txt", "bir\n")
	wantOK(t, read(t, w, "link/o.txt"))
	wantOK(t, edit(t, w, "d/o.txt", "bir", "iki"))
	wantFile(t, other, "iki\n")
}

func TestDifferentFileWithSameContentIsNotRead(t *testing.T) {
	w, root := newTracked(t)
	writeFixture(t, root, "a.txt", "ayni\n")
	b := writeFixture(t, root, "b.txt", "ayni\n")
	wantOK(t, read(t, w, "a.txt"))
	wantClass(t, edit(t, w, "b.txt", "ayni", "x"), ClassNotRead)
	wantFile(t, b, "ayni\n")
}

func TestHardLinkIsTheSameFile(t *testing.T) {
	w, root := newTracked(t)
	a := writeFixture(t, root, "a.txt", "ayni\n")
	if err := os.Link(a, filepath.Join(root, "b.txt")); err != nil {
		t.Skipf("hard link: %v", err)
	}
	wantOK(t, read(t, w, "a.txt"))
	wantOK(t, edit(t, w, "b.txt", "ayni", "x"))
}

func TestCaseVariantOfTheSameFile(t *testing.T) {
	w, root := newTracked(t)
	abs := writeFixture(t, root, "Dosya.txt", "bir\n")
	if _, err := os.Stat(filepath.Join(root, "DOSYA.TXT")); err != nil {
		t.Skip("case-sensitive file system: a different spelling is a different file")
	}
	if runtime.GOOS == "linux" {
		t.Skip("case-insensitive mount on linux is not a supported test setup")
	}
	wantOK(t, read(t, w, "dosya.txt"))
	// The real path strings differ; the same-file match must still find it.
	wantOK(t, edit(t, w, "DOSYA.TXT", "bir", "iki"))
	wantFile(t, abs, "iki\n")
}

func TestSessionsDoNotShareReads(t *testing.T) {
	root := t.TempDir()
	m := NewFileStateManager()
	a := trackedWorkdir(t, root, m, "A")
	b := trackedWorkdir(t, root, m, "B")
	writeFixture(t, a.Root(), "r.txt", "bir\n")
	wantOK(t, read(t, a, "r.txt"))
	wantClass(t, edit(t, b, "r.txt", "bir", "iki"), ClassNotRead)
	wantOK(t, edit(t, a, "r.txt", "bir", "iki"))
	// B's own read now counts for B, and A's later edit made B's view stale.
	wantClass(t, edit(t, b, "r.txt", "iki", "uc"), ClassNotRead)
	wantOK(t, read(t, b, "r.txt"))
	wantOK(t, edit(t, a, "r.txt", "iki", "uc"))
	wantClass(t, edit(t, b, "r.txt", "uc", "dort"), ClassStaleFile)
}

func TestRecordSurvivesRebuiltWorkdirsOfTheSameSession(t *testing.T) {
	root := t.TempDir()
	m := NewFileStateManager()
	turn1 := trackedWorkdir(t, root, m, "S")
	writeFixture(t, turn1.Root(), "r.txt", "bir\n")
	wantOK(t, read(t, turn1, "r.txt"))

	turn2 := trackedWorkdir(t, root, m, "S") // a fresh Build: new Workdir, same manager
	wantOK(t, edit(t, turn2, "r.txt", "bir", "iki"))
	turn3 := trackedWorkdir(t, root, m, "S")
	wantOK(t, edit(t, turn3, "r.txt", "iki", "uc"))

	other := trackedWorkdir(t, root, m, "T")
	wantClass(t, edit(t, other, "r.txt", "uc", "dort"), ClassNotRead)
}

func TestWithoutManagerBehaviourIsUnchanged(t *testing.T) {
	root := t.TempDir()
	w, err := NewWorkdir(root)
	if err != nil {
		t.Fatal(err)
	}
	abs := writeFixture(t, w.Root(), "r.txt", "bir\n")
	wantOK(t, edit(t, w, "r.txt", "bir", "iki"))
	wantOK(t, write(t, w, "r.txt", "uc\n"))
	wantFile(t, abs, "uc\n")
	if w.Files().Enabled() {
		t.Fatal("rule is on without a manager")
	}
	// Reading records nothing without a manager.
	wantOK(t, read(t, w, "r.txt"))
	if w.Files().size() != 0 {
		t.Fatal("a record appeared without a manager")
	}
}

func TestFileStateLimits(t *testing.T) {
	t.Run("files per session: least recently used goes first", func(t *testing.T) {
		root := t.TempDir()
		w := trackedWorkdir(t, root, NewFileStateManagerWithLimits(0, 3), "s")
		for _, n := range []string{"a", "b", "c"} {
			writeFixture(t, w.Root(), n+".txt", n+"\n")
			wantOK(t, read(t, w, n+".txt"))
		}
		// Touch a so b is now the oldest.
		wantOK(t, edit(t, w, "a.txt", "a", "A"))
		writeFixture(t, w.Root(), "d.txt", "d\n")
		wantOK(t, read(t, w, "d.txt"))
		if n := w.Files().size(); n != 3 {
			t.Fatalf("%d entries, limit is 3", n)
		}
		wantClass(t, edit(t, w, "b.txt", "b", "B"), ClassNotRead) // forgotten: safe side
		wantOK(t, edit(t, w, "a.txt", "A", "AA"))
		wantOK(t, edit(t, w, "c.txt", "c", "C"))
		wantOK(t, edit(t, w, "d.txt", "d", "D"))
	})
	t.Run("sessions: least recently used goes first", func(t *testing.T) {
		root := t.TempDir()
		m := NewFileStateManagerWithLimits(2, 0)
		ws := map[string]*Workdir{}
		for _, id := range []string{"s1", "s2"} {
			ws[id] = trackedWorkdir(t, root, m, id)
		}
		writeFixture(t, root, "r.txt", "x\n")
		wantOK(t, read(t, ws["s1"], "r.txt"))
		wantOK(t, read(t, ws["s2"], "r.txt"))
		wantOK(t, edit(t, ws["s1"], "r.txt", "x", "y")) // s1 used again; s2 is oldest
		s3 := trackedWorkdir(t, root, m, "s3")
		wantOK(t, read(t, s3, "r.txt"))
		if len(m.bySess) != 2 {
			t.Fatalf("%d sessions kept, limit is 2", len(m.bySess))
		}
		wantClass(t, edit(t, ws["s2"], "r.txt", "y", "z"), ClassNotRead)
	})
}

func TestFilesOverTheHashLimitFallBackToSizeAndMtime(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a 17 MiB file")
	}
	w, root := newTracked(t)
	big := strings.Repeat("0123456789abcdef\n", (FileStateHashMaxBytes/17)+1000)
	abs := writeFixture(t, root, "dev.log", big+"son satir\n")
	if info, _ := os.Stat(abs); info.Size() <= FileStateHashMaxBytes {
		t.Fatalf("fixture is %d bytes, needs to exceed %d", info.Size(), FileStateHashMaxBytes)
	}
	wantClass(t, edit(t, w, "dev.log", "son satir", "x"), ClassNotRead)
	wantOK(t, run(t, NewReadFile(w), map[string]any{"path": "dev.log", "offset": 1, "limit": 3}))
	wantOK(t, edit(t, w, "dev.log", "son satir", "SON satir")) // refreshed by the edit

	// Unhashed: a change of size is caught, as is a later mtime ...
	info, _ := os.Stat(abs)
	f, err := os.OpenFile(abs, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("ek\n")
	f.Close()
	wantClass(t, edit(t, w, "dev.log", "SON satir", "x"), ClassStaleFile)
	wantOK(t, read(t, w, "dev.log")) // paging cap: fine, partial counts
	later := info.ModTime().Add(time.Hour)
	if err := os.Chtimes(abs, later, later); err != nil {
		t.Fatal(err)
	}
	wantClass(t, edit(t, w, "dev.log", "SON satir", "x"), ClassStaleFile)
	// ... while a same-size same-mtime rewrite is the documented gap.
}

func TestFileStateConcurrency(t *testing.T) {
	root := t.TempDir()
	m := NewFileStateManagerWithLimits(4, 8)
	var wg sync.WaitGroup
	for s := 0; s < 6; s++ {
		for f := 0; f < 4; f++ {
			wg.Add(1)
			go func(s, f int) {
				defer wg.Done()
				w, err := NewWorkdir(root)
				if err != nil {
					t.Error(err)
					return
				}
				w.ConfigureFiles(FileScope{Manager: m, Session: fmt.Sprintf("s%d", s)})
				name := fmt.Sprintf("f%d-%d.txt", s, f)
				if err := os.WriteFile(filepath.Join(root, name), []byte("0\n"), 0o644); err != nil {
					t.Error(err)
					return
				}
				for i := 0; i < 20; i++ {
					res := run(t, NewReadFile(w), map[string]any{"path": name})
					if res.IsError {
						t.Error(res.Output)
						return
					}
					cur, err := os.ReadFile(filepath.Join(root, name))
					if err != nil {
						t.Error(err)
						return
					}
					old := strings.TrimSpace(string(cur))
					// Eviction may make this not_read; anything else is a bug.
					r := run(t, NewEditFile(w), map[string]any{"path": name, "old_string": old, "new_string": old + "1"})
					if r.IsError && !strings.HasPrefix(r.Output, ClassNotRead) {
						t.Errorf("edit %s: %s", name, r.Output)
						return
					}
				}
			}(s, f)
		}
	}
	wg.Wait()
}

// TestParallelEditsOfOneFileAllLand: two Edits of the same file running at
// once used to read the same old bytes, both pass the check, and the second
// write dropped the first one's change. Under the file lock each waits for
// the other and edits its result.
func TestParallelEditsOfOneFileAllLand(t *testing.T) {
	for _, tracked := range []bool{true, false} {
		t.Run(fmt.Sprintf("tracked=%v", tracked), func(t *testing.T) {
			root := t.TempDir()
			var w *Workdir
			if tracked {
				w = trackedWorkdir(t, root, NewFileStateManager(), "s1")
			} else {
				var err error
				if w, err = NewWorkdir(root); err != nil {
					t.Fatal(err)
				}
			}
			const n = 16
			var content strings.Builder
			for i := 0; i < n; i++ {
				fmt.Fprintf(&content, "K%02d=eski\n", i)
			}
			path := filepath.Join(w.Root(), "ayar.env")
			if err := os.WriteFile(path, []byte(content.String()), 0o644); err != nil {
				t.Fatal(err)
			}
			wantOK(t, read(t, w, "ayar.env"))

			start := make(chan struct{})
			results := make([]Result, n)
			var wg sync.WaitGroup
			for i := 0; i < n; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					<-start
					results[i] = run(t, NewEditFile(w), map[string]any{
						"path": "ayar.env", "old_string": fmt.Sprintf("K%02d=eski", i), "new_string": fmt.Sprintf("K%02d=yeni", i),
					})
				}(i)
			}
			close(start)
			wg.Wait()
			for i, res := range results {
				if res.IsError {
					t.Fatalf("edit %d failed: %s", i, res.Output)
				}
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(string(data), "=yeni"); got != n {
				t.Fatalf("%d of %d parallel edits survived:\n%s", got, n, data)
			}
		})
	}
}
