package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/roomstate"
	"amadeus/internal/harness/sessionlog"
)

type roomStatusTool struct {
	roomIdentity
	events *sessionlog.Store
	agents *agents.Table
}

func NewRoomStatus(store *room.Store, events *sessionlog.Store, agentsTable *agents.Table, sessionID string) Tool {
	return &roomStatusTool{roomIdentity: roomIdentity{store: store, sessionID: sessionID}, events: events, agents: agentsTable}
}

func (t *roomStatusTool) Name() string { return ToolRoomStatus }

// ReadOnly implements ReadOnlyTool.
func (t *roomStatusTool) ReadOnly() bool { return true }

// ParallelSafe implements ParallelSafeTool (H2.6): reads the shared room and event stores.
func (t *roomStatusTool) ParallelSafe() bool { return true }

func (t *roomStatusTool) Schema() Schema {
	return Schema{
		Name: ToolRoomStatus,
		Description: "Read each room participant's status, turn and activity age, pending permissions and queued messages. " +
			"Check each room participant's real state before guessing why someone is slow: a participant waiting for a permission shows as awaiting approval, not as working.",
		Parameters: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
	}
}

func (t *roomStatusTool) Execute(ctx context.Context, input json.RawMessage) Result {
	var in map[string]json.RawMessage
	if result, ok := decode(input, &in); !ok {
		return result
	}
	if len(in) != 0 {
		return Fail(ClassInvalidInput, "RoomStatus boş girdi alır")
	}
	roomID, failure, ok := t.currentRoom(ctx)
	if !ok {
		return failure
	}
	participants, err := t.store.Participants(ctx, roomID)
	if err != nil {
		return Fail(ClassInvalidInput, "katılımcılar okunamadı: %v", err)
	}
	summaries, err := t.store.AgentSummaries(ctx, roomID)
	if err != nil {
		return Fail(ClassInvalidInput, "oda özeti okunamadı: %v", err)
	}
	views, err := roomstate.Participants(ctx, t.events, participants, summaries, t.sessionID)
	if err != nil {
		return Fail(ClassInvalidInput, "oda durumu okunamadı: %v", err)
	}
	var output strings.Builder
	now := time.Now()
	for _, view := range views {
		t.formatParticipant(&output, view, now)
	}
	return Ok(strings.TrimSpace(output.String()))
}

func (t *roomStatusTool) formatParticipant(output *strings.Builder, view roomstate.Participant, now time.Time) {
	name := view.AgentID
	if t.agents != nil {
		if agent, found := t.agents.Resolve(view.AgentID); found {
			name = agent.Name
		}
	}
	state := "boşta"
	switch {
	case view.LeftAt != nil:
		state = "ayrıldı"
	case view.AwaitingApproval:
		state = "izin bekliyor"
	case view.State == "failed":
		state = "başarısız"
	case view.State == "working":
		state = "çalışıyor"
	}
	queued := len(view.Queued)
	if view.QueuedTurnID != "" {
		queued++
	}
	fmt.Fprintf(output, "%s: %s · tur %s · son etkinlik %s önce · sıradaki mesaj %d\n",
		name, state, roomElapsed(now, view.TurnStartedAt), roomElapsed(now, view.LastActivityAt), queued)
	if view.LeftAt != nil {
		return
	}
	for _, pending := range view.Approvals {
		fmt.Fprintf(output, "  %s · %s · %s süredir izin bekliyor\n", pending.Tool, pending.Summary, roomElapsed(now, &pending.CreatedAt))
	}
}

func roomElapsed(now time.Time, since *time.Time) string {
	if since == nil {
		return "—"
	}
	seconds := max(0, int(now.Sub(*since).Seconds()))
	if seconds < 60 {
		return fmt.Sprintf("%d sn", seconds)
	}
	return fmt.Sprintf("%d dk", seconds/60)
}
