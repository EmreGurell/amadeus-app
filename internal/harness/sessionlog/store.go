// Package sessionlog owns the canonical, durable event stream for native
// harness sessions. Conversation, pending approval and receipt stores remain
// compatibility projections while the native engine migrates to this source.
package sessionlog

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

type Type string

const (
	SessionCreated   Type = "session.created"
	TurnStarted      Type = "turn.started"
	UserMessage      Type = "user.message"
	AssistantMessage Type = "assistant.message"
	ToolCalled       Type = "tool.called"
	ApprovalAsked    Type = "approval.asked"
	ApprovalDecided  Type = "approval.decided"
	ToolCompleted    Type = "tool.completed"
	TurnCompleted    Type = "turn.completed"
	TurnInterrupted  Type = "turn.interrupted"
	TurnFailed       Type = "turn.failed"
	// TurnWaiting (Amadeus#27 1b) records a router "waiting_account"
	// StreamEvent - every candidate account is rate-limited, the turn is
	// blocked inside awaitAccountRecovery until one recovers. Deliberately
	// does NOT get an applyProjection case: unlike ApprovalAsked/Decided it
	// never needs to gate replay-on-reconnect logic (a waiting turn is a
	// running turn to every existing status check), it only needs to be
	// durable and visible in the transcript - the same treatment
	// ToolCalled/AssistantMessage already get without a bespoke status.
	TurnWaiting Type = "turn.waiting"
	// ContextCompacted (H2.7a) records a "compact" StreamEvent of a native
	// turn: the loop compacted the conversation's context (trigger, and the
	// size before when it was measured). Like TurnWaiting it has no
	// applyProjection case: it changes no status, it only has to be durable
	// and visible in the transcript.
	ContextCompacted Type = "context.compacted"
)

var eventTypes = map[Type]struct{}{
	SessionCreated: {}, TurnStarted: {}, UserMessage: {}, AssistantMessage: {},
	ToolCalled: {}, ApprovalAsked: {}, ApprovalDecided: {}, ToolCompleted: {},
	TurnCompleted: {}, TurnInterrupted: {}, TurnFailed: {}, TurnWaiting: {}, ContextCompacted: {},
	UserNotice: {}, UserFile: {}, UserArtifact: {},
}

type ActorKind string

const (
	ActorClient   ActorKind = "client"
	ActorProvider ActorKind = "provider"
	ActorServer   ActorKind = "server"
)

var actorKinds = map[ActorKind]struct{}{
	ActorClient: {}, ActorProvider: {}, ActorServer: {},
}

// Event is one immutable session fact. GlobalSeq orders all sessions for a
// reconnecting client; Seq is the stable order inside one session.
type Event struct {
	GlobalSeq        int64           `json:"global_seq"`
	EventID          string          `json:"event_id"`
	SessionID        string          `json:"session_id"`
	Seq              int64           `json:"seq"`
	Type             Type            `json:"type"`
	TurnID           string          `json:"turn_id,omitempty"`
	ItemID           string          `json:"item_id,omitempty"`
	CommandID        string          `json:"command_id,omitempty"`
	CausationEventID string          `json:"causation_event_id,omitempty"`
	CorrelationID    string          `json:"correlation_id,omitempty"`
	ActorKind        ActorKind       `json:"actor_kind"`
	ActorID          string          `json:"actor_id,omitempty"`
	Origin           json.RawMessage `json:"origin"`
	Payload          json.RawMessage `json:"payload"`
	CreatedAt        time.Time       `json:"created_at"`
}

type TurnRef struct {
	SessionID string
	TurnID    string
}

const eventsForTurnsBatchSize = 200

// Projection is the compact, persisted session view used by listings.
type Projection struct {
	SessionID        string    `json:"session_id"`
	LastSeq          int64     `json:"last_seq"`
	LastGlobalSeq    int64     `json:"last_global_seq"`
	Status           string    `json:"status"`
	ActiveTurnID     string    `json:"active_turn_id,omitempty"`
	Turns            int       `json:"turns"`
	ToolCalls        int       `json:"tool_calls"`
	PendingApprovals int       `json:"pending_approvals"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// Store serializes writes on one SQLite connection. H2 will additionally put
// a durable per-session worker lease above this database boundary.
type Store struct{ db *sql.DB }

var memoryStoreID atomic.Uint64

func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("sessionlog: path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("sessionlog: mkdir: %w", err)
	}
	return open("file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(on)")
}

func OpenMemory() (*Store, error) {
	id := memoryStoreID.Add(1)
	return open(fmt.Sprintf("file:sessionlog-%d?mode=memory&cache=shared&_pragma=foreign_keys(on)", id))
}

func open(dsn string) (*Store, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("sessionlog: open: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("sessionlog: ping: %w", err)
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate() error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS session_heads (
			session_id TEXT PRIMARY KEY,
			last_seq INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS session_events (
			global_seq INTEGER PRIMARY KEY AUTOINCREMENT,
			event_id TEXT NOT NULL UNIQUE,
			session_id TEXT NOT NULL,
			seq INTEGER NOT NULL,
			type TEXT NOT NULL,
			turn_id TEXT NOT NULL DEFAULT '',
			item_id TEXT NOT NULL DEFAULT '',
			command_id TEXT NOT NULL DEFAULT '',
			causation_event_id TEXT NOT NULL DEFAULT '',
			correlation_id TEXT NOT NULL DEFAULT '',
			actor_kind TEXT NOT NULL,
			actor_id TEXT NOT NULL DEFAULT '',
			origin BLOB NOT NULL,
			payload BLOB NOT NULL,
			created_at TEXT NOT NULL,
			UNIQUE (session_id, seq)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_session_events_session
			ON session_events(session_id, seq)`,
		`CREATE INDEX IF NOT EXISTS idx_session_events_command
			ON session_events(command_id) WHERE command_id <> ''`,
		deliveriesIndex, turnDeliveriesIndex,
		`CREATE TABLE IF NOT EXISTS session_projections (
			session_id TEXT PRIMARY KEY,
			last_seq INTEGER NOT NULL,
			last_global_seq INTEGER NOT NULL,
			status TEXT NOT NULL,
			active_turn_id TEXT NOT NULL DEFAULT '',
			turns INTEGER NOT NULL DEFAULT 0,
			tool_calls INTEGER NOT NULL DEFAULT 0,
			pending_approvals INTEGER NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS projection_pending_approvals (
			session_id TEXT NOT NULL,
			item_id TEXT NOT NULL,
			PRIMARY KEY (session_id, item_id),
			FOREIGN KEY (session_id) REFERENCES session_projections(session_id) ON DELETE CASCADE
		)`,
		`CREATE TABLE IF NOT EXISTS command_receipts (
			command_id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			command_type TEXT NOT NULL,
			fingerprint TEXT NOT NULL,
			first_global_seq INTEGER NOT NULL,
			last_global_seq INTEGER NOT NULL,
			event_count INTEGER NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS command_inbox (
			inbox_seq INTEGER PRIMARY KEY AUTOINCREMENT,
			command_id TEXT NOT NULL UNIQUE,
			session_id TEXT NOT NULL,
			command_type TEXT NOT NULL,
			fingerprint TEXT NOT NULL,
			actor_kind TEXT NOT NULL,
			actor_id TEXT NOT NULL DEFAULT '',
			origin BLOB NOT NULL,
			payload BLOB NOT NULL,
			status TEXT NOT NULL DEFAULT 'queued',
			owner_id TEXT NOT NULL DEFAULT '',
			lease_generation INTEGER NOT NULL DEFAULT 0,
			lease_until_ns INTEGER NOT NULL DEFAULT 0,
			attempts INTEGER NOT NULL DEFAULT 0,
			available_at_ns INTEGER NOT NULL,
			last_error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_command_inbox_ready
			ON command_inbox(status, available_at_ns, inbox_seq)`,
		// Room messages live in another database. Persist the call-to-command
		// binding with enqueue so a terminal command cannot turn a retry into
		// a new execution while its room message still needs repair.
		`CREATE TABLE IF NOT EXISTS room_dispatch_calls (
			task_key TEXT NOT NULL,
			call_key TEXT NOT NULL,
			command_id TEXT NOT NULL REFERENCES command_inbox(command_id),
			message_recorded INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (task_key, call_key)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_room_dispatch_command
			ON room_dispatch_calls(command_id)`,
		`CREATE TABLE IF NOT EXISTS session_leases (
			session_id TEXT PRIMARY KEY,
			owner_id TEXT NOT NULL,
			generation INTEGER NOT NULL,
			lease_until_ns INTEGER NOT NULL,
			updated_at TEXT NOT NULL
		)`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("sessionlog: migrate: %w", err)
		}
	}
	return nil
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

// Append persists a server or provider fact and updates its projection in the
// same transaction. Client intent should use Dispatch for idempotent receipts.
func (s *Store) Append(ctx context.Context, e Event) (Event, error) {
	if s == nil || s.db == nil {
		return Event{}, errors.New("sessionlog: store is closed")
	}
	e = normalizeEvent(e)
	if err := validateEvent(e); err != nil {
		return Event{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Event{}, fmt.Errorf("sessionlog: begin append: %w", err)
	}
	defer tx.Rollback()
	if err := appendEvent(ctx, tx, &e); err != nil {
		return Event{}, err
	}
	if err := applyProjection(ctx, tx, e); err != nil {
		return Event{}, err
	}
	if err := tx.Commit(); err != nil {
		return Event{}, fmt.Errorf("sessionlog: commit append: %w", err)
	}
	return e, nil
}

func appendEvent(ctx context.Context, tx *sql.Tx, e *Event) error {
	if isTerminalTurn(e.Type) {
		if err := cancelTurnApprovals(ctx, tx, *e); err != nil {
			return err
		}
	}
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO session_heads(session_id, last_seq) VALUES (?, 1)
		ON CONFLICT(session_id) DO UPDATE SET last_seq = last_seq + 1
		RETURNING last_seq`, e.SessionID).Scan(&e.Seq); err != nil {
		return fmt.Errorf("sessionlog: allocate sequence: %w", err)
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO session_events(
		event_id, session_id, seq, type, turn_id, item_id, command_id,
		causation_event_id, correlation_id, actor_kind, actor_id, origin,
		payload, created_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.EventID, e.SessionID, e.Seq, e.Type, e.TurnID, e.ItemID, e.CommandID,
		e.CausationEventID, e.CorrelationID, e.ActorKind, e.ActorID,
		[]byte(e.Origin), []byte(e.Payload), e.CreatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("sessionlog: append: %w", err)
	}
	e.GlobalSeq, err = result.LastInsertId()
	if err != nil {
		return fmt.Errorf("sessionlog: read global sequence: %w", err)
	}
	return nil
}

func applyProjection(ctx context.Context, tx *sql.Tx, e Event) error {
	created := e.CreatedAt.Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `INSERT INTO session_projections(
		session_id, last_seq, last_global_seq, status, updated_at
	) VALUES (?, ?, ?, 'created', ?)
	ON CONFLICT(session_id) DO UPDATE SET
		last_seq = excluded.last_seq,
		last_global_seq = excluded.last_global_seq,
		updated_at = excluded.updated_at`, e.SessionID, e.Seq, e.GlobalSeq, created); err != nil {
		return fmt.Errorf("sessionlog: update projection cursor: %w", err)
	}

	switch e.Type {
	case TurnStarted:
		_, err := tx.ExecContext(ctx, `UPDATE session_projections SET
			status = 'running', active_turn_id = ?, turns = turns + 1
			WHERE session_id = ?`, e.TurnID, e.SessionID)
		if err != nil {
			return fmt.Errorf("sessionlog: project turn start: %w", err)
		}
	case ToolCalled:
		if _, err := tx.ExecContext(ctx, `UPDATE session_projections SET
			tool_calls = tool_calls + 1 WHERE session_id = ?`, e.SessionID); err != nil {
			return fmt.Errorf("sessionlog: project tool call: %w", err)
		}
	case ApprovalAsked:
		result, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO projection_pending_approvals(
			session_id, item_id) VALUES (?, ?)`, e.SessionID, e.ItemID)
		if err != nil {
			return fmt.Errorf("sessionlog: project approval request: %w", err)
		}
		if changed, _ := result.RowsAffected(); changed > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE session_projections SET
				status = 'waiting_approval', pending_approvals = pending_approvals + 1
				WHERE session_id = ?`, e.SessionID); err != nil {
				return fmt.Errorf("sessionlog: count approval request: %w", err)
			}
		}
	case ApprovalDecided:
		result, err := tx.ExecContext(ctx, `DELETE FROM projection_pending_approvals
			WHERE session_id = ? AND item_id = ?`, e.SessionID, e.ItemID)
		if err != nil {
			return fmt.Errorf("sessionlog: project approval decision: %w", err)
		}
		if changed, _ := result.RowsAffected(); changed > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE session_projections SET
				pending_approvals = pending_approvals - 1,
				status = CASE WHEN status IN ('completed', 'interrupted', 'failed') THEN status
					WHEN pending_approvals > 1 THEN 'waiting_approval' ELSE 'running' END
				WHERE session_id = ?`, e.SessionID); err != nil {
				return fmt.Errorf("sessionlog: count approval decision: %w", err)
			}
		}
	case TurnCompleted, TurnInterrupted:
		// Closing an old orphan must not replace the latest turn's outcome.
		// A queued cancellation may be the first event, with no start yet.
		if _, err := tx.ExecContext(ctx, `UPDATE session_projections SET
			status = ?, active_turn_id = '' WHERE session_id = ?
			AND (active_turn_id = ? OR (active_turn_id = '' AND ? =
                COALESCE((SELECT turn_id FROM session_events WHERE session_id = ? AND type = 'turn.started' ORDER BY seq DESC LIMIT 1), ?)))`,
			strings.TrimPrefix(string(e.Type), "turn."), e.SessionID, e.TurnID, e.TurnID, e.SessionID, e.TurnID); err != nil {
			return fmt.Errorf("sessionlog: project turn completion: %w", err)
		}
	case TurnFailed:
		if _, err := tx.ExecContext(ctx, `UPDATE session_projections SET
			status = 'failed', active_turn_id = '' WHERE session_id = ?
			AND (active_turn_id = ? OR (active_turn_id = '' AND ? =
                COALESCE((SELECT turn_id FROM session_events WHERE session_id = ? AND type = 'turn.started' ORDER BY seq DESC LIMIT 1), ?)))`,
			e.SessionID, e.TurnID, e.TurnID, e.SessionID, e.TurnID); err != nil {
			return fmt.Errorf("sessionlog: project turn failure: %w", err)
		}
	}
	return nil
}

func (s *Store) After(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]Event, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, errors.New("sessionlog: session_id is required")
	}
	if afterSeq < 0 {
		return nil, errors.New("sessionlog: replay cursor cannot be negative")
	}
	return s.read(ctx, `WHERE session_id = ? AND seq > ? ORDER BY seq LIMIT ?`, sessionID, afterSeq, normalizeLimit(limit))
}

func (s *Store) AfterGlobal(ctx context.Context, afterGlobalSeq int64, limit int) ([]Event, error) {
	if afterGlobalSeq < 0 {
		return nil, errors.New("sessionlog: replay cursor cannot be negative")
	}
	return s.read(ctx, `WHERE global_seq > ? ORDER BY global_seq LIMIT ?`, afterGlobalSeq, normalizeLimit(limit))
}

func (s *Store) EventsForTurns(ctx context.Context, refs []TurnRef) ([]Event, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("sessionlog: store is closed")
	}
	unique := make([]TurnRef, 0, len(refs))
	seen := make(map[TurnRef]bool, len(refs))
	for _, ref := range refs {
		if strings.TrimSpace(ref.SessionID) == "" || strings.TrimSpace(ref.TurnID) == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		unique = append(unique, ref)
	}
	if len(unique) == 0 {
		return []Event{}, nil
	}
	var events []Event
	for start := 0; start < len(unique); start += eventsForTurnsBatchSize {
		end := start + eventsForTurnsBatchSize
		if end > len(unique) {
			end = len(unique)
		}
		batch := unique[start:end]
		conditions := make([]string, 0, len(batch))
		args := make([]any, 0, len(batch)*2+5)
		for _, ref := range batch {
			conditions = append(conditions, "(session_id = ? AND turn_id = ?)")
			args = append(args, ref.SessionID, ref.TurnID)
		}
		args = append(args, ToolCalled, ToolCompleted, TurnCompleted, TurnInterrupted, TurnFailed)
		query := `WHERE (` + strings.Join(conditions, " OR ") + `)
			AND type IN (?, ?, ?, ?, ?) ORDER BY global_seq`
		batchEvents, err := s.read(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		events = append(events, batchEvents...)
	}
	sort.Slice(events, func(i, j int) bool { return events[i].GlobalSeq < events[j].GlobalSeq })
	return events, nil
}

func (s *Store) read(ctx context.Context, clause string, args ...any) ([]Event, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("sessionlog: store is closed")
	}
	query := `SELECT global_seq, event_id, session_id, seq, type, turn_id,
		item_id, command_id, causation_event_id, correlation_id, actor_kind,
		actor_id, origin, payload, created_at FROM session_events ` + clause
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sessionlog: replay: %w", err)
	}
	defer rows.Close()
	return scanEvents(rows)
}

type rowScanner interface{ Scan(...any) error }

func scanEvent(row rowScanner) (Event, error) {
	var e Event
	var origin, payload []byte
	var created string
	if err := row.Scan(&e.GlobalSeq, &e.EventID, &e.SessionID, &e.Seq, &e.Type,
		&e.TurnID, &e.ItemID, &e.CommandID, &e.CausationEventID, &e.CorrelationID,
		&e.ActorKind, &e.ActorID, &origin, &payload, &created); err != nil {
		return Event{}, err
	}
	e.Origin, e.Payload = json.RawMessage(origin), json.RawMessage(payload)
	parsed, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return Event{}, fmt.Errorf("invalid timestamp at global seq %d: %w", e.GlobalSeq, err)
	}
	e.CreatedAt = parsed
	return e, nil
}

func scanEvents(rows *sql.Rows) ([]Event, error) {
	var out []Event
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, fmt.Errorf("sessionlog: scan: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sessionlog: replay rows: %w", err)
	}
	return out, nil
}

func (s *Store) ReadProjection(ctx context.Context, sessionID string) (Projection, error) {
	if s == nil || s.db == nil {
		return Projection{}, errors.New("sessionlog: store is closed")
	}
	var p Projection
	var updated string
	err := s.db.QueryRowContext(ctx, `SELECT session_id, last_seq, last_global_seq,
		status, active_turn_id, turns, tool_calls, pending_approvals, updated_at
		FROM session_projections WHERE session_id = ?`, sessionID).Scan(
		&p.SessionID, &p.LastSeq, &p.LastGlobalSeq, &p.Status, &p.ActiveTurnID,
		&p.Turns, &p.ToolCalls, &p.PendingApprovals, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Projection{}, ErrNotFound
	}
	if err != nil {
		return Projection{}, fmt.Errorf("sessionlog: read projection: %w", err)
	}
	p.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return Projection{}, fmt.Errorf("sessionlog: invalid projection timestamp: %w", err)
	}
	return p, nil
}

// HasTerminalTurnEvent reports whether a specific turn has already ended.
// Session projections describe only the latest turn, so callers must match
// the terminal event to the requested turn before treating it as finished.
func (s *Store) HasTerminalTurnEvent(ctx context.Context, sessionID, turnID string) (bool, error) {
	if s == nil || s.db == nil {
		return false, errors.New("sessionlog: store is closed")
	}
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(turnID) == "" {
		return false, errors.New("sessionlog: session_id and turn_id are required")
	}
	var exists int
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM session_events WHERE session_id = ? AND turn_id = ?
		AND type IN (?, ?, ?)
	)`, sessionID, turnID, TurnCompleted, TurnInterrupted, TurnFailed).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("sessionlog: check terminal turn event: %w", err)
	}
	return exists != 0, nil
}

// HasCompletedTurnEvent reports whether a specific turn ended normally (not
// interrupted, not failed).
func (s *Store) HasCompletedTurnEvent(ctx context.Context, sessionID, turnID string) (bool, error) {
	if s == nil || s.db == nil {
		return false, errors.New("sessionlog: store is closed")
	}
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(turnID) == "" {
		return false, errors.New("sessionlog: session_id and turn_id are required")
	}
	var exists int
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM session_events WHERE session_id = ? AND turn_id = ? AND type = ?
	)`, sessionID, turnID, TurnCompleted).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("sessionlog: check completed turn event: %w", err)
	}
	return exists != 0, nil
}

// ActiveCommand returns the oldest queued or running inbox command for a
// session, without claiming or otherwise changing it.
func (s *Store) ActiveCommand(ctx context.Context, sessionID string) (InboxItem, bool, error) {
	if s == nil || s.db == nil {
		return InboxItem{}, false, errors.New("sessionlog: store is closed")
	}
	if strings.TrimSpace(sessionID) == "" {
		return InboxItem{}, false, errors.New("sessionlog: session_id is required")
	}
	row := s.db.QueryRowContext(ctx, `SELECT inbox_seq, command_id, session_id,
		command_type, actor_kind, actor_id, origin, payload, status, attempts,
		available_at_ns, last_error, created_at, updated_at
		FROM command_inbox WHERE session_id = ? AND status IN ('queued', 'running')
		ORDER BY inbox_seq LIMIT 1`, sessionID)
	item, err := scanInboxItem(row)
	if errors.Is(err, sql.ErrNoRows) {
		return InboxItem{}, false, nil
	}
	if err != nil {
		return InboxItem{}, false, fmt.Errorf("sessionlog: read active command: %w", err)
	}
	return item, true, nil
}

// TurnStartedAt returns the immutable start time for one turn if it exists.
func (s *Store) TurnStartedAt(ctx context.Context, sessionID, turnID string) (time.Time, bool, error) {
	if s == nil || s.db == nil {
		return time.Time{}, false, errors.New("sessionlog: store is closed")
	}
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(turnID) == "" {
		return time.Time{}, false, errors.New("sessionlog: session_id and turn_id are required")
	}
	var created string
	err := s.db.QueryRowContext(ctx, `SELECT created_at FROM session_events
		WHERE session_id = ? AND turn_id = ? AND type = ? ORDER BY seq LIMIT 1`,
		sessionID, turnID, TurnStarted).Scan(&created)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("sessionlog: read turn start: %w", err)
	}
	startedAt, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("sessionlog: invalid turn start timestamp: %w", err)
	}
	return startedAt, true, nil
}

// LatestProviderSession returns the provider-owned continuation id and the
// account that produced it from the newest completed turn. The immutable event
// is the source of truth, so restart recovery follows transcript ordering.
func (s *Store) LatestProviderSession(ctx context.Context, sessionID string) (string, string, error) {
	if s == nil || s.db == nil {
		return "", "", errors.New("sessionlog: store is closed")
	}
	var payload []byte
	var accountID string
	err := s.db.QueryRowContext(ctx, `SELECT payload, COALESCE(NULLIF(actor_id, ''), (
		SELECT provider.actor_id FROM session_events AS provider
		WHERE provider.session_id = completed.session_id
			AND provider.turn_id = completed.turn_id
			AND provider.type = ? AND provider.actor_kind = ?
		ORDER BY provider.seq DESC LIMIT 1
	), '') FROM session_events AS completed
		WHERE session_id = ? AND type = ? ORDER BY seq DESC LIMIT 1`,
		AssistantMessage, ActorProvider, sessionID, TurnCompleted).Scan(&payload, &accountID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("sessionlog: read provider session: %w", err)
	}
	var terminal struct {
		CLISessionID string `json:"cli_session_id"`
	}
	if err := json.Unmarshal(payload, &terminal); err != nil {
		return "", "", fmt.Errorf("sessionlog: decode provider session: %w", err)
	}
	return terminal.CLISessionID, accountID, nil
}

// LatestProviderSessionID returns only the continuation id for callers that
// do not need to verify which account produced it.
func (s *Store) LatestProviderSessionID(ctx context.Context, sessionID string) (string, error) {
	providerSessionID, _, err := s.LatestProviderSession(ctx, sessionID)
	return providerSessionID, err
}

func Project(events []Event) (Projection, error) {
	var latestTurnID string
	var p Projection
	decided := make(map[string]bool)
	asked := make(map[string]bool)
	for _, e := range events {
		e = normalizeEvent(e)
		if err := validateEvent(e); err != nil {
			return Projection{}, err
		}
		if p.SessionID == "" {
			p.SessionID, p.Status = e.SessionID, "created"
		}
		if e.SessionID != p.SessionID || e.Seq <= p.LastSeq {
			return Projection{}, errors.New("sessionlog: projection requires one session in ascending sequence order")
		}
		p.LastSeq, p.LastGlobalSeq, p.UpdatedAt = e.Seq, e.GlobalSeq, e.CreatedAt
		switch e.Type {
		case TurnStarted:
			latestTurnID = e.TurnID
			p.Status, p.ActiveTurnID = "running", e.TurnID
			p.Turns++
		case ToolCalled:
			p.ToolCalls++
		case ApprovalAsked:
			asked[e.ItemID] = true
			p.Status = "waiting_approval"
		case ApprovalDecided:
			if asked[e.ItemID] && !decided[e.ItemID] && !isTerminalStatus(p.Status) {
				p.Status = "running"
			}
			decided[e.ItemID] = true
		case TurnCompleted, TurnInterrupted:
			if (p.ActiveTurnID == "" && (latestTurnID == "" || e.TurnID == latestTurnID)) || e.TurnID == p.ActiveTurnID {
				p.Status, p.ActiveTurnID = strings.TrimPrefix(string(e.Type), "turn."), ""
			}
		case TurnFailed:
			if (p.ActiveTurnID == "" && (latestTurnID == "" || e.TurnID == latestTurnID)) || e.TurnID == p.ActiveTurnID {
				p.Status, p.ActiveTurnID = "failed", ""
			}
		}
	}
	for id := range asked {
		if !decided[id] {
			p.PendingApprovals++
		}
	}
	if p.PendingApprovals > 0 && p.Status == "running" {
		p.Status = "waiting_approval"
	}
	return p, nil
}

var ErrNotFound = errors.New("sessionlog: session not found")

func normalizeEvent(e Event) Event {
	if e.EventID == "" {
		e.EventID = NewID()
	}
	if e.ActorKind == "" {
		e.ActorKind = ActorServer
	}
	if len(e.Origin) == 0 {
		e.Origin = json.RawMessage(`{}`)
	}
	if len(e.Payload) == 0 {
		e.Payload = json.RawMessage(`{}`)
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().UTC()
	} else {
		e.CreatedAt = e.CreatedAt.UTC()
	}
	return e
}

func validateEvent(e Event) error {
	if strings.TrimSpace(e.SessionID) == "" {
		return errors.New("sessionlog: session_id is required")
	}
	if strings.TrimSpace(e.EventID) == "" {
		return errors.New("sessionlog: event_id is required")
	}
	if _, ok := eventTypes[e.Type]; !ok {
		return fmt.Errorf("sessionlog: unknown event type %q", e.Type)
	}
	if _, ok := actorKinds[e.ActorKind]; !ok {
		return fmt.Errorf("sessionlog: unknown actor kind %q", e.ActorKind)
	}
	if !json.Valid(e.Payload) || !json.Valid(e.Origin) {
		return errors.New("sessionlog: payload and origin must be valid JSON")
	}
	return nil
}

func normalizeLimit(limit int) int {
	if limit <= 0 {
		return 500
	}
	if limit > 5000 {
		return 5000
	}
	return limit
}

// NewID creates an opaque identifier suitable for commands, turns and items.
// Keeping IDs in this package gives every sessionlog caller the same format.
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("sessionlog: random id: %v", err))
	}
	return hex.EncodeToString(b[:])
}
