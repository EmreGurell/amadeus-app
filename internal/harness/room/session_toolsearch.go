package room

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// SetSessionToolSearch records the conversation's ToolSearch decision (H2.9d):
// whether its external MCP tools are deferred behind ToolSearch and CallTool
// (deferred) or on the tool list. It is made once, by the first turn with
// external tools, and every later turn takes the same shape however the tool
// set changes; so the first record holds, and a second one changes nothing.
// Like session_plan_modes, a room's deletion does not touch it.
func (s *Store) SetSessionToolSearch(ctx context.Context, sessionID string, deferred bool) error {
	if s.db == nil {
		return ErrClosed
	}
	if sessionID == "" {
		return errors.New("room: session id is required")
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO session_tool_search (session_id, deferred, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(session_id) DO NOTHING`,
		sessionID, deferred, time.Now().Format(timeFormat))
	return err
}

// SessionToolSearch is the conversation's recorded ToolSearch decision;
// recorded is false when there is none yet.
func (s *Store) SessionToolSearch(ctx context.Context, sessionID string) (deferred, recorded bool, err error) {
	if s.db == nil {
		return false, false, ErrClosed
	}
	err = s.db.QueryRowContext(ctx, `SELECT deferred FROM session_tool_search WHERE session_id = ?`, sessionID).Scan(&deferred)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return deferred, true, nil
}
