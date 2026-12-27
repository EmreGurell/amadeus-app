// Package roomstate is the shared live view used by chat polling and RoomStatus.
package roomstate

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
)

const maxQueuedPromptRunes = 200
const maxApprovalSummaryRunes = 80

type Participant struct {
	AgentID          string            `json:"agent_id"`
	SessionID        string            `json:"session_id"`
	Task             string            `json:"task"`
	State            string            `json:"state"`
	AwaitingApproval bool              `json:"awaiting_approval"`
	ActiveTurnID     string            `json:"active_turn_id,omitempty"`
	QueuedTurnID     string            `json:"queued_turn_id,omitempty"`
	JoinedAt         time.Time         `json:"joined_at"`
	LeftAt           *time.Time        `json:"left_at,omitempty"`
	TurnStartedAt    *time.Time        `json:"turn_started_at,omitempty"`
	LastActivityAt   *time.Time        `json:"last_activity_at,omitempty"`
	LastMessage      string            `json:"last_message"`
	Queued           []QueuedCommand   `json:"queued"`
	Approvals        []PendingApproval `json:"approvals"`
	// LastNotice (H7.3e-1a) is the last thing the participant handed to the
	// person, without what it was: the clients' mark and notification. Absent
	// when it made none.
	LastNotice *LastNotice `json:"last_notice,omitempty"`
}

// LastNotice names a delivery in the participant's own session log: its id,
// when it was made, and whether it was a "notice", a "file" or an "artifact".
type LastNotice struct {
	ID   string    `json:"id"`
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
}

var lastNoticeKinds = map[sessionlog.Type]string{
	sessionlog.UserNotice: "notice", sessionlog.UserFile: "file", sessionlog.UserArtifact: "artifact",
}

type QueuedCommand struct {
	CommandID string    `json:"command_id"`
	Kind      string    `json:"kind"`
	Prompt    string    `json:"prompt"`
	CreatedAt time.Time `json:"created_at"`
}

type PendingApproval struct {
	ID        string    `json:"id"`
	Tool      string    `json:"tool"`
	Summary   string    `json:"summary"`
	CreatedAt time.Time `json:"created_at"`
}

func Participants(ctx context.Context, events *sessionlog.Store, participants []room.Participant, summaries map[string]room.AgentSummary, activeSessionID string) ([]Participant, error) {
	out := make([]Participant, 0, len(participants))
	for _, participant := range participants {
		view, err := participantView(ctx, events, participant, summaries[participant.AgentID])
		if err != nil {
			return nil, err
		}
		// A CLI chat need not have an H2 projection. The session currently
		// executing RoomStatus is still observably working.
		if participant.SessionID == activeSessionID && view.State == "done" {
			view.State = "working"
		}
		out = append(out, view)
	}
	return out, nil
}

func participantView(ctx context.Context, events *sessionlog.Store, participant room.Participant, summary room.AgentSummary) (Participant, error) {
	view := Participant{
		AgentID: participant.AgentID, SessionID: participant.SessionID, Task: summary.Task,
		State: "done", JoinedAt: participant.JoinedAt, LeftAt: participant.LeftAt,
		LastMessage: truncateSubagentMessage(summary.LastMessage),
		Queued:      []QueuedCommand{}, Approvals: []PendingApproval{},
		LastActivityAt: timePointer(participant.JoinedAt),
	}
	if participant.LeftAt != nil {
		view.State = "left"
	}
	if events != nil {
		if err := populateProjection(ctx, events, &view); err != nil {
			return Participant{}, err
		}
		if err := populateLastNotice(ctx, events, &view); err != nil {
			return Participant{}, err
		}
		if participant.LeftAt == nil {
			if err := populateActiveCommand(ctx, events, &view); err != nil {
				return Participant{}, err
			}
			if err := populateQueued(ctx, events, &view); err != nil {
				return Participant{}, err
			}
		}
	}
	if summary.LastActivityAt.After(*view.LastActivityAt) {
		view.LastActivityAt = timePointer(summary.LastActivityAt)
	}
	return view, nil
}

func populateProjection(ctx context.Context, events *sessionlog.Store, view *Participant) error {
	projection, err := events.ReadProjection(ctx, view.SessionID)
	if errors.Is(err, sessionlog.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	view.LastActivityAt = timePointer(projection.UpdatedAt)
	view.AwaitingApproval = projection.PendingApprovals > 0
	if view.LeftAt == nil {
		if projection.Status == "failed" {
			view.State = "failed"
		}
		view.ActiveTurnID = projection.ActiveTurnID
		if view.ActiveTurnID != "" {
			view.State = "working"
			started, found, err := events.TurnStartedAt(ctx, view.SessionID, view.ActiveTurnID)
			if err != nil {
				return err
			}
			if !found {
				started = projection.UpdatedAt
			}
			view.TurnStartedAt = timePointer(started)
		}
	}
	if view.AwaitingApproval {
		return populateApprovals(ctx, events, view)
	}
	return nil
}

func populateLastNotice(ctx context.Context, events *sessionlog.Store, view *Participant) error {
	event, found, err := events.LastDelivery(ctx, view.SessionID)
	if err != nil || !found {
		return err
	}
	// The event's own time, as the sub-agent's view shows it.
	var payload struct {
		At time.Time `json:"at"`
	}
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return err
	}
	if payload.At.IsZero() {
		payload.At = event.CreatedAt
	}
	view.LastNotice = &LastNotice{ID: event.ItemID, At: payload.At, Kind: lastNoticeKinds[event.Type]}
	return nil
}

func populateActiveCommand(ctx context.Context, events *sessionlog.Store, view *Participant) error {
	command, found, err := events.ActiveCommand(ctx, view.SessionID)
	if err != nil || !found {
		return err
	}
	view.State = "working"
	var payload struct {
		TurnID string `json:"turn_id"`
	}
	if err := json.Unmarshal(command.Command.Payload, &payload); err != nil {
		return err
	}
	if payload.TurnID != view.ActiveTurnID {
		view.QueuedTurnID = payload.TurnID
	}
	return nil
}

func populateQueued(ctx context.Context, events *sessionlog.Store, view *Participant) error {
	queued, err := events.QueuedTurnCommands(ctx, view.SessionID)
	if err != nil {
		return err
	}
	for _, item := range queued {
		var payload struct {
			Prompt string `json:"prompt"`
		}
		if err := json.Unmarshal(item.Command.Payload, &payload); err != nil {
			return err
		}
		kind := strings.TrimPrefix(item.Command.Type, "turn.")
		if kind != "start" && kind != "steer" {
			return errors.New("unknown queued turn command type")
		}
		view.Queued = append(view.Queued, QueuedCommand{
			CommandID: item.Command.ID, Kind: kind,
			Prompt: truncateQueuedPrompt(payload.Prompt), CreatedAt: item.CreatedAt,
		})
	}
	return nil
}

func populateApprovals(ctx context.Context, events *sessionlog.Store, view *Participant) error {
	pending, err := events.PendingApprovalEvents(ctx, view.SessionID)
	if err != nil {
		return err
	}
	for _, event := range pending {
		var payload struct {
			Tool    string `json:"tool"`
			Summary string `json:"summary"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			return err
		}
		summary := []rune(payload.Summary)
		if len(summary) > maxApprovalSummaryRunes {
			summary = summary[:maxApprovalSummaryRunes]
		}
		view.Approvals = append(view.Approvals, PendingApproval{
			ID: event.ItemID, Tool: payload.Tool, Summary: strings.Join(strings.Fields(string(summary)), " "), CreatedAt: event.CreatedAt,
		})
	}
	return nil
}

func truncateQueuedPrompt(prompt string) string {
	runes := []rune(prompt)
	if len(runes) <= maxQueuedPromptRunes {
		return prompt
	}
	return string(runes[:maxQueuedPromptRunes-1]) + "…"
}

func timePointer(value time.Time) *time.Time { return &value }

func truncateSubagentMessage(content string) string {
	if utf8.RuneCountInString(content) <= 300 {
		return content
	}
	runes := []rune(content)
	return strings.TrimRight(string(runes[:299]), "\r\n") + "…"
}
