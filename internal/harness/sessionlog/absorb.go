package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// StatusAbsorbed is the inbox status of a turn.steer command whose message
// was taken into a turn that was already running (H2.8a) instead of running
// as a turn of its own. It is terminal: no worker claims it (ClaimNext only
// takes queued or expired running commands), no queue listing shows it
// (QueuedTurnCommands, RunningTurnCommands, SessionForTurn, ActiveCommand all
// filter on queued/running), and the cancel paths leave it alone (they only
// update queued rows). The command's own turn never starts: there is no
// turn.started or turn.interrupted for its turn id. Its message lives on as a
// user.message event under the turn that took it.
const StatusAbsorbed = "absorbed"

// AbsorbRequest asks AbsorbQueuedSteers to move queued steer messages into a
// running turn.
type AbsorbRequest struct {
	SessionID string
	// TurnID is the running turn; the user.message events are recorded under
	// it.
	TurnID string
	// Anchor is the claim (ClaimNext) under which the caller is executing
	// TurnID. When set, nothing is absorbed unless that very claim still
	// holds: the command is running, owned by the claim's owner at the
	// claim's generation, and its lease has not run out. A turn that has
	// finished takes nothing, and neither does an attempt that lost its lease
	// - the attempt that took over read AbsorbedSteers when it started, so a
	// message absorbed behind its back would be recorded but never reach the
	// model. Nil for a turn that runs outside the inbox (a directly streamed
	// one).
	Anchor *Claim
	// Accept decides whether a queued turn.steer may join the running turn
	// and, when it may, returns the payload of the user.message event that
	// records it. The store knows nothing about payload schemas or engines;
	// the caller does. Called inside the transaction: it must not touch the
	// store.
	Accept func(Command) (json.RawMessage, bool)
}

// AbsorbedCommand is one steer command a turn took, with the user.message
// event that records it.
type AbsorbedCommand struct {
	Item  InboxItem
	Event Event
}

// AbsorbQueuedSteers takes, in queue order, the queued turn.steer commands of
// a session that Accept allows, marks them absorbed and records one
// user.message event per command under the running turn - all in one
// transaction, so a command is either absorbed (and recorded) or still
// queued, never both, and never also claimed: ClaimNext and this both change
// a row only while it is queued, inside a transaction, on the same database.
//
// Order is preserved: it stops at the first command it cannot take - one
// already claimed, a turn.start, a room delivery, a steer Accept refuses -
// so no message ever overtakes one that was queued before it.
//
// The event's CommandID is the steer command's id; its actor and origin are
// the command's. Nothing is written for the command's own turn id.
func (s *Store) AbsorbQueuedSteers(ctx context.Context, req AbsorbRequest) ([]AbsorbedCommand, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("sessionlog: store is closed")
	}
	if strings.TrimSpace(req.SessionID) == "" || strings.TrimSpace(req.TurnID) == "" {
		return nil, errors.New("sessionlog: session_id and turn_id are required")
	}
	if req.Accept == nil {
		return nil, errors.New("sessionlog: absorb needs an accept function")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("sessionlog: begin absorb: %w", err)
	}
	defer tx.Rollback()

	now := time.Now().UTC()
	anchorID := ""
	if req.Anchor != nil {
		anchorID = req.Anchor.Item.Command.ID
		var holds int
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM command_inbox
			WHERE command_id = ? AND session_id = ? AND status = 'running'
			AND owner_id = ? AND lease_generation = ? AND lease_until_ns > ?`,
			anchorID, req.SessionID, req.Anchor.OwnerID, req.Anchor.Generation, now.UnixNano()).Scan(&holds)
		if err != nil {
			return nil, fmt.Errorf("sessionlog: read absorb anchor: %w", err)
		}
		if anchorID == "" || holds != 1 {
			// Not the running claim any more: nothing to absorb into.
			return nil, nil
		}
	}

	rows, err := tx.QueryContext(ctx, `SELECT inbox_seq, command_id, session_id,
		command_type, actor_kind, actor_id, origin, payload, status, attempts,
		available_at_ns, last_error, created_at, updated_at
		FROM command_inbox WHERE session_id = ? AND status IN ('queued', 'running')
		ORDER BY inbox_seq`, req.SessionID)
	if err != nil {
		return nil, fmt.Errorf("sessionlog: list absorb candidates: %w", err)
	}
	var candidates []InboxItem
	for rows.Next() {
		item, scanErr := scanInboxItem(rows)
		if scanErr != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("sessionlog: scan absorb candidate: %w", scanErr)
		}
		candidates = append(candidates, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("sessionlog: read absorb candidates: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("sessionlog: read absorb candidates: %w", err)
	}

	var absorbed []AbsorbedCommand
	for _, item := range candidates {
		if anchorID != "" && item.Command.ID == anchorID {
			continue
		}
		if item.Status != "queued" || item.Command.Type != "turn.steer" {
			break
		}
		payload, ok := req.Accept(item.Command)
		if !ok {
			break
		}
		result, err := tx.ExecContext(ctx, `UPDATE command_inbox SET status = ?,
			last_error = '', updated_at = ? WHERE inbox_seq = ? AND status = 'queued'`,
			StatusAbsorbed, now.Format(time.RFC3339Nano), item.Seq)
		if err != nil {
			return nil, fmt.Errorf("sessionlog: absorb command: %w", err)
		}
		if changed, _ := result.RowsAffected(); changed != 1 {
			break
		}
		event := normalizeEvent(Event{
			SessionID: req.SessionID, TurnID: req.TurnID, Type: UserMessage,
			CommandID: item.Command.ID, ActorKind: item.Command.ActorKind,
			ActorID: item.Command.ActorID, Origin: item.Command.Origin, Payload: payload,
		})
		if err := validateEvent(event); err != nil {
			return nil, err
		}
		if err := appendEvent(ctx, tx, &event); err != nil {
			return nil, err
		}
		if err := applyProjection(ctx, tx, event); err != nil {
			return nil, err
		}
		item.Status, item.LastError, item.UpdatedAt = StatusAbsorbed, "", now
		absorbed = append(absorbed, AbsorbedCommand{Item: item, Event: event})
	}
	if len(absorbed) == 0 {
		return nil, nil
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("sessionlog: commit absorb: %w", err)
	}
	return absorbed, nil
}

// AbsorbedSteers lists, in queue order, the steer commands a turn has already
// absorbed, with the user.message event recorded for each. A retried attempt
// of the same turn uses it to hand those messages to the model again without
// recording them a second time.
func (s *Store) AbsorbedSteers(ctx context.Context, sessionID, turnID string) ([]AbsorbedCommand, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("sessionlog: store is closed")
	}
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(turnID) == "" {
		return nil, errors.New("sessionlog: session_id and turn_id are required")
	}
	events, err := s.read(ctx, `WHERE session_id = ? AND turn_id = ? AND type = ?
		AND command_id IN (SELECT command_id FROM command_inbox
			WHERE session_id = ? AND status = ? AND command_type = 'turn.steer')
		ORDER BY seq`, sessionID, turnID, UserMessage, sessionID, StatusAbsorbed)
	if err != nil {
		return nil, err
	}
	out := make([]AbsorbedCommand, 0, len(events))
	for _, e := range events {
		item, err := s.readInboxByCommand(ctx, e.CommandID)
		if err != nil {
			return nil, err
		}
		out = append(out, AbsorbedCommand{Item: item, Event: e})
	}
	return out, nil
}

// RequeueRequest asks RequeueAbsorbedSteers to give steer messages a turn took
// back to the queue.
type RequeueRequest struct {
	SessionID string
	// TurnID is the turn that absorbed them; only commands whose
	// user.message event is recorded under it are touched.
	TurnID string
	// Anchor has AbsorbRequest.Anchor's meaning: nothing changes unless the
	// claim under which TurnID runs still holds.
	Anchor     *Claim
	CommandIDs []string
}

// RequeueAbsorbedSteers turns absorbed steer commands back into queued ones
// (H2.8b): a CLI turn took their messages but finished without the CLI ever
// acting on them, so they must still run - as the next turn, like a steer
// nobody absorbed. The row keeps its inbox_seq, so it is back in its original
// place, ahead of anything queued after it; attempts stay as they were (none:
// an absorbed command was never claimed). The user.message event recorded
// when it was absorbed stays in the log under TurnID - the log is append-only
// and the message did reach that turn's input; when the command runs, its own
// turn records its user.message again.
//
// Returns the ids it requeued, in the order given. One transaction: all of
// them or none.
func (s *Store) RequeueAbsorbedSteers(ctx context.Context, req RequeueRequest) ([]string, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("sessionlog: store is closed")
	}
	if strings.TrimSpace(req.SessionID) == "" || strings.TrimSpace(req.TurnID) == "" {
		return nil, errors.New("sessionlog: session_id and turn_id are required")
	}
	if len(req.CommandIDs) == 0 {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("sessionlog: begin requeue: %w", err)
	}
	defer tx.Rollback()

	now := time.Now().UTC()
	if req.Anchor != nil {
		var holds int
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM command_inbox
			WHERE command_id = ? AND session_id = ? AND status = 'running'
			AND owner_id = ? AND lease_generation = ? AND lease_until_ns > ?`,
			req.Anchor.Item.Command.ID, req.SessionID, req.Anchor.OwnerID, req.Anchor.Generation, now.UnixNano()).Scan(&holds)
		if err != nil {
			return nil, fmt.Errorf("sessionlog: read requeue anchor: %w", err)
		}
		if holds != 1 {
			return nil, nil
		}
	}
	var requeued []string
	for _, id := range req.CommandIDs {
		result, err := tx.ExecContext(ctx, `UPDATE command_inbox SET status = 'queued',
			last_error = '', updated_at = ?
			WHERE command_id = ? AND session_id = ? AND status = ? AND command_type = 'turn.steer'
			AND EXISTS (SELECT 1 FROM session_events WHERE session_id = ? AND turn_id = ?
				AND type = ? AND command_id = ?)`,
			now.Format(time.RFC3339Nano), id, req.SessionID, StatusAbsorbed,
			req.SessionID, req.TurnID, UserMessage, id)
		if err != nil {
			return nil, fmt.Errorf("sessionlog: requeue command: %w", err)
		}
		if changed, _ := result.RowsAffected(); changed == 1 {
			requeued = append(requeued, id)
		}
	}
	if len(requeued) == 0 {
		return nil, nil
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("sessionlog: commit requeue: %w", err)
	}
	return requeued, nil
}
