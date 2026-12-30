package checkpoint

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"time"

	"amadeus/internal/harness/filelock"
	"amadeus/internal/winpath"
)

var errTurnIDExhausted = errors.New("checkpoint: tur kimliği türetilemedi")

// The timeline. A session's records - turns and restores - are one sequence
// in creation order (Seq). Every file entry holds the file as it was just
// before that record first touched it (its pre-image) and as the record last
// left it (its after state).
//
// "Go back to before X" covers X and EVERY record after it, whatever their
// kind or status: each file they touched goes back to the pre-image of the
// earliest of their entries for it (the lowest entry Seq), and is expected to
// be what the latest of them left (the highest entry Seq) - anything else is
// a conflict. The restore itself is a new record at the end, whose entries
// hold what it overwrote, so going back to before it re-applies the changes.
//
// Whether a record is "in effect" is derived from the same sequence, never
// stored: a restore going back to before X puts every record before X in the
// state it had when X was made, and takes X and everything after it out of
// effect. It only decides which turn `/geri-al` picks (LatestTurn) and that a
// record out of effect is not a restore target (ErrAlreadyRestored); it never
// decides which records a restore covers.

// recState is a record's derived status.
type recState struct {
	active bool
	by     int // index of the restore that took it out of effect, -1 when none
}

// timeline derives every record's status from the sequence (all is oldest
// first).
func timeline(all []loaded) []recState {
	before := make([][]recState, len(all))
	cur := []recState{}
	for i, r := range all {
		before[i] = append([]recState(nil), cur...)
		if r.m.Kind != KindRestore {
			cur = append(cur, recState{active: true, by: -1})
			continue
		}
		j := restoreTarget(all, i)
		next := append([]recState(nil), before[j]...)
		for k := j; k < i; k++ {
			st := cur[k]
			if st.active {
				st = recState{active: false, by: i}
			}
			next = append(next, st)
		}
		cur = append(next, recState{active: true, by: -1})
	}
	return cur
}

// restoreTarget is the index of the record restore i went back to before:
// the first record at or after its RestoreOfSeq (the target itself, or what
// is left after older records were dropped). Never after i.
func restoreTarget(all []loaded, i int) int {
	m := all[i].m
	for k := 0; k < i; k++ {
		if m.RestoreOfSeq > 0 && all[k].m.Seq >= m.RestoreOfSeq {
			return k
		}
		if m.RestoreOfSeq == 0 && all[k].m.TurnID == m.RestoreOf {
			return k
		}
	}
	return i
}

// FileInfo is one file of a record, as listed. No content, ever.
type FileInfo struct {
	Path string `json:"path"`
	// Created: the file did not exist before the record (undo deletes it).
	Created bool `json:"created"`
	// Missing says why the file cannot be undone ("" when it can):
	// too_large, session_limit, not_regular, error.
	Missing string `json:"missing,omitempty"`
}

// Record is one record of a session, as listed.
type Record struct {
	TurnID string `json:"turn_id"`
	Kind   string `json:"kind"`
	// Scope (turn records): "turn", or "session" when the record holds every
	// write of a raw /v1/mcp bridge session rather than one turn's.
	Scope      string     `json:"scope,omitempty"`
	Status     string     `json:"status"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	RestoredAt *time.Time `json:"restored_at,omitempty"`
	RestoredBy string     `json:"restored_by,omitempty"`
	RestoreOf  string     `json:"restore_of,omitempty"`
	// FileCount counts the record's files; MissingCount those it cannot undo.
	FileCount    int        `json:"file_count"`
	MissingCount int        `json:"missing_count"`
	Files        []FileInfo `json:"files"`

	owner      string
	ownerKnown bool
	changes    bool
}

// VisibleTo reports whether a paired device (caller; "" is the gateway owner,
// who sees everything) may see and restore this record: one whose owner is
// known must be the caller's.
func (r Record) VisibleTo(caller string) bool {
	return caller == "" || !r.ownerKnown || r.owner == caller
}

func recordOf(all []loaded, states []recState, i int) Record {
	m := all[i].m
	r := Record{
		TurnID: m.TurnID, Kind: m.Kind, Scope: m.Scope, Status: StatusActive, CreatedAt: m.CreatedAt,
		UpdatedAt: m.UpdatedAt, RestoreOf: m.RestoreOf, FileCount: len(m.Files),
		Files: make([]FileInfo, 0, len(m.Files)), owner: m.Owner, ownerKnown: m.OwnerKnown,
	}
	if m.Kind == KindTurn && r.Scope == "" {
		r.Scope = ScopeTurn
	}
	if st := states[i]; !st.active {
		r.Status = StatusRestored
		if st.by >= 0 {
			at := all[st.by].m.CreatedAt
			r.RestoredAt, r.RestoredBy = &at, all[st.by].m.TurnID
		}
	}
	for _, f := range m.Files {
		if f.Missing != "" {
			r.MissingCount++
		}
		if f.Missing == "" && !f.unchanged() {
			r.changes = true
		}
		r.Files = append(r.Files, FileInfo{Path: f.Path, Created: !f.Existed, Missing: f.Missing})
	}
	return r
}

// List returns the session's records that changed at least one file, newest
// first. An unknown session lists nothing.
func (s *Store) List(sessionID string) ([]Record, error) {
	if s == nil || sessionID == "" {
		return []Record{}, nil
	}
	unlock := s.lockSession(sessionID)
	all, err := s.loadSession(sessionID)
	unlock()
	if err != nil {
		if os.IsNotExist(err) {
			return []Record{}, nil
		}
		return nil, err
	}
	states := timeline(all)
	out := make([]Record, 0, len(all))
	for i := len(all) - 1; i >= 0; i-- {
		if len(all[i].m.Files) == 0 {
			continue
		}
		out = append(out, recordOf(all, states, i))
	}
	return out, nil
}

// LatestTurn is the session's newest turn record still in effect that has
// something to undo - what `/geri-al` undoes. A restore record is never
// picked: undoing twice walks further back instead of redoing. A turn whose
// every write left its file as it was, or whose files have no pre-image, is
// passed over (undoing it could change nothing); a restore of an earlier
// turn still covers it.
func (s *Store) LatestTurn(sessionID string) (Record, bool) {
	records, err := s.List(sessionID)
	if err != nil {
		return Record{}, false
	}
	for _, r := range records {
		if r.Kind == KindTurn && r.Status == StatusActive && r.changes {
			return r, true
		}
	}
	return Record{}, false
}

// RestoreOptions shapes one restore.
type RestoreOptions struct {
	// Force also restores files that changed after the tool last wrote them
	// (conflicts), and files whose current state cannot be saved first
	// (Report.Unrecoverable); without it a single one changes nothing.
	Force bool
	// Busy, when set, is asked under the session lock whether a turn is
	// running in the session; true refuses the restore (ErrBusy).
	Busy func() bool
	// AllowedRoots, when set, are the only directories the restore writes or
	// deletes in (resolved; a file elsewhere is skipped and reported, and so
	// is every file of a record whose work root is elsewhere). The manifest
	// names absolute paths and can be edited by anything with Bash in the
	// workdir; this keeps an edited one from steering a restore outside.
	// The checkpoint root itself is refused with or without them.
	AllowedRoots []string
	// CheckOwner applies device ownership: Caller (a paired device id, "" for
	// the gateway owner, who may restore anything) may not restore past a
	// record another device owns (ErrForbidden); the restore record is marked
	// as the caller's.
	CheckOwner bool
	Caller     string
}

// PathReason is a file with why it was skipped or conflicts. Reasons are
// fixed words, never an OS error (that can name the checkpoint root).
type PathReason struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Report is what a restore did (or, on a conflict, would have done). Paths
// and counts only; never file content.
type Report struct {
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id"`
	// Applied: files were changed. False on a conflict without Force and
	// when nothing needed changing (NothingToDo).
	Applied bool `json:"applied"`
	Forced  bool `json:"forced"`
	// NothingToDo: every file already is as it was before TurnID (or cannot
	// be restored, see Skipped); no file was touched and no record made.
	NothingToDo bool `json:"nothing_to_do"`
	// RestoreID is the record this restore saved the overwritten state in;
	// restoring it re-applies the undone changes. Empty when nothing changed.
	RestoreID string `json:"restore_id,omitempty"`
	// Undone are the records taken out of effect, newest first.
	Undone    []string     `json:"undone"`
	Restored  []string     `json:"restored"`
	Deleted   []string     `json:"deleted"`
	Unchanged []string     `json:"unchanged"`
	Skipped   []PathReason `json:"skipped"`
	Conflicts []PathReason `json:"conflicts"`
	// Unrecoverable (Force only) are files overwritten although their state
	// just before could not be saved: going back to before this restore
	// cannot bring them back.
	Unrecoverable []PathReason `json:"unrecoverable"`
	Note          string       `json:"note"`
}

func newReport(sessionID, turnID string, force bool) Report {
	return Report{
		SessionID: sessionID, TurnID: turnID, Forced: force, Undone: []string{}, Restored: []string{},
		Deleted: []string{}, Unchanged: []string{}, Skipped: []PathReason{}, Conflicts: []PathReason{},
		Unrecoverable: []PathReason{}, Note: NotTrackedNote,
	}
}

// Fixed reasons (Report.Skipped / Conflicts / Unrecoverable).
const (
	reasonTooLarge       = "ön-görüntü yok: dosya çok büyüktü"
	reasonSessionLimit   = "ön-görüntü yok: oturum sınırı doluydu"
	reasonNotRegular     = "ön-görüntü yok: düzenli dosya değildi"
	reasonMissing        = "ön-görüntü eksik (alınamadı)"
	reasonBadPath        = "geçersiz yol, dokunulmadı"
	reasonInStore        = "checkpoint dizininin içinde, dokunulmadı"
	reasonOutsideRoots   = "izinli köklerin dışında, dokunulmadı"
	reasonWorkRoot       = "kaydın çalışma kökü izinli köklerin dışında, dokunulmadı"
	reasonParentChanged  = "üst dizin değişmiş (symlink), dokunulmadı"
	reasonUnreadable     = "okunamadı"
	reasonNotRegularNow  = "artık düzenli dosya değil, dokunulmadı"
	reasonWriteFailed    = "yazılamadı"
	reasonNoAfter        = "son hal kaydedilmemiş"
	reasonDeletedSince   = "dosya tur sonrasında silinmiş"
	reasonRecreated      = "dosya tur sonrasında yeniden oluşturulmuş"
	reasonSymlinkSince   = "dosya tur sonrasında symlink olmuş"
	reasonChangedSince   = "dosya tur sonrasında değişmiş"
	reasonUnsavedLarge   = "o anki hali saklanamadı: dosya çok büyük"
	reasonUnsavedLimit   = "o anki hali saklanamadı: oturum sınırı dolu"
	reasonUnsavedRegular = "o anki hali saklanamadı: düzenli dosya değil"
	reasonUnsavedError   = "o anki hali saklanamadı: okunamadı ya da yazılamadı"
)

func missingReason(missing string) string {
	switch missing {
	case MissingTooLarge:
		return reasonTooLarge
	case MissingSessionLimit:
		return reasonSessionLimit
	case MissingNotRegular:
		return reasonNotRegular
	}
	return reasonMissing
}

func unsavedReason(missing string) string {
	switch missing {
	case MissingTooLarge:
		return reasonUnsavedLarge
	case MissingSessionLimit:
		return reasonUnsavedLimit
	case MissingNotRegular:
		return reasonUnsavedRegular
	}
	return reasonUnsavedError
}

// filePlan is what restoring one file means: back to oldest's pre-image;
// after is what the latest entry left, what the file must still be.
type filePlan struct {
	path      string
	oldest    fileEntry
	oldDir    string
	oldSeq    int64
	newSeq    int64
	after     *afterState
	workRoots []string
}

// planRestore finds turnID, checks it is in effect, and plans every file
// touched by it and the records after it (see the timeline comment).
func planRestore(all []loaded, states []recState, turnID string) (target int, set []loaded, plans []filePlan, err error) {
	target = -1
	for i := range all {
		if all[i].m.TurnID == turnID {
			target = i
		}
	}
	if target < 0 {
		return -1, nil, nil, ErrNotFound
	}
	if !states[target].active {
		return target, nil, nil, ErrAlreadyRestored
	}
	set = all[target:]
	var groups []*filePlan
	byPath := map[string]*filePlan{}
	infos := map[string]os.FileInfo{}
	stat := func(p string) os.FileInfo {
		info, ok := infos[p]
		if !ok {
			info, _ = os.Stat(p)
			infos[p] = info
		}
		return info
	}
	for _, r := range set {
		for _, f := range r.m.Files {
			seq := f.Seq
			if seq == 0 {
				seq = r.m.Seq
			}
			g := byPath[f.Path]
			if g == nil {
				// The same file under another spelling (case, hard link)
				// is one file: both are stat'ed now.
				if info := stat(f.Path); info != nil {
					for _, o := range groups {
						if oi := stat(o.path); oi != nil && os.SameFile(info, oi) {
							g = o
							break
						}
					}
				}
			}
			if g == nil {
				g = &filePlan{path: f.Path, oldest: f, oldDir: r.dir, oldSeq: seq, newSeq: seq, after: f.After}
				groups = append(groups, g)
			} else {
				if seq < g.oldSeq {
					g.oldest, g.oldDir, g.oldSeq = f, r.dir, seq
				}
				if seq >= g.newSeq {
					g.after, g.newSeq = f.After, seq
				}
			}
			byPath[f.Path] = g
			if r.m.WorkRoot != "" {
				g.workRoots = append(g.workRoots, r.m.WorkRoot)
			}
		}
	}
	for _, g := range groups {
		plans = append(plans, *g)
	}
	sort.Slice(plans, func(i, j int) bool { return plans[i].path < plans[j].path })
	return target, set, plans, nil
}

func planPaths(plans []filePlan) []string {
	out := make([]string, len(plans))
	for i, p := range plans {
		out[i] = p.path
	}
	return out
}

// Restore goes back to the state just before turnID (see the timeline
// comment above): every file touched by turnID or any later record of the
// session goes back to what it was before the earliest of them.
//
// Before anything is written each file is checked against the state the
// latest record left it in; a file changed since (edited by hand, by Bash,
// deleted) is a conflict, and so is one whose current state cannot be saved
// first. Without Force a single conflict changes nothing (Report.Applied
// false, ErrConflict). The overwritten state is first saved as a new restore
// record (Report.RestoreID), so a restore can be undone in turn. A restore
// that would change nothing says so (Report.NothingToDo) and makes no record.
func (s *Store) Restore(sessionID, turnID string, opts RestoreOptions) (Report, error) {
	rep := newReport(sessionID, turnID, opts.Force)
	if s == nil || sessionID == "" || turnID == "" {
		return rep, ErrNotFound
	}
	// File locks first, then the session lock - the order Write and Edit take
	// them in (their file, then Recorder.Before). The file set is read once
	// to know which file locks to take and again under them; a write that
	// added a file in between means another round.
	for attempt := 0; attempt < 4; attempt++ {
		unlock := s.lockSession(sessionID)
		all, err := s.loadSession(sessionID)
		unlock()
		if err != nil {
			if os.IsNotExist(err) {
				return rep, ErrNotFound
			}
			return rep, err
		}
		_, _, plans, err := planRestore(all, timeline(all), turnID)
		if err != nil {
			return rep, err
		}
		locked := map[string]bool{}
		for _, p := range plans {
			locked[p.path] = true
		}
		unlockFiles := filelock.LockAll(planPaths(plans))
		unlockSession := s.lockSession(sessionID)
		rep, retry, err := s.restoreLocked(sessionID, turnID, opts, locked)
		unlockSession()
		unlockFiles()
		if !retry {
			return rep, err
		}
	}
	return rep, errors.New("checkpoint: oturum geri alma sırasında değişip durdu; yeniden dene")
}

type fileAction int

const (
	actNone fileAction = iota
	actWrite
	actDelete
	actChmod
)

type step struct {
	plan   filePlan
	action fileAction
}

// restoreLocked does the restore under the file and session locks. retry
// means the plan now covers a file whose lock was not taken.
func (s *Store) restoreLocked(sessionID, turnID string, opts RestoreOptions, locked map[string]bool) (Report, bool, error) {
	rep := newReport(sessionID, turnID, opts.Force)
	if (opts.Busy != nil && opts.Busy()) || s.isActive(sessionID) {
		return rep, false, ErrBusy
	}
	all, err := s.loadSession(sessionID)
	if err != nil {
		if os.IsNotExist(err) {
			return rep, false, ErrNotFound
		}
		return rep, false, err
	}
	// The restore works from disk; the writes' view is brought up to it.
	c := s.cacheLocked(sessionID)
	c.fill(all)
	states := timeline(all)
	target, set, plans, err := planRestore(all, states, turnID)
	if err != nil {
		return rep, false, err
	}
	for _, p := range plans {
		if !locked[p.path] {
			return rep, true, nil
		}
	}
	if opts.CheckOwner && opts.Caller != "" {
		for _, r := range set {
			if r.m.OwnerKnown && r.m.Owner != opts.Caller {
				return rep, false, ErrForbidden
			}
		}
	}
	for i := len(all) - 1; i >= target; i-- {
		if states[i].active {
			rep.Undone = append(rep.Undone, all[i].m.TurnID)
		}
	}

	// Pre-flight: nothing is written until every file has been judged.
	g := newGuard(s.dir, opts.AllowedRoots)
	var steps []step
	for _, p := range plans {
		st, skip, conflict := judge(p, g)
		switch {
		case skip != "":
			rep.Skipped = append(rep.Skipped, PathReason{p.path, skip})
		case st == actNone:
			rep.Unchanged = append(rep.Unchanged, p.path)
		default:
			if conflict != "" {
				rep.Conflicts = append(rep.Conflicts, PathReason{p.path, conflict})
			}
			steps = append(steps, step{plan: p, action: st})
		}
	}
	if len(rep.Conflicts) > 0 && !opts.Force {
		return rep, false, ErrConflict
	}
	if len(steps) == 0 {
		rep.NothingToDo = true
		return rep, false, nil
	}

	// The restore record: the state about to be overwritten, on disk before
	// the first file is touched.
	keep := map[string]bool{}
	for _, r := range set {
		keep[r.dir] = true
	}
	meta := recordMeta{restoreOf: turnID, restoreOfSeq: all[target].m.Seq, workRoot: all[target].m.WorkRoot}
	if opts.CheckOwner {
		meta.owner, meta.ownerKnown = opts.Caller, true
	}
	rec, err := s.createRecord(c, sessionID, "restore-"+randomHex(6), KindRestore, meta, keep)
	if err != nil {
		// Without it the restore could not be undone: refuse rather than
		// make a change that is final.
		log.Printf("checkpoint: geri alma kaydı açılamadı: %v", err)
		return rep, false, errors.New("checkpoint: geri alma kaydı açılamadı")
	}
	var unsaved []PathReason
	for _, st := range steps {
		e := s.capture(c, rec, st.plan.path, keep)
		e.After = targetAfter(st.plan.oldest)
		if e.Missing != "" {
			unsaved = append(unsaved, PathReason{st.plan.path, unsavedReason(e.Missing)})
		}
		rec.m.Files = append(rec.m.Files, e)
	}
	if len(unsaved) > 0 && !opts.Force {
		s.dropRecord(c, rec.dir)
		c.ready = false // lastRestoreSeq moved for a record that is gone
		rep.Conflicts = append(rep.Conflicts, unsaved...)
		return rep, false, ErrConflict
	}
	rep.Unrecoverable = append(rep.Unrecoverable, unsaved...)
	rec.m.UpdatedAt = s.now()
	if err := writeManifest(rec.dir, rec.m); err != nil {
		s.dropRecord(c, rec.dir)
		c.ready = false
		log.Printf("checkpoint: geri alma kaydı yazılamadı: %v", err)
		return rep, false, errors.New("checkpoint: geri alma kaydı yazılamadı")
	}
	rep.Applied = true

	for i, st := range steps {
		if err := apply(st); err != nil {
			log.Printf("checkpoint: geri alma yazılamadı: %v", err)
			rep.Skipped = append(rep.Skipped, PathReason{st.plan.path, reasonWriteFailed})
			// The file kept its state: that is what the restore record left.
			e := rec.m.Files[i]
			e.After = &afterState{Exists: e.Existed, SHA256: e.PreSHA256}
			if e.Existed && e.PreSHA256 == "" {
				e.After = nil
			}
			rec.m.Files[i] = e
			continue
		}
		switch st.action {
		case actDelete:
			rep.Deleted = append(rep.Deleted, st.plan.path)
		default:
			rep.Restored = append(rep.Restored, st.plan.path)
		}
	}
	rep.RestoreID = rec.m.TurnID
	rec.m.UpdatedAt = s.now()
	if err := writeManifest(rec.dir, rec.m); err != nil {
		log.Printf("checkpoint: geri alma kaydı güncellenemedi: %v", err)
	}
	return rep, false, nil
}

// targetAfter is the state a file has once restored to e's pre-image.
func targetAfter(e fileEntry) *afterState {
	if !e.Existed {
		return &afterState{Exists: false}
	}
	return &afterState{Exists: true, SHA256: e.PreSHA256}
}

// guard holds what a restore may touch: never inside the checkpoint root,
// and, when allowed roots are given, only inside one of them. Directories
// are compared by identity (os.SameFile on every existing ancestor) as well
// as by path, so a different spelling (case on macOS) does not get past the
// store check.
type guard struct {
	store     string
	storeInfo os.FileInfo
	roots     []string
	rootInfos []os.FileInfo
	limited   bool
	drives    bool // winpath.EveryDrive is among the roots
}

func newGuard(storeDir string, allowed []string) guard {
	g := guard{store: storeDir, limited: len(allowed) > 0}
	g.storeInfo, _ = os.Stat(storeDir)
	for _, r := range allowed {
		if r == "" {
			continue
		}
		if r == winpath.EveryDrive {
			g.drives = true
			continue
		}
		abs, err := filepath.Abs(r)
		if err != nil {
			continue
		}
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			abs = real
		}
		info, err := os.Stat(abs)
		if err != nil || !info.IsDir() {
			continue
		}
		g.roots = append(g.roots, abs)
		g.rootInfos = append(g.rootInfos, info)
	}
	return g
}

// within reports whether p is dir or below it, by path or by identity.
func within(p, dir string, dirInfo os.FileInfo) bool {
	if rel, err := filepath.Rel(dir, p); err == nil && rel != ".." && !hasDotDotPrefix(rel) {
		return true
	}
	if dirInfo == nil {
		return false
	}
	for d := p; ; d = filepath.Dir(d) {
		if info, err := os.Stat(d); err == nil && os.SameFile(info, dirInfo) {
			return true
		}
		if filepath.Dir(d) == d {
			return false
		}
	}
}

func hasDotDotPrefix(rel string) bool {
	return len(rel) >= 3 && rel[:2] == ".." && os.IsPathSeparator(rel[2])
}

func (g guard) inStore(p string) bool { return within(p, g.store, g.storeInfo) }

func (g guard) allowed(p string) bool {
	if !g.limited {
		return true
	}
	if g.drives && len(winpath.Roots([]string{winpath.EveryDrive}, p)) > 0 {
		return true
	}
	for i, r := range g.roots {
		if within(p, r, g.rootInfos[i]) {
			return true
		}
	}
	return false
}

// judge decides one file: the action that brings it back to the pre-image,
// or why it is skipped, and whether it is a conflict.
func judge(p filePlan, g guard) (act fileAction, skip, conflict string) {
	if p.oldest.Missing != "" {
		return actNone, missingReason(p.oldest.Missing), ""
	}
	if p.oldest.Existed && p.oldest.PreImage == "" {
		return actNone, reasonMissing, ""
	}
	if !filepath.IsAbs(p.path) || filepath.Clean(p.path) != p.path {
		return actNone, reasonBadPath, ""
	}
	if g.inStore(p.path) {
		return actNone, reasonInStore, ""
	}
	if !parentUnchanged(p.path) {
		return actNone, reasonParentChanged, ""
	}
	if !g.allowed(p.path) {
		return actNone, reasonOutsideRoots, ""
	}
	for _, wr := range p.workRoots {
		if !g.allowed(wr) {
			return actNone, reasonWorkRoot, ""
		}
	}
	cur, err := currentState(p.path)
	if err != nil {
		log.Printf("checkpoint: geri alma için okunamadı: %v", err)
		return actNone, reasonUnreadable, ""
	}
	if cur.exists && !cur.regular && !cur.symlink {
		return actNone, reasonNotRegularNow, ""
	}

	// What it takes to reach the pre-image.
	switch {
	case !p.oldest.Existed && !cur.exists:
		act = actNone
	case !p.oldest.Existed:
		act = actDelete
	case cur.exists && cur.regular && cur.sha == p.oldest.PreSHA256:
		if cur.mode == os.FileMode(p.oldest.Mode) {
			act = actNone
		} else {
			act = actChmod
		}
	default:
		act = actWrite
	}
	if act == actNone {
		return actNone, "", ""
	}

	// Is the file still what the latest record left?
	switch a := p.after; {
	case a == nil:
		conflict = reasonNoAfter
	case a.Exists && !cur.exists:
		conflict = reasonDeletedSince
	case !a.Exists && cur.exists:
		conflict = reasonRecreated
	case cur.symlink:
		conflict = reasonSymlinkSince
	case a.Exists && cur.sha != a.SHA256:
		conflict = reasonChangedSince
	}
	return act, "", conflict
}

type curState struct {
	exists, regular, symlink bool
	sha                      string
	mode                     os.FileMode
}

func currentState(path string) (curState, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return curState{}, nil
		}
		return curState{}, err
	}
	c := curState{exists: true, mode: info.Mode().Perm()}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		c.symlink = true
		return c, nil
	case !info.Mode().IsRegular():
		return c, nil
	}
	c.regular = true
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return c, err
	}
	c.sha = hex.EncodeToString(h.Sum(nil))
	return c, nil
}

// parentUnchanged reports whether path's directory, or its deepest existing
// ancestor, still resolves to itself: the recorded paths are symlink-free, so
// a difference means a directory was swapped for a link since, and writing
// through it could land outside the workdir.
func parentUnchanged(path string) bool {
	dir := filepath.Dir(path)
	for {
		real, err := filepath.EvalSymlinks(dir)
		if err == nil {
			return real == dir
		}
		if !os.IsNotExist(err) {
			return false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}

func apply(st step) error {
	p := st.plan
	switch st.action {
	case actDelete:
		if err := os.Remove(p.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	case actChmod:
		return os.Chmod(p.path, os.FileMode(p.oldest.Mode))
	}
	data, err := os.ReadFile(filepath.Join(p.oldDir, filesDir, p.oldest.PreImage))
	if err != nil {
		return err
	}
	if sha256Hex(data) != p.oldest.PreSHA256 {
		return errors.New("ön-görüntü bozuk")
	}
	dir := filepath.Dir(p.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	mode := os.FileMode(p.oldest.Mode)
	if mode == 0 {
		mode = 0o644
	}
	return writeFileAtomic(dir, filepath.Base(p.path), data, mode, syncFull)
}

func removeIn(dir, name string) error {
	return os.Remove(filepath.Join(dir, filesDir, name))
}
