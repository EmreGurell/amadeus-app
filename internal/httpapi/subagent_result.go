package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/redact"
)

// lastTextWindow is how many of a session's newest events are searched for the
// turn's last plain text.
const lastTextWindow = 200

// noResultReturned is what a result fails with when the agent never called
// ReturnResult, even after the one reminder (H6.1a).
const noResultReturned = "no result returned"

// settleOwedResult makes sure a sub-agent that owes a structured result either
// gets it asked for once or has it closed as failed. It runs after a room turn
// completed normally, on a replay of such a turn, after a restart and when a
// WaitAgent finds nothing running for a pending result; so it is safe to call
// any number of times, in any order: what it does follows the row's reminder
// state and what the session's queue holds, nothing else.
//
//	none     -> claim, queue the reminder (a fixed key, so it can be queued once)
//	claimed  -> the process may have died before or after the queue write: the
//	            key says which; queue it, or find it already queued / ended
//	sent     -> the reminder turn has ended too: close the result as failed
//
// While any turn of the session is queued or running (the finishing turn
// itself excepted) nothing is done; that turn ends in this function again. An
// interrupted or failed turn never gets here from a turn end: those say
// something else happened, and WaitAgent reports them as they are.
func (d *HarnessDeps) settleOwedResult(ctx context.Context, sessionID, turnID string) {
	if d == nil || d.Engine == nil || d.Engine.Room == nil {
		return
	}
	// What a failure below gives back belongs to the work that ended now.
	endedAt := time.Now()
	d.resultSettleMu.Lock()
	defer d.resultSettleMu.Unlock()
	store := d.Engine.Room
	row, found, err := store.ResultForSession(ctx, sessionID)
	if err != nil {
		log.Printf("httpapi: %s sonuç durumu okunamadı: %v", turnID, err)
		return
	}
	if !found || row.Status != room.ResultPending {
		return
	}
	rm, err := store.Get(ctx, row.RoomID)
	if err != nil || rm.Status != room.StatusOpen {
		return
	}
	if busy, err := d.sessionHasTurn(ctx, sessionID, turnID); err != nil {
		log.Printf("httpapi: %s kuyruk okunamadı: %v", turnID, err)
		return
	} else if busy {
		return
	}
	// A search worker that ended without a result gets no reminder turn
	// (H6.3a): the Explore call reads the failure and decides.
	if tools.IsExploreWorker(d.Engine.Agents, row.AgentID) {
		d.failOwedResult(ctx, row, sessionID, turnID, endedAt)
		return
	}
	if row.Reminders == room.ReminderNone {
		claimed, err := store.ClaimReminder(ctx, row.RoomID, row.AgentID)
		if err != nil {
			log.Printf("httpapi: %s hatırlatma alınamadı: %v", turnID, err)
			return
		}
		if !claimed {
			return
		}
		row.Reminders = room.ReminderClaimed
	}
	if row.Reminders == room.ReminderClaimed {
		d.sendResultReminder(ctx, row, rm, sessionID, turnID, endedAt)
		return
	}
	d.failOwedResult(ctx, row, sessionID, turnID, endedAt)
}

// closeOwedResult closes the result a session still owes when its turn ended
// without one for a reason that will not change: failed (the turn failed for
// good, cause says how) or interrupted (the person or the inviting agent
// stopped it). A pending row would turn the next invite away with "call
// WaitAgent first" although nothing is running for it. Both are final for the
// invite; a new invite opens the agent again. Safe to call for any session and
// any number of times: only a pending row changes.
func (d *HarnessDeps) closeOwedResult(ctx context.Context, sessionID, turnID, status string, cause error) {
	d.closeOwedResultAt(ctx, sessionID, turnID, status, cause, time.Now())
}

// closeOwedResultAt is closeOwedResult for a turn that ended at endedAt, taken
// by the caller where the turn ended (or, for a stop, where it was asked). The
// tasks the worker gives back are only the ones written before that moment: a
// path that runs late must not take what a later InviteAgent or ResumeAgent
// handed the same agent (H6.2c).
func (d *HarnessDeps) closeOwedResultAt(ctx context.Context, sessionID, turnID, status string, cause error, endedAt time.Time) {
	if d == nil || d.Engine == nil || d.Engine.Room == nil {
		return
	}
	if errors.Is(cause, room.ErrRoomClosed) {
		// The room is gone: WaitAgent reports "closed" for it.
		return
	}
	// A worker that will not finish gives its board tasks back, with or
	// without a result owed (H6.2c).
	d.releaseSessionTasks(ctx, sessionID, endedAt)
	d.resultSettleMu.Lock()
	defer d.resultSettleMu.Unlock()
	store := d.Engine.Room
	row, found, err := store.ResultForSession(ctx, sessionID)
	if err != nil || !found || row.Status != room.ResultPending {
		return
	}
	reason := "the agent's turn was stopped"
	if status == room.ResultFailed {
		reason = "the agent's turn failed"
		if cause != nil {
			if line := firstErrorLine(cause); line != "" {
				reason += ": " + line
			}
		}
	}
	if _, err := store.CloseResultAt(ctx, row.RoomID, row.AgentID, status, reason, d.lastAssistantText(ctx, sessionID, turnID), endedAt); err != nil && !errors.Is(err, room.ErrRoomClosed) {
		log.Printf("httpapi: %s sonuç %s olarak kapatılamadı: %v", turnID, status, err)
	}
}

// firstErrorLine is the first line of err, free of image data and cut short.
func firstErrorLine(err error) string {
	line, _, _ := strings.Cut(redact.ErrorText(err.Error()), "\n")
	if runes := []rune(strings.TrimSpace(line)); len(runes) > 200 {
		return string(runes[:199]) + "…"
	} else {
		return string(runes)
	}
}

// SettleOwedResult is settleOwedResult for a caller that is not a turn end
// (WaitAgent's safety net).
func (d *HarnessDeps) SettleOwedResult(ctx context.Context, sessionID string) {
	d.settleOwedResult(ctx, sessionID, "")
}

// settleCompletedReplay is settleOwedResult for a command that ran again after
// its turn was already over: only a turn that completed normally owes the
// settling.
func (d *HarnessDeps) settleCompletedReplay(ctx context.Context, sessionID, turnID string) {
	if d == nil || d.Events == nil {
		return
	}
	if done, err := d.Events.HasCompletedTurnEvent(ctx, sessionID, turnID); err != nil || !done {
		return
	}
	d.settleOwedResult(ctx, sessionID, turnID)
}

// ReconcileOwedResults settles every result still pending: what a restart does
// for the turns that ended (or died) while the gateway was down.
func (d *HarnessDeps) ReconcileOwedResults(ctx context.Context) {
	if d == nil || d.Engine == nil || d.Engine.Room == nil {
		return
	}
	pending, err := d.Engine.Room.PendingResults(ctx)
	if err != nil {
		log.Printf("httpapi: bekleyen sonuçlar okunamadı: %v", err)
		return
	}
	for _, row := range pending {
		d.settleOwedResult(ctx, room.SessionIDFor(row.RoomID, row.AgentID), "")
	}
	d.releaseStrandedTasks(ctx)
}

// sessionHasTurn says whether the session has a turn queued or running other than
// exceptTurnID (the one that is just finishing). A turn waiting on an approval
// card is running as far as the queue is concerned.
func (d *HarnessDeps) sessionHasTurn(ctx context.Context, sessionID, exceptTurnID string) (bool, error) {
	if d.Events == nil {
		return false, nil
	}
	queued, err := d.Events.QueuedTurnCommands(ctx, sessionID)
	if err != nil || len(queued) > 0 {
		return len(queued) > 0, err
	}
	running, err := d.Events.RunningTurnCommands(ctx, sessionID)
	if err != nil {
		return false, err
	}
	for _, item := range running {
		var body struct {
			TurnID string `json:"turn_id"`
		}
		if json.Unmarshal(item.Command.Payload, &body) != nil || exceptTurnID == "" || body.TurnID != exceptTurnID {
			return true, nil
		}
	}
	return false, nil
}

// sendResultReminder queues the one reminder turn under a key that belongs to
// this result alone, so a second attempt (a restart between the queue write and
// the counter) finds the first instead of adding another.
func (d *HarnessDeps) sendResultReminder(ctx context.Context, row room.Result, rm room.Room, sessionID, turnID string, endedAt time.Time) {
	store := d.Engine.Room
	_, keyedTurnID := roomKeyIDs(resultReminderKey(row))
	if _, queuedBefore, err := d.Events.TurnCommand(ctx, sessionID, keyedTurnID); err != nil {
		log.Printf("httpapi: %s hatırlatma durumu okunamadı: %v", turnID, err)
		return
	} else if queuedBefore {
		// It was queued and, with the session idle, has ended without a result.
		if _, err := store.MarkReminderSent(ctx, row.RoomID, row.AgentID); err != nil {
			log.Printf("httpapi: %s hatırlatma kaydedilemedi: %v", turnID, err)
			return
		}
		d.failOwedResult(ctx, row, sessionID, turnID, endedAt)
		return
	}
	once, ok := d.Engine.RoomDispatcher.(interface {
		DispatchOnce(context.Context, string, string, string, string, string, []string) (bool, error)
	})
	if !ok {
		d.failOwedResult(ctx, row, sessionID, turnID, endedAt)
		return
	}
	// The reminder turn runs where the worker works: its worktree if it has one.
	workDir, err := tools.WorkDirForSession(ctx, store, sessionID, rm.WorkDir)
	if err != nil {
		log.Printf("httpapi: %s sonuç hatırlatması için çalışma dizini çözülemedi: %v", turnID, err)
		d.failOwedResult(ctx, row, sessionID, turnID, endedAt)
		return
	}
	if _, err := once.DispatchOnce(ctx, resultReminderKey(row), row.AgentID, sessionID, workDir, tools.ReturnResultReminder, nil); err != nil {
		log.Printf("httpapi: %s sonuç hatırlatması sıraya alınamadı: %v", turnID, err)
		d.failOwedResult(ctx, row, sessionID, turnID, endedAt)
		return
	}
	if d.afterReminderQueued != nil && d.afterReminderQueued() != nil {
		return
	}
	if _, err := store.MarkReminderSent(ctx, row.RoomID, row.AgentID); err != nil {
		log.Printf("httpapi: %s hatırlatma kaydedilemedi: %v", turnID, err)
	}
}

// resultReminderKey is the stable key of a result's reminder: one per invite
// (the row's creation time changes with every new invite) and, for a resumed
// invite (ResumeAgent), one per attempt: the first attempt's reminder having
// run must not make the second attempt's look queued already.
func resultReminderKey(row room.Result) string {
	key := fmt.Sprintf("result-reminder:%s:%s:%d", row.RoomID, row.AgentID, row.CreatedAt.UnixNano())
	if row.Attempt > 0 {
		key += fmt.Sprintf(":a%d", row.Attempt)
	}
	return key
}

func (d *HarnessDeps) failOwedResult(ctx context.Context, row room.Result, sessionID, turnID string, endedAt time.Time) {
	partial := d.lastAssistantText(ctx, sessionID, turnID)
	if _, err := d.Engine.Room.CloseResultAt(ctx, row.RoomID, row.AgentID, room.ResultFailed, noResultReturned, partial, endedAt); err != nil && !errors.Is(err, room.ErrRoomClosed) {
		log.Printf("httpapi: %s sonuç başarısız olarak kapatılamadı: %v", turnID, err)
	}
}

// lastAssistantText is the last plain-text message the turn produced, whichever
// engine ran it: both record it in the session log.
func (d *HarnessDeps) lastAssistantText(ctx context.Context, sessionID, turnID string) string {
	if d.Events == nil {
		return ""
	}
	// The turn just ended, so its text is among the session's latest events.
	projection, err := d.Events.ReadProjection(ctx, sessionID)
	if err != nil {
		return ""
	}
	events, err := d.Events.After(ctx, sessionID, max(0, projection.LastSeq-lastTextWindow), lastTextWindow+16)
	if err != nil {
		return ""
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type != sessionlog.AssistantMessage || events[i].TurnID != turnID {
			continue
		}
		var payload struct {
			Content string `json:"content"`
		}
		if json.Unmarshal(events[i].Payload, &payload) == nil && payload.Content != "" {
			return payload.Content
		}
	}
	return ""
}
