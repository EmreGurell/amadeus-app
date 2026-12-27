// Package checkpoint keeps what Write and Edit overwrote, per session and per
// turn, so a turn's file changes can be undone in one step (H2.5b).
//
// Only Write and Edit are tracked: they are the single place the file tools
// put bytes on disk (internal/harness/tools file_commit.go), in the native
// loop and through the bridge alike. What Bash changes (rm, mv, sed -i, git)
// is NOT tracked and is never undone; every restore report says so.
//
// Layout, under a root in the harness state directory:
//
//	<root>/<session>/<turn>/manifest.json
//	<root>/<session>/<turn>/after.json       after states since the manifest
//	<root>/<session>/<turn>/files/<n>        pre-image of the n-th file
//
// The records of a session form one timeline; restore.go says what going
// back to before one of them means.
//
// <session> and <turn> are a clean prefix of the id plus a hash of its exact
// bytes (dirName, the same scheme as the spill directory's session names), so
// no id can name a path outside its parent. Directories are 0700, files 0600.
//
// This package does not import internal/harness/tools (tools imports it).
package checkpoint

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// MaxFileBytes caps one pre-image. A bigger file is still written by the
	// tool, but its old content is not kept: the record says "too_large" and a
	// restore skips it. Same bound as the read record's digest
	// (tools.FileStateHashMaxBytes): the size above which reading a whole file
	// on every write stops being a small cost.
	MaxFileBytes int64 = 16 << 20
	// MaxSessionBytes caps the pre-image bytes one session keeps across all its
	// turns. When a new pre-image would pass it, the session's oldest records
	// are dropped first (they are the least likely to be undone); if the
	// current turn alone is over it, the file is recorded "session_limit".
	MaxSessionBytes int64 = 256 << 20
	// MaxSessionTurns caps how many records (turns and restores) one session
	// keeps; the oldest are dropped first. Undo is about the last few turns;
	// a hundred is well past what anyone walks back.
	MaxSessionTurns = 100
	// Retention is how long a record is kept after its last write. Swept when
	// a root is opened (gateway or `amadeus chat` start), like spill.
	Retention = 7 * 24 * time.Hour
	// sweepLimit bounds one sweep so a huge leftover tree cannot stall
	// startup; the next start continues.
	sweepLimit = 10_000

	manifestName = "manifest.json"
	// afterName holds the "after" states written since the manifest, not
	// synced (see writeAfter).
	afterName = "after.json"
	filesDir  = "files"
	manifestV = 2
	// maxCachedSessions bounds the in-memory session views; past it others
	// are forgotten and reloaded from disk when next used.
	maxCachedSessions = 512
)

// Kinds of record.
const (
	KindTurn    = "turn"
	KindRestore = "restore"
)

// Record statuses (derived from the timeline, see timeline).
const (
	// StatusActive: the record's changes are in effect.
	StatusActive = "active"
	// StatusRestored: a later restore went back to before it.
	StatusRestored = "restored"
)

// Reasons a file has no pre-image (FileEntry.Missing).
const (
	MissingTooLarge     = "too_large"
	MissingSessionLimit = "session_limit"
	MissingNotRegular   = "not_regular"
	MissingError        = "error"
)

// NotTrackedNote is the line every restore report carries.
const NotTrackedNote = "Yalnız Write ve Edit değişiklikleri izlenir; Bash'in yaptıkları (rm, mv, sed -i, git) geri alınmaz."

var (
	// ErrNotFound: no such session or turn record.
	ErrNotFound = errors.New("checkpoint: kayıt bulunamadı")
	// ErrAlreadyRestored: the record is out of effect (a later restore went
	// back to before it); it is not a restore target.
	ErrAlreadyRestored = errors.New("checkpoint: bu kayıt zaten geri alındı")
	// ErrConflict: a file changed since the tool last wrote it; nothing was
	// changed. The report lists the files; Force overrides.
	ErrConflict = errors.New("checkpoint: dosyalar tur sonrasında değişmiş")
	// ErrBusy: a turn is running in the session.
	ErrBusy = errors.New("checkpoint: oturumda süren bir tur var")
	// ErrForbidden: a record in the restore belongs to another device.
	ErrForbidden = errors.New("checkpoint: kayıt başka bir cihaza ait")
)

// Scopes of a turn record (Record.Scope).
const (
	// ScopeTurn: the record holds one turn's writes.
	ScopeTurn = "turn"
	// ScopeSession: the record holds every write of a raw /v1/mcp bridge
	// session, however many turns its client ran: that client never says
	// where a turn ends (internal/httpapi/mcp.go).
	ScopeSession = "session"
)

// Limits overrides the package limits (tests use small ones). Zero fields
// take the defaults.
type Limits struct {
	MaxFileBytes    int64
	MaxSessionBytes int64
	MaxSessionTurns int
	Retention       time.Duration
}

func (l Limits) withDefaults() Limits {
	if l.MaxFileBytes <= 0 {
		l.MaxFileBytes = MaxFileBytes
	}
	if l.MaxSessionBytes <= 0 {
		l.MaxSessionBytes = MaxSessionBytes
	}
	if l.MaxSessionTurns <= 0 {
		l.MaxSessionTurns = MaxSessionTurns
	}
	if l.Retention <= 0 {
		l.Retention = Retention
	}
	return l
}

// Store is the shared checkpoint root. Safe for concurrent use within one
// process; two processes writing the same session at once (the gateway and
// `amadeus chat` given the same session id) are not serialized.
type Store struct {
	dir    string
	limits Limits
	now    func() time.Time
	// sessionLocks serialize everything one session does to its records: a
	// write's capture, a restore. Picked by hash like filelock, bounded.
	sessionLocks [64]sync.Mutex

	// caches are the in-memory views of sessions (sessionCache), so a write
	// does not re-read every manifest of its session. A view is only read or
	// changed under its session lock.
	cacheMu sync.Mutex
	caches  map[string]*sessionCache

	// active counts turns the gateway runs outside its own turn bookkeeping
	// (the task runner), by session; a restore is refused while any runs.
	activeMu sync.Mutex
	active   map[string]int
}

// sessionCache is what a session's writes need without reading its records
// again: their sizes in order (limits), the last sequence number handed out,
// the newest restore, and the record the current turn writes to.
type sessionCache struct {
	ready          bool
	recs           []recMeta // oldest first
	lastSeq        int64
	lastRestoreSeq int64
	cur            *loaded
}

type recMeta struct {
	dir      string
	seq      int64
	preBytes int64
}

func (c *sessionCache) fill(all []loaded) {
	c.ready, c.recs, c.lastSeq, c.lastRestoreSeq, c.cur = true, c.recs[:0], 0, 0, nil
	for _, r := range all {
		c.recs = append(c.recs, recMeta{dir: r.dir, seq: r.m.Seq, preBytes: r.m.preBytes()})
		c.lastSeq = max(c.lastSeq, r.m.Seq)
		for _, f := range r.m.Files {
			c.lastSeq = max(c.lastSeq, f.Seq)
		}
		if r.m.Kind == KindRestore {
			c.lastRestoreSeq = max(c.lastRestoreSeq, r.m.Seq)
		}
	}
}

// nextSeq hands out the session's next sequence number: records and file
// entries share one strictly increasing clock-based sequence.
func (c *sessionCache) nextSeq(now time.Time) int64 {
	seq := now.UnixNano()
	if seq <= c.lastSeq {
		seq = c.lastSeq + 1
	}
	c.lastSeq = seq
	return seq
}

func (c *sessionCache) addBytes(dir string, n int64) {
	for i := range c.recs {
		if c.recs[i].dir == dir {
			c.recs[i].preBytes += n
			return
		}
	}
}

// cacheLocked returns sessionID's view, loading it from disk on first use.
// The caller holds the session lock.
func (s *Store) cacheLocked(sessionID string) *sessionCache {
	s.cacheMu.Lock()
	c := s.caches[sessionID]
	if c == nil {
		if len(s.caches) >= maxCachedSessions {
			// Forgetting a view is safe: the next user reloads it from disk
			// under the session lock, after every write already made.
			for id := range s.caches {
				delete(s.caches, id)
				if len(s.caches) < maxCachedSessions/2 {
					break
				}
			}
		}
		c = &sessionCache{}
		s.caches[sessionID] = c
	}
	s.cacheMu.Unlock()
	if !c.ready {
		all, err := s.loadSession(sessionID)
		if err == nil || os.IsNotExist(err) {
			c.fill(all)
		}
	}
	return c
}

// MarkActive tells the store a turn runs in sessionID that the caller of
// Restore cannot otherwise see (the gateway's task runner); restores of the
// session are refused (ErrBusy) until the returned function is called.
func (s *Store) MarkActive(sessionID string) func() {
	if s == nil || sessionID == "" {
		return func() {}
	}
	s.activeMu.Lock()
	s.active[sessionID]++
	s.activeMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.activeMu.Lock()
			if s.active[sessionID]--; s.active[sessionID] <= 0 {
				delete(s.active, sessionID)
			}
			s.activeMu.Unlock()
		})
	}
}

func (s *Store) isActive(sessionID string) bool {
	s.activeMu.Lock()
	defer s.activeMu.Unlock()
	return s.active[sessionID] > 0
}

// Open creates (0700) the root and sweeps records older than Retention. A
// sweep problem is logged and skipped - it costs disk, not the session.
func Open(dir string) (*Store, error) { return OpenWithLimits(dir, Limits{}) }

// OpenWithLimits is Open with overridden limits.
func OpenWithLimits(dir string, limits Limits) (*Store, error) {
	return openAt(dir, limits, time.Now)
}

func openAt(dir string, limits Limits, now func() time.Time) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("checkpoint: dizin boş")
	}
	// A relative root is made absolute first, as spill does; everything below
	// (sweep included) works on the absolute, resolved path only.
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("checkpoint: dizin %q: %w", dir, err)
	}
	if filepath.Dir(abs) == abs {
		return nil, fmt.Errorf("checkpoint: dosya sistemi kökü checkpoint dizini olamaz: %s", abs)
	}
	if home, herr := os.UserHomeDir(); herr == nil && filepath.Clean(home) == abs {
		return nil, fmt.Errorf("checkpoint: ev dizini checkpoint dizini olamaz: %s", abs)
	}
	if info, lerr := os.Lstat(abs); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("checkpoint: dizin bir symlink, kullanılmıyor: %s", abs)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, fmt.Errorf("checkpoint: dizin %q: %w", abs, err)
	}
	if err := os.Chmod(abs, 0o700); err != nil {
		return nil, fmt.Errorf("checkpoint: dizin %q: %w", abs, err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("checkpoint: dizin %q: %w", abs, err)
	}
	s := &Store{dir: real, limits: limits.withDefaults(), now: now,
		caches: map[string]*sessionCache{}, active: map[string]int{}}
	s.sweep(now().Add(-s.limits.Retention))
	return s, nil
}

// Dir is the resolved root. File tools must never reach it (the Workdir
// protects it, see tools.Workdir.ConfigureCheckpoint).
func (s *Store) Dir() string { return s.dir }

// dirName is "<prefix>-<hash>": lower-case ASCII letters, digits, '-' and '_'
// of the id (anything else '_'), at most namePrefixMax bytes, then 96 bits of
// SHA-256 over the id's exact bytes. The same scheme as the spill session
// directory (tools.spillSessionName): no name is empty, "." or "..", none has
// a separator, ids differing only in case or in cleaned characters get
// different names, and a long id gets a bounded name.
func dirName(id string) string {
	var b strings.Builder
	for _, r := range id {
		if b.Len() >= namePrefixMax {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + ('a' - 'A'))
		default:
			b.WriteByte('_')
		}
	}
	sum := sha256.Sum256([]byte(id))
	return b.String() + "-" + hex.EncodeToString(sum[:12])
}

const namePrefixMax = 48

func (s *Store) sessionDir(sessionID string) string {
	return filepath.Join(s.dir, dirName(sessionID))
}

func (s *Store) lockSession(sessionID string) func() {
	sum := sha256.Sum256([]byte(sessionID))
	m := &s.sessionLocks[int(sum[0])%len(s.sessionLocks)]
	m.Lock()
	return m.Unlock
}

// NewTurnID makes an id for a turn whose caller gave none.
func NewTurnID() string { return "turn-" + randomHex(8) }

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// manifest is one record on disk.
type manifest struct {
	Version   int    `json:"version"`
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id"`
	Kind      string `json:"kind"`
	// Scope (turn records): ScopeTurn, or ScopeSession for a raw /v1/mcp
	// bridge session.
	Scope string `json:"scope,omitempty"`
	// WorkRoot is the session's working root when the record was made. A
	// restore given allowed roots refuses a record whose work root is outside
	// them (a manifest can be edited by anything with Bash in the workdir).
	WorkRoot string `json:"work_root,omitempty"`
	// Owner is the paired device the record belongs to ("" the gateway
	// owner), when known (OwnerKnown): a raw /v1/mcp session's opener, the
	// caller of a gateway restore.
	Owner      string `json:"owner,omitempty"`
	OwnerKnown bool   `json:"owner_known,omitempty"`
	// Seq orders a session's records (creation order, strictly increasing,
	// shared with the file entries' Seq).
	Seq       int64     `json:"seq"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// RestoreOf / RestoreOfSeq (restore records) name the record the restore
	// went back to before. Statuses are derived from these (timeline), never
	// stored.
	RestoreOf    string `json:"restore_of,omitempty"`
	RestoreOfSeq int64  `json:"restore_of_seq,omitempty"`
	// AfterGen counts "after" updates; after.json wins when its gen is not
	// older (readManifest).
	AfterGen int64       `json:"after_gen,omitempty"`
	Files    []fileEntry `json:"files"`
}

type fileEntry struct {
	Path    string `json:"path"`
	Existed bool   `json:"existed"`
	Mode    uint32 `json:"mode,omitempty"`
	Size    int64  `json:"size"`
	// Seq is when the pre-image was taken, on the session's sequence: of all
	// the entries a restore covers for one file, the lowest Seq holds the
	// state to go back to and the highest the state to expect.
	Seq int64 `json:"seq"`
	// PreImage is the pre-image's file name under files/; empty when the
	// file did not exist (Existed false) or could not be kept (Missing).
	PreImage  string `json:"pre_image,omitempty"`
	PreSHA256 string `json:"pre_sha256,omitempty"`
	Missing   string `json:"missing,omitempty"`
	// After is the file as the tool (or restore) last left it.
	After *afterState `json:"after,omitempty"`
}

type afterState struct {
	Exists bool   `json:"exists"`
	SHA256 string `json:"sha256,omitempty"`
}

func (m *manifest) find(path string) int {
	for i := range m.Files {
		if m.Files[i].Path == path {
			return i
		}
	}
	return -1
}

func (m *manifest) preBytes() int64 {
	var n int64
	for _, f := range m.Files {
		if f.PreImage != "" {
			n += f.Size
		}
	}
	return n
}

// loaded is one record read from disk.
type loaded struct {
	dir string
	m   manifest
}

// unchanged reports whether e's last write left the file as it was: such an
// entry has nothing to undo.
func (e fileEntry) unchanged() bool {
	if e.After == nil {
		return false
	}
	if !e.Existed {
		return !e.After.Exists
	}
	return e.After.Exists && e.PreSHA256 != "" && e.After.SHA256 == e.PreSHA256
}

// loadSession reads every record of a session, oldest first. A record whose
// manifest cannot be read is skipped (logged): it cannot be undone anyway.
func (s *Store) loadSession(sessionID string) ([]loaded, error) {
	sdir := s.sessionDir(sessionID)
	entries, err := os.ReadDir(sdir)
	if err != nil {
		return nil, err
	}
	out := make([]loaded, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(sdir, e.Name())
		m, err := readManifest(dir)
		if err != nil {
			if !os.IsNotExist(err) {
				log.Printf("checkpoint: kayıt okunamadı (%s): %v", e.Name(), err)
			}
			continue
		}
		if m.SessionID != sessionID {
			continue
		}
		out = append(out, loaded{dir: dir, m: m})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].m.Seq < out[j].m.Seq })
	return out, nil
}

func readManifest(dir string) (manifest, error) {
	var m manifest
	data, err := os.ReadFile(filepath.Join(dir, manifestName))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return m, err
	}
	// The after states written since, when they are not older. A torn or
	// missing after.json only makes a restore see a conflict, never miss one.
	if data, err := os.ReadFile(filepath.Join(dir, afterName)); err == nil {
		var a afterFile
		if json.Unmarshal(data, &a) == nil && a.Gen >= m.AfterGen {
			for i := range m.Files {
				if st, ok := a.After[m.Files[i].Path]; ok {
					m.Files[i].After = st
				}
			}
			m.AfterGen = a.Gen
		}
	}
	return m, nil
}

type afterFile struct {
	Gen   int64                  `json:"gen"`
	After map[string]*afterState `json:"after"`
}

// Durability. The rule: a file's pre-image and the manifest naming it are on
// disk before the file itself is written. On macOS File.Sync is F_FULLFSYNC,
// a full flush of the drive's cache (several milliseconds), so a write pays
// for exactly one: the pre-image is pushed to the drive with a plain fsync
// (syncData), then the manifest's F_FULLFSYNC flushes the drive cache with
// both in it. Elsewhere both are fsync. "After" states only ever turn into a
// conflict when lost, so they are written without a sync (writeAfter).
type syncKind int

const (
	syncFull syncKind = iota
	syncDataOnly
	syncNone
)

// writeManifest replaces dir's manifest atomically (temp file + rename,
// fully synced): a crash leaves the old or the new one, never half of either.
func writeManifest(dir string, m manifest) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(dir, manifestName, data, 0o600, syncFull); err != nil {
		return err
	}
	// The manifest now holds every after state; an older after.json would
	// lose to it anyway (gen), this only keeps the directory tidy.
	_ = os.Remove(filepath.Join(dir, afterName))
	return nil
}

// writeAfter records m's after states (after a tool's write) without a sync.
func writeAfter(dir string, m *manifest) error {
	m.AfterGen++
	a := afterFile{Gen: m.AfterGen, After: make(map[string]*afterState, len(m.Files))}
	for _, f := range m.Files {
		if f.After != nil {
			a.After[f.Path] = f.After
		}
	}
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return writeFileAtomic(dir, afterName, data, 0o600, syncNone)
}

// writeFileAtomic writes name in dir through a temp file and a rename.
func writeFileAtomic(dir, name string, data []byte, mode os.FileMode, sync syncKind) error {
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
		switch sync {
		case syncFull:
			err = f.Sync()
		case syncDataOnly:
			err = syncData(f)
		}
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		return err
	}
	ok = true
	return nil
}

// writePreImage writes a new pre-image file (0600). It needs no rename: until
// the manifest names it, nothing reads it, and a restore checks its hash.
func writePreImage(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = syncData(f)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

// ensureSessionDir creates the session directory (0700) directly under the
// root and refuses one that is a symlink or not a directory.
func (s *Store) ensureSessionDir(sessionID string) (string, error) {
	sdir := s.sessionDir(sessionID)
	if err := os.Mkdir(sdir, 0o700); err != nil && !os.IsExist(err) {
		return "", err
	}
	info, err := os.Lstat(sdir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("checkpoint: oturum yolu dizin değil: %s", sdir)
	}
	return sdir, nil
}

// recordMeta is what a new record carries besides its kind and id.
type recordMeta struct {
	scope, workRoot, owner string
	ownerKnown             bool
	restoreOf              string
	restoreOfSeq           int64
}

// createRecord makes a new record directory with its first manifest, after
// making room for it under the session's record limit. Callers hold the
// session lock.
//
// keep names record directories that must survive (a restore in progress
// needs the pre-images of the records it undoes).
func (s *Store) createRecord(c *sessionCache, sessionID, turnID, kind string, meta recordMeta, keep map[string]bool) (*loaded, error) {
	sdir, err := s.ensureSessionDir(sessionID)
	if err != nil {
		return nil, err
	}
	for i := 0; len(c.recs) >= s.limits.MaxSessionTurns && i < len(c.recs); {
		if keep[c.recs[i].dir] {
			i++
			continue
		}
		s.dropRecord(c, c.recs[i].dir)
	}
	now := s.now()
	seq := c.nextSeq(now)
	dir := filepath.Join(sdir, dirName(turnID))
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Mkdir(filepath.Join(dir, filesDir), 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	m := manifest{
		Version: manifestV, SessionID: sessionID, TurnID: turnID, Kind: kind, Scope: meta.scope,
		WorkRoot: meta.workRoot, Owner: meta.owner, OwnerKnown: meta.ownerKnown, Seq: seq,
		CreatedAt: now, UpdatedAt: now, RestoreOf: meta.restoreOf, RestoreOfSeq: meta.restoreOfSeq,
		Files: []fileEntry{},
	}
	if err := writeManifest(dir, m); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	c.recs = append(c.recs, recMeta{dir: dir, seq: seq})
	if kind == KindRestore {
		c.lastRestoreSeq = seq
	}
	return &loaded{dir: dir, m: m}, nil
}

// dropRecord removes one record directory (limits, a refused restore). Only a
// real directory two levels under the root is removed.
func (s *Store) dropRecord(c *sessionCache, dir string) {
	if c != nil {
		for i := range c.recs {
			if c.recs[i].dir == dir {
				c.recs = append(c.recs[:i], c.recs[i+1:]...)
				break
			}
		}
		if c.cur != nil && c.cur.dir == dir {
			c.cur = nil
		}
	}
	if filepath.Dir(filepath.Dir(dir)) != s.dir {
		return
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		log.Printf("checkpoint: kayıt silinemedi: %v", err)
	}
}

// makeRoom drops the session's oldest records (never those in keep) until
// need more pre-image bytes fit under the session limit. Reports whether they
// fit.
func (s *Store) makeRoom(c *sessionCache, keep map[string]bool, need int64) bool {
	var used int64
	for _, r := range c.recs {
		used += r.preBytes
	}
	for i := 0; used+need > s.limits.MaxSessionBytes && i < len(c.recs); {
		r := c.recs[i]
		if keep[r.dir] {
			i++
			continue
		}
		used -= r.preBytes
		s.dropRecord(c, r.dir)
	}
	return used+need <= s.limits.MaxSessionBytes
}

// capture records path's current state as a pre-image of rec (the caller
// appends the entry and writes the manifest). Never fails: what cannot be
// kept is recorded as missing (the detail goes to the log only, it may name
// paths). keep protects records from makeRoom (rec itself is always kept).
func (s *Store) capture(c *sessionCache, rec *loaded, path string, keep map[string]bool) fileEntry {
	e := fileEntry{Path: path, Seq: c.nextSeq(s.now())}
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return e // did not exist: undo deletes it
		}
		log.Printf("checkpoint: ön-görüntü alınamadı: %v", err)
		e.Existed, e.Missing = true, MissingError
		return e
	}
	e.Existed, e.Mode, e.Size = true, uint32(info.Mode().Perm()), info.Size()
	if !info.Mode().IsRegular() {
		e.Missing = MissingNotRegular
		return e
	}
	if info.Size() > s.limits.MaxFileBytes {
		e.Missing = MissingTooLarge
		return e
	}
	data, err := readLimited(path, s.limits.MaxFileBytes)
	if err != nil {
		if errors.Is(err, errTooLarge) {
			e.Missing = MissingTooLarge
		} else {
			log.Printf("checkpoint: ön-görüntü okunamadı: %v", err)
			e.Missing = MissingError
		}
		return e
	}
	e.Size = int64(len(data))
	if keep == nil {
		keep = map[string]bool{}
	}
	keep[rec.dir] = true
	if !s.makeRoom(c, keep, e.Size) {
		e.Missing = MissingSessionLimit
		return e
	}
	name := fmt.Sprintf("%04d", len(rec.m.Files)+1)
	if err := writePreImage(filepath.Join(rec.dir, filesDir, name), data); err != nil {
		log.Printf("checkpoint: ön-görüntü yazılamadı: %v", err)
		e.Missing = MissingError
		return e
	}
	sum := sha256.Sum256(data)
	e.PreImage, e.PreSHA256 = name, hex.EncodeToString(sum[:])
	c.addBytes(rec.dir, e.Size)
	return e
}

var errTooLarge = errors.New("checkpoint: dosya sınırdan büyük")

func readLimited(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, errTooLarge
	}
	return data, nil
}

// sweep removes records whose last write is older than cutoff, then session
// directories left empty and themselves older than cutoff. Only real
// directories are touched (a symlink in the tree is skipped, never followed).
func (s *Store) sweep(cutoff time.Time) {
	sessions, err := os.ReadDir(s.dir)
	if err != nil {
		log.Printf("checkpoint: süpürme: %v", err)
		return
	}
	seen := 0
	for _, sess := range sessions {
		if seen >= sweepLimit {
			return
		}
		seen++
		sdir := filepath.Join(s.dir, sess.Name())
		sinfo, err := os.Lstat(sdir)
		if err != nil || !sinfo.IsDir() {
			continue
		}
		turns, err := os.ReadDir(sdir)
		if err != nil {
			log.Printf("checkpoint: süpürme: %v", err)
			continue
		}
		remaining := len(turns)
		for _, turn := range turns {
			if seen >= sweepLimit {
				return
			}
			seen++
			tdir := filepath.Join(sdir, turn.Name())
			tinfo, err := os.Lstat(tdir)
			if err != nil || !tinfo.IsDir() {
				continue
			}
			last := tinfo.ModTime()
			if m, err := readManifest(tdir); err == nil {
				last = m.UpdatedAt
			}
			if !last.Before(cutoff) {
				continue
			}
			s.dropRecord(nil, tdir)
			remaining--
		}
		if remaining == 0 && sinfo.ModTime().Before(cutoff) {
			// Remove, not RemoveAll: a record created since ReadDir keeps it.
			if err := os.Remove(sdir); err != nil && !os.IsNotExist(err) {
				log.Printf("checkpoint: süpürme: %v", err)
			}
		}
	}
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
