package sessionlog

import "context"

// PendingApprovalEvents reads the live projection rather than replaying a
// limited slice of history, so old, unanswered requests remain visible.
func (s *Store) PendingApprovalEvents(ctx context.Context, sessionID string) ([]Event, error) {
	return s.read(ctx, `WHERE session_id = ? AND type = ? AND EXISTS (
		SELECT 1 FROM projection_pending_approvals AS pending
		WHERE pending.session_id = session_events.session_id AND pending.item_id = session_events.item_id
	) AND NOT EXISTS (
		SELECT 1 FROM session_events AS earlier
		WHERE earlier.session_id = session_events.session_id AND earlier.item_id = session_events.item_id
		AND earlier.type = session_events.type AND earlier.seq < session_events.seq
	) ORDER BY seq`, sessionID, ApprovalAsked)
}
