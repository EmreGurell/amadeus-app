package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
)

// StopSession is the gateway side of InterruptAgent and CloseAgent
// (tools.AgentControl). It does what the interrupt endpoint does for one
// session instead of one turn: drops every turn queued for it, stops the one
// that runs (also one parked on a permission card), waits for the session to
// end it, and closes the result it still owed as interrupted. The result is
// closed here too, not only by the turn's own unwinding, because a turn that
// never started or that waited on a card unwinds nowhere. It reports whether
// anything was running or queued; nothing to stop is not an error.
func (d *HarnessDeps) StopSession(ctx context.Context, sessionID string) (bool, error) {
	return d.StopSessionBecause(ctx, sessionID, "")
}

// StopSessionBecause is StopSession with the stopper's own reason in the log of
// the turn it stops (tools.SessionStopReasoner): "" says the person stopped it.
func (d *HarnessDeps) StopSessionBecause(ctx context.Context, sessionID, reason string) (bool, error) {
	if d == nil || d.Events == nil {
		return false, errors.New("harness is not configured")
	}
	// The stop is for the work that runs now: tasks handed out after this moment
	// are not its to give back (H6.2c).
	asked := time.Now()
	cancelled, err := retryInboxBusy(func() ([]sessionlog.Command, error) {
		return d.Events.CancelQueuedTurns(ctx, sessionID)
	})
	if err != nil {
		return false, err
	}
	for _, queued := range cancelled {
		d.clearFinishedTurnInterrupt(queued)
	}
	interrupted, err := d.stopSessionRunningBecause(ctx, sessionID, reason)
	if err != nil {
		return len(cancelled) > 0 || interrupted, err
	}
	stopped := len(cancelled) > 0 || interrupted
	if !stopped {
		return false, nil
	}
	idle := d.waitSessionsIdle(ctx, []string{sessionID}, roomDeleteWait)
	d.closeOwedResultAt(ctx, sessionID, "", room.ResultInterrupted, nil, asked)
	// With the worker stopped (with or without a result_schema) what it wrote is
	// recorded on its branch; a worker that did not stop is left alone.
	if idle {
		d.finalizeWorkerSession(sessionID)
	}
	return true, nil
}

// SessionIdle reads the live state of a session: false while a turn runs under
// it. StopSession's own wait can run out with the turn still running and still
// answer (true, nil); this is what confirms the stop (tools.SessionIdleChecker).
func (d *HarnessDeps) SessionIdle(ctx context.Context, sessionID string) bool {
	if d == nil {
		return false
	}
	d.runningMu.Lock()
	defer d.runningMu.Unlock()
	_, running := d.running[sessionID]
	return !running
}

// closeResultOfCancelledQueue closes the result of a session whose queued turns
// were just cancelled, unless a turn still runs there: that one closes it when
// it ends. Without this a turn cancelled while it waited in the queue never
// wrote "interrupted" (it never ran, so nothing unwound).
func (d *HarnessDeps) closeResultOfCancelledQueue(ctx context.Context, sessionID string) {
	if d == nil || sessionID == "" {
		return
	}
	asked := time.Now()
	if busy, err := d.sessionHasTurn(ctx, sessionID, ""); err != nil || busy {
		return
	}
	d.closeOwedResultAt(ctx, sessionID, "", room.ResultInterrupted, nil, asked)
}

// handleAgentInterrupt serves POST /v1/rooms/{room_id}/agents/{agent_id}/interrupt:
// the phone's way to stop one sub-agent. It is deliberately narrower than the
// turn interrupt route: the room must be a sub-agent room and the agent one of
// its invited sub-agent sessions, anything else is a 404 so nothing about other
// rooms or turns leaks. It does what InterruptAgent does (StopSession).
func handleAgentInterrupt(w http.ResponseWriter, req *http.Request, rooms *RoomsDeps, harness *HarnessDeps) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	if !rooms.ready() || harness == nil {
		writeError(w, http.StatusServiceUnavailable, "odalar yapılandırılmamış (harness devre dışı)")
		return
	}
	ctx := req.Context()
	roomID, agentID := req.PathValue("room_id"), req.PathValue("agent_id")
	notFound := func() { writeError(w, http.StatusNotFound, "no such sub-agent: "+agentID) }
	rm, err := rooms.Store.Get(ctx, roomID)
	// Only a chat's own sub-agent rooms: a room a task or another session opened
	// (the task runner's loop rooms) is not the phone's to stop.
	if errors.Is(err, room.ErrRoomNotFound) || (err == nil && (rm.Kind != room.KindSubagent || rm.Origin == room.OriginSession)) {
		notFound()
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	participants, err := rooms.Store.Participants(ctx, roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	var target *room.Participant
	for i, p := range participants {
		if p.AgentID == agentID && p.SessionID == room.SessionIDFor(roomID, agentID) {
			target = &participants[i]
			break
		}
	}
	if target == nil {
		notFound()
		return
	}
	unlock := tools.LockAgentLifecycle()
	stopped, err := harness.StopSession(ctx, target.SessionID)
	unlock()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not stop the agent: "+err.Error())
		return
	}
	status, err := tools.AgentStatus(ctx, rooms.Store, harness.Events, rm, agentID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"interrupted": stopped, "status": status})
}
