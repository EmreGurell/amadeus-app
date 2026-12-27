package checkpoint

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Recorder is one session's view of the store for the file tools, carrying
// the turn the next write belongs to. The engine makes one per Build (that
// is, per turn on the gateway); a caller that keeps one Build for many turns
// (`amadeus chat`) calls BeginTurn before each turn.
//
// A nil Recorder records nothing: Write and Edit behave as before H2.5b.
type Recorder struct {
	store   *Store
	session string

	mu   sync.Mutex
	turn string
	// meta goes into every record this recorder creates (SetWorkRoot,
	// SetScope, SetOwner).
	meta recordMeta
}

// SetWorkRoot notes the session's working root in the records made from now
// on (manifest work_root; a restore with allowed roots checks it).
func (r *Recorder) SetWorkRoot(root string) {
	if r == nil {
		return
	}
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	r.mu.Lock()
	r.meta.workRoot = root
	r.mu.Unlock()
}

// SetScope marks the records made from now on as ScopeTurn or ScopeSession.
func (r *Recorder) SetScope(scope string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.meta.scope = scope
	r.mu.Unlock()
}

// SetOwner notes the paired device ("" the gateway owner) the records made
// from now on belong to; a restore by another device is refused.
func (r *Recorder) SetOwner(owner string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.meta.owner, r.meta.ownerKnown = owner, true
	r.mu.Unlock()
}

// Recorder returns sessionID's recorder starting at turnID ("" generates
// one). Nil when the store is nil or the session has no id: a session without
// an id could never find its records again, so it keeps none.
func (s *Store) Recorder(sessionID, turnID string) *Recorder {
	if s == nil || sessionID == "" {
		return nil
	}
	r := &Recorder{store: s, session: sessionID, meta: recordMeta{scope: ScopeTurn}}
	r.BeginTurn(turnID)
	return r
}

// BeginTurn makes turnID ("" generates one) the turn later writes belong to,
// and returns it.
func (r *Recorder) BeginTurn(turnID string) string {
	if r == nil {
		return ""
	}
	if strings.TrimSpace(turnID) == "" {
		turnID = NewTurnID()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.turn = turnID
	return turnID
}

// TurnID is the current turn ("" for a nil recorder).
func (r *Recorder) TurnID() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.turn
}

// SessionID is the recorder's session ("" for a nil recorder).
func (r *Recorder) SessionID() string {
	if r == nil {
		return ""
	}
	return r.session
}

// Store is the store the recorder writes to (nil for a nil recorder).
func (r *Recorder) Store() *Store {
	if r == nil {
		return nil
	}
	return r.store
}

// Before is called just before a tool writes the whole new content of path
// (absolute, resolved). The first time path is written in the current turn
// its current state - content and mode, or "did not exist" - is saved and
// the record's manifest written, both on disk before Before returns. Later
// writes of path in the same turn add nothing; neither does a write of the
// same file under another spelling (a case difference on macOS, a hard
// link), found with os.SameFile as the read record does.
//
// The returned function MUST be called once the write is over: with the
// content written and ok=true it notes that content as the file's "after"
// state (what a restore compares against); with ok=false the write did not
// happen and an entry Before added is dropped again. The session lock is held
// in between, so a restore of this session cannot run in the middle of the
// write.
//
// Nothing here fails the write: a pre-image that cannot be kept is recorded
// as missing, and a record that cannot be written at all is logged.
func (r *Recorder) Before(path string) func(content []byte, ok bool) {
	if r == nil {
		return func([]byte, bool) {}
	}
	s := r.store
	r.mu.Lock()
	turn, meta := r.turn, r.meta
	r.mu.Unlock()
	unlock := s.lockSession(r.session)
	c := s.cacheLocked(r.session)
	rec, err := s.turnRecord(c, r.session, turn, meta)
	if err != nil {
		log.Printf("checkpoint: tur kaydı açılamadı, bu yazma geri alınamayacak: %v", err)
		return func([]byte, bool) { unlock() }
	}
	if rec.m.TurnID != turn {
		// The turn's own record is behind a restore now; the rest of this
		// turn goes on in the fresh record turnRecord made.
		r.mu.Lock()
		if r.turn == turn {
			r.turn = rec.m.TurnID
		}
		r.mu.Unlock()
	}
	idx := findEntry(rec, path)
	added := false
	if idx < 0 {
		e := s.capture(c, rec, path, nil)
		if e.Missing != "" {
			log.Printf("checkpoint: ön-görüntü eksik (%s)", e.Missing)
		}
		rec.m.Files = append(rec.m.Files, e)
		idx, added = len(rec.m.Files)-1, true
		rec.m.UpdatedAt = s.now()
		if err := writeManifest(rec.dir, rec.m); err != nil {
			log.Printf("checkpoint: kayıt yazılamadı, bu yazma geri alınamayacak: %v", err)
		}
	}
	return func(content []byte, ok bool) {
		defer unlock()
		if !ok {
			if !added {
				return
			}
			e := rec.m.Files[idx]
			if e.PreImage != "" {
				_ = removeIn(rec.dir, e.PreImage)
				c.addBytes(rec.dir, -e.Size)
			}
			rec.m.Files = append(rec.m.Files[:idx], rec.m.Files[idx+1:]...)
			rec.m.UpdatedAt = s.now()
			if err := writeManifest(rec.dir, rec.m); err != nil {
				log.Printf("checkpoint: kayıt güncellenemedi: %v", err)
			}
			return
		}
		rec.m.Files[idx].After = &afterState{Exists: true, SHA256: sha256Hex(content)}
		rec.m.UpdatedAt = s.now()
		if err := writeAfter(rec.dir, &rec.m); err != nil {
			log.Printf("checkpoint: kayıt güncellenemedi: %v", err)
		}
	}
}

// findEntry returns the index of path's entry in rec, or of an entry naming
// the same file under another spelling; -1 when there is none. Both sides
// are stat'ed now, so only files that are one file right now match.
func findEntry(rec *loaded, path string) int {
	if i := rec.m.find(path); i >= 0 {
		return i
	}
	info, err := os.Stat(path)
	if err != nil {
		return -1
	}
	for i, e := range rec.m.Files {
		if other, err := os.Stat(e.Path); err == nil && os.SameFile(info, other) {
			return i
		}
	}
	return -1
}

// turnRecord returns the current turn's record, creating it on the turn's
// first write. Callers hold the session lock.
//
// The records of a session are one timeline (restore.go), so a turn record
// takes writes only while no restore came after it: a turn that writes again
// after a restore (a gateway turn resumed after an approval under the same
// id, or one whose record was undone) goes on in a fresh record under a
// derived id.
func (s *Store) turnRecord(c *sessionCache, sessionID, turnID string, meta recordMeta) (*loaded, error) {
	for i := 0; i < 8; i++ {
		if c.cur != nil && c.cur.m.TurnID == turnID && c.cur.m.Seq > c.lastRestoreSeq {
			return c.cur, nil
		}
		dir := filepath.Join(s.sessionDir(sessionID), dirName(turnID))
		m, err := readManifest(dir)
		if err != nil && os.IsNotExist(err) {
			rec, err := s.createRecord(c, sessionID, turnID, KindTurn, meta, nil)
			if err != nil {
				return nil, err
			}
			c.cur = rec
			return rec, nil
		}
		if err == nil && m.SessionID == sessionID && m.TurnID == turnID && m.Kind == KindTurn && m.Seq > c.lastRestoreSeq {
			c.cur = &loaded{dir: dir, m: m}
			return c.cur, nil
		}
		turnID = turnID + "-" + randomHex(3)
	}
	return nil, errTurnIDExhausted
}
