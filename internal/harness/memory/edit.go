package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"amadeus/internal/redact"
)

// Entry-level writes (H4.1b). The Memory tool used to hand the store a whole
// new file: the model read, edited in its head and wrote back, so of two
// sessions writing the same file the last one won and the other's entry was
// lost. An Edit names one change instead, and the store applies it to the
// file as it is on disk at that moment, under a lock every writer of the
// directory takes - in this process (the root's lock) and in any other (the
// lock file).

// Action is what an Edit does to a file.
type Action string

const (
	// ActionAdd appends Content as new line(s) at the end of the file.
	ActionAdd Action = "add"
	// ActionReplace swaps OldText, which must occur exactly once, for NewText.
	ActionReplace Action = "replace"
	// ActionRemove deletes OldText, which must occur exactly once, with the
	// line it stood on when it was the whole line.
	ActionRemove Action = "remove"
	// ActionWrite replaces the whole file with Content: consolidating or
	// reorganising, and the pre-H4.1b behaviour.
	ActionWrite Action = "write"
)

// Edit is one change to one memory file.
type Edit struct {
	Action  Action
	Content string // add, write
	OldText string // replace, remove
	NewText string // replace
	// IfDigest, when set, is the digest the file must have right before the
	// write (ErrStale otherwise): for an edit computed from an earlier read.
	IfDigest string
}

// Change is what an applied Edit did. Before and After are the file's
// digests right before and right after the write, both taken under the
// store's lock: no other writer came in between, so a session that knew
// Before knows After (ApplyOwnWrite).
type Change struct {
	Scope  Scope
	File   File
	Action Action
	Before string
	After  string
	// Content is the file as written; Used and Budget its fill.
	Content      string
	Used, Budget int
	// Redacted reports that the written text had a secret-shaped string
	// masked (internal/redact) before it reached the disk.
	Redacted bool
	// Added is the text an add or a replace put in, as written.
	Added string
}

// ArchivedIDs are the long-term lines the change wrote (ArchiveLine.ID): the
// session that wrote them has them in its history.
func (c Change) ArchivedIDs() []string {
	if c.File != FileArchive {
		return nil
	}
	return LineIDs(archiveLines(c.Scope.Layer, c.Added))
}

// Key is the written file's digest key ("agent/MEMORY").
func (c Change) Key() string { return c.Scope.KeyFor(c.File) }

var (
	// ErrInvalidEdit is an Edit the store cannot apply as given: an unknown
	// action, an empty add, a replace or remove without old_text.
	ErrInvalidEdit = errors.New("memory: invalid edit")
	// ErrNoMatch: old_text is not in the file.
	ErrNoMatch = errors.New("memory: old_text not found")
	// ErrMultipleMatches: old_text is in the file more than once; the error
	// says how many times.
	ErrMultipleMatches = errors.New("memory: old_text not unique")
	// ErrStale: the file is not the one Edit.IfDigest names any more.
	ErrStale = errors.New("memory: file changed since it was read")
	// ErrLockTimeout: another writer held the store's lock past lockWait.
	ErrLockTimeout = errors.New("memory: lock wait timed out")
	// ErrReadOnly: the session's view is read-only (View.ReadOnly, the
	// agent's memory.write_policy none, H4.1c).
	ErrReadOnly = errors.New("memory: read-only view")
	// ErrScopeNotInView: the layer named is not one the session sees (a
	// project layer without a project, an agent layer without an agent, the
	// shared layer of an isolated agent), or no layer was named and the view
	// has none to fall back to.
	ErrScopeNotInView = fmt.Errorf("%w: katman bu oturumda yok", ErrInvalidScope)
)

// BudgetError is an Edit whose result would not fit the file's budget. It
// carries the file as it is (Current, Used), so the caller can show it and
// have the model consolidate in the same turn. errors.Is(err,
// ErrBudgetExceeded) holds.
type BudgetError struct {
	Scope   Scope
	File    File
	Current string
	// Used is Current's length, Want the result's, both in runes.
	Used, Want, Budget int
}

func (e *BudgetError) Error() string {
	return fmt.Sprintf("%v: %s %s sonucu %d/%d karakter olurdu (%d fazla) - önce mevcut kayıtları birleştir",
		ErrBudgetExceeded, e.Scope.Layer, e.File, e.Want, e.Budget, e.Want-e.Budget)
}

func (e *BudgetError) Unwrap() error { return ErrBudgetExceeded }

// lockFileName is the store root's lock file. It never holds content.
const lockFileName = ".lock"

// defaultLockWait bounds how long a write waits for another writer. A write
// takes milliseconds; a holder past this is stuck, and the caller is told so
// rather than left hanging.
const defaultLockWait = 10 * time.Second

// rootLock is one store root's in-process lock: a one-slot semaphore, so a
// wait for it is bounded like the wait for the flock.
type rootLock struct{ slot chan struct{} }

// rootLocks holds a rootLock per canonical root. Every Store opened on the
// same directory - under any spelling of its path - takes the same one, so
// two Stores in one process take turns even where there is no flock
// (lock_other.go), and where there is, this process's writers queue here
// before the flock. Entries are never removed: a process opens one or two
// roots (the gateway's, a test's temp dirs), so the map stays small.
var (
	rootLocksMu sync.Mutex
	rootLocks   = map[string]*rootLock{}
)

// rootLockFor is the rootLock of root, a canonical root (canonicalRoot),
// created on first use. root is the key as given: the caller resolves it
// once and uses the same value for the files, so the lock and the directory
// written to cannot part.
func rootLockFor(root string) *rootLock {
	rootLocksMu.Lock()
	defer rootLocksMu.Unlock()
	l, ok := rootLocks[root]
	if !ok {
		l = &rootLock{slot: make(chan struct{}, 1)}
		rootLocks[root] = l
	}
	return l
}

// canonicalRoot is dir as an absolute, cleaned path with symlinks resolved
// (Open has created dir, so it resolves); when resolving fails, the cleaned
// absolute path.
func canonicalRoot(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = filepath.Clean(dir)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}

// lock takes the store's lock: the root's in-process lock first, then the
// lock file's flock for every process (where the platform has flock), always
// in that order. Both waits share one deadline, checked again right after
// each lock is taken: a lock that came only past it is given back. It
// returns the release function, or ErrLockTimeout after lockWait with no
// lock held. The lock is not reentrant: a
// holder that writes again through any Store on the same root waits for
// itself until the timeout; Apply never does.
func (s *Store) lock() (func(), error) {
	wait := s.lockWait
	if wait <= 0 {
		wait = defaultLockWait
	}
	now := s.now
	if now == nil {
		now = time.Now
	}
	deadline := now().Add(wait)
	timedOut := fmt.Errorf("%w (%v)", ErrLockTimeout, wait)
	timer := time.NewTimer(wait)
	select {
	case s.root.slot <- struct{}{}:
		timer.Stop()
	case <-timer.C:
		return nil, timedOut
	}
	unlockRoot := func() { <-s.root.slot }
	// When the slot came free just as the timer fired, select may have taken
	// either; a lock taken past the deadline is given back, so the outcome
	// does not hang on that pick.
	if now().After(deadline) {
		unlockRoot()
		return nil, timedOut
	}
	f, err := os.OpenFile(filepath.Join(s.dir, lockFileName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		unlockRoot()
		return nil, fmt.Errorf("memory: lock file: %w", err)
	}
	pause := 2 * time.Millisecond
	for s.fileLock {
		ok, err := tryFileLock(f)
		if err != nil {
			_ = f.Close()
			unlockRoot()
			return nil, fmt.Errorf("memory: lock: %w", err)
		}
		if ok {
			// The last attempt may have run past the deadline (the sleep
			// before it ended late): give the flock back, then the rest.
			if now().After(deadline) {
				_ = unlockFile(f)
				_ = f.Close()
				unlockRoot()
				return nil, timedOut
			}
			break
		}
		if now().After(deadline) {
			_ = f.Close()
			unlockRoot()
			return nil, timedOut
		}
		time.Sleep(pause)
		if pause < 50*time.Millisecond {
			pause *= 2
		}
	}
	return func() {
		if s.fileLock {
			_ = unlockFile(f)
		}
		_ = f.Close()
		unlockRoot()
	}, nil
}

// SetBeforeLockHookForTest sets fn to run in Apply right before the lock is
// taken; nil removes it. TEST ONLY: production code never calls it. It is
// exported because tests outside this package (tools, harness) change the
// file while a write waits for the lock and cannot reach the lock itself.
// Safe to call while the Store is in use.
func (s *Store) SetBeforeLockHookForTest(fn func()) {
	if fn == nil {
		s.beforeLock.Store(nil)
		return
	}
	s.beforeLock.Store(&fn)
}

// Apply applies e to f in sc: under the lock, over the file as it is on disk
// now. Over budget, a refused edit or any error leaves the file untouched.
// Text the edit writes is masked (internal/redact) before it reaches the
// disk.
func (s *Store) Apply(sc Scope, f File, e Edit) (Change, error) {
	path, err := s.scopePath(sc, f)
	if err != nil {
		return Change{}, err
	}
	budget, _ := LayerBudget(sc.Layer, f)
	redacted := false
	mask := func(text string) string {
		out := redact.Text(text)
		if out != text {
			redacted = true
		}
		return out
	}
	switch e.Action {
	case ActionAdd:
		if strings.TrimSpace(e.Content) == "" {
			return Change{}, fmt.Errorf("%w: add için content boş olamaz", ErrInvalidEdit)
		}
		e.Content = mask(e.Content)
	case ActionReplace:
		if e.OldText == "" || e.NewText == "" {
			return Change{}, fmt.Errorf("%w: replace için old_text ve new_text gerekli (silmek için remove)", ErrInvalidEdit)
		}
		e.NewText = mask(e.NewText)
	case ActionRemove:
		if e.OldText == "" {
			return Change{}, fmt.Errorf("%w: remove için old_text gerekli", ErrInvalidEdit)
		}
	case ActionWrite:
		e.Content = mask(e.Content)
	default:
		return Change{}, fmt.Errorf("%w: eylem %q", ErrInvalidEdit, e.Action)
	}

	added := e.Content
	if e.Action == ActionReplace {
		added = e.NewText
	}

	if hook := s.beforeLock.Load(); hook != nil {
		(*hook)()
	}
	release, err := s.lock()
	if err != nil {
		return Change{}, err
	}
	defer release()
	// Everything from here, Before included, reads the file under the lock.
	// Before MkdirAll: a symlinked agents/ or projects/ would have it create
	// the layer's directory outside the store.
	if err := s.checkLayerPath(sc, path); err != nil {
		return Change{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Change{}, fmt.Errorf("memory: read %s %s: %w", sc.Layer, f, err)
	}
	current := string(data)
	if e.IfDigest != "" && Digest(current) != e.IfDigest {
		return Change{}, ErrStale
	}
	next, err := applyEdit(current, e)
	if err != nil {
		return Change{}, err
	}
	if n := utf8.RuneCountInString(next); n > budget {
		return Change{}, &BudgetError{Scope: sc, File: f, Current: current,
			Used: utf8.RuneCountInString(current), Want: n, Budget: budget}
	}
	if dir := filepath.Dir(path); dir != s.dir {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return Change{}, fmt.Errorf("memory: mkdir %s: %w", sc.Layer, err)
		}
	}
	if err := writeFileAtomic(path, []byte(next)); err != nil {
		return Change{}, fmt.Errorf("memory: write %s %s: %w", sc.Layer, f, err)
	}
	return Change{
		Scope: sc, File: f, Action: e.Action,
		Before: Digest(current), After: Digest(next),
		Content: next, Used: utf8.RuneCountInString(next), Budget: budget,
		Redacted: redacted, Added: added,
	}, nil
}

// ApplyIn is Apply for a session: layer is resolved through view, so a
// layer the session does not see is refused here and not only by the tool's
// schema. An empty layer is the view's narrowest (DefaultWriteScope). A
// read-only view refuses every edit with ErrReadOnly before any layer is
// resolved.
func (s *Store) ApplyIn(view View, layer Layer, f File, e Edit) (Change, error) {
	if view.ReadOnly {
		return Change{}, ErrReadOnly
	}
	sc, err := view.WriteScope(layer)
	if err != nil {
		return Change{}, err
	}
	return s.Apply(sc, f, e)
}

// Scope is the view's scope of layer, ErrScopeNotInView when the view does
// not have that layer.
func (v View) Scope(layer Layer) (Scope, error) {
	for _, sc := range v.Scopes() {
		if sc.Layer == layer {
			return sc, nil
		}
	}
	return Scope{}, fmt.Errorf("%w: %q", ErrScopeNotInView, layer)
}

// DefaultWriteScope is where a write that names no layer goes: the
// narrowest the view has, the agent's layer, else the shared one. Never the
// project layer: a write that did not choose it must not land in a place
// every agent of the project reads. ErrScopeNotInView when the view has
// neither (an isolated session without an agent).
func (v View) DefaultWriteScope() (Scope, error) {
	if sc, ok := AgentScope(v.AgentID); ok {
		return sc, nil
	}
	if !v.Isolated {
		return Shared(), nil
	}
	return Scope{}, fmt.Errorf("%w: scope verilmedi ve geri düşülecek katman yok", ErrScopeNotInView)
}

// WriteScope is the scope a write naming layer goes to ("" for none).
func (v View) WriteScope(layer Layer) (Scope, error) {
	if layer == "" {
		return v.DefaultWriteScope()
	}
	return v.Scope(layer)
}

// applyEdit is e applied to current, or why it cannot be.
func applyEdit(current string, e Edit) (string, error) {
	switch e.Action {
	case ActionAdd:
		entry := strings.Trim(e.Content, "\n")
		base := strings.TrimRight(current, "\n")
		if base == "" {
			return entry + "\n", nil
		}
		return base + "\n" + entry + "\n", nil
	case ActionReplace, ActionRemove:
		at, err := findOnce(current, e.OldText)
		if err != nil {
			return "", err
		}
		if e.Action == ActionReplace {
			return current[:at] + e.NewText + current[at+len(e.OldText):], nil
		}
		return removeAt(current, at, at+len(e.OldText)), nil
	default: // ActionWrite; Apply checked the rest
		return e.Content, nil
	}
}

// findOnce is the offset of old's only occurrence in s. Overlapping
// occurrences count: "aa" is in "aaa" twice, and either could be meant.
func findOnce(s, old string) (int, error) {
	first, count := -1, 0
	for from := 0; from <= len(s); {
		i := strings.Index(s[from:], old)
		if i < 0 {
			break
		}
		if count == 0 {
			first = from + i
		}
		count++
		_, size := utf8.DecodeRuneInString(s[from+i:])
		from += i + max(size, 1)
	}
	switch count {
	case 0:
		return 0, fmt.Errorf("%w: old_text dosyada geçmiyor", ErrNoMatch)
	case 1:
		return first, nil
	default:
		return 0, fmt.Errorf("%w: old_text dosyada %d kez geçiyor; tek bir yeri gösterecek kadar uzun ver", ErrMultipleMatches, count)
	}
}

// removeAt cuts s[i:j]. When the cut text is all of its line(s) the line
// goes too, newline included; then the newlines meeting at the cut are
// collapsed: none at the start of the file, at most one at its end, at most
// one blank line in between. A removed entry leaves no heap of blank lines.
func removeAt(s string, i, j int) string {
	lineStart := strings.LastIndexByte(s[:i], '\n') + 1
	lineEnd := len(s)
	if k := strings.IndexByte(s[j:], '\n'); k >= 0 {
		lineEnd = j + k
	}
	if strings.TrimSpace(s[lineStart:i]) == "" && strings.TrimSpace(s[j:lineEnd]) == "" {
		i, j = lineStart, lineEnd
		if j < len(s) {
			j++
		}
	}
	out := s[:i] + s[j:]
	a, b := i, i
	for a > 0 && out[a-1] == '\n' {
		a--
	}
	for b < len(out) && out[b] == '\n' {
		b++
	}
	keep := b - a
	switch {
	case a == 0:
		keep = 0
	case b == len(out):
		keep = min(keep, 1)
	default:
		keep = min(keep, 2)
	}
	return out[:a] + strings.Repeat("\n", keep) + out[b:]
}
