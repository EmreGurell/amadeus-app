package httpapi

import (
	"context"
	"fmt"
	"log"

	"amadeus/internal/harness/tools"
)

// A worker invited with isolation:"worktree" runs in its own git worktree
// (H6.2a). Every path that opens a turn for a session asks the one question
// below, so a worker is never sent back to the inviting agent's directory by a
// path that did not know about the worktree:
//
//   - roomDispatcher.dispatch: the first invite, a mention, ResumeAgent, the
//     result reminder and correction turns, a group invite, the user's own
//     message into the room;
//   - prepareHarnessTurn and handleHarnessStream: a turn or a steer posted to the
//     session over HTTP (the directory is resolved before it is validated);
//   - executeQueuedTurn: the queued turn is resolved again when it runs, so a
//     command queued before the worktree existed, or with a stale directory,
//     still runs in the worktree;
//   - resumeFromDisk: the continuation after an approval.
//
// The same paths take the worker's gate (beginWorkerTurn) and end it with a
// commit when the turn is over, whichever way it ended (queue, direct stream,
// continuation after an approval; a turn parked on an approval commits nothing).

// workerWorkDir is where a turn of sessionID runs: its worktree when the session
// is an isolated worker's, fallback otherwise. A worktree whose directory is gone
// is an error, never the fallback.
func (d *HarnessDeps) workerWorkDir(ctx context.Context, sessionID, fallback string) (string, error) {
	if d == nil || d.Engine == nil {
		return fallback, nil
	}
	if d.Engine.Room == nil {
		return fallback, nil
	}
	// Asked of the record, not guessed from the path: the dispatcher already
	// puts the worktree into the command, so fallback may BE the worktree.
	if _, isolated, err := d.Engine.Room.WorkspaceForSession(ctx, sessionID); err != nil {
		return "", err
	} else if !isolated {
		return fallback, nil
	}
	dir, err := tools.WorkDirForSession(ctx, d.Engine.Room, sessionID, fallback)
	if err != nil {
		return "", err
	}
	// A worktree is checked against the roots allowed NOW on every path, also
	// the ones that validate nothing else (a queued turn, a continuation after
	// an approval): a root policy tightened since the invite holds here too.
	if _, err := validateWorkdir(dir, d.Engine.AllowedWorkdirRoots); err != nil {
		return "", fmt.Errorf("işçinin worktree'si artık izinli köklerin dışında (%s): %w", dir, err)
	}
	return dir, nil
}

// workerTurn is the mark of one turn of an isolated worker (tools.WorkerTurn):
// every path that runs a turn takes it before the turn can write and ends it when
// the turn is over. Taking it waits for a commit of the worker's worktree that
// is running; ending it with done(true) records the turn's work in one step with
// the end (the worker's gate), so no report sees a worker that looks idle with
// its work unrecorded.
type workerTurn struct {
	d         *HarnessDeps
	sessionID string
	turn      *tools.WorkerTurn
}

// An error means the turn must not run (tools.BeginWorkerTurn).
func (d *HarnessDeps) beginWorkerTurn(sessionID string) (*workerTurn, error) {
	if d == nil || d.Engine == nil || d.Engine.Room == nil {
		return &workerTurn{}, nil
	}
	turn, err := tools.BeginWorkerTurn(context.Background(), d.Engine.Room, sessionID)
	if err != nil {
		return nil, err
	}
	return &workerTurn{d: d, sessionID: sessionID, turn: turn}, nil
}

// done ends the turn. With finalize the work is committed to the worker's branch
// (a turn that was interrupted counts: its partial work is recorded too); without
// it (parked on an approval, about to be retried) nothing is.
func (t *workerTurn) done(finalize bool) {
	if t == nil || t.turn == nil {
		return
	}
	if !finalize {
		t.turn.End()
		return
	}
	if err := t.turn.Finish(context.Background()); err != nil {
		log.Printf("httpapi: %s worktree'si kaydedilemedi: %v", t.sessionID, err)
	}
}

// finalizeWorkerSession records an isolated worker's changes on its branch once
// the worker has stopped: StopSession has stopped it. A turn that still runs
// holds the worker's gate and is not committed under (its own end commits).
// Nothing for a session that has no worktree.
func (d *HarnessDeps) finalizeWorkerSession(sessionID string) {
	if d == nil || d.Engine == nil || d.Engine.Room == nil {
		return
	}
	ctx := context.Background()
	w, found, err := d.Engine.Room.WorkspaceForSession(ctx, sessionID)
	if err != nil {
		log.Printf("httpapi: %s için worktree kaydı okunamadı: %v", sessionID, err)
		return
	}
	if !found {
		return
	}
	if err := tools.FinalizeWorkspace(ctx, d.Engine.Room, w.RoomID, w.AgentID); err != nil {
		log.Printf("httpapi: %s worktree'si kaydedilemedi: %v", sessionID, err)
	}
}
