package claudesessions

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Bounds of the listing, so a big ~/.claude/projects (900 sessions, 2.5 GB)
// stays cheap: the whole tree is only stat'ed, and files are read for the
// requested page only, a bounded head and tail each.
const (
	maxProjectDirs = 5000
	maxFiles       = 100000
	headBytes      = 1 << 20   // the first user prompt is searched in this much
	headMaxLine    = 4 << 20   // a longer line in the head is skipped
	tailBytes      = 128 << 10 // title lines are searched in this much
	maxExamine     = 300       // files read for one page request
	maxCache       = 4096
	DefaultLimit   = 30
	MaxLimit       = 100
	// MaxCopyBytes is the biggest session file that is copied.
	MaxCopyBytes = 64 << 20
)

// ErrBadCursor: the cursor is not one this listing made.
var ErrBadCursor = errors.New("claudesessions: bad cursor")

// Entry is a session file found by the walk. The path stays inside the
// package: the file is only reached through an Entry the walk made.
type Entry struct {
	ID      string
	ModTime time.Time
	Size    int64
	rel     string // <project folder>/<file>, below the lister's root
	dirKey  string
}

// Session is one row of the listing.
type Session struct {
	ID        string
	Title     string
	Workdir   string // the cwd written in the file
	UpdatedAt time.Time
	SizeBytes int64
	TooLarge  bool
}

// ListOptions: Limit 0 means DefaultLimit.
type ListOptions struct {
	Limit  int
	Cursor string
	Query  string
}

// ListResult: NextCursor is empty when there is nothing more. Truncated says a
// bound was hit (so a search may not have looked at everything yet): the rest
// is reached with NextCursor.
type ListResult struct {
	Sessions   []Session
	NextCursor string
	Truncated  bool
}

type summary struct {
	title    string
	workdir  string
	listable bool
}

type cached struct {
	mod  int64
	size int64
	sum  summary
}

// Lister lists and copies the sessions under Root.
type Lister struct {
	root     string
	mu       sync.Mutex
	cache    map[string]cached
	importMu sync.Mutex // one copy at a time: each holds up to MaxCopyBytes in memory
}

// New is a Lister over root (the folder that holds the project folders).
func New(root string) *Lister {
	return &Lister{root: root, cache: make(map[string]cached)}
}

// DefaultRoot is <home>/.claude/projects, empty when there is no home.
func DefaultRoot(home string) string {
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".claude", "projects")
}

func dirKeyOf(name string) string {
	sum := sha1.Sum([]byte(name))
	return hex.EncodeToString(sum[:4])
}

func (e Entry) cursor() string {
	return strconv.FormatInt(e.ModTime.UnixNano(), 10) + "." + e.ID + "." + e.dirKey
}

// after reports whether e sorts after the entry the cursor names (newest first).
func (e Entry) after(mod int64, id, key string) bool {
	m := e.ModTime.UnixNano()
	switch {
	case m != mod:
		return m < mod
	case e.ID != id:
		return e.ID > id
	}
	return e.dirKey > key
}

func parseCursor(c string) (mod int64, id, key string, err error) {
	parts := strings.Split(c, ".")
	if len(parts) != 3 || !ValidID(parts[1]) || len(parts[2]) != 8 {
		return 0, "", "", ErrBadCursor
	}
	mod, err = strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, "", "", ErrBadCursor
	}
	return mod, parts[1], parts[2], nil
}

// walk lists the session files, newest first: regular files directly in a
// project folder, named by a lowercase uuid. Links (files and project folders)
// and everything else, subagents/ included, are skipped. truncated: a bound
// of the walk was hit.
func (l *Lister) walk() (entries []Entry, truncated bool, err error) {
	dirs, err := os.ReadDir(l.root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	for i, d := range dirs {
		if i >= maxProjectDirs {
			truncated = true
			break
		}
		if d.Type()&fs.ModeSymlink != 0 || !d.IsDir() {
			continue
		}
		dir := filepath.Join(l.root, d.Name())
		files, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		key := dirKeyOf(d.Name())
		for _, f := range files {
			if !f.Type().IsRegular() || !uuidName.MatchString(f.Name()) {
				continue
			}
			info, err := f.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			if len(entries) >= maxFiles {
				truncated = true
				break
			}
			entries = append(entries, Entry{ID: strings.TrimSuffix(f.Name(), ".jsonl"), ModTime: info.ModTime(), Size: info.Size(),
				rel: filepath.Join(d.Name(), f.Name()), dirKey: key})
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if !a.ModTime.Equal(b.ModTime) {
			return a.ModTime.After(b.ModTime)
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		return a.dirKey < b.dirKey
	})
	return entries, truncated, nil
}

// Find is the entry of session id found by the walk. id is only compared with
// what the walk found, never joined into a path. The newest file wins when
// the same id is in more than one project folder.
func (l *Lister) Find(id string) (Entry, bool, error) {
	if !ValidID(id) {
		return Entry{}, false, nil
	}
	entries, _, err := l.walk()
	if err != nil {
		return Entry{}, false, err
	}
	for _, e := range entries {
		if e.ID == id {
			return e, true, nil
		}
	}
	return Entry{}, false, nil
}

// List is one page of the sessions, newest first.
func (l *Lister) List(opts ListOptions) (ListResult, error) {
	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	if limit > MaxLimit {
		limit = MaxLimit
	}
	entries, truncated, err := l.walk()
	if err != nil {
		return ListResult{}, err
	}
	if opts.Cursor != "" {
		mod, id, key, err := parseCursor(opts.Cursor)
		if err != nil {
			return ListResult{}, err
		}
		i := sort.Search(len(entries), func(i int) bool { return entries[i].after(mod, id, key) })
		entries = entries[i:]
	}
	query := strings.ToLower(strings.TrimSpace(opts.Query))
	res := ListResult{Sessions: []Session{}, Truncated: truncated}
	examined := 0
	for i, e := range entries {
		if len(res.Sessions) >= limit || examined >= maxExamine {
			res.NextCursor = entries[i-1].cursor()
			res.Truncated = res.Truncated || examined >= maxExamine && len(res.Sessions) < limit
			return res, nil
		}
		examined++
		sum := l.summaryOf(e)
		if !sum.listable {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(sum.title+"\n"+sum.workdir), query) {
			continue
		}
		res.Sessions = append(res.Sessions, Session{ID: e.ID, Title: sum.title, Workdir: sum.workdir, UpdatedAt: e.ModTime,
			SizeBytes: e.Size, TooLarge: e.Size > MaxCopyBytes})
	}
	return res, nil
}

// open opens a session file for reading. Through os.Root, so a project folder
// swapped for a link after the walk cannot lead out of the root.
func (l *Lister) open(e Entry) (*os.File, error) {
	root, err := os.OpenRoot(l.root)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.OpenFile(e.rel, readNoFollow, 0)
}

func (l *Lister) summaryOf(e Entry) summary {
	l.mu.Lock()
	c, ok := l.cache[e.rel]
	l.mu.Unlock()
	if ok && c.mod == e.ModTime.UnixNano() && c.size == e.Size {
		return c.sum
	}
	sum := l.summarize(e)
	l.mu.Lock()
	if len(l.cache) >= maxCache {
		l.cache = make(map[string]cached)
	}
	l.cache[e.rel] = cached{mod: e.ModTime.UnixNano(), size: e.Size, sum: sum}
	l.mu.Unlock()
	return sum
}

// summarize reads a bounded head (first prompt, folder) and tail (title lines)
// of the file. A file that cannot be read, or has no prompt of the person's in
// its head (a subagent's sidechain, an empty session), is not listable.
func (l *Lister) summarize(e Entry) summary {
	f, err := l.open(e)
	if err != nil {
		return summary{}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return summary{}
	}
	var sum summary
	var prompt string
	_, _ = eachLine(io.LimitReader(f, headBytes), headMaxLine, func(b []byte) bool {
		l, ok := parseLine(b)
		if !ok {
			return true
		}
		if sum.workdir == "" && l.Cwd != "" {
			sum.workdir = l.Cwd
		}
		if prompt == "" {
			prompt, _ = realPrompt(l)
		}
		return prompt == "" || sum.workdir == ""
	})
	if prompt == "" {
		return summary{}
	}
	sum.listable = true
	sum.title = oneLineTitle(prompt)
	if t := tailTitle(f, info.Size()); t != "" {
		sum.title = t
	}
	return sum
}

// tailTitle is the last title line in the file's tail: the person's own rename
// first, else the last generated title or summary. Empty when there is none.
func tailTitle(f *os.File, size int64) string {
	start := size - tailBytes
	if start < 0 {
		start = 0
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return ""
	}
	skipFirst := start > 0 // the window starts inside a line
	var custom, generated string
	_, _ = eachLine(io.LimitReader(f, tailBytes+1<<10), headMaxLine, func(b []byte) bool {
		if skipFirst {
			skipFirst = false
			return true
		}
		l, ok := parseLine(b)
		if !ok {
			return true
		}
		c, g := titleLine(l)
		if strings.TrimSpace(c) != "" {
			custom = c
		}
		if strings.TrimSpace(g) != "" {
			generated = g
		}
		return true
	})
	if custom != "" {
		return oneLineTitle(custom)
	}
	if generated != "" {
		return oneLineTitle(generated)
	}
	return ""
}

// String is for tests and logs: counts only.
func (r ListResult) String() string {
	return fmt.Sprintf("%d sessions, truncated=%v", len(r.Sessions), r.Truncated)
}

// Workdir is the folder session e was started in (the cwd its file names);
// empty when the file does not say.
func (l *Lister) Workdir(e Entry) string { return l.summaryOf(e).workdir }
