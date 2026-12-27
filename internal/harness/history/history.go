// Package history is the harness's own conversation store - Katman 1 of the
// memory design (Amadeus#20).
//
// It lives in the gateway rather than reusing the dashboard's chat_messages
// table for a reason found by reading the code: that table is written by the
// desktop frontend through the dashboard backend (at the time the Electron
// ChatTranscript.tsx, removed 2026-11-09), and the gateway never touches it.
// Conversations held through the `amadeus` CLI would never land there, so a
// recall tool built on it would be blind on the surface it is used from most.
// Owning the store here also keeps `amadeus` shippable as a single binary,
// with no NestJS backend or desktop app required.
//
// SQLite + FTS5 is the same choice Hermes made for the same job. Measured on
// this machine (2026-09-02, SQLite 3.50.6): search time does not climb with
// data size - 0.02ms at 1K rows, 0.04ms at 1M. Cost is bounded by how many
// rows come back, which LIMIT caps, not by how much history exists.
package history

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver: no CGO, cross-compilation intact
)

// Message is one turn in a conversation. Role mirrors the harness's own
// message shape (user | assistant | tool) rather than any provider's wire
// format, so a session can be resumed on a different provider than it started
// on - see Amadeus#20's "konuşma durumu serileştirmesi".
type Message struct {
	SessionID string
	Seq       int
	Role      string
	Content   string
	ToolName  string // set when Role == "tool"
	AgentID   string
	CreatedAt time.Time
}

// Hit is one search result: the message plus the session it belongs to, so the
// model can ask for more of that conversation afterwards.
type Hit struct {
	Message
	// Snippet is the FTS5-highlighted excerpt around the match. Real text,
	// never a model-written summary - the point of this layer is that recall
	// costs no tokens and invents nothing.
	Snippet string
	// Owner is the agent of the session's first message, the session's owner
	// (see SearchAgent); "" is the no-agent identity. Not always AgentID: a
	// room peer's reply inside another agent's thread belongs to that thread.
	Owner string
}

// Roles accepted by Append. Kept as a closed set because a typo'd role would
// silently change how a resumed conversation is replayed to a provider.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// ErrClosed is returned when using a Store after Close.
var ErrClosed = errors.New("history: store is closed")

// Store is the conversation database. Safe for concurrent use: database/sql
// pools connections and SQLite runs in WAL mode, so readers do not block the
// writer.
type Store struct {
	db *sql.DB
}

// Open opens (and creates if missing) the store at path. Parent directories
// are created - the default location lives under ~/.amadeus/harness/, which
// will not exist on a fresh machine.
func Open(path string) (*Store, error) {
	if path == "" {
		return nil, errors.New("history: path is required")
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("history: mkdir %s: %w", dir, err)
		}
	}

	// busy_timeout matters even with a single writer: the MCP bridge and the
	// native loop can both be appending from the same process, and a
	// millisecond of lock contention should wait rather than fail.
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(on)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("history: open %s: %w", path, err)
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("history: open %s: %w", path, err)
	}

	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// OpenMemory opens an in-process store, for tests and for a CLI run that
// explicitly asks not to be recorded.
func OpenMemory() (*Store, error) {
	db, err := sql.Open("sqlite", "file::memory:?cache=shared&_pragma=foreign_keys(on)")
	if err != nil {
		return nil, fmt.Errorf("history: open memory: %w", err)
	}
	// A shared in-memory database lives only as long as one connection to it
	// does; letting the pool close an idle connection would drop the schema.
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// migrate creates the schema. FTS5 uses an external-content table so message
// text is stored once: the virtual table indexes `messages` rather than
// duplicating it, which halves the file and keeps the two from drifting.
// Triggers do the syncing, because an application-level "insert into both"
// would silently fall out of step the first time a write path forgets one.
func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS messages (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id TEXT    NOT NULL,
			seq        INTEGER NOT NULL,
			role       TEXT    NOT NULL,
			content    TEXT    NOT NULL,
			tool_name  TEXT    NOT NULL DEFAULT '',
			agent_id   TEXT    NOT NULL DEFAULT '',
			created_at TEXT    NOT NULL
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_session_seq ON messages(session_id, seq)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_created ON messages(created_at)`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
			content,
			content='messages',
			content_rowid='id',
			tokenize='unicode61 remove_diacritics 2'
		)`,
		`CREATE TRIGGER IF NOT EXISTS messages_ai AFTER INSERT ON messages BEGIN
			INSERT INTO messages_fts(rowid, content) VALUES (new.id, new.content);
		END`,
		`CREATE TRIGGER IF NOT EXISTS messages_ad AFTER DELETE ON messages BEGIN
			INSERT INTO messages_fts(messages_fts, rowid, content) VALUES ('delete', old.id, old.content);
		END`,
		`CREATE TRIGGER IF NOT EXISTS messages_au AFTER UPDATE ON messages BEGIN
			INSERT INTO messages_fts(messages_fts, rowid, content) VALUES ('delete', old.id, old.content);
			INSERT INTO messages_fts(rowid, content) VALUES (new.id, new.content);
		END`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("history: migrate: %w", err)
		}
	}
	return nil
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

// Append records one message and returns its assigned sequence number.
// Seq is assigned here rather than by the caller so two writers on the same
// session cannot pick the same number - the unique index would reject the
// second, and having the store own it removes the failure mode entirely.
func (s *Store) Append(ctx context.Context, m Message) (int, error) {
	if s.db == nil {
		return 0, ErrClosed
	}
	if m.SessionID == "" {
		return 0, errors.New("history: session_id is required")
	}
	switch m.Role {
	case RoleUser, RoleAssistant, RoleTool:
	default:
		return 0, fmt.Errorf("history: unknown role %q", m.Role)
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("history: append: %w", err)
	}
	defer tx.Rollback()

	var seq int
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq), 0) + 1 FROM messages WHERE session_id = ?`,
		m.SessionID,
	).Scan(&seq); err != nil {
		return 0, fmt.Errorf("history: append: %w", err)
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO messages (session_id, seq, role, content, tool_name, agent_id, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		m.SessionID, seq, m.Role, m.Content, m.ToolName, m.AgentID,
		m.CreatedAt.UTC().Format(time.RFC3339Nano),
	); err != nil {
		return 0, fmt.Errorf("history: append: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("history: append: %w", err)
	}
	return seq, nil
}

// Search runs a full-text query and returns matching messages, best match
// first.
//
// Query handling deserves a note. FTS5's MATCH syntax has operators (AND, OR,
// NOT, NEAR, quotes, prefix *) that a model can legitimately use, but a plain
// human phrase like `func (` is a syntax error in that grammar. So the raw
// query is tried first, and a quoted-prefix rewrite is used as a fallback in
// two cases:
//
//   - the raw query was a syntax error (`func (`), or
//   - the raw query was valid but found nothing.
//
// The second case is what makes Turkish work. FTS5 has no stemmer, so a search
// for "harness" is a perfectly valid query that simply does not match
// "harness'ın" - no error, just silence. Retrying as `"harness"*` finds it.
// Trying the raw form first keeps deliberate operators intact for a model that
// knows the syntax; falling back on emptiness keeps ordinary words working for
// one that does not.
func (s *Store) Search(ctx context.Context, query string, limit int) ([]Hit, error) {
	return s.searchScoped(ctx, query, limit, searchScope{})
}

// searchScope narrows a search. A nil owners list is no owner filter (Search);
// a non-nil one, even empty, admits only sessions whose owner is on it.
type searchScope struct {
	owners         []string
	excludeSession string
}

// SearchAgent is Search restricted to the sessions agentID owns.
//
// A session belongs to the agent of its first message: the loop stamps every
// message with the agent running the session (Loop.record), so whatever else
// lands in that session later - a room peer's reply relayed into the thread -
// stays visible to the session's own agent and to nobody else. An empty
// agentID is an identity of its own, not a wildcard: it matches only sessions
// recorded without one (`amadeus chat`, an older bridge caller), never
// another agent's.
func (s *Store) SearchAgent(ctx context.Context, agentID, query string, limit int) ([]Hit, error) {
	return s.searchScoped(ctx, query, limit, searchScope{owners: []string{agentID}})
}

// SearchOwners is Search restricted to the sessions whose owner (as in
// SearchAgent) is one of owners, leaving out the session excludeSession when
// it is not empty. The list is an allow list: an owner not on it - an
// isolated agent, an agent with no record - never comes back, and an empty
// list matches nothing, never every session. Both filters apply before the
// limit. Recall's scope all (H4.1d) passes the no-agent identity "" and every
// visible agent; its scope self passes the one owner.
func (s *Store) SearchOwners(ctx context.Context, owners []string, excludeSession, query string, limit int) ([]Hit, error) {
	if owners == nil {
		owners = []string{}
	}
	return s.searchScoped(ctx, query, limit, searchScope{owners: owners, excludeSession: excludeSession})
}

func (s *Store) searchScoped(ctx context.Context, query string, limit int, scope searchScope) ([]Hit, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	if strings.TrimSpace(query) == "" {
		return nil, errors.New("history: query is required")
	}
	if limit <= 0 {
		limit = 20
	}
	if scope.owners != nil && len(scope.owners) == 0 {
		return nil, nil // no owner admitted: nothing to find
	}

	hits, err := s.search(ctx, query, limit, scope)
	if err == nil && len(hits) > 0 {
		return hits, nil
	}

	fallback := quotePrefixQuery(query)
	if fallback != "" && fallback != query {
		if retryHits, retryErr := s.search(ctx, fallback, limit, scope); retryErr == nil && len(retryHits) > 0 {
			return retryHits, nil
		}
	}
	if err != nil {
		return nil, err
	}
	return hits, nil // valid query, genuinely no matches
}

// sessionOwnerSQL is a hit's session owner: its first message's agent. The
// (session_id, seq) unique index answers it per hit.
const sessionOwnerSQL = `(SELECT o.agent_id FROM messages o
	            WHERE o.session_id = m.session_id ORDER BY o.seq LIMIT 1)`

func (s *Store) search(ctx context.Context, match string, limit int, scope searchScope) ([]Hit, error) {
	q := `SELECT m.session_id, m.seq, m.role, m.content, m.tool_name, m.agent_id, m.created_at,
		        snippet(messages_fts, 0, '[', ']', ' … ', 24), ` + sessionOwnerSQL + `
		 FROM messages_fts f
		 JOIN messages m ON m.id = f.rowid
		 WHERE messages_fts MATCH ?`
	args := []any{match}
	if scope.owners != nil {
		q += ` AND ` + sessionOwnerSQL + ` IN (?` + strings.Repeat(`, ?`, len(scope.owners)-1) + `)`
		for _, owner := range scope.owners {
			args = append(args, owner)
		}
	}
	if scope.excludeSession != "" {
		q += ` AND m.session_id <> ?`
		args = append(args, scope.excludeSession)
	}
	q += ` ORDER BY rank LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("history: search: %w", err)
	}
	defer rows.Close()

	var out []Hit
	for rows.Next() {
		var h Hit
		var created string
		if err := rows.Scan(&h.SessionID, &h.Seq, &h.Role, &h.Content,
			&h.ToolName, &h.AgentID, &created, &h.Snippet, &h.Owner); err != nil {
			return nil, fmt.Errorf("history: search: %w", err)
		}
		h.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("history: search: %w", err)
	}
	return out, nil
}

// quotePrefixQuery turns an arbitrary phrase into a valid FTS5 expression:
// every term quoted (so punctuation cannot be read as an operator) and given
// a prefix wildcard (so Turkish suffixes still match).
func quotePrefixQuery(query string) string {
	fields := strings.FieldsFunc(query, func(r rune) bool {
		switch r {
		case ' ', '\t', '\n', '(', ')', '"', '\'', ',', ';', ':', '*', '^', '-', '+':
			return true
		}
		return false
	})
	var terms []string
	for _, f := range fields {
		if f == "" {
			continue
		}
		terms = append(terms, `"`+f+`"*`)
	}
	return strings.Join(terms, " ")
}

// Session returns one conversation in order. limit <= 0 returns all of it.
func (s *Store) Session(ctx context.Context, sessionID string, limit int) ([]Message, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	q := `SELECT session_id, seq, role, content, tool_name, agent_id, created_at
	      FROM messages WHERE session_id = ? ORDER BY seq`
	args := []any{sessionID}
	if limit > 0 {
		q += " LIMIT ?"
		args = append(args, limit)
	}

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("history: session: %w", err)
	}
	defer rows.Close()

	var out []Message
	for rows.Next() {
		var m Message
		var created string
		if err := rows.Scan(&m.SessionID, &m.Seq, &m.Role, &m.Content,
			&m.ToolName, &m.AgentID, &created); err != nil {
			return nil, fmt.Errorf("history: session: %w", err)
		}
		m.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("history: session: %w", err)
	}
	return out, nil
}

// Count returns how many messages are stored, for diagnostics and tests.
func (s *Store) Count(ctx context.Context) (int, error) {
	if s.db == nil {
		return 0, ErrClosed
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM messages`).Scan(&n); err != nil {
		return 0, fmt.Errorf("history: count: %w", err)
	}
	return n, nil
}
