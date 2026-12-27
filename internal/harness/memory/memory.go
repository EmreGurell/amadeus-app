// Package memory is Katman 0 of the harness memory design (Amadeus#20): a
// small, curated set of durable facts that goes into every session's system
// prompt as a block pinned for the session.
//
// This is the layer that closes the gap found by reading the code on
// 2026-09-02: Amadeus's learning loop was one-way. internal/router held a
// Mem0Adder (Add, no Search), mem0client.Search was called from exactly one
// place - the dashboard's manual search box - and nothing on the router/cliexec
// path injected memory into a prompt. Everything written was written to a
// place no agent ever read from. (Mem0 itself was retired from Amadeus
// entirely 2026-09-19, #23 - this historical note is about the gap that
// motivated this package, not a still-live dependency.)
//
// Two properties are deliberate, both taken from Hermes:
//
//   - Bounded, in characters. A budget the agent can see forces curation. When
//     a write would exceed it the tool returns an ERROR rather than silently
//     truncating, so the agent has to consolidate before it can write again.
//     Silent truncation would make memory evaporate without anyone noticing.
//   - Pinned per session (H4.1a). The block is rendered once, on a session's
//     first turn, and pinned to the session's own record (the conversation);
//     every later turn and every resume sends those same bytes. Writes go to
//     disk immediately but do not change a running session's block: the
//     session that wrote already has the tool result in its history, and a
//     write by another session or agent reaches it as an update appended to
//     a user message (ComputeUpdate), never as a new system prompt. Only a
//     compaction - where the prefix changes anyway - renders it again. A block
//     that changed mid-conversation would rewrite the whole cached prefix
//     (system prompt plus history) on the turn it changed.
//
// Layers (H4.1a, layers.go): the shared layer is the two files at the store
// root (MEMORY.md, USER.md, where the single-store layout always kept them);
// an agent layer lives under agents/<safe name>/ and a project layer under
// projects/<chat project id>/, each a MEMORY.md of its own.
package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// File names the two Katman 0 documents. They are kept separate because they
// age differently: what the agent learned about this environment changes often,
// while who the user is barely changes at all.
type File string

const (
	// FileMemory holds what the agent has learned - environment quirks,
	// lessons, conventions.
	FileMemory File = "MEMORY"
	// FileUser holds the user profile and preferences.
	FileUser File = "USER"
)

// Character budgets, in runes. Hermes's own numbers, kept verbatim rather than
// re-derived: ~800 and ~500 tokens respectively, which is the scale at which a
// block is worth carrying in every prompt.
//
// Runes, not bytes: this vault and these conversations are Turkish, where a
// byte budget would silently cost the user a third of their space.
const (
	BudgetMemory = 2200
	BudgetUser   = 1375
	// The agent and project layers (H4.1a) hold a MEMORY.md each, with the
	// shared MEMORY.md's budget: the whole block stays near 8.000 characters.
	BudgetAgentMemory   = 2200
	BudgetProjectMemory = 2200
)

// ErrBudgetExceeded is returned by Write when content does not fit. Callers
// map it to the tool contract's budget_exceeded class.
var ErrBudgetExceeded = errors.New("memory: character budget exceeded")

// ErrUnknownFile is returned for a File that is not MEMORY or USER.
var ErrUnknownFile = errors.New("memory: unknown file")

// Store owns the memory files on disk: the shared layer's two at the root,
// the agent and project layers' in their subdirectories (layers.go).
//
// Writes replace a file atomically (temp file in the same directory, fsync,
// rename), so a reader - in this process or another one sharing the
// directory, such as `amadeus chat` next to the gateway - sees either the old
// content or the new, never a truncated file; readers take no lock.
//
// Every write is a read-modify-write since H4.1b (Apply: an entry added to
// the file as it is now), so writers take a lock: the root's in-process lock
// (shared by every Store opened on the same directory) orders this
// process's own, an advisory flock on the root's lock file every process's
// (edit.go; on a platform without flock, the in-process lock alone).
type Store struct {
	// dir is the canonical root (canonicalRoot at Open); every file path and
	// the root lock's key derive from it.
	dir string
	// root is the in-process lock of dir, from rootLocks: the same for
	// every Store on the same canonical directory.
	root *rootLock
	// beforeLock, when set, runs in Apply right before the lock is taken: a
	// test hook to change the file while a write waits
	// (SetBeforeLockHookForTest). Atomic, as a test may set it while another
	// goroutine writes.
	beforeLock atomic.Pointer[func()]
	// lockWait bounds the wait for another writer's lock; zero is
	// defaultLockWait.
	lockWait time.Duration
	// now is the lock's clock; nil is time.Now. A test sets it to put the
	// deadline in the past at a chosen point of lock().
	now func() time.Time
	// fileLock: take the lock file's flock as well. Open sets it to
	// crossProcessLock; a test turns it off to run the lock_other path.
	fileLock bool
}

// Open returns a Store rooted at dir, creating it if needed. The default
// location is ~/.amadeus/harness/memory/, which will not exist on a fresh
// machine.
//
// The lock file is created here, private and empty, so that a write never
// adds a file to the root as a side effect; when it cannot be created now the
// first write tries again.
func Open(dir string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("memory: dir is required")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("memory: mkdir %s: %w", dir, err)
	}
	// The root is resolved once, here, and both the files and the lock key
	// come from that one value: a Store stays bound to the directory dir
	// named at Open. A symlinked dir turned to another directory later does
	// not move this Store (it would write the new target under the old
	// target's lock); a restart picks the new target up.
	root := canonicalRoot(dir)
	if f, err := os.OpenFile(filepath.Join(root, lockFileName), os.O_RDWR|os.O_CREATE, 0o600); err == nil {
		_ = f.Close()
	}
	return &Store{dir: root, root: rootLockFor(root), fileLock: crossProcessLock}, nil
}

// Dir returns the directory the store writes to: the canonical root
// resolved at Open (absolute, symlinks resolved), not necessarily the
// spelling Open was given.
func (s *Store) Dir() string { return s.dir }

// Budget returns the character budget for f in the shared layer.
func Budget(f File) (int, error) { return LayerBudget(LayerShared, f) }

// Read returns f's content in the shared layer. A file that has never been
// written reads as empty rather than as an error - an agent asking about
// memory on a fresh machine should be told "nothing yet", not handed a
// failure.
func (s *Store) Read(f File) (string, error) { return s.ReadScope(Shared(), f) }

// Write replaces f's content in the shared layer.
//
// Over budget is an error and the file is left untouched. This is the rule
// that makes the budget mean something: a truncating write would drop whatever
// the agent considered least important last, which is exactly the judgement
// call it should be making itself.
func (s *Store) Write(f File, content string) error { return s.WriteScope(Shared(), f, content) }

// writeFileAtomic follows the pending store's temp-and-rename pattern, plus
// an fsync so a crash right after the rename cannot leave an empty file.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once the rename succeeded
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// Usage reports how much of f's budget is in use in the shared layer.
func (s *Store) Usage(f File) (used, budget int, err error) { return s.UsageScope(Shared(), f) }

// Block renders the memory block of the shared view (View{}), the layout
// every caller had before the layers. Rendering always reflects the disk;
// pinning it to a session is the caller's job (see the package doc).
func (s *Store) Block() (string, error) { return s.BlockFor(View{}) }
