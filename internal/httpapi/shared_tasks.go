package httpapi

import (
	"context"
	"errors"
	"log"
	"strconv"
	"strings"
	"time"

	"amadeus/internal/harness/room"
	"amadeus/internal/harness/tools"
)

// The shared task board (H6.2c, the gateway's -shared-tasks flag): the main
// chat's board is also read and written by the workers it invited. The tools
// and the store do the work; this file is the gateway's side of it: the tasks
// event a worker's change (or a release) puts on the chat's running turns, and
// the releases that follow a worker stopped, failed or gone.

// EnableSharedTasks turns the shared board on. Called once at start, before
// any turn is built, so a session's tool list never changes.
func (d *HarnessDeps) EnableSharedTasks() {
	if d == nil || d.Engine == nil || d.Engine.Room == nil {
		return
	}
	d.Engine.SharedTasks = &tools.SharedTasks{Changed: func(_ context.Context, boardID string, c tools.TaskChange) {
		d.goals.notify(boardID, tasksEvent(c))
	}}
	d.Engine.Room.SetSharedTasks(true)
	d.Engine.Room.SetTaskReleaseHook(d.noteTaskRelease)
}

func (d *HarnessDeps) sharedTasksOn() bool {
	return d != nil && d.Engine != nil && d.Engine.Room != nil && d.Engine.Room.SharedTasks()
}

// noteTaskRelease tells the chat its board changed because a worker gave tasks
// back.
func (d *HarnessDeps) noteTaskRelease(ctx context.Context, rel room.TaskRelease) {
	if len(rel.IDs) == 0 || d.Engine == nil || d.Engine.Room == nil {
		return
	}
	board, err := d.Engine.Room.BoardTasks(ctx, rel.BoardID)
	if err != nil {
		return
	}
	d.goals.notify(rel.BoardID, tasksEvent(tools.TaskChange{
		Kind: tools.TaskChangeUpdated, Tasks: tools.NewTaskBoard(board), BoardID: rel.BoardID,
		Message: "[" + rel.AgentID + "] bıraktı: " + releasedIDs(rel.IDs),
	}))
}

// releaseSessionTasks gives back the open tasks of the worker session is, when
// the board is shared, as far as they were written before endedAt (the moment
// the turn it speaks for ended). A session that is no worker is none of its
// business.
func (d *HarnessDeps) releaseSessionTasks(ctx context.Context, sessionID string, endedAt time.Time) {
	if !d.sharedTasksOn() || sessionID == "" {
		return
	}
	if _, err := d.Engine.Room.ReleaseWorkerTasksOfSessionBefore(ctx, sessionID, endedAt); err != nil &&
		!errors.Is(err, room.ErrNotWorker) && !errors.Is(err, room.ErrClosed) {
		log.Printf("httpapi: %s görevleri bırakılamadı: %v", sessionID, err)
	}
}

// releaseStrandedTasks is the start's sweep: a worker with open tasks and
// neither a turn queued, running or awaiting approval nor a result still owed
// will not finish them, so they go back to the board. Gone workers (left, room
// closed, result failed / interrupted / closed) and workers without a result row
// whose last turn ended failed or interrupted (the gateway died with it) are
// stranded; one whose last turn completed keeps its tasks, as it does live.
// It must run after RecoverOrphanTurns, which settles the turns the dead
// gateway left running, and after the owed results were settled (a reminder
// turn queued by that is a turn that will run).
func (d *HarnessDeps) releaseStrandedTasks(ctx context.Context) {
	if !d.sharedTasksOn() {
		return
	}
	holders, err := d.Engine.Room.HoldingWorkers(ctx)
	if err != nil {
		log.Printf("httpapi: sahipsiz kalan görevler okunamadı: %v", err)
		return
	}
	for _, w := range holders {
		if busy, err := d.sessionHasTurn(ctx, w.SessionID, ""); err != nil || busy {
			continue
		}
		if !w.Gone && !d.lastTurnEndedBadly(ctx, w.SessionID) {
			continue
		}
		if _, err := d.Engine.Room.ReleaseWorkerTasks(ctx, w.RoomID, w.AgentID); err != nil {
			log.Printf("httpapi: %s görevleri bırakılamadı: %v", w.SessionID, err)
		}
	}
}

// lastTurnEndedBadly says the session's latest turn is over and ended failed or
// interrupted, with no approval card still open. Anything else (no turn yet,
// running, awaiting approval, completed) or a log that cannot be read says no.
func (d *HarnessDeps) lastTurnEndedBadly(ctx context.Context, sessionID string) bool {
	if d.Events == nil {
		return false
	}
	p, err := d.Events.ReadProjection(ctx, sessionID)
	if err != nil {
		return false
	}
	if p.ActiveTurnID != "" || p.PendingApprovals > 0 {
		return false
	}
	return p.Status == "failed" || p.Status == "interrupted"
}

func releasedIDs(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = "#" + strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, ", ")
}
