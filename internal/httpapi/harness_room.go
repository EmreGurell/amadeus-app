package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
)

// roomDispatcher implements tools.RoomDispatcher over the same durable
// sessionlog inbox POST /v1/harness/turns already uses (Amadeus#21 R3) -
// deliberately not a new queue or worker. Enqueueing here is the whole
// mechanism: RunWorker's already-running loop (started once at gateway
// startup, see apps/gateway/cmd/gateway/main.go) claims the command and runs
// it through executeQueuedTurn exactly like any other turn, with the room
// tool's own caller long since returned. That is what makes a mentioned
// agent's turn survive the mentioning agent's connection closing - the
// literal H2 guarantee this dispatcher borrows rather than reimplements.
type roomDispatcher struct {
	rooms    *room.Store
	events   *sessionlog.Store
	accounts *accounts.Table
}

// NewRoomDispatcher builds the dispatcher engine.Deps.RoomDispatcher expects.
// events is the same store RunWorker polls - there is exactly one inbox per
// gateway, shared by every turn regardless of what triggered it.
func NewRoomDispatcher(events *sessionlog.Store, accountTables ...*accounts.Table) tools.RoomDispatcher {
	var accountTable *accounts.Table
	if len(accountTables) > 0 {
		accountTable = accountTables[0]
	}
	return &roomDispatcher{events: events, accounts: accountTable}
}

func (d *roomDispatcher) Dispatch(ctx context.Context, agentID, sessionID, workDir, prompt string, preApproved []string) error {
	_, err := d.dispatch(ctx, "", agentID, sessionID, workDir, prompt, preApproved, nil)
	return err
}

// DispatchOnce reports whether a new command was enqueued. A key suppresses
// retries only while its earlier command is queued or running.
func (d *roomDispatcher) DispatchOnce(ctx context.Context, key, agentID, sessionID, workDir, prompt string, preApproved []string) (bool, error) {
	if key == "" {
		return false, fmt.Errorf("httpapi: stable room command key is required")
	}
	return d.dispatch(ctx, key, agentID, sessionID, workDir, prompt, preApproved, nil)
}

// DispatchOnceWithMessage binds the provider call and the queued command in one
// inbox transaction. The room database is separate: its keyed message is repaired
// until acknowledged, even when the original command has already finished.
func (d *roomDispatcher) DispatchOnceWithMessage(ctx context.Context, key, agentID, sessionID, workDir, prompt string, preApproved []string, record func(string) error) (bool, error) {
	if key == "" || record == nil {
		return false, fmt.Errorf("httpapi: stable room command key and message recorder are required")
	}
	return d.dispatch(ctx, key, agentID, sessionID, workDir, prompt, preApproved, record)
}

// roomKeyIDs are the command and turn ids a stable room command key gets.
func roomKeyIDs(key string) (commandID, turnID string) {
	sum := sha256.Sum256([]byte(key))
	return fmt.Sprintf("room-command-%x", sum), fmt.Sprintf("room-turn-%x", sum)
}

func (d *roomDispatcher) dispatch(ctx context.Context, key, agentID, sessionID, workDir, prompt string, preApproved []string, record func(string) error) (bool, error) {
	if d == nil || d.events == nil {
		return false, fmt.Errorf("httpapi: room dispatcher olmadan yapılandırılmış")
	}
	if err := d.roomOpen(ctx, sessionID); err != nil {
		return false, err
	}
	// An isolated worker's turn runs in its worktree, whoever queues it.
	workDir, err := tools.WorkDirForSession(ctx, d.rooms, sessionID, workDir)
	if err != nil {
		return false, err
	}

	accountID := ""
	model := ""
	if brand, isBrand := roomParticipantBrandID(agentID); isBrand {
		_, previousAccountID, err := d.events.LatestProviderSession(ctx, sessionID)
		if err != nil {
			return false, fmt.Errorf("httpapi: marka oda hesabı okunamadı: %w", err)
		}
		account, ok := roomCLIAccount(d.accounts, brand, previousAccountID)
		if !ok {
			return false, fmt.Errorf("httpapi: CLI hesabı yok")
		}
		accountID = account.ID
		model = account.Model
	}
	body := harnessStreamRequest{
		AgentID: agentID, AccountID: accountID, Model: model,
		SessionID: sessionID, WorkDir: workDir, Prompt: prompt,
		CommandID: sessionlog.NewID(), TurnID: sessionlog.NewID(),
		PreApproved:           preApproved,
		InheritedApprovalMode: d.inheritedApprovalMode(ctx, sessionID),
	}
	commandKey := key
	callID := tools.ToolCallID(ctx)
	if record != nil {
		if callID == "" {
			callID = sessionlog.NewID()
		}
		commandKey = key + ":call:" + callID
	}
	for {
		if key != "" {
			body.CommandID, body.TurnID = roomKeyIDs(commandKey)
		}
		payload, err := json.Marshal(body)
		if err != nil {
			return false, fmt.Errorf("httpapi: room turn kodlanamadı: %w", err)
		}
		command := sessionlog.Command{
			ID: body.CommandID, SessionID: body.SessionID, Type: "turn.start",
			ActorKind: sessionlog.ActorServer, ActorID: agentID,
			Origin: mustJSON(map[string]any{"transport": "room"}), Payload: payload,
		}
		var enqueued sessionlog.EnqueueResult
		var messageRecorded bool
		if record != nil {
			enqueued, messageRecorded, err = d.events.EnqueueRoomDispatch(ctx, key, callID, command)
		} else {
			enqueued, err = d.events.Enqueue(ctx, command, time.Time{})
		}
		if err != nil && !(key != "" && errors.Is(err, sessionlog.ErrCommandConflict)) {
			return false, fmt.Errorf("httpapi: room turu kuyruğa alınamadı: %w", err)
		}
		// Close may have committed after the first check and before Enqueue.
		if err := d.roomOpen(ctx, sessionID); err != nil {
			_, _, cancelErr := d.events.CancelQueuedCommand(ctx, sessionID, enqueued.Item.Command.ID)
			return false, errors.Join(err, cancelErr)
		}
		if record != nil {
			if !messageRecorded {
				// A deduped call may be bound to a different call's command.
				// Always repair its original turn, never the candidate above.
				var original harnessStreamRequest
				if err := json.Unmarshal(enqueued.Item.Command.Payload, &original); err != nil {
					return false, err
				}
				if err := record(original.TurnID); err != nil {
					return false, fmt.Errorf("httpapi: room task message could not be recorded: %w", err)
				}
				if err := d.events.RecordRoomDispatchMessage(ctx, enqueued.Item.Command.ID); err != nil {
					return false, err
				}
			}
			return !enqueued.Replayed, nil
		}
		if !enqueued.Replayed {
			return true, nil
		}
		switch enqueued.Item.Status {
		case "queued", "running":
			return false, nil
		case "completed", "failed", "cancelled":
			// Retain terminal rows and receipts. The predecessor's durable seq
			// gives concurrent retries the same next ID; the inbox's unique
			// command_id elects one insertion, without an in-memory lock.
			commandKey = fmt.Sprintf("%s:after:%d", key, enqueued.Item.Seq)
		default:
			return false, fmt.Errorf("httpapi: unexpected room command status %q", enqueued.Item.Status)
		}
	}
}

// InviteDispatchStatus is used only to describe a deduped call honestly: a
// completed retry repaired its message without restarting the finished task.
func (d *roomDispatcher) InviteDispatchStatus(ctx context.Context, key string) (string, error) {
	return d.events.RoomDispatchStatus(ctx, key, tools.ToolCallID(ctx))
}

// NewRoomDispatcherWithRooms also binds room terminal transitions to inbox cleanup.
func NewRoomDispatcherWithRooms(events *sessionlog.Store, rooms *room.Store, accounts ...*accounts.Table) tools.RoomDispatcher {
	d := NewRoomDispatcher(events, accounts...).(*roomDispatcher)
	d.BindRooms(rooms)
	return d
}
func (d *roomDispatcher) BindRooms(rooms *room.Store) {
	d.rooms = rooms
	if rooms == nil {
		return
	}
	rooms.SetCloseHook(func(ctx context.Context, id string, closedAt time.Time) error {
		return d.cancelClosedRoomCommands(ctx, id, closedAt)
	})
}

func (d *roomDispatcher) cancelClosedRoomCommands(ctx context.Context, id string, closedAt time.Time) error {
	participants, err := d.rooms.Participants(ctx, id)
	if err != nil {
		return err
	}
	for _, p := range participants {
		queued, err := retryInboxBusy(func() ([]sessionlog.InboxItem, error) {
			return d.events.QueuedTurnCommands(ctx, p.SessionID)
		})
		if err != nil {
			return err
		}
		for _, item := range queued {
			// A participant may be the main chat: close only retires room
			// deliveries, preserving the user's independently queued work.
			// The close transaction's timestamp survives a concurrent reopen.
			// Work queued later belongs to the reopened room and must survive.
			if !isRoomCommand(item.Command) || item.CreatedAt.After(closedAt) {
				continue
			}
			if _, err := retryInboxBusy(func() (bool, error) {
				_, cancelled, err := d.events.CancelQueuedCommand(ctx, p.SessionID, item.Command.ID)
				return cancelled, err
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// isRoomCommand uses the durable marker written by dispatch, rather than
// inferring the source from a session shared by room and user turns.
func isRoomCommand(cmd sessionlog.Command) bool {
	var origin struct {
		Transport string `json:"transport"`
	}
	return json.Unmarshal(cmd.Origin, &origin) == nil && origin.Transport == "room"
}

// interruptTaskRoomTurns targets only active room-origin commands in sessions
// owned by this room. Independent turns sharing another session are untouched.
func (d *HarnessDeps) interruptTaskRoomTurns(ctx context.Context, rooms *room.Store, roomID string) error {
	if d == nil || d.Events == nil {
		return fmt.Errorf("taskrunner: aktif tur denetimi kullanılamıyor")
	}
	rm, err := rooms.Get(ctx, roomID)
	if err != nil {
		return err
	}
	if rm.ClosedAt == nil {
		return fmt.Errorf("taskrunner: oda kapatma doğrulanamadı")
	}
	participants, err := rooms.Participants(ctx, roomID)
	if err != nil {
		return err
	}
	for _, participant := range participants {
		if participant.SessionID != room.SessionIDFor(roomID, participant.AgentID) {
			continue
		}
		items, err := d.Events.RunningTurnCommands(ctx, participant.SessionID)
		if err != nil {
			return err
		}
		seen := make(map[string]bool)
		for _, item := range items {
			if !isRoomCommand(item.Command) || item.CreatedAt.After(*rm.ClosedAt) {
				continue
			}
			var payload struct {
				TurnID string `json:"turn_id"`
			}
			if err := json.Unmarshal(item.Command.Payload, &payload); err != nil {
				return err
			}
			if payload.TurnID == "" {
				return fmt.Errorf("taskrunner: oda turu kimliği eksik")
			}
			seen[payload.TurnID] = true
			if _, err := d.interruptOrDeferTurn(ctx, payload.TurnID); err != nil {
				return err
			}
		}
		// A resumed native turn may be active or awaiting approval after its
		// inbox command finished. Only interrupt it if the original command
		// proves it was dispatched by this room before closure.
		projection, err := d.Events.ReadProjection(ctx, participant.SessionID)
		if errors.Is(err, sessionlog.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if projection.ActiveTurnID == "" || seen[projection.ActiveTurnID] {
			continue
		}
		item, found, err := d.Events.TurnCommand(ctx, participant.SessionID, projection.ActiveTurnID)
		if err != nil {
			return err
		}
		if !found || !isRoomCommand(item.Command) || item.CreatedAt.After(*rm.ClosedAt) {
			continue
		}
		if _, err := d.interruptOrDeferTurn(ctx, projection.ActiveTurnID); err != nil {
			return err
		}
	}
	return nil
}

func (d *roomDispatcher) roomOpen(ctx context.Context, sessionID string) error {
	if d.rooms == nil {
		return nil
	}
	id, found, err := d.rooms.RoomForSession(ctx, sessionID)
	if err != nil || !found {
		return err
	}
	rm, err := d.rooms.Get(ctx, id)
	if err != nil {
		return err
	}
	if rm.Status != room.StatusOpen {
		return fmt.Errorf("%w: %s (status=%s)", room.ErrRoomClosed, id, rm.Status)
	}
	return nil
}

func roomCLIAccount(source *accounts.Table, brand string, preferredAccountIDs ...string) (accounts.Account, bool) {
	if source == nil {
		return accounts.Account{}, false
	}
	active := source.ByBrand(brand)
	for _, preferredID := range preferredAccountIDs {
		if preferredID == "" {
			continue
		}
		for _, account := range active {
			if account.ID == preferredID && account.CanRunCLI() {
				return account, true
			}
		}
	}
	for _, account := range active {
		if account.CanRunCLI() {
			return account, true
		}
	}
	return accounts.Account{}, false
}

func roomProviderSessionForAccount(providerSessionID, providerAccountID, accountID string) string {
	if providerAccountID != "" && providerAccountID != accountID {
		return ""
	}
	return providerSessionID
}

func roomParticipantBrandID(id string) (string, bool) {
	brand, found := strings.CutPrefix(id, "brand:")
	if !found || !accounts.BridgeCLIBrand(brand) {
		return "", false
	}
	return brand, true
}
