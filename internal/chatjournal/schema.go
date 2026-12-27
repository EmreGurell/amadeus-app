package chatjournal

import (
	"context"
	"database/sql"
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS journal_meta(
  key TEXT PRIMARY KEY, value TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS journal_sessions(
  session_id TEXT PRIMARY KEY,
  epoch INTEGER NOT NULL,
  next_seq INTEGER NOT NULL,
  floor_seq INTEGER NOT NULL DEFAULT 0,
  highest_fence INTEGER NOT NULL DEFAULT 0,
  created_ts INTEGER NOT NULL,
  updated_ts INTEGER NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS journal_rows(
  session_id TEXT NOT NULL,
  epoch INTEGER NOT NULL,
  seq INTEGER NOT NULL,
  ts INTEGER NOT NULL,
  row_json TEXT NOT NULL,
  PRIMARY KEY(session_id, epoch, seq)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS journal_submissions(
  session_id TEXT NOT NULL,
  client_message_id TEXT NOT NULL,
  epoch INTEGER NOT NULL,
  seq INTEGER NOT NULL,
  PRIMARY KEY(session_id, client_message_id)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS journal_imports(
  session_id TEXT NOT NULL,
  source TEXT NOT NULL,
  epoch INTEGER NOT NULL,
  tip INTEGER NOT NULL,
  imported_ts INTEGER NOT NULL,
  PRIMARY KEY(session_id, source)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS journal_open_turns(
  session_id TEXT NOT NULL,
  turn_id TEXT NOT NULL,
  epoch INTEGER NOT NULL,
  started_seq INTEGER NOT NULL,
  PRIMARY KEY(session_id, turn_id)) WITHOUT ROWID;
`

// stmts are prepared once on the writer's dedicated connection.
type stmts struct {
	loadSession   *sql.Stmt
	newSession    *sql.Stmt
	saveSession   *sql.Stmt
	insertRow     *sql.Stmt
	insertSubmit  *sql.Stmt
	findSubmit    *sql.Stmt
	openTurn      *sql.Stmt
	closeTurn     *sql.Stmt
	listOpenTurns *sql.Stmt
	turnRows      *sql.Stmt
}

func prepareStmts(ctx context.Context, c *sql.Conn) (stmts, error) {
	var s stmts
	prep := func(dst **sql.Stmt, q string) error {
		st, err := c.PrepareContext(ctx, q)
		if err != nil {
			return err
		}
		*dst = st
		return nil
	}
	for _, p := range []struct {
		dst **sql.Stmt
		q   string
	}{
		{&s.loadSession, `SELECT epoch,next_seq,floor_seq,highest_fence FROM journal_sessions WHERE session_id=?`},
		{&s.newSession, `INSERT INTO journal_sessions(session_id,epoch,next_seq,floor_seq,highest_fence,created_ts,updated_ts) VALUES(?,?,?,0,?,?,?)`},
		{&s.saveSession, `UPDATE journal_sessions SET next_seq=?, highest_fence=?, updated_ts=? WHERE session_id=?`},
		{&s.insertRow, `INSERT INTO journal_rows(session_id,epoch,seq,ts,row_json) VALUES(?,?,?,?,?)`},
		{&s.insertSubmit, `INSERT INTO journal_submissions(session_id,client_message_id,epoch,seq) VALUES(?,?,?,?) ON CONFLICT DO NOTHING`},
		{&s.findSubmit, `SELECT epoch,seq FROM journal_submissions WHERE session_id=? AND client_message_id=?`},
		{&s.openTurn, `INSERT OR IGNORE INTO journal_open_turns(session_id,turn_id,epoch,started_seq) VALUES(?,?,?,?)`},
		{&s.closeTurn, `DELETE FROM journal_open_turns WHERE session_id=? AND turn_id=?`},
		{&s.listOpenTurns, `SELECT session_id,turn_id,epoch,started_seq FROM journal_open_turns ORDER BY session_id,started_seq`},
		{&s.turnRows, `SELECT seq,row_json FROM journal_rows WHERE session_id=? AND epoch=? AND seq>=? ORDER BY seq`},
	} {
		if err := prep(p.dst, p.q); err != nil {
			s.close()
			return stmts{}, err
		}
	}
	return s, nil
}

func (s *stmts) close() error {
	var first error
	for _, st := range []*sql.Stmt{s.loadSession, s.newSession, s.saveSession, s.insertRow, s.insertSubmit,
		s.findSubmit, s.openTurn, s.closeTurn, s.listOpenTurns, s.turnRows} {
		if st == nil {
			continue
		}
		if err := st.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}
