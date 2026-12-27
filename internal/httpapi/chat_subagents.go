package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"amadeus/internal/harness/room"
	"amadeus/internal/harness/roomstate"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/receipt"
)

type chatSubagentsResponse struct {
	Room         *chatSubagentsRoomView `json:"room"`
	RootAgentID  string                 `json:"root_agent_id"`
	DeliveredSeq int                    `json:"delivered_seq"`
	Pending      []chatPendingMessage   `json:"pending"`
	Subagents    []chatSubagentView     `json:"subagents"`
	// SubagentsUsageTotal and UsageSince (H6.1e) sum the sub-agents' turns
	// from the receipt lines that carry the room link; turns written before it
	// are not counted, and UsageSince is the first counted line's time (null
	// when none). Absent when the gateway keeps no receipts.
	SubagentsUsageTotal *receipt.Usage `json:"subagents_usage_total,omitempty"`
	UsageSince          *time.Time     `json:"usage_since"`
	// Tasks (H6.2d) is the chat's task board, only with -shared-tasks and at
	// least one task that is not deleted; absent otherwise.
	Tasks []tools.TaskSummary `json:"tasks,omitempty"`
}

const maxPendingRoomMessages = 50
const maxPendingMessageRunes = 4_000

type chatPendingMessage struct {
	Seq          int       `json:"seq"`
	AgentID      string    `json:"agent_id"`
	Content      string    `json:"content"`
	MentionsRoot bool      `json:"mentions_root"`
	CreatedAt    time.Time `json:"created_at"`
	Truncated    bool      `json:"truncated,omitempty"`
}

type chatSubagentsAckRequest struct {
	CLISessionID string `json:"cli_session_id"`
	SessionID    string `json:"session_id"`
	Seq          int    `json:"seq"`
}

type chatSubagentsRoomView struct {
	ID        string    `json:"id"`
	WorkDir   string    `json:"workdir"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

// chatSubagentView is a participant with what its turns spent (H6.1e). Usage
// is absent while no counted turn of it is on record.
type chatSubagentView struct {
	roomstate.Participant
	Usage *receipt.Usage `json:"usage,omitempty"`
	// Workspace is the worktree of an agent invited with isolation (H6.2b); absent
	// for every other agent.
	Workspace *chatWorkspaceView `json:"workspace,omitempty"`
	// Browser says the agent has a page open in a browser of its own (H9.1f):
	// GET /v1/chat/browser with its session_id shows it.
	Browser bool `json:"browser,omitempty"`
	// Computer says the same of an app of this Mac (H9.1j): GET /v1/chat/computer.
	Computer bool `json:"computer,omitempty"`
}
type chatSubagentQueuedCommand = roomstate.QueuedCommand

func handleChatSubagents(w http.ResponseWriter, req *http.Request, sessions *ChatStreamSessions, harness *HarnessDeps, rooms *RoomsDeps) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	if sessions == nil || harness == nil || !harness.ready() || !rooms.ready() {
		writeError(w, http.StatusServiceUnavailable, "yardımcı bot odaları yapılandırılmamış")
		return
	}

	var metadata chatMetadata
	providerID := req.URL.Query().Get("cli_session_id")
	if providerID != "" {
		var err error
		metadata, err = sessions.chatMetadataForCLI(providerID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if metadata.ID == "" {
		metadata, _ = sessions.chatMetadataForHeartbeat(req.URL.Query().Get("session_id"))
	}
	if metadata.ID == "" {
		writeEmptyChatSubagents(w, nil)
		return
	}
	// Read once per request, only with the switch on.
	boardTasks := sharedBoardSummaries(req.Context(), harness, metadata.ID)

	roomID, found, err := rooms.Store.RoomForSession(req.Context(), metadata.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !found {
		writeEmptyChatSubagents(w, boardTasks)
		return
	}
	rm, err := rooms.Store.Get(req.Context(), roomID)
	if errors.Is(err, room.ErrRoomNotFound) {
		writeEmptyChatSubagents(w, boardTasks)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	participants, err := rooms.Store.Participants(req.Context(), roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	summaries, err := rooms.Store.AgentSummaries(req.Context(), roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	subagents, err := chatSubagentsFor(req, harness.Events, participants, summaries, metadata.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := attachWorkspaceViews(req.Context(), rooms.Store, &harness.workspaceViews, roomID, subagents); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if b := harness.Engine; b != nil && b.Browser != nil && b.Browser.Service != nil {
		for i := range subagents {
			subagents[i].Browser = b.Browser.Service.HasPage(subagents[i].SessionID)
		}
	}
	if b := harness.Engine; b != nil && b.Computer != nil && b.Computer.Service != nil {
		for i := range subagents {
			subagents[i].Computer = b.Computer.Service.Live(subagents[i].SessionID).Open
		}
	}
	// With the result wake on, the gateway's wake owns a chat room's structured
	// results (H6.1d) until it releases them; a result that reached the parent
	// is never handed over again, wake or not.
	wakeOwnsResults := harness.subagentWake != nil && rm.Kind == room.KindSubagent && rm.Origin == room.OriginChat
	pendingMessages, err := rooms.Store.ParticipantMessagesFiltered(req.Context(), roomID, metadata.RoomDeliveredSeq, rm.CreatedByAgentID, maxPendingRoomMessages, wakeOwnsResults)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	pending := make([]chatPendingMessage, 0, len(pendingMessages))
	for _, message := range pendingMessages {
		content, truncated := truncatePendingRoomMessage(message.Content)
		pending = append(pending, chatPendingMessage{
			Seq: message.Seq, AgentID: message.AgentID, Content: content,
			MentionsRoot: mentionsAgent(message.Mentions, rm.CreatedByAgentID),
			CreatedAt:    message.CreatedAt, Truncated: truncated,
		})
	}
	response := chatSubagentsResponse{
		Room:        &chatSubagentsRoomView{ID: rm.ID, WorkDir: rm.WorkDir, Status: rm.Status, CreatedAt: rm.CreatedAt},
		RootAgentID: rm.CreatedByAgentID, DeliveredSeq: metadata.RoomDeliveredSeq,
		Pending: pending, Subagents: subagents, Tasks: boardTasks,
	}
	if harness.Engine != nil && harness.Engine.Receipts != nil {
		usage, err := harness.Engine.Receipts.RoomUsage(roomID, rm.CreatedAt)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		for i := range response.Subagents {
			if u, ok := usage.BySession[response.Subagents[i].SessionID]; ok {
				response.Subagents[i].Usage = &u
			}
		}
		response.SubagentsUsageTotal, response.UsageSince = &usage.Total, usage.Since
	}
	writeJSON(w, http.StatusOK, response)
}

func handleChatSubagentsAck(w http.ResponseWriter, req *http.Request, sessions *ChatStreamSessions, rooms *RoomsDeps) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	if sessions == nil {
		writeError(w, http.StatusServiceUnavailable, "chat sessions are not configured")
		return
	}
	var body chatSubagentsAckRequest
	if err := json.NewDecoder(io.LimitReader(req.Body, 16*1024)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if (body.CLISessionID == "" && body.SessionID == "") || body.Seq < 0 {
		writeError(w, http.StatusBadRequest, "cli_session_id or session_id and a non-negative seq are required")
		return
	}
	if rooms == nil || rooms.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "chat rooms are not configured")
		return
	}
	deliveredSeq, outcome, err := recordRoomDelivery(req.Context(), sessions, rooms, body.CLISessionID, body.SessionID, body.Seq)
	switch {
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
	case outcome == roomDeliverySessionNotFound:
		writeError(w, http.StatusNotFound, "chat session not found")
	case outcome == roomDeliveryNoRoom:
		writeError(w, http.StatusBadRequest, "chat session has no room")
	case outcome == roomDeliveryRoomGone:
		writeError(w, http.StatusBadRequest, "chat room not found")
	default:
		writeJSON(w, http.StatusOK, map[string]int{"delivered_seq": deliveredSeq})
	}
}

type roomDeliveryOutcome int

const (
	roomDeliveryRecorded roomDeliveryOutcome = iota
	roomDeliverySessionNotFound
	roomDeliveryNoRoom
	roomDeliveryRoomGone
)

// recordRoomDelivery marks the room's messages up to seq as handed to the chat
// session, clamped to what the room can actually deliver to its root. The ack
// endpoint calls it, and so does a chat turn that carries the delivered seq
// itself: the client's separate ack can be lost (it was, for a long-lived chat,
// and the same sub-agent report was handed over three times), while the turn
// that delivered the messages always reaches the gateway.
func recordRoomDelivery(ctx context.Context, sessions *ChatStreamSessions, rooms *RoomsDeps, providerID, heartbeatID string, seq int) (int, roomDeliveryOutcome, error) {
	metadata, found, err := sessions.roomDeliveryTarget(providerID, heartbeatID)
	if err != nil {
		return 0, roomDeliveryRecorded, err
	}
	if !found {
		return 0, roomDeliverySessionNotFound, nil
	}
	roomID, found, err := rooms.Store.RoomForSession(ctx, metadata.ID)
	if err != nil {
		return 0, roomDeliveryRecorded, err
	}
	if !found {
		return 0, roomDeliveryNoRoom, nil
	}
	rm, err := rooms.Store.Get(ctx, roomID)
	if errors.Is(err, room.ErrRoomNotFound) {
		return 0, roomDeliveryRoomGone, nil
	}
	if err != nil {
		return 0, roomDeliveryRecorded, err
	}
	maxSeq, err := rooms.Store.MaxDeliverableSeq(ctx, roomID, rm.CreatedByAgentID)
	if err != nil {
		return 0, roomDeliveryRecorded, err
	}
	deliveredSeq, found, err := sessions.acknowledgeRoomDelivery(providerID, heartbeatID, seq, maxSeq)
	if err != nil {
		return 0, roomDeliveryRecorded, err
	}
	if !found {
		return 0, roomDeliverySessionNotFound, nil
	}
	return deliveredSeq, roomDeliveryRecorded, nil
}

func mentionsAgent(mentions []string, agentID string) bool {
	for _, mention := range mentions {
		if mention == agentID {
			return true
		}
	}
	return false
}

func truncatePendingRoomMessage(content string) (string, bool) {
	runes := []rune(content)
	if len(runes) <= maxPendingMessageRunes {
		return content, false
	}
	return string(runes[:maxPendingMessageRunes]), true
}

func chatSubagentsFor(req *http.Request, events *sessionlog.Store, participants []room.Participant, summaries map[string]room.AgentSummary, rootSessionID string) ([]chatSubagentView, error) {
	subagents := make([]room.Participant, 0, len(participants))
	for _, participant := range participants {
		if participant.SessionID != rootSessionID {
			subagents = append(subagents, participant)
		}
	}
	listed, err := roomstate.Participants(req.Context(), events, subagents, summaries, "")
	if err != nil {
		return nil, err
	}
	views := make([]chatSubagentView, len(listed))
	for i, p := range listed {
		views[i].Participant = p
	}
	return views, nil
}

func writeEmptyChatSubagents(w http.ResponseWriter, boardTasks []tools.TaskSummary) {
	writeJSON(w, http.StatusOK, chatSubagentsResponse{Pending: []chatPendingMessage{}, Subagents: []chatSubagentView{}, Tasks: boardTasks})
}

// sharedBoardSummaries is the chat's board for the response's tasks field: nil
// (field absent) with the switch off, an empty board, or a board that cannot be
// read (logged; the response must not fail for it).
func sharedBoardSummaries(ctx context.Context, harness *HarnessDeps, chatSessionID string) []tools.TaskSummary {
	if !harness.sharedTasksOn() {
		return nil
	}
	board, err := harness.Engine.Room.BoardTasks(ctx, chatSessionID)
	if err != nil {
		log.Printf("httpapi: sohbet görev panosu okunamadı (%s): %v", chatSessionID, err)
		return nil
	}
	if len(board) == 0 {
		return nil
	}
	return tools.NewTaskBoard(board)
}

// attachWorkspaceViews adds the workspace object to the rows of isolated workers.
// One query for the room's records; git only for the worktrees that exist, with
// its answers cached and bounded in time (workspaceViewCache).
func attachWorkspaceViews(ctx context.Context, store *room.Store, cache *workspaceViewCache, roomID string, subagents []chatSubagentView) error {
	records, err := store.WorkspacesFor(ctx, roomID)
	if err != nil {
		return err
	}
	if len(records) == 0 {
		return nil
	}
	byAgent := make(map[string]room.Workspace, len(records))
	for _, rec := range records {
		byAgent[rec.AgentID] = rec
	}
	var rows []int
	var recs []room.Workspace
	for i := range subagents {
		if rec, ok := byAgent[subagents[i].AgentID]; ok {
			rows = append(rows, i)
			recs = append(recs, rec)
		}
	}
	for n, v := range cache.views(ctx, recs) {
		subagents[rows[n]].Workspace = v
	}
	return nil
}
