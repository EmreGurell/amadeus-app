// Package room is Amadeus#21's data layer: a room is a growing conversation
// several agents (any brand, any engine - native, Claude Code, Codex) share.
// It replaces internal/orchestrator's fixed CEO/Coder/QA loop, which Faz 4
// (Amadeus#3/#4) had already measured losing to a flexible, long-running
// single session - Faz 5 built it anyway, and it never became central to
// daily use. A room has no fixed roles or turn order: any participant can
// invite another, and any participant can @mention any other (mesh, not a
// star routed through whoever created the room).
//
// R1 (this package) is the data model and store only - no tool schema, no
// approval gate, no dispatcher. Those are Amadeus#21's R2/R3.
package room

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
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite" // pure-Go driver: no CGO, cross-compilation intact
)

// NewID mints a room id. Random rather than sequential for the same reason
// approval.NewID is: an id travels to the dashboard and back, and a
// guessable one invites addressing someone else's room.
func NewID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("rm-%d", time.Now().UnixNano())
	}
	return "rm-" + hex.EncodeToString(b[:])
}

// SessionIDFor computes the harness session id a participant uses inside one
// room - deterministic, so the tool that invites an agent (R2) and the
// dispatcher that later enqueues that agent's turn (R3) always agree on it
// without a lookup. The SAME agent_id in a different room, or in an ordinary
// 1:1 chat, is a different session - a room is scoped to its own
// conversation, not to "whatever this agent was already doing".
//
// Uses "." as the separator, not ":" - found live in R3: internal/harness/
// pending.Store turns a session id straight into a filename and whitelists
// [a-zA-Z0-9._~-], so a colon-bearing id passed pending.Load's validation
// nowhere and every dispatched room turn failed with "geçersiz oturum
// kimliği" before it ever reached a provider. Brand identities use a tilde
// namespace, which real agent IDs cannot contain, then replace their colon.
//
// The result is unambiguous only while neither id has a "." of its own: "x" with
// "y.z" and "x.y" with "z" give the same one. NewID's ids have none; one a
// client sends to POST /v1/rooms is not checked for it.
func SessionIDFor(roomID, agentID string) string {
	if brand, found := strings.CutPrefix(agentID, "brand:"); found {
		return roomID + ".~brand-" + brand
	}
	return roomID + "." + agentID
}

const chatBridgeSessionPrefix = "chat-"

// NewChatBridgeSessionID and IsChatBridgeSessionID share the gateway's
// persisted root-chat identity format with room mention dispatch.
func NewChatBridgeSessionID(id string) string { return chatBridgeSessionPrefix + id }

func IsChatBridgeSessionID(id string) bool { return strings.HasPrefix(id, chatBridgeSessionPrefix) }

// Room statuses. A room in StatusOpen can still take turns; the others are
// terminal - no participant gets a new turn once reached.
const (
	StatusOpen           = "open"
	StatusHardClosed     = "hard_closed"
	StatusBudgetExceeded = "budget_exceeded"
	// StatusDeleted is a content-free tombstone. DeleteRoom removes every
	// transcript row but retains participant session IDs so a still-running
	// turn cannot mistake its deleted room for a session that never had one
	// and silently create a replacement room through InviteAgent.
	StatusDeleted = "deleted"
)

const (
	KindGroup    = "group"
	KindSubagent = "subagent"
)

// Where a room was opened from (Room.Origin), written once by whoever opens it
// (H7.3e-1a fix 1): a turn of the gateway's main chat, or an InviteAgent call of
// any other session - the raw /v1/mcp endpoint's, whose session id is the
// client's own word, included. Empty for a room nobody said it of: one opened
// over the HTTP API or before the column was there.
const (
	OriginChat    = "chat"
	OriginSession = "session"
)

// CloseReason explains WHY a room reached a terminal status - shown in the
// dashboard so "kapatıldı" and "bütçe doldu" are never confused with each
// other or with an ordinary in-progress room (Amadeus#21 Acceptance
// Criteria #7).
const (
	CloseReasonAllLeft        = "all_left"
	CloseReasonManual         = "manual"
	CloseReasonBudgetExceeded = "budget_exceeded"
)

// Message types stored in room_messages. RoomClosed and Leave are the room's
// own audit trail of state transitions, not agent chatter - the dashboard
// renders them as system lines, the same way a chat app shows "X left". The
// three delivery types are in deliveries.go.
const (
	MessageTypeMessage    = "message"
	MessageTypeInvite     = "invite"
	MessageTypeLeave      = "leave"
	MessageTypeRoomClosed = "room_closed"
	MessageTypeSystem     = "system"
)

const (
	GroupHistoryMaxMessages = 20
	GroupHistoryMaxRunes    = 8000
)

// CallerUser is the sentinel Close accepts in place of an agent_id when the
// caller is an authenticated human (dashboard/CLI) rather than an agent -
// Amadeus#21's spec requires CloseRoom to work for "the room's creator OR
// the user," and a human has no agent_id to check against
// Room.CreatedByAgentID.
const CallerUser = "user"

// DefaultMaxTurns and DefaultMaxCostUSD are the room-wide caps used unless the
// gateway flags (-room-max-turns/-room-max-cost-usd) say otherwise. Zero means
// no cap: the Amadeus#21 spec's 40 turns / $3 limit was removed on 2026-10-10
// (the owner) because it closed rooms in the middle of real work. A positive value
// still closes the room with CloseReasonBudgetExceeded when reached.
const (
	DefaultMaxTurns   = 0
	DefaultMaxCostUSD = 0.0
)

// ErrClosed is returned when using a Store after Close.
var ErrClosed = errors.New("room: store is closed")

// ErrRoomNotFound is returned by any operation on a room ID that does not
// exist.
var ErrRoomNotFound = errors.New("room: room not found")

// ErrRoomStillOpen is returned when deletion is attempted before a room has
// reached a terminal status.
var ErrRoomStillOpen = errors.New("room: room is still open")

var ErrRoomClosed = errors.New("room: room is not open")

var ErrAlreadyParticipant = errors.New("room: agent is already a participant")

// ErrNotRoomOwner is returned by Close when callerAgentID is neither the
// room's creator nor CallerUser.
var ErrNotRoomOwner = errors.New("room: only the room's creator or the user can close it")

// ErrNotAParticipant is returned by Rejoin when agentID was never invited
// into this room. A mention can bring back someone who left; it cannot
// invite someone who was never there - that is InviteAgent's job (R2), and
// keeping the distinction in the store (rather than duplicating it in every
// caller) is what makes "unknown mention" behavior consistent everywhere it
// is checked.
var ErrNotAParticipant = errors.New("room: agent was never a participant of this room")

// mentionRe matches "@agent_id" or the explicit "@brand:claude/codex" form
// at the start of the message or after whitespace only - "user@example.com"
// must not be read as a mention of "example". Real agent IDs remain
// lowercase/digits/underscore/dash, the same shape agents.yaml already uses.
var mentionRe = regexp.MustCompile(`(?:^|\s)@([a-z0-9_-]+(?::[a-z0-9_-]+)?)`)

// ParseMentions extracts the distinct agent IDs mentioned in content, in
// first-appearance order. A pure function (no store dependency) so both the
// SendMessage tool (R2) and the dispatcher (R3) can call it without a Store
// in hand - and so it can be unit-tested directly against every edge case
// TASKS.md and the Amadeus#21 quality-gate review named: repeats, escaping,
// no surrounding context.
func ParseMentions(content string) []string {
	matches := mentionRe.FindAllStringSubmatch(content, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		id := m[1]
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// Room is one shared conversation. MaxTurns/MaxCostUSD are always concrete,
// positive limits - resolving a caller's "0 means use the gateway default"
// (Amadeus#21 R4) happens one layer up, in whatever creates the Room; the
// store never treats zero as "unlimited" so that meaning can never leak in
// through a forgotten default.
type Room struct {
	ID               string
	Kind             string
	Title            string
	CreatedByAgentID string
	// Origin is OriginChat, OriginSession or "" (not known).
	Origin string
	// WorkDir is the one root every participant's turn runs against - a room
	// is scoped to one task/repo, not per-participant, so it is set once at
	// CreateRoom and never changes (Amadeus#21 R3: the dispatcher needs it to
	// enqueue a real turn for whoever is mentioned).
	WorkDir      string
	Status       string
	CloseReason  string // empty while Status == StatusOpen
	MaxTurns     int
	MaxCostUSD   float64
	TotalTurns   int
	TotalCostUSD float64
	CreatedAt    time.Time
	ClosedAt     *time.Time
}

// Participant is one agent's membership in a room. SessionID is that
// agent's own harness session scoped to this room - the same agent_id in a
// different room, or in an ordinary 1:1 chat, uses a different SessionID
// (Amadeus#21's Files Reference note on internal/harness/room/store.go).
type Participant struct {
	// Invited reports a new membership generation; keyed dispatch also repairs retries.
	Invited   bool `json:"-"`
	RoomID    string
	AgentID   string
	SessionID string
	JoinedAt  time.Time
	LeftAt    *time.Time // non-nil = soft-closed (Amadeus#21's "LeaveRoom")
}

// Message is one line in a room's shared, ordered transcript - a chat
// message, or the room's own record of an invite/leave/close. AgentID is
// "system" for RoomClosed events the store itself generates (budget
// exceeded), never a real participant.
type Message struct {
	RoomID    string
	Seq       int
	AgentID   string
	Type      string
	Content   string
	Mentions  []string
	TurnID    string
	CreatedAt time.Time
	// Delivery is a delivery message's structured form (deliveries.go); only
	// Messages reads it.
	Delivery json.RawMessage
}

// TurnMessageRef identifies one participant's transcript messages from a
// harness turn. Room transcript sequence numbers are shared across agents.
type TurnMessageRef struct {
	AgentID string
	TurnID  string
}

// AgentSummary contains the room transcript fields needed to render one
// participant without loading every message into the caller. LastActivityAt
// follows room message sequence order and includes invite/leave records.
type AgentSummary struct {
	Task           string
	LastMessage    string
	LastMessageAt  time.Time
	LastActivityAt time.Time
}

// Store is the room database. Safe for concurrent use: database/sql pools
// connections and SQLite runs in WAL mode; RecordTurnUsage's budget check
// and every state transition happen inside one transaction so two
// participants finishing a turn at the same instant cannot double-count
// (Amadeus#21 Acceptance Criteria #11).
type Store struct {
	hookMu    sync.RWMutex
	closeHook func(context.Context, string, time.Time) error
	db        *sql.DB
	// goalMu serializes every goal write (session_goal.go, H7.1a).
	goalMu sync.Mutex
	// goalsHere are the goals that became active through this store, i.e. in
	// this process (H7.1b, ReserveGoalTurn's restart guard). Under goalMu.
	goalsHere map[string]struct{}
	// taskMu serializes every task board write (session_task.go, H2.9f).
	taskMu sync.Mutex
	// shared is the shared board's state (session_task_shared.go, H6.2c).
	shared sharedState
	// resultMu guards resultCh, the broadcast WaitAgent sleeps on (result.go).
	resultMu sync.Mutex
	resultCh chan struct{}
	// hidden says whether an agent id is one the chat never sees in its
	// deliveries and wakes (an Explore search worker, H6.3a). Nil: none is.
	hiddenMu sync.RWMutex
	hidden   func(agentID string) bool
}

// SetAgentHidden binds the rule that tells an agent whose messages and results
// are kept out of the chat's deliveries and result wakes. It is the gateway's
// one definition of a search worker; the room package only asks it. Nil clears it.
func (s *Store) SetAgentHidden(fn func(agentID string) bool) {
	s.hiddenMu.Lock()
	defer s.hiddenMu.Unlock()
	s.hidden = fn
}

// AgentHidden reports whether agentID is hidden by the bound rule.
func (s *Store) AgentHidden(agentID string) bool {
	if s == nil {
		return false
	}
	s.hiddenMu.RLock()
	fn := s.hidden
	s.hiddenMu.RUnlock()
	return fn != nil && fn(agentID)
}

// SetCloseHook binds queue cleanup at startup. The hook runs after the room
// transaction commits, avoiding locks across the independent inbox database.
// The transaction captures closedAt so a delayed hook cannot retire reopened work.
func (s *Store) SetCloseHook(hook func(context.Context, string, time.Time) error) {
	s.hookMu.Lock()
	defer s.hookMu.Unlock()
	s.closeHook = hook
}
func (s *Store) notifyClosed(ctx context.Context, id string, closedAt time.Time) error {
	s.hookMu.RLock()
	hook := s.closeHook
	s.hookMu.RUnlock()
	if hook != nil {
		return hook(ctx, id, closedAt)
	}
	return nil
}

// Open opens (and creates if missing) the store at path, creating parent
// directories as needed.
func Open(path string) (*Store, error) {
	if path == "" {
		return nil, errors.New("room: path is required")
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("room: mkdir %s: %w", dir, err)
		}
	}
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(on)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("room: open %s: %w", path, err)
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("room: open %s: %w", path, err)
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// OpenMemory opens an in-process store, for tests.
func OpenMemory() (*Store, error) {
	db, err := sql.Open("sqlite", "file::memory:?cache=shared&_pragma=foreign_keys(on)")
	if err != nil {
		return nil, fmt.Errorf("room: open memory: %w", err)
	}
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS rooms (
			id                   TEXT PRIMARY KEY,
			created_by_agent_id  TEXT NOT NULL,
			work_dir             TEXT NOT NULL,
			status               TEXT NOT NULL,
			close_reason         TEXT NOT NULL DEFAULT '',
			max_turns            INTEGER NOT NULL,
			max_cost_usd         REAL NOT NULL,
			total_turns          INTEGER NOT NULL DEFAULT 0,
			total_cost_usd       REAL NOT NULL DEFAULT 0,
			created_at           TEXT NOT NULL,
			closed_at            TEXT
		)`,
		`CREATE TABLE IF NOT EXISTS room_participants (
			room_id    TEXT NOT NULL REFERENCES rooms(id),
			agent_id   TEXT NOT NULL,
			session_id TEXT NOT NULL,
			joined_at  TEXT NOT NULL,
			left_at    TEXT,
			PRIMARY KEY (room_id, agent_id)
		)`,
		`CREATE TABLE IF NOT EXISTS room_messages (
			room_id    TEXT NOT NULL REFERENCES rooms(id),
			seq        INTEGER NOT NULL,
			agent_id   TEXT NOT NULL,
			type       TEXT NOT NULL,
			content    TEXT NOT NULL,
			mentions   TEXT NOT NULL DEFAULT '[]',
			created_at TEXT NOT NULL,
			PRIMARY KEY (room_id, seq)
		)`,
		// Additive: a chat's last chosen approval mode, kept outside any live
		// gate so a room dispatch long after the owner's turn can still read it.
		`CREATE TABLE IF NOT EXISTS session_approval_modes (
			session_id TEXT PRIMARY KEY,
			mode       TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		// Additive (H5.1f): a chat kept in plan mode past its turns
		// (session_plan.go). No row: not in plan mode.
		`CREATE TABLE IF NOT EXISTS session_plan_modes (
			session_id TEXT PRIMARY KEY,
			source     TEXT NOT NULL,
			reason     TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL
		)`,
		// Additive (H2.9d): a chat's ToolSearch decision, made once
		// (session_toolsearch.go). No row: not decided yet.
		`CREATE TABLE IF NOT EXISTS session_tool_search (
			session_id TEXT PRIMARY KEY,
			deferred   INTEGER NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		// Additive (H7.1a): a chat's long-running goals (session_goal.go).
		// At most one unfinished goal per session, held by the partial index
		// too; finished ones stay as history.
		`CREATE TABLE IF NOT EXISTS session_goals (
			id               TEXT PRIMARY KEY,
			session_id       TEXT NOT NULL,
			objective        TEXT NOT NULL,
			success_criteria TEXT NOT NULL DEFAULT '[]',
			status           TEXT NOT NULL,
			source           TEXT NOT NULL,
			max_turns        INTEGER NOT NULL,
			token_budget     INTEGER,
			turns_used       INTEGER NOT NULL DEFAULT 0,
			tokens_used      INTEGER NOT NULL DEFAULT 0,
			empty_turns      INTEGER NOT NULL DEFAULT 0,
			last_note        TEXT NOT NULL DEFAULT '',
			last_evidence    TEXT NOT NULL DEFAULT '[]',
			closed_reason    TEXT NOT NULL DEFAULT '',
			created_at       TEXT NOT NULL,
			updated_at       TEXT NOT NULL,
			started_at       TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS session_goals_session ON session_goals(session_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS session_goals_one_unfinished ON session_goals(session_id)
			WHERE status NOT IN ('complete', 'cleared')`,
		// Additive (H2.9f): the Task tools' boards (session_task.go). board_id
		// is a chat's session id today; ids grow within a board and a deleted
		// task stays as a row, so an id is never reused.
		`CREATE TABLE IF NOT EXISTS session_tasks (
			board_id    TEXT NOT NULL,
			id          INTEGER NOT NULL,
			subject     TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			active_form TEXT NOT NULL DEFAULT '',
			status      TEXT NOT NULL,
			owner       TEXT NOT NULL DEFAULT '',
			blocks      TEXT NOT NULL DEFAULT '[]',
			blocked_by  TEXT NOT NULL DEFAULT '[]',
			created_at  TEXT NOT NULL,
			updated_at  TEXT NOT NULL,
			PRIMARY KEY (board_id, id)
		)`,
		// Additive (H6.1a): the structured result a sub-agent owes its invite
		// (result.go). Its own table, so an older database only gains a table.
		// invite_ref names the invite call that declared the row, so a replay of
		// that call cannot reopen a finished result; it is never empty.
		`CREATE TABLE IF NOT EXISTS room_results (
			room_id       TEXT NOT NULL,
			agent_id      TEXT NOT NULL,
			schema        TEXT NOT NULL,
			task_hash     TEXT NOT NULL,
			status        TEXT NOT NULL,
			result        TEXT NOT NULL DEFAULT '',
			error         TEXT NOT NULL DEFAULT '',
			partial       TEXT NOT NULL DEFAULT '',
			invalid_count INTEGER NOT NULL DEFAULT 0,
			reminders     INTEGER NOT NULL DEFAULT 0,
			invite_ref    TEXT NOT NULL CHECK (invite_ref <> ''),
			attempt       INTEGER NOT NULL DEFAULT 0,
			created_at    TEXT NOT NULL,
			updated_at    TEXT NOT NULL,
			collected     INTEGER NOT NULL DEFAULT 1,
			result_seq    INTEGER NOT NULL DEFAULT 0,
			wake_tries    INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (room_id, agent_id)
		)`,
		// Additive (H6.2a): the git worktree a worker agent was invited into
		// (workspace.go). Its own table, so an older database only gains a table.
		`CREATE TABLE IF NOT EXISTS room_workspaces (
			room_id    TEXT NOT NULL,
			agent_id   TEXT NOT NULL,
			path       TEXT NOT NULL,
			repo_dir   TEXT NOT NULL,
			branch     TEXT NOT NULL,
			base_sha   TEXT NOT NULL,
			head_sha   TEXT NOT NULL,
			state      TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			worktree_root TEXT NOT NULL DEFAULT '',
			common_dir    TEXT NOT NULL DEFAULT '',
			commit_error  TEXT NOT NULL DEFAULT '',
			prev_state    TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (room_id, agent_id)
		)`,
		// Additive (H6.1d): what wakes a main chat for its sub-agents' results
		// (result_wake.go): the recipe of the chat's last turn and how many such
		// wakes ran since the person last wrote.
		`CREATE TABLE IF NOT EXISTS chat_subagent_wake (
			chat_id    TEXT PRIMARY KEY,
			recipe     TEXT NOT NULL DEFAULT '',
			chain      INTEGER NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL
		)`,
		workflowRunTable,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("room: migrate: %w", err)
		}
	}
	// Additive (H6.2b): what a worktree seat replaced ("removed" when a worker is
	// invited into a new worktree after its old one was cleaned up).
	hasPrevState, err := hasColumn(s.db, "room_workspaces", "prev_state")
	if err != nil {
		return fmt.Errorf("room: inspect prev_state migration: %w", err)
	}
	if !hasPrevState {
		if _, err := s.db.Exec(`ALTER TABLE room_workspaces ADD COLUMN prev_state TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("room: add prev_state migration: %w", err)
		}
	}
	roomHasKind, err := hasColumn(s.db, "rooms", "kind")
	if err != nil {
		return fmt.Errorf("room: inspect kind migration: %w", err)
	}
	if !roomHasKind {
		// Groups did not exist in the legacy schema, and legacy task rooms can also use room.agent sessions.
		if _, err := s.db.Exec(`ALTER TABLE rooms ADD COLUMN kind TEXT NOT NULL DEFAULT 'subagent'`); err != nil {
			return fmt.Errorf("room: add kind migration: %w", err)
		}
	}
	roomHasOrigin, err := hasColumn(s.db, "rooms", "origin")
	if err != nil {
		return fmt.Errorf("room: inspect origin migration: %w", err)
	}
	if !roomHasOrigin {
		if _, err := s.db.Exec(`ALTER TABLE rooms ADD COLUMN origin TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("room: add origin migration: %w", err)
		}
	}
	messageHasTurnID, err := hasColumn(s.db, "room_messages", "turn_id")
	if err != nil {
		return fmt.Errorf("room: inspect message turn migration: %w", err)
	}
	if !messageHasTurnID {
		if _, err := s.db.Exec(`ALTER TABLE room_messages ADD COLUMN turn_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("room: add message turn migration: %w", err)
		}
	}
	// Additive (H6.1b+c): how often a result's invite was resumed. A table made
	// before it has no such column.
	resultHasAttempt, err := hasColumn(s.db, "room_results", "attempt")
	if err != nil {
		return fmt.Errorf("room: inspect result attempt migration: %w", err)
	}
	if !resultHasAttempt {
		if _, err := s.db.Exec(`ALTER TABLE room_results ADD COLUMN attempt INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("room: add result attempt migration: %w", err)
		}
	}
	// Additive (H6.1d): whether a result reached the parent. Rows that exist when
	// the column appears count as collected (DEFAULT 1), so an update wakes no
	// chat about results of the past; rows made after it start at 0 (result.go).
	resultHasCollected, err := hasColumn(s.db, "room_results", "collected")
	if err != nil {
		return fmt.Errorf("room: inspect result collected migration: %w", err)
	}
	if !resultHasCollected {
		if _, err := s.db.Exec(`ALTER TABLE room_results ADD COLUMN collected INTEGER NOT NULL DEFAULT 1`); err != nil {
			return fmt.Errorf("room: add result collected migration: %w", err)
		}
	}
	// Additive (H6.1d fix 2): the seq of the row's result message (so the
	// client's delivery can tell whose message it is) and how often the wake
	// failed to hand the result over. collected is 0 (the wake owns it), 1
	// (reached the parent or written off) or 2 (released to the client).
	for _, col := range []string{"result_seq", "wake_tries"} {
		has, err := hasColumn(s.db, "room_results", col)
		if err != nil {
			return fmt.Errorf("room: inspect result %s migration: %w", col, err)
		}
		if !has {
			if _, err := s.db.Exec(`ALTER TABLE room_results ADD COLUMN ` + col + ` INTEGER NOT NULL DEFAULT 0`); err != nil {
				return fmt.Errorf("room: add result %s migration: %w", col, err)
			}
		}
	}
	// Additive (H7.3e-2a). An older gateway on the same database still reads and
	// writes the table; it takes delivery rows left there for ordinary messages
	// of their turn (LatestTurnMessageSeqs).
	messageHasDelivery, err := hasColumn(s.db, "room_messages", "delivery")
	if err != nil {
		return fmt.Errorf("room: inspect message delivery migration: %w", err)
	}
	if !messageHasDelivery {
		if _, err := s.db.Exec(`ALTER TABLE room_messages ADD COLUMN delivery TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("room: add message delivery migration: %w", err)
		}
	}
	return nil
}

func hasColumn(db *sql.DB, table, column string) (bool, error) {
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, kind string
		var notNull, primaryKey int
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &primaryKey); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// Close releases the database.
func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

const timeFormat = time.RFC3339Nano

// beginWrite is a transaction that reads before it writes. A write that touches
// no row takes the write lock at once, so that another writer at the same time
// waits (busy_timeout); a transaction that has read first fails with SQLITE_BUSY
// instead, without waiting, when it goes to write.
func (s *Store) beginWrite(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE rooms SET status = status WHERE 0`); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

// CreateRoom opens a new room with creatorAgentID as its first participant,
// using creatorSessionID as that agent's existing session - a room starts as
// whatever conversation the creator was already having (Amadeus#21's "oda =
// büyüyen sohbet"), not a separate thing the user has to set up. maxTurns
// and maxCostUSD must already be resolved, concrete, positive numbers.
func (s *Store) CreateRoom(ctx context.Context, id, creatorAgentID, creatorSessionID, workDir string, maxTurns int, maxCostUSD float64) (Room, error) {
	return s.CreateRoomWithKind(ctx, id, creatorAgentID, creatorSessionID, workDir, maxTurns, maxCostUSD, KindSubagent)
}

func (s *Store) CreateRoomWithKind(ctx context.Context, id, creatorAgentID, creatorSessionID, workDir string, maxTurns int, maxCostUSD float64, kind string) (Room, error) {
	return s.createRoom(ctx, id, creatorAgentID, creatorSessionID, workDir, maxTurns, maxCostUSD, kind, "")
}

// CreateRoomFrom is CreateRoom that also keeps where the room was opened from.
func (s *Store) CreateRoomFrom(ctx context.Context, origin, id, creatorAgentID, creatorSessionID, workDir string, maxTurns int, maxCostUSD float64) (Room, error) {
	return s.createRoom(ctx, id, creatorAgentID, creatorSessionID, workDir, maxTurns, maxCostUSD, KindSubagent, origin)
}

func (s *Store) createRoom(ctx context.Context, id, creatorAgentID, creatorSessionID, workDir string, maxTurns int, maxCostUSD float64, kind, origin string) (Room, error) {
	if s.db == nil {
		return Room{}, ErrClosed
	}
	if id == "" || creatorAgentID == "" || creatorSessionID == "" || workDir == "" {
		return Room{}, errors.New("room: id, creator agent id, creator session id and work_dir are required")
	}
	if maxTurns < 0 || maxCostUSD < 0 {
		return Room{}, errors.New("room: max_turns and max_cost_usd must be resolved to non-negative values before CreateRoom (0 = no cap)")
	}
	if kind != KindGroup && kind != KindSubagent {
		return Room{}, fmt.Errorf("room: unsupported kind %q", kind)
	}

	now := time.Now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Room{}, fmt.Errorf("room: create %s: %w", id, err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO rooms (id, created_by_agent_id, work_dir, status, max_turns, max_cost_usd, created_at, kind, origin)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, creatorAgentID, workDir, StatusOpen, maxTurns, maxCostUSD, now.Format(timeFormat), kind, origin,
	); err != nil {
		return Room{}, fmt.Errorf("room: create %s: %w", id, err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO room_participants (room_id, agent_id, session_id, joined_at) VALUES (?, ?, ?, ?)`,
		id, creatorAgentID, creatorSessionID, now.Format(timeFormat),
	); err != nil {
		return Room{}, fmt.Errorf("room: create %s: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return Room{}, fmt.Errorf("room: create %s: %w", id, err)
	}

	return Room{
		ID: id, Kind: kind, Origin: origin, CreatedByAgentID: creatorAgentID, WorkDir: workDir, Status: StatusOpen,
		MaxTurns: maxTurns, MaxCostUSD: maxCostUSD, CreatedAt: now,
	}, nil
}

// Invite adds a NEW participant to an open room, recording task as an
// invite-type message everyone in the room can see - it is the message the
// invited agent's first turn is built from (R3). Inviting an agent already
// present is a no-op; a departed participant explicitly rejoins as a new
// membership generation. The stored session identity survives both paths.
func (s *Store) Invite(ctx context.Context, roomID, agentID, sessionID, task string) (Participant, error) {
	return s.invite(ctx, roomID, agentID, agentID, sessionID, task, false, nil)
}

func (s *Store) InviteWithActor(ctx context.Context, roomID, actorID, agentID, sessionID, task string) (Participant, error) {
	return s.invite(ctx, roomID, actorID, agentID, sessionID, task, false, []string{agentID})
}

func (s *Store) InviteUser(ctx context.Context, roomID, agentID, sessionID string) (Participant, error) {
	return s.invite(ctx, roomID, CallerUser, agentID, sessionID, "", true, []string{agentID})
}

func (s *Store) invite(ctx context.Context, roomID, actorID, agentID, sessionID, task string, rejectExisting bool, mentions []string) (Participant, error) {
	if s.db == nil {
		return Participant{}, ErrClosed
	}
	if roomID == "" || actorID == "" || agentID == "" || sessionID == "" {
		return Participant{}, errors.New("room: room id, agent id and session id are required")
	}

	tx, err := s.beginWrite(ctx)
	if err != nil {
		return Participant{}, fmt.Errorf("room: invite %s to %s: %w", agentID, roomID, err)
	}
	defer tx.Rollback()

	status, err := roomStatus(ctx, tx, roomID)
	if err != nil {
		return Participant{}, err
	}
	if status != StatusOpen {
		return Participant{}, fmt.Errorf("%w: %s (status=%s)", ErrRoomClosed, roomID, status)
	}

	existing, found, err := participant(ctx, tx, roomID, agentID)
	if err != nil {
		return Participant{}, err
	}
	if found {
		if rejectExisting {
			return Participant{}, ErrAlreadyParticipant
		}
		newGeneration := existing.LeftAt != nil
		if !newGeneration {
			// A manual reopen starts a new invite generation even for members
			// who never left. The durable reopen event also covers a retry or
			// an explicit ReopenRoom before this invite; updating joined_at in
			// this transaction makes later duplicates harmless again.
			var reopenedAt string
			err := tx.QueryRowContext(ctx, `SELECT created_at FROM room_messages
				WHERE room_id = ? AND type = ? AND content = 'room_reopened'
				ORDER BY seq DESC LIMIT 1`, roomID, MessageTypeSystem).Scan(&reopenedAt)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return Participant{}, err
			}
			if err == nil {
				reopened, err := time.Parse(timeFormat, reopenedAt)
				if err != nil {
					return Participant{}, err
				}
				newGeneration = existing.JoinedAt.Before(reopened)
			}
		}
		if newGeneration {
			// Re-inviting is harmless: explicitly rejoin before scheduling any work.
			now := time.Now()
			if _, err := tx.ExecContext(ctx, `UPDATE room_participants SET left_at = NULL, joined_at = ? WHERE room_id = ? AND agent_id = ?`, now.Format(timeFormat), roomID, agentID); err != nil {
				return Participant{}, err
			}
			if err := appendMessage(ctx, tx, roomID, actorID, MessageTypeInvite, task, mentions, now); err != nil {
				return Participant{}, err
			}
			existing.LeftAt = nil
			existing.JoinedAt = now
			existing.Invited = true
		}
		if err := tx.Commit(); err != nil {
			return Participant{}, err
		}
		return existing, nil
	}

	now := time.Now()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO room_participants (room_id, agent_id, session_id, joined_at) VALUES (?, ?, ?, ?)`,
		roomID, agentID, sessionID, now.Format(timeFormat),
	); err != nil {
		return Participant{}, fmt.Errorf("room: invite %s to %s: %w", agentID, roomID, err)
	}
	if err := appendMessage(ctx, tx, roomID, actorID, MessageTypeInvite, task, mentions, now); err != nil {
		return Participant{}, err
	}
	if err := tx.Commit(); err != nil {
		return Participant{}, fmt.Errorf("room: invite %s to %s: %w", agentID, roomID, err)
	}
	return Participant{RoomID: roomID, AgentID: agentID, SessionID: sessionID, JoinedAt: now, Invited: true}, nil
}

// RecordInviteTask ties a visible invite task to its durable dispatch turn. The
// first membership invite is reused; later tasks append in the same format.
// Retried enqueues can repair a missing message without duplicating earlier ones.
func (s *Store) RecordInviteTask(ctx context.Context, roomID, actorID, agentID string, joinedAt time.Time, task, turnID string) error {
	if s.db == nil {
		return ErrClosed
	}
	if turnID == "" {
		return errors.New("room: invite task turn id is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Acquire the write lock before reading the key: concurrent retries must
	// observe the committed message instead of upgrading a stale read snapshot.
	if _, err := tx.ExecContext(ctx, `UPDATE rooms SET status = status WHERE id = ?`, roomID); err != nil {
		return err
	}
	rm, err := scanRoom(ctx, tx, roomID)
	if err != nil {
		return err
	}
	if rm.Status != StatusOpen {
		return fmt.Errorf("%w: %s (status=%s)", ErrRoomClosed, roomID, rm.Status)
	}
	var seq int
	err = tx.QueryRowContext(ctx, `SELECT seq FROM room_messages WHERE room_id = ? AND type = ? AND turn_id = ? LIMIT 1`, roomID, MessageTypeInvite, turnID).Scan(&seq)
	if err == nil {
		return tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	author := agentID
	var mentions []string
	if rm.Kind == KindGroup {
		author = actorID
		mentions = []string{agentID}
	}
	var originalTask string
	err = tx.QueryRowContext(ctx, `SELECT seq, content FROM room_messages
		WHERE room_id = ? AND agent_id = ? AND type = ? AND created_at = ? AND turn_id = '' LIMIT 1`,
		roomID, author, MessageTypeInvite, joinedAt.Format(timeFormat)).Scan(&seq, &originalTask)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && strings.Join(strings.Fields(originalTask), " ") == strings.Join(strings.Fields(task), " ") {
		if _, err := tx.ExecContext(ctx, `UPDATE room_messages SET turn_id = ? WHERE room_id = ? AND seq = ?`, turnID, roomID, seq); err != nil {
			return err
		}
	} else {
		seq, err := nextSeq(ctx, tx, roomID)
		if err != nil {
			return err
		}
		if err := insertMessage(ctx, tx, roomID, seq, author, MessageTypeInvite, task, mentions, turnID, time.Now()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Rejoin clears agentID's left_at in roomID - the effect of being
// @mentioned after leaving (Amadeus#21 Acceptance Criteria #9: leaving is
// not permanent). Returns ErrNotAParticipant if agentID was never invited
// into this room at all; callers (R3's dispatcher) use that distinction to
// tell "welcome back" apart from "that agent was never here" instead of
// re-deriving it themselves.
func (s *Store) Rejoin(ctx context.Context, roomID, agentID string) error {
	if s.db == nil {
		return ErrClosed
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return fmt.Errorf("room: rejoin %s in %s: %w", agentID, roomID, err)
	}
	defer tx.Rollback()

	status, err := roomStatus(ctx, tx, roomID)
	if err != nil {
		return err
	}
	if status != StatusOpen {
		return fmt.Errorf("%w: %s (status=%s)", ErrRoomClosed, roomID, status)
	}

	if _, found, err := participant(ctx, tx, roomID, agentID); err != nil {
		return err
	} else if !found {
		return ErrNotAParticipant
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE room_participants SET left_at = NULL WHERE room_id = ? AND agent_id = ?`,
		roomID, agentID,
	); err != nil {
		return fmt.Errorf("room: rejoin %s in %s: %w", agentID, roomID, err)
	}
	return tx.Commit()
}

// Leave soft-closes agentID's participation, recording summary as a
// leave-type message. When every participant has now left, the room
// automatically hard-closes with CloseReasonAllLeft in the same
// transaction - this IS the room's real "done" signal (Amadeus#21
// deliberately does not copy Grokbot's silent-completion behavior).
func (s *Store) Leave(ctx context.Context, roomID, agentID, summary string) (allLeft bool, err error) {
	if s.db == nil {
		return false, ErrClosed
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return false, fmt.Errorf("room: leave %s from %s: %w", agentID, roomID, err)
	}
	defer tx.Rollback()

	status, err := roomStatus(ctx, tx, roomID)
	if err != nil {
		return false, err
	}
	if status != StatusOpen {
		return false, fmt.Errorf("room: %s is not open (status=%s)", roomID, status)
	}
	if _, found, err := participant(ctx, tx, roomID, agentID); err != nil {
		return false, err
	} else if !found {
		return false, ErrNotAParticipant
	}

	now := time.Now()
	if _, err := tx.ExecContext(ctx,
		`UPDATE room_participants SET left_at = ? WHERE room_id = ? AND agent_id = ?`,
		now.Format(timeFormat), roomID, agentID,
	); err != nil {
		return false, fmt.Errorf("room: leave %s from %s: %w", agentID, roomID, err)
	}
	if err := appendMessage(ctx, tx, roomID, agentID, MessageTypeLeave, summary, nil, now); err != nil {
		return false, err
	}

	var stillActive int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM room_participants WHERE room_id = ? AND left_at IS NULL`,
		roomID,
	).Scan(&stillActive); err != nil {
		return false, fmt.Errorf("room: leave %s from %s: %w", agentID, roomID, err)
	}

	if stillActive == 0 {
		if err := closeRoom(ctx, tx, roomID, CloseReasonAllLeft, "", "system", now); err != nil {
			return false, err
		}
		allLeft = true
	}
	// A worker that leaves gives its in-progress tasks back (shared board only).
	released, err := s.releaseIfShared(ctx, tx, roomID, agentID, time.Time{})
	if err != nil {
		return false, err
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("room: leave %s from %s: %w", agentID, roomID, err)
	}
	s.afterRelease(ctx, released)
	if allLeft {
		return true, s.notifyClosed(ctx, roomID, now)
	}
	return false, nil
}

// ReleaseParticipant is Leave for a worker whose room may have been closed
// while it ran: in an open room it is Leave; in a closed one it only marks the
// participant as left (no message, no room change), so that a room reopened
// later does not find a worker that is long gone still seated.
func (s *Store) ReleaseParticipant(ctx context.Context, roomID, agentID, summary string) error {
	if s.db == nil {
		return ErrClosed
	}
	if _, err := s.Leave(ctx, roomID, agentID, summary); err == nil || errors.Is(err, ErrNotAParticipant) {
		return nil
	} else if rm, getErr := s.Get(ctx, roomID); getErr != nil || rm.Status == StatusOpen {
		return err
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return fmt.Errorf("room: release %s from %s: %w", agentID, roomID, err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`UPDATE room_participants SET left_at = ? WHERE room_id = ? AND agent_id = ? AND left_at IS NULL`,
		time.Now().Format(timeFormat), roomID, agentID,
	); err != nil {
		return fmt.Errorf("room: release %s from %s: %w", agentID, roomID, err)
	}
	return tx.Commit()
}

// CloseRoom hard-closes roomID with CloseReasonManual, recording summary as
// the room_closed message's content (falls back to "manual" if summary is
// empty). callerID must be either the room's creator agent_id or CallerUser -
// anyone else is rejected with ErrNotRoomOwner (Amadeus#21 Acceptance
// Criteria #4). Closing an already-closed room is a no-op success, not an
// error - two independent callers racing to close the same finished room is
// not a failure either one needs to see (summary is ignored in that case:
// the room already recorded whatever closed it first).
func (s *Store) CloseRoom(ctx context.Context, roomID, callerID, summary string) error {
	if s.db == nil {
		return ErrClosed
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return fmt.Errorf("room: close %s: %w", roomID, err)
	}
	defer tx.Rollback()

	rm, err := scanRoom(ctx, tx, roomID)
	if err != nil {
		return err
	}
	if rm.Status != StatusOpen {
		if err := tx.Commit(); err != nil {
			return err
		}
		return s.notifyClosed(ctx, roomID, *rm.ClosedAt) // retry cleanup after an earlier failure
	}
	if callerID != rm.CreatedByAgentID && callerID != CallerUser {
		return ErrNotRoomOwner
	}

	now := time.Now()
	if err := closeRoom(ctx, tx, roomID, CloseReasonManual, summary, callerID, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return s.notifyClosed(ctx, roomID, now)
}

// ReopenRoom makes a manually closed sub-agent room take turns again. The
// owner invites an agent into the room it already works in; refusing that only
// because the user once closed the room strands the conversation. Group rooms,
// budget-exhausted rooms and deleted rooms stay terminal. It reports whether
// the room was actually reopened.
func (s *Store) ReopenRoom(ctx context.Context, roomID, callerID string) (bool, error) {
	if s.db == nil {
		return false, ErrClosed
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return false, fmt.Errorf("room: reopen %s: %w", roomID, err)
	}
	defer tx.Rollback()

	var createdBy, status, reason, kind string
	if err := tx.QueryRowContext(ctx,
		`SELECT created_by_agent_id, status, close_reason, kind FROM rooms WHERE id = ?`, roomID,
	).Scan(&createdBy, &status, &reason, &kind); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrRoomNotFound
		}
		return false, fmt.Errorf("room: reopen %s: %w", roomID, err)
	}
	if status == StatusOpen {
		return false, tx.Commit()
	}
	if kind != KindSubagent || status != StatusHardClosed || reason != CloseReasonManual {
		return false, nil
	}
	if callerID != createdBy && callerID != CallerUser {
		return false, ErrNotRoomOwner
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE rooms SET status = ?, close_reason = '', closed_at = NULL WHERE id = ?`, StatusOpen, roomID,
	); err != nil {
		return false, fmt.Errorf("room: reopen %s: %w", roomID, err)
	}
	if err := appendMessage(ctx, tx, roomID, callerID, MessageTypeSystem, "room_reopened", nil, time.Now()); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// DeleteRoom permanently removes a terminal room's transcript while retaining
// a content-free tombstone. The participant session IDs are needed to
// distinguish a deleted room from a session that has never joined one: a
// still-running InviteAgent must fail against the terminal room, never open
// a replacement conversation that reappears in the user's list. Open rooms
// must be closed by their owner or the user first, so in-flight turns retain
// their room while reporting their outcome.
func (s *Store) DeleteRoom(ctx context.Context, roomID string) error {
	if s.db == nil {
		return ErrClosed
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return fmt.Errorf("room: delete %s: %w", roomID, err)
	}
	defer tx.Rollback()

	rm, err := scanRoom(ctx, tx, roomID)
	if err != nil {
		return err
	}
	if rm.Status == StatusDeleted {
		return ErrRoomNotFound
	}
	if rm.Status == StatusOpen {
		return ErrRoomStillOpen
	}
	// Bilinen sınır (issue #32): terminal bir odanın taskrunner tarafından
	// henüz görev sonucuna (done/error) çevrilmemiş olma ihtimali var - bu
	// dar pencerede silme, ilgili loop görevini kalıcı olarak "running"
	// bırakabilir. Gerçek düzeltim internal/taskrunner/loop.go'ya dokunmayı
	// gerektiriyor, bu fonksiyonun kapsamı dışında.
	if _, err := tx.ExecContext(ctx, `DELETE FROM room_messages WHERE room_id = ?`, roomID); err != nil {
		return fmt.Errorf("room: delete %s messages: %w", roomID, err)
	}
	// A result is transcript content too (H6.1a); the tombstone keeps none of it.
	if _, err := tx.ExecContext(ctx, `DELETE FROM room_results WHERE room_id = ?`, roomID); err != nil {
		return fmt.Errorf("room: delete %s results: %w", roomID, err)
	}
	// The owner's recorded approval mode exists only for this room's
	// inheritance (session_mode.go); a deleted room must not keep a full_auto
	// behind. Absence means "no inheritance", and the owner's next chat turn
	// records its mode again.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM session_approval_modes WHERE session_id IN (
			SELECT p.session_id FROM rooms r
			JOIN room_participants p ON p.room_id = r.id AND p.agent_id = r.created_by_agent_id
			WHERE r.id = ?)`, roomID); err != nil {
		return fmt.Errorf("room: delete %s approval mode: %w", roomID, err)
	}
	result, err := tx.ExecContext(ctx, `UPDATE rooms SET status = ?, close_reason = '' WHERE id = ?`, StatusDeleted, roomID)
	if err != nil {
		return fmt.Errorf("room: delete %s: %w", roomID, err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("room: delete %s: %w", roomID, err)
	}
	if deleted == 0 {
		return ErrRoomNotFound
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("room: delete %s: %w", roomID, err)
	}
	return s.notifyClosed(ctx, roomID, *rm.ClosedAt)
}

// RecordTurnUsage attributes one completed turn to roomID's running totals
// and closes the room with CloseReasonBudgetExceeded, in the SAME
// transaction, if the new totals REACH OR CROSS either limit (>=, not just
// >) - Amadeus#21 Acceptance Criteria #5 and #11. MaxTurns/MaxCostUSD are
// caps on what runs, not a threshold measured after the fact: the Nth turn
// is the last one a room of max_turns=N gets. A turn that is already
// running is never interrupted - the limit only decides whether the NEXT
// turn is allowed to start (R3 checks Room.Status before enqueueing), since
// a call's real cost cannot be known before it happens.
func (s *Store) RecordTurnUsage(ctx context.Context, roomID string, costUSD *float64) (Room, error) {
	if s.db == nil {
		return Room{}, ErrClosed
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Room{}, fmt.Errorf("room: record turn usage %s: %w", roomID, err)
	}
	defer tx.Rollback()

	cost := 0.0
	if costUSD != nil {
		cost = *costUSD
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE rooms SET total_turns = total_turns + 1, total_cost_usd = total_cost_usd + ? WHERE id = ?`,
		cost, roomID,
	); err != nil {
		return Room{}, fmt.Errorf("room: record turn usage %s: %w", roomID, err)
	}

	rm, err := scanRoom(ctx, tx, roomID)
	if err != nil {
		return Room{}, err
	}

	// A zero cap is "no cap", not "already reached".
	turnsReached := rm.MaxTurns > 0 && rm.TotalTurns >= rm.MaxTurns
	costReached := rm.MaxCostUSD > 0 && rm.TotalCostUSD >= rm.MaxCostUSD
	if rm.Status == StatusOpen && (turnsReached || costReached) {
		if err := closeRoom(ctx, tx, roomID, CloseReasonBudgetExceeded, "", "system", time.Now()); err != nil {
			return Room{}, err
		}
		rm, err = scanRoom(ctx, tx, roomID)
		if err != nil {
			return Room{}, err
		}
	}

	if err := tx.Commit(); err != nil {
		return Room{}, fmt.Errorf("room: record turn usage %s: %w", roomID, err)
	}
	if rm.Status != StatusOpen {
		if err := s.notifyClosed(ctx, roomID, *rm.ClosedAt); err != nil {
			return rm, err
		}
	}
	return rm, nil
}

// Post appends a chat message to roomID's transcript and returns it with
// its assigned sequence number. Mentions is stored verbatim - parsing
// content with ParseMentions is the caller's job (the SendMessage tool,
// R2), so Post itself has no opinion on mention syntax.
func (s *Store) Post(ctx context.Context, roomID, agentID, content string, mentions []string) (Message, error) {
	return s.PostTurn(ctx, roomID, agentID, content, mentions, "")
}

func (s *Store) PostTurn(ctx context.Context, roomID, agentID, content string, mentions []string, turnID string) (Message, error) {
	if s.db == nil {
		return Message{}, ErrClosed
	}
	if roomID == "" || agentID == "" {
		return Message{}, errors.New("room: room id and agent id are required")
	}

	tx, err := s.beginWrite(ctx)
	if err != nil {
		return Message{}, fmt.Errorf("room: post to %s: %w", roomID, err)
	}
	defer tx.Rollback()

	status, err := roomStatus(ctx, tx, roomID)
	if err != nil {
		return Message{}, err
	}
	if status != StatusOpen {
		return Message{}, fmt.Errorf("room: %s is not open (status=%s)", roomID, status)
	}

	// A rejected message must not revive anyone, including a close-vs-post race.
	// Keep membership changes and the message in the same room transaction.
	for _, mentioned := range mentions {
		if _, err := tx.ExecContext(ctx, `UPDATE room_participants SET left_at = NULL WHERE room_id = ? AND agent_id = ?`, roomID, mentioned); err != nil {
			return Message{}, err
		}
	}

	now := time.Now()
	seq, err := nextSeq(ctx, tx, roomID)
	if err != nil {
		return Message{}, err
	}
	if err := insertMessage(ctx, tx, roomID, seq, agentID, MessageTypeMessage, content, mentions, turnID, now); err != nil {
		return Message{}, err
	}
	if err := tx.Commit(); err != nil {
		return Message{}, fmt.Errorf("room: post to %s: %w", roomID, err)
	}
	return Message{RoomID: roomID, Seq: seq, AgentID: agentID, Type: MessageTypeMessage, Content: content, Mentions: mentions, TurnID: turnID, CreatedAt: now}, nil
}

func (s *Store) SystemMessage(ctx context.Context, roomID, actorID, content string) (Message, error) {
	if s.db == nil {
		return Message{}, ErrClosed
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return Message{}, fmt.Errorf("room: append system message: %w", err)
	}
	defer tx.Rollback()
	status, err := roomStatus(ctx, tx, roomID)
	if err != nil {
		return Message{}, err
	}
	if status == StatusDeleted {
		return Message{}, ErrRoomNotFound
	}
	now := time.Now()
	seq, err := nextSeq(ctx, tx, roomID)
	if err != nil {
		return Message{}, err
	}
	if err := insertMessage(ctx, tx, roomID, seq, actorID, MessageTypeSystem, content, nil, "", now); err != nil {
		return Message{}, err
	}
	if err := tx.Commit(); err != nil {
		return Message{}, fmt.Errorf("room: append system message: %w", err)
	}
	return Message{RoomID: roomID, Seq: seq, AgentID: actorID, Type: MessageTypeSystem, Content: content, CreatedAt: now}, nil
}

// AddMessageMentions records additional delivery targets after a responder
// selector has inspected the already-persisted message.
func (s *Store) AddMessageMentions(ctx context.Context, roomID string, seq int, mentions []string) error {
	if s.db == nil {
		return ErrClosed
	}
	if len(mentions) == 0 {
		return nil
	}
	tx, err := s.beginWrite(ctx)
	if err != nil {
		return fmt.Errorf("room: add mentions to %s/%d: %w", roomID, seq, err)
	}
	defer tx.Rollback()

	var mentionsJSON string
	err = tx.QueryRowContext(ctx,
		`SELECT mentions FROM room_messages WHERE room_id = ? AND seq = ? AND type = ?`,
		roomID, seq, MessageTypeMessage,
	).Scan(&mentionsJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("room: message %s/%d not found", roomID, seq)
	}
	if err != nil {
		return fmt.Errorf("room: read mentions for %s/%d: %w", roomID, seq, err)
	}
	var existing []string
	if err := json.Unmarshal([]byte(mentionsJSON), &existing); err != nil {
		return fmt.Errorf("room: decode mentions for %s/%d: %w", roomID, seq, err)
	}
	seen := make(map[string]bool, len(existing)+len(mentions))
	for _, mention := range existing {
		seen[mention] = true
	}
	for _, mention := range mentions {
		if !seen[mention] {
			existing = append(existing, mention)
			seen[mention] = true
		}
	}
	updatedJSON, err := json.Marshal(existing)
	if err != nil {
		return fmt.Errorf("room: encode mentions for %s/%d: %w", roomID, seq, err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE room_messages SET mentions = ? WHERE room_id = ? AND seq = ? AND type = ?`,
		string(updatedJSON), roomID, seq, MessageTypeMessage,
	); err != nil {
		return fmt.Errorf("room: update mentions for %s/%d: %w", roomID, seq, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("room: add mentions to %s/%d: %w", roomID, seq, err)
	}
	return nil
}

// RoomForSession looks up which room, if any, sessionID belongs to - how a
// tool bound to one session (R2's InviteAgent/SendMessage/LeaveRoom/
// CloseRoom, constructed with a fixed agent+session the same way NewBash is
// constructed with a fixed Workdir) finds out whether it is already inside a
// room or needs to start one. found is false, not an error, for a session
// that simply is not part of any room yet - an ordinary 1:1 chat.
func (s *Store) RoomForSession(ctx context.Context, sessionID string) (roomID string, found bool, err error) {
	if s.db == nil {
		return "", false, ErrClosed
	}
	err = s.db.QueryRowContext(ctx,
		`SELECT room_id FROM room_participants WHERE session_id = ?`, sessionID,
	).Scan(&roomID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("room: room for session %s: %w", sessionID, err)
	}
	return roomID, true, nil
}

// Get returns roomID's current state.
func (s *Store) Get(ctx context.Context, roomID string) (Room, error) {
	if s.db == nil {
		return Room{}, ErrClosed
	}
	rm, err := scanRoom(ctx, s.db, roomID)
	if err != nil {
		return Room{}, err
	}
	if rm.Status == StatusDeleted {
		return Room{}, ErrRoomNotFound
	}
	return rm, nil
}

// ListRooms returns every room, most recently created first - the dashboard
// sidebar's own discovery mechanism (R6a): unlike a single session, a room's
// id is never chosen by the user (it comes from whichever agent's
// InviteAgent first opened it), so there was previously no way to find one
// at all short of already knowing its id. limit <= 0 returns everything.
func (s *Store) ListRooms(ctx context.Context, limit int) ([]Room, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	q := `SELECT id, created_by_agent_id, work_dir, status, close_reason, max_turns, max_cost_usd,
	             total_turns, total_cost_usd, created_at, closed_at, kind, origin,
	             COALESCE((SELECT content FROM room_messages WHERE room_id = rooms.id AND agent_id = 'user'
	                       AND type = 'message' ORDER BY seq LIMIT 1), '')
	      FROM rooms WHERE status != ? ORDER BY created_at DESC`
	args := []any{StatusDeleted}
	if limit > 0 {
		q += " LIMIT ?"
		args = append(args, limit)
	}

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("room: list: %w", err)
	}
	defer rows.Close()

	var out []Room
	for rows.Next() {
		r, err := scanRoomRow(rows)
		if err != nil {
			return nil, fmt.Errorf("room: list: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Participants returns roomID's membership, in join order.
func (s *Store) Participants(ctx context.Context, roomID string) ([]Participant, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT room_id, agent_id, session_id, joined_at, left_at
		 FROM room_participants WHERE room_id = ? ORDER BY joined_at`,
		roomID,
	)
	if err != nil {
		return nil, fmt.Errorf("room: participants %s: %w", roomID, err)
	}
	defer rows.Close()

	var out []Participant
	for rows.Next() {
		p, err := scanParticipant(rows)
		if err != nil {
			return nil, fmt.Errorf("room: participants %s: %w", roomID, err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Messages returns roomID's transcript in order, starting after afterSeq (0
// for the whole thing). limit <= 0 returns everything from afterSeq on -
// the dashboard's live polling (R6) is expected to keep afterSeq at its own
// last-seen cursor, the same convention GET /v1/harness/events already uses.
func (s *Store) Messages(ctx context.Context, roomID string, afterSeq, limit int) ([]Message, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	q := `SELECT room_id, seq, agent_id, type, content, mentions, created_at, turn_id, delivery
	      FROM room_messages WHERE room_id = ? AND seq > ? ORDER BY seq`
	args := []any{roomID, afterSeq}
	if limit > 0 {
		q += " LIMIT ?"
		args = append(args, limit)
	}

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("room: messages %s: %w", roomID, err)
	}
	defer rows.Close()

	var out []Message
	for rows.Next() {
		var delivery string
		m, err := scanMessage(rows, &delivery)
		if err != nil {
			return nil, fmt.Errorf("room: messages %s: %w", roomID, err)
		}
		if delivery != "" {
			m.Delivery = json.RawMessage(delivery)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// LatestTurnMessageSeqs returns the greatest room sequence for each agent/turn
// pair represented by refs. It looks across the full transcript so callers can
// keep turn-level metadata on the final message even when a page splits a turn.
// A delivery is no such message: it takes none of that metadata.
func (s *Store) LatestTurnMessageSeqs(ctx context.Context, roomID string, refs []TurnMessageRef) (map[TurnMessageRef]int, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	latest := make(map[TurnMessageRef]int)
	turnIDs := uniqueTurnIDs(refs)
	if len(turnIDs) == 0 {
		return latest, nil
	}

	placeholders := strings.TrimRight(strings.Repeat("?,", len(turnIDs)), ",")
	args := make([]any, 0, len(turnIDs)+1)
	args = append(args, roomID)
	for _, turnID := range turnIDs {
		args = append(args, turnID)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT agent_id, turn_id, MAX(seq) FROM room_messages
		 WHERE room_id = ? AND turn_id IN (`+placeholders+`) AND type NOT IN `+deliveryMessageTypes+`
		 GROUP BY agent_id, turn_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("room: latest turn messages %s: %w", roomID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var ref TurnMessageRef
		var seq int
		if err := rows.Scan(&ref.AgentID, &ref.TurnID, &seq); err != nil {
			return nil, fmt.Errorf("room: latest turn messages %s: %w", roomID, err)
		}
		latest[ref] = seq
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("room: latest turn messages %s: %w", roomID, err)
	}
	return latest, nil
}

func uniqueTurnIDs(refs []TurnMessageRef) []string {
	turnIDs := make([]string, 0, len(refs))
	seen := make(map[string]struct{}, len(refs))
	for _, ref := range refs {
		if ref.AgentID == "" || ref.TurnID == "" {
			continue
		}
		if _, exists := seen[ref.TurnID]; exists {
			continue
		}
		seen[ref.TurnID] = struct{}{}
		turnIDs = append(turnIDs, ref.TurnID)
	}
	return turnIDs
}

// RecentMessages returns the newest participant/user-authored messages and
// task-bearing invites in chronological order.
func (s *Store) RecentMessages(ctx context.Context, roomID string, limit int) ([]Message, error) {
	return s.recentMessages(ctx, roomID, 0, limit, false)
}

// RecentMessagesAfter returns the newest authored messages and task-bearing
// invites after afterSeq in chronological order.
func (s *Store) RecentMessagesAfter(ctx context.Context, roomID string, afterSeq, limit int) ([]Message, error) {
	return s.recentMessages(ctx, roomID, afterSeq, limit, true)
}

func (s *Store) recentMessages(ctx context.Context, roomID string, afterSeq, limit int, after bool) ([]Message, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	if limit <= 0 {
		return []Message{}, nil
	}
	query := `SELECT room_id, seq, agent_id, type, content, mentions, created_at, turn_id
		FROM room_messages WHERE room_id = ? AND (type = ? OR (type = ? AND content != ''))`
	args := []any{roomID, MessageTypeMessage, MessageTypeInvite}
	if after {
		query += ` AND seq > ?`
		args = append(args, afterSeq)
	}
	query += ` ORDER BY seq DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("room: recent messages %s: %w", roomID, err)
	}
	defer rows.Close()

	var out []Message
	for rows.Next() {
		message, err := scanMessage(rows)
		if err != nil {
			return nil, fmt.Errorf("room: recent messages %s: %w", roomID, err)
		}
		out = append(out, message)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("room: recent messages %s: %w", roomID, err)
	}
	for left, right := 0, len(out)-1; left < right; left, right = left+1, right-1 {
		out[left], out[right] = out[right], out[left]
	}
	return out, nil
}

// GroupHistoryStartSeq returns the larger of an agent's join invite sequence
// and their latest authored message before beforeSeq. Invite sequence is
// derived from the participant's joined_at timestamp, so no cursor migration
// is needed for existing rooms.
func (s *Store) GroupHistoryStartSeq(ctx context.Context, roomID, agentID string, beforeSeq int) (int, error) {
	if s.db == nil {
		return 0, ErrClosed
	}
	if beforeSeq <= 0 {
		return 0, errors.New("room: group history requires a positive trigger sequence")
	}
	var joinedAt string
	err := s.db.QueryRowContext(ctx,
		`SELECT joined_at FROM room_participants WHERE room_id = ? AND agent_id = ?`, roomID, agentID,
	).Scan(&joinedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotAParticipant
	}
	if err != nil {
		return 0, fmt.Errorf("room: history start for %s in %s: %w", agentID, roomID, err)
	}
	joinSeq, err := s.participantInviteSeq(ctx, roomID, agentID, joinedAt)
	if err != nil {
		return 0, err
	}
	var lastMessageSeq int
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM room_messages
		WHERE room_id = ? AND agent_id = ? AND seq < ?
		AND (type = ? OR (type = ? AND content != ''))`,
		roomID, agentID, beforeSeq, MessageTypeMessage, MessageTypeInvite,
	).Scan(&lastMessageSeq)
	if err != nil {
		return 0, fmt.Errorf("room: latest authored message for %s in %s: %w", agentID, roomID, err)
	}
	if lastMessageSeq > joinSeq {
		return lastMessageSeq, nil
	}
	return joinSeq, nil
}

func (s *Store) participantInviteSeq(ctx context.Context, roomID, agentID, joinedAt string) (int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT room_id, seq, agent_id, type, content, mentions, created_at, turn_id
		FROM room_messages WHERE room_id = ? AND type = ? AND created_at = ? ORDER BY seq DESC`,
		roomID, MessageTypeInvite, joinedAt)
	if err != nil {
		return 0, fmt.Errorf("room: join invite for %s in %s: %w", agentID, roomID, err)
	}
	defer rows.Close()
	var inviteSeq int
	for rows.Next() {
		message, err := scanMessage(rows)
		if err != nil {
			return 0, fmt.Errorf("room: join invite for %s in %s: %w", agentID, roomID, err)
		}
		for _, invitee := range message.Mentions {
			if invitee == agentID && message.Seq > inviteSeq {
				inviteSeq = message.Seq
				break
			}
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("room: join invite for %s in %s: %w", agentID, roomID, err)
	}
	return inviteSeq, nil
}

// FormatGroupHistory formats chronological message rows within the shared
// group prompt budget. excludedSeq is already present in the dispatch prompt.
func FormatGroupHistory(messages []Message, excludedSeq int) string {
	filtered := make([]Message, 0, len(messages))
	for _, message := range messages {
		if message.Seq == excludedSeq || !isGroupHistoryMessage(message) {
			continue
		}
		filtered = append(filtered, message)
	}
	truncated := len(filtered) > GroupHistoryMaxMessages
	if truncated {
		filtered = filtered[len(filtered)-GroupHistoryMaxMessages:]
	}
	if len(filtered) == 0 {
		return ""
	}

	const truncationNote = "(Önceki mesajların bir kısmı bağlam sınırında gösterilmiyor.)"
	contentBudget := GroupHistoryMaxRunes - utf8.RuneCountInString(truncationNote) - 1
	var newestFirst []string
	usedRunes := 0
	for index := len(filtered) - 1; index >= 0; index-- {
		line := groupHistoryLine(filtered[index])
		separatorRunes := 0
		if len(newestFirst) > 0 {
			separatorRunes = 1
		}
		lineRunes := utf8.RuneCountInString(line)
		if usedRunes+separatorRunes+lineRunes <= contentBudget {
			newestFirst = append(newestFirst, line)
			usedRunes += separatorRunes + lineRunes
			continue
		}
		truncated = true
		if len(newestFirst) == 0 {
			remaining := contentBudget - separatorRunes
			if remaining > 0 {
				newestFirst = append(newestFirst, truncateGroupHistoryLine(filtered[index], remaining))
			}
		}
		break
	}
	for left, right := 0, len(newestFirst)-1; left < right; left, right = left+1, right-1 {
		newestFirst[left], newestFirst[right] = newestFirst[right], newestFirst[left]
	}
	history := strings.Join(newestFirst, "\n")
	if truncated {
		history = truncationNote + "\n" + history
	}
	return history
}

func isGroupHistoryMessage(message Message) bool {
	return message.Type == MessageTypeMessage || (message.Type == MessageTypeInvite && message.Content != "")
}

func groupHistoryLine(message Message) string {
	content := strings.ReplaceAll(message.Content, "\n", "\n  ")
	return groupHistoryPrefix(message) + content
}

func truncateGroupHistoryLine(message Message, maxRunes int) string {
	const marker = "…[başlangıç kırpıldı] "
	prefix := groupHistoryPrefix(message)
	markerRunes := []rune(marker)
	prefixRunes := []rune(prefix)
	contentRunes := []rune(strings.ReplaceAll(message.Content, "\n", "\n  "))
	available := maxRunes - len(prefixRunes) - len(markerRunes)
	if available <= 0 {
		return string(contentRunes[max(0, len(contentRunes)-maxRunes):])
	}
	if available > len(contentRunes) {
		available = len(contentRunes)
	}
	return prefix + marker + string(contentRunes[len(contentRunes)-available:])
}

func groupHistoryPrefix(message Message) string {
	if message.Type == MessageTypeInvite {
		targets := strings.Join(message.Mentions, ", ")
		if targets == "" {
			targets = "bir ajanı"
			return fmt.Sprintf("%s, %s davet etti: ", message.AgentID, targets)
		}
		return fmt.Sprintf("%s, %s'yi davet etti: ", message.AgentID, targets)
	}
	return fmt.Sprintf("[%s] ", message.AgentID)
}

const deliverableRoomMessageFilter = `m.room_id = ? AND m.type IN (?, ?) AND (
			(m.agent_id <> ? AND EXISTS (
				SELECT 1 FROM room_participants AS p
				WHERE p.room_id = m.room_id AND p.agent_id = m.agent_id
			))
			OR (m.agent_id = ? AND EXISTS (
				SELECT 1 FROM json_each(m.mentions) AS target WHERE target.value = ?
			))
		)`

func deliverableRoomMessageArgs(roomID, rootAgentID string) []any {
	return []any{roomID, MessageTypeMessage, MessageTypeResult, rootAgentID, CallerUser, rootAgentID}
}

// ParticipantMessages returns chat messages from room participants, plus
// dashboard user messages that target the room's root agent. System, invite,
// leave, unrelated user messages, and root-authored messages are excluded.
func (s *Store) ParticipantMessages(ctx context.Context, roomID string, afterSeq int, excludedAgentID string, limit int) ([]Message, error) {
	return s.ParticipantMessagesFiltered(ctx, roomID, afterSeq, excludedAgentID, limit, false)
}

// ParticipantMessagesFiltered is ParticipantMessages with the structured
// result messages sorted by who owns them (H6.1d). A result message whose row
// reached the parent (collected = 1) is never delivered. With wakeOwns (the
// result wake is on) the others are delivered only once the wake released them
// (collected = 2); without it every other one is delivered as before.
func (s *Store) ParticipantMessagesFiltered(ctx context.Context, roomID string, afterSeq int, excludedAgentID string, limit int, wakeOwns bool) ([]Message, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	q := `SELECT m.room_id, m.seq, m.agent_id, m.type, m.content, m.mentions, m.created_at, m.turn_id
	      FROM room_messages AS m
	      WHERE ` + deliverableRoomMessageFilter + ` AND m.seq > ?`
	owner := `SELECT 1 FROM room_results r WHERE r.room_id = m.room_id AND r.result_seq = m.seq AND r.collected = `
	if wakeOwns {
		q += ` AND (m.type <> ? OR EXISTS (` + owner + `2))`
	} else {
		q += ` AND (m.type <> ? OR NOT EXISTS (` + owner + `1))`
	}
	q += ` ORDER BY m.seq`
	// Hidden agents are left out here, not in SQL (a real agent may share a
	// search worker's id shape), so a limited read pages until it is full.
	var out []Message
	cursor := afterSeq
	for {
		args := append(deliverableRoomMessageArgs(roomID, excludedAgentID), cursor, MessageTypeResult)
		query := q
		want := limit - len(out)
		if limit > 0 {
			query += ` LIMIT ?`
			args = append(args, want)
		}
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("room: participant messages %s: %w", roomID, err)
		}
		fetched := 0
		for rows.Next() {
			message, err := scanMessage(rows)
			if err != nil {
				rows.Close()
				return nil, fmt.Errorf("room: participant messages %s: %w", roomID, err)
			}
			fetched++
			cursor = message.Seq
			if !s.AgentHidden(message.AgentID) {
				out = append(out, message)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		if limit <= 0 || len(out) >= limit || fetched < want {
			return out, nil
		}
	}
}

// MaxDeliverableSeq returns the highest sequence that ParticipantMessages
// can deliver to the root agent without loading the transcript into memory.
func (s *Store) MaxDeliverableSeq(ctx context.Context, roomID, rootAgentID string) (int, error) {
	if s.db == nil {
		return 0, ErrClosed
	}
	// Newest first: the first message of an agent that is not hidden is the
	// answer (hidden agents are decided in Go, see ParticipantMessagesFiltered).
	rows, err := s.db.QueryContext(ctx,
		`SELECT m.seq, m.agent_id FROM room_messages AS m WHERE `+deliverableRoomMessageFilter+` ORDER BY m.seq DESC`,
		deliverableRoomMessageArgs(roomID, rootAgentID)...,
	)
	if err != nil {
		return 0, fmt.Errorf("room: max deliverable seq %s: %w", roomID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var seq int
		var agentID string
		if err := rows.Scan(&seq, &agentID); err != nil {
			return 0, fmt.Errorf("room: max deliverable seq %s: %w", roomID, err)
		}
		if !s.AgentHidden(agentID) {
			return seq, nil
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("room: max deliverable seq %s: %w", roomID, err)
	}
	return 0, nil
}

const agentSummariesQuery = `WITH agent_message_seqs AS (
			SELECT agent_id,
			       MIN(CASE WHEN type = ? THEN seq END) AS first_invite_seq,
			       MAX(CASE WHEN type = ? THEN seq END) AS last_message_seq,
			       MAX(seq) AS last_activity_seq
			FROM room_messages
			WHERE room_id = ?
			GROUP BY agent_id
		)
		SELECT summaries.agent_id,
		       COALESCE(first_invite.content, ''),
		       COALESCE(last_message.content, ''),
		       last_message.created_at,
		       last_activity.created_at
		FROM agent_message_seqs AS summaries
		LEFT JOIN room_messages AS first_invite
		       ON first_invite.room_id = ? AND first_invite.seq = summaries.first_invite_seq
		LEFT JOIN room_messages AS last_message
		       ON last_message.room_id = ? AND last_message.seq = summaries.last_message_seq
		LEFT JOIN room_messages AS last_activity
		       ON last_activity.room_id = ? AND last_activity.seq = summaries.last_activity_seq`

// AgentSummaries returns the first invite task, last chat message, and latest
// room activity for each agent with a message in roomID. The room_id/seq
// primary key keeps the aggregate and selected-row lookups within this room.
func (s *Store) AgentSummaries(ctx context.Context, roomID string) (map[string]AgentSummary, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	rows, err := s.db.QueryContext(ctx, agentSummariesQuery,
		MessageTypeInvite, MessageTypeMessage, roomID, roomID, roomID, roomID,
	)
	if err != nil {
		return nil, fmt.Errorf("room: agent summaries %s: %w", roomID, err)
	}
	defer rows.Close()
	return scanAgentSummaries(rows, roomID)
}

func scanAgentSummaries(rows *sql.Rows, roomID string) (map[string]AgentSummary, error) {
	summaries := make(map[string]AgentSummary)
	for rows.Next() {
		var agentID, task, lastMessage string
		var lastMessageAtRaw, lastActivityAtRaw sql.NullString
		if err := rows.Scan(&agentID, &task, &lastMessage, &lastMessageAtRaw, &lastActivityAtRaw); err != nil {
			return nil, fmt.Errorf("room: agent summaries %s: %w", roomID, err)
		}
		lastMessageAt, err := parseSummaryTime(lastMessageAtRaw)
		if err != nil {
			return nil, fmt.Errorf("room: agent summaries %s: parse last message time: %w", roomID, err)
		}
		lastActivityAt, err := parseSummaryTime(lastActivityAtRaw)
		if err != nil {
			return nil, fmt.Errorf("room: agent summaries %s: parse last activity time: %w", roomID, err)
		}
		summary := AgentSummary{Task: task, LastMessage: lastMessage}
		summary.LastMessageAt = lastMessageAt
		summary.LastActivityAt = lastActivityAt
		summaries[agentID] = summary
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("room: agent summaries %s: %w", roomID, err)
	}
	return summaries, nil
}

func parseSummaryTime(value sql.NullString) (time.Time, error) {
	if !value.Valid {
		return time.Time{}, nil
	}
	return time.Parse(timeFormat, value.String)
}

// LastMessage returns the room's most recent message (by seq) - the room
// equivalent of Amadeus#8's single-agent orchestrateResponse.LastOutput,
// used by GET /v1/rooms/{room_id} so a caller polling a room (task-poller.js's
// own R5b migration) has something to report back as the task's output even
// though a room has no single "the" output the way one agent's job did.
// found is false for a brand new room with no messages yet.
//
// A delivery without text (a file, a page) is passed over: it would empty the
// preview. Its sender and time are passed over with it, so that the three name
// one message.
func (s *Store) LastMessage(ctx context.Context, roomID string) (msg Message, found bool, err error) {
	if s.db == nil {
		return Message{}, false, ErrClosed
	}
	row := s.db.QueryRowContext(ctx, `SELECT room_id, seq, agent_id, type, content, mentions, created_at, turn_id
	      FROM room_messages WHERE room_id = ? AND NOT (content = '' AND type IN `+deliveryMessageTypes+`)
	      ORDER BY seq DESC LIMIT 1`, roomID)
	msg, err = scanMessage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, false, nil
	}
	if err != nil {
		return Message{}, false, fmt.Errorf("room: last message %s: %w", roomID, err)
	}
	return msg, true, nil
}

// --- internal helpers, all operating within an already-open transaction ---

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func roomStatus(ctx context.Context, q querier, roomID string) (string, error) {
	var status string
	if err := q.QueryRowContext(ctx, `SELECT status FROM rooms WHERE id = ?`, roomID).Scan(&status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrRoomNotFound
		}
		return "", fmt.Errorf("room: %s: %w", roomID, err)
	}
	return status, nil
}

func participant(ctx context.Context, q querier, roomID, agentID string) (Participant, bool, error) {
	var sessionID, joinedAt string
	var leftAt sql.NullString
	err := q.QueryRowContext(ctx,
		`SELECT session_id, joined_at, left_at FROM room_participants WHERE room_id = ? AND agent_id = ?`,
		roomID, agentID,
	).Scan(&sessionID, &joinedAt, &leftAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Participant{}, false, nil
	}
	if err != nil {
		return Participant{}, false, fmt.Errorf("room: participant %s in %s: %w", agentID, roomID, err)
	}
	p := Participant{RoomID: roomID, AgentID: agentID, SessionID: sessionID}
	p.JoinedAt, _ = time.Parse(timeFormat, joinedAt)
	if leftAt.Valid {
		t, _ := time.Parse(timeFormat, leftAt.String)
		p.LeftAt = &t
	}
	return p, true, nil
}

func appendMessage(ctx context.Context, tx *sql.Tx, roomID, agentID, msgType, content string, mentions []string, at time.Time) error {
	seq, err := nextSeq(ctx, tx, roomID)
	if err != nil {
		return err
	}
	return insertMessage(ctx, tx, roomID, seq, agentID, msgType, content, mentions, "", at)
}

func nextSeq(ctx context.Context, tx *sql.Tx, roomID string) (int, error) {
	var seq int
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq), 0) + 1 FROM room_messages WHERE room_id = ?`, roomID,
	).Scan(&seq); err != nil {
		return 0, fmt.Errorf("room: next seq %s: %w", roomID, err)
	}
	return seq, nil
}

func insertMessage(ctx context.Context, tx *sql.Tx, roomID string, seq int, agentID, msgType, content string, mentions []string, turnID string, at time.Time) error {
	mentionsJSON, err := json.Marshal(mentions)
	if err != nil {
		return fmt.Errorf("room: encode mentions: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO room_messages (room_id, seq, agent_id, type, content, mentions, created_at, turn_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		roomID, seq, agentID, msgType, content, string(mentionsJSON), at.Format(timeFormat), turnID,
	); err != nil {
		return fmt.Errorf("room: insert message %s: %w", roomID, err)
	}
	return nil
}

// closeRoom marks roomID terminal and records a room_closed message whose
// content is content (falling back to reason itself when content is empty -
// the automatic all_left/budget_exceeded closes have no human-written
// summary to show). actor is "system" for an automatic close or the closing
// caller's id for a manual one.
func closeRoom(ctx context.Context, tx *sql.Tx, roomID, reason, content, actor string, at time.Time) error {
	status := StatusHardClosed
	if reason == CloseReasonBudgetExceeded {
		status = StatusBudgetExceeded
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE rooms SET status = ?, close_reason = ?, closed_at = ? WHERE id = ?`,
		status, reason, at.Format(timeFormat), roomID,
	); err != nil {
		return fmt.Errorf("room: close %s: %w", roomID, err)
	}
	if content == "" {
		content = reason
	}
	return appendMessage(ctx, tx, roomID, actor, MessageTypeRoomClosed, content, nil, at)
}

func scanRoom(ctx context.Context, q querier, roomID string) (Room, error) {
	row := q.QueryRowContext(ctx,
		`SELECT id, created_by_agent_id, work_dir, status, close_reason, max_turns, max_cost_usd,
		        total_turns, total_cost_usd, created_at, closed_at, kind, origin,
		        COALESCE((SELECT content FROM room_messages WHERE room_id = rooms.id AND agent_id = 'user'
		                  AND type = 'message' ORDER BY seq LIMIT 1), '')
		 FROM rooms WHERE id = ?`,
		roomID,
	)
	r, err := scanRoomRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Room{}, ErrRoomNotFound
	}
	if err != nil {
		return Room{}, fmt.Errorf("room: get %s: %w", roomID, err)
	}
	return r, nil
}

func scanRoomRow(row rowScanner) (Room, error) {
	var r Room
	var createdAt string
	var closedAt sql.NullString
	var firstUserMessage string
	if err := row.Scan(&r.ID, &r.CreatedByAgentID, &r.WorkDir, &r.Status, &r.CloseReason, &r.MaxTurns, &r.MaxCostUSD,
		&r.TotalTurns, &r.TotalCostUSD, &createdAt, &closedAt, &r.Kind, &r.Origin, &firstUserMessage); err != nil {
		return Room{}, err
	}
	r.Title = shortRoomTitle(firstUserMessage)
	r.CreatedAt, _ = time.Parse(timeFormat, createdAt)
	if closedAt.Valid {
		t, _ := time.Parse(timeFormat, closedAt.String)
		r.ClosedAt = &t
	}
	return r, nil
}

func shortRoomTitle(message string) string {
	message = strings.Join(strings.Fields(message), " ")
	runes := []rune(message)
	if len(runes) > 80 {
		return string(runes[:79]) + "…"
	}
	return message
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanParticipant(row rowScanner) (Participant, error) {
	var p Participant
	var joinedAt string
	var leftAt sql.NullString
	if err := row.Scan(&p.RoomID, &p.AgentID, &p.SessionID, &joinedAt, &leftAt); err != nil {
		return Participant{}, err
	}
	p.JoinedAt, _ = time.Parse(timeFormat, joinedAt)
	if leftAt.Valid {
		t, _ := time.Parse(timeFormat, leftAt.String)
		p.LeftAt = &t
	}
	return p, nil
}

// scanMessage reads a message's eight columns, and into extra what the query
// selects after them.
func scanMessage(row rowScanner, extra ...any) (Message, error) {
	var m Message
	var createdAt, mentionsJSON string
	if err := row.Scan(append([]any{&m.RoomID, &m.Seq, &m.AgentID, &m.Type, &m.Content, &mentionsJSON, &createdAt, &m.TurnID}, extra...)...); err != nil {
		return Message{}, err
	}
	m.CreatedAt, _ = time.Parse(timeFormat, createdAt)
	if mentionsJSON != "" {
		_ = json.Unmarshal([]byte(mentionsJSON), &m.Mentions)
	}
	return m, nil
}

// looksLikeAgentID is a light sanity check used only by tests to keep the
// mention regex and agents.yaml's own id shape from silently drifting apart.
func looksLikeAgentID(s string) bool {
	return s != "" && strings.TrimFunc(s, func(r rune) bool {
		return (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-'
	}) == ""
}
