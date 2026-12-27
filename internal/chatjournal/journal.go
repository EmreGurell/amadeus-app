// Package chatjournal is the gateway's own, append-only record of a chat
// conversation: one SQLite file, one writer goroutine, rows addressed by
// (session, epoch, seq).
//
// Design rules (from the Orca/Superset review, rules only, no code):
//   - the writer assigns seq, so seq is gap-free and strictly increasing;
//   - every row carries a fence, and a row whose fence is below the highest
//     fence the session has seen is rejected, never silently dropped;
//   - a cursor is {epoch, seq}; a stale or out-of-window cursor gets a typed
//     reset, never a partial replay;
//   - a database written by a newer schema is opened read-only;
//   - token deltas are not journaled: only item snapshots are, and successive
//     revisions of one item inside a batch are coalesced.
//
// The turn goroutine never touches the disk. Append is a bounded, non-blocking
// channel send; the writer batches rows into one transaction. When the queue
// overflows the row is counted and a visible gap row is written, so a reader
// knows the transcript has a hole rather than assuming it is complete.
package chatjournal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

// SchemaVersion is the schema this build reads and writes.
const SchemaVersion = 1

// Row kinds.
const (
	KindEpoch       = "epoch"
	KindUserMessage = "user_message"
	KindItem        = "item"
	KindTerminal    = "terminal"
	KindGap         = "gap"
)

// Terminal reasons.
const (
	TermDone        = "done"
	TermError       = "error"
	TermStopped     = "stopped"
	TermTimeout     = "timeout"
	TermInterrupted = "interrupted"
)

// Reset reasons.
const (
	ResetCursorAhead     = "cursor_ahead"
	ResetCursorCompacted = "cursor_compacted"
	ResetEpochMismatch   = "epoch_mismatch"
)

var (
	ErrStaleFence = errors.New("journal_stale_fence")
	ErrReadOnly   = errors.New("journal_read_only")
	ErrQueueFull  = errors.New("journal_queue_full")
	ErrClosed     = errors.New("journal_closed")
	ErrRowTooBig  = errors.New("journal_row_too_large")
	ErrInvalid    = errors.New("journal_invalid_entry")
	// ErrDuplicateClientMessage is wrapped by *DuplicateError.
	ErrDuplicateClientMessage = errors.New("journal_client_message_exists")
)

// DuplicateError reports where the first use of a client_message_id landed, so
// a retry can be answered as a replay.
type DuplicateError struct{ Epoch, Seq int64 }

func (e *DuplicateError) Error() string {
	return fmt.Sprintf("%s (epoch %d, seq %d)", ErrDuplicateClientMessage, e.Epoch, e.Seq)
}
func (e *DuplicateError) Unwrap() error { return ErrDuplicateClientMessage }

// Row is one journal row as readers see it.
type Row struct {
	SessionID       string          `json:"session_id"`
	Epoch           int64           `json:"epoch"`
	Seq             int64           `json:"seq"`
	TS              int64           `json:"ts"` // unix ms, observational only; seq orders rows
	Kind            string          `json:"kind"`
	Fence           uint64          `json:"fence"`
	TurnID          string          `json:"turn_id,omitempty"`
	ItemID          string          `json:"item_id,omitempty"`
	Revision        int             `json:"revision,omitempty"`
	ClientMessageID string          `json:"client_message_id,omitempty"`
	Data            json.RawMessage `json:"data,omitempty"`
}

// Entry is what a producer hands to Append. Data is marshaled by the writer, so
// it must not be mutated after Append returns.
type Entry struct {
	Session         string
	Fence           uint64 // 0: this journal's own fence
	Kind            string
	TurnID          string
	ItemID          string
	Revision        int
	ClientMessageID string
	Data            any
}

// Receipt says where a synchronously appended row landed.
type Receipt struct{ Epoch, Seq int64 }

// Options tunes a Journal; zero values pick the defaults.
type Options struct {
	QueueSize    int           // default 8192
	MaxBatch     int           // rows per transaction, default 256
	BatchWindow  time.Duration // default 5ms
	CriticalWait time.Duration // bounded wait for user_message/terminal on a full queue, default 100ms
	MaxRowBytes  int           // hard cap on one encoded row, default 512 KiB
	// Logf receives content-free diagnostics (counts and error classes only).
	Logf func(format string, args ...any)

	beforeCommit func() // test seam
}

// Stats are monotonic counters plus the current queue depth.
type Stats struct {
	Enqueued         uint64
	Written          uint64
	Batches          uint64
	Dropped          uint64 // non-critical rows lost to a full queue
	CriticalTimeouts uint64 // user_message/terminal lost after the bounded wait
	GapRows          uint64
	Coalesced        uint64
	StaleFence       uint64
	Duplicates       uint64
	DuplicateMuted   uint64 // rows of a duplicate turn that were not written
	WriteErrors      uint64
	CommitNanosTotal uint64 // time spent inside batch transactions (BEGIN..COMMIT)
	CommitNanosMax   uint64 // slowest single batch
	QueueLen         int
}

type opKind int

const (
	opRow opKind = iota
	opFlush
	opRecover
	opImport
)

type result struct {
	rec Receipt
	n   int
	imp ImportResult
	err error
}

type op struct {
	kind   opKind
	e      Entry
	imp    *LegacyImport // opImport; e.Session names the conversation
	ticket uint64
	ts     int64
	reply  chan result
}

func (o *op) forcesFlush() bool {
	switch o.kind {
	case opFlush, opRecover, opImport:
		return true
	}
	return o.e.Kind == KindTerminal || o.e.Kind == KindUserMessage
}

func critical(kind string) bool { return kind == KindTerminal || kind == KindUserMessage }

type gapState struct {
	count  int
	ticket uint64
}

type sub struct{ ch chan struct{} }

// Journal is safe for concurrent use.
type Journal struct {
	path     string
	opts     Options
	readOnly bool
	fence    uint64

	rdb *sql.DB

	// writer side (nil when readOnly)
	wdb   *sql.DB
	wconn *sql.Conn
	st    stmts

	mu     sync.RWMutex // guards closed and sends on ch
	closed bool
	ch     chan *op
	done   chan struct{}

	ticket atomic.Uint64

	gapMu      sync.Mutex
	gaps       map[string]*gapState
	gapPending atomic.Int32

	subMu     sync.Mutex
	subs      map[string]map[*sub]struct{}
	subClosed bool

	// writer-goroutine-owned state
	cache     map[string]*sessState
	muted     map[string]struct{}
	openKnown map[string]struct{}

	stats struct {
		enqueued, written, batches, dropped, critTimeouts, gapRows,
		coalesced, stale, dups, dupMuted, writeErrs, commitNanos, commitMax atomic.Uint64
	}
	lastLog time.Time
	closeFn sync.Once
	closeEr error
}

func dsn(path string, params string) string {
	u := url.URL{Scheme: "file", Path: path, RawQuery: params}
	return u.String()
}

const writerPragmas = "_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)" +
	"&_pragma=temp_store(MEMORY)&_pragma=cache_size(-16384)&_pragma=journal_size_limit(67108864)&_txlock=immediate"

// WAL + synchronous=NORMAL: a commit is durable against a process crash, and
// only the last few commits can be lost on power failure (never corruption). A
// shadow journal can afford that; the turn path cannot afford an fsync per row.
// temp_store/cache_size keep sorting and page reads off the disk;
// journal_size_limit stops a burst from leaving a huge WAL file behind.
const readerPragmas = "_pragma=busy_timeout(5000)&_pragma=query_only(1)&_pragma=cache_size(-8192)"

// Open opens (creating if needed) the journal at path. If the file carries a
// newer schema than this build understands it is opened read-only: reads work,
// every Append returns ErrReadOnly, nothing on disk changes.
func Open(path string, opts Options) (*Journal, error) {
	if opts.QueueSize <= 0 {
		opts.QueueSize = 8192
	}
	if opts.MaxBatch <= 0 {
		opts.MaxBatch = 256
	}
	if opts.BatchWindow <= 0 {
		opts.BatchWindow = 5 * time.Millisecond
	}
	if opts.CriticalWait <= 0 {
		opts.CriticalWait = 100 * time.Millisecond
	}
	if opts.MaxRowBytes <= 0 {
		opts.MaxRowBytes = 512 << 10
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("chatjournal: %w", err)
	}
	j := &Journal{path: path, opts: opts, gaps: map[string]*gapState{}, subs: map[string]map[*sub]struct{}{},
		cache: map[string]*sessState{}, muted: map[string]struct{}{}, openKnown: map[string]struct{}{}}

	if _, err := os.Stat(path); err == nil {
		newer, err := probeNewerSchema(path)
		if err != nil {
			return nil, err
		}
		if newer {
			rdb, err := sql.Open("sqlite", dsn(path, "mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)"))
			if err != nil {
				return nil, fmt.Errorf("chatjournal: %w", err)
			}
			rdb.SetMaxOpenConns(4)
			j.rdb, j.readOnly = rdb, true
			return j, nil
		}
	}

	wdb, err := sql.Open("sqlite", dsn(path, writerPragmas))
	if err != nil {
		return nil, fmt.Errorf("chatjournal: %w", err)
	}
	wdb.SetMaxOpenConns(1)
	ctx := context.Background()
	wconn, err := wdb.Conn(ctx)
	if err != nil {
		_ = wdb.Close()
		return nil, fmt.Errorf("chatjournal: %w", err)
	}
	fail := func(err error) (*Journal, error) {
		_ = wconn.Close()
		_ = wdb.Close()
		return nil, fmt.Errorf("chatjournal: %w", err)
	}
	if _, err := wconn.ExecContext(ctx, schemaSQL); err != nil {
		return fail(err)
	}
	if _, err := wconn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fail(err)
	}
	gen, err := bumpGeneration(ctx, wconn)
	if err != nil {
		_, _ = wconn.ExecContext(ctx, "ROLLBACK")
		return fail(err)
	}
	if _, err := wconn.ExecContext(ctx, "COMMIT"); err != nil {
		return fail(err)
	}
	j.fence = gen
	if j.st, err = prepareStmts(ctx, wconn); err != nil {
		return fail(err)
	}
	rdb, err := sql.Open("sqlite", dsn(path, readerPragmas))
	if err != nil {
		return fail(err)
	}
	rdb.SetMaxOpenConns(4)
	j.wdb, j.wconn, j.rdb = wdb, wconn, rdb
	j.ch = make(chan *op, opts.QueueSize)
	j.done = make(chan struct{})
	go j.run()
	return j, nil
}

func probeNewerSchema(path string) (bool, error) {
	db, err := sql.Open("sqlite", dsn(path, "mode=ro&_pragma=busy_timeout(5000)"))
	if err != nil {
		return false, fmt.Errorf("chatjournal: %w", err)
	}
	defer db.Close()
	var v string
	err = db.QueryRow(`SELECT value FROM journal_meta WHERE key='schema_version'`).Scan(&v)
	if err != nil {
		// No meta table / no row: an empty or foreign file, handled as new.
		return false, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return false, fmt.Errorf("chatjournal: unreadable schema_version")
	}
	return n > SchemaVersion, nil
}

func bumpGeneration(ctx context.Context, c *sql.Conn) (uint64, error) {
	if _, err := c.ExecContext(ctx, `INSERT OR IGNORE INTO journal_meta(key,value) VALUES('schema_version',?)`, strconv.Itoa(SchemaVersion)); err != nil {
		return 0, err
	}
	if _, err := c.ExecContext(ctx, `INSERT OR IGNORE INTO journal_meta(key,value) VALUES('writer_generation','0')`); err != nil {
		return 0, err
	}
	if _, err := c.ExecContext(ctx, `UPDATE journal_meta SET value=CAST(value AS INTEGER)+1 WHERE key='writer_generation'`); err != nil {
		return 0, err
	}
	var v string
	if err := c.QueryRowContext(ctx, `SELECT value FROM journal_meta WHERE key='writer_generation'`).Scan(&v); err != nil {
		return 0, err
	}
	n, err := strconv.ParseUint(v, 10, 64)
	return n, err
}

// ReadOnly reports whether the file carries a newer schema than this build.
func (j *Journal) ReadOnly() bool { return j.readOnly }

// Fence is this journal instance's write authority: it increases on every Open
// of the same file, so a lingering older process cannot overwrite a newer one.
func (j *Journal) Fence() uint64 { return j.fence }

// Stats returns a snapshot of the counters.
func (j *Journal) Stats() Stats {
	s := Stats{
		Enqueued: j.stats.enqueued.Load(), Written: j.stats.written.Load(), Batches: j.stats.batches.Load(),
		Dropped: j.stats.dropped.Load(), CriticalTimeouts: j.stats.critTimeouts.Load(), GapRows: j.stats.gapRows.Load(),
		Coalesced: j.stats.coalesced.Load(), StaleFence: j.stats.stale.Load(), Duplicates: j.stats.dups.Load(),
		DuplicateMuted: j.stats.dupMuted.Load(), WriteErrors: j.stats.writeErrs.Load(),
		CommitNanosTotal: j.stats.commitNanos.Load(), CommitNanosMax: j.stats.commitMax.Load(),
	}
	if j.ch != nil {
		s.QueueLen = len(j.ch)
	}
	return s
}

func (j *Journal) logf(format string, args ...any) {
	if j.opts.Logf != nil {
		j.opts.Logf(format, args...)
	}
}

func validEntry(e *Entry) bool {
	if e.Session == "" || len(e.Session) > 256 {
		return false
	}
	switch e.Kind {
	case KindUserMessage, KindItem, KindTerminal, KindGap, KindEpoch:
		return true
	}
	return false
}

// Append queues e. It never touches the disk and never blocks beyond a short,
// bounded wait for critical rows (user_message, terminal) when the queue is
// full. A full queue drops the row, bumps a counter and records a gap, and
// returns ErrQueueFull; the caller must treat every error as non-fatal.
func (j *Journal) Append(e Entry) error {
	if j.readOnly {
		return ErrReadOnly
	}
	if !validEntry(&e) {
		return ErrInvalid
	}
	return j.enqueue(&op{kind: opRow, e: e}, false, nil)
}

// AppendSync queues e and waits for the commit result (stale fence, duplicate
// client_message_id, size violations surface here). For tests and low-rate
// callers; it waits for queue space instead of dropping.
func (j *Journal) AppendSync(ctx context.Context, e Entry) (Receipt, error) {
	if j.readOnly {
		return Receipt{}, ErrReadOnly
	}
	if !validEntry(&e) {
		return Receipt{}, ErrInvalid
	}
	o := &op{kind: opRow, e: e, reply: make(chan result, 1)}
	if err := j.enqueue(o, true, ctx); err != nil {
		return Receipt{}, err
	}
	select {
	case r := <-o.reply:
		return r.rec, r.err
	case <-ctx.Done():
		return Receipt{}, ctx.Err()
	}
}

// Flush commits everything queued before it.
func (j *Journal) Flush(ctx context.Context) error {
	if j.readOnly {
		return nil
	}
	o := &op{kind: opFlush, reply: make(chan result, 1)}
	if err := j.enqueue(o, true, ctx); err != nil {
		return err
	}
	select {
	case r := <-o.reply:
		return r.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// RecoverInterrupted closes every turn that has no terminal row: unfinished
// tool calls are marked canceled, pending approvals stale, and a terminal
// "interrupted" row ends the turn. Returns how many turns were closed.
func (j *Journal) RecoverInterrupted(ctx context.Context) (int, error) {
	if j.readOnly {
		return 0, ErrReadOnly
	}
	o := &op{kind: opRecover, reply: make(chan result, 1)}
	if err := j.enqueue(o, true, ctx); err != nil {
		return 0, err
	}
	select {
	case r := <-o.reply:
		return r.n, r.err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func (j *Journal) enqueue(o *op, wait bool, ctx context.Context) error {
	o.ticket = j.ticket.Add(1)
	o.ts = time.Now().UnixMilli()
	j.mu.RLock()
	defer j.mu.RUnlock()
	if j.closed {
		return ErrClosed
	}
	select {
	case j.ch <- o:
		j.countEnqueued(o)
		return nil
	default:
	}
	if wait {
		select {
		case j.ch <- o:
			j.countEnqueued(o)
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if critical(o.e.Kind) {
		t := time.NewTimer(j.opts.CriticalWait)
		defer t.Stop()
		select {
		case j.ch <- o:
			j.countEnqueued(o)
			return nil
		case <-t.C:
			j.stats.critTimeouts.Add(1)
		}
	} else {
		j.stats.dropped.Add(1)
	}
	j.noteGap(o.e.Session, o.ticket)
	return ErrQueueFull
}

// countEnqueued counts producer rows only; Flush/Recover control ops are not rows.
func (j *Journal) countEnqueued(o *op) {
	if o.kind == opRow {
		j.stats.enqueued.Add(1)
	}
}

func (j *Journal) noteGap(session string, ticket uint64) {
	j.gapMu.Lock()
	g := j.gaps[session]
	if g == nil {
		g = &gapState{ticket: ticket}
		j.gaps[session] = g
		j.gapPending.Add(1)
	}
	g.count++
	j.gapMu.Unlock()
}

// takeGap removes and returns the pending gap of session if it was recorded
// before ticket (every ticket when ticket is 0).
func (j *Journal) takeGap(session string, ticket uint64) (int, bool) {
	if j.gapPending.Load() == 0 {
		return 0, false
	}
	j.gapMu.Lock()
	defer j.gapMu.Unlock()
	g := j.gaps[session]
	if g == nil || (ticket != 0 && g.ticket > ticket) {
		return 0, false
	}
	delete(j.gaps, session)
	j.gapPending.Add(-1)
	return g.count, true
}

func (j *Journal) pendingGapSessions() []string {
	if j.gapPending.Load() == 0 {
		return nil
	}
	j.gapMu.Lock()
	defer j.gapMu.Unlock()
	out := make([]string, 0, len(j.gaps))
	for s := range j.gaps {
		out = append(out, s)
	}
	return out
}

// Subscribe returns a channel that receives a (coalesced) signal after every
// commit that touched session. cancel releases it. The channel is closed when
// the journal closes.
func (j *Journal) Subscribe(session string) (<-chan struct{}, func()) {
	s := &sub{ch: make(chan struct{}, 1)}
	j.subMu.Lock()
	if j.subClosed {
		close(s.ch)
		j.subMu.Unlock()
		return s.ch, func() {}
	}
	if j.subs[session] == nil {
		j.subs[session] = map[*sub]struct{}{}
	}
	j.subs[session][s] = struct{}{}
	j.subMu.Unlock()
	return s.ch, func() {
		j.subMu.Lock()
		if m := j.subs[session]; m != nil {
			delete(m, s)
			if len(m) == 0 {
				delete(j.subs, session)
			}
		}
		j.subMu.Unlock()
	}
}

func (j *Journal) notify(sessions []string) {
	j.subMu.Lock()
	defer j.subMu.Unlock()
	for _, id := range sessions {
		for s := range j.subs[id] {
			select {
			case s.ch <- struct{}{}:
			default:
			}
		}
	}
}

// Close flushes the queue (bounded by ctx) and closes the files. It is safe to
// call more than once.
func (j *Journal) Close(ctx context.Context) error {
	j.closeFn.Do(func() { j.closeEr = j.close(ctx) })
	return j.closeEr
}

func (j *Journal) close(ctx context.Context) error {
	if j.readOnly {
		return j.rdb.Close()
	}
	j.mu.Lock()
	j.closed = true
	close(j.ch)
	j.mu.Unlock()
	var err error
	select {
	case <-j.done:
	case <-ctx.Done():
		// The writer is still draining; leave the files to it rather than
		// closing them underneath an open transaction.
		err = fmt.Errorf("chatjournal: flush on close: %w", ctx.Err())
		j.closeSubs()
		return err
	}
	j.closeSubs()
	for _, c := range []func() error{j.st.close, j.wconn.Close, j.wdb.Close, j.rdb.Close} {
		if e := c(); e != nil && err == nil {
			err = e
		}
	}
	return err
}

func (j *Journal) closeSubs() {
	j.subMu.Lock()
	defer j.subMu.Unlock()
	if j.subClosed {
		return
	}
	j.subClosed = true
	for _, m := range j.subs {
		for s := range m {
			close(s.ch)
		}
	}
	j.subs = map[string]map[*sub]struct{}{}
}
