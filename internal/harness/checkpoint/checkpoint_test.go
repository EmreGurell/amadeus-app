package checkpoint

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func openTest(t *testing.T, limits Limits) *Store {
	t.Helper()
	s, err := OpenWithLimits(filepath.Join(t.TempDir(), "checkpoints"), limits)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// workdir returns a resolved temp dir (recorded paths are resolved ones).
func workdir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// write does what tools.Workdir.commit does around a write.
func write(t *testing.T, rec *Recorder, path, content string) {
	t.Helper()
	done := rec.Before(path)
	err := os.WriteFile(path, []byte(content), 0o644)
	done([]byte(content), err == nil)
	if err != nil {
		t.Fatal(err)
	}
}

func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func content(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "<yok>"
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRestoreSecondOfTwoTurnsUndoesOnlyIt(t *testing.T) {
	s, w := openTest(t, Limits{}), workdir(t)
	a, b := filepath.Join(w, "a"), filepath.Join(w, "b")
	put(t, a, "a0")
	rec := s.Recorder("s", "t1")
	write(t, rec, a, "a1")
	rec.BeginTurn("t2")
	write(t, rec, a, "a2")
	write(t, rec, b, "b2")

	rep, err := s.Restore("s", "t2", RestoreOptions{})
	if err != nil {
		t.Fatalf("%v %+v", err, rep)
	}
	if got := content(t, a); got != "a1" {
		t.Errorf("a = %q, want a1", got)
	}
	if got := content(t, b); got != "<yok>" {
		t.Errorf("b = %q, want deleted", got)
	}
	if len(rep.Undone) != 1 || rep.Undone[0] != "t2" {
		t.Errorf("undone = %v", rep.Undone)
	}
	list, _ := s.List("s")
	status := map[string]string{}
	for _, r := range list {
		status[r.TurnID] = r.Status
	}
	if status["t1"] != StatusActive || status["t2"] != StatusRestored || status[rep.RestoreID] != StatusActive {
		t.Errorf("statuses = %v", status)
	}
}

func TestRestoreFirstOfTwoTurnsUndoesBothToTheOldestPreImage(t *testing.T) {
	s, w := openTest(t, Limits{}), workdir(t)
	a, b, c := filepath.Join(w, "a"), filepath.Join(w, "b"), filepath.Join(w, "c")
	put(t, a, "a0")
	put(t, c, "c0")
	rec := s.Recorder("s", "t1")
	write(t, rec, a, "a1")
	write(t, rec, b, "b1")
	rec.BeginTurn("t2")
	write(t, rec, a, "a2")
	write(t, rec, b, "b2")
	write(t, rec, c, "c2")

	rep, err := s.Restore("s", "t1", RestoreOptions{})
	if err != nil {
		t.Fatalf("%v %+v", err, rep)
	}
	for p, want := range map[string]string{a: "a0", b: "<yok>", c: "c0"} {
		if got := content(t, p); got != want {
			t.Errorf("%s = %q, want %q", filepath.Base(p), got, want)
		}
	}
	if strings.Join(rep.Undone, ",") != "t2,t1" {
		t.Errorf("undone = %v, want newest first", rep.Undone)
	}
	if _, err := s.Restore("s", "t2", RestoreOptions{}); !errors.Is(err, ErrAlreadyRestored) {
		t.Errorf("restoring an undone later turn = %v", err)
	}
}

func TestRestoreConflictChangesNothingUnlessForced(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(p string)
	}{
		{"edited", func(p string) { _ = os.WriteFile(p, []byte("elle"), 0o644) }},
		{"deleted", func(p string) { _ = os.Remove(p) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, w := openTest(t, Limits{}), workdir(t)
			a, b := filepath.Join(w, "a"), filepath.Join(w, "b")
			put(t, a, "a0")
			put(t, b, "b0")
			rec := s.Recorder("s", "t1")
			write(t, rec, a, "a1")
			write(t, rec, b, "b1")
			tc.mutate(a)
			beforeA := content(t, a)

			rep, err := s.Restore("s", "t1", RestoreOptions{})
			if !errors.Is(err, ErrConflict) || rep.Applied {
				t.Fatalf("err = %v, report %+v", err, rep)
			}
			if len(rep.Conflicts) != 1 || rep.Conflicts[0].Path != a {
				t.Fatalf("conflicts = %+v", rep.Conflicts)
			}
			if content(t, a) != beforeA || content(t, b) != "b1" {
				t.Fatal("a conflicting restore changed files")
			}
			if list, _ := s.List("s"); len(list) != 1 || list[0].Status != StatusActive {
				t.Fatalf("a refused restore left records %+v", list)
			}

			rep, err = s.Restore("s", "t1", RestoreOptions{Force: true})
			if err != nil || !rep.Applied || !rep.Forced {
				t.Fatalf("forced: %v %+v", err, rep)
			}
			if content(t, a) != "a0" || content(t, b) != "b0" {
				t.Fatalf("forced restore: a=%q b=%q", content(t, a), content(t, b))
			}
		})
	}
}

func TestRestoreOfARestoreReappliesAndRestoringTwiceIsRefused(t *testing.T) {
	s, w := openTest(t, Limits{}), workdir(t)
	a, b := filepath.Join(w, "a"), filepath.Join(w, "b")
	put(t, a, "a0")
	if err := os.Chmod(a, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := s.Recorder("s", "t1")
	write(t, rec, a, "a1")
	write(t, rec, b, "b1")

	first, err := s.Restore("s", "t1", RestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Restore("s", "t1", RestoreOptions{}); !errors.Is(err, ErrAlreadyRestored) {
		t.Fatalf("second restore of t1 = %v", err)
	}
	if first.RestoreID == "" {
		t.Fatal("no restore record")
	}
	// Undo the undo: the turn's changes come back, and t1 is active again.
	again, err := s.Restore("s", first.RestoreID, RestoreOptions{})
	if err != nil {
		t.Fatalf("%v %+v", err, again)
	}
	if content(t, a) != "a1" || content(t, b) != "b1" {
		t.Fatalf("redo: a=%q b=%q", content(t, a), content(t, b))
	}
	if info, _ := os.Stat(a); info.Mode().Perm() != 0o755 {
		t.Errorf("redo mode = %v", info.Mode().Perm())
	}
	if _, err := s.Restore("s", first.RestoreID, RestoreOptions{}); !errors.Is(err, ErrAlreadyRestored) {
		t.Fatalf("restoring the restore twice = %v", err)
	}
	if latest, ok := s.LatestTurn("s"); !ok || latest.TurnID != "t1" {
		t.Fatalf("t1 not active again: %+v %v", latest, ok)
	}
	// And t1 can be undone once more.
	if _, err := s.Restore("s", "t1", RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	if content(t, a) != "a0" || content(t, b) != "<yok>" {
		t.Fatalf("third: a=%q b=%q", content(t, a), content(t, b))
	}
}

func TestPreImageNotTakenStillWritesAndReportsMissing(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs unix permissions, not root")
	}
	s, w := openTest(t, Limits{}), workdir(t)
	a := filepath.Join(w, "a")
	put(t, a, "a0")
	rec := s.Recorder("s", "t1")
	// Make the turn's files/ directory unwritable before the first write.
	unlock := s.lockSession("s")
	r, err := s.turnRecord(s.cacheLocked("s"), "s", "t1", recordMeta{})
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	files := filepath.Join(r.dir, filesDir)
	if err := os.Chmod(files, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(files, 0o700) })

	write(t, rec, a, "a1")
	if content(t, a) != "a1" {
		t.Fatal("the write was blocked")
	}
	list, _ := s.List("s")
	if len(list) != 1 || list[0].MissingCount != 1 || list[0].Files[0].Missing != MissingError {
		t.Fatalf("list = %+v", list)
	}
	rep, err := s.Restore("s", "t1", RestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Skipped) != 1 || !strings.Contains(rep.Skipped[0].Reason, "eksik") || content(t, a) != "a1" {
		t.Fatalf("report = %+v, a=%q", rep, content(t, a))
	}
}

func TestPreImageSizeLimit(t *testing.T) {
	s, w := openTest(t, Limits{MaxFileBytes: 8}), workdir(t)
	small, big := filepath.Join(w, "small"), filepath.Join(w, "big")
	put(t, small, "12345678")
	put(t, big, "123456789")
	rec := s.Recorder("s", "t1")
	write(t, rec, small, "x")
	write(t, rec, big, "y")
	rep, err := s.Restore("s", "t1", RestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if content(t, small) != "12345678" || content(t, big) != "y" {
		t.Fatalf("small=%q big=%q", content(t, small), content(t, big))
	}
	if len(rep.Skipped) != 1 || rep.Skipped[0].Path != big || !strings.Contains(rep.Skipped[0].Reason, "büyük") {
		t.Fatalf("skipped = %+v", rep.Skipped)
	}
}

func TestSessionLimitsDropOldestTurns(t *testing.T) {
	s, w := openTest(t, Limits{MaxSessionTurns: 3, MaxSessionBytes: 25}), workdir(t)
	rec := s.Recorder("s", "t0")
	for i := 0; i < 5; i++ {
		rec.BeginTurn("t" + string(rune('0'+i)))
		p := filepath.Join(w, "f"+string(rune('0'+i)))
		put(t, p, "0123456789") // 10 bytes of pre-image each
		write(t, rec, p, "x")
	}
	list, _ := s.List("s")
	if len(list) > 3 {
		t.Fatalf("%d records, want at most 3", len(list))
	}
	var bytes int64
	ids := []string{}
	for _, r := range list {
		ids = append(ids, r.TurnID)
	}
	all, _ := s.loadSession("s")
	for _, r := range all {
		bytes += r.m.preBytes()
	}
	if bytes > 25 {
		t.Fatalf("session keeps %d pre-image bytes, limit 25", bytes)
	}
	if ids[0] != "t4" {
		t.Fatalf("newest dropped: %v", ids)
	}
	if _, err := s.Restore("s", "t0", RestoreOptions{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("oldest turn still restorable: %v", err)
	}
	// One turn bigger than the whole session limit: recorded, not kept.
	big := filepath.Join(w, "big")
	put(t, big, strings.Repeat("z", 30))
	rec.BeginTurn("t9")
	write(t, rec, big, "k")
	all, _ = s.loadSession("s")
	last := all[len(all)-1].m
	if last.TurnID != "t9" || last.Files[0].Missing != MissingSessionLimit {
		t.Fatalf("last record = %+v", last)
	}
}

// Session and turn ids are never path components: whatever they hold, every
// record lands directly under <root>/<session>/<turn>.
func TestIDsCannotEscapeTheRoot(t *testing.T) {
	s, w := openTest(t, Limits{}), workdir(t)
	ids := []string{"../x", "../../etc", "/abs/path", `..\x`, ".", "..", strings.Repeat("u", 5000), "a/b", "ÇOK-uzun-ğüşiöç", "x\x00y"}
	for i, sid := range ids {
		for j, tid := range ids {
			if i%3 != j%3 {
				continue
			}
			p := filepath.Join(w, "f")
			rec := s.Recorder(sid, tid)
			write(t, rec, p, sid+tid)
			if _, err := s.Restore(sid, tid, RestoreOptions{Force: true}); err != nil {
				t.Fatalf("restore %q/%q: %v", sid, tid, err)
			}
		}
	}
	// Empty ids: no recorder, nothing restorable.
	if s.Recorder("", "t") != nil {
		t.Fatal("recorder for an empty session id")
	}
	if _, err := s.Restore("s", "", RestoreOptions{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty turn id: %v", err)
	}
	if rec := s.Recorder("s", ""); rec.TurnID() == "" {
		t.Fatal("empty turn id not generated")
	}
	err := filepath.Walk(filepath.Dir(s.Dir()), func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(s.Dir(), p)
		if rel == "." || p == filepath.Dir(s.Dir()) {
			return nil
		}
		if strings.HasPrefix(rel, "..") {
			return errors.New("outside the root: " + p)
		}
		parts := strings.Split(rel, string(filepath.Separator))
		if len(parts) > 4 || len(filepath.Base(p)) > 100 {
			return errors.New("unexpected path: " + rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if names, _ := os.ReadDir(filepath.Dir(s.Dir())); len(names) != 1 {
		t.Fatalf("something next to the root: %v", names)
	}
}

func TestDirsAndFilesArePrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix modes")
	}
	s, w := openTest(t, Limits{}), workdir(t)
	p := filepath.Join(w, "a")
	put(t, p, "a0")
	write(t, s.Recorder("s", "t"), p, "a1")
	_ = filepath.Walk(s.Dir(), func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		want := os.FileMode(0o600)
		if info.IsDir() {
			want = 0o700
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s mode %v, want %v", path, info.Mode().Perm(), want)
		}
		return nil
	})
}

func TestSweepRemovesOldRecordsOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "checkpoints")
	now := time.Now()
	clock := now.Add(-10 * 24 * time.Hour)
	s, err := openAt(dir, Limits{}, func() time.Time { return clock })
	if err != nil {
		t.Fatal(err)
	}
	w := workdir(t)
	p := filepath.Join(w, "a")
	put(t, p, "a0")
	write(t, s.Recorder("eski", "t"), p, "a1")
	clock = now
	write(t, s.Recorder("yeni", "t"), p, "a2")
	// The old session dir itself must look old too.
	old := s.sessionDir("eski")
	_ = os.Chtimes(old, now.Add(-10*24*time.Hour), now.Add(-10*24*time.Hour))

	// A symlink planted in the root is never followed by the sweep.
	victim := t.TempDir()
	put(t, filepath.Join(victim, "keep"), "x")
	_ = os.Symlink(victim, filepath.Join(s.Dir(), "link"))

	s2, err := openAt(dir, Limits{}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if list, _ := s2.List("eski"); len(list) != 0 {
		t.Errorf("old record kept: %+v", list)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("empty old session dir kept: %v", err)
	}
	if list, _ := s2.List("yeni"); len(list) != 1 {
		t.Errorf("recent record swept: %+v", list)
	}
	if _, err := os.Stat(filepath.Join(victim, "keep")); err != nil {
		t.Errorf("sweep followed a symlink: %v", err)
	}
}

func TestOpenRefusesUnsafeRoots(t *testing.T) {
	if _, err := Open(""); err == nil {
		t.Error("empty root accepted")
	}
	if _, err := Open("/"); err == nil {
		t.Error("filesystem root accepted")
	}
	if home, err := os.UserHomeDir(); err == nil {
		if _, err := Open(home); err == nil {
			t.Error("home accepted")
		}
	}
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	if _, err := Open(link); err == nil {
		t.Error("symlinked root accepted")
	}
	// A relative root is made absolute.
	t.Chdir(t.TempDir())
	s, err := Open("rel/checkpoints")
	if err != nil || !filepath.IsAbs(s.Dir()) {
		t.Fatalf("relative root: %v %v", s, err)
	}
}

func TestRestoreRefusedWhileBusy(t *testing.T) {
	s, w := openTest(t, Limits{}), workdir(t)
	p := filepath.Join(w, "a")
	write(t, s.Recorder("s", "t"), p, "x")
	if _, err := s.Restore("s", "t", RestoreOptions{Busy: func() bool { return true }}); !errors.Is(err, ErrBusy) {
		t.Fatalf("busy: %v", err)
	}
	if content(t, p) != "x" {
		t.Fatal("busy restore changed the file")
	}
	if _, err := s.Restore("nope", "t", RestoreOptions{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown session: %v", err)
	}
	if _, err := s.Restore("s", "nope", RestoreOptions{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown turn: %v", err)
	}
}

// A restore and writes of the same session, and two restores, never
// interleave: run with -race.
func TestConcurrentRestoresAndWrites(t *testing.T) {
	s, w := openTest(t, Limits{}), workdir(t)
	paths := []string{filepath.Join(w, "a"), filepath.Join(w, "b"), filepath.Join(w, "c")}
	for _, p := range paths {
		put(t, p, "0")
	}
	rec := s.Recorder("s", "t1")
	for _, p := range paths {
		write(t, rec, p, "1")
	}
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Restore("s", "t1", RestoreOptions{Force: true})
			results <- err
		}()
	}
	other := s.Recorder("s", "t2")
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := filepath.Join(w, "w"+string(rune('0'+i)))
			done := other.Before(p)
			err := os.WriteFile(p, []byte("w"), 0o644)
			done([]byte("w"), err == nil)
		}(i)
	}
	wg.Wait()
	close(results)
	ok := 0
	for err := range results {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrAlreadyRestored):
		default:
			t.Errorf("restore: %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d restores applied, want exactly 1", ok)
	}
	for _, p := range paths {
		if content(t, p) != "0" {
			t.Errorf("%s = %q", p, content(t, p))
		}
	}
}

// A file whose parent directory became a symlink since is not written
// through it, even with force.
func TestRestoreDoesNotWriteThroughASwappedDirectory(t *testing.T) {
	s, w := openTest(t, Limits{}), workdir(t)
	sub := filepath.Join(w, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(sub, "f")
	put(t, p, "0")
	write(t, s.Recorder("s", "t"), p, "1")
	outside := t.TempDir()
	if err := os.RemoveAll(sub); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, sub); err != nil {
		t.Skip(err)
	}
	rep, err := s.Restore("s", "t", RestoreOptions{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Skipped) != 1 || !strings.Contains(rep.Skipped[0].Reason, "üst dizin") {
		t.Fatalf("report = %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(outside, "f")); !os.IsNotExist(err) {
		t.Fatal("restore wrote outside through the symlink")
	}
}
