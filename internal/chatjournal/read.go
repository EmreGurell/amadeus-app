package chatjournal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// Reset is the typed answer to a cursor the journal cannot honour. There is no
// partial replay: the client rebuilds from the start of the current epoch.
type Reset struct {
	Reason   string `json:"reason"`
	Epoch    int64  `json:"epoch"`
	FirstSeq int64  `json:"first_seq"` // rows with seq <= FirstSeq no longer exist (0: nothing was removed)
	LastSeq  int64  `json:"last_seq"`
}

// Page is one read result. Reset is set instead of Rows when the cursor is bad.
type Page struct {
	Epoch   int64 `json:"epoch"`
	LastSeq int64 `json:"last_seq"` // highest committed seq of the epoch at read time
	Rows    []Row `json:"rows"`
	NextSeq int64 `json:"next_seq"` // cursor to continue from
	More    bool  `json:"more"`
	Reset   *Reset
}

// Read returns rows of session after seq `after` in epoch `epoch`.
// epoch 0 means "the current epoch" and is only valid together with after 0.
// It reads on its own connection, so it never waits for the writer.
func (j *Journal) Read(ctx context.Context, session string, epoch, after int64, maxRows, maxBytes int) (Page, error) {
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

	var cur, next, floor int64
	err = tx.QueryRowContext(ctx, `SELECT epoch,next_seq,floor_seq FROM journal_sessions WHERE session_id=?`, session).Scan(&cur, &next, &floor)
	if errors.Is(err, sql.ErrNoRows) {
		switch {
		case epoch != 0:
			return Page{Reset: &Reset{Reason: ResetEpochMismatch}}, nil
		case after > 0:
			return Page{Reset: &Reset{Reason: ResetCursorAhead}}, nil
		}
		return Page{Rows: []Row{}}, nil
	}
	if err != nil {
		return Page{}, err
	}
	last := next - 1
	reset := func(reason string) (Page, error) {
		return Page{Epoch: cur, LastSeq: last, Reset: &Reset{Reason: reason, Epoch: cur, FirstSeq: floor, LastSeq: last}}, nil
	}
	if epoch != cur && !(epoch == 0 && after == 0) {
		return reset(ResetEpochMismatch)
	}
	if after > last {
		return reset(ResetCursorAhead)
	}
	if after < floor {
		return reset(ResetCursorCompacted)
	}

	return readRows(ctx, tx, session, cur, after, last, maxRows, maxBytes)
}

// readRows pages rows of one epoch after seq `after`; last is the epoch's highest committed seq.
func readRows(ctx context.Context, tx *sql.Tx, session string, epoch, after, last int64, maxRows, maxBytes int) (Page, error) {
	rs, err := tx.QueryContext(ctx, `SELECT seq,ts,row_json FROM journal_rows WHERE session_id=? AND epoch=? AND seq>? ORDER BY seq LIMIT ?`,
		session, epoch, after, maxRows)
	if err != nil {
		return Page{}, err
	}
	defer rs.Close()
	page := Page{Epoch: epoch, LastSeq: last, Rows: make([]Row, 0, 16), NextSeq: after}
	bytes := 0
	for rs.Next() {
		var seq, ts int64
		var raw string
		if err := rs.Scan(&seq, &ts, &raw); err != nil {
			return Page{}, err
		}
		if len(page.Rows) > 0 && bytes+len(raw) > maxBytes {
			break
		}
		var body rowBody
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			return Page{}, fmt.Errorf("chatjournal: undecodable row %d", seq)
		}
		page.Rows = append(page.Rows, Row{SessionID: session, Epoch: epoch, Seq: seq, TS: ts, Kind: body.Kind, Fence: body.Fence,
			TurnID: body.TurnID, ItemID: body.ItemID, Revision: body.Revision, ClientMessageID: body.ClientMessageID, Data: body.Data})
		bytes += len(raw)
		page.NextSeq = seq
	}
	if err := rs.Err(); err != nil {
		return Page{}, err
	}
	page.More = page.NextSeq < last
	return page, nil
}
