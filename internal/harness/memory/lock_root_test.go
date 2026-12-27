package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// noFileLock is the lock_other path on any platform: the stores take only
// the in-process lock, as on Windows. Production behaviour is unchanged; the
// field is set by Open.
func noFileLock(stores ...*Store) {
	for _, s := range stores {
		s.fileLock = false
	}
}

// concurrentAdds has every store add per entries to MEMORY at once and
// reports the entries missing from the file afterwards.
func concurrentAdds(t *testing.T, stores []*Store, per int) []string {
	t.Helper()
	var wg sync.WaitGroup
	errs := make(chan error, len(stores)*per)
	for w, s := range stores {
		wg.Add(1)
		go func(w int, s *Store) {
			defer wg.Done()
			for i := 0; i < per; i++ {
				if _, err := s.Apply(Shared(), FileMemory, Edit{Action: ActionAdd, Content: fmt.Sprintf("w%d-%02d", w, i)}); err != nil {
					errs <- err
					return
				}
			}
		}(w, s)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	got, err := stores[0].Read(FileMemory)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, l := range strings.Split(got, "\n") {
		seen[l] = true
	}
	var missing []string
	for w := range stores {
		for i := 0; i < per; i++ {
			if e := fmt.Sprintf("w%d-%02d", w, i); !seen[e] {
				missing = append(missing, e)
			}
		}
	}
	return missing
}

// F1: without flock (lock_other), two Stores on one root in one process
// used to lock only their own mutex, so both read the old file and one
// add wiped the other's. The in-process lock is now the root's.
func TestStoresOnOneRootShareTheLockWithoutFlock(t *testing.T) {
	// Each write fsyncs; five rounds keep -race -count=20 bearable, and the
	// per-instance lock lost entries in the first round every time.
	for round := 0; round < 5; round++ {
		a := newStore(t)
		b, err := Open(a.Dir())
		if err != nil {
			t.Fatal(err)
		}
		noFileLock(a, b)
		if missing := concurrentAdds(t, []*Store{a, b, a, b}, 25); len(missing) > 0 {
			t.Fatalf("round %d: lost %d entries, e.g. %v", round, len(missing), missing[:min(3, len(missing))])
		}
	}
}

// F2: Before is the file as the write found it once it held the lock, not as
// it was when the write started. A writes while the test holds the root's
// lock; the file changes under A's wait; A's Before is the foreign content's
// digest and After the foreign content plus A's entry. No sleeps: the hook
// tells the test A is past any read it could have made before the lock.
func TestBeforeIsReadUnderTheLock(t *testing.T) {
	a := newStore(t)
	if err := a.Write(FileMemory, "eski\n"); err != nil {
		t.Fatal(err)
	}
	holder, err := Open(a.Dir())
	if err != nil {
		t.Fatal(err)
	}
	release, err := holder.lock()
	if err != nil {
		t.Fatal(err)
	}
	waiting := make(chan struct{})
	a.SetBeforeLockHookForTest(func() { close(waiting) })
	type result struct {
		ch  Change
		err error
	}
	done := make(chan result, 1)
	go func() {
		ch, err := a.Apply(Shared(), FileMemory, Edit{Action: ActionAdd, Content: "oturumun"})
		done <- result{ch, err}
	}()
	<-waiting
	path, err := a.scopePath(Shared(), FileMemory)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(path, []byte("yabancı\n")); err != nil {
		t.Fatal(err)
	}
	release()
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	if r.ch.Before != Digest("yabancı\n") {
		t.Fatalf("Before = %s, want the foreign content's digest %s (eski: %s)", r.ch.Before, Digest("yabancı\n"), Digest("eski\n"))
	}
	if r.ch.After != Digest("yabancı\noturumun\n") || r.ch.Content != "yabancı\noturumun\n" {
		t.Fatalf("After = %s, Content = %q", r.ch.After, r.ch.Content)
	}
	if got := readScope(t, a, Shared(), FileMemory); got != "yabancı\noturumun\n" {
		t.Fatalf("file = %q", got)
	}
}

// F3: the test hook may be set while the Store writes on another goroutine;
// under -race a plain field reported a data race here.
func TestBeforeLockHookCanBeSetWhileWriting(t *testing.T) {
	s := newStore(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 20; i++ {
			if _, err := s.Apply(Shared(), FileMemory, Edit{Action: ActionAdd, Content: fmt.Sprintf("e%02d", i)}); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for i := 0; i < 20; i++ {
		s.SetBeforeLockHookForTest(func() {})
		s.SetBeforeLockHookForTest(nil)
	}
	<-done
}

// A Store opened through a symlink stays bound to the directory the link
// pointed to at Open: after the link is turned to another directory, its
// writes still go to the first one, under the first one's lock. The lock key
// and the directory written to come from the same value. A Store opened on
// the new target is another root and its content is untouched.
func TestStoreStaysOnTheRootItOpened(t *testing.T) {
	base := t.TempDir()
	first, second := filepath.Join(base, "first"), filepath.Join(base, "second")
	for _, d := range []string{first, second} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(first, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	s, err := Open(link)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(second, link); err != nil {
		t.Fatal(err)
	}
	mustApply(t, s, Shared(), FileMemory, Edit{Action: ActionAdd, Content: "ilk hedefe"})

	if got, _ := os.ReadFile(filepath.Join(first, "MEMORY.md")); string(got) != "ilk hedefe\n" {
		t.Fatalf("first target's MEMORY.md = %q, want the write", got)
	}
	if _, err := os.Stat(filepath.Join(second, "MEMORY.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the write went to the link's new target (stat: %v)", err)
	}
	firstRoot := canonicalRoot(first)
	if s.Dir() != firstRoot {
		t.Fatalf("Dir() = %q, want the canonical first target %q", s.Dir(), firstRoot)
	}
	if s.root != rootLockFor(firstRoot) {
		t.Fatal("the lock is not the one of the directory written to")
	}
	direct, err := Open(first)
	if err != nil {
		t.Fatal(err)
	}
	if direct.root != s.root {
		t.Fatal("a Store opened on the first target takes another lock")
	}

	other, err := Open(second)
	if err != nil {
		t.Fatal(err)
	}
	if other.root == s.root || other.Dir() == s.Dir() {
		t.Fatal("the new target shares the first target's root")
	}
	mustApply(t, other, Shared(), FileMemory, Edit{Action: ActionAdd, Content: "ikinci hedefe"})
	if got := readScope(t, other, Shared(), FileMemory); got != "ikinci hedefe\n" {
		t.Fatalf("new target = %q", got)
	}
	if got := readScope(t, s, Shared(), FileMemory); got != "ilk hedefe\n" {
		t.Fatalf("first target after the other Store's write = %q", got)
	}
}

// The root is the canonical one: a path spelled differently or reached
// through a symlink is the same root and the same lock.
func TestRootSpellingsShareTheLock(t *testing.T) {
	a := newStore(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(a.Dir(), link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	b, err := Open(a.Dir() + string(filepath.Separator) + ".")
	if err != nil {
		t.Fatal(err)
	}
	c, err := Open(link)
	if err != nil {
		t.Fatal(err)
	}
	noFileLock(a, b, c)
	if a.root != b.root || a.root != c.root {
		t.Fatal("one directory, more than one root lock")
	}
	if missing := concurrentAdds(t, []*Store{a, b, c}, 25); len(missing) > 0 {
		t.Fatalf("lost %d entries, e.g. %v", len(missing), missing[:min(3, len(missing))])
	}
}
