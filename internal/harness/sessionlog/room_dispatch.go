package sessionlog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// EnqueueRoomDispatch commits enqueue and the durable call binding together.
// An existing call always resolves to its original command, regardless of status.
// Only a new call may reuse an active task or enqueue after a terminal task.
// messageRecorded is the room-store acknowledgement; a false value tells the
// caller to repair that command's message, never enqueue a successor for it.
func (s *Store) EnqueueRoomDispatch(ctx context.Context, taskKey, callKey string, cmd Command) (EnqueueResult, bool, error) {
	if s == nil || s.db == nil {
		return EnqueueResult{}, false, errors.New("sessionlog: store is closed")
	}
	if taskKey == "" || callKey == "" {
		return EnqueueResult{}, false, errors.New("sessionlog: room dispatch keys are required")
	}
	cmd = normalizeCommand(cmd)
	if err := validateCommand(cmd); err != nil {
		return EnqueueResult{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return EnqueueResult{}, false, err
	}
	defer tx.Rollback()
	// Acquire the SQLite write lock before resolving either key. Independent
	// connections must not both decide that an active task is missing.
	if _, err := tx.ExecContext(ctx, `UPDATE room_dispatch_calls SET message_recorded = message_recorded WHERE task_key = ? AND call_key = ?`, taskKey, callKey); err != nil {
		return EnqueueResult{}, false, err
	}
	var commandID string
	var recorded bool
	err = tx.QueryRowContext(ctx, `SELECT command_id, message_recorded FROM room_dispatch_calls WHERE task_key = ? AND call_key = ?`, taskKey, callKey).Scan(&commandID, &recorded)
	replayed := true
	if errors.Is(err, sql.ErrNoRows) {
		// A distinct provider call with the same task is deduped only while
		// the earlier command is queued/running. Bind this duplicate too, so
		// its own later retry cannot create a new command after completion.
		err = tx.QueryRowContext(ctx, `SELECT d.command_id, d.message_recorded
			FROM room_dispatch_calls d JOIN command_inbox i ON i.command_id = d.command_id
			WHERE d.task_key = ? AND i.status IN ('queued', 'running')
			ORDER BY i.inbox_seq DESC LIMIT 1`, taskKey).Scan(&commandID, &recorded)
		if errors.Is(err, sql.ErrNoRows) {
			if err := checkTurnOwner(ctx, tx, cmd); err != nil {
				return EnqueueResult{}, false, err
			}
			commandID = cmd.ID
			now := time.Now().UTC()
			_, err = tx.ExecContext(ctx, `INSERT INTO command_inbox (
				command_id, session_id, command_type, fingerprint, actor_kind, actor_id,
				origin, payload, available_at_ns, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, cmd.ID, cmd.SessionID, cmd.Type,
				commandFingerprint(cmd), cmd.ActorKind, cmd.ActorID, []byte(cmd.Origin), []byte(cmd.Payload),
				now.UnixNano(), now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
			replayed = false
		}
		if err == nil {
			_, err = tx.ExecContext(ctx, `INSERT INTO room_dispatch_calls(task_key, call_key, command_id, message_recorded) VALUES (?, ?, ?, ?)`, taskKey, callKey, commandID, recorded)
		}
	}
	if err != nil {
		return EnqueueResult{}, false, fmt.Errorf("sessionlog: room dispatch: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return EnqueueResult{}, false, err
	}
	item, err := s.readInboxByCommand(ctx, commandID)
	return EnqueueResult{Item: item, Replayed: replayed}, recorded, err
}

// RecordRoomDispatchMessage acknowledges the idempotent room-store write. If
// acknowledgement is interrupted, retries repeat that write with the same turn
// key; the room store then finds the existing message instead of appending it.
func (s *Store) RecordRoomDispatchMessage(ctx context.Context, commandID string) error {
	if s == nil || s.db == nil {
		return errors.New("sessionlog: store is closed")
	}
	_, err := s.db.ExecContext(ctx, `UPDATE room_dispatch_calls SET message_recorded = 1 WHERE command_id = ?`, commandID)
	return err
}

func (s *Store) RoomDispatchStatus(ctx context.Context, taskKey, callKey string) (string, error) {
	if s == nil || s.db == nil {
		return "", errors.New("sessionlog: store is closed")
	}
	var status string
	err := s.db.QueryRowContext(ctx, `SELECT i.status FROM room_dispatch_calls d
		JOIN command_inbox i ON i.command_id = d.command_id
		WHERE d.task_key = ? AND d.call_key = ?`, taskKey, callKey).Scan(&status)
	return status, err
}
