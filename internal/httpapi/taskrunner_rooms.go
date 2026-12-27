package httpapi

import (
	"context"
	"errors"
	"net/http"

	"amadeus/internal/harness/room"
	"amadeus/internal/taskrunner"
	"amadeus/internal/worktree"
)

// taskRunnerRoomClient implements taskrunner.RoomClient over this gateway's
// own RoomsDeps - the same room.Store/RoomDispatcher/worktree path
// POST/GET/DELETE /v1/rooms already use (see handleRoomCreate/Status/Close).
// It exists so a server-side "loop" task (Amadeus#27 6a-5a) dispatches into
// exactly the same rooms an HTTP caller or InviteAgent would, in-process -
// no self-addressed HTTP call, no second copy of the worktree/validation
// logic. taskrunner cannot import httpapi (httpapi already imports
// taskrunner, for GatewayExecutor et al.), so this adapter has to live here,
// the same reason NewRoomDispatcher (harness_room.go) does.
type taskRunnerRoomClient struct {
	rooms               *RoomsDeps
	allowedWorkdirRoots []string
	harness             *HarnessDeps
}

// NewTaskRunnerRoomClient builds the RoomClient a server task runner needs.
// rooms may be nil (no harness configured) - Create/Status/Close then all
// report the room subsystem is unavailable, the same "not configured yet"
// signal handleRoomCreate gives an HTTP caller (503).
func NewTaskRunnerRoomClient(rooms *RoomsDeps, allowedWorkdirRoots []string, harness ...*HarnessDeps) taskrunner.RoomClient {
	client := &taskRunnerRoomClient{rooms: rooms, allowedWorkdirRoots: allowedWorkdirRoots}
	if len(harness) > 0 {
		client.harness = harness[0]
	}
	return client
}

func (c *taskRunnerRoomClient) notReady() error {
	return &taskrunner.RoomOpError{Status: http.StatusServiceUnavailable, Message: "odalar yapılandırılmamış (harness devre dışı)"}
}

// Create mirrors handleRoomCreate: resolve a work directory (a fresh
// worktree from RepoDir, or an existing WorkDir a continuation supplies),
// validate it against the same allowed roots every other harness entry
// point enforces, create the room row, and dispatch its first turn. req.
// RoomID is always pre-set by the caller (taskrunner.loopRoomID) so a lease
// lost mid-call can still address whatever room might have started (QA-1).
func (c *taskRunnerRoomClient) Create(ctx context.Context, req taskrunner.RoomCreate) (taskrunner.RoomSnapshot, error) {
	if !c.rooms.ready() {
		return taskrunner.RoomSnapshot{}, c.notReady()
	}
	if req.TargetAgentID == "" || req.Task == "" || req.RoomID == "" {
		return taskrunner.RoomSnapshot{}, &taskrunner.RoomOpError{
			Status: http.StatusBadRequest, Message: "target_agent_id, task ve room_id gerekli",
		}
	}
	if req.WorkDir == "" && req.RepoDir == "" {
		return taskrunner.RoomSnapshot{}, &taskrunner.RoomOpError{
			Status: http.StatusBadRequest, Message: "work_dir (devam) veya repo_dir (yeni) gerekli",
		}
	}
	if c.rooms.Agents != nil {
		if _, ok := c.rooms.Agents.Resolve(req.TargetAgentID); !ok {
			return taskrunner.RoomSnapshot{}, &taskrunner.RoomOpError{
				Status: http.StatusBadRequest, Message: "unknown target_agent_id: " + req.TargetAgentID,
			}
		}
	}

	// Amadeus#27 6e-1: resolved BEFORE Create so the recorded value is the
	// exact commit the new branch actually started from, not a moving
	// "HEAD" that could name something else by the time anyone reads it
	// back. Empty on the continuation branch (req.WorkDir already set) -
	// that room's start commit was already recorded on the FIRST task
	// that created it, not this one.
	var startCommitSHA string
	workDir := expandHome(req.WorkDir)
	if workDir == "" {
		sha, err := worktree.ResolveRef(req.RepoDir, "HEAD")
		if err != nil {
			return taskrunner.RoomSnapshot{}, &taskrunner.RoomOpError{Status: http.StatusInternalServerError, Message: "HEAD resolve failed: " + err.Error()}
		}
		startCommitSHA = sha
		path, err := worktree.Create(req.RepoDir, c.rooms.WorktreeBaseDir, "room-"+req.RoomID, sha)
		if err != nil {
			return taskrunner.RoomSnapshot{}, &taskrunner.RoomOpError{Status: http.StatusInternalServerError, Message: "worktree create failed: " + err.Error()}
		}
		workDir = path
	} else if !worktree.Exists(workDir) {
		return taskrunner.RoomSnapshot{}, &taskrunner.RoomOpError{Status: http.StatusBadRequest, Message: "work_dir does not exist: " + workDir}
	}
	workDir, err := validateWorkdir(workDir, c.allowedWorkdirRoots)
	if err != nil {
		return taskrunner.RoomSnapshot{}, &taskrunner.RoomOpError{Status: http.StatusBadRequest, Message: err.Error()}
	}

	targetSession := room.SessionIDFor(req.RoomID, req.TargetAgentID)
	if _, err := c.rooms.Store.CreateRoom(ctx, req.RoomID, req.TargetAgentID, targetSession, workDir, c.rooms.MaxTurns, c.rooms.MaxCostUSD); err != nil {
		return taskrunner.RoomSnapshot{}, &taskrunner.RoomOpError{Status: http.StatusInternalServerError, Message: "room create failed: " + err.Error()}
	}
	// Before the first turn can be claimed, which reads it.
	c.harness.linkTaskRoom(req.RoomID, req.Notices)
	if err := c.rooms.Dispatcher.Dispatch(ctx, req.TargetAgentID, targetSession, workDir, req.Task, nil); err != nil {
		// The room row itself exists (queryable/closeable) even though its
		// first turn failed to schedule - same as handleRoomCreate's comment.
		return taskrunner.RoomSnapshot{}, &taskrunner.RoomOpError{Status: http.StatusInternalServerError, Message: "room created but its first turn could not be scheduled: " + err.Error()}
	}
	snap, err := c.snapshot(ctx, req.RoomID)
	if err != nil {
		return taskrunner.RoomSnapshot{}, err
	}
	// room.Store has no concept of "start commit" - it's carried on this
	// return value only, for the caller (taskrunner.dispatchLoopTask) to
	// persist onto its OWN task row, not the room row.
	snap.StartCommitSHA = startCommitSHA
	return snap, nil
}

func (c *taskRunnerRoomClient) Status(ctx context.Context, roomID string) (taskrunner.RoomSnapshot, error) {
	if !c.rooms.ready() {
		return taskrunner.RoomSnapshot{}, c.notReady()
	}
	return c.snapshot(ctx, roomID)
}

func (c *taskRunnerRoomClient) Close(ctx context.Context, roomID string) error {
	if !c.rooms.ready() {
		return c.notReady()
	}
	// The run is over whatever becomes of the room.
	c.harness.unlinkTaskRoom(roomID, nil)
	if err := c.rooms.Store.CloseRoom(ctx, roomID, room.CallerUser, ""); err != nil {
		if errIsRoomNotFound(err) {
			return &taskrunner.RoomOpError{Status: http.StatusNotFound, Message: err.Error()}
		}
		return &taskrunner.RoomOpError{Status: http.StatusInternalServerError, Message: err.Error()}
	}
	if c.harness != nil {
		return c.harness.interruptTaskRoomTurns(ctx, c.rooms.Store, roomID)
	}
	return nil
}

func (c *taskRunnerRoomClient) snapshot(ctx context.Context, roomID string) (taskrunner.RoomSnapshot, error) {
	rm, err := c.rooms.Store.Get(ctx, roomID)
	if err != nil {
		if errIsRoomNotFound(err) {
			return taskrunner.RoomSnapshot{}, &taskrunner.RoomOpError{Status: http.StatusNotFound, Message: err.Error()}
		}
		return taskrunner.RoomSnapshot{}, &taskrunner.RoomOpError{Status: http.StatusInternalServerError, Message: err.Error()}
	}
	lastMsg, found, err := c.rooms.Store.LastMessage(ctx, roomID)
	if err != nil {
		return taskrunner.RoomSnapshot{}, &taskrunner.RoomOpError{Status: http.StatusInternalServerError, Message: err.Error()}
	}
	snap := taskrunner.RoomSnapshot{
		ID: rm.ID, Status: rm.Status, WorkDir: rm.WorkDir,
		TotalTurns: rm.TotalTurns, TotalCostUSD: rm.TotalCostUSD,
	}
	if found {
		snap.LastMessage = lastMsg.Content
	}
	return snap, nil
}

func errIsRoomNotFound(err error) bool {
	return errors.Is(err, room.ErrRoomNotFound)
}
