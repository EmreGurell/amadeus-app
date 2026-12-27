// Package mediastore keeps the image bytes a native conversation refers to
// (H2.9a-2), addressed by content.
//
// A tool that reads an image hands the loop a prepared (downscaled) copy; the
// loop puts those bytes here and the conversation keeps only a reference
// (harness.MediaRef: MIME type, SHA-256, size). The bytes never enter the
// conversation file, a pending-session file, the request log or any event:
// those are written again on every save and would grow by megabytes per
// image. Adapters read the bytes back while they build a request, so a
// conversation resent later carries byte-identical images (the provider's
// prompt cache matches on a prefix) for as long as the blob exists.
//
// Layout: <root>/<first two hex digits>/<sha256 hex>, files 0600 in 0700
// directories like the conversation store. A blob's modification time is its
// last use: Put and ReadMedia refresh it (at most once per touchInterval), and
// the sweep at Open removes by it.
package mediastore

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// Retention: a blob unused for this long is removed when a root is
	// opened (gateway or `amadeus chat` start), like spill and checkpoints.
	// Longer than checkpoint.Retention (7 days) on purpose: a conversation is
	// kept indefinitely and a week-old session is still resumed, while an
	// image that is gone only costs that image (the request carries a
	// placeholder line instead, harness.MediaMissingPlaceholder).
	Retention = 30 * 24 * time.Hour
	// MaxTotalBytes bounds the root after the retention sweep: the blobs
	// used longest ago go first until the rest fits. 2 GiB is about 550
	// images at the largest size a tool prepares (3.75 MB) and thousands of
	// ordinary screenshots.
	MaxTotalBytes int64 = 2 << 30
	// MinAge protects recently used blobs from the size bound: a blob used
	// within this window is never removed by it, so an image of a turn that
	// is running (in this process or in another one sharing the root) stays,
	// even when the root is over MaxTotalBytes. Retention is far longer.
	MinAge = 24 * time.Hour
	// touchInterval: reading or re-putting a blob refreshes its modification
	// time only when it is older than this, so a long session does not write
	// metadata on every request.
	touchInterval = time.Hour
	// sweepLimit bounds the entries one sweep looks at, so a huge leftover
	// tree cannot stall startup; the next start continues.
	sweepLimit = 200_000
)

// ErrNotFound: no blob with that digest (never written, swept, or corrupt).
var ErrNotFound = errors.New("mediastore: blob bulunamadı")

// Limits overrides the package limits (tests use small ones). Zero fields
// take the defaults.
type Limits struct {
	Retention     time.Duration
	MaxTotalBytes int64
	MinAge        time.Duration
}

func (l Limits) withDefaults() Limits {
	if l.Retention <= 0 {
		l.Retention = Retention
	}
	if l.MaxTotalBytes <= 0 {
		l.MaxTotalBytes = MaxTotalBytes
	}
	if l.MinAge <= 0 {
		l.MinAge = MinAge
	}
	return l
}

// Options configures Open beyond the defaults.
type Options struct {
	Limits Limits
	// Protected, when set, is asked once per sweep for the digests the sweep
	// must keep whatever their age or the root's size: the images of turns
	// parked on an approval (internal/harness/pending), which can wait far
	// longer than MinAge and resume from the saved conversation. The caller
	// derives the set, so this package needs to know nothing about pending
	// sessions. An error skips the whole sweep: removing a blob a paused turn
	// still needs is worse than a root over its bound until the next start.
	Protected func() (map[string]bool, error)
}

// Store is one blob root. Safe for concurrent use, also by several processes
// sharing the root: every write is a temp file renamed into place, and two
// writers of the same digest write the same bytes.
type Store struct {
	dir       string
	limits    Limits
	protected func() (map[string]bool, error)
	now       func() time.Time
}

// Open creates (0700) the root and sweeps it (Retention, then MaxTotalBytes).
// A sweep problem is logged and skipped - it costs disk, not the session.
func Open(dir string) (*Store, error) { return OpenWithLimits(dir, Limits{}) }

// OpenWithLimits is Open with overridden limits.
func OpenWithLimits(dir string, limits Limits) (*Store, error) {
	return openAt(dir, Options{Limits: limits}, time.Now)
}

// OpenWithOptions is Open with Options (the protected digests of paused
// turns, overridden limits).
func OpenWithOptions(dir string, opts Options) (*Store, error) {
	return openAt(dir, opts, time.Now)
}

func openAt(dir string, opts Options, now func() time.Time) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("mediastore: dizin boş")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("mediastore: dizin %q: %w", dir, err)
	}
	if filepath.Dir(abs) == abs {
		return nil, fmt.Errorf("mediastore: dosya sistemi kökü görsel deposu olamaz: %s", abs)
	}
	if home, herr := os.UserHomeDir(); herr == nil && filepath.Clean(home) == abs {
		return nil, fmt.Errorf("mediastore: ev dizini görsel deposu olamaz: %s", abs)
	}
	if info, lerr := os.Lstat(abs); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("mediastore: dizin bir symlink, kullanılmıyor: %s", abs)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, fmt.Errorf("mediastore: dizin %q: %w", abs, err)
	}
	if err := os.Chmod(abs, 0o700); err != nil {
		return nil, fmt.Errorf("mediastore: dizin %q: %w", abs, err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("mediastore: dizin %q: %w", abs, err)
	}
	s := &Store{dir: real, limits: opts.Limits.withDefaults(), protected: opts.Protected, now: now}
	s.sweep()
	return s, nil
}

// Dir is the resolved root.
func (s *Store) Dir() string { return s.dir }

// validDigest accepts exactly a lower-case SHA-256 hex digest, so a digest
// read from a conversation file can never name a path outside the root.
func validDigest(d string) bool {
	if len(d) != sha256.Size*2 {
		return false
	}
	for _, c := range d {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func (s *Store) path(digest string) string {
	return filepath.Join(s.dir, digest[:2], digest)
}

// Digest is the key Put files data under: its SHA-256, lower-case hex.
func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// PutMedia stores data and returns its digest. Content that is already
// stored is not written again (its last use is refreshed).
func (s *Store) PutMedia(data []byte) (string, error) {
	digest := Digest(data)
	p := s.path(digest)
	if s.checkRoot() == nil && s.checkShard(filepath.Dir(p)) == nil {
		if info, err := os.Lstat(p); err == nil && info.Mode().IsRegular() && info.Size() == int64(len(data)) {
			s.touch(p, info)
			return digest, nil
		}
	}
	sub := filepath.Dir(p)
	if err := s.checkRoot(); err != nil {
		return "", err
	}
	if err := os.Mkdir(sub, 0o700); err != nil && !os.IsExist(err) {
		return "", fmt.Errorf("mediastore: %w", err)
	}
	// Mkdir reports EEXIST for a symlink as well: the shard must be checked
	// before anything is written through it.
	if err := s.checkShard(sub); err != nil {
		return "", err
	}
	if err := writeAtomic(sub, filepath.Base(p), data); err != nil {
		return "", fmt.Errorf("mediastore: %w", err)
	}
	return digest, nil
}

// writeAtomic writes name in dir through a temp file and a rename, synced, so
// a reader sees either nothing or the whole blob.
func writeAtomic(dir, name string, data []byte) error {
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		return err
	}
	ok = true
	return nil
}

// ReadMedia returns the blob stored under digest. A blob whose content no
// longer matches its digest (disk corruption, a hand edit) is reported as
// ErrNotFound: an adapter must never send the model other bytes than the
// conversation refers to.
func (s *Store) ReadMedia(digest string) ([]byte, error) {
	if !validDigest(digest) {
		return nil, ErrNotFound
	}
	p := s.path(digest)
	if err := s.checkRoot(); err != nil {
		log.Printf("%v", err)
		return nil, ErrNotFound
	}
	if err := s.checkShard(filepath.Dir(p)); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("%v", err)
		}
		return nil, ErrNotFound
	}
	data, info, err := readRegular(p)
	if err != nil {
		if os.IsNotExist(err) || errors.Is(err, errReplaced) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("mediastore: %w", err)
	}
	if Digest(data) != digest {
		log.Printf("mediastore: blob içeriği adıyla uyuşmuyor, yok sayılıyor: %s", digest)
		return nil, ErrNotFound
	}
	s.touch(p, info)
	return data, nil
}

// errReplaced: the blob was a different file at the Lstat than at the open
// on every attempt; the read is refused.
var errReplaced = errors.New("mediastore: blob okunurken değişti")

// readRegular reads p only if it is a regular file and the file opened is
// the one the Lstat saw, so a blob swapped for a symlink is never followed.
// Two writers of the same digest may rename over each other between the two
// calls (same bytes, new inode); that is retried a few times.
func readRegular(p string) ([]byte, os.FileInfo, error) {
	for attempt := 0; attempt < 4; attempt++ {
		info, err := os.Lstat(p)
		if err != nil {
			return nil, nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, nil, os.ErrNotExist
		}
		f, err := os.Open(p)
		if err != nil {
			return nil, nil, err
		}
		opened, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, nil, err
		}
		if !os.SameFile(info, opened) {
			f.Close()
			continue
		}
		data, err := io.ReadAll(io.LimitReader(f, opened.Size()+1))
		f.Close()
		return data, info, err
	}
	return nil, nil, errReplaced
}

// checkRoot refuses a root that is no longer the real directory Open
// resolved (replaced by a symlink or a file since).
func (s *Store) checkRoot() error {
	info, err := os.Lstat(s.dir)
	if err != nil {
		return fmt.Errorf("mediastore: kök: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("mediastore: kök artık gerçek bir dizin değil: %s", s.dir)
	}
	return nil
}

// checkShard refuses a shard directory that is a symlink or not a directory,
// or that resolves anywhere but directly under the root: a symlinked shard
// would otherwise carry a write out of the root (Mkdir's EEXIST hides it)
// and let a read follow it. A missing shard is os.ErrNotExist.
func (s *Store) checkShard(sub string) error {
	info, err := os.Lstat(sub)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("mediastore: ara dizin gerçek bir dizin değil, kullanılmıyor: %s", sub)
	}
	real, err := filepath.EvalSymlinks(sub)
	if err != nil {
		return fmt.Errorf("mediastore: ara dizin: %w", err)
	}
	if filepath.Dir(real) != s.dir {
		return fmt.Errorf("mediastore: ara dizin kökün dışına çıkıyor, kullanılmıyor: %s", sub)
	}
	return nil
}

// touch refreshes a blob's last use when it is older than touchInterval.
func (s *Store) touch(p string, info os.FileInfo) {
	now := s.now()
	if now.Sub(info.ModTime()) < touchInterval {
		return
	}
	_ = os.Chtimes(p, now, now)
}

type blobInfo struct {
	path string
	size int64
	used time.Time
}

// sweep removes blobs unused for Retention, then the least recently used ones
// while the root is over MaxTotalBytes, never one used within MinAge. Stray
// temp files older than MinAge (a crash between create and rename) go too.
// Only regular files directly in the two-level layout are touched; symlinks
// are skipped, never followed. Digests in Options.Protected are never
// removed (they still count toward the size).
//
// The sweep runs once, from Open, before the store is handed to any loop of
// this process; a turn running in another process sharing the root (the
// gateway while `amadeus chat` starts) is covered by MinAge, since every
// request it builds reads, and so refreshes, its blobs.
func (s *Store) sweep() {
	var keep map[string]bool
	if s.protected != nil {
		var err error
		if keep, err = s.protected(); err != nil {
			log.Printf("mediastore: bekleyen turların görselleri okunamadı, süpürme atlandı: %v", err)
			return
		}
	}
	now := s.now()
	cutoff := now.Add(-s.limits.Retention)
	subs, err := os.ReadDir(s.dir)
	if err != nil {
		log.Printf("mediastore: süpürme: %v", err)
		return
	}
	var (
		kept  []blobInfo
		total int64
		seen  int
	)
	for _, sub := range subs {
		if seen >= sweepLimit {
			break
		}
		seen++
		sdir := filepath.Join(s.dir, sub.Name())
		sinfo, err := os.Lstat(sdir)
		if err != nil || !sinfo.IsDir() || len(sub.Name()) != 2 {
			continue
		}
		entries, err := os.ReadDir(sdir)
		if err != nil {
			log.Printf("mediastore: süpürme: %v", err)
			continue
		}
		for _, e := range entries {
			if seen >= sweepLimit {
				break
			}
			seen++
			p := filepath.Join(sdir, e.Name())
			info, err := os.Lstat(p)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			switch {
			case strings.HasPrefix(e.Name(), ".tmp-"):
				if now.Sub(info.ModTime()) > s.limits.MinAge {
					_ = os.Remove(p)
				}
			case !validDigest(e.Name()):
				continue
			case keep[e.Name()]:
				total += info.Size()
			case info.ModTime().Before(cutoff) && removeIfUnusedSince(p, cutoff):
				// Gone. One refreshed since the scan falls through and counts.
			default:
				kept = append(kept, blobInfo{path: p, size: info.Size(), used: info.ModTime()})
				total += info.Size()
			}
		}
	}
	if total <= s.limits.MaxTotalBytes {
		return
	}
	// Oldest use first; the digest breaks ties so the order is fixed.
	sort.Slice(kept, func(i, j int) bool {
		if !kept[i].used.Equal(kept[j].used) {
			return kept[i].used.Before(kept[j].used)
		}
		return kept[i].path < kept[j].path
	})
	for _, b := range kept {
		if total <= s.limits.MaxTotalBytes {
			return
		}
		if now.Sub(b.used) < s.limits.MinAge {
			// Everything after this one is newer still.
			return
		}
		if !removeIfUnusedSince(b.path, now.Add(-s.limits.MinAge)) {
			continue
		}
		total -= b.size
	}
}

// sweepBeforeRemove, when set (tests only), runs between the scan and the
// re-check of removeIfUnusedSince: where another process may refresh a blob.
var sweepBeforeRemove func(path string)

// removeIfUnusedSince removes the blob at p only if it is still a regular
// file last used before since, and reports whether it is gone. The scan's
// view can be stale: another process sharing the root (the gateway while
// `amadeus chat` starts) may have read, and so refreshed, the blob since,
// and a refreshed blob is in use. The re-check narrows that window to the
// gap between one Lstat and the Remove right after it.
func removeIfUnusedSince(p string, since time.Time) bool {
	if sweepBeforeRemove != nil {
		sweepBeforeRemove(p)
	}
	info, err := os.Lstat(p)
	if os.IsNotExist(err) {
		return true
	}
	if err != nil || !info.Mode().IsRegular() || !info.ModTime().Before(since) {
		return false
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		log.Printf("mediastore: süpürme: %v", err)
		return false
	}
	return true
}
