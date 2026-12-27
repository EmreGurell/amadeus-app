package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"

	"amadeus/internal/harness/room"
	"amadeus/internal/router"
)

// The three tools in a group chat the person opened (H7.3e-2a): the same hosts,
// limits and store as a sub-agent's (subagent_delivery.go), with two
// differences.
//
// The person reads the room's transcript, so a delivery is a message there
// (room/deliveries.go), and what the call answers goes by that message alone:
// kept, the call succeeds; not kept - a closed or deleted room - it fails and no
// copy stays. It is written to the participant's session log as well. What a
// retried or resumed turn already sent is read from the room, so an attempt that
// stopped between the two shows nothing twice. A client that reads both sees
// one delivery in each, under the same id.
//
// The group's screen has no approval card, so nothing opens one: a call that
// would need it (a file outside the folder, a secret's name, an ask rule) is
// refused at once.

// post puts ev in the room as its participant's delivery of the turn.
func (s *subagentDelivery) post(ev router.StreamEvent) error {
	payload, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	content := ""
	if ev.Type == "user_notice" {
		content = ev.Message
	}
	return s.deps.Engine.Room.PostDelivery(context.Background(), s.roomID, s.source.ID, s.turnID, ev.Type, content, payload)
}

// Why a group did not take a delivery, as the tool tells the model
// (turnOutlet.publish).
var (
	errGroupClosed  = errors.New("grup kapalı, teslim edilmedi")
	errGroupNotKept = errors.New("teslim edilemedi, yeniden dene")
)

// keepInRoom is a group delivery's sink: the room first, which decides, then
// record, the session log's. A room that did not take it is logged by id, the
// delivery's type and the error, with nothing of what was being sent.
func (s *subagentDelivery) keepInRoom(ev router.StreamEvent, record func(router.StreamEvent) error) error {
	if err := s.post(ev); err != nil {
		log.Printf("httpapi: %s odasına %s teslimi yazılamadı: %v", s.roomID, ev.Type, err)
		if errors.Is(err, room.ErrRoomClosed) {
			return errGroupClosed
		}
		return errGroupNotKept
	}
	if err := record(ev); err != nil {
		log.Printf("httpapi: %s odasındaki teslim oturum günlüğüne yazılamadı: %v", s.roomID, err)
	}
	return nil
}
