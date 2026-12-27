package room

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// What a group chat's participant handed to the person (H7.3e-2a): a notice,
// files, a page. Each is a message of the room's transcript, of its own type,
// named as the session log's event of the same delivery. It is shown and nothing
// else: it mentions nobody, wakes nobody, and is in none of what the room feeds
// a model (those ask for MessageTypeMessage and MessageTypeInvite) or counts
// toward its turns. Content is a notice's text and empty for the other two; the
// room's last-message preview (LastMessage) can be a notice and passes over
// those two.
const (
	MessageTypeUserNotice   = "user_notice"
	MessageTypeUserFile     = "user_file"
	MessageTypeUserArtifact = "user_artifact"
)

// deliveryMessageTypes are the three as SQL literals.
const deliveryMessageTypes = `('user_notice', 'user_file', 'user_artifact')`

// turnDeliveriesMax bounds what TurnDeliveries reads: above what a turn can
// make (its tools' own bounds hold across its attempts).
const turnDeliveriesMax = 64

// IsDelivery reports whether messageType is one of the three above.
func IsDelivery(messageType string) bool {
	switch messageType {
	case MessageTypeUserNotice, MessageTypeUserFile, MessageTypeUserArtifact:
		return true
	}
	return false
}

// PostDelivery appends agentID's delivery of turn turnID to an open room's
// transcript; delivery is its structured form, kept as it comes.
func (s *Store) PostDelivery(ctx context.Context, roomID, agentID, turnID, messageType, content string, delivery json.RawMessage) error {
	if s.db == nil {
		return ErrClosed
	}
	if roomID == "" || agentID == "" || !IsDelivery(messageType) || len(delivery) == 0 {
		return errors.New("room: a delivery needs a room, an agent, a delivery type and a payload")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("room: deliver to %s: %w", roomID, err)
	}
	defer tx.Rollback()
	// A write before the reads takes the write lock at once, so that one at the
	// same time waits (busy_timeout) rather than failing as it goes to write.
	if _, err := tx.ExecContext(ctx, `UPDATE rooms SET status = status WHERE id = ?`, roomID); err != nil {
		return fmt.Errorf("room: deliver to %s: %w", roomID, err)
	}
	status, err := roomStatus(ctx, tx, roomID)
	if err != nil {
		return err
	}
	if status != StatusOpen {
		return fmt.Errorf("%w: %s (status=%s)", ErrRoomClosed, roomID, status)
	}
	seq, err := nextSeq(ctx, tx, roomID)
	if err != nil {
		return err
	}
	if err := insertMessage(ctx, tx, roomID, seq, agentID, messageType, content, nil, turnID, time.Now()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE room_messages SET delivery = ? WHERE room_id = ? AND seq = ?`, string(delivery), roomID, seq); err != nil {
		return fmt.Errorf("room: deliver to %s: %w", roomID, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("room: deliver to %s: %w", roomID, err)
	}
	return nil
}

// TurnDeliveries are the structured forms of what agentID's turn turnID has put
// in the room, in order, those of its earlier attempts included.
func (s *Store) TurnDeliveries(ctx context.Context, roomID, agentID, turnID string) ([]json.RawMessage, error) {
	if s.db == nil {
		return nil, ErrClosed
	}
	rows, err := s.db.QueryContext(ctx, `SELECT delivery FROM room_messages
		WHERE room_id = ? AND agent_id = ? AND turn_id = ? AND type IN `+deliveryMessageTypes+`
		ORDER BY seq LIMIT ?`, roomID, agentID, turnID, turnDeliveriesMax)
	if err != nil {
		return nil, fmt.Errorf("room: turn deliveries %s: %w", roomID, err)
	}
	defer rows.Close()
	var out []json.RawMessage
	for rows.Next() {
		var delivery string
		if err := rows.Scan(&delivery); err != nil {
			return nil, fmt.Errorf("room: turn deliveries %s: %w", roomID, err)
		}
		out = append(out, json.RawMessage(delivery))
	}
	return out, rows.Err()
}
