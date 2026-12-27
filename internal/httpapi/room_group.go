package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"amadeus/internal/harness/filechange"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

const (
	groupInviteHistoryMessages = room.GroupHistoryMaxMessages
	groupInviteHistoryRunes    = room.GroupHistoryMaxRunes
)

type roomParticipantInviteRequest struct {
	AgentID     string          `json:"agent_id"`
	Attachments json.RawMessage `json:"attachments,omitempty"`
	// DeferDispatch is used while a new group is assembling its initial
	// participant set; its opening post queues everyone after membership lands.
	DeferDispatch bool `json:"defer_dispatch,omitempty"`
}

func handleRoomParticipantInvite(w http.ResponseWriter, req *http.Request, rooms *RoomsDeps) {
	var body roomParticipantInviteRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if body.Attachments != nil {
		writeError(w, http.StatusBadRequest, "room/group chat attachments are not supported")
		return
	}
	if !rooms.ready() || rooms.Agents == nil {
		writeError(w, http.StatusServiceUnavailable, "grup sohbeti daveti yapılandırılmamış")
		return
	}
	if strings.TrimSpace(body.AgentID) == "" {
		writeError(w, http.StatusBadRequest, "agent_id is required")
		return
	}
	roomID := req.PathValue("room_id")
	rm, err := rooms.Store.Get(req.Context(), roomID)
	if errors.Is(err, room.ErrRoomNotFound) {
		writeError(w, http.StatusNotFound, "no group tracked for id "+roomID)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if rm.Kind != room.KindGroup {
		writeError(w, http.StatusConflict, "this conversation is not a group chat")
		return
	}
	if rm.Status != room.StatusOpen {
		writeError(w, http.StatusConflict, "grup sohbeti kapalı")
		return
	}
	var history string
	if !body.DeferDispatch {
		history, err = groupInviteHistory(req.Context(), rooms.Store, roomID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	targetID := body.AgentID
	if brand, isBrand := roomParticipantBrandID(targetID); isBrand {
		if _, ok := roomCLIAccount(rooms.Accounts, brand); !ok {
			_, _ = rooms.Store.SystemMessage(req.Context(), roomID, room.CallerUser, "invite_failed:"+targetID)
			writeError(w, http.StatusBadRequest, "CLI hesabı yok")
			return
		}
	} else {
		invitee, found := rooms.Agents.Resolve(targetID)
		if !found || invitee.Disabled {
			_, _ = rooms.Store.SystemMessage(req.Context(), roomID, room.CallerUser, "invite_failed:"+targetID)
			writeError(w, http.StatusBadRequest, "unknown or disabled agent_id: "+targetID)
			return
		}
	}
	sessionID := room.SessionIDFor(roomID, targetID)
	if _, err := rooms.Store.InviteUser(req.Context(), roomID, targetID, sessionID); err != nil {
		switch {
		case errors.Is(err, room.ErrAlreadyParticipant):
			_, _ = rooms.Store.SystemMessage(req.Context(), roomID, room.CallerUser, "invite_failed:"+targetID)
			writeError(w, http.StatusConflict, "bot zaten grup sohbetinde")
		case errors.Is(err, room.ErrRoomClosed):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, room.ErrRoomNotFound):
			writeError(w, http.StatusNotFound, "no group tracked for id "+roomID)
		default:
			writeError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	if !body.DeferDispatch {
		prompt := fmt.Sprintf("Kullanıcı seni grup sohbetine davet etti. Grup başlığı: %q. ", rm.Title)
		if history != "" {
			prompt += "Mevcut grup geçmişi (en eskiden yeniye):\n" + history + "\n\n"
		}
		prompt += "Bağlamı inceleyip gruba katkı ver; yanıtını SendMessage aracını kullanarak gönder. Başka bir ajana devrediyorsan onu @agent_id ile belirt."
		// A group has no worktrees (isolation is a sub-agent invite's), but the
		// one resolution still decides where any participant's turn runs.
		groupDir, dirErr := tools.WorkDirForSession(req.Context(), rooms.Store, sessionID, rm.WorkDir)
		if dirErr != nil {
			writeError(w, http.StatusInternalServerError, "bot davet edildi ama çalışma dizini çözülemedi: "+dirErr.Error())
			return
		}
		if err := rooms.Dispatcher.Dispatch(req.Context(), targetID, sessionID, groupDir, prompt, nil); err != nil {
			if _, recordErr := rooms.Store.SystemMessage(req.Context(), roomID, room.CallerUser, "invite_dispatch_failed:"+targetID); recordErr != nil {
				writeError(w, http.StatusInternalServerError, "bot davet edildi ama turu başlatılamadı ve durum kaydedilemedi: "+recordErr.Error())
				return
			}
			writeError(w, http.StatusInternalServerError, "bot davet edildi ama ilk turu zamanlanamadı: "+err.Error())
			return
		}
	}
	participants, err := rooms.Store.Participants(req.Context(), roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	lastMessage, hasLastMessage, err := rooms.Store.LastMessage(req.Context(), roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeRoomResponseWithActivity(w, req, rooms, http.StatusOK, rm, participants, lastMessage, hasLastMessage)
}

func groupInviteHistory(ctx context.Context, store *room.Store, roomID string) (string, error) {
	messages, err := store.RecentMessages(ctx, roomID, groupInviteHistoryMessages+1)
	if err != nil {
		return "", err
	}
	return room.FormatGroupHistory(messages, 0), nil
}

func writeRoomResponseWithActivity(w http.ResponseWriter, req *http.Request, rooms *RoomsDeps, status int, rm room.Room, participants []room.Participant, lastMsg room.Message, lastMsgFound bool) {
	response, err := roomResponseWithActivity(req.Context(), rooms, rm, participants, lastMsg, lastMsgFound)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, status, response)
}

func roomResponseWithActivity(ctx context.Context, rooms *RoomsDeps, rm room.Room, participants []room.Participant, lastMsg room.Message, lastMsgFound bool) (roomResponse, error) {
	response := roomToResponse(rm, participants, lastMsg, lastMsgFound)
	if rooms == nil || rooms.Events == nil {
		return response, nil
	}
	for index := range response.Participants {
		participant := &response.Participants[index]
		if participant.LeftAt != nil {
			continue
		}
		active, found, err := rooms.Events.ActiveCommand(ctx, participant.SessionID)
		if err != nil {
			return roomResponse{}, err
		}
		if !found || active.Status != "running" {
			continue
		}
		participant.Running = true
		var payload struct {
			TurnID string `json:"turn_id"`
		}
		if err := json.Unmarshal(active.Command.Payload, &payload); err != nil {
			return roomResponse{}, fmt.Errorf("decode active turn for %s: %w", participant.SessionID, err)
		}
		if payload.TurnID == "" {
			continue
		}
		participant.RunningTurnID = payload.TurnID
		startedAt, hasStartedAt, err := rooms.Events.TurnStartedAt(ctx, participant.SessionID, payload.TurnID)
		if err != nil {
			return roomResponse{}, err
		}
		if hasStartedAt {
			participant.RunningSince = &startedAt
		}
	}
	return response, nil
}

func roomMessagesWithFileChanges(ctx context.Context, rooms *RoomsDeps, roomID string, messages []room.Message) ([]roomMessageView, error) {
	participants, err := rooms.Store.Participants(ctx, roomID)
	if err != nil {
		return nil, err
	}
	sessionsByAgent := make(map[string]string, len(participants))
	for _, participant := range participants {
		sessionsByAgent[participant.AgentID] = participant.SessionID
	}
	refs := make([]sessionlog.TurnRef, 0, len(messages))
	messageTurnRefs := make([]room.TurnMessageRef, 0, len(messages))
	for _, message := range messages {
		if sessionID := sessionsByAgent[message.AgentID]; sessionID != "" && message.TurnID != "" && !room.IsDelivery(message.Type) {
			refs = append(refs, sessionlog.TurnRef{SessionID: sessionID, TurnID: message.TurnID})
			messageTurnRefs = append(messageTurnRefs, room.TurnMessageRef{AgentID: message.AgentID, TurnID: message.TurnID})
		}
	}
	lastSeqByTurn, err := rooms.Store.LatestTurnMessageSeqs(ctx, roomID, messageTurnRefs)
	if err != nil {
		return nil, err
	}
	events := []sessionlog.Event{}
	if rooms.Events != nil {
		events, err = rooms.Events.EventsForTurns(ctx, refs)
		if err != nil {
			return nil, err
		}
	}
	type turnKey struct{ sessionID, turnID string }
	type fileTotals struct{ insertions, deletions int }
	changesByTurn := make(map[turnKey]map[string]fileTotals)
	terminalByTurn := make(map[turnKey]bool)
	foundTurns := make(map[turnKey]bool)
	for _, event := range events {
		key := turnKey{sessionID: event.SessionID, turnID: event.TurnID}
		foundTurns[key] = true
		switch event.Type {
		case sessionlog.TurnCompleted, sessionlog.TurnInterrupted, sessionlog.TurnFailed:
			terminalByTurn[key] = true
		case sessionlog.ToolCompleted:
			var result router.StreamEvent
			if err := json.Unmarshal(event.Payload, &result); err != nil {
				continue
			}
			if result.IsError || !isFileChangeTool(result.Tool) {
				continue
			}
			changes := result.FileChanges
			for _, change := range changes {
				if strings.TrimSpace(change.Path) == "" || (change.Insertions == 0 && change.Deletions == 0) {
					continue
				}
				if changesByTurn[key] == nil {
					changesByTurn[key] = make(map[string]fileTotals)
				}
				totals := changesByTurn[key][change.Path]
				totals.insertions += change.Insertions
				totals.deletions += change.Deletions
				changesByTurn[key][change.Path] = totals
			}
		}
	}
	out := make([]roomMessageView, 0, len(messages))
	for _, message := range messages {
		view := roomMessageView{Seq: message.Seq, AgentID: message.AgentID, Type: message.Type,
			Content: message.Content, Mentions: message.Mentions, TurnID: message.TurnID, FilesReady: true, CreatedAt: message.CreatedAt,
			Delivery: message.Delivery}
		// A delivery waits for no changed files: it is whole as it is posted.
		if sessionID := sessionsByAgent[message.AgentID]; sessionID != "" && message.TurnID != "" && !room.IsDelivery(message.Type) {
			key := turnKey{sessionID: sessionID, turnID: message.TurnID}
			if foundTurns[key] {
				view.FilesReady = terminalByTurn[key]
			}
			messageRef := room.TurnMessageRef{AgentID: message.AgentID, TurnID: message.TurnID}
			if lastSeq, found := lastSeqByTurn[messageRef]; found && lastSeq == message.Seq {
				for path, totals := range changesByTurn[key] {
					view.Files = append(view.Files, filechange.Change{Path: path, Insertions: totals.insertions, Deletions: totals.deletions})
				}
				sort.Slice(view.Files, func(i, j int) bool { return view.Files[i].Path < view.Files[j].Path })
			}
		}
		out = append(out, view)
	}
	return out, nil
}

func isFileChangeTool(name string) bool {
	// Legacy names (write_file/edit_file) still appear in older logs;
	// Claude's own Write/Edit and our renamed tools share the current names.
	switch tools.CanonicalToolName(name) {
	case tools.ToolWrite, tools.ToolEdit:
		return true
	default:
		return false
	}
}
