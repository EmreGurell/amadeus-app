// Package requestlog keeps every request the native loop sends to a model,
// so that any of them can be rebuilt exactly as the provider received it
// (H2.1a). It implements harness.RequestRecorder.
//
// It is deliberately a separate database (requests.db) from sessionlog:
// session events stream to clients, and system prompts and tool schemas must
// not travel that way.
//
// Storage stays linear in the conversation, not quadratic. Request N normally
// repeats request N-1's messages and appends a few, so a request stores only
// a pointer to its parent, how many messages it inherits, and the messages it
// adds. System prompts, tool schemas and images are content-addressed blobs,
// stored once however many requests share them.
//
// What is stored is what was sent: no masking happens here (tool output was
// already masked before it became a message), so the file holds user and
// system prompts verbatim. It is created 0600 in a 0700 directory for that
// reason.
//
// Retention: none yet. Rows are kept forever; cleanup is planned together
// with T12.
package requestlog

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"amadeus/internal/harness"

	_ "modernc.org/sqlite"
)

// ErrNotFound is returned (wrapped, with the session and sequence named) when
// a session or one of its requests does not exist.
var ErrNotFound = errors.New("requestlog: kayıt bulunamadı")

// Store writes on one SQLite connection; every write is one transaction, the
// same discipline as sessionlog.
type Store struct {
	db *sql.DB
	// closed, not a nil db, marks a closed store: a turn still writing while
	// the gateway shuts down must get an error back, never a nil dereference.
	closed atomic.Bool
}

var _ harness.RequestRecorder = (*Store)(nil)

var memoryStoreID atomic.Uint64

// Open opens (creating if needed) the database at path. A new directory is
// created 0700 and the database file is forced to 0600; SQLite gives its WAL
// and shared-memory files the database file's mode.
func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("requestlog: path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("requestlog: mkdir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("requestlog: create: %w", err)
	}
	f.Close()
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, fmt.Errorf("requestlog: chmod: %w", err)
	}
	// _txlock=immediate takes the write lock at BEGIN, so the read of the
	// session's last request and the insert after it cannot interleave with
	// another process writing the same file.
	return open("file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_txlock=immediate")
}

// OpenMemory opens a private in-memory store, for tests.
func OpenMemory() (*Store, error) {
	id := memoryStoreID.Add(1)
	return open(fmt.Sprintf("file:requestlog-%d?mode=memory&cache=shared", id))
}

func open(dsn string) (*Store, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("requestlog: open: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("requestlog: ping: %w", err)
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
		`CREATE TABLE IF NOT EXISTS blobs (
			hash TEXT PRIMARY KEY,
			body BLOB NOT NULL
		)`,
		// parent_id/prefix_len/appended: the request's messages are the first
		// prefix_len messages of parent_id's, followed by appended (a JSON
		// array). parent_id '' means appended holds every message.
		// message_count and messages_digest describe the full message list
		// (see chainDigests); the next request's prefix check reads only them.
		`CREATE TABLE IF NOT EXISTS requests (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			seq INTEGER NOT NULL,
			turn_seq INTEGER NOT NULL,
			agent_id TEXT NOT NULL DEFAULT '',
			account_id TEXT NOT NULL DEFAULT '',
			adapter TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL,
			max_tokens INTEGER NOT NULL,
			system_hash TEXT NOT NULL REFERENCES blobs(hash),
			tools_hash TEXT NOT NULL REFERENCES blobs(hash),
			images_hash TEXT NOT NULL REFERENCES blobs(hash),
			parent_id TEXT NOT NULL DEFAULT '',
			prefix_len INTEGER NOT NULL DEFAULT 0,
			appended BLOB NOT NULL,
			message_count INTEGER NOT NULL,
			messages_digest TEXT NOT NULL,
			created_at TEXT NOT NULL,
			UNIQUE (session_id, seq)
		)`,
		`CREATE TABLE IF NOT EXISTS responses (
			request_id TEXT PRIMARY KEY REFERENCES requests(id),
			ok INTEGER NOT NULL,
			stop_reason TEXT NOT NULL DEFAULT '',
			content TEXT NOT NULL DEFAULT '',
			tool_calls BLOB NOT NULL,
			input_tokens INTEGER NOT NULL DEFAULT 0,
			output_tokens INTEGER NOT NULL DEFAULT 0,
			cache_read_input_tokens INTEGER NOT NULL DEFAULT 0,
			cache_creation_input_tokens INTEGER NOT NULL DEFAULT 0,
			cost_usd REAL,
			retries INTEGER NOT NULL DEFAULT 0,
			duration_ms INTEGER NOT NULL DEFAULT 0,
			error TEXT NOT NULL DEFAULT '',
			error_class TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("requestlog: migrate: %w", err)
		}
	}
	// Columns added after a table first shipped. CREATE TABLE IF NOT EXISTS
	// leaves an existing file's table as it was, so each one is added here
	// when missing; rows written before it read back as the default ('').
	for _, col := range []struct{ table, name, def string }{
		{"requests", "adapter", "TEXT NOT NULL DEFAULT ''"}, // H2.1b
	} {
		has, err := s.hasColumn(col.table, col.name)
		if err != nil {
			return fmt.Errorf("requestlog: migrate: %w", err)
		}
		if has {
			continue
		}
		if _, err := s.db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", col.table, col.name, col.def)); err != nil {
			// The check above and this statement are not one transaction: a
			// second process opening the same old file (gateway and CLI) can
			// add the column in between. That outcome is the one wanted.
			if strings.Contains(err.Error(), "duplicate column name") {
				continue
			}
			return fmt.Errorf("requestlog: migrate %s.%s: %w", col.table, col.name, err)
		}
	}
	return nil
}

func (s *Store) hasColumn(table, column string) (bool, error) {
	rows, err := s.db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// Close releases the database. Safe on a nil or closed store.
func (s *Store) Close() error {
	if s == nil || s.db == nil || s.closed.Swap(true) {
		return nil
	}
	// database/sql is safe for concurrent use: a call racing this Close
	// returns "sql: database is closed" instead of panicking.
	return s.db.Close()
}

func (s *Store) ready() error {
	if s == nil || s.db == nil || s.closed.Load() {
		return errors.New("requestlog: store is closed")
	}
	return nil
}

// RecordRequest stores rec and returns its id. The per-session sequence is
// allocated inside the write transaction, so concurrent writers to one
// session get distinct, gap-free sequence numbers.
func (s *Store) RecordRequest(ctx context.Context, rec harness.RequestRecord) (string, error) {
	if err := s.ready(); err != nil {
		return "", err
	}
	if strings.TrimSpace(rec.SessionID) == "" {
		return "", errors.New("requestlog: session_id is required")
	}
	req := rec.Request

	// Everything that does not depend on the parent is encoded before the
	// transaction, keeping the locked section short.
	encoded, err := encodeAll(req.Messages)
	if err != nil {
		return "", err
	}
	digests := chainDigests(encoded)
	toolsBody, err := encodeTools(req.Tools)
	if err != nil {
		return "", fmt.Errorf("requestlog: araç şemaları kodlanamadı: %w", err)
	}
	imagesBody, err := encodeStrings(req.Images)
	if err != nil {
		return "", fmt.Errorf("requestlog: görseller kodlanamadı: %w", err)
	}
	systemBody := []byte(req.System)
	created := rec.CreatedAt
	if created.IsZero() {
		created = time.Now()
	}
	id := newID()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("requestlog: begin: %w", err)
	}
	defer tx.Rollback()

	hashes := make([]string, 0, 3)
	for _, body := range [][]byte{systemBody, toolsBody, imagesBody} {
		h := hexHash(body)
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO blobs(hash, body) VALUES (?, ?)`, h, body); err != nil {
			return "", fmt.Errorf("requestlog: blob: %w", err)
		}
		hashes = append(hashes, h)
	}

	var (
		lastSeq     int64
		parentID    string
		parentCount int
		parentHash  string
	)
	err = tx.QueryRowContext(ctx, `SELECT id, seq, message_count, messages_digest FROM requests
		WHERE session_id = ? ORDER BY seq DESC LIMIT 1`, rec.SessionID).Scan(&parentID, &lastSeq, &parentCount, &parentHash)
	if errors.Is(err, sql.ErrNoRows) {
		parentID = ""
	} else if err != nil {
		return "", fmt.Errorf("requestlog: read previous request: %w", err)
	}

	// The parent is reused only when its whole conversation is, byte for
	// byte, the beginning of this one. Anything else (a compacted or
	// branched conversation, an empty one) is written out in full.
	prefixLen := 0
	if parentID != "" && parentCount > 0 && parentCount <= len(encoded) &&
		hex.EncodeToString(digests[parentCount]) == parentHash {
		prefixLen = parentCount
	} else {
		parentID = ""
	}
	appended := joinArray(encoded[prefixLen:], prefixLen == 0 && req.Messages == nil)

	if _, err := tx.ExecContext(ctx, `INSERT INTO requests(
		id, session_id, seq, turn_seq, agent_id, account_id, adapter, model, max_tokens,
		system_hash, tools_hash, images_hash, parent_id, prefix_len, appended,
		message_count, messages_digest, created_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, rec.SessionID, lastSeq+1, rec.TurnSeq, rec.AgentID, rec.AccountID, rec.Adapter, req.Model, req.MaxTokens,
		hashes[0], hashes[1], hashes[2], parentID, prefixLen, appended,
		len(encoded), hex.EncodeToString(digests[len(encoded)]), created.UTC().Format(time.RFC3339Nano)); err != nil {
		return "", fmt.Errorf("requestlog: insert request: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("requestlog: commit request: %w", err)
	}
	return id, nil
}

// RecordResponse attaches the outcome of request id. A second response for
// the same request is an error: a request has exactly one outcome.
func (s *Store) RecordResponse(ctx context.Context, id string, rec harness.ResponseRecord) error {
	if err := s.ready(); err != nil {
		return err
	}
	calls, err := encodeToolCalls(rec.Result.ToolCalls)
	if err != nil {
		return fmt.Errorf("requestlog: araç çağrıları kodlanamadı: %w", err)
	}
	created := rec.CreatedAt
	if created.IsZero() {
		created = time.Now()
	}
	var cost any
	if rec.Result.CostUSD != nil {
		cost = *rec.Result.CostUSD
	}
	r := rec.Result
	res, err := s.db.ExecContext(ctx, `INSERT INTO responses(
		request_id, ok, stop_reason, content, tool_calls, input_tokens, output_tokens,
		cache_read_input_tokens, cache_creation_input_tokens, cost_usd, retries,
		duration_ms, error, error_class, created_at
	) SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
	WHERE EXISTS (SELECT 1 FROM requests WHERE id = ?)`,
		id, boolInt(rec.OK), r.StopReason, r.Content, calls, r.InputTokens, r.OutputTokens,
		r.CacheReadInputTokens, r.CacheCreationInputTokens, cost, rec.Retries,
		rec.Duration.Milliseconds(), rec.Error, rec.ErrorClass, created.UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return fmt.Errorf("requestlog: insert response: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("%w: %q kimlikli istek yok, yanıt bağlanamadı", ErrNotFound, id)
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

type requestRow struct {
	id, sessionID, agentID, accountID, adapter, model string
	seq                                               int64
	turnSeq, maxTokens, messageCount                  int
	systemHash, toolsHash, imagesHash                 string
	digest                                            string
	created                                           time.Time
}

func (s *Store) lookup(ctx context.Context, sessionID string, seq int64) (requestRow, error) {
	var r requestRow
	var created string
	err := s.db.QueryRowContext(ctx, `SELECT id, session_id, seq, turn_seq, agent_id, account_id, adapter,
		model, max_tokens, system_hash, tools_hash, images_hash, message_count, messages_digest, created_at
		FROM requests WHERE session_id = ? AND seq = ?`, sessionID, seq).Scan(
		&r.id, &r.sessionID, &r.seq, &r.turnSeq, &r.agentID, &r.accountID, &r.adapter, &r.model, &r.maxTokens,
		&r.systemHash, &r.toolsHash, &r.imagesHash, &r.messageCount, &r.digest, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return requestRow{}, s.notFound(ctx, sessionID, seq)
	}
	if err != nil {
		return requestRow{}, fmt.Errorf("requestlog: read request: %w", err)
	}
	r.created, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return requestRow{}, fmt.Errorf("requestlog: invalid timestamp: %w", err)
	}
	return r, nil
}

// notFound says which of the two is missing - the session, or this request
// in a session that does exist - because the fix differs.
func (s *Store) notFound(ctx context.Context, sessionID string, seq int64) error {
	var n int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM requests WHERE session_id = ?`, sessionID).Scan(&n); err != nil {
		return fmt.Errorf("requestlog: count requests: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: %q oturumuna ait istek yok", ErrNotFound, sessionID)
	}
	return fmt.Errorf("%w: %q oturumunda %d. istek yok (1-%d arası var)", ErrNotFound, sessionID, seq, n)
}

func (s *Store) blob(ctx context.Context, hash string) ([]byte, error) {
	var body []byte
	if err := s.db.QueryRowContext(ctx, `SELECT body FROM blobs WHERE hash = ?`, hash).Scan(&body); err != nil {
		return nil, fmt.Errorf("requestlog: blob %s: %w", hash, err)
	}
	if body == nil {
		body = []byte{}
	}
	return body, nil
}

// Reconstruct rebuilds request seq (1-based) of sessionID exactly as it was
// handed to the provider. The result is checked against the digest recorded
// at write time, so a broken chain is an error rather than a wrong answer.
func (s *Store) Reconstruct(ctx context.Context, sessionID string, seq int64) (harness.ProviderRequest, error) {
	if err := s.ready(); err != nil {
		return harness.ProviderRequest{}, err
	}
	row, err := s.lookup(ctx, sessionID, seq)
	if err != nil {
		return harness.ProviderRequest{}, err
	}
	messages, err := s.messages(ctx, row)
	if err != nil {
		return harness.ProviderRequest{}, err
	}
	system, err := s.blob(ctx, row.systemHash)
	if err != nil {
		return harness.ProviderRequest{}, err
	}
	toolsBody, err := s.blob(ctx, row.toolsHash)
	if err != nil {
		return harness.ProviderRequest{}, err
	}
	tools, err := decodeTools(toolsBody)
	if err != nil {
		return harness.ProviderRequest{}, fmt.Errorf("requestlog: araç şemaları çözülemedi: %w", err)
	}
	imagesBody, err := s.blob(ctx, row.imagesHash)
	if err != nil {
		return harness.ProviderRequest{}, err
	}
	images, err := decodeStrings(imagesBody)
	if err != nil {
		return harness.ProviderRequest{}, fmt.Errorf("requestlog: görseller çözülemedi: %w", err)
	}
	return harness.ProviderRequest{
		System:    string(system),
		Messages:  messages,
		Images:    images,
		Tools:     tools,
		Model:     row.model,
		MaxTokens: row.maxTokens,
	}, nil
}

// messages walks the parent chain from the root down and verifies the result.
func (s *Store) messages(ctx context.Context, row requestRow) ([]harness.Message, error) {
	rows, err := s.db.QueryContext(ctx, `WITH RECURSIVE chain(id, parent_id, prefix_len, appended, depth) AS (
			SELECT id, parent_id, prefix_len, appended, 0 FROM requests WHERE id = ?
			UNION ALL
			SELECT r.id, r.parent_id, r.prefix_len, r.appended, c.depth + 1
			FROM requests r JOIN chain c ON r.id = c.parent_id
		)
		SELECT id, parent_id, prefix_len, appended FROM chain ORDER BY depth DESC`, row.id)
	if err != nil {
		return nil, fmt.Errorf("requestlog: read chain: %w", err)
	}
	defer rows.Close()

	var messages []harness.Message
	first := true
	for rows.Next() {
		var id, parent string
		var prefix int
		var appended []byte
		if err := rows.Scan(&id, &parent, &prefix, &appended); err != nil {
			return nil, fmt.Errorf("requestlog: scan chain: %w", err)
		}
		if first && parent != "" {
			return nil, fmt.Errorf("requestlog: %s isteğinin üst kaydı %s eksik", id, parent)
		}
		part, err := decodeMessages(appended)
		if err != nil {
			return nil, fmt.Errorf("requestlog: %s isteğinin mesajları çözülemedi: %w", id, err)
		}
		if first {
			messages = part
			first = false
			continue
		}
		if prefix > len(messages) {
			return nil, fmt.Errorf("requestlog: %s isteği %d mesaj devralıyor, üst kayıtta %d var", id, prefix, len(messages))
		}
		next := make([]harness.Message, 0, prefix+len(part))
		next = append(next, messages[:prefix]...)
		messages = append(next, part...)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("requestlog: chain rows: %w", err)
	}

	encoded, err := encodeAll(messages)
	if err != nil {
		return nil, err
	}
	if len(encoded) != row.messageCount || hex.EncodeToString(chainDigests(encoded)[len(encoded)]) != row.digest {
		return nil, fmt.Errorf("requestlog: %q oturumunun %d. isteği yazıldığı hâliyle kurulamadı (özet tutmuyor)", row.sessionID, row.seq)
	}
	return messages, nil
}

// Summary is one row of List: enough to find the request worth reading.
type Summary struct {
	ID        string
	Seq       int64
	TurnSeq   int
	AgentID   string
	AccountID string
	// Adapter is the adapter that sent the request; empty for rows written
	// before H2.1b recorded it.
	Adapter      string
	Model        string
	MaxTokens    int
	MessageCount int
	CreatedAt    time.Time
	// HasResponse is false while the request is in flight, or when the
	// process died before it returned.
	HasResponse              bool
	OK                       bool
	StopReason               string
	InputTokens              int
	OutputTokens             int
	CacheReadInputTokens     int
	CacheCreationInputTokens int
	CostUSD                  *float64
	Retries                  int
	DurationMs               int64
	Error                    string
	ErrorClass               string
}

// List returns every request of sessionID in sequence order. An unknown
// session is an ErrNotFound, not an empty list, so a mistyped id is obvious.
func (s *Store) List(ctx context.Context, sessionID string) ([]Summary, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT q.id, q.seq, q.turn_seq, q.agent_id, q.account_id, q.adapter,
		q.model, q.max_tokens, q.message_count, q.created_at,
		r.request_id IS NOT NULL, COALESCE(r.ok, 0), COALESCE(r.stop_reason, ''),
		COALESCE(r.input_tokens, 0), COALESCE(r.output_tokens, 0),
		COALESCE(r.cache_read_input_tokens, 0), COALESCE(r.cache_creation_input_tokens, 0),
		r.cost_usd, COALESCE(r.retries, 0), COALESCE(r.duration_ms, 0),
		COALESCE(r.error, ''), COALESCE(r.error_class, '')
		FROM requests q LEFT JOIN responses r ON r.request_id = q.id
		WHERE q.session_id = ? ORDER BY q.seq`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("requestlog: list: %w", err)
	}
	defer rows.Close()
	var out []Summary
	for rows.Next() {
		var sm Summary
		var created string
		var cost sql.NullFloat64
		if err := rows.Scan(&sm.ID, &sm.Seq, &sm.TurnSeq, &sm.AgentID, &sm.AccountID, &sm.Adapter, &sm.Model, &sm.MaxTokens,
			&sm.MessageCount, &created, &sm.HasResponse, &sm.OK, &sm.StopReason,
			&sm.InputTokens, &sm.OutputTokens, &sm.CacheReadInputTokens, &sm.CacheCreationInputTokens,
			&cost, &sm.Retries, &sm.DurationMs, &sm.Error, &sm.ErrorClass); err != nil {
			return nil, fmt.Errorf("requestlog: scan list: %w", err)
		}
		if sm.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
			return nil, fmt.Errorf("requestlog: invalid timestamp: %w", err)
		}
		if cost.Valid {
			v := cost.Float64
			sm.CostUSD = &v
		}
		out = append(out, sm)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("requestlog: list rows: %w", err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: %q oturumuna ait istek yok", ErrNotFound, sessionID)
	}
	return out, nil
}

// Adapter returns the name of the adapter that sent request seq of
// sessionID; empty for a request recorded before adapters were (H2.1b).
func (s *Store) Adapter(ctx context.Context, sessionID string, seq int64) (string, error) {
	if err := s.ready(); err != nil {
		return "", err
	}
	row, err := s.lookup(ctx, sessionID, seq)
	if err != nil {
		return "", err
	}
	return row.adapter, nil
}

// Response returns the recorded outcome of request seq. A request without
// one (in flight, or its process died) is ErrNotFound.
func (s *Store) Response(ctx context.Context, sessionID string, seq int64) (harness.ResponseRecord, error) {
	if err := s.ready(); err != nil {
		return harness.ResponseRecord{}, err
	}
	row, err := s.lookup(ctx, sessionID, seq)
	if err != nil {
		return harness.ResponseRecord{}, err
	}
	var (
		rec      harness.ResponseRecord
		ok       bool
		calls    []byte
		cost     sql.NullFloat64
		duration int64
		created  string
	)
	err = s.db.QueryRowContext(ctx, `SELECT ok, stop_reason, content, tool_calls, input_tokens, output_tokens,
		cache_read_input_tokens, cache_creation_input_tokens, cost_usd, retries, duration_ms,
		error, error_class, created_at FROM responses WHERE request_id = ?`, row.id).Scan(
		&ok, &rec.Result.StopReason, &rec.Result.Content, &calls, &rec.Result.InputTokens, &rec.Result.OutputTokens,
		&rec.Result.CacheReadInputTokens, &rec.Result.CacheCreationInputTokens, &cost, &rec.Retries, &duration,
		&rec.Error, &rec.ErrorClass, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return harness.ResponseRecord{}, fmt.Errorf("%w: %q oturumunun %d. isteğinin yanıtı yok (sürüyor ya da süreç yarıda kaldı)", ErrNotFound, sessionID, seq)
	}
	if err != nil {
		return harness.ResponseRecord{}, fmt.Errorf("requestlog: read response: %w", err)
	}
	rec.OK = ok
	if rec.Result.ToolCalls, err = decodeToolCalls(calls); err != nil {
		return harness.ResponseRecord{}, fmt.Errorf("requestlog: araç çağrıları çözülemedi: %w", err)
	}
	if cost.Valid {
		v := cost.Float64
		rec.Result.CostUSD = &v
	}
	rec.Duration = time.Duration(duration) * time.Millisecond
	if rec.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
		return harness.ResponseRecord{}, fmt.Errorf("requestlog: invalid timestamp: %w", err)
	}
	return rec, nil
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("requestlog: random id: %v", err))
	}
	return hex.EncodeToString(b[:])
}
