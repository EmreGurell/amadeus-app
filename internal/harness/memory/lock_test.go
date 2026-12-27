package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Kabul 5: two stores on one directory (two processes) add at the same
// time; every entry ends up in the file. Before the lock the last whole-file
// write won and the others' entries were lost.
func TestConcurrentAddsFromTwoStoresKeepEveryEntry(t *testing.T) {
	a := newStore(t)
	b, err := Open(a.Dir())
	if err != nil {
		t.Fatal(err)
	}
	agent, _ := AgentScope("a")
	const per = 40
	var wg sync.WaitGroup
	errs := make(chan error, 4*per)
	for w, s := range []*Store{a, b, a, b} {
		wg.Add(1)
		go func(w int, s *Store) {
			defer wg.Done()
			for i := 0; i < per; i++ {
				for _, sc := range []Scope{Shared(), agent} {
					if _, err := s.Apply(sc, FileMemory, Edit{Action: ActionAdd, Content: fmt.Sprintf("w%d-%02d", w, i)}); err != nil {
						errs <- err
						return
					}
				}
			}
		}(w, s)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	for _, sc := range []Scope{Shared(), agent} {
		got := readScope(t, a, sc, FileMemory)
		lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
		if len(lines) != 4*per {
			t.Fatalf("%s: %d entries, want %d", sc.Layer, len(lines), 4*per)
		}
		seen := map[string]bool{}
		for _, l := range lines {
			seen[l] = true
		}
		for w := 0; w < 4; w++ {
			for i := 0; i < per; i++ {
				if e := fmt.Sprintf("w%d-%02d", w, i); !seen[e] {
					t.Fatalf("%s lost %s", sc.Layer, e)
				}
			}
		}
	}
}

// Another Store on the root holds the lock past the wait: a named error, not
// before the wait ran out, the file unchanged. No upper bound on the time: a
// loaded machine may be slow to return, which is not what is tested.
func TestLockWaitRunsOut(t *testing.T) {
	a := newStore(t)
	_ = a.Write(FileMemory, "önce")
	b, err := Open(a.Dir())
	if err != nil {
		t.Fatal(err)
	}
	release, err := b.lock()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	const wait = 50 * time.Millisecond
	a.lockWait = wait
	start := time.Now()
	_, err = a.Apply(Shared(), FileMemory, Edit{Action: ActionAdd, Content: "sonra"})
	if !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("Apply under a held lock = %v, want ErrLockTimeout", err)
	}
	if d := time.Since(start); d < wait {
		t.Fatalf("gave up after %v, before the %v wait", d, wait)
	}
	if got := readScope(t, a, Shared(), FileMemory); got != "önce" {
		t.Fatalf("file changed: %q", got)
	}
}

// Another process holds the flock (an open file description of its own, no
// shared in-process lock): the same named error after the wait.
func TestFlockWaitRunsOut(t *testing.T) {
	if !crossProcessLock {
		t.Skip("bu platformda süreçler arası kilit yok")
	}
	a := newStore(t)
	_ = a.Write(FileMemory, "önce")
	f, err := os.OpenFile(filepath.Join(a.Dir(), lockFileName), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if ok, err := tryFileLock(f); !ok || err != nil {
		t.Fatalf("flock = %v, %v", ok, err)
	}
	defer unlockFile(f)
	const wait = 50 * time.Millisecond
	a.lockWait = wait
	start := time.Now()
	_, err = a.Apply(Shared(), FileMemory, Edit{Action: ActionAdd, Content: "sonra"})
	if !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("Apply under a held flock = %v, want ErrLockTimeout", err)
	}
	if d := time.Since(start); d < wait {
		t.Fatalf("gave up after %v, before the %v wait", d, wait)
	}
	if got := readScope(t, a, Shared(), FileMemory); got != "önce" {
		t.Fatalf("file changed: %q", got)
	}
	// The in-process lock was given back with the timeout.
	_ = unlockFile(f)
	mustApply(t, a, Shared(), FileMemory, Edit{Action: ActionAdd, Content: "sonra"})
}

// lateAfter is a clock for lock(): the first n readings are t0, every later
// one is an hour past it. lock() reads the clock once for the deadline, then
// once after each lock it takes (the root's, then the flock), so n picks the
// acquisition that finds the deadline gone. No real wait is involved.
func lateAfter(n int) func() time.Time {
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	calls := 0
	return func() time.Time {
		calls++
		if calls <= n {
			return t0
		}
		return t0.Add(time.Hour)
	}
}

// assertNoLockLeft: the root's lock and the flock are free right away -
// another Store on the root takes the lock, and the timed-out Store itself
// writes.
func assertNoLockLeft(t *testing.T, s *Store) {
	t.Helper()
	s.now = nil
	if s.fileLock {
		f, err := os.OpenFile(filepath.Join(s.Dir(), lockFileName), os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		ok, err := tryFileLock(f)
		if !ok || err != nil {
			f.Close()
			t.Fatalf("flock still held after the timeout: %v, %v", ok, err)
		}
		_ = unlockFile(f)
		f.Close()
	}
	other, err := Open(s.Dir())
	if err != nil {
		t.Fatal(err)
	}
	other.fileLock = s.fileLock
	other.lockWait = time.Millisecond
	release, err := other.lock()
	if err != nil {
		t.Fatalf("another Store after the timeout: %v", err)
	}
	release()
	s.lockWait = time.Millisecond
	mustApply(t, s, Shared(), FileMemory, Edit{Action: ActionAdd, Content: "sonra"})
}

// F2: the root's lock comes free just as the wait runs out and the select
// takes it. The deadline is checked once the lock is held: past it, the
// lock is given back and the write fails with ErrLockTimeout, the file
// untouched.
func TestRootLockTakenPastTheDeadlineTimesOut(t *testing.T) {
	s := newStore(t)
	_ = s.Write(FileMemory, "önce\n")
	noFileLock(s)
	s.now = lateAfter(1) // the deadline; the root lock is taken late
	_, err := s.Apply(Shared(), FileMemory, Edit{Action: ActionAdd, Content: "geç"})
	if !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("Apply with the root lock taken past the deadline = %v, want ErrLockTimeout", err)
	}
	if got := readScope(t, s, Shared(), FileMemory); got != "önce\n" {
		t.Fatalf("file changed: %q", got)
	}
	assertNoLockLeft(t, s)
}

// F2: the last flock attempt succeeds after the deadline. Past it, both the
// flock and the root's lock are given back and the write fails.
func TestFlockTakenPastTheDeadlineTimesOut(t *testing.T) {
	if !crossProcessLock {
		t.Skip("bu platformda süreçler arası kilit yok")
	}
	s := newStore(t)
	_ = s.Write(FileMemory, "önce\n")
	s.now = lateAfter(2) // the deadline, the root lock in time; the flock late
	_, err := s.Apply(Shared(), FileMemory, Edit{Action: ActionAdd, Content: "geç"})
	if !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("Apply with the flock taken past the deadline = %v, want ErrLockTimeout", err)
	}
	if got := readScope(t, s, Shared(), FileMemory); got != "önce\n" {
		t.Fatalf("file changed: %q", got)
	}
	assertNoLockLeft(t, s)
}

// The lock file is private and empty: it never carries memory content.
func TestLockFileIsPrivateAndEmpty(t *testing.T) {
	s := newStore(t)
	mustApply(t, s, Shared(), FileMemory, Edit{Action: ActionAdd, Content: "gizli olmayan ama özel not"})
	info, err := os.Stat(filepath.Join(s.Dir(), lockFileName))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 || info.Size() != 0 {
		t.Fatalf("lock file mode %v size %d", info.Mode().Perm(), info.Size())
	}
}
