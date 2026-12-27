package chatjournal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// Bounds of ReadTurn's answer. A turn's text items are snapshots repeated on
// every revision, so the turn is answered with each item once (its last
// revision): what is bounded is the distinct rows and their bytes, and the
// rows scanned to find the turn's end.
const (
	MaxTurnRows  = 2000
	MaxTurnBytes = 4 << 20
	maxTurnScan  = 200_000
)

// ErrTurnNotFound: no turn of the session opened with that client_message_id.
var ErrTurnNotFound = errors.New("chatjournal: turn not found")

// TurnPage is one turn, as ReadTurn reads it.
type TurnPage struct {
	Epoch  int64
	TurnID string
	// Rows are the turn's opening user message, then its rows in seq order:
	// each item once, at the place its first revision took, with its last
	// revision's content; mid-turn user messages; gap rows written inside the
	// turn (rows lost to a full queue); the terminal row last.
	Rows []Row
	// Complete: the turn's terminal row is there (the turn ended, or was
	// closed as interrupted when the gateway started again).
	Complete bool
	// Truncated: items after the bounds were left out (the terminal row never is).
	Truncated bool
}

// ReadTurn reads the turn of session whose opening user message carried
// clientMessageID (a client's message id, or the gateway's own
// resume:<limit turn>), found through the journal's submission index. It
// reads on its own connection, so it never waits for the writer.
func (j *Journal) ReadTurn(ctx context.Context, session, clientMessageID string) (TurnPage, error) {
	return j.readTurn(ctx, session, clientMessageID, nil)
}

// readTurn is ReadTurn; held, when set, is told each time the bytes the read
// keeps in memory change (a test seam measuring that they stay bounded).
func (j *Journal) readTurn(ctx context.Context, session, clientMessageID string, held func(bytes int)) (TurnPage, error) {
	tx, err := j.rdb.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return TurnPage{}, err
	}
	defer tx.Rollback()

	var epoch, seq int64
	err = tx.QueryRowContext(ctx, `SELECT epoch,seq FROM journal_submissions WHERE session_id=? AND client_message_id=?`,
		session, clientMessageID).Scan(&epoch, &seq)
	if errors.Is(err, sql.ErrNoRows) {
		return TurnPage{}, ErrTurnNotFound
	}
	if err != nil {
		return TurnPage{}, err
	}
	var openerTS int64
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT ts,row_json FROM journal_rows WHERE session_id=? AND epoch=? AND seq=?`,
		session, epoch, seq).Scan(&openerTS, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return TurnPage{}, ErrTurnNotFound
	}
	if err != nil {
		return TurnPage{}, err
	}
	var opener rowBody
	if json.Unmarshal([]byte(raw), &opener) != nil || opener.Kind != KindUserMessage || opener.TurnID == "" ||
		opener.ClientMessageID != clientMessageID {
		return TurnPage{}, ErrTurnNotFound
	}
	toRow := func(seq, ts int64, b rowBody) Row {
		return Row{SessionID: session, Epoch: epoch, Seq: seq, TS: ts, Kind: b.Kind, Fence: b.Fence, TurnID: b.TurnID,
			ItemID: b.ItemID, Revision: b.Revision, ClientMessageID: b.ClientMessageID, Data: b.Data}
	}
	page := TurnPage{Epoch: epoch, TurnID: opener.TurnID}
	type slot struct {
		row  Row
		size int
	}
	// The bounds hold while reading: what is kept (the slots, the opener among
	// them, and the terminal row) never passes MaxTurnRows rows and
	// MaxTurnBytes plus one terminal row. Once a row does not fit, no later row
	// is kept (the answer stays a prefix of the turn); the scan goes on only to
	// find the terminal row and the last revisions of the items already kept.
	slots := []slot{{row: toRow(seq, openerTS, opener), size: len(raw)}}
	heldBytes := len(raw)
	note := func() {
		if held != nil {
			held(heldBytes)
		}
	}
	note()
	byItem := map[string]int{}
	full := false
	keep := func(sl slot) {
		if full || len(slots) >= MaxTurnRows-1 || heldBytes+sl.size > MaxTurnBytes {
			full = true
			page.Truncated = true
			return
		}
		slots = append(slots, sl)
		heldBytes += sl.size
		note()
	}

	rs, err := tx.QueryContext(ctx, `SELECT seq,ts,row_json FROM journal_rows WHERE session_id=? AND epoch=? AND seq>? ORDER BY seq LIMIT ?`,
		session, epoch, seq, maxTurnScan)
	if err != nil {
		return TurnPage{}, err
	}
	defer rs.Close()
	var terminal *slot
	for rs.Next() {
		var s, ts int64
		var body string
		if err := rs.Scan(&s, &ts, &body); err != nil {
			return TurnPage{}, err
		}
		var b rowBody
		if err := json.Unmarshal([]byte(body), &b); err != nil {
			return TurnPage{}, fmt.Errorf("chatjournal: undecodable row %d", s)
		}
		switch {
		case b.Kind == KindGap:
			// Gap rows carry no turn: one written while this turn ran stands for
			// rows lost from it (a chat runs one turn at a time).
			keep(slot{row: toRow(s, ts, b), size: len(body)})
		case b.TurnID != opener.TurnID:
			// Another turn's row, or an epoch row.
		case b.Kind == KindTerminal:
			terminal = &slot{row: toRow(s, ts, b), size: len(body)}
			heldBytes += len(body)
			note()
		case b.Kind == KindItem && b.ItemID != "":
			if at, ok := byItem[b.ItemID]; ok {
				if b.Revision >= slots[at].row.Revision {
					if grown := heldBytes - slots[at].size + len(body); grown <= MaxTurnBytes {
						first := slots[at].row.Seq
						slots[at] = slot{row: toRow(first, ts, b), size: len(body)}
						heldBytes = grown
						note()
					} else {
						// The last revision does not fit: the item keeps the
						// revision it has, and the answer says it is cut.
						page.Truncated = true
					}
				}
				continue
			}
			if !full {
				keep(slot{row: toRow(s, ts, b), size: len(body)})
				if !full {
					byItem[b.ItemID] = len(slots) - 1
				}
			}
		default:
			keep(slot{row: toRow(s, ts, b), size: len(body)})
		}
		if terminal != nil {
			break
		}
	}
	if err := rs.Err(); err != nil {
		return TurnPage{}, err
	}

	budget := MaxTurnBytes
	if terminal != nil {
		budget -= terminal.size
	}
	for i, sl := range slots {
		// The opener always goes; the rest while they fit.
		if i > 0 && (len(page.Rows) >= MaxTurnRows-1 || sl.size > budget) {
			page.Truncated = true
			break
		}
		budget -= sl.size
		page.Rows = append(page.Rows, sl.row)
	}
	if terminal != nil {
		page.Rows = append(page.Rows, terminal.row)
		page.Complete = true
	}
	return page, nil
}
