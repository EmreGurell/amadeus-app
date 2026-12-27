package tools

import (
	"context"
	"fmt"
	"sync"

	"amadeus/internal/harness/room"
)

// The gate of one isolated worker (H6.2a): a lock keyed by the worker, and a
// mark that says a turn is running. Every path that opens a turn for the worker
// (the queue, a direct stream, the continuation after an approval) takes the gate
// and sets the mark, and clears it when the turn is over. A commit runs only
// while the mark is clear, holding the gate: a turn that starts meanwhile waits
// for the commit, and a commit that finds a turn running does not happen (that
// turn's own end commits). So nothing a turn writes can fall into, or be torn by,
// a commit. Reports only read the mark.

type workerGate struct {
	mu         sync.Mutex
	cond       *sync.Cond
	turns      int
	committing bool
}

var workerGates sync.Map

func gateOf(roomID, agentID string) *workerGate {
	key := roomID + "\x00" + agentID
	if g, ok := workerGates.Load(key); ok {
		return g.(*workerGate)
	}
	g := &workerGate{}
	g.cond = sync.NewCond(&g.mu)
	actual, _ := workerGates.LoadOrStore(key, g)
	return actual.(*workerGate)
}

// beginTurn marks a turn as running; it waits while a commit runs.
func (g *workerGate) beginTurn() {
	g.mu.Lock()
	for g.committing {
		g.cond.Wait()
	}
	g.turns++
	g.mu.Unlock()
}

func (g *workerGate) endTurn() {
	g.mu.Lock()
	if g.turns > 0 {
		g.turns--
	}
	g.mu.Unlock()
}

// startCommit takes the gate for a commit. It waits for another commit, and says
// false (taking nothing) when a turn runs.
func (g *workerGate) startCommit() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for g.committing {
		g.cond.Wait()
	}
	if g.turns > 0 {
		return false
	}
	g.committing = true
	return true
}

// endTurnAndStartCommit is the end of a turn and the take of the gate for its
// commit in one step: there is no moment in between at which the worker looks
// idle but its work is not recorded. It says false when another turn is running
// still.
func (g *workerGate) endTurnAndStartCommit() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.turns > 0 {
		g.turns--
	}
	for g.committing {
		g.cond.Wait()
	}
	if g.turns > 0 {
		return false
	}
	g.committing = true
	return true
}

func (g *workerGate) finishCommit() {
	g.mu.Lock()
	g.committing = false
	g.cond.Broadcast()
	g.mu.Unlock()
}

// busy: a turn runs or a commit is being made (the record is not final yet).
func (g *workerGate) busy() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.turns > 0 || g.committing
}

// workerTurnActive reports whether the worker has a turn running (or a commit
// being made after one): what its record says is not final yet.
func workerTurnActive(roomID, agentID string) bool {
	if g, ok := workerGates.Load(roomID + "\x00" + agentID); ok {
		return g.(*workerGate).busy()
	}
	return false
}

// WorkerTurn is the mark of one running turn of an isolated worker.
type WorkerTurn struct {
	store           *room.Store
	roomID, agentID string
	gate            *workerGate
	once            sync.Once
}

// BeginWorkerTurn is what every path that opens a turn for a session calls before
// anything of the turn can write: it marks the turn running (waiting while a
// commit of that worker's worktree runs). The turn is over with Finish (end, then
// commit the work) or End (end only, e.g. a turn parked on an approval, or one
// that is about to be retried). A session that is not an isolated worker's has no
// gate; the returned turn does nothing.
//
// An error means the turn must not run: the record could not be read (an
// ungated turn could write under a commit), the worktree is no longer the
// worker's own, or the room's worktree seats are all taken. A finished worktree
// becomes active here, when the turn really starts, so a dispatch that fails
// earlier holds no seat.
func BeginWorkerTurn(ctx context.Context, store *room.Store, sessionID string) (*WorkerTurn, error) {
	if store == nil {
		return &WorkerTurn{}, nil
	}
	w, found, err := store.WorkspaceForSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if !found {
		return &WorkerTurn{}, nil
	}
	g := gateOf(w.RoomID, w.AgentID)
	g.beginTurn()
	// Read again under the gate: a commit that just ended may have changed it.
	w, found, err = store.WorkspaceFor(ctx, w.RoomID, w.AgentID)
	if err == nil && !found {
		err = fmt.Errorf("%s için worktree kaydı kayboldu", sessionID)
	}
	if err == nil {
		err = verifyWorkspace(w)
	}
	if err == nil && w.State != room.WorkspaceActive {
		if _, rerr := store.ReactivateWorkspace(ctx, w.RoomID, w.AgentID, maxRoomWorktrees); rerr != nil {
			err = seatError(w.AgentID, rerr)
		}
	}
	if err != nil {
		g.endTurn()
		return nil, err
	}
	return &WorkerTurn{store: store, roomID: w.RoomID, agentID: w.AgentID, gate: g}, nil
}

// End clears the mark without a commit. Calling it again, or after Finish, does
// nothing.
func (t *WorkerTurn) End() {
	if t == nil || t.gate == nil {
		return
	}
	t.once.Do(t.gate.endTurn)
}

// Finish ends the turn and records the worker's work on its branch (see
// FinalizeWorkspace) in one step under the gate. When another turn of the worker
// is running nothing is committed (that turn's own end does). Calling it again,
// or after End, does nothing.
func (t *WorkerTurn) Finish(ctx context.Context) error {
	if t == nil || t.gate == nil {
		return nil
	}
	var err error
	t.once.Do(func() {
		if !t.gate.endTurnAndStartCommit() {
			return
		}
		defer t.gate.finishCommit()
		err = commitWorkspace(ctx, t.store, t.roomID, t.agentID)
	})
	return err
}
