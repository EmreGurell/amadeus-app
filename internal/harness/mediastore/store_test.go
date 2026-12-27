package mediastore

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func countFiles(t *testing.T, dir string) (blobs, temps int) {
	t.Helper()
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if strings.HasPrefix(d.Name(), ".tmp-") {
				temps++
			} else {
				blobs++
			}
		}
		return nil
	})
	return
}

func TestPutAndReadAreContentAddressed(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "media"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.PutMedia([]byte("resim"))
	if err != nil {
		t.Fatal(err)
	}
	if d != Digest([]byte("resim")) || len(d) != 64 {
		t.Fatalf("digest = %s", d)
	}
	p := filepath.Join(s.Dir(), d[:2], d)
	if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("blob file: %v %v", info, err)
	}
	if info, _ := os.Stat(s.Dir()); info.Mode().Perm() != 0o700 {
		t.Fatalf("root mode %v", info.Mode().Perm())
	}
	if info, _ := os.Stat(filepath.Dir(p)); info.Mode().Perm() != 0o700 {
		t.Fatalf("shard mode %v", info.Mode().Perm())
	}
	got, err := s.ReadMedia(d)
	if err != nil || string(got) != "resim" {
		t.Fatalf("ReadMedia = %q, %v", got, err)
	}
	// The same content again: one file, the same digest, not rewritten.
	before, _ := os.Stat(p)
	d2, err := s.PutMedia([]byte("resim"))
	if err != nil || d2 != d {
		t.Fatalf("second put: %s %v", d2, err)
	}
	after, _ := os.Stat(p)
	if !os.SameFile(before, after) {
		t.Fatal("identical content was written again")
	}
	if blobs, temps := countFiles(t, s.Dir()); blobs != 1 || temps != 0 {
		t.Fatalf("%d blobs, %d temp files", blobs, temps)
	}
}

func TestReadMediaRefusesWhatItCannotTrust(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "media"))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"", "../../etc/passwd", strings.Repeat("A", 64), strings.Repeat("0", 63), strings.Repeat("0", 64)} {
		if _, err := s.ReadMedia(d); !errors.Is(err, ErrNotFound) {
			t.Errorf("ReadMedia(%q) = %v", d, err)
		}
	}
	// A blob whose content no longer matches its name.
	d, _ := s.PutMedia([]byte("doğru"))
	if err := os.WriteFile(filepath.Join(s.Dir(), d[:2], d), []byte("bozuk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadMedia(d); !errors.Is(err, ErrNotFound) {
		t.Fatalf("corrupt blob: %v", err)
	}
	// A symlink in place of a blob is not followed.
	target := filepath.Join(t.TempDir(), "x")
	os.WriteFile(target, []byte("hedef"), 0o600)
	ld := Digest([]byte("hedef"))
	os.MkdirAll(filepath.Join(s.Dir(), ld[:2]), 0o700)
	if err := os.Symlink(target, filepath.Join(s.Dir(), ld[:2], ld)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadMedia(ld); !errors.Is(err, ErrNotFound) {
		t.Fatalf("symlinked blob: %v", err)
	}
}

func TestOpenRefusesDangerousRoots(t *testing.T) {
	if _, err := Open(""); err == nil {
		t.Fatal("empty dir accepted")
	}
	if _, err := Open("/"); err == nil {
		t.Fatal("filesystem root accepted")
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(link); err == nil {
		t.Fatal("symlinked root accepted")
	}
}

func TestConcurrentPutsAndReads(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "media"))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for w := 0; w < 16; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				data := []byte(fmt.Sprintf("blob-%d", i%5)) // shared content across workers
				d, err := s.PutMedia(data)
				if err != nil {
					errs <- err
					return
				}
				got, err := s.ReadMedia(d)
				if err != nil || !bytes.Equal(got, data) {
					errs <- fmt.Errorf("read back %q: %v", got, err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if blobs, temps := countFiles(t, s.Dir()); blobs != 5 || temps != 0 {
		t.Fatalf("%d blobs, %d temp files", blobs, temps)
	}
}

func setAge(t *testing.T, s *Store, digest string, age time.Duration, now time.Time) {
	t.Helper()
	when := now.Add(-age)
	if err := os.Chtimes(filepath.Join(s.Dir(), digest[:2], digest), when, when); err != nil {
		t.Fatal(err)
	}
}

func TestSweepRemovesUnusedThenOldestOverTheBound(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "media")
	now := time.Now()
	s, err := openAt(dir, Options{}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	put := func(content string, age time.Duration) string {
		d, err := s.PutMedia([]byte(content))
		if err != nil {
			t.Fatal(err)
		}
		setAge(t, s, d, age, now)
		return d
	}
	expired := put(strings.Repeat("e", 100), Retention+time.Hour)
	old := put(strings.Repeat("o", 100), 10*24*time.Hour)
	middle := put(strings.Repeat("m", 100), 5*24*time.Hour)
	recent := put(strings.Repeat("r", 100), time.Hour) // inside MinAge
	fresh := put(strings.Repeat("f", 100), time.Minute)
	// A stray temp file from a crash, older than MinAge.
	tmp := filepath.Join(dir, old[:2], ".tmp-crash")
	os.WriteFile(tmp, []byte("x"), 0o600)
	os.Chtimes(tmp, now.Add(-2*MinAge), now.Add(-2*MinAge))

	// Bound of 250 bytes: after the expired one, 400 remain; the two oldest
	// go (old, middle); recent and fresh are inside MinAge either way.
	s2, err := openAt(dir, Options{Limits: Limits{MaxTotalBytes: 250}}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		d    string
		want bool
	}{{expired, false}, {old, false}, {middle, false}, {recent, true}, {fresh, true}} {
		_, err := s2.ReadMedia(c.d)
		if (err == nil) != c.want {
			t.Errorf("blob present = %v, want %v", err == nil, c.want)
		}
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Error("stray temp file survived")
	}

	// Over the bound with only recent blobs: nothing is removed.
	s3, err := openAt(dir, Options{Limits: Limits{MaxTotalBytes: 1}}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if blobs, _ := countFiles(t, s3.Dir()); blobs != 2 {
		t.Fatalf("%d blobs after a sweep that may not touch recent ones", blobs)
	}
}

// A blob another process refreshed between the sweep's scan and its removal
// is in use and stays, on both the Retention and the size passes.
func TestSweepSparesABlobRefreshedBeforeRemoval(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "media")
	now := time.Now()
	s, err := openAt(dir, Options{}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	put := func(content string, age time.Duration) string {
		d, err := s.PutMedia([]byte(content))
		if err != nil {
			t.Fatal(err)
		}
		setAge(t, s, d, age, now)
		return d
	}
	expired := put(strings.Repeat("e", 100), Retention+time.Hour)
	expiredOther := put(strings.Repeat("x", 100), Retention+time.Hour)
	old := put(strings.Repeat("o", 100), 10*24*time.Hour)
	oldOther := put(strings.Repeat("p", 100), 9*24*time.Hour)
	refresh := map[string]bool{expired: true, old: true}
	sweepBeforeRemove = func(p string) {
		if refresh[filepath.Base(p)] {
			os.Chtimes(p, now, now)
		}
	}
	t.Cleanup(func() { sweepBeforeRemove = nil })
	// Bound of 150 bytes: after the expired pass 300 remain (expired, old,
	// oldOther); old is refreshed before it goes, so oldOther goes instead.
	s2, err := openAt(dir, Options{Limits: Limits{MaxTotalBytes: 150}}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, d string
		want    bool
	}{{"expired", expired, true}, {"expiredOther", expiredOther, false}, {"old", old, true}, {"oldOther", oldOther, false}} {
		if _, err := os.Lstat(s2.path(c.d)); (err == nil) != c.want {
			t.Errorf("%s present = %v, want %v", c.name, err == nil, c.want)
		}
	}
}

// Using a blob refreshes its last use, so a blob a running session keeps
// reading is never the oldest.
func TestReadRefreshesLastUse(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "media")
	now := time.Now()
	s, err := openAt(dir, Options{}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	d, _ := s.PutMedia([]byte("kullanılıyor"))
	setAge(t, s, d, 20*24*time.Hour, now)
	if _, err := s.ReadMedia(d); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(filepath.Join(dir, d[:2], d))
	if now.Sub(info.ModTime()) > time.Minute {
		t.Fatalf("last use not refreshed: %v", info.ModTime())
	}
	// Within touchInterval nothing is written.
	setAge(t, s, d, 10*time.Minute, now)
	s.ReadMedia(d)
	info, _ = os.Stat(filepath.Join(dir, d[:2], d))
	if now.Sub(info.ModTime()) < 9*time.Minute {
		t.Fatal("touched again within touchInterval")
	}
}

// A shard directory that is a symlink (Mkdir reports EEXIST for it) is
// refused for writing and reading: nothing is written outside the root and
// a blob outside it is never read back.
func TestSymlinkedShardIsRefused(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "media")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	data := []byte("dışarı yazılmamalı")
	digest := Digest(data)
	if err := os.Symlink(outside, filepath.Join(s.Dir(), digest[:2])); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutMedia(data); err == nil {
		t.Fatal("PutMedia through a symlinked shard succeeded")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("%d files written outside the root", len(entries))
	}
	// A blob planted outside, behind the symlinked shard, is not read.
	if err := os.WriteFile(filepath.Join(outside, digest), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadMedia(digest); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ReadMedia through a symlinked shard = %v, want ErrNotFound", err)
	}
	// A shard that is a regular file is refused too.
	other := []byte("başka")
	od := Digest(other)
	if od[:2] != digest[:2] {
		if err := os.WriteFile(filepath.Join(s.Dir(), od[:2]), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PutMedia(other); err == nil {
			t.Fatal("PutMedia with a file as shard succeeded")
		}
	}
}

// A root replaced by a symlink after Open is refused for writing and
// reading.
func TestRootReplacedBySymlinkIsRefused(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "media")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("kök")
	digest, err := s.PutMedia(data)
	if err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(base, "moved")
	if err := os.Rename(s.Dir(), moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, s.Dir()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadMedia(digest); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ReadMedia through a symlinked root = %v, want ErrNotFound", err)
	}
	if _, err := s.PutMedia([]byte("yeni")); err == nil {
		t.Fatal("PutMedia through a symlinked root succeeded")
	}
}

// The sweep keeps the digests Options.Protected names (images of turns
// parked on an approval) even when retention and the size bound would both
// remove them; an error from Protected skips the sweep entirely.
func TestSweepKeepsProtectedDigests(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "media")
	now := time.Now()
	s, err := openAt(dir, Options{}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	put := func(content string, age time.Duration) string {
		d, err := s.PutMedia([]byte(content))
		if err != nil {
			t.Fatal(err)
		}
		setAge(t, s, d, age, now)
		return d
	}
	pausedExpired := put(strings.Repeat("p", 100), Retention+time.Hour)
	pausedOldest := put(strings.Repeat("q", 100), 20*24*time.Hour)
	expired := put(strings.Repeat("e", 100), Retention+time.Hour)
	old := put(strings.Repeat("o", 100), 10*24*time.Hour)

	failing := func() (map[string]bool, error) { return nil, errors.New("okunamadı") }
	if _, err := openAt(dir, Options{Limits: Limits{MaxTotalBytes: 1}, Protected: failing}, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	if blobs, _ := countFiles(t, s.Dir()); blobs != 4 {
		t.Fatalf("%d blobs after a sweep whose protected set failed, want all 4", blobs)
	}

	keep := func() (map[string]bool, error) {
		return map[string]bool{pausedExpired: true, pausedOldest: true}, nil
	}
	s2, err := openAt(dir, Options{Limits: Limits{MaxTotalBytes: 150}, Protected: keep}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		d    string
		want bool
	}{{"paused, past retention", pausedExpired, true}, {"paused, oldest use", pausedOldest, true},
		{"expired", expired, false}, {"old over the bound", old, false}} {
		if _, err := s2.ReadMedia(c.d); (err == nil) != c.want {
			t.Errorf("%s: present = %v, want %v", c.name, err == nil, c.want)
		}
	}
}
