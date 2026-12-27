package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"amadeus/internal/harness/room"
	"amadeus/internal/worktree"
)

// Cleaning up a worker's worktree (H6.2b). Removing is irreversible, so the
// worktree and its branch go only when every safety condition holds (see
// worktree.RemoveMerged) and the worker has no turn, running or queued; anything
// uncertain keeps them. The removal runs holding the worker's gate: a turn that
// starts meanwhile waits and then finds the record removed (an open error), or
// the removal gives up because a turn is running.

// idleWorkspaceAfter is how long a finished worker of an open room is left alone
// before the sweep tries to clean it up.
const idleWorkspaceAfter = 24 * time.Hour

// TurnProbe says whether the session has a turn running or queued, which the
// worker's gate alone cannot (a queued turn has not taken it yet).
type TurnProbe func(ctx context.Context, sessionID string) (bool, error)

// RemoveOutcome is what a removal attempt found and did.
type RemoveOutcome struct {
	// Found: the agent has a worktree record.
	Found bool
	// Removed: the worktree and its branch are gone (the record says removed).
	Removed bool
	// KeptReason says why they stay (short, Turkish; empty when Removed).
	KeptReason string
	Branch     string
}

// removeWorkspaceFn is a seam for tests.
var removeWorkspaceFn = RemoveWorkspace

// RemoveWorkspace tries to remove one worker's worktree and branch. workersDir is
// the directory worker worktrees live in; a worktree outside it is never removed.
// It never returns an error: what it cannot do it keeps, with the reason.
func RemoveWorkspace(ctx context.Context, store *room.Store, workersDir, roomID, agentID string, hasTurn TurnProbe) RemoveOutcome {
	w, found, err := store.WorkspaceFor(ctx, roomID, agentID)
	if err != nil {
		return RemoveOutcome{Found: true, KeptReason: "kayıt okunamadı: " + shortError(err)}
	}
	if !found {
		return RemoveOutcome{}
	}
	out := RemoveOutcome{Found: true, Branch: w.Branch}
	keep := func(format string, args ...any) RemoveOutcome {
		out.KeptReason = fmt.Sprintf(format, args...)
		return out
	}
	if w.State == room.WorkspaceRemoved {
		out.Removed = true
		return out
	}
	if w.State != room.WorkspaceActive && w.State != room.WorkspaceFinished {
		return keep("worktree kullanılabilir durumda değil (%s)", w.State)
	}
	if workersDir == "" {
		return keep("işçi worktree dizini bilinmiyor")
	}
	base, err := realPathOf(workersDir)
	if err != nil {
		return keep("işçi worktree dizini çözülemedi: %s", shortError(err))
	}
	g := gateOf(roomID, agentID)
	if !g.startCommit() {
		return keep("işçinin turu sürüyor")
	}
	defer g.finishCommit()
	// Read again under the gate: what the record says now is what is judged.
	if w, found, err = store.WorkspaceFor(ctx, roomID, agentID); err != nil || !found {
		return keep("kayıt okunamadı")
	}
	if w.State == room.WorkspaceRemoved {
		out.Removed = true
		return out
	}
	if hasTurn == nil {
		return keep("işçinin turu olup olmadığı bilinmiyor")
	}
	busy, err := hasTurn(ctx, room.SessionIDFor(roomID, agentID))
	if err != nil {
		return keep("işçinin turları okunamadı: %s", shortError(err))
	}
	if busy {
		return keep("işçinin turu sürüyor ya da kuyrukta")
	}
	// Whatever the worker wrote after its last commit goes on its branch first (the
	// work is recorded, not lost); that makes the branch unmerged, so it is kept. A
	// commit that fails leaves the tree dirty and the removal keeps it too.
	_ = commitWorkspace(ctx, store, roomID, agentID)
	if w, found, err = store.WorkspaceFor(ctx, roomID, agentID); err != nil || !found {
		return keep("kayıt okunamadı")
	}
	rem := worktree.RemoveMerged(worktree.Recorded{Path: w.Path, Root: w.WorktreeRoot, RepoDir: w.RepoDir, CommonDir: w.CommonDir}, w.Branch, w.BaseSHA, base)
	if !rem.Removed {
		return keep("%s", rem.Reason)
	}
	if err := store.MarkWorkspaceRemoved(context.WithoutCancel(ctx), roomID, agentID); err != nil {
		return keep("worktree silindi ama kayıt güncellenemedi (sonraki denemede tamamlanır): %s", shortError(err))
	}
	out.Removed = true
	return out
}

// StartupGates are the gates of the workers an earlier run left unsettled
// (active, creating or broken rows), taken at gateway start from the database
// alone (no git) before the queue worker starts. The git work then goes on in the
// background while a turn of such a worker waits at its gate; each gate is let go
// when that worker is settled, and all of them when the recovery ends or stops.
type StartupGates struct {
	mu   sync.Mutex
	held map[string]*workerGate
}

func gateKey(roomID, agentID string) string { return roomID + "\x00" + agentID }

// ReserveStartupGates takes the gate of every unsettled worker. It reads the
// database only. A worker that already has a turn running is skipped (that
// turn's own end commits).
func ReserveStartupGates(ctx context.Context, store *room.Store) (*StartupGates, error) {
	s := &StartupGates{held: map[string]*workerGate{}}
	if store == nil {
		return s, nil
	}
	active, err := store.ActiveWorkspaces(ctx)
	if err != nil {
		return s, err
	}
	unsettled, err := store.UnsettledWorkspaces(ctx)
	if err != nil {
		return s, err
	}
	for _, w := range append(active, unsettled...) {
		key := gateKey(w.RoomID, w.AgentID)
		if s.held[key] != nil {
			continue
		}
		if g := gateOf(w.RoomID, w.AgentID); g.startCommit() {
			s.held[key] = g
		}
	}
	return s, nil
}

// Holds says whether the worker's gate is held by the recovery.
func (s *StartupGates) Holds(roomID, agentID string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held[gateKey(roomID, agentID)] != nil
}

// Release lets the worker's gate go (once; later calls do nothing).
func (s *StartupGates) Release(roomID, agentID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	key := gateKey(roomID, agentID)
	g := s.held[key]
	delete(s.held, key)
	s.mu.Unlock()
	if g != nil {
		g.finishCommit()
	}
}

// ReleaseAll lets every gate still held go.
func (s *StartupGates) ReleaseAll() {
	if s == nil {
		return
	}
	s.mu.Lock()
	held := s.held
	s.held = map[string]*workerGate{}
	s.mu.Unlock()
	for _, g := range held {
		g.finishCommit()
	}
}

// RecoverActiveWorkspaces settles, once after a gateway start, the workers whose
// turn was cut short by the stop: a worktree still active has no turn running,
// so what its worker wrote is committed to its branch (the way a turn's end
// does) and the worktree becomes finished. A commit that fails is noted on the
// record and does not fail anything. The worker's gate is the one reserved at
// start (gates, may be nil: it is then taken here): a turn that starts meanwhile
// waits, and a worker whose turn started first is left to that turn's own end.
// Each held gate is let go after its worker's commit, all of them on return. It
// returns how many workers it settled.
func RecoverActiveWorkspaces(ctx context.Context, store *room.Store, gates *StartupGates) (int, error) {
	if store == nil {
		return 0, nil
	}
	defer gates.ReleaseAll()
	active, err := store.ActiveWorkspaces(ctx)
	if err != nil || len(active) == 0 {
		return 0, err
	}
	settled := 0
	for _, w := range active {
		if ctx.Err() != nil {
			return settled, ctx.Err()
		}
		if gates.Holds(w.RoomID, w.AgentID) {
			_ = commitWorkspace(ctx, store, w.RoomID, w.AgentID)
			gates.Release(w.RoomID, w.AgentID)
			settled++
			continue
		}
		g := gateOf(w.RoomID, w.AgentID)
		if !g.startCommit() {
			continue
		}
		_ = commitWorkspace(ctx, store, w.RoomID, w.AgentID)
		g.finishCommit()
		settled++
	}
	return settled, nil
}

// SweepReport counts what one sweep did.
type SweepReport struct {
	Tried, Removed, Kept int
}

// SweepWorkspaces tries to remove the worktrees that are due: those of a room
// that is no longer open or of a worker that has left, at once; a finished worker
// of an open room only after it has been idle for a day. An active worker of an
// open room is never due. It does as much work as there are due worktrees: with
// none it makes no git call. It stops when ctx ends.
func SweepWorkspaces(ctx context.Context, store *room.Store, workersDir string, now time.Time, hasTurn TurnProbe) (SweepReport, error) {
	var rep SweepReport
	if store == nil {
		return rep, nil
	}
	candidates, err := store.CleanupCandidates(ctx)
	if err != nil {
		return rep, err
	}
	for _, c := range candidates {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		due := c.RoomStatus != room.StatusOpen || c.Left ||
			(c.State == room.WorkspaceFinished && now.Sub(c.UpdatedAt) >= idleWorkspaceAfter)
		if !due {
			continue
		}
		rep.Tried++
		if out := removeWorkspaceFn(ctx, store, workersDir, c.RoomID, c.AgentID, hasTurn); out.Removed {
			rep.Removed++
		} else {
			rep.Kept++
		}
	}
	return rep, nil
}

// CountOrphanWorktrees counts the directories under the workers directory that no
// record names. They are never removed: they may be somebody's work.
func CountOrphanWorktrees(ctx context.Context, store *room.Store, workersDir string) (int, error) {
	if store == nil || workersDir == "" {
		return 0, nil
	}
	base, err := realPathOf(workersDir)
	if err != nil {
		return 0, nil
	}
	entries, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if len(entries) == 0 {
		return 0, nil
	}
	roots, err := store.WorkspaceRoots(ctx)
	if err != nil {
		return 0, err
	}
	known := make(map[string]bool, len(roots))
	for _, r := range roots {
		known[filepath.Clean(r)] = true
	}
	orphans := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if !known[filepath.Join(base, e.Name())] {
			orphans++
		}
	}
	return orphans, nil
}
