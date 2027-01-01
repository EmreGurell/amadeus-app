package room

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// What wakes a main chat for its sub-agents' results (H6.1d). The truth is the
// room_results table: a result that is ok or failed, not collected, in a
// sub-agent room the main chat opened (Origin chat), still open. The gateway
// (httpapi/chat_subagent_wake.go) scans for them, so nothing here needs a
// timer or a file of its own, and a restart finds the same rows.

// WakeCandidate is one uncollected terminal result and the main chat that owns
// its room.
type WakeCandidate struct {
	ChatID string
	Result Result
	// Tries is how often the wake failed to hand this result over.
	Tries int
	// Workflow marks a background Workflow run (workflow_run.go): Result then
	// carries only its id (AgentID), status and times. Title is the run's.
	Workflow bool
	Title    string
}

var wakeColumns = `r.room_id, r.agent_id, r.schema, r.task_hash, r.status, r.result, r.error, r.partial,
	r.invalid_count, r.reminders, r.invite_ref, r.attempt, r.created_at, r.updated_at, r.collected, r.wake_tries`

// UncollectedResults lists, oldest first, every result that may wake its chat.
// Task, loop and group rooms never appear: only Origin chat sub-agent rooms,
// and only while open.
func (s *Store) UncollectedResults(ctx context.Context) ([]WakeCandidate, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	rows, err := s.db.QueryContext(ctx, `SELECT o.session_id, `+wakeColumns+`
		FROM room_results r
		JOIN rooms m ON m.id = r.room_id AND m.kind = ? AND m.origin = ? AND m.status = ?
		JOIN room_participants o ON o.room_id = m.id AND o.agent_id = m.created_by_agent_id
		WHERE r.collected = 0 AND r.status IN (?, ?)
		ORDER BY r.updated_at, r.room_id, r.agent_id`,
		KindSubagent, OriginChat, StatusOpen, ResultOK, ResultFailed)
	if err != nil {
		return nil, fmt.Errorf("room: uncollected results: %w", err)
	}
	defer rows.Close()
	var out []WakeCandidate
	for rows.Next() {
		var chatID string
		var r Result
		var value, createdAt, updatedAt string
		var collected, tries int
		if err := rows.Scan(&chatID, &r.RoomID, &r.AgentID, &r.Schema, &r.TaskHash, &r.Status, &value, &r.Error, &r.Partial,
			&r.Invalid, &r.Reminders, &r.InviteRef, &r.Attempt, &createdAt, &updatedAt, &collected, &tries); err != nil {
			return nil, fmt.Errorf("room: uncollected results: %w", err)
		}
		if value != "" {
			r.Value = json.RawMessage(value)
		}
		r.Collected, r.Released = collected == 1, collected == 2
		r.CreatedAt, _ = time.Parse(timeFormat, createdAt)
		r.UpdatedAt, _ = time.Parse(timeFormat, updatedAt)
		if s.AgentHidden(r.AgentID) {
			continue
		}
		out = append(out, WakeCandidate{ChatID: chatID, Result: r, Tries: tries})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close() // the store has one connection
	runs, err := s.uncollectedRuns(ctx)
	if err != nil || len(runs) == 0 {
		return out, err
	}
	out = append(out, runs...)
	slices.SortStableFunc(out, func(a, b WakeCandidate) int { return a.Result.UpdatedAt.Compare(b.Result.UpdatedAt) })
	return out, nil
}

// MarkCollected marks the given results collected and says how many changed.
// A key must match its row's invite and attempt and the row must be ok or
// failed: a result of a newer invite, a pending one or one already collected
// is left as it is.
func (s *Store) MarkCollected(ctx context.Context, keys []ResultKey) (int, error) {
	if s.db == nil {
		return 0, ErrClosed
	}
	if len(keys) == 0 {
		return 0, nil
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return 0, fmt.Errorf("room: mark collected: %w", err)
	}
	defer tx.Rollback()
	total := 0
	for _, k := range keys {
		if k.RoomID == workflowRunRoom {
			n, err := s.markWorkflowRun(ctx, tx, k.AgentID, 1)
			if err != nil {
				return 0, err
			}
			total += n
			continue
		}
		res, err := tx.ExecContext(ctx, `UPDATE room_results SET collected = 1
			WHERE room_id = ? AND agent_id = ? AND invite_ref = ? AND attempt = ? AND status IN (?, ?) AND collected = 0`,
			k.RoomID, k.AgentID, k.InviteRef, k.Attempt, ResultOK, ResultFailed)
		if err != nil {
			return 0, fmt.Errorf("room: mark collected: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("room: mark collected: %w", err)
		}
		total += int(n)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("room: mark collected: %w", err)
	}
	return total, nil
}

// ReleaseResults gives the wake's hold on the results up (collected = 2): each
// is left to the client's delivery of pending room messages, which a copy of
// its message (with a new seq, so a delivered seq that moved on cannot hide it)
// now carries. A key must match its row's invite and attempt and the row must
// be an uncollected ok or failed one. It says how many changed.
func (s *Store) ReleaseResults(ctx context.Context, keys []ResultKey) (int, error) {
	if s.db == nil {
		return 0, ErrClosed
	}
	if len(keys) == 0 {
		return 0, nil
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return 0, fmt.Errorf("room: release results: %w", err)
	}
	defer tx.Rollback()
	total := 0
	for _, k := range keys {
		if k.RoomID == workflowRunRoom { // no room, no message: Monitor still has it
			n, err := s.markWorkflowRun(ctx, tx, k.AgentID, 2)
			if err != nil {
				return 0, err
			}
			total += n
			continue
		}
		row, err := scanResult(tx.QueryRowContext(ctx, `SELECT `+resultColumns+` FROM room_results
			WHERE room_id = ? AND agent_id = ? AND invite_ref = ? AND attempt = ? AND status IN (?, ?) AND collected = 0`,
			k.RoomID, k.AgentID, k.InviteRef, k.Attempt, ResultOK, ResultFailed))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("room: release results: %w", err)
		}
		content := "Sonuç alınamadı: " + firstLine(row.Error)
		if row.Status == ResultOK {
			content = "Sonuç verildi\n" + string(row.Value)
		}
		if _, err := postResultMessage(ctx, tx, row.RoomID, row.AgentID, content); err != nil {
			return 0, fmt.Errorf("room: release results: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE room_results SET collected = 2 WHERE room_id = ? AND agent_id = ? AND collected = 0`, row.RoomID, row.AgentID); err != nil {
			return 0, fmt.Errorf("room: release results: %w", err)
		}
		total++
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("room: release results: %w", err)
	}
	return total, nil
}

// NoteWakeFailure counts one failed hand-over for each given uncollected result.
func (s *Store) NoteWakeFailure(ctx context.Context, keys []ResultKey) error {
	if s.db == nil {
		return ErrClosed
	}
	if len(keys) == 0 {
		return nil
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return fmt.Errorf("room: note wake failure: %w", err)
	}
	defer tx.Rollback()
	for _, k := range keys {
		if k.RoomID == workflowRunRoom {
			if _, err := tx.ExecContext(ctx, `UPDATE workflow_runs SET wake_tries = wake_tries + 1 WHERE run_id = ? AND collected = 0`, k.AgentID); err != nil {
				return fmt.Errorf("room: note wake failure: %w", err)
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE room_results SET wake_tries = wake_tries + 1
			WHERE room_id = ? AND agent_id = ? AND invite_ref = ? AND attempt = ? AND status IN (?, ?) AND collected = 0`,
			k.RoomID, k.AgentID, k.InviteRef, k.Attempt, ResultOK, ResultFailed); err != nil {
			return fmt.Errorf("room: note wake failure: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("room: note wake failure: %w", err)
	}
	return nil
}

// MarkChatCollected writes off every uncollected terminal result of the chat's
// sub-agent rooms (the person cancelled the wake, or the chat is gone) and says
// how many there were.
func (s *Store) MarkChatCollected(ctx context.Context, chatID string) (int, error) {
	if s.db == nil {
		return 0, ErrClosed
	}
	res, err := s.db.ExecContext(ctx, `UPDATE room_results SET collected = 1
		WHERE collected = 0 AND status IN (?, ?) AND room_id IN (
			SELECT m.id FROM rooms m
			JOIN room_participants o ON o.room_id = m.id AND o.agent_id = m.created_by_agent_id
			WHERE o.session_id = ? AND m.kind = ? AND m.origin = ?)`,
		ResultOK, ResultFailed, chatID, KindSubagent, OriginChat)
	if err != nil {
		return 0, fmt.Errorf("room: mark chat collected: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	res, err = s.db.ExecContext(ctx, `UPDATE workflow_runs SET collected = 1 WHERE collected = 0 AND status IN (?, ?) AND chat_id = ?`, ResultOK, ResultFailed, chatID)
	if err != nil {
		return int(n), fmt.Errorf("room: mark chat collected: %w", err)
	}
	runs, err := res.RowsAffected()
	return int(n + runs), err
}

// WakeState is what is kept per main chat for the result wake.
type WakeState struct {
	// Recipe is the chat's last turn as chat_resume's recipe: how to start a
	// turn in it. Empty until a turn of the chat has ended with a room.
	Recipe json.RawMessage
	// Chain counts the result wakes since the person last wrote in the chat.
	Chain int
}

// WakeState returns the chat's state; found is false for a chat with none.
func (s *Store) WakeState(ctx context.Context, chatID string) (WakeState, bool, error) {
	if s.db == nil {
		return WakeState{}, false, ErrClosed
	}
	var recipe string
	var st WakeState
	err := s.db.QueryRowContext(ctx, `SELECT recipe, chain FROM chat_subagent_wake WHERE chat_id = ?`, chatID).Scan(&recipe, &st.Chain)
	if errors.Is(err, sql.ErrNoRows) {
		return WakeState{}, false, nil
	}
	if err != nil {
		return WakeState{}, false, fmt.Errorf("room: wake state of %s: %w", chatID, err)
	}
	if recipe != "" {
		st.Recipe = json.RawMessage(recipe)
	}
	return st, true, nil
}

// SaveWakeRecipe keeps recipe as the chat's, replacing an older one and
// leaving the chain as it is.
func (s *Store) SaveWakeRecipe(ctx context.Context, chatID string, recipe json.RawMessage) error {
	if s.db == nil {
		return ErrClosed
	}
	if chatID == "" {
		return errors.New("room: a wake recipe needs a chat id")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO chat_subagent_wake (chat_id, recipe, chain, updated_at) VALUES (?, ?, 0, ?)
		ON CONFLICT(chat_id) DO UPDATE SET recipe = excluded.recipe, updated_at = excluded.updated_at`,
		chatID, string(recipe), time.Now().Format(timeFormat))
	if err != nil {
		return fmt.Errorf("room: save wake recipe of %s: %w", chatID, err)
	}
	return nil
}

// BumpWakeChain counts one more result wake of the chat and returns the count.
func (s *Store) BumpWakeChain(ctx context.Context, chatID string) (int, error) {
	if s.db == nil {
		return 0, ErrClosed
	}
	if chatID == "" {
		return 0, errors.New("room: a wake chain needs a chat id")
	}
	var n int
	err := s.db.QueryRowContext(ctx, `INSERT INTO chat_subagent_wake (chat_id, recipe, chain, updated_at) VALUES (?, '', 1, ?)
		ON CONFLICT(chat_id) DO UPDATE SET chain = chain + 1, updated_at = excluded.updated_at RETURNING chain`,
		chatID, time.Now().Format(timeFormat)).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("room: bump wake chain of %s: %w", chatID, err)
	}
	return n, nil
}

// ResetWakeChain counts the chat's result wakes from none again: the person
// wrote. A chat with no state is left without one.
func (s *Store) ResetWakeChain(ctx context.Context, chatID string) error {
	if s.db == nil {
		return ErrClosed
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE chat_subagent_wake SET chain = 0, updated_at = ? WHERE chat_id = ? AND chain <> 0`,
		time.Now().Format(timeFormat), chatID); err != nil {
		return fmt.Errorf("room: reset wake chain of %s: %w", chatID, err)
	}
	return nil
}

// ClaimWakeChain counts one more automatic turn of the chat (a result wake or
// a ScheduleWakeup one: they share the count) unless max are already counted.
// It returns the new count, or ok false (and 0) when the bound is reached.
func (s *Store) ClaimWakeChain(ctx context.Context, chatID string, max int) (int, bool, error) {
	if s.db == nil {
		return 0, false, ErrClosed
	}
	if chatID == "" || max < 1 {
		return 0, false, errors.New("room: a wake claim needs a chat id and a bound")
	}
	var n int
	err := s.db.QueryRowContext(ctx, `INSERT INTO chat_subagent_wake (chat_id, recipe, chain, updated_at) VALUES (?, '', 1, ?)
		ON CONFLICT(chat_id) DO UPDATE SET chain = chain + 1, updated_at = excluded.updated_at WHERE chain < ? RETURNING chain`,
		chatID, time.Now().Format(timeFormat), max).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("room: claim wake chain of %s: %w", chatID, err)
	}
	return n, true, nil
}

// ReleaseWakeChain gives one claim back: the turn it was for did not start.
func (s *Store) ReleaseWakeChain(ctx context.Context, chatID string) error {
	if s.db == nil {
		return ErrClosed
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE chat_subagent_wake SET chain = chain - 1, updated_at = ? WHERE chat_id = ? AND chain > 0`,
		time.Now().Format(timeFormat), chatID); err != nil {
		return fmt.Errorf("room: release wake chain of %s: %w", chatID, err)
	}
	return nil
}
