package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
)

type brandSubagentsFixture struct {
	*harnessFixture
	rooms         *room.Store
	sessions      *ChatStreamSessions
	chat          *chatSession
	rootSessionID string
	rootAgentID   string
}

func newBrandSubagentsFixture(t *testing.T, rootAgentID string) *brandSubagentsFixture {
	t.Helper()
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	for _, brand := range []string{"claude", "codex"} {
		if err := f.deps.Engine.Accounts.Add(accounts.Account{ID: brand + "-brand-test", Brand: brand, Command: brand, Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	sessions, chat := newBrandRootChat(t, f, rootAgentID)
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	rooms := &RoomsDeps{Store: store, Dispatcher: NewRoomDispatcher(f.events, f.deps.Engine.Accounts), Agents: f.deps.Engine.Agents}
	f.deps.Router = testRouter(t, &fakeExecutor{})
	f.handler = NewHandler(f.deps.Router, testVaultStore(t), "", testMemDeps(t),
		f.deps.Engine.Agents, rooms, testSkillsDeps(t), f.deps.Engine.Accounts, testAccountAuthDeps(t), f.deps, WithChatStreamSessions(sessions))
	return &brandSubagentsFixture{harnessFixture: f, rooms: store, sessions: sessions, chat: chat, rootSessionID: chat.ID, rootAgentID: rootAgentID}
}

func newBrandRootChat(t *testing.T, f *harnessFixture, rootAgentID string) (*ChatStreamSessions, *chatSession) {
	t.Helper()
	sessions, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	request := chatStreamRequest{Brand: "claude", SessionID: "brand-root-heartbeat"}
	if rootAgentID == "amadeus" {
		request.AgentID = rootAgentID
		if err := f.deps.Engine.Agents.Add(agents.Agent{ID: rootAgentID, Name: "Amadeus", Brand: "claude"}); err != nil {
			t.Fatal(err)
		}
	}
	chat, err := sessions.acquire(request, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := sessions.bind(chat, "brand-root-provider", "claude-brand-test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sessions.release(chat) })
	return sessions, chat
}

func (f *brandSubagentsFixture) invite(t *testing.T, agentID string) chatSubagentView {
	t.Helper()
	agentTable := f.deps.Engine.Agents
	if f.rootAgentID == "brand:claude" {
		agentTable = nil
	}
	tool := tools.NewInviteAgentWithBrands(f.rooms, NewRoomDispatcher(f.events, f.deps.Engine.Accounts), agentTable,
		f.deps.Engine.Accounts, f.rootAgentID, f.rootSessionID, f.workDir, room.DefaultMaxTurns, room.DefaultMaxCostUSD, nil)
	result := tool.Execute(context.Background(), mustJSON(map[string]string{"agent_id": agentID, "task": "Review the implementation"}))
	if result.IsError {
		t.Fatalf("InviteAgent: %s", result.Output)
	}
	response := requestChatSubagents(t, f.handler, "/v1/chat/subagents?session_id=brand-root-heartbeat")
	for _, participant := range response.Subagents {
		if participant.AgentID == agentID {
			return participant
		}
	}
	t.Fatalf("brand participant %q missing: %+v", agentID, response)
	return chatSubagentView{}
}

func TestChatSubagentsListsInvitedBrandsFromAgentAndRawBrandChats(t *testing.T) {
	for _, scenario := range []struct {
		root     string
		invitees []string
	}{
		{"amadeus", []string{"brand:codex", "brand:claude"}},
		{"brand:claude", []string{"brand:codex"}},
	} {
		t.Run(scenario.root, func(t *testing.T) {
			f := newBrandSubagentsFixture(t, scenario.root)
			for _, id := range scenario.invitees {
				f.invite(t, id)
			}
			paths := []string{"/v1/chat/subagents?cli_session_id=brand-root-provider", "/v1/chat/subagents?session_id=brand-root-heartbeat"}
			for _, path := range paths {
				assertBrandSubagents(t, f, path, scenario.invitees, "working")
			}
			for range scenario.invitees {
				finishBrandCommand(t, f)
			}
			for _, path := range paths {
				assertBrandSubagents(t, f, path, scenario.invitees, "done")
			}
			f.sessions.release(f.chat)
			assertBrandSubagents(t, f, paths[0], scenario.invitees, "done")
		})
	}
}

func finishBrandCommand(t *testing.T, f *brandSubagentsFixture) {
	t.Helper()
	claim, err := f.events.ClaimNext(context.Background(), "brand-test-worker", time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var body harnessStreamRequest
	if err := json.Unmarshal(claim.Item.Command.Payload, &body); err != nil {
		t.Fatal(err)
	}
	for _, typ := range []sessionlog.Type{sessionlog.TurnStarted, sessionlog.TurnCompleted} {
		if _, err := f.events.Append(context.Background(), sessionlog.Event{SessionID: body.SessionID, TurnID: body.TurnID, Type: typ, Payload: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.events.Finish(context.Background(), claim, nil); err != nil {
		t.Fatal(err)
	}
}

func assertBrandSubagents(t *testing.T, f *brandSubagentsFixture, path string, ids []string, state string) {
	t.Helper()
	response := requestChatSubagents(t, f.handler, path)
	if response.Room == nil || response.RootAgentID != f.rootAgentID || len(response.Subagents) != len(ids) {
		t.Fatalf("brand chat response = %+v", response)
	}
	rm, err := f.rooms.Get(context.Background(), response.Room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rm.Kind != room.KindSubagent {
		t.Fatalf("room kind = %s", rm.Kind)
	}
	byID := make(map[string]chatSubagentView)
	for _, participant := range response.Subagents {
		if participant.SessionID == f.rootSessionID || participant.AgentID == f.rootAgentID {
			t.Fatal("root returned as a subagent")
		}
		byID[participant.AgentID] = participant
	}
	for _, id := range ids {
		participant, found := byID[id]
		if !found || participant.State != state || participant.SessionID != room.SessionIDFor(rm.ID, id) {
			t.Fatalf("%s participant = %+v, want %s", id, participant, state)
		}
	}
}

func TestBrandSubagentDetailsReplaySteerAndInterrupt(t *testing.T) {
	for _, brand := range []string{"codex", "claude"} {
		t.Run(brand, func(t *testing.T) {
			f := newBrandSubagentsFixture(t, "amadeus")
			participant := f.invite(t, "brand:"+brand)
			active := startBrandDetailTurn(t, f, participant)
			assertBrandDetailReplay(t, f, participant.SessionID)
			assertBrandDetailSteer(t, f, participant, active.TurnID)
			assertBrandDetailInterrupt(t, f, participant.SessionID, active.TurnID)
		})
	}
}

func startBrandDetailTurn(t *testing.T, f *brandSubagentsFixture, participant chatSubagentView) harnessStreamRequest {
	t.Helper()
	claim, err := f.events.ClaimNext(context.Background(), "brand-detail-worker", time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var active harnessStreamRequest
	if err := json.Unmarshal(claim.Item.Command.Payload, &active); err != nil {
		t.Fatal(err)
	}
	for _, event := range []sessionlog.Event{
		{Type: sessionlog.TurnStarted, Payload: json.RawMessage(`{}`)},
		{Type: sessionlog.ToolCalled, ItemID: "brand-tool", Payload: json.RawMessage(`{"tool":"bash","call_id":"brand-call","input":{"command":"go test ./..."}}`)},
		{Type: sessionlog.ToolCompleted, ItemID: "brand-tool", Payload: json.RawMessage(`{"call_id":"brand-call","output":"ok"}`)},
	} {
		event.SessionID, event.TurnID = participant.SessionID, active.TurnID
		if _, err := f.events.Append(context.Background(), event); err != nil {
			t.Fatal(err)
		}
	}
	return active
}

func assertBrandDetailReplay(t *testing.T, f *brandSubagentsFixture, sessionID string) {
	t.Helper()
	replay := f.do(t, http.MethodGet, "/v1/harness/events?session_id="+url.QueryEscape(sessionID), "")
	if replay.Code != http.StatusOK {
		t.Fatalf("replay status=%d: %s", replay.Code, replay.Body.String())
	}
	var response struct {
		Events []sessionlog.Event `json:"events"`
	}
	if err := json.Unmarshal(replay.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Events) != 3 {
		t.Fatalf("replayed events=%+v", response.Events)
	}
	for _, event := range response.Events {
		if event.SessionID != sessionID {
			t.Fatalf("wrong session event: %+v", event)
		}
	}
}

func assertBrandDetailSteer(t *testing.T, f *brandSubagentsFixture, participant chatSubagentView, turnID string) {
	t.Helper()
	body := mustJSON(map[string]string{"session_id": participant.SessionID, "agent_id": participant.AgentID, "prompt": "Run focused tests", "workdir": f.workDir, "command_id": "brand-detail-steer", "turn_id": "brand-detail-next"})
	steered := f.do(t, http.MethodPost, "/v1/harness/turns/"+turnID+"/steer", string(body))
	if steered.Code != http.StatusAccepted {
		t.Fatalf("steer status=%d: %s", steered.Code, steered.Body.String())
	}
	queue, err := f.events.QueuedTurnCommands(context.Background(), participant.SessionID)
	if err != nil || len(queue) != 1 {
		t.Fatalf("steer queue=%+v, err=%v", queue, err)
	}
}

func assertBrandDetailInterrupt(t *testing.T, f *brandSubagentsFixture, sessionID, turnID string) {
	t.Helper()
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.deps.registerTurn(turnID, cancel)
	defer f.deps.unregisterTurn(turnID)
	interrupted := f.do(t, http.MethodPost, "/v1/harness/turns/"+turnID+"/interrupt?cancel_queued=1", "")
	if interrupted.Code != http.StatusAccepted {
		t.Fatalf("interrupt status=%d: %s", interrupted.Code, interrupted.Body.String())
	}
	select {
	case <-runCtx.Done():
	default:
		t.Fatal("brand turn context was not cancelled")
	}
	if !f.deps.takeInterrupted(turnID) {
		t.Fatal("brand turn was not marked interrupted")
	}
	queue, err := f.events.QueuedTurnCommands(context.Background(), sessionID)
	if err != nil || len(queue) != 0 {
		t.Fatalf("queue after stop=%+v, err=%v", queue, err)
	}
}
