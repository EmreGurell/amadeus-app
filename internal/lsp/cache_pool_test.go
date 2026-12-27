package lsp

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// bigCache makes an old, large cache directory under the managed directory.
func bigCache(t *testing.T, dir, name string, age time.Duration) string {
	t.Helper()
	p := filepath.Join(dir, "cache", name)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "blob"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	touchUsed(p, time.Now().Add(-age))
	return p
}

// A server being opened owns its cache directory from the moment it is in the
// pool: a prune that started with an older view of the pool cannot delete it.
func TestPruneNeverTakesTheCacheOfAServerThatIsOpening(t *testing.T) {
	e := newFakeEnv(t, "", func(c *Config) { c.CacheLimit = 1 })
	file := goProject(e, "p")
	k := key{lang: LangGo, root: filepath.Dir(file)}
	// The directory is old and big, exactly what a prune picks first.
	mine := cacheDirFor(e.dir, k.lang, k.root)
	if err := os.MkdirAll(mine, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mine, "blob"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	touchUsed(mine, time.Now().Add(-48*time.Hour))
	other := bigCache(t, e.dir, "go-other", time.Hour)

	m, err := e.pool.cfg.LoadManifest(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	_, release, err := e.pool.acquire(context.Background(), k, m, runOpts{})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	e.pool.prune()
	if _, err := os.Stat(filepath.Join(mine, "blob")); err != nil {
		t.Fatalf("the cache of a server that is open was deleted: %v", err)
	}
	// The prune the acquire started may be the one deleting it: wait for the end.
	waitFor(t, func() bool { _, err := os.Stat(other); return err != nil })
}

// Deleting a big cache takes time; the pool's one lock is not held for it, and
// a server that wants the very directory being deleted waits for the end.
func TestALongDeleteDoesNotHoldThePoolLock(t *testing.T) {
	started := make(chan string, 4)
	unblock := make(chan struct{})
	var once sync.Once
	e := newFakeEnv(t, "", func(c *Config) {
		c.CacheLimit = 1
		c.RemoveAll = func(path string) error {
			started <- path
			<-unblock
			return os.RemoveAll(path)
		}
	})
	defer once.Do(func() { close(unblock) })
	e.file("a/go.mod", "module a\n")
	e.file("b/go.mod", "module b\n")
	fa := e.file("a/a.go", "package a\n\nfunc F() {}\n")
	fb := e.file("b/b.go", "package b\n\nfunc F() {}\n")
	// The cache of project a exists from an earlier run, old and big.
	victim := cacheDirFor(e.dir, LangGo, filepath.Dir(fa))
	if err := os.MkdirAll(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(victim, "blob"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	touchUsed(victim, time.Now().Add(-48*time.Hour))

	// Project b's server starts: its prune begins deleting a's cache and stalls.
	if _, err := e.pool.Definition(context.Background(), e.in(fb, 3, "F")); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-started:
		if got != victim {
			t.Fatalf("deleting %s, want %s", got, victim)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no delete started")
	}
	// The pool answers while the delete is stuck.
	done := make(chan struct{})
	go func() { e.pool.Servers(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the pool lock is held during the delete")
	}
	// Project a wants its server: it waits for the delete, it does not race it.
	result := make(chan error, 1)
	go func() {
		_, err := e.pool.Definition(context.Background(), e.in(fa, 3, "F"))
		result <- err
	}()
	select {
	case err := <-result:
		t.Fatalf("the call did not wait for the directory being deleted: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	once.Do(func() { close(unblock) })
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the call never finished")
	}
}

// Many servers opening at once next to a prune that wants everything: no open
// server loses its directory.
func TestConcurrentOpensAndPrunesKeepOpenCaches(t *testing.T) {
	e := newFakeEnv(t, "", func(c *Config) { c.CacheLimit = 1; c.MaxServers = 8 })
	var files []string
	for i := 0; i < 6; i++ {
		name := string(rune('a' + i))
		e.file(name+"/go.mod", "module "+name+"\n")
		files = append(files, e.file(name+"/x.go", "package "+name+"\n\nfunc F() {}\n"))
		bigCache(t, e.dir, "go-old"+name, 48*time.Hour)
	}
	var wg sync.WaitGroup
	for _, f := range files {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.pool.Definition(context.Background(), e.in(f, 3, "F")); err != nil {
				t.Error(err)
			}
		}()
	}
	for i := 0; i < 20; i++ {
		e.pool.prune()
	}
	wg.Wait()
	for _, f := range files {
		d := cacheDirFor(e.dir, LangGo, filepath.Dir(f))
		if _, err := os.Stat(d); err != nil {
			t.Errorf("the cache of an open server is gone: %v", err)
		}
	}
}
