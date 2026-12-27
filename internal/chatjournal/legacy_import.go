package chatjournal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Legacy import: a conversation that existed before the journal did is put
// into it by its owner (the caller that can read the old store), as a fresh
// epoch.
//
// Rules (taken from the Orca review, rules only):
//   - the result is a new epoch with reason "legacy_import"; imported identities
//     cannot share the structural seq space of the epoch they follow;
//   - every old record keeps a fixed identity, "legacy:<old stable id>" (scoped
//     by the session), so importing the same record again maps to the same row
//     identity;
//   - imported history belongs to no live writer: its rows carry fence 0, and an
//     old record that claims to be running is closed as canceled/stale;
//   - the epoch row carries a history_origin annotation (kind, source, version,
//     time, tip = number of imported records); an annotation this build does not
//     understand is kept raw;
//   - the import is bounded: when the history does not fit only its tail is kept
//     and the epoch row says so (truncated_head, dropped);
//   - the same source is never imported twice for one session (journal_imports):
//     the second request is answered, not applied.
//
// Deliberate difference from Orca: the previous epoch's rows are NOT deleted.
// They stay in journal_rows as an archive that only ReadArchive (an explicit
// epoch) returns. Deleting would turn a mistaken or partial import into
// unrecoverable data loss, and the rows cost little.

// Import reasons and origin kinds.
const (
	EpochSessionCreated = "session_created"
	EpochLegacyImport   = "legacy_import"

	// LegacyIDPrefix names the identity space of imported records.
	LegacyIDPrefix = "legacy:"

	// KnownSourceVersion is the only history_origin schema this build parses.
	KnownSourceVersion = 1

	// DefaultImportMaxBytes bounds the encoded size of one import. Larger
	// histories keep their tail. (Documented limit, not tuned: raising it only
	// costs disk and a longer first read.)
	DefaultImportMaxBytes = 8 << 20
	// MaxImportRecords bounds how many records one import may carry.
	MaxImportRecords = 50000

	legacyUnfinishedNote = "legacy_unfinished"
)

// ErrTurnActive is returned when the conversation has a turn without a
// terminal row: its writer must not race the import.
var ErrTurnActive = errors.New("journal_turn_active")

// LegacyRecord is one old record. Kind is KindUserMessage (Data is a
// UserMessageData) or KindItem (Data is an ItemData).
type LegacyRecord struct {
	ID              string // the old stable id
	Kind            string
	TurnID          string
	ClientMessageID string
	Data            any
}

// LegacyImport is a whole old history from one source.
type LegacyImport struct {
	Source        string
	SourceVersion int
	SourceTip     json.RawMessage // opaque, caller-defined (message count / last id); kept in the origin
	Records       []LegacyRecord
	MaxBytes      int // 0: DefaultImportMaxBytes
}

// ImportResult says what happened. Imported is false when the same source had
// already been imported (Reason "already_imported", Epoch/Tip of that import).
type ImportResult struct {
	Imported      bool   `json:"imported"`
	Reason        string `json:"reason,omitempty"`
	Epoch         int64  `json:"epoch"`
	Tip           int    `json:"tip"`
	Dropped       int    `json:"dropped"`
	TruncatedHead bool   `json:"truncated_head"`
}

// HistoryOrigin is the annotation on a non-"session_created" epoch row.
type HistoryOrigin struct {
	Kind          string          `json:"kind"`
	Source        string          `json:"source"`
	SourceVersion int             `json:"source_version"`
	ImportedAt    int64           `json:"imported_at"`
	Tip           int             `json:"tip"`
	SourceTip     json.RawMessage `json:"source_tip,omitempty"`
	TruncatedHead bool            `json:"truncated_head,omitempty"`
	Dropped       int             `json:"dropped,omitempty"`
}

type epochRowData struct {
	Reason string         `json:"reason"`
	Origin *HistoryOrigin `json:"history_origin,omitempty"`
}

// ParseEpochData reads an epoch row's data. An origin of a kind or version this
// build does not know is returned as raw bytes (origin nil) instead of being
// reinterpreted or dropped.
func ParseEpochData(data json.RawMessage) (reason string, origin *HistoryOrigin, raw json.RawMessage) {
	var probe struct {
		Reason string          `json:"reason"`
		Origin json.RawMessage `json:"history_origin"`
	}
	if json.Unmarshal(data, &probe) != nil {
		return "", nil, nil
	}
	if len(probe.Origin) == 0 || string(probe.Origin) == "null" {
		return probe.Reason, nil, nil
	}
	var o HistoryOrigin
	if json.Unmarshal(probe.Origin, &o) != nil || o.Kind != EpochLegacyImport || o.SourceVersion != KnownSourceVersion {
		return probe.Reason, nil, probe.Origin
	}
	return probe.Reason, &o, nil
}

// ImportLegacy imports in as a new epoch of session. It waits for the commit.
func (j *Journal) ImportLegacy(ctx context.Context, session string, in LegacyImport) (ImportResult, error) {
	if j.readOnly {
		return ImportResult{}, ErrReadOnly
	}
	if session == "" || len(session) > 256 || !validImport(&in) {
		return ImportResult{}, ErrInvalid
	}
	o := &op{kind: opImport, e: Entry{Session: session}, imp: &in, reply: make(chan result, 1)}
	if err := j.enqueue(o, true, ctx); err != nil {
		return ImportResult{}, err
	}
	select {
	case r := <-o.reply:
		return r.imp, r.err
	case <-ctx.Done():
		return ImportResult{}, ctx.Err()
	}
}

func validImport(in *LegacyImport) bool {
	if in.Source == "" || len(in.Source) > 64 || in.SourceVersion < 1 || len(in.Records) == 0 || len(in.Records) > MaxImportRecords {
		return false
	}
	if len(in.SourceTip) > 256 || (len(in.SourceTip) > 0 && !json.Valid(in.SourceTip)) {
		return false
	}
	for i := range in.Records {
		r := &in.Records[i]
		if r.ID == "" || len(r.ID) > 256 || len(r.TurnID) > 256 || len(r.ClientMessageID) > 256 {
			return false
		}
		if r.Kind != KindUserMessage && r.Kind != KindItem {
			return false
		}
	}
	return true
}

// encodedRecord is a record ready to be written.
type encodedRecord struct {
	LegacyRecord
	data json.RawMessage
	size int
}

// prepareLegacy dedupes by id (first position, last content), closes states no
// writer will ever finish, and encodes. Records that cannot be encoded or are
// over the row cap are counted as skipped.
func (j *Journal) prepareLegacy(in *LegacyImport) (recs []encodedRecord, skipped int) {
	index := map[string]int{}
	for _, r := range in.Records {
		if r.Kind == KindItem {
			if d, ok := r.Data.(ItemData); ok {
				switch {
				case d.Type == TypeToolCall && d.Status == StatusRunning:
					d.Status, d.Note = StatusCanceled, legacyUnfinishedNote
				case d.Type == TypeApproval && d.Status == StatusPending:
					d.Status, d.Note = StatusStale, legacyUnfinishedNote
				}
				r.Data = d
			}
		}
		data, err := encodeData(r.Data)
		if err != nil || len(data) > j.opts.MaxRowBytes {
			skipped++
			continue
		}
		e := encodedRecord{LegacyRecord: r, data: data, size: len(data) + len(r.ID) + len(r.TurnID) + len(r.ClientMessageID) + 96}
		if i, ok := index[r.ID]; ok {
			recs[i] = e
			continue
		}
		index[r.ID] = len(recs)
		recs = append(recs, e)
	}
	return recs, skipped
}

// importLegacy runs inside the writer's transaction. The first return is the
// result, the second a per-request rejection, the third a database failure.
func (j *Journal) importLegacy(b *batch, o *op) (ImportResult, error, error) {
	session, in := o.e.Session, o.imp

	st, exists, err := j.loadState(b, session)
	if err != nil {
		return ImportResult{}, nil, err
	}
	if exists && j.fence < st.fence {
		j.stats.stale.Add(1)
		return ImportResult{}, ErrStaleFence, nil
	}

	var prevEpoch int64
	var prevTip int
	err = j.wconn.QueryRowContext(b.ctx, `SELECT epoch,tip FROM journal_imports WHERE session_id=? AND source=?`, session, in.Source).Scan(&prevEpoch, &prevTip)
	if err == nil {
		return ImportResult{Imported: false, Reason: "already_imported", Epoch: prevEpoch, Tip: prevTip}, nil, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ImportResult{}, nil, err
	}

	var open int
	err = j.wconn.QueryRowContext(b.ctx, `SELECT COUNT(*) FROM journal_open_turns WHERE session_id=?`, session).Scan(&open)
	if err != nil {
		return ImportResult{}, nil, err
	}
	if open > 0 {
		return ImportResult{}, ErrTurnActive, nil
	}

	recs, skipped := j.prepareLegacy(in)
	if len(recs) == 0 {
		return ImportResult{}, ErrInvalid, nil
	}
	budget := in.MaxBytes
	if budget <= 0 {
		budget = DefaultImportMaxBytes
	}
	keepFrom, used := len(recs), 0
	for keepFrom > 0 {
		if used+recs[keepFrom-1].size > budget && keepFrom < len(recs) {
			break
		}
		used += recs[keepFrom-1].size
		keepFrom--
	}
	kept := recs[keepFrom:]
	dropped := keepFrom + skipped
	truncated := keepFrom > 0

	now := time.Now().UnixMilli()
	if !exists {
		st = &sessState{epoch: 1, next: 1}
		if _, err := j.st.newSession.ExecContext(b.ctx, session, st.epoch, st.next, 0, now, now); err != nil {
			return ImportResult{}, nil, err
		}
		j.cache[session] = st
	} else {
		st.epoch++
		st.next, st.floor = 1, 0
		if _, err := j.wconn.ExecContext(b.ctx, `UPDATE journal_sessions SET epoch=?, next_seq=1, floor_seq=0 WHERE session_id=?`, st.epoch, session); err != nil {
			return ImportResult{}, nil, err
		}
	}
	b.touch(session)

	origin := HistoryOrigin{Kind: EpochLegacyImport, Source: in.Source, SourceVersion: in.SourceVersion, ImportedAt: now,
		Tip: len(kept), SourceTip: in.SourceTip, TruncatedHead: truncated, Dropped: dropped}
	epochData, err := json.Marshal(epochRowData{Reason: EpochLegacyImport, Origin: &origin})
	if err != nil {
		return ImportResult{}, nil, err
	}
	// Fence 0 on every imported row, the epoch row included: no live writer owns this history.
	if _, err := j.put(b, st, session, rowBody{Kind: KindEpoch, Fence: 0, Data: epochData}, now); err != nil {
		return ImportResult{}, nil, err
	}
	for _, r := range kept {
		seq := st.next
		body := rowBody{Kind: r.Kind, Fence: 0, TurnID: r.TurnID, ItemID: LegacyIDPrefix + r.ID, ClientMessageID: r.ClientMessageID, Data: r.data}
		if r.Kind == KindItem {
			body.Revision = 1
		}
		if _, err := j.put(b, st, session, body, now); err != nil {
			return ImportResult{}, nil, err
		}
		if r.Kind == KindUserMessage && r.ClientMessageID != "" {
			// Point the submission at the imported row: a replay of that client id is a
			// duplicate of the history, wherever it was first journaled.
			if _, err := j.wconn.ExecContext(b.ctx, `INSERT INTO journal_submissions(session_id,client_message_id,epoch,seq) VALUES(?,?,?,?)
				ON CONFLICT(session_id,client_message_id) DO UPDATE SET epoch=excluded.epoch, seq=excluded.seq`,
				session, r.ClientMessageID, st.epoch, seq); err != nil {
				return ImportResult{}, nil, err
			}
		}
	}
	if _, err := j.wconn.ExecContext(b.ctx, `INSERT INTO journal_imports(session_id,source,epoch,tip,imported_ts) VALUES(?,?,?,?,?)`,
		session, in.Source, st.epoch, len(kept), now); err != nil {
		return ImportResult{}, nil, err
	}
	return ImportResult{Imported: true, Epoch: st.epoch, Tip: len(kept), Dropped: dropped, TruncatedHead: truncated}, nil, nil
}

// loadState is state() without creating the session: exists says whether the
// journal already knows it.
func (j *Journal) loadState(b *batch, session string) (*sessState, bool, error) {
	if st, ok := j.cache[session]; ok {
		return st, true, nil
	}
	st := &sessState{}
	err := j.st.loadSession.QueryRowContext(b.ctx, session).Scan(&st.epoch, &st.next, &st.floor, &st.fence)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	j.cache[session] = st
	return st, true, nil
}

// ReadArchive returns rows of a strictly older epoch of session. The default
// Read never does: it serves the current epoch only, and an old-epoch cursor
// gets epoch_mismatch. Archive reads exist so an import (or a future compaction)
// does not make earlier rows unreachable. An epoch that is not older than the
// current one, or that does not exist, answers epoch_mismatch.
func (j *Journal) ReadArchive(ctx context.Context, session string, epoch, after int64, maxRows, maxBytes int) (Page, error) {
	if maxRows <= 0 {
		maxRows = 200
	}
	if maxBytes <= 0 {
		maxBytes = 256 << 10
	}
	tx, err := j.rdb.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Page{}, err
	}
	defer tx.Rollback()

	var cur int64
	err = tx.QueryRowContext(ctx, `SELECT epoch FROM journal_sessions WHERE session_id=?`, session).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (epoch < 1 || epoch >= cur)) {
		return Page{Epoch: cur, Reset: &Reset{Reason: ResetEpochMismatch, Epoch: cur}}, nil
	}
	if err != nil {
		return Page{}, err
	}
	var last int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0) FROM journal_rows WHERE session_id=? AND epoch=?`, session, epoch).Scan(&last); err != nil {
		return Page{}, err
	}
	if last == 0 {
		return Page{Epoch: cur, Reset: &Reset{Reason: ResetEpochMismatch, Epoch: cur}}, nil
	}
	if after > last {
		return Page{Epoch: epoch, LastSeq: last, Reset: &Reset{Reason: ResetCursorAhead, Epoch: epoch, LastSeq: last}}, nil
	}
	return readRows(ctx, tx, session, epoch, after, last, maxRows, maxBytes)
}
