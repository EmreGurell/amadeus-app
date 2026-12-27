package tools

import (
	"container/list"
	"context"
	"crypto/sha256"
	"io"
	"os"
	"sync"
	"time"
)

// Read-before-edit (H2.5a). Edit and Write refuse to change an existing file
// the model has not read in this session, or has read but that has changed
// since (the user edited it, `gofmt -w` or `git checkout` ran in Bash, another
// agent wrote it). The model otherwise edits from a memory of the file that is
// no longer true, and on Write that means silently losing someone else's work.
//
// The record lives here, not in the registry: the native loop and the MCP
// bridge rebuild their registry every turn, so "read it in turn 1, edit it in
// turn 2" only works if the record outlives a Build. Like the job manager it is
// one per process (gateway, `amadeus chat`), shared by every session, and each
// session sees only its own entries. Nothing survives a restart: after one the
// model's first Edit gets not_read and it reads the file again.
//
// A nil manager (Deps.Files unset) turns the whole rule off: Edit and Write
// behave exactly as before H2.5a.
const (
	// FileStateMaxSessions bounds how many sessions the process remembers
	// files for; the least recently used session is dropped first. A dropped
	// session simply has to Read again - the safe direction. Every room
	// participant and sub-agent is a session of its own, so the bound is
	// generous; the worst case stays in the tens of MiB.
	FileStateMaxSessions = 512
	// FileStateMaxFilesPerSession bounds one session's record. A session that
	// reads more distinct files than this has long since lost track of the
	// early ones; the least recently used file is forgotten and counts as
	// unread. 128 x 256 entries of roughly 250 bytes is about 8 MiB worst case.
	FileStateMaxFilesPerSession = 256
	// FileStateHashMaxBytes is the largest file whose content is digested. The
	// decision "did it change" rests on a sha256 of the content, so a touch, a
	// formatter that changes nothing or `git checkout` of identical bytes does
	// not make a file stale, and a same-size same-mtime rewrite is still
	// caught. Reading a file whole to digest it is a bounded cost only up to
	// here; above it the record falls back to size + mtime alone (a change that
	// keeps both goes unnoticed - the one gap, only for files over 16 MiB).
	FileStateHashMaxBytes = 16 << 20
)

// fileSnapshot is which version of a file the model saw.
type fileSnapshot struct {
	size    int64
	modTime time.Time
	// sum is the sha256 of the content; only meaningful when hashed.
	sum    [sha256.Size]byte
	hashed bool
}

// snapshotBytes describes content already in memory (Edit holds the whole
// file). info supplies the modification time for the unhashed fallback.
func snapshotBytes(data []byte, info os.FileInfo) fileSnapshot {
	s := fileSnapshot{size: int64(len(data))}
	if info != nil {
		s.modTime = info.ModTime()
	}
	if len(data) <= FileStateHashMaxBytes {
		s.sum, s.hashed = sha256.Sum256(data), true
	}
	return s
}

// snapshotOpenFile digests an open file from its current position (the
// start). Used by Write, which does not otherwise read the file.
func snapshotOpenFile(f *os.File, info os.FileInfo) (fileSnapshot, error) {
	if info.Size() > FileStateHashMaxBytes {
		return fileSnapshot{size: info.Size(), modTime: info.ModTime()}, nil
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, FileStateHashMaxBytes+1))
	if err != nil {
		return fileSnapshot{}, err
	}
	if n > FileStateHashMaxBytes { // grew while reading
		return fileSnapshot{size: n, modTime: info.ModTime()}, nil
	}
	s := fileSnapshot{size: n, modTime: info.ModTime(), hashed: true}
	copy(s.sum[:], h.Sum(nil))
	return s, nil
}

// same reports whether b is the version a was taken from. A digest decides
// when both sides have one; otherwise size and mtime.
func (a fileSnapshot) same(b fileSnapshot) bool {
	if a.size != b.size {
		return false
	}
	if a.hashed && b.hashed {
		return a.sum == b.sum
	}
	return a.modTime.Equal(b.modTime)
}

type fileVerdict int

const (
	// fileUnread: no record of this file in the session.
	fileUnread fileVerdict = iota
	// fileStale: read before, different now.
	fileStale
	// fileFresh: the file is what the model last saw.
	fileFresh
)

type fileEntry struct {
	path string
	// info identifies the file (device + inode) for os.SameFile, which finds
	// the record when the same file is reached under another spelling (case
	// on macOS, a hard link) that the real path string does not match.
	info os.FileInfo
	snap fileSnapshot
}

// sessionFiles is one session's record, least recently used last.
type sessionFiles struct {
	id      string
	byPath  map[string]*list.Element // value: *fileEntry
	order   *list.List               // front = most recently used
	element *list.Element            // this session in FileStateManager.sessions
}

// FileStateManager keeps what each session has read. Safe for concurrent use.
type FileStateManager struct {
	maxSessions int
	maxFiles    int

	mu       sync.Mutex
	bySess   map[string]*sessionFiles
	sessions *list.List // front = most recently used session
}

// NewFileStateManager returns a manager with the default limits.
func NewFileStateManager() *FileStateManager {
	return NewFileStateManagerWithLimits(0, 0)
}

// NewFileStateManagerWithLimits overrides the limits; <= 0 takes the default
// (tests use small ones).
func NewFileStateManagerWithLimits(maxSessions, maxFilesPerSession int) *FileStateManager {
	if maxSessions <= 0 {
		maxSessions = FileStateMaxSessions
	}
	if maxFilesPerSession <= 0 {
		maxFilesPerSession = FileStateMaxFilesPerSession
	}
	return &FileStateManager{
		maxSessions: maxSessions,
		maxFiles:    maxFilesPerSession,
		bySess:      make(map[string]*sessionFiles),
		sessions:    list.New(),
	}
}

// Sessions is the number of sessions the manager currently holds records for.
func (m *FileStateManager) Sessions() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.bySess)
}

// FileScope is one session's view of the manager. The zero value (no manager)
// means the read-before-edit rule is off for the session.
type FileScope struct {
	Manager *FileStateManager
	Session string
}

// Enabled reports whether Edit and Write enforce the rule in this session.
func (s FileScope) Enabled() bool { return s.Manager != nil }

// ConfigureFiles gives this session's file tools a read record (H2.5a).
// Gateway-side configuration, never model input.
func (w *Workdir) ConfigureFiles(scope FileScope) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.files = scope
}

// Files returns the session's read record scope (zero when the rule is off).
func (w *Workdir) Files() FileScope {
	if w == nil {
		return FileScope{}
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.files
}

// Forget drops everything the session has read (H2.7a). Called when the
// session's conversation is compacted: the model may no longer remember a
// file's content, so the record must stop vouching for it and the next Edit or
// Write of an existing file gets not_read until the file is read again - the
// safe direction, at the cost of one Read. Other sessions are untouched.
func (m *FileStateManager) Forget(sessionID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.bySess[sessionID]; ok {
		m.sessions.Remove(s.element)
		delete(m.bySess, sessionID)
	}
}

// Forget drops the session's read record (see FileStateManager.Forget). A
// no-op when the rule is off.
func (s FileScope) Forget() {
	if s.Enabled() {
		s.Manager.Forget(s.Session)
	}
}

// session returns (creating) the record of id and marks it most recently used.
// Callers hold m.mu.
func (m *FileStateManager) session(id string) *sessionFiles {
	if s, ok := m.bySess[id]; ok {
		m.sessions.MoveToFront(s.element)
		return s
	}
	s := &sessionFiles{id: id, byPath: make(map[string]*list.Element), order: list.New()}
	s.element = m.sessions.PushFront(s)
	m.bySess[id] = s
	for m.sessions.Len() > m.maxSessions {
		oldest := m.sessions.Back()
		m.sessions.Remove(oldest)
		delete(m.bySess, oldest.Value.(*sessionFiles).id)
	}
	return s
}

// find returns the element for path, falling back to a same-file match so a
// different spelling of one file finds its record. It never matches a
// different file; a miss means "unread", the safe answer.
func (s *sessionFiles) find(path string, info os.FileInfo) *list.Element {
	if el, ok := s.byPath[path]; ok {
		return el
	}
	if info == nil {
		return nil
	}
	for el := s.order.Front(); el != nil; el = el.Next() {
		if e := el.Value.(*fileEntry); e.info != nil && os.SameFile(e.info, info) {
			return el
		}
	}
	return nil
}

// record stores snap as the version of path the model now knows.
func (sc FileScope) record(path string, info os.FileInfo, snap fileSnapshot) {
	if !sc.Enabled() {
		return
	}
	m := sc.Manager
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.session(sc.Session)
	if el := s.find(path, info); el != nil {
		e := el.Value.(*fileEntry)
		e.snap = snap
		if info != nil {
			e.info = info
		}
		s.order.MoveToFront(el)
		return
	}
	s.byPath[path] = s.order.PushFront(&fileEntry{path: path, info: info, snap: snap})
	for s.order.Len() > m.maxFiles {
		oldest := s.order.Back()
		s.order.Remove(oldest)
		delete(s.byPath, oldest.Value.(*fileEntry).path)
	}
}

// check compares the file as it is now (cur) with what the session last saw.
func (sc FileScope) check(path string, info os.FileInfo, cur fileSnapshot) fileVerdict {
	if !sc.Enabled() {
		return fileFresh
	}
	m := sc.Manager
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.session(sc.Session)
	el := s.find(path, info)
	if el == nil {
		return fileUnread
	}
	s.order.MoveToFront(el)
	if el.Value.(*fileEntry).snap.same(cur) {
		return fileFresh
	}
	return fileStale
}

// size is the number of files recorded for the session (tests).
func (sc FileScope) size() int {
	if !sc.Enabled() {
		return 0
	}
	sc.Manager.mu.Lock()
	defer sc.Manager.mu.Unlock()
	if s, ok := sc.Manager.bySess[sc.Session]; ok {
		return s.order.Len()
	}
	return 0
}

// hashTap hashes every byte read through it. Read wraps the file in one so the
// digest is taken in the same pass that produces the page the model sees:
// hashing in a second pass could describe a newer file than the one shown.
type hashTap struct {
	r io.Reader
	h interface {
		io.Writer
		Sum([]byte) []byte
	}
	n int64
}

func newHashTap(r io.Reader) *hashTap { return &hashTap{r: r, h: sha256.New()} }

// prime accounts for bytes that were read from the file before the tap was
// put in front of it (Read's binary-sniffing block).
func (t *hashTap) prime(b []byte) {
	t.h.Write(b)
	t.n += int64(len(b))
}

func (t *hashTap) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if n > 0 {
		t.h.Write(p[:n])
		t.n += int64(n)
	}
	return n, err
}

// drain consumes the rest of the stream (so the digest covers the whole file
// even when the page ended early), checking ctx between blocks.
func (t *hashTap) drain(ctx context.Context) error {
	buf := make([]byte, readBufferBytes)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := t.Read(buf); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}
