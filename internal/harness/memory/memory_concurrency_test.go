package memory

import (
	"os"
	"strings"
	"sync"
	"testing"
)

// Writers race each other - including a second Store on the same directory,
// standing in for another process - while readers run. A reader must only
// ever see a complete document: empty (never written) or exactly one of the
// written ones, never a prefix of one.
func TestConcurrentWritesNeverExposeAPartialFile(t *testing.T) {
	s := newStore(t)
	other, err := Open(s.Dir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	const size = BudgetMemory
	valid := map[string]bool{"": true}
	var docs []string
	for _, r := range "abcdefgh" {
		doc := strings.Repeat(string(r), size)
		docs = append(docs, doc)
		valid[doc] = true
	}

	stop := make(chan struct{})
	var readers sync.WaitGroup
	var bad sync.Once
	var badLen int
	for i := 0; i < 4; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				got, err := s.Read(FileMemory)
				if err != nil {
					t.Errorf("Read: %v", err)
					return
				}
				if !valid[got] {
					bad.Do(func() { badLen = len(got) })
				}
			}
		}()
	}

	var writers sync.WaitGroup
	for i, doc := range docs {
		store := s
		if i%2 == 1 {
			store = other
		}
		writers.Add(1)
		go func(store *Store, doc string) {
			defer writers.Done()
			for j := 0; j < 25; j++ {
				if err := store.Write(FileMemory, doc); err != nil {
					t.Errorf("Write: %v", err)
					return
				}
			}
		}(store, doc)
	}
	writers.Wait()
	close(stop)
	readers.Wait()

	if badLen != 0 {
		t.Fatalf("okuyucu yarım dosya gördü (%d bayt)", badLen)
	}
	final, err := s.Read(FileMemory)
	if err != nil || !valid[final] || final == "" {
		t.Fatalf("son içerik geçerli bir belge değil (err=%v, len=%d)", err, len(final))
	}

	entries, err := os.ReadDir(s.Dir())
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		// The lock file (H4.1b) is the store's own, not a leftover.
		if e.Name() != "MEMORY.md" && e.Name() != lockFileName {
			t.Errorf("geride kalan dosya: %s", e.Name())
		}
	}
	info, err := os.Stat(s.Dir() + "/MEMORY.md")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("izin = %o, want 600", perm)
	}
}
