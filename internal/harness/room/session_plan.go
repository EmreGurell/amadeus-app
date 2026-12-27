package room

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Who put a chat in plan mode (H5.1f): the model itself (EnterPlanMode) or
// the person (the plan switch or the "plan" permission preset).
const (
	PlanSourceModel = "model"
	PlanSourceUser  = "user"
)

// SessionPlan is a chat's stored plan mode: On while the chat stays in plan
// mode past its turns.
type SessionPlan struct {
	On        bool
	Source    string
	Reason    string
	UpdatedAt time.Time
}

// SetSessionPlanMode keeps the conversation sessionID in plan mode (H5.1f)
// until ClearSessionPlanMode: every turn of it starts with the plan lock
// closed, whatever the client sends. source is PlanSourceModel or
// PlanSourceUser; reason is the model's own note, empty for the person.
// Beside session_approval_modes, which is the other half of the chat's
// permission preset; unlike it, a room's deletion does not touch it.
func (s *Store) SetSessionPlanMode(ctx context.Context, sessionID, source, reason string) error {
	if s.db == nil {
		return ErrClosed
	}
	if sessionID == "" {
		return errors.New("room: session id is required")
	}
	if source != PlanSourceModel && source != PlanSourceUser {
		return errors.New("room: unknown plan mode source")
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO session_plan_modes (session_id, source, reason, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(session_id) DO UPDATE SET source = excluded.source, reason = excluded.reason, updated_at = excluded.updated_at`,
		sessionID, source, reason, time.Now().Format(timeFormat))
	return err
}

// ClearSessionPlanMode takes the conversation out of plan mode: a plan was
// approved, or the person turned it off. Clearing one that is not in plan
// mode is no error.
func (s *Store) ClearSessionPlanMode(ctx context.Context, sessionID string) error {
	if s.db == nil {
		return ErrClosed
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM session_plan_modes WHERE session_id = ?`, sessionID)
	return err
}

// SessionPlanMode is the conversation's stored plan mode; On false when
// there is none.
func (s *Store) SessionPlanMode(ctx context.Context, sessionID string) (SessionPlan, error) {
	if s.db == nil {
		return SessionPlan{}, ErrClosed
	}
	var p SessionPlan
	var updated string
	err := s.db.QueryRowContext(ctx, `SELECT source, reason, updated_at FROM session_plan_modes WHERE session_id = ?`, sessionID).
		Scan(&p.Source, &p.Reason, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return SessionPlan{}, nil
	}
	if err != nil {
		return SessionPlan{}, err
	}
	p.On = true
	if t, perr := time.Parse(timeFormat, updated); perr == nil {
		p.UpdatedAt = t
	}
	return p, nil
}
