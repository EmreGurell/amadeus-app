package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
)

// Room approval inheritance (docs/agent/room-approval-inheritance.md): a
// sub-agent called into a conversation's room runs full_auto while that
// conversation is full_auto. Only full_auto travels; the owner's mode is read
// fresh at every dispatch and again when the queued turn starts, and any
// failure to learn it means "do not inherit".

// inheritedRoomApprovalMode is full_auto only when sessionID is a participant
// of a room whose owning session currently has full_auto recorded. The owner
// itself, a roomless session and any lookup error all resolve to "".
func inheritedRoomApprovalMode(ctx context.Context, rooms *room.Store, sessionID string) agents.ApprovalMode {
	if rooms == nil || sessionID == "" {
		return ""
	}
	roomID, found, err := rooms.RoomForSession(ctx, sessionID)
	if err != nil || !found {
		return ""
	}
	owner, found, err := rooms.OwnerSession(ctx, roomID)
	if err != nil || !found || owner == sessionID {
		return ""
	}
	mode, err := rooms.SessionApprovalMode(ctx, owner)
	if err != nil || mode != string(agents.ApprovalModeFullAuto) {
		return ""
	}
	return agents.ApprovalModeFullAuto
}

func (d *roomDispatcher) inheritedApprovalMode(ctx context.Context, sessionID string) agents.ApprovalMode {
	return inheritedRoomApprovalMode(ctx, d.rooms, sessionID)
}

// liveInheritedMode is what a queued room turn may actually run under. The
// payload's snapshot is only a request: it counts for a command the gateway
// itself queued for a room, and only while the owner is still in full_auto.
func (d *HarnessDeps) liveInheritedMode(ctx context.Context, cmd sessionlog.Command, body harnessStreamRequest) agents.ApprovalMode {
	if body.InheritedApprovalMode != agents.ApprovalModeFullAuto || !isRoomCommand(cmd) || d.Engine == nil {
		return ""
	}
	return inheritedRoomApprovalMode(ctx, d.Engine.Room, body.SessionID)
}

// sessionModeStore is the part of room.Store the mode sync writes through.
type sessionModeStore interface {
	SetSessionApprovalMode(ctx context.Context, sessionID, mode string) error
	OwnedParticipantSessions(ctx context.Context, ownerSession string) ([]string, error)
}

// sessionModeError means the chosen mode could not be stored. Cleared reports
// that the conversation's record was removed instead, so no room dispatch can
// inherit from it: a withdrawal still took effect, only not as recorded.
type sessionModeError struct {
	err     error
	cleared bool
}

func (e *sessionModeError) Error() string { return "onay modu kaydedilemedi: " + e.err.Error() }
func (e *sessionModeError) Unwrap() error { return e.err }

// withdrawalTookEffect is true for an error that still left no full_auto
// behind for room sub-agents to inherit. Only the bare error counts: joined
// with anything else (running gates not reached), it did not take effect.
func withdrawalTookEffect(err error) bool {
	modeErr, ok := err.(*sessionModeError)
	return ok && modeErr.cleared
}

// syncSessionApprovalMode records the mode the user chose for a chat and, when
// it is anything but full_auto, drops the inherited full_auto of the running
// sub-agents in the rooms that chat owns. It is called only from user-driven
// paths (a chat turn carrying the picker's mode, POST /v1/chat/approval-mode).
//
// Only chat sessions are recorded: a task or /v1/rooms room is owned by an
// agent's own session, and its invitees must not inherit through a mode
// posted for it. Failure handling keeps "unknown means no inheritance":
//   - raising to full_auto: the old record stays, which never grants more
//     than before; the error is returned so the user hears of it.
//   - withdrawing: running gates are revoked regardless, and when the write
//     fails the record is deleted instead (no row, no inheritance). The error
//     is returned either way; withdrawalTookEffect tells the two apart.
func syncSessionApprovalMode(ctx context.Context, deps *HarnessDeps, sessionID string, mode agents.ApprovalMode) error {
	if deps == nil || deps.Engine == nil || deps.Engine.Room == nil || !room.IsChatBridgeSessionID(sessionID) {
		return nil
	}
	return syncSessionModeWith(ctx, deps.Engine.Room, deps.Broker, sessionID, mode)
}

func syncSessionModeWith(ctx context.Context, store sessionModeStore, broker *approval.Broker, sessionID string, mode agents.ApprovalMode) error {
	var err error
	if writeErr := store.SetSessionApprovalMode(ctx, sessionID, string(mode)); writeErr != nil {
		log.Printf("room: onay modu kaydedilemedi (%s): %v", sessionID, writeErr)
		modeErr := &sessionModeError{err: writeErr}
		if mode != agents.ApprovalModeFullAuto && mode != "" {
			if delErr := store.SetSessionApprovalMode(ctx, sessionID, ""); delErr != nil {
				log.Printf("room: bayat onay modu kaydı silinemedi (%s): %v", sessionID, delErr)
			} else {
				modeErr.cleared = true
			}
		}
		err = modeErr
	}
	if mode == agents.ApprovalModeFullAuto || broker == nil {
		return err
	}
	participants, listErr := store.OwnedParticipantSessions(ctx, sessionID)
	if listErr != nil {
		// The record no longer says full_auto, but running sub-agents keep it.
		log.Printf("room: katılımcı oturumlar okunamadı (%s): %v", sessionID, listErr)
		return errors.Join(err, fmt.Errorf("onay modu çalışan yardımcı botlara uygulanamadı: %w", listErr))
	}
	broker.RevokeInherited(participants...)
	return err
}

// A chat's plan mode past its turns (H5.1f) is kept in the same store as its
// approval mode (room.Store.SetSessionPlanMode): the two halves of its
// permission preset. Only chat sessions have one. The process keeps its own
// mark beside it (HarnessDeps.plans, chat_plan_marks.go), so a record that
// cannot be kept does not let the chat out of plan mode while the gateway
// runs.

const (
	chatPlanSourceModel = room.PlanSourceModel
	chatPlanSourceUser  = room.PlanSourceUser
)

// errChatPlanStore: the gateway has no session store to keep plan mode in.
var errChatPlanStore = errors.New("oturum durumu deposu yapılandırılmamış")

// validChatPlanSession reports whether sessionID is a chat that may be kept
// in plan mode: a gateway chat's session id, never a task's or a room's.
func validChatPlanSession(sessionID string) bool { return room.IsChatBridgeSessionID(sessionID) }

// chatPlanRecords is the durable plan record: room.Store, or a test's.
type chatPlanRecords interface {
	SetSessionPlanMode(ctx context.Context, sessionID, source, reason string) error
	ClearSessionPlanMode(ctx context.Context, sessionID string) error
	SessionPlanMode(ctx context.Context, sessionID string) (room.SessionPlan, error)
}

// chatPlanStore is the durable plan record; nil (an untyped nil) without
// one.
func chatPlanStore(deps *HarnessDeps) chatPlanRecords {
	if deps == nil {
		return nil
	}
	if deps.planRecords != nil {
		return deps.planRecords
	}
	if deps.Engine == nil || deps.Engine.Room == nil {
		return nil
	}
	return deps.Engine.Room
}

// chatPlanMode is the chat's plan mode: the process's own mark when it has
// one (written first, so the newest), else the durable record. A mark makes
// it on even when the record is missing or cannot be read. Off for a session
// that is not a chat.
func chatPlanMode(ctx context.Context, deps *HarnessDeps, sessionID string) (room.SessionPlan, error) {
	if deps == nil || !validChatPlanSession(sessionID) {
		return room.SessionPlan{}, nil
	}
	if m, ok := deps.plans.mark(sessionID); ok {
		return room.SessionPlan{On: true, Source: m.source, Reason: m.reason, UpdatedAt: m.at}, nil
	}
	store := chatPlanStore(deps)
	if store == nil {
		return room.SessionPlan{}, nil
	}
	return store.SessionPlanMode(ctx, sessionID)
}

// chatPlanModeOn is whether a turn of the chat starts in plan mode by the
// gateway's own record. A record that cannot be read starts it in plan mode:
// the narrow side.
func chatPlanModeOn(ctx context.Context, deps *HarnessDeps, sessionID string) bool {
	p, err := chatPlanMode(ctx, deps, sessionID)
	if err != nil {
		log.Printf("chat: sohbetin plan modu okunamadı (%s), tur plan modunda başlıyor: %v", sessionID, err)
		return true
	}
	return p.On
}

// markChatPlanMode keeps the chat in plan mode until a plan is approved or
// the person turns it off: the process's mark first (which also closes the
// lock of a turn of the chat running now), then the durable record. An error
// means only the record was not kept: the chat is in plan mode all the same
// while the gateway runs, but may not be after a restart.
func markChatPlanMode(ctx context.Context, deps *HarnessDeps, sessionID, source, reason string) error {
	if deps == nil {
		return errChatPlanStore
	}
	deps.plans.set(sessionID, newChatPlanMark(source, reason))
	store := chatPlanStore(deps)
	if store == nil {
		return errChatPlanStore
	}
	return store.SetSessionPlanMode(ctx, sessionID, source, reason)
}

// clearChatPlanMode takes the chat out of plan mode: the process's mark and
// the durable record. A record that cannot be cleared keeps the chat in plan
// mode (the narrow side) and is returned. Cleared out of plan mode, an active
// goal the plan held goes on (H7.1b fix 1, chatGoalLoop.planCleared): every
// way out of plan mode comes here (the switch, a preset, an approved plan).
// A chat that was not in plan mode (a preset that is not plan, the switch
// turned off again) asks the loop for nothing: that is no resume, and a
// chat the loop holds stays held.
func clearChatPlanMode(ctx context.Context, deps *HarnessDeps, sessionID string) error {
	if deps == nil || !validChatPlanSession(sessionID) {
		return nil
	}
	wasOn := deps.goalLoop != nil && chatPlanModeOn(ctx, deps, sessionID)
	deps.plans.clear(sessionID)
	if store := chatPlanStore(deps); store != nil {
		if err := store.ClearSessionPlanMode(ctx, sessionID); err != nil {
			return err
		}
	}
	if wasOn {
		deps.goalLoop.planCleared(sessionID)
	}
	return nil
}
