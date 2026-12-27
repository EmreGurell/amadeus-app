package chatjournal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type sessState struct {
	epoch, next, floor int64
	fence              uint64
}

// rowBody is what row_json stores; the identity columns live beside it.
type rowBody struct {
	Kind            string          `json:"kind"`
	Fence           uint64          `json:"fence"`
	TurnID          string          `json:"turn_id,omitempty"`
	ItemID          string          `json:"item_id,omitempty"`
	Revision        int             `json:"revision,omitempty"`
	ClientMessageID string          `json:"client_message_id,omitempty"`
	Data            json.RawMessage `json:"data,omitempty"`
}

type batch struct {
	ctx     context.Context
	touched []string
	seen    map[string]struct{}
	results []result // parallel to the batch's ops
	written int
	gaps    int
}

func (b *batch) touch(s string) {
	if _, ok := b.seen[s]; !ok {
		b.seen[s] = struct{}{}
		b.touched = append(b.touched, s)
	}
}

// fatal marks a database error: the whole batch is rolled back.
type fatal struct{ error }

func (j *Journal) run() {
	defer close(j.done)
	pending := make([]*op, 0, j.opts.MaxBatch)
	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		<-timer.C
	}
	for {
		first, ok := <-j.ch
		if !ok {
			return
		}
		pending = append(pending[:0], first)
		drain := func() {
			for len(pending) < j.opts.MaxBatch {
				select {
				case o, ok := <-j.ch:
					if !ok {
						return
					}
					pending = append(pending, o)
				default:
					return
				}
			}
		}
		if first.forcesFlush() {
			drain()
		} else {
			timer.Reset(j.opts.BatchWindow)
		collect:
			for len(pending) < j.opts.MaxBatch {
				select {
				case o, ok := <-j.ch:
					if !ok {
						break collect
					}
					pending = append(pending, o)
					if o.forcesFlush() {
						drain()
						break collect
					}
				case <-timer.C:
					break collect
				}
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}
		j.commit(pending)
		for i := range pending {
			pending[i] = nil
		}
	}
}

// coalesce keeps, per (session, item), the position of the first row and the
// content of the last revision. A snapshot of revision N+1 subsumes N, so the
// transcript never shrinks and the disk sees one row instead of many.
func (j *Journal) coalesce(in []*op) []*op {
	out := make([]*op, 0, len(in))
	idx := map[string]int{}
	for _, o := range in {
		if o.kind != opRow || o.e.Kind != KindItem || o.e.ItemID == "" {
			out = append(out, o)
			continue
		}
		key := o.e.Session + "\x00" + o.e.ItemID
		if i, ok := idx[key]; ok && o.e.Revision >= out[i].e.Revision {
			out[i].e.Data, out[i].e.Revision, out[i].ts = o.e.Data, o.e.Revision, o.ts
			j.stats.coalesced.Add(1)
			continue
		}
		idx[key] = len(out)
		out = append(out, o)
	}
	return out
}

func (j *Journal) commit(in []*op) {
	if j.opts.beforeCommit != nil {
		j.opts.beforeCommit()
	}
	ops := j.coalesce(in)
	began := time.Now()
	defer func() {
		d := uint64(time.Since(began))
		j.stats.commitNanos.Add(d)
		for {
			cur := j.stats.commitMax.Load()
			if d <= cur || j.stats.commitMax.CompareAndSwap(cur, d) {
				return
			}
		}
	}()
	b := &batch{ctx: context.Background(), seen: map[string]struct{}{}, results: make([]result, len(ops))}

	err := j.exec(b, "BEGIN IMMEDIATE")
	if err == nil {
		err = j.applyAll(b, ops)
	}
	if err == nil {
		err = j.saveSessions(b)
	}
	if err == nil {
		err = j.exec(b, "COMMIT")
	}
	if err != nil {
		_, _ = j.wconn.ExecContext(b.ctx, "ROLLBACK")
		// Cached cursors may point past rows that were rolled back.
		j.cache = map[string]*sessState{}
		j.openKnown = map[string]struct{}{}
		j.stats.writeErrs.Add(uint64(len(ops)))
		for i := range b.results {
			if b.results[i].err == nil {
				b.results[i].err = err
			}
		}
		j.logf("chatjournal: batch of %d rows failed: %v", len(ops), errClass(err))
	} else {
		j.stats.written.Add(uint64(b.written))
		j.stats.gapRows.Add(uint64(b.gaps))
		j.stats.batches.Add(1)
	}
	for i, o := range ops {
		if o.reply != nil {
			o.reply <- b.results[i]
		}
	}
	if err == nil {
		j.notify(b.touched)
	}
	j.maybeLog()
}

func errClass(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case err == nil:
		return "none"
	}
	return "sql_error"
}

func (j *Journal) maybeLog() {
	if j.opts.Logf == nil || time.Since(j.lastLog) < 10*time.Second {
		return
	}
	s := j.Stats()
	if s.Dropped+s.CriticalTimeouts+s.WriteErrors+s.StaleFence == 0 {
		return
	}
	j.lastLog = time.Now()
	j.logf("chatjournal: dropped=%d critical_timeouts=%d write_errors=%d stale_fence=%d gap_rows=%d queue=%d",
		s.Dropped, s.CriticalTimeouts, s.WriteErrors, s.StaleFence, s.GapRows, s.QueueLen)
}

func (j *Journal) exec(b *batch, q string) error {
	_, err := j.wconn.ExecContext(b.ctx, q)
	return err
}

func (j *Journal) applyAll(b *batch, ops []*op) error {
	for i, o := range ops {
		res := &b.results[i]
		switch o.kind {
		case opFlush:
		case opRecover:
			n, err := j.recoverOpenTurns(b)
			if err != nil {
				return err
			}
			res.n = n
		case opImport:
			imp, opErr, err := j.importLegacy(b, o)
			if err != nil {
				return err
			}
			res.imp, res.err = imp, opErr
		case opRow:
			rec, opErr, err := j.applyRow(b, o)
			if err != nil {
				return err
			}
			res.rec, res.err = rec, opErr
		}
	}
	// Anything still unreported when the queue is empty is written now, so a
	// drop at the very end of a burst is not left invisible.
	if len(j.ch) == 0 {
		for _, s := range j.pendingGapSessions() {
			st, err := j.state(b, s)
			if err != nil {
				return err
			}
			if n, ok := j.takeGap(s, 0); ok {
				if err := j.writeGap(b, st, s, n); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (j *Journal) state(b *batch, session string) (*sessState, error) {
	if st, ok := j.cache[session]; ok {
		return st, nil
	}
	st := &sessState{}
	err := j.st.loadSession.QueryRowContext(b.ctx, session).Scan(&st.epoch, &st.next, &st.floor, &st.fence)
	if errors.Is(err, sql.ErrNoRows) {
		now := time.Now().UnixMilli()
		st = &sessState{epoch: 1, next: 1}
		if _, err := j.st.newSession.ExecContext(b.ctx, session, st.epoch, st.next, 0, now, now); err != nil {
			return nil, err
		}
		j.cache[session] = st
		b.touch(session)
		// Every epoch opens with its own row, so seq 0 means "before the first row".
		if _, err := j.put(b, st, session, rowBody{Kind: KindEpoch, Fence: j.fence,
			Data: json.RawMessage(`{"reason":"session_created"}`)}, now); err != nil {
			return nil, err
		}
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	j.cache[session] = st
	return st, nil
}

// put writes one row at st.next. The caller has already decided it is valid.
func (j *Journal) put(b *batch, st *sessState, session string, body rowBody, ts int64) (int64, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	seq := st.next
	if _, err := j.st.insertRow.ExecContext(b.ctx, session, st.epoch, seq, ts, string(raw)); err != nil {
		return 0, err
	}
	st.next++
	b.written++
	b.touch(session)
	return seq, nil
}

func (j *Journal) writeGap(b *batch, st *sessState, session string, n int) error {
	data, _ := json.Marshal(map[string]any{"dropped": n, "reason": "queue_full"})
	if _, err := j.put(b, st, session, rowBody{Kind: KindGap, Fence: j.fence, Data: data}, time.Now().UnixMilli()); err != nil {
		return err
	}
	b.gaps++
	return nil
}

func encodeData(d any) (json.RawMessage, error) {
	switch v := d.(type) {
	case nil:
		return nil, nil
	case json.RawMessage:
		return v, nil
	case []byte:
		return json.RawMessage(v), nil
	}
	return json.Marshal(d)
}

// applyRow writes one producer row. The first return is the receipt, the second
// a per-row rejection (the batch carries on), the third a database failure
// (the batch is abandoned).
func (j *Journal) applyRow(b *batch, o *op) (Receipt, error, error) {
	e := &o.e
	turnKey := e.Session + "\x00" + e.TurnID
	if e.TurnID != "" {
		if _, muted := j.muted[turnKey]; muted {
			if e.Kind == KindTerminal {
				delete(j.muted, turnKey)
			}
			j.stats.dupMuted.Add(1)
			return Receipt{}, ErrDuplicateClientMessage, nil
		}
	}
	st, err := j.state(b, e.Session)
	if err != nil {
		return Receipt{}, nil, err
	}
	if n, ok := j.takeGap(e.Session, o.ticket); ok {
		if err := j.writeGap(b, st, e.Session, n); err != nil {
			return Receipt{}, nil, err
		}
	}
	fence := e.Fence
	if fence == 0 {
		fence = j.fence
	}
	if fence < st.fence {
		j.stats.stale.Add(1)
		return Receipt{}, ErrStaleFence, nil
	}
	data, err := encodeData(e.Data)
	if err != nil {
		return Receipt{}, ErrInvalid, nil
	}
	body := rowBody{Kind: e.Kind, Fence: fence, TurnID: e.TurnID, ItemID: e.ItemID, Revision: e.Revision,
		ClientMessageID: e.ClientMessageID, Data: data}
	if len(data) > j.opts.MaxRowBytes {
		return Receipt{}, ErrRowTooBig, nil
	}
	if e.Kind == KindUserMessage && e.ClientMessageID != "" {
		res, err := j.st.insertSubmit.ExecContext(b.ctx, e.Session, e.ClientMessageID, st.epoch, st.next)
		if err != nil {
			return Receipt{}, nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			var ep, sq int64
			if err := j.st.findSubmit.QueryRowContext(b.ctx, e.Session, e.ClientMessageID).Scan(&ep, &sq); err != nil {
				return Receipt{}, nil, err
			}
			j.stats.dups.Add(1)
			if e.TurnID != "" {
				j.muted[turnKey] = struct{}{}
			}
			return Receipt{}, &DuplicateError{Epoch: ep, Seq: sq}, nil
		}
	}
	if e.TurnID != "" && e.Kind != KindTerminal {
		if _, known := j.openKnown[turnKey]; !known {
			if _, err := j.st.openTurn.ExecContext(b.ctx, e.Session, e.TurnID, st.epoch, st.next); err != nil {
				return Receipt{}, nil, err
			}
			j.openKnown[turnKey] = struct{}{}
		}
	}
	seq, err := j.put(b, st, e.Session, body, o.ts)
	if err != nil {
		return Receipt{}, nil, err
	}
	if fence > st.fence {
		st.fence = fence
	}
	if e.Kind == KindTerminal && e.TurnID != "" {
		if _, err := j.st.closeTurn.ExecContext(b.ctx, e.Session, e.TurnID); err != nil {
			return Receipt{}, nil, err
		}
		delete(j.openKnown, turnKey)
	}
	return Receipt{Epoch: st.epoch, Seq: seq}, nil, nil
}

func (j *Journal) saveSessions(b *batch) error {
	now := time.Now().UnixMilli()
	for _, s := range b.touched {
		st := j.cache[s]
		if st == nil {
			continue
		}
		if _, err := j.st.saveSession.ExecContext(b.ctx, st.next, st.fence, now, s); err != nil {
			return err
		}
	}
	return nil
}
