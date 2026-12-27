package sessionlog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrCommandConflict = errors.New("sessionlog: command id conflict")

// ErrTurnConflict rejects a turn command whose turn id another command of the
// same session already holds. The log, the checkpoint directory and the
// conversation's turn marks all read a turn id as one turn; a second command
// under it would make another command's events, end and saved output look
// like its own.
var ErrTurnConflict = errors.New("sessionlog: turn id belongs to another command in this session")

// commandTurnID is the turn a turn.start or turn.steer command runs as, read
// from its payload (the same field CancelQueuedTurn matches); empty for any
// other command.
func commandTurnID(cmd Command) string {
	if cmd.Type != "turn.start" && cmd.Type != "turn.steer" {
		return ""
	}
	var payload struct {
		TurnID string `json:"turn_id"`
	}
	if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
		return ""
	}
	return payload.TurnID
}

// rowQuerier is what the turn-owner checks read through: a transaction
// inside Dispatch and Enqueue, the store's own handle in CheckTurnOwner.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// checkTurnStarter is the one rule for who owns a turn id: the command whose
// turn.started is the first of that turn in the session. A turn never
// started belongs to no command yet, and cmd may claim it. ErrTurnConflict
// when the first start is another command's.
//
// Only turn.started counts: an absorbed steer's user.message is recorded
// under the turn that took it, with the steer's command id, and does not make
// the steer that turn's owner. Before turn ids were held per command, two
// commands could each commit a receipt and a turn.started under one id; the
// first start decides, so the other cannot read that turn's events or end as
// its own.
func checkTurnStarter(ctx context.Context, q rowQuerier, cmd Command) error {
	turnID := commandTurnID(cmd)
	if turnID == "" {
		return nil
	}
	var owner string
	err := q.QueryRowContext(ctx, `SELECT command_id FROM session_events
		WHERE session_id = ? AND turn_id = ? AND type = ?
		ORDER BY global_seq LIMIT 1`, cmd.SessionID, turnID, TurnStarted).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("sessionlog: check turn owner: %w", err)
	}
	if owner != cmd.ID {
		return ErrTurnConflict
	}
	return nil
}

// checkTurnOwner returns ErrTurnConflict when another command of cmd's
// session already holds cmd's turn id: it started that turn first
// (checkTurnStarter), or it sits in the inbox (in any status) carrying it.
// Dispatch and Enqueue run it inside the transaction that accepts cmd, so two
// commands cannot both take one id.
//
// A command already in the inbox (the worker dispatching it) was checked
// against the inbox when it was enqueued, so there only the log is consulted.
func checkTurnOwner(ctx context.Context, q rowQuerier, cmd Command) error {
	turnID := commandTurnID(cmd)
	if turnID == "" {
		return nil
	}
	if err := checkTurnStarter(ctx, q, cmd); err != nil {
		return err
	}
	var taken int
	err := q.QueryRowContext(ctx, `SELECT NOT EXISTS (
		SELECT 1 FROM command_inbox WHERE command_id = ?
	) AND EXISTS (
		SELECT 1 FROM command_inbox WHERE session_id = ? AND command_id != ?
		AND command_type IN ('turn.start', 'turn.steer')
		AND json_extract(CAST(payload AS TEXT), '$.turn_id') = ?
	)`, cmd.ID, cmd.SessionID, cmd.ID, turnID).Scan(&taken)
	if err != nil {
		return fmt.Errorf("sessionlog: check turn owner: %w", err)
	}
	if taken != 0 {
		return ErrTurnConflict
	}
	return nil
}

// CheckTurnOwner tells a caller, before it writes anything under cmd's turn
// id or decides from that turn's state, whether cmd may run as that turn. It
// applies the rule Dispatch applies (checkTurnOwner; for a command with a
// receipt Dispatch's replay check is checkTurnStarter, which this includes):
// the command that started the turn first owns it, and a turn never started
// may be claimed. ErrTurnConflict when cmd is not the owner. It only reads;
// Dispatch repeats the check in its own transaction.
func (s *Store) CheckTurnOwner(ctx context.Context, cmd Command) error {
	if s == nil || s.db == nil {
		return errors.New("sessionlog: store is closed")
	}
	return checkTurnOwner(ctx, s.db, normalizeCommand(cmd))
}

// takeWriteLock makes a transaction's first statement a write, so SQLite
// grants the write lock before the transaction reads anything. A read first
// would upgrade later: under a second connection to the same file that
// upgrade fails with SQLITE_BUSY (busy_timeout does not wait for a stale
// read snapshot), and two transactions could both decide a turn id is free.
// The update matches at most the session's head row and changes nothing.
// EnqueueRoomDispatch takes the lock the same way.
func takeWriteLock(ctx context.Context, tx *sql.Tx, sessionID string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE session_heads SET last_seq = last_seq
		WHERE session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("sessionlog: take write lock: %w", err)
	}
	return nil
}

// Command is durable client or server intent. Payload is fingerprinted so a
// reused id cannot acknowledge a different operation by accident.
type Command struct {
	ID        string          `json:"id"`
	SessionID string          `json:"session_id"`
	Type      string          `json:"type"`
	ActorKind ActorKind       `json:"actor_kind"`
	ActorID   string          `json:"actor_id,omitempty"`
	Origin    json.RawMessage `json:"origin"`
	Payload   json.RawMessage `json:"payload"`
}

type DispatchResult struct {
	Events   []Event `json:"events"`
	Replayed bool    `json:"replayed"`
}

// Dispatch commits a receipt, its events and projections atomically. External
// I/O happens only after this returns and reports its result as a later event.
func (s *Store) Dispatch(ctx context.Context, cmd Command, planned []Event) (DispatchResult, error) {
	if s == nil || s.db == nil {
		return DispatchResult{}, errors.New("sessionlog: store is closed")
	}
	cmd = normalizeCommand(cmd)
	if err := validateCommand(cmd); err != nil {
		return DispatchResult{}, err
	}
	if len(planned) == 0 {
		return DispatchResult{}, errors.New("sessionlog: command must produce at least one event")
	}
	for i := range planned {
		if planned[i].SessionID == "" {
			planned[i].SessionID = cmd.SessionID
		}
		if planned[i].SessionID != cmd.SessionID {
			return DispatchResult{}, errors.New("sessionlog: command events must belong to its session")
		}
		planned[i].CommandID = cmd.ID
		if planned[i].ActorKind == "" {
			planned[i].ActorKind = cmd.ActorKind
		}
		if planned[i].ActorID == "" {
			planned[i].ActorID = cmd.ActorID
		}
		if len(planned[i].Origin) == 0 {
			planned[i].Origin = append(json.RawMessage(nil), cmd.Origin...)
		}
		planned[i] = normalizeEvent(planned[i])
		if err := validateEvent(planned[i]); err != nil {
			return DispatchResult{}, err
		}
	}

	fingerprint := commandFingerprint(cmd)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DispatchResult{}, fmt.Errorf("sessionlog: begin dispatch: %w", err)
	}
	defer tx.Rollback()
	if err := takeWriteLock(ctx, tx, cmd.SessionID); err != nil {
		return DispatchResult{}, err
	}

	var existingFingerprint string
	err = tx.QueryRowContext(ctx, `SELECT fingerprint FROM command_receipts
		WHERE command_id = ?`, cmd.ID).Scan(&existingFingerprint)
	if err == nil {
		if existingFingerprint != fingerprint {
			return DispatchResult{}, ErrCommandConflict
		}
		if err := checkTurnStarter(ctx, tx, cmd); err != nil {
			return DispatchResult{}, err
		}
		events, err := readCommandEvents(ctx, tx, cmd.ID)
		if err != nil {
			return DispatchResult{}, err
		}
		return DispatchResult{Events: events, Replayed: true}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return DispatchResult{}, fmt.Errorf("sessionlog: read command receipt: %w", err)
	}
	if err := checkTurnOwner(ctx, tx, cmd); err != nil {
		return DispatchResult{}, err
	}

	for i := range planned {
		if err := appendEvent(ctx, tx, &planned[i]); err != nil {
			return DispatchResult{}, err
		}
		if err := applyProjection(ctx, tx, planned[i]); err != nil {
			return DispatchResult{}, err
		}
	}
	first, last := planned[0].GlobalSeq, planned[len(planned)-1].GlobalSeq
	if _, err := tx.ExecContext(ctx, `INSERT INTO command_receipts(
		command_id, session_id, command_type, fingerprint, first_global_seq,
		last_global_seq, event_count, created_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, cmd.ID, cmd.SessionID, cmd.Type,
		fingerprint, first, last, len(planned), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return DispatchResult{}, fmt.Errorf("sessionlog: write command receipt: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return DispatchResult{}, fmt.Errorf("sessionlog: commit dispatch: %w", err)
	}
	return DispatchResult{Events: planned}, nil
}

func readCommandEvents(ctx context.Context, tx *sql.Tx, commandID string) ([]Event, error) {
	rows, err := tx.QueryContext(ctx, `SELECT global_seq, event_id, session_id,
		seq, type, turn_id, item_id, command_id, causation_event_id,
		correlation_id, actor_kind, actor_id, origin, payload, created_at
		FROM session_events WHERE command_id = ? ORDER BY global_seq`, commandID)
	if err != nil {
		return nil, fmt.Errorf("sessionlog: replay command: %w", err)
	}
	defer rows.Close()
	return scanEvents(rows)
}

func normalizeCommand(cmd Command) Command {
	if cmd.ActorKind == "" {
		cmd.ActorKind = ActorClient
	}
	if len(cmd.Origin) == 0 {
		cmd.Origin = json.RawMessage(`{}`)
	}
	if len(cmd.Payload) == 0 {
		cmd.Payload = json.RawMessage(`{}`)
	}
	return cmd
}

func validateCommand(cmd Command) error {
	if strings.TrimSpace(cmd.ID) == "" {
		return errors.New("sessionlog: command id is required")
	}
	if strings.TrimSpace(cmd.SessionID) == "" {
		return errors.New("sessionlog: command session_id is required")
	}
	if strings.TrimSpace(cmd.Type) == "" {
		return errors.New("sessionlog: command type is required")
	}
	if _, ok := actorKinds[cmd.ActorKind]; !ok {
		return fmt.Errorf("sessionlog: unknown command actor kind %q", cmd.ActorKind)
	}
	if !json.Valid(cmd.Payload) || !json.Valid(cmd.Origin) {
		return errors.New("sessionlog: command payload and origin must be valid JSON")
	}
	return nil
}

func commandFingerprint(cmd Command) string {
	b := new(bytes.Buffer)
	if err := json.Compact(b, cmd.Payload); err != nil {
		b.Write(cmd.Payload)
	}
	h := sha256.New()
	h.Write([]byte(cmd.SessionID))
	h.Write([]byte{0})
	h.Write([]byte(cmd.Type))
	h.Write([]byte{0})
	h.Write([]byte(b.String()))
	return hex.EncodeToString(h.Sum(nil))
}
