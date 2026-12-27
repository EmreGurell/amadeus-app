package sessionlog

import (
	"context"
	"errors"
	"strings"
)

// What a chat's sub-agent (H7.3e-1a) or a group chat's participant (H7.3e-2a,
// whose room has it too) handed to the person: a notice, files, a page. Each is an event of the turn it was sent in, item_id the delivery's own
// id, the payload the main chat's stream event of the same name and who sent it
// (source). Like ContextCompacted they have no applyProjection case: they change
// no status.
const (
	UserNotice   Type = "user_notice"
	UserFile     Type = "user_file"
	UserArtifact Type = "user_artifact"
)

// deliveryTypes are the types as SQL literals, not arguments: SQLite uses the
// partial index below only for a condition it can read in the query.
const deliveryTypes = `type IN ('user_notice', 'user_file', 'user_artifact')`

// The two indexes keep what is asked here off the sessions' other events, and
// hold the deliveries alone: few rows, and an existing log's are built in one
// pass when it is opened. deliveriesIndex is LastDelivery's, asked of every
// participant at every poll of a chat's sub-agents; turnDeliveriesIndex
// TurnDeliveries', at the start of each of their turns. One index would not do
// for both: with turn_id before seq, the newest of a session is found only by
// sorting all of them.
const (
	deliveriesIndex = `CREATE INDEX IF NOT EXISTS idx_session_events_deliveries
	ON session_events(session_id, seq) WHERE ` + deliveryTypes
	turnDeliveriesIndex = `CREATE INDEX IF NOT EXISTS idx_session_events_turn_deliveries
	ON session_events(session_id, turn_id, seq) WHERE ` + deliveryTypes
)

// TurnDeliveriesMax bounds what TurnDeliveries reads. Above what a turn can
// make: its tools' own bounds (5 notices, 10 files, 10 pages) hold across its
// attempts.
const TurnDeliveriesMax = 64

const (
	lastDeliveryClause   = `WHERE session_id = ? AND ` + deliveryTypes + ` ORDER BY seq DESC LIMIT 1`
	turnDeliveriesClause = `WHERE session_id = ? AND turn_id = ? AND ` + deliveryTypes + ` ORDER BY seq LIMIT ?`
)

// TurnDeliveries are the turn's first TurnDeliveriesMax deliveries in the order
// they were made, those of its earlier attempts included.
func (s *Store) TurnDeliveries(ctx context.Context, sessionID, turnID string) ([]Event, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(turnID) == "" {
		return nil, errors.New("sessionlog: session_id and turn_id are required")
	}
	return s.read(ctx, turnDeliveriesClause, sessionID, turnID, TurnDeliveriesMax)
}

// LastDelivery is the session's newest delivery; found is false when it made
// none.
func (s *Store) LastDelivery(ctx context.Context, sessionID string) (e Event, found bool, err error) {
	events, err := s.read(ctx, lastDeliveryClause, sessionID)
	if err != nil || len(events) == 0 {
		return Event{}, false, err
	}
	return events[0], true, nil
}
