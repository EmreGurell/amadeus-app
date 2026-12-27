package httpapi

import (
	"context"
	"errors"

	"amadeus/internal/harness/room"
	"amadeus/internal/receipt"
)

// subagentReceiptLink is the link the receipt lines of sessionID's turn turnID
// carry (H6.1e): the room, the main chat that opened it (a room opened from a
// chat only) and what kind of turn it is. The ids are the gateway's own, read
// from the room store, never from the model or the client.
//
// Zero (the lines stay as they always were) for a session in no room, in a
// group chat, or the room owner's own turn. A lookup failure also gives zero:
// a missing link must not fail the turn it describes.
func (d *HarnessDeps) subagentReceiptLink(ctx context.Context, sessionID, turnID string) receipt.Link {
	if d == nil || d.Engine == nil || d.Engine.Room == nil || sessionID == "" {
		return receipt.Link{}
	}
	rooms := d.Engine.Room
	roomID, found, err := rooms.RoomForSession(ctx, sessionID)
	if err != nil || !found {
		return receipt.Link{}
	}
	rm, err := rooms.Get(ctx, roomID)
	if err != nil || errors.Is(err, room.ErrRoomNotFound) || rm.Kind != room.KindSubagent {
		return receipt.Link{}
	}
	owner, _, err := rooms.OwnerSession(ctx, roomID)
	if err != nil || owner == sessionID {
		return receipt.Link{}
	}
	link := receipt.Link{RoomID: roomID, Origin: receipt.OriginSubagent}
	if rm.Origin == room.OriginChat {
		link.ParentSessionID = owner
	}
	if d.isReminderTurn(ctx, sessionID, turnID) {
		link.Origin = receipt.OriginResultReminder
	}
	return link
}

// ReceiptLinkFor is subagentReceiptLink for the engine (engine.Deps.ReceiptLink),
// which builds tools that write their own receipt lines.
func (d *HarnessDeps) ReceiptLinkFor(sessionID, turnID string) receipt.Link {
	return d.subagentReceiptLink(context.Background(), sessionID, turnID)
}

// isReminderTurn says whether turnID is the "finish with ReturnResult" turn
// the gateway opened for the result sessionID's agent owes: its id is the one
// that reminder's key gives (subagent_result.go).
func (d *HarnessDeps) isReminderTurn(ctx context.Context, sessionID, turnID string) bool {
	if turnID == "" || d.Engine == nil || d.Engine.Room == nil {
		return false
	}
	row, found, err := d.Engine.Room.ResultForSession(ctx, sessionID)
	if err != nil || !found {
		return false
	}
	_, reminderTurn := roomKeyIDs(resultReminderKey(row))
	return turnID == reminderTurn
}
