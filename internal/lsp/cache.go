package lsp

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// CacheLimit is the total size of <lsp-dir>/cache past which the least
// recently used project caches not in use are deleted.
const CacheLimit = 2 << 30

const usedMarker = ".used"

// cacheDirFor is <dir>/cache/<lang>-<digest of root>.
func cacheDirFor(dir string, lang Lang, root string) string {
	sum := sha256.Sum256([]byte(root))
	return filepath.Join(dir, "cache", string(lang)+"-"+hex.EncodeToString(sum[:6]))
}

func touchUsed(cache string, now time.Time) {
	marker := filepath.Join(cache, usedMarker)
	if f, err := os.OpenFile(marker, os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_ = f.Close()
	}
	_ = os.Chtimes(marker, now, now)
}

type cacheEntry struct {
	path string
	used time.Time
	size int64
}

// pruneCache deletes the oldest cache directories until the total is under
// limit. Only direct children of <dir>/cache are removed, and only ones that
// claim hands over: claim marks a directory as being deleted (a server that
// wants it waits) or refuses it (a server owns it). The deletion itself, which
// can take long, runs with no lock held; release says it is over.
func pruneCache(dir string, limit int64, claim func(path string) (release func(), ok bool), removeAll func(string) error) {
	root := filepath.Join(dir, "cache")
	kids, err := os.ReadDir(root)
	if err != nil {
		return
	}
	var entries []cacheEntry
	var total int64
	for _, k := range kids {
		if !k.IsDir() {
			continue
		}
		p := filepath.Join(root, k.Name())
		e := cacheEntry{path: p}
		if st, err := os.Stat(filepath.Join(p, usedMarker)); err == nil {
			e.used = st.ModTime()
		} else if st, err := k.Info(); err == nil {
			e.used = st.ModTime()
		}
		_ = filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				if info, err := d.Info(); err == nil {
					e.size += info.Size()
				}
			}
			return nil
		})
		total += e.size
		entries = append(entries, e)
	}
	if total <= limit {
		return
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].used.Before(entries[j].used) })
	for _, e := range entries {
		if total <= limit {
			return
		}
		release, ok := claim(e.path)
		if !ok {
			continue
		}
		err := removeAll(e.path)
		release()
		if err == nil {
			total -= e.size
		}
	}
}
