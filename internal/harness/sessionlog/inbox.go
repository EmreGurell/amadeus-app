package sessionlog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	sqlitedriver "modernc.org/sqlite"
)

var (
	ErrInboxEmpty = errors.New("sessionlog: inbox is empty")
	ErrLeaseLost  = errors.New("sessionlog: session lease lost")
	ErrInboxBusy  = errors.New("sessionlog: inbox is busy")
)

const (
	sqlitePrimaryResultMask = 0xff
	sqliteBusyResultCode    = 5
)

type InboxItem struct {
	Seq         int64     `json:"seq"`
	Command     Command   `json:"command"`
	Status      string    `json:"status"`
	Attempts    int       `json:"attempts"`
	AvailableAt time.Time `json:"available_at"`
	LastError   string    `json:"last_error,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type EnqueueResult struct {
	Item     InboxItem `json:"item"`
	Replayed bool      `json:"replayed"`
}

type Claim struct {
	Item       InboxItem `json:"item"`
	OwnerID    string    `json:"owner_id"`
	Generation int64     `json:"generation"`
	LeaseUntil time.Time `json:"lease_until"`
	// PreviousOwner is the owner the command was already running under when
	// it was claimed again after its lease ran out; "" for a queued command.
	PreviousOwner string `json:"previous_owner,omitempty"`
}

// Enqueue preserves the existing durable item in the result even on
// ErrCommandConflict, so keyed callers can inspect its lifecycle without
// replacing the original payload or receipt.
func (s *Store) Enqueue(ctx context.Context, cmd Command, availableAt time.Time) (EnqueueResult, error) {
	if s == nil || s.db == nil {
		return EnqueueResult{}, errors.New("sessionlog: store is closed")
	}
	cmd = normalizeCommand(cmd)
	if err := validateCommand(cmd); err != nil {
		return EnqueueResult{}, err
	}
	if availableAt.IsZero() {
		availableAt = time.Now().UTC()
	} else {
		availableAt = availableAt.UTC()
	}
	now := time.Now().UTC()
	// One transaction for the replay check, the turn-owner check and the
	// insert: two commands carrying the same turn id must not both pass.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return EnqueueResult{}, fmt.Errorf("sessionlog: begin enqueue: %w", err)
	}
	defer tx.Rollback()
	if err := takeWriteLock(ctx, tx, cmd.SessionID); err != nil {
		return EnqueueResult{}, err
	}
	existing, err := readInboxItem(ctx, tx, cmd.ID)
	if err == nil {
		if commandFingerprint(existing.Command) != commandFingerprint(cmd) {
			return EnqueueResult{Item: existing, Replayed: true}, ErrCommandConflict
		}
		return EnqueueResult{Item: existing, Replayed: true}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return EnqueueResult{}, err
	}
	if err := checkTurnOwner(ctx, tx, cmd); err != nil {
		return EnqueueResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO command_inbox(
		command_id, session_id, command_type, fingerprint, actor_kind, actor_id,
		origin, payload, available_at_ns, created_at, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, cmd.ID, cmd.SessionID, cmd.Type,
		commandFingerprint(cmd), cmd.ActorKind, cmd.ActorID, []byte(cmd.Origin),
		[]byte(cmd.Payload), availableAt.UnixNano(), now.Format(time.RFC3339Nano),
		now.Format(time.RFC3339Nano)); err != nil {
		return EnqueueResult{}, fmt.Errorf("sessionlog: enqueue: %w", err)
	}
	item, err := readInboxItem(ctx, tx, cmd.ID)
	if err != nil {
		return EnqueueResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return EnqueueResult{}, fmt.Errorf("sessionlog: commit enqueue: %w", err)
	}
	return EnqueueResult{Item: item}, nil
}

// CancelQueuedTurn retires a turn command that has not yet been claimed by a
// worker. A claimed command is left alone so its registered cancellation
// context remains the only way to stop work already in progress.
func (s *Store) CancelQueuedTurn(ctx context.Context, turnID string) (Command, bool, error) {
	if s == nil || s.db == nil {
		return Command{}, false, errors.New("sessionlog: store is closed")
	}
	if strings.TrimSpace(turnID) == "" {
		return Command{}, false, errors.New("sessionlog: turn_id is required")
	}
	commands, err := s.cancelQueuedCommands(ctx, `inbox_seq = (
		SELECT inbox_seq FROM command_inbox
		WHERE status = 'queued' AND command_type IN ('turn.start', 'turn.steer')
		AND json_extract(CAST(payload AS TEXT), '$.turn_id') = ?
		ORDER BY inbox_seq LIMIT 1
	)`, turnID)
	if err != nil {
		return Command{}, false, err
	}
	if len(commands) == 0 {
		return Command{}, false, nil
	}
	if len(commands) != 1 {
		return Command{}, false, fmt.Errorf("sessionlog: cancelled %d queued turn commands, want one", len(commands))
	}
	return commands[0], true, nil
}

// CancelQueuedTurns atomically retires every turn command still queued for a
// session and records one projection-safe interruption event per command.
func (s *Store) CancelQueuedTurns(ctx context.Context, sessionID string) ([]Command, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, errors.New("sessionlog: session_id is required")
	}
	return s.cancelQueuedCommands(ctx, "session_id = ?", sessionID)
}

// CancelQueuedCommand retires one command only while it is still queued.
func (s *Store) CancelQueuedCommand(ctx context.Context, sessionID, commandID string) (Command, bool, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(commandID) == "" {
		return Command{}, false, errors.New("sessionlog: session_id and command_id are required")
	}
	commands, err := s.cancelQueuedCommands(ctx, "session_id = ? AND command_id = ?", sessionID, commandID)
	if err != nil {
		return Command{}, false, err
	}
	if len(commands) == 0 {
		return Command{}, false, nil
	}
	if len(commands) != 1 {
		return Command{}, false, fmt.Errorf("sessionlog: cancelled %d queued commands, want one", len(commands))
	}
	return commands[0], true, nil
}

func (s *Store) cancelQueuedCommands(ctx context.Context, filter string, args ...any) ([]Command, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("sessionlog: store is closed")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, wrapCancelQueuedTurnError(err)
	}
	defer tx.Rollback()

	items, err := updateQueuedCommands(ctx, tx, filter, args...)
	if err != nil {
		return nil, err
	}
	commands := make([]Command, 0, len(items))
	for _, item := range items {
		if err := appendQueuedInterruption(ctx, tx, item); err != nil {
			return nil, err
		}
		commands = append(commands, item.Command)
	}
	if err := tx.Commit(); err != nil {
		return nil, wrapCancelQueuedTurnError(err)
	}
	return commands, nil
}

func updateQueuedCommands(ctx context.Context, tx *sql.Tx, filter string, args ...any) ([]InboxItem, error) {
	queryArgs := append([]any{time.Now().UTC().Format(time.RFC3339Nano)}, args...)
	rows, err := tx.QueryContext(ctx, `UPDATE command_inbox SET status = 'cancelled',
		last_error = 'interrupted before execution', updated_at = ?
		WHERE inbox_seq IN (
			SELECT inbox_seq FROM command_inbox
			WHERE status = 'queued' AND command_type IN ('turn.start', 'turn.steer') AND `+filter+`
		) AND status = 'queued'
		RETURNING inbox_seq, command_id, session_id, command_type, actor_kind, actor_id,
		origin, payload, status, attempts, available_at_ns, last_error, created_at, updated_at`, queryArgs...)
	if err != nil {
		return nil, wrapCancelQueuedTurnError(err)
	}
	items := make([]InboxItem, 0)
	for rows.Next() {
		item, scanErr := scanInboxItem(rows)
		if scanErr != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("sessionlog: scan cancelled queued turn: %w", scanErr)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, wrapCancelQueuedTurnError(err)
	}
	if err := rows.Close(); err != nil {
		return nil, wrapCancelQueuedTurnError(err)
	}
	return items, nil
}

func appendQueuedInterruption(ctx context.Context, tx *sql.Tx, item InboxItem) error {
	var payload struct {
		TurnID string `json:"turn_id"`
	}
	if err := json.Unmarshal(item.Command.Payload, &payload); err != nil {
		return fmt.Errorf("sessionlog: cancelled turn payload: %w", err)
	}
	if strings.TrimSpace(payload.TurnID) == "" {
		return errors.New("sessionlog: cancelled turn payload has no turn_id")
	}
	event := normalizeEvent(Event{
		SessionID: item.Command.SessionID, TurnID: payload.TurnID,
		Type: TurnInterrupted, CommandID: item.Command.ID,
		ActorKind: item.Command.ActorKind, ActorID: item.Command.ActorID,
		Origin:  item.Command.Origin,
		Payload: json.RawMessage(`{"message":"queued turn cancelled before execution"}`),
	})
	if err := validateEvent(event); err != nil {
		return err
	}
	if err := appendEvent(ctx, tx, &event); err != nil {
		return err
	}
	return applyProjection(ctx, tx, event)
}

// QueuedTurnCommands lists turn commands in display order without changing
// their status or lease.
func (s *Store) QueuedTurnCommands(ctx context.Context, sessionID string) ([]InboxItem, error) {
	return s.listTurnCommands(ctx, sessionID, "queued")
}

// RunningTurnCommands lists claimed turn commands for a single session.
func (s *Store) RunningTurnCommands(ctx context.Context, sessionID string) ([]InboxItem, error) {
	return s.listTurnCommands(ctx, sessionID, "running")
}

func (s *Store) listTurnCommands(ctx context.Context, sessionID, status string) ([]InboxItem, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("sessionlog: store is closed")
	}
	if strings.TrimSpace(sessionID) == "" {
		return nil, errors.New("sessionlog: session_id is required")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT inbox_seq, command_id, session_id,
		command_type, actor_kind, actor_id, origin, payload, status, attempts,
		available_at_ns, last_error, created_at, updated_at
		FROM command_inbox WHERE session_id = ? AND status = ?
		AND command_type IN ('turn.start', 'turn.steer') ORDER BY inbox_seq`, sessionID, status)
	if err != nil {
		return nil, fmt.Errorf("sessionlog: list queued turns: %w", err)
	}
	defer rows.Close()
	items := make([]InboxItem, 0)
	for rows.Next() {
		item, scanErr := scanInboxItem(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("sessionlog: scan queued turn: %w", scanErr)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sessionlog: read queued turns: %w", err)
	}
	return items, nil
}

// TurnCommand finds a turn's original command even after it left the running inbox.
func (s *Store) TurnCommand(ctx context.Context, sessionID, turnID string) (InboxItem, bool, error) {
	if s == nil || s.db == nil {
		return InboxItem{}, false, errors.New("sessionlog: store is closed")
	}
	row := s.db.QueryRowContext(ctx, `SELECT inbox_seq, command_id, session_id,
		command_type, actor_kind, actor_id, origin, payload, status, attempts,
		available_at_ns, last_error, created_at, updated_at FROM command_inbox
		WHERE session_id = ? AND command_type IN ('turn.start', 'turn.steer')
		AND json_extract(CAST(payload AS TEXT), '$.turn_id') = ? ORDER BY inbox_seq LIMIT 1`, sessionID, turnID)
	item, err := scanInboxItem(row)
	if errors.Is(err, sql.ErrNoRows) {
		return InboxItem{}, false, nil
	}
	if err != nil {
		return InboxItem{}, false, fmt.Errorf("sessionlog: find turn command: %w", err)
	}
	return item, true, nil
}

// SessionForTurn resolves a turn from the inbox first, then its durable event
// history. The latter also covers directly streamed and resumed turns.
func (s *Store) SessionForTurn(ctx context.Context, turnID string) (string, bool, error) {
	if s == nil || s.db == nil {
		return "", false, errors.New("sessionlog: store is closed")
	}
	if strings.TrimSpace(turnID) == "" {
		return "", false, errors.New("sessionlog: turn_id is required")
	}
	var sessionID string
	err := s.db.QueryRowContext(ctx, `SELECT session_id FROM command_inbox
		WHERE status IN ('queued', 'running') AND command_type IN ('turn.start', 'turn.steer')
		AND json_extract(CAST(payload AS TEXT), '$.turn_id') = ? ORDER BY inbox_seq DESC LIMIT 1`, turnID).Scan(&sessionID)
	if err == nil {
		return sessionID, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, fmt.Errorf("sessionlog: find turn session: %w", err)
	}
	err = s.db.QueryRowContext(ctx, `SELECT session_id FROM session_events
		WHERE turn_id = ? ORDER BY global_seq DESC LIMIT 1`, turnID).Scan(&sessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("sessionlog: find turn event session: %w", err)
	}
	return sessionID, true, nil
}

func wrapCancelQueuedTurnError(err error) error {
	var sqliteErr *sqlitedriver.Error
	if errors.As(err, &sqliteErr) && sqliteErr.Code()&sqlitePrimaryResultMask == sqliteBusyResultCode {
		return fmt.Errorf("sessionlog: cancel queued turn: %w", ErrInboxBusy)
	}
	return fmt.Errorf("sessionlog: cancel queued turn: %w", err)
}

// RunningTurnCommand returns a claimed turn command without changing its lease
// or status. Interrupt handling uses it to distinguish claimed work from an
// unknown turn while the executor is still preparing its cancellation context.
func (s *Store) RunningTurnCommand(ctx context.Context, turnID string) (Command, bool, error) {
	if s == nil || s.db == nil {
		return Command{}, false, errors.New("sessionlog: store is closed")
	}
	if strings.TrimSpace(turnID) == "" {
		return Command{}, false, errors.New("sessionlog: turn_id is required")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT inbox_seq, command_id, session_id,
		command_type, actor_kind, actor_id, origin, payload, status, attempts,
		available_at_ns, last_error, created_at, updated_at
		FROM command_inbox WHERE status = 'running'
		AND command_type IN ('turn.start', 'turn.steer') ORDER BY inbox_seq`)
	if err != nil {
		return Command{}, false, fmt.Errorf("sessionlog: find running turn: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		item, scanErr := scanInboxItem(rows)
		if scanErr != nil {
			return Command{}, false, fmt.Errorf("sessionlog: scan running turn: %w", scanErr)
		}
		var payload struct {
			TurnID string `json:"turn_id"`
		}
		if err := json.Unmarshal(item.Command.Payload, &payload); err != nil {
			return Command{}, false, fmt.Errorf("sessionlog: decode running turn: %w", err)
		}
		if payload.TurnID == turnID {
			return item.Command, true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return Command{}, false, fmt.Errorf("sessionlog: read running turns: %w", err)
	}
	return Command{}, false, nil
}

func (s *Store) ClaimNext(ctx context.Context, ownerID string, now time.Time, ttl time.Duration) (Claim, error) {
	if s == nil || s.db == nil {
		return Claim{}, errors.New("sessionlog: store is closed")
	}
	if strings.TrimSpace(ownerID) == "" || ttl <= 0 {
		return Claim{}, errors.New("sessionlog: owner_id and positive lease ttl are required")
	}
	now = now.UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Claim{}, fmt.Errorf("sessionlog: begin claim: %w", err)
	}
	defer tx.Rollback()
	row := tx.QueryRowContext(ctx, `SELECT i.inbox_seq, i.command_id, i.session_id,
		i.command_type, i.actor_kind, i.actor_id, i.origin, i.payload, i.status,
		i.attempts, i.available_at_ns, i.last_error, i.created_at, i.updated_at
		FROM command_inbox i
		WHERE i.available_at_ns <= ?
		AND (i.status = 'queued' OR (i.status = 'running' AND i.lease_until_ns <= ?))
		AND NOT EXISTS (
			SELECT 1 FROM command_inbox earlier
			WHERE earlier.session_id = i.session_id AND earlier.inbox_seq < i.inbox_seq
			AND earlier.status IN ('queued', 'running')
		)
		AND NOT EXISTS (
			SELECT 1 FROM session_leases l WHERE l.session_id = i.session_id
			AND l.owner_id <> ? AND l.lease_until_ns > ?
		)
		ORDER BY i.inbox_seq LIMIT 1`, now.UnixNano(), now.UnixNano(), ownerID, now.UnixNano())
	item, err := scanInboxItem(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Claim{}, ErrInboxEmpty
	}
	if err != nil {
		return Claim{}, fmt.Errorf("sessionlog: select inbox: %w", err)
	}
	var previous string
	if item.Status == "running" {
		if err := tx.QueryRowContext(ctx, `SELECT owner_id FROM command_inbox WHERE inbox_seq = ?`, item.Seq).Scan(&previous); err != nil {
			return Claim{}, fmt.Errorf("sessionlog: read previous owner: %w", err)
		}
	}
	leaseUntil := now.Add(ttl)
	var generation int64
	err = tx.QueryRowContext(ctx, `INSERT INTO session_leases(
		session_id, owner_id, generation, lease_until_ns, updated_at
	) VALUES (?, ?, 1, ?, ?)
	ON CONFLICT(session_id) DO UPDATE SET
		owner_id = excluded.owner_id,
		generation = session_leases.generation + 1,
		lease_until_ns = excluded.lease_until_ns,
		updated_at = excluded.updated_at
	WHERE session_leases.owner_id = excluded.owner_id OR session_leases.lease_until_ns <= ?
	RETURNING generation`, item.Command.SessionID, ownerID, leaseUntil.UnixNano(),
		now.Format(time.RFC3339Nano), now.UnixNano()).Scan(&generation)
	if errors.Is(err, sql.ErrNoRows) {
		return Claim{}, ErrInboxEmpty
	}
	if err != nil {
		return Claim{}, fmt.Errorf("sessionlog: acquire lease: %w", err)
	}
	result, err := tx.ExecContext(ctx, `UPDATE command_inbox SET status = 'running',
		owner_id = ?, lease_generation = ?, lease_until_ns = ?, attempts = attempts + 1,
		updated_at = ? WHERE inbox_seq = ?`, ownerID, generation, leaseUntil.UnixNano(),
		now.Format(time.RFC3339Nano), item.Seq)
	if err != nil {
		return Claim{}, fmt.Errorf("sessionlog: claim inbox: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return Claim{}, ErrLeaseLost
	}
	if err := tx.Commit(); err != nil {
		return Claim{}, fmt.Errorf("sessionlog: commit claim: %w", err)
	}
	item.Status, item.Attempts, item.UpdatedAt = "running", item.Attempts+1, now
	return Claim{Item: item, OwnerID: ownerID, Generation: generation, LeaseUntil: leaseUntil, PreviousOwner: previous}, nil
}

func (s *Store) Renew(ctx context.Context, claim Claim, now time.Time, ttl time.Duration) (Claim, error) {
	if s == nil || s.db == nil {
		return Claim{}, errors.New("sessionlog: store is closed")
	}
	if ttl <= 0 {
		return Claim{}, errors.New("sessionlog: positive lease ttl is required")
	}
	now, claim.LeaseUntil = now.UTC(), now.UTC().Add(ttl)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Claim{}, fmt.Errorf("sessionlog: begin renew: %w", err)
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE session_leases SET lease_until_ns = ?, updated_at = ?
		WHERE session_id = ? AND owner_id = ? AND generation = ? AND lease_until_ns > ?`,
		claim.LeaseUntil.UnixNano(), now.Format(time.RFC3339Nano), claim.Item.Command.SessionID,
		claim.OwnerID, claim.Generation, now.UnixNano())
	if err != nil {
		return Claim{}, fmt.Errorf("sessionlog: renew lease: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return Claim{}, ErrLeaseLost
	}
	result, err = tx.ExecContext(ctx, `UPDATE command_inbox SET lease_until_ns = ?, updated_at = ?
		WHERE inbox_seq = ? AND owner_id = ? AND lease_generation = ? AND status = 'running'`,
		claim.LeaseUntil.UnixNano(), now.Format(time.RFC3339Nano), claim.Item.Seq,
		claim.OwnerID, claim.Generation)
	if err != nil {
		return Claim{}, fmt.Errorf("sessionlog: renew inbox: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return Claim{}, ErrLeaseLost
	}
	if err := tx.Commit(); err != nil {
		return Claim{}, fmt.Errorf("sessionlog: commit renew: %w", err)
	}
	claim.Item.UpdatedAt = now
	return claim, nil
}

func (s *Store) Finish(ctx context.Context, claim Claim, runErr error) error {
	status, message := "completed", ""
	if runErr != nil {
		status, message = "failed", runErr.Error()
	}
	return s.finish(ctx, claim, status, message, time.Time{})
}

func (s *Store) Retry(ctx context.Context, claim Claim, availableAt time.Time, cause error) error {
	message := ""
	if cause != nil {
		message = cause.Error()
	}
	if availableAt.IsZero() {
		availableAt = time.Now().UTC()
	}
	return s.finish(ctx, claim, "queued", message, availableAt.UTC())
}

func (s *Store) finish(ctx context.Context, claim Claim, status, message string, availableAt time.Time) error {
	if s == nil || s.db == nil {
		return errors.New("sessionlog: store is closed")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sessionlog: begin finish: %w", err)
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	availableNS := claim.Item.AvailableAt.UnixNano()
	if !availableAt.IsZero() {
		availableNS = availableAt.UnixNano()
	}
	result, err := tx.ExecContext(ctx, `UPDATE command_inbox SET status = ?, owner_id = '',
		lease_until_ns = 0, available_at_ns = ?, last_error = ?, updated_at = ?
		WHERE inbox_seq = ? AND status = 'running' AND owner_id = ? AND lease_generation = ?
		AND EXISTS (SELECT 1 FROM session_leases WHERE session_id = ? AND owner_id = ?
			AND generation = ? AND lease_until_ns > ?)`,
		status, availableNS, message, now.Format(time.RFC3339Nano), claim.Item.Seq,
		claim.OwnerID, claim.Generation, claim.Item.Command.SessionID, claim.OwnerID,
		claim.Generation, now.UnixNano())
	if err != nil {
		return fmt.Errorf("sessionlog: finish inbox: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return ErrLeaseLost
	}
	result, err = tx.ExecContext(ctx, `DELETE FROM session_leases
		WHERE session_id = ? AND owner_id = ? AND generation = ?`,
		claim.Item.Command.SessionID, claim.OwnerID, claim.Generation)
	if err != nil {
		return fmt.Errorf("sessionlog: release lease: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return ErrLeaseLost
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sessionlog: commit finish: %w", err)
	}
	return nil
}

// Abandon closes a command whose lease this owner lost, as failed, so that no
// later claim runs it again: a turn that already ran partly must not repeat its
// model calls and tool side effects. It acts only while the row is still this
// claim's (same owner and generation, lease over or not); a command another
// owner has claimed since is left alone. It says whether the command is closed
// now, by this call or by an earlier one: false means somebody else holds it,
// and holder is who ("" for a command that waits in the queue).
func (s *Store) Abandon(ctx context.Context, claim Claim, message string) (closed bool, holder string, err error) {
	if s == nil || s.db == nil {
		return false, "", errors.New("sessionlog: store is closed")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, "", fmt.Errorf("sessionlog: begin abandon: %w", err)
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE command_inbox SET status = 'failed', owner_id = '',
		lease_until_ns = 0, last_error = ?, updated_at = ?
		WHERE inbox_seq = ? AND status = 'running' AND owner_id = ? AND lease_generation = ?`,
		message, now, claim.Item.Seq, claim.OwnerID, claim.Generation)
	if err != nil {
		return false, "", fmt.Errorf("sessionlog: abandon inbox: %w", err)
	}
	changed, _ := result.RowsAffected()
	if changed != 1 {
		var status, owner string
		if err := tx.QueryRowContext(ctx, `SELECT status, owner_id FROM command_inbox WHERE inbox_seq = ?`, claim.Item.Seq).Scan(&status, &owner); err != nil {
			return false, "", fmt.Errorf("sessionlog: abandon read status: %w", err)
		}
		return status != "running" && status != "queued", owner, nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM session_leases
		WHERE session_id = ? AND owner_id = ? AND generation = ?`,
		claim.Item.Command.SessionID, claim.OwnerID, claim.Generation); err != nil {
		return false, "", fmt.Errorf("sessionlog: abandon lease: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, "", fmt.Errorf("sessionlog: commit abandon: %w", err)
	}
	return true, "", nil
}

func (s *Store) readInboxByCommand(ctx context.Context, commandID string) (InboxItem, error) {
	return readInboxItem(ctx, s.db, commandID)
}

// readInboxItem reads one inbox row through q: the store's single connection
// is held by an open transaction, so code inside one must read through it.
func readInboxItem(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, commandID string) (InboxItem, error) {
	row := q.QueryRowContext(ctx, `SELECT inbox_seq, command_id, session_id,
		command_type, actor_kind, actor_id, origin, payload, status, attempts,
		available_at_ns, last_error, created_at, updated_at
		FROM command_inbox WHERE command_id = ?`, commandID)
	item, err := scanInboxItem(row)
	if err != nil {
		return InboxItem{}, fmt.Errorf("sessionlog: read inbox: %w", err)
	}
	return item, nil
}

func scanInboxItem(row rowScanner) (InboxItem, error) {
	var item InboxItem
	var origin, payload []byte
	var actorKind string
	var availableNS int64
	var created, updated string
	err := row.Scan(&item.Seq, &item.Command.ID, &item.Command.SessionID,
		&item.Command.Type, &actorKind, &item.Command.ActorID, &origin, &payload,
		&item.Status, &item.Attempts, &availableNS, &item.LastError, &created, &updated)
	if err != nil {
		return InboxItem{}, err
	}
	item.Command.ActorKind = ActorKind(actorKind)
	item.Command.Origin, item.Command.Payload = json.RawMessage(origin), json.RawMessage(payload)
	item.AvailableAt = time.Unix(0, availableNS).UTC()
	item.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err == nil {
		item.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	}
	return item, err
}
