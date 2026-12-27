package chatjournal

import (
	"encoding/json"
	"time"
)

type openTurn struct {
	session, turn string
	epoch, start  int64
}

// recoverOpenTurns closes every turn that never wrote a terminal row. It runs
// inside the writer's transaction, so the rows it adds take the same seq space
// and fence rules as any other. The cut is honest: tool calls that were still
// running are marked canceled (their result will never arrive), approvals that
// were pending are marked stale (the process that could decide them is gone),
// and the turn ends with reason "interrupted", never "done".
func (j *Journal) recoverOpenTurns(b *batch) (int, error) {
	rs, err := j.st.listOpenTurns.QueryContext(b.ctx)
	if err != nil {
		return 0, err
	}
	var open []openTurn
	for rs.Next() {
		var t openTurn
		if err := rs.Scan(&t.session, &t.turn, &t.epoch, &t.start); err != nil {
			rs.Close()
			return 0, err
		}
		open = append(open, t)
	}
	if err := rs.Err(); err != nil {
		rs.Close()
		return 0, err
	}
	rs.Close()

	closed := 0
	for _, t := range open {
		st, err := j.state(b, t.session)
		if err != nil {
			return 0, err
		}
		if st.epoch == t.epoch {
			if err := j.interruptTurn(b, st, t); err != nil {
				return 0, err
			}
			closed++
		}
		if _, err := j.st.closeTurn.ExecContext(b.ctx, t.session, t.turn); err != nil {
			return 0, err
		}
		delete(j.openKnown, t.session+"\x00"+t.turn)
		delete(j.muted, t.session+"\x00"+t.turn)
	}
	return closed, nil
}

func (j *Journal) interruptTurn(b *batch, st *sessState, t openTurn) error {
	rs, err := j.st.turnRows.QueryContext(b.ctx, t.session, t.epoch, t.start)
	if err != nil {
		return err
	}
	type latest struct {
		rev  int
		data ItemData
	}
	items := map[string]*latest{}
	var order []string
	for rs.Next() {
		var seq int64
		var raw string
		if err := rs.Scan(&seq, &raw); err != nil {
			rs.Close()
			return err
		}
		var body rowBody
		if json.Unmarshal([]byte(raw), &body) != nil || body.TurnID != t.turn || body.Kind != KindItem {
			continue
		}
		var d ItemData
		if json.Unmarshal(body.Data, &d) != nil {
			continue
		}
		if cur, ok := items[body.ItemID]; ok {
			if body.Revision >= cur.rev {
				cur.rev, cur.data = body.Revision, d
			}
			continue
		}
		items[body.ItemID] = &latest{rev: body.Revision, data: d}
		order = append(order, body.ItemID)
	}
	if err := rs.Err(); err != nil {
		rs.Close()
		return err
	}
	rs.Close()

	now := time.Now().UnixMilli()
	for _, id := range order {
		it := items[id]
		switch {
		case it.data.Type == TypeToolCall && it.data.Status == StatusRunning:
			it.data.Status = StatusCanceled
		case it.data.Type == TypeApproval && it.data.Status == StatusPending:
			it.data.Status = StatusStale
		default:
			continue
		}
		it.data.Note = "interrupted"
		raw, err := json.Marshal(it.data)
		if err != nil {
			return err
		}
		if _, err := j.put(b, st, t.session, rowBody{Kind: KindItem, Fence: j.fence, TurnID: t.turn, ItemID: id, Revision: it.rev + 1, Data: raw}, now); err != nil {
			return err
		}
	}
	term, _ := json.Marshal(TerminalData{Reason: TermInterrupted})
	if _, err := j.put(b, st, t.session, rowBody{Kind: KindTerminal, Fence: j.fence, TurnID: t.turn, Data: term}, now); err != nil {
		return err
	}
	if j.fence > st.fence {
		st.fence = j.fence
	}
	return nil
}
