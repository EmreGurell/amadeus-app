package room

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// SetSessionApprovalMode records the approval mode the user last chose for the
// conversation sessionID; an empty mode forgets it. It exists for room
// approval inheritance (docs/agent/room-approval-inheritance.md): the owner's
// mode must stay readable after its turn - and its gate - are gone.
func (s *Store) SetSessionApprovalMode(ctx context.Context, sessionID, mode string) error {
	if s.db == nil {
		return ErrClosed
	}
	if sessionID == "" {
		return errors.New("room: session id is required")
	}
	if mode == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM session_approval_modes WHERE session_id = ?`, sessionID)
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO session_approval_modes (session_id, mode, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(session_id) DO UPDATE SET mode = excluded.mode, updated_at = excluded.updated_at`,
		sessionID, mode, time.Now().Format(timeFormat))
	return err
}

// SessionApprovalMode returns the recorded mode, or "" when none is known.
func (s *Store) SessionApprovalMode(ctx context.Context, sessionID string) (string, error) {
	if s.db == nil {
		return "", ErrClosed
	}
	var mode string
	err := s.db.QueryRowContext(ctx, `SELECT mode FROM session_approval_modes WHERE session_id = ?`, sessionID).Scan(&mode)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return mode, err
}

// OwnerSession is the session of the participant that created the room: for a
// room started from a chat, the chat itself.
func (s *Store) OwnerSession(ctx context.Context, roomID string) (string, bool, error) {
	if s.db == nil {
		return "", false, ErrClosed
	}
	var session string
	err := s.db.QueryRowContext(ctx,
		`SELECT p.session_id FROM rooms r
		 JOIN room_participants p ON p.room_id = r.id AND p.agent_id = r.created_by_agent_id
		 WHERE r.id = ?`, roomID).Scan(&session)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("room: owner of %s: %w", roomID, err)
	}
	return session, true, nil
}

// OwnedParticipantSessions lists the sessions of every other participant in the
// rooms ownerSession created.
func (s *Store) OwnedParticipantSessions(ctx context.Context, ownerSession string) ([]string, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT q.session_id FROM rooms r
		 JOIN room_participants o ON o.room_id = r.id AND o.agent_id = r.created_by_agent_id
		 JOIN room_participants q ON q.room_id = r.id AND q.session_id <> o.session_id
		 WHERE o.session_id = ?`, ownerSession)
	if err != nil {
		return nil, fmt.Errorf("room: sessions owned by %s: %w", ownerSession, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
