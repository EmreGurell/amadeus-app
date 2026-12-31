package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/conversation"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

func TestChatSubagentsResolveChatAndHeartbeatSessions(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	sessions, err := NewChatStreamSessions(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	chat, err := sessions.acquire(chatStreamRequest{AgentID: "hera", SessionID: "heartbeat-cli"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := sessions.bind(chat, "provider-session", "claude-account"); err != nil {
		t.Fatal(err)
	}
	sessions.release(chat)
	rootSessionID := chat.ID

	// The endpoint must resolve this ID from disk after the in-memory cache is gone.
	sessions, err = NewChatStreamSessions(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	events, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := events.Close(); err != nil {
			t.Errorf("close event store: %v", err)
		}
	})
	roomStore, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := roomStore.Close(); err != nil {
			t.Errorf("close room store: %v", err)
		}
	})
	conversations, err := conversation.NewStore(filepath.Join(t.TempDir(), "conversations"))
	if err != nil {
		t.Fatal(err)
	}
	harness := &HarnessDeps{
		Engine: &engine.Deps{}, Broker: approval.NewBroker(),
		Conversations: conversations, Events: events,
	}
	rooms := &RoomsDeps{Store: roomStore, Dispatcher: NewRoomDispatcher(events)}
	handler := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil,
		rooms, testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), harness,
		WithChatStreamSessions(sessions))

	roomWorkDir := t.TempDir()
	if _, err := roomStore.CreateRoom(ctx, "room-cli", "hera", rootSessionID, roomWorkDir,
		room.DefaultMaxTurns, room.DefaultMaxCostUSD); err != nil {
		t.Fatal(err)
	}
	working, err := roomStore.Invite(ctx, "room-cli", "working", room.SessionIDFor("room-cli", "working"), "İşi yap\nsonucu yaz")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := roomStore.Invite(ctx, "room-cli", "done", room.SessionIDFor("room-cli", "done"), "Bitti görevi"); err != nil {
		t.Fatal(err)
	}
	if _, err := roomStore.Invite(ctx, "room-cli", "left", room.SessionIDFor("room-cli", "left"), "Ayrılan görev"); err != nil {
		t.Fatal(err)
	}
	longMessage := strings.Repeat("ö", 301)
	if _, err := roomStore.Post(ctx, "room-cli", "working", longMessage, nil); err != nil {
		t.Fatal(err)
	}
	if err := NewRoomDispatcher(events).Dispatch(ctx, "working", working.SessionID, roomWorkDir, "İşi yap", nil); err != nil {
		t.Fatal(err)
	}
	longQueuedPrompt := strings.Repeat("ö", 205)
	if _, err := events.Enqueue(ctx, sessionlog.Command{
		ID: "queued-long-steer", SessionID: working.SessionID, Type: "turn.steer",
		Payload: mustJSON(map[string]string{"turn_id": "queued-long-turn", "prompt": longQueuedPrompt}),
	}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := roomStore.Leave(ctx, "room-cli", "left", "Görev tamamlandı"); err != nil {
		t.Fatal(err)
	}

	response := requestChatSubagents(t, handler, "/v1/chat/subagents?cli_session_id=provider-session")
	if response.Room == nil || response.Room.ID != "room-cli" || response.Room.WorkDir != roomWorkDir {
		t.Fatalf("room = %+v, want room-cli", response.Room)
	}
	if response.RootAgentID != "hera" || response.DeliveredSeq != 0 || response.Pending == nil || len(response.Pending) != 1 {
		t.Fatalf("root delivery fields = root:%q delivered:%d pending:%+v", response.RootAgentID, response.DeliveredSeq, response.Pending)
	}
	if len(response.Subagents) != 3 {
		t.Fatalf("subagents = %+v, want only the three invitees", response.Subagents)
	}
	byID := make(map[string]chatSubagentView, len(response.Subagents))
	for _, subagent := range response.Subagents {
		byID[subagent.AgentID] = subagent
	}
	if _, includesCreator := byID["hera"]; includesCreator {
		t.Fatal("room creator was returned as a subagent")
	}
	if byID["working"].State != "working" || byID["working"].TurnStartedAt != nil ||
		byID["working"].ActiveTurnID != "" || byID["working"].QueuedTurnID == "" {
		t.Fatalf("working subagent = %+v", byID["working"])
	}
	if len(byID["working"].Queued) != 2 || byID["working"].Queued[0].Kind != "start" ||
		byID["working"].Queued[0].Prompt != "İşi yap" || byID["working"].Queued[0].CommandID == "" ||
		byID["working"].Queued[1].Kind != "steer" || utf8.RuneCountInString(byID["working"].Queued[1].Prompt) != 200 ||
		!strings.HasSuffix(byID["working"].Queued[1].Prompt, "…") {
		t.Fatalf("queued commands = %+v", byID["working"].Queued)
	}
	queuedTurnID := byID["working"].QueuedTurnID
	if _, err := events.ClaimNext(ctx, "chat-subagents-test", time.Now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	claimed := requestChatSubagents(t, handler, "/v1/chat/subagents?cli_session_id=provider-session")
	claimedWorkingFound := false
	for _, subagent := range claimed.Subagents {
		if subagent.AgentID == "working" {
			claimedWorkingFound = true
			if subagent.ActiveTurnID != "" || subagent.QueuedTurnID != queuedTurnID || subagent.TurnStartedAt != nil {
				t.Fatalf("claimed but unstarted subagent = %+v", subagent)
			}
			if len(subagent.Queued) != 1 || subagent.Queued[0].CommandID != "queued-long-steer" {
				t.Fatalf("claimed queue = %+v, want only the unclaimed steer", subagent.Queued)
			}
		}
	}
	if !claimedWorkingFound {
		t.Fatal("claimed response omitted working subagent")
	}
	if _, err := events.Append(ctx, sessionlog.Event{
		SessionID: working.SessionID, TurnID: queuedTurnID, Type: sessionlog.TurnStarted,
		Payload: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	started := requestChatSubagents(t, handler, "/v1/chat/subagents?cli_session_id=provider-session")
	startedWorkingFound := false
	for _, subagent := range started.Subagents {
		if subagent.AgentID == "working" {
			startedWorkingFound = true
			if subagent.ActiveTurnID != queuedTurnID || subagent.QueuedTurnID != "" || subagent.TurnStartedAt == nil {
				t.Fatalf("started subagent = %+v", subagent)
			}
		}
	}
	if !startedWorkingFound {
		t.Fatal("started response omitted working subagent")
	}
	if _, err := events.Append(ctx, sessionlog.Event{
		SessionID: working.SessionID, TurnID: queuedTurnID, ItemID: "approval-1",
		Type: sessionlog.ApprovalAsked, Payload: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	awaitingApproval := requestChatSubagents(t, handler, "/v1/chat/subagents?cli_session_id=provider-session")
	awaitingApprovalFound := false
	for _, subagent := range awaitingApproval.Subagents {
		if subagent.AgentID == "working" {
			awaitingApprovalFound = true
			if !subagent.AwaitingApproval {
				t.Fatalf("subagent awaiting approval = %+v, want awaiting_approval", subagent)
			}
		}
	}
	if !awaitingApprovalFound {
		t.Fatal("approval response omitted working subagent")
	}
	if _, err := events.Append(ctx, sessionlog.Event{
		SessionID: working.SessionID, TurnID: queuedTurnID, ItemID: "approval-1",
		Type: sessionlog.ApprovalDecided, Payload: json.RawMessage(`{"decision":"once"}`),
	}); err != nil {
		t.Fatal(err)
	}
	resolvedApproval := requestChatSubagents(t, handler, "/v1/chat/subagents?cli_session_id=provider-session")
	for _, subagent := range resolvedApproval.Subagents {
		if subagent.AgentID == "working" && subagent.AwaitingApproval {
			t.Fatalf("resolved approval still awaits approval: %+v", subagent)
		}
	}
	if byID["done"].State != "done" || byID["done"].Task != "Bitti görevi" {
		t.Fatalf("done subagent = %+v", byID["done"])
	}
	if byID["left"].State != "left" || byID["left"].LeftAt == nil {
		t.Fatalf("left subagent = %+v", byID["left"])
	}
	if utf8.RuneCountInString(byID["working"].LastMessage) != 300 || !strings.HasSuffix(byID["working"].LastMessage, "…") {
		t.Fatalf("last message length/suffix = %d/%q", utf8.RuneCountInString(byID["working"].LastMessage), byID["working"].LastMessage)
	}

	firstTurn, err := sessions.acquire(chatStreamRequest{AgentID: "hera", SessionID: "heartbeat-first"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := roomStore.CreateRoom(ctx, "room-heartbeat", "hera", firstTurn.ID, t.TempDir(),
		room.DefaultMaxTurns, room.DefaultMaxCostUSD); err != nil {
		t.Fatal(err)
	}
	heartbeatResponse := requestChatSubagents(t, handler, "/v1/chat/subagents?session_id=heartbeat-first")
	if heartbeatResponse.Room == nil || heartbeatResponse.Room.ID != "room-heartbeat" {
		t.Fatalf("heartbeat lookup room = %+v", heartbeatResponse.Room)
	}

	unknownResponse := requestChatSubagents(t, handler, "/v1/chat/subagents?cli_session_id=unknown-provider")
	if unknownResponse.Room != nil || len(unknownResponse.Subagents) != 0 {
		t.Fatalf("unknown id response = %+v, want null room and empty list", unknownResponse)
	}
}

func TestChatSubagentsPendingDeliveryAndAcknowledgement(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	sessions, err := NewChatStreamSessions(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	chat, err := sessions.acquire(chatStreamRequest{AgentID: "hera", SessionID: "heartbeat-first"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := sessions.bind(chat, "provider-first", "claude-account"); err != nil {
		t.Fatal(err)
	}
	sessions.release(chat)

	roomStore, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := roomStore.Close(); err != nil {
			t.Errorf("close room store: %v", err)
		}
	})
	if _, err := roomStore.CreateRoom(ctx, "room-delivery", "hera", chat.ID, t.TempDir(),
		room.DefaultMaxTurns, room.DefaultMaxCostUSD); err != nil {
		t.Fatal(err)
	}
	if _, err := roomStore.Invite(ctx, "room-delivery", "reviewer", room.SessionIDFor("room-delivery", "reviewer"), "incele"); err != nil {
		t.Fatal(err)
	}
	if _, err := roomStore.Post(ctx, "room-delivery", "hera", "kök notu", nil); err != nil {
		t.Fatal(err)
	}
	longContent := "@hera " + strings.Repeat("ö", 4_100)
	agentMessage, err := roomStore.Post(ctx, "room-delivery", "reviewer", longContent, []string{"hera"})
	if err != nil {
		t.Fatal(err)
	}
	rootMessage, err := roomStore.Post(ctx, "room-delivery", "hera", "daha yeni kök mesajı", nil)
	if err != nil {
		t.Fatal(err)
	}
	if rootMessage.Seq <= agentMessage.Seq {
		t.Fatalf("root message seq = %d, want after agent message seq %d", rootMessage.Seq, agentMessage.Seq)
	}
	if _, err := roomStore.Post(ctx, "room-delivery", room.CallerUser, "başka ajana not", []string{"reviewer"}); err != nil {
		t.Fatal(err)
	}
	userMessage, err := roomStore.Post(ctx, "room-delivery", room.CallerUser, "kök için kullanıcı notu", []string{"hera"})
	if err != nil {
		t.Fatal(err)
	}
	events, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := events.Close(); err != nil {
			t.Errorf("close event store: %v", err)
		}
	})
	conversations, err := conversation.NewStore(filepath.Join(t.TempDir(), "conversations"))
	if err != nil {
		t.Fatal(err)
	}
	harness := &HarnessDeps{Engine: &engine.Deps{}, Broker: approval.NewBroker(), Conversations: conversations, Events: events}
	rooms := &RoomsDeps{Store: roomStore, Dispatcher: NewRoomDispatcher(events)}
	newHandler := func(chatSessions *ChatStreamSessions) http.Handler {
		return NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil,
			rooms, testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), harness,
			WithChatStreamSessions(chatSessions))
	}

	response := requestChatSubagents(t, newHandler(sessions), "/v1/chat/subagents?cli_session_id=provider-first")
	if response.RootAgentID != "hera" || response.DeliveredSeq != 0 || len(response.Pending) != 2 {
		t.Fatalf("pending response = %+v", response)
	}
	pending := response.Pending[0]
	if pending.Seq != agentMessage.Seq || pending.AgentID != "reviewer" || !pending.MentionsRoot || !pending.Truncated ||
		len([]rune(pending.Content)) != maxPendingMessageRunes {
		t.Fatalf("pending message = %+v, want truncated reviewer message mentioning root", pending)
	}
	userPending := response.Pending[1]
	if userPending.Seq != userMessage.Seq || userPending.AgentID != room.CallerUser || userPending.Content != "kök için kullanıcı notu" ||
		!userPending.MentionsRoot || userPending.Truncated {
		t.Fatalf("user pending message = %+v, want root-directed dashboard message", userPending)
	}

	active, err := sessions.acquire(chatStreamRequest{AgentID: "hera", SessionID: "heartbeat-next", CLISessionID: "provider-first"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sessions.release(active)
	body, err := json.Marshal(chatSubagentsAckRequest{CLISessionID: "provider-first", Seq: userPending.Seq + 1_000})
	if err != nil {
		t.Fatal(err)
	}
	ack := doRequest(t, newHandler(sessions), http.MethodPost, "/v1/chat/subagents/ack", string(body), nil)
	if ack.Code != http.StatusOK || !strings.Contains(ack.Body.String(), fmt.Sprintf(`"delivered_seq":%d`, userPending.Seq)) {
		t.Fatalf("ack status/body = %d/%s", ack.Code, ack.Body.String())
	}

	lowerBody, _ := json.Marshal(chatSubagentsAckRequest{CLISessionID: "provider-first", Seq: 1})
	lowerAck := doRequest(t, newHandler(sessions), http.MethodPost, "/v1/chat/subagents/ack", string(lowerBody), nil)
	if lowerAck.Code != http.StatusOK || !strings.Contains(lowerAck.Body.String(), fmt.Sprintf(`"delivered_seq":%d`, userPending.Seq)) {
		t.Fatalf("lower ack status/body = %d/%s, want monotonic delivered sequence", lowerAck.Code, lowerAck.Body.String())
	}

	restarted, err := NewChatStreamSessions(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := restarted.chatMetadataForCLI("provider-first")
	if err != nil || meta.RoomDeliveredSeq != userPending.Seq {
		t.Fatalf("persisted delivered sequence = %d, error = %v; want %d", meta.RoomDeliveredSeq, err, userPending.Seq)
	}
	afterAck := requestChatSubagents(t, newHandler(restarted), "/v1/chat/subagents?cli_session_id=provider-first")
	if afterAck.DeliveredSeq != userPending.Seq || len(afterAck.Pending) != 0 {
		t.Fatalf("after ack response = %+v, want empty pending at seq %d", afterAck, userPending.Seq)
	}

	noRoomChat, err := restarted.acquire(chatStreamRequest{AgentID: "hera", SessionID: "heartbeat-no-room"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.bind(noRoomChat, "provider-no-room", "claude-account"); err != nil {
		t.Fatal(err)
	}
	restarted.release(noRoomChat)
	noRoomBody := `{"cli_session_id":"provider-no-room","seq":8}`
	noRoomAck := doRequest(t, newHandler(restarted), http.MethodPost, "/v1/chat/subagents/ack", noRoomBody, nil)
	if noRoomAck.Code != http.StatusBadRequest {
		t.Fatalf("chat without room ack status/body = %d/%s, want 400", noRoomAck.Code, noRoomAck.Body.String())
	}

	unknownBody := `{"cli_session_id":"unknown-chat","seq":8}`
	unknown := doRequest(t, newHandler(restarted), http.MethodPost, "/v1/chat/subagents/ack", unknownBody, nil)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown ack status/body = %d/%s, want 404", unknown.Code, unknown.Body.String())
	}
}

func requestChatSubagents(t *testing.T, handler http.Handler, path string) chatSubagentsResponse {
	t.Helper()
	recorder := doRequest(t, handler, http.MethodGet, path, "", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET %s status = %d, body = %s", path, recorder.Code, recorder.Body.String())
	}
	var response chatSubagentsResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return response
}

// A chat turn that hands sub-agent messages over carries the delivered seq with
// it, so the delivery is recorded even when the client's separate ack is lost.
func TestRoomDeliveryIsRecordedWithoutASeparateAck(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	sessions, err := NewChatStreamSessions(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	chat, err := sessions.acquire(chatStreamRequest{AgentID: "hera", SessionID: "heartbeat-first"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := sessions.bind(chat, "provider-first", "claude-account"); err != nil {
		t.Fatal(err)
	}
	sessions.release(chat)

	roomStore, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = roomStore.Close() })
	if _, err := roomStore.CreateRoom(ctx, "room-1", "hera", chat.ID, t.TempDir(), 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := roomStore.Invite(ctx, "room-1", "reviewer", room.SessionIDFor("room-1", "reviewer"), "incele"); err != nil {
		t.Fatal(err)
	}
	first, err := roomStore.Post(ctx, "room-1", "reviewer", "@hera rapor", []string{"hera"})
	if err != nil {
		t.Fatal(err)
	}
	rooms := &RoomsDeps{Store: roomStore}

	delivered, outcome, err := recordRoomDelivery(ctx, sessions, rooms, "provider-first", "", first.Seq)
	if err != nil || outcome != roomDeliveryRecorded || delivered != first.Seq {
		t.Fatalf("recordRoomDelivery = %d, %v, %v; want %d recorded", delivered, outcome, err, first.Seq)
	}
	// Persisted: a fresh process still knows the messages were delivered.
	restarted, err := NewChatStreamSessions(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := restarted.chatMetadataForCLI("provider-first")
	if err != nil || meta.RoomDeliveredSeq != first.Seq {
		t.Fatalf("persisted delivered seq = %d (%v), want %d", meta.RoomDeliveredSeq, err, first.Seq)
	}
	pending, err := roomStore.ParticipantMessages(ctx, "room-1", meta.RoomDeliveredSeq, "hera", 20)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after delivery = %d (%v), want 0 so the report is not handed over again", len(pending), err)
	}

	// A claim beyond what the room holds is clamped, never trusted.
	if got, _, _ := recordRoomDelivery(ctx, sessions, rooms, "provider-first", "", first.Seq+1000); got != first.Seq {
		t.Fatalf("delivered after an inflated claim = %d, want clamp to %d", got, first.Seq)
	}
	if _, outcome, err := recordRoomDelivery(ctx, sessions, rooms, "unknown-provider", "", 1); err != nil || outcome != roomDeliverySessionNotFound {
		t.Fatalf("unknown session: %v, %v", outcome, err)
	}
}

func TestChatStreamRequestDecodesTheDeliveredSeq(t *testing.T) {
	var body chatStreamRequest
	if err := json.Unmarshal([]byte(`{"prompt":"x","room_delivered_seq":19}`), &body); err != nil {
		t.Fatal(err)
	}
	if body.RoomDeliveredSeq != 19 {
		t.Fatalf("RoomDeliveredSeq = %d, want 19 (the field name the dashboard sends)", body.RoomDeliveredSeq)
	}
}

func chatWithRoomMessage(t *testing.T, rooms *RoomsDeps, sessions *ChatStreamSessions) (messageSeq int) {
	t.Helper()
	ctx := context.Background()
	chat, err := sessions.acquire(chatStreamRequest{Brand: "claude"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := sessions.bind(chat, "provider-room", "claude-1"); err != nil {
		t.Fatal(err)
	}
	sessions.release(chat)
	if _, err := rooms.Store.CreateRoom(ctx, "room-1", "brand:claude", chat.ID, t.TempDir(), 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := rooms.Store.Invite(ctx, "room-1", "reviewer", room.SessionIDFor("room-1", "reviewer"), "incele"); err != nil {
		t.Fatal(err)
	}
	message, err := rooms.Store.Post(ctx, "room-1", "reviewer", "@brand:claude rapor", []string{"brand:claude"})
	if err != nil {
		t.Fatal(err)
	}
	return message.Seq
}

func deliveredSeqOf(t *testing.T, sessions *ChatStreamSessions) int {
	t.Helper()
	meta, err := sessions.chatMetadataForCLI("provider-room")
	if err != nil {
		t.Fatal(err)
	}
	return meta.RoomDeliveredSeq
}

func chatStreamWithRooms(t *testing.T, exec *fakeStreamExecutor) (http.Handler, *RoomsDeps, *ChatStreamSessions) {
	t.Helper()
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	t.Cleanup(func() { _ = f.events.Close() })
	sessions, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	roomStore, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = roomStore.Close() })
	rooms := &RoomsDeps{Store: roomStore}
	// A turn outlives a lost client and still writes the session store: its
	// end is waited for before the stores close and TempDir is removed.
	registry := turnregistry.New()
	t.Cleanup(registry.Shutdown)
	handler := NewHandler(testRouter(t, exec), testVaultStore(t), "", testMemDeps(t), nil, rooms, testSkillsDeps(t),
		testAccountsTable(t), testAccountAuthDeps(t), f.deps, WithChatStreamSessions(sessions), WithTurnRegistry(registry))
	return handler, rooms, sessions
}

func TestChatStreamRecordsTheDeliveredSeqOnceTheTurnStarts(t *testing.T) {
	exec := &fakeStreamExecutor{events: []router.StreamEvent{{Type: "text", Delta: "ok"}, {Type: "done", CLISessionID: "provider-room"}}}
	handler, rooms, sessions := chatStreamWithRooms(t, exec)
	seq := chatWithRoomMessage(t, rooms, sessions)

	body := fmt.Sprintf(`{"brand":"claude","prompt":"alt ajan mesajı","cli_session_id":"provider-room","room_delivered_seq":%d}`, seq)
	rec := doRequest(t, handler, http.MethodPost, "/v1/chat/stream", body, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := deliveredSeqOf(t, sessions); got != seq {
		t.Fatalf("delivered seq after the turn = %d, want %d: the delivery was not recorded with the turn", got, seq)
	}
}

func TestChatStreamLeavesTheMessagesPendingWhenTheTurnNeverStarts(t *testing.T) {
	exec := &fakeStreamExecutor{err: errors.New("no CLI could start")}
	handler, rooms, sessions := chatStreamWithRooms(t, exec)
	seq := chatWithRoomMessage(t, rooms, sessions)

	body := fmt.Sprintf(`{"brand":"claude","prompt":"alt ajan mesajı","cli_session_id":"provider-room","room_delivered_seq":%d}`, seq)
	rec := doRequest(t, handler, http.MethodPost, "/v1/chat/stream", body, nil)
	if rec.Code == http.StatusOK {
		t.Fatalf("a turn that could not start answered 200: %s", rec.Body.String())
	}
	if got := deliveredSeqOf(t, sessions); got != 0 {
		t.Fatalf("delivered seq = %d, want 0: messages the model never saw were marked delivered", got)
	}
}

// The delivery is the model's to have seen; it must be recorded even when the
// client that asked for the turn can no longer be written to.
func TestChatStreamRecordsTheDeliveredSeqEvenIfTheClientCannotBeWritten(t *testing.T) {
	exec := &fakeStreamExecutor{events: []router.StreamEvent{{Type: "text", Delta: "ok"}, {Type: "done", CLISessionID: "provider-room"}}}
	handler, rooms, sessions := chatStreamWithRooms(t, exec)
	seq := chatWithRoomMessage(t, rooms, sessions)

	body := fmt.Sprintf(`{"brand":"claude","prompt":"alt ajan mesajı","cli_session_id":"provider-room","room_delivered_seq":%d}`, seq)
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(body))
	handler.ServeHTTP(&failingChatStreamResponseWriter{}, request)

	if got := deliveredSeqOf(t, sessions); got != seq {
		t.Fatalf("delivered seq = %d, want %d: a lost client must not make the same report get handed over again", got, seq)
	}
}
