package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/filechange"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/router"
)

type recordedRoomDispatch struct {
	agentID, sessionID, workDir, prompt string
	preApproved                         []string
}

type recordingRoomDispatcher struct {
	calls      []recordedRoomDispatch
	err        error
	onDispatch func() error
}

func (d *recordingRoomDispatcher) Dispatch(_ context.Context, agentID, sessionID, workDir, prompt string, preApproved []string) error {
	d.calls = append(d.calls, recordedRoomDispatch{agentID: agentID, sessionID: sessionID, workDir: workDir, prompt: prompt, preApproved: append([]string(nil), preApproved...)})
	if d.onDispatch != nil {
		return d.onDispatch()
	}
	return d.err
}

type roomGroupAPIFixture struct {
	handler    http.Handler
	store      *room.Store
	events     *sessionlog.Store
	dispatcher *recordingRoomDispatcher
	rooms      *RoomsDeps
}

func newRoomGroupAPIFixture(t *testing.T, dispatcher *recordingRoomDispatcher, workDir string) roomGroupAPIFixture {
	t.Helper()
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	events, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = events.Close() })
	if dispatcher == nil {
		dispatcher = &recordingRoomDispatcher{}
	}
	roster := agents.New()
	for _, agent := range []agents.Agent{
		{ID: "amadeus", Name: "Amadeus", Brand: "ollama"},
		{ID: "coder", Name: "Coder", Brand: "ollama"},
		{ID: "reviewer", Name: "Reviewer", Brand: "ollama"},
		{ID: "disabled", Name: "Disabled", Brand: "ollama", Disabled: true},
	} {
		if err := roster.Add(agent); err != nil {
			t.Fatal(err)
		}
	}
	rooms := &RoomsDeps{Store: store, Events: events, Dispatcher: dispatcher, Agents: roster,
		MaxTurns: room.DefaultMaxTurns, MaxCostUSD: room.DefaultMaxCostUSD}
	handler := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), roster, rooms,
		testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil,
		WithAllowedWorkdirRoots([]string{workDir}))
	return roomGroupAPIFixture{handler: handler, store: store, events: events, dispatcher: dispatcher, rooms: rooms}
}

func (f roomGroupAPIFixture) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, req)
	return response
}

func enqueueRunningRoomCommand(t *testing.T, events *sessionlog.Store, sessionID string) {
	t.Helper()
	ctx := context.Background()
	commandID := "running-" + sessionID
	if _, err := events.Enqueue(ctx, sessionlog.Command{
		ID: commandID, SessionID: sessionID, Type: "turn.start",
		Payload: []byte(`{"turn_id":"turn-delete-test"}`),
	}, time.Now()); err != nil {
		t.Fatalf("enqueue active room command: %v", err)
	}
	if _, err := events.ClaimNext(ctx, "delete-test-worker", time.Now(), time.Minute); err != nil {
		t.Fatalf("claim active room command: %v", err)
	}
}

func TestRoomParticipantInviteRequiresAnActiveCLIAccount(t *testing.T) {
	workDir := t.TempDir()
	f := newRoomGroupAPIFixture(t, nil, workDir)
	group, err := f.store.CreateRoomWithKind(context.Background(), "rm-brand-invite", "amadeus", "brand-manager", workDir,
		room.DefaultMaxTurns, room.DefaultMaxCostUSD, room.KindGroup)
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/rooms/" + group.ID + "/participants"
	body := `{"agent_id":"brand:codex"}`
	withoutAccount := f.do(t, http.MethodPost, path, body)
	if withoutAccount.Code != http.StatusBadRequest || !strings.Contains(withoutAccount.Body.String(), "CLI hesabı yok") {
		t.Fatalf("brand invite without account = %d %s", withoutAccount.Code, withoutAccount.Body.String())
	}
	if err := f.rooms.Accounts.Add(accounts.Account{ID: "codex-api", Brand: "codex", Auth: accounts.AuthAPIKey, SecretRef: "codex-key", Command: "codex", Active: true}); err != nil {
		t.Fatal(err)
	}
	apiOnly := f.do(t, http.MethodPost, path, body)
	if apiOnly.Code != http.StatusBadRequest || !strings.Contains(apiOnly.Body.String(), "CLI hesabı yok") {
		t.Fatalf("brand invite with active API-only account = %d %s", apiOnly.Code, apiOnly.Body.String())
	}
	if err := f.rooms.Accounts.Add(accounts.Account{ID: "codex-inactive", Brand: "codex", Command: "codex", Active: false}); err != nil {
		t.Fatal(err)
	}
	inactive := f.do(t, http.MethodPost, path, body)
	if inactive.Code != http.StatusBadRequest || !strings.Contains(inactive.Body.String(), "CLI hesabı yok") {
		t.Fatalf("brand invite with inactive account = %d %s", inactive.Code, inactive.Body.String())
	}
	if err := f.rooms.Accounts.Add(accounts.Account{ID: "codex-active", Brand: "codex", Command: "codex", Active: true}); err != nil {
		t.Fatal(err)
	}
	accepted := f.do(t, http.MethodPost, path, body)
	if accepted.Code != http.StatusOK {
		t.Fatalf("brand invite with active account = %d %s", accepted.Code, accepted.Body.String())
	}
	participants, err := f.store.Participants(context.Background(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(participants) != 2 || participants[1].AgentID != "brand:codex" || participants[1].SessionID != room.SessionIDFor(group.ID, "brand:codex") {
		t.Fatalf("brand participant = %+v", participants)
	}
	if len(f.dispatcher.calls) != 1 || f.dispatcher.calls[0].agentID != "brand:codex" || f.dispatcher.calls[0].sessionID != room.SessionIDFor(group.ID, "brand:codex") {
		t.Fatalf("brand dispatches = %+v", f.dispatcher.calls)
	}
}

func TestRoomDeleteRejectsGroupWithRunningParticipantButKeepsSubagentBehavior(t *testing.T) {
	ctx := context.Background()
	workDir := t.TempDir()
	f := newRoomGroupAPIFixture(t, nil, workDir)
	group, err := f.store.CreateRoomWithKind(ctx, "rm-delete-running-group", "amadeus", "group-amadeus", workDir,
		room.DefaultMaxTurns, room.DefaultMaxCostUSD, room.KindGroup)
	if err != nil {
		t.Fatal(err)
	}
	participant, err := f.store.InviteUser(ctx, group.ID, "coder", room.SessionIDFor(group.ID, "coder"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.CloseRoom(ctx, group.ID, room.CallerUser, ""); err != nil {
		t.Fatal(err)
	}
	enqueueRunningRoomCommand(t, f.events, participant.SessionID)

	deleted := f.do(t, http.MethodDelete, "/v1/rooms/"+group.ID, "")
	if deleted.Code != http.StatusConflict {
		t.Fatalf("group delete status = %d, want 409: %s", deleted.Code, deleted.Body.String())
	}
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(deleted.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode group delete error: %v", err)
	}
	if !strings.Contains(body.Error, "Çalışan bot var") || !strings.Contains(body.Error, "Coder") {
		t.Fatalf("group delete error = %q, want a clear error naming the running agent", body.Error)
	}
	if _, err := f.store.Get(ctx, group.ID); err != nil {
		t.Fatalf("group after rejected delete: %v", err)
	}

	subagent, err := f.store.CreateRoom(ctx, "rm-delete-running-subagent", "amadeus", "subagent-amadeus", workDir,
		room.DefaultMaxTurns, room.DefaultMaxCostUSD)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.CloseRoom(ctx, subagent.ID, room.CallerUser, ""); err != nil {
		t.Fatal(err)
	}
	enqueueRunningRoomCommand(t, f.events, "subagent-amadeus")
	deleted = f.do(t, http.MethodDelete, "/v1/rooms/"+subagent.ID, "")
	if deleted.Code != http.StatusOK {
		t.Fatalf("subagent delete status = %d, want 200: %s", deleted.Code, deleted.Body.String())
	}
}

func TestRoomCreateGroupPersistsFirstMessageAndDoesNotCarryApprovals(t *testing.T) {
	workDir := t.TempDir()
	dispatcher := &recordingRoomDispatcher{}
	f := newRoomGroupAPIFixture(t, dispatcher, workDir)
	response := f.do(t, http.MethodPost, "/v1/rooms", `{"kind":"group","target_agent_id":"amadeus","task":"İlk görev","work_dir":"`+workDir+`","pre_approved":["Bash:*"]}`)
	if response.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", response.Code, response.Body.String())
	}
	var group roomResponse
	if err := json.Unmarshal(response.Body.Bytes(), &group); err != nil {
		t.Fatal(err)
	}
	if group.Kind != room.KindGroup || group.Title != "İlk görev" {
		t.Fatalf("group kind/title = %q/%q", group.Kind, group.Title)
	}
	if len(dispatcher.calls) != 1 || len(dispatcher.calls[0].preApproved) != 0 {
		t.Fatalf("group dispatch calls = %+v; user pre-approval must not carry", dispatcher.calls)
	}
	messages, err := f.store.Messages(context.Background(), group.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 || messages[0].Type != room.MessageTypeSystem || messages[1].AgentID != room.CallerUser || messages[1].Content != "İlk görev" {
		t.Fatalf("opening transcript = %+v", messages)
	}
}

func TestRoomCreateGroupExpandsHomeAndPersistsAbsoluteWorkDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	workDir := filepath.Join(home, "Documents", "amadeus")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	f := newRoomGroupAPIFixture(t, nil, home)
	response := f.do(t, http.MethodPost, "/v1/rooms",
		`{"kind":"group","target_agent_id":"amadeus","work_dir":"~/Documents/amadeus"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", response.Code, response.Body.String())
	}
	var created roomResponse
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := f.store.Get(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.WorkDir != want || !filepath.IsAbs(stored.WorkDir) {
		t.Fatalf("stored work_dir = %q, want absolute %q", stored.WorkDir, want)
	}
}

func TestRoomCreateGroupRejectsWorkDirOutsideAllowedRoots(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	f := newRoomGroupAPIFixture(t, nil, root)
	response := f.do(t, http.MethodPost, "/v1/rooms",
		`{"kind":"group","target_agent_id":"amadeus","work_dir":"`+outside+`"}`)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("create status = %d, want 400: %s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "outside allowed roots") {
		t.Fatalf("error = %q, want allowed-root rejection", response.Body.String())
	}
}

func TestRoomCreateGroupKeepsTranscriptWhenManagerDispatchFails(t *testing.T) {
	workDir := t.TempDir()
	dispatcher := &recordingRoomDispatcher{err: errors.New("worker unavailable")}
	f := newRoomGroupAPIFixture(t, dispatcher, workDir)
	response := f.do(t, http.MethodPost, "/v1/rooms", `{"kind":"group","target_agent_id":"amadeus","task":"İlk görev","work_dir":"`+workDir+`"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", response.Code, response.Body.String())
	}
	var group roomResponse
	if err := json.Unmarshal(response.Body.Bytes(), &group); err != nil {
		t.Fatal(err)
	}
	if group.StartError != "worker unavailable" {
		t.Fatalf("start error = %q", group.StartError)
	}
	messages, err := f.store.Messages(context.Background(), group.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if last := messages[len(messages)-1]; last.Type != room.MessageTypeSystem || last.Content != "group_start_failed:amadeus" {
		t.Fatalf("start failure system event = %+v", last)
	}
}

func TestRoomCreateGroupPostsFirstMessageAfterSelectedAgentsJoin(t *testing.T) {
	workDir := t.TempDir()
	dispatcher := &recordingRoomDispatcher{}
	f := newRoomGroupAPIFixture(t, dispatcher, workDir)
	created := f.do(t, http.MethodPost, "/v1/rooms", `{"kind":"group","target_agent_id":"amadeus","work_dir":"`+workDir+`","room_id":"rm-first-mention"}`)
	if created.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", created.Code, created.Body.String())
	}
	var group roomResponse
	if err := json.Unmarshal(created.Body.Bytes(), &group); err != nil {
		t.Fatal(err)
	}
	if len(dispatcher.calls) != 0 {
		t.Fatalf("taskless group creation dispatched before invites: %+v", dispatcher.calls)
	}

	invited := f.do(t, http.MethodPost, "/v1/rooms/"+group.ID+"/participants", `{"agent_id":"coder","defer_dispatch":true}`)
	if invited.Code != http.StatusOK {
		t.Fatalf("invite status = %d: %s", invited.Code, invited.Body.String())
	}
	secondInvite := f.do(t, http.MethodPost, "/v1/rooms/"+group.ID+"/participants", `{"agent_id":"reviewer","defer_dispatch":true}`)
	if secondInvite.Code != http.StatusOK {
		t.Fatalf("second invite status = %d: %s", secondInvite.Code, secondInvite.Body.String())
	}
	if len(dispatcher.calls) != 0 {
		t.Fatalf("deferred invite dispatched before the opening message: %+v", dispatcher.calls)
	}
	posted := f.do(t, http.MethodPost, "/v1/rooms/"+group.ID+"/messages", `{"message":"@coder @missing ilk mesajı incele","dispatch_to":["amadeus","coder","reviewer"]}`)
	if posted.Code != http.StatusOK {
		t.Fatalf("first message status = %d: %s", posted.Code, posted.Body.String())
	}
	var result roomPostMessageResponse
	if err := json.Unmarshal(posted.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Seq == 0 || len(result.UnknownMentions) != 1 || result.UnknownMentions[0] != "missing" || len(result.DispatchFailed) != 0 {
		t.Fatalf("first message result = %+v", result)
	}
	if len(dispatcher.calls) != 3 || dispatcher.calls[0].agentID != "coder" || dispatcher.calls[1].agentID != "amadeus" || dispatcher.calls[2].agentID != "reviewer" {
		t.Fatalf("dispatch order = %+v; opening message should queue mentions, manager, and selected participants once", dispatcher.calls)
	}
	messages, err := f.store.Messages(context.Background(), group.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if last := messages[len(messages)-1]; last.AgentID != room.CallerUser || last.Content != "@coder @missing ilk mesajı incele" || len(last.Mentions) != 4 {
		t.Fatalf("first user message = %+v", last)
	}
}

func TestRoomParticipantUserInviteValidatesAndDispatchesWithoutPreApproval(t *testing.T) {
	workDir := t.TempDir()
	dispatcher := &recordingRoomDispatcher{}
	f := newRoomGroupAPIFixture(t, dispatcher, workDir)
	created := f.do(t, http.MethodPost, "/v1/rooms", `{"kind":"group","target_agent_id":"amadeus","task":"Birlikte çalışalım","work_dir":"`+workDir+`"}`)
	if created.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", created.Code, created.Body.String())
	}
	var group roomResponse
	if err := json.Unmarshal(created.Body.Bytes(), &group); err != nil {
		t.Fatal(err)
	}

	path := "/v1/rooms/" + group.ID + "/participants"
	invited := f.do(t, http.MethodPost, path, `{"agent_id":"coder"}`)
	if invited.Code != http.StatusOK {
		t.Fatalf("invite status = %d: %s", invited.Code, invited.Body.String())
	}
	if len(dispatcher.calls) != 2 || dispatcher.calls[1].agentID != "coder" || len(dispatcher.calls[1].preApproved) != 0 {
		t.Fatalf("dispatch calls = %+v", dispatcher.calls)
	}
	if !strings.Contains(dispatcher.calls[1].prompt, "Birlikte çalışalım") {
		t.Fatalf("invite prompt omitted the room's earlier message: %q", dispatcher.calls[1].prompt)
	}
	messages, err := f.store.Messages(context.Background(), group.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	invite := messages[len(messages)-1]
	if invite.Type != room.MessageTypeInvite || invite.AgentID != room.CallerUser || len(invite.Mentions) != 1 || invite.Mentions[0] != "coder" {
		t.Fatalf("user invite message = %+v", invite)
	}
	if duplicate := f.do(t, http.MethodPost, path, `{"agent_id":"coder"}`); duplicate.Code != http.StatusConflict {
		t.Fatalf("duplicate invite status = %d: %s", duplicate.Code, duplicate.Body.String())
	}
	if disabled := f.do(t, http.MethodPost, path, `{"agent_id":"disabled"}`); disabled.Code != http.StatusBadRequest {
		t.Fatalf("disabled invite status = %d: %s", disabled.Code, disabled.Body.String())
	}
	if unknown := f.do(t, http.MethodPost, path, `{"agent_id":"missing"}`); unknown.Code != http.StatusBadRequest {
		t.Fatalf("unknown invite status = %d: %s", unknown.Code, unknown.Body.String())
	}
	dispatcher.err = errors.New("worker unavailable")
	if failed := f.do(t, http.MethodPost, path, `{"agent_id":"reviewer"}`); failed.Code != http.StatusInternalServerError {
		t.Fatalf("dispatch failure status = %d: %s", failed.Code, failed.Body.String())
	}
	messages, err = f.store.Messages(context.Background(), group.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if last := messages[len(messages)-1]; last.Type != room.MessageTypeSystem || last.Content != "invite_dispatch_failed:reviewer" {
		t.Fatalf("dispatch failure system event = %+v", last)
	}
	if err := f.store.CloseRoom(context.Background(), group.ID, room.CallerUser, ""); err != nil {
		t.Fatal(err)
	}
	if closed := f.do(t, http.MethodPost, path, `{"agent_id":"reviewer"}`); closed.Code != http.StatusConflict {
		t.Fatalf("closed invite status = %d: %s", closed.Code, closed.Body.String())
	}
}

func TestRoomParticipantInviteDoesNotWriteFailureToDeletedRoom(t *testing.T) {
	workDir := t.TempDir()
	dispatcher := &recordingRoomDispatcher{}
	f := newRoomGroupAPIFixture(t, dispatcher, workDir)
	created := f.do(t, http.MethodPost, "/v1/rooms", `{"kind":"group","target_agent_id":"amadeus","work_dir":"`+workDir+`","room_id":"rm-invite-deleted"}`)
	if created.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", created.Code, created.Body.String())
	}
	dispatcher.onDispatch = func() error {
		if err := f.store.CloseRoom(context.Background(), "rm-invite-deleted", room.CallerUser, "finished"); err != nil {
			return err
		}
		if err := f.store.DeleteRoom(context.Background(), "rm-invite-deleted"); err != nil {
			return err
		}
		return errors.New("worker unavailable")
	}

	response := f.do(t, http.MethodPost, "/v1/rooms/rm-invite-deleted/participants", `{"agent_id":"coder"}`)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("invite status = %d, want 500: %s", response.Code, response.Body.String())
	}
	messages, err := f.store.Messages(context.Background(), "rm-invite-deleted", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 0 {
		t.Fatalf("deleted room messages = %+v, want no tombstone message", messages)
	}
}

func TestRoomParticipantInviteHistoryIncludesTaskBearingInvites(t *testing.T) {
	workDir := t.TempDir()
	dispatcher := &recordingRoomDispatcher{}
	f := newRoomGroupAPIFixture(t, dispatcher, workDir)
	if _, err := f.store.CreateRoomWithKind(context.Background(), "history-invite", "amadeus", "history-invite.amadeus", workDir, 40, 3, room.KindGroup); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.InviteWithActor(context.Background(), "history-invite", "amadeus", "coder", "history-invite.coder", "İnceleme görevini tamamla"); err != nil {
		t.Fatal(err)
	}

	response := f.do(t, http.MethodPost, "/v1/rooms/history-invite/participants", `{"agent_id":"reviewer"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("invite status = %d: %s", response.Code, response.Body.String())
	}
	if len(dispatcher.calls) != 1 || !strings.Contains(dispatcher.calls[0].prompt, "amadeus, coder'yi davet etti: İnceleme görevini tamamla") {
		t.Fatalf("invite prompt omitted the earlier invite task: %+v", dispatcher.calls)
	}
}

func TestGroupInviteHistoryKeepsNewestContentWithinBudget(t *testing.T) {
	ctx := context.Background()
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.CreateRoomWithKind(ctx, "history-room", "amadeus", "history-room.amadeus", t.TempDir(), 40, 3, room.KindGroup); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Post(ctx, "history-room", "amadeus", "older context", nil); err != nil {
		t.Fatal(err)
	}
	newest := strings.Repeat("x", groupInviteHistoryRunes) + " newest"
	if _, err := store.Post(ctx, "history-room", "amadeus", newest, nil); err != nil {
		t.Fatal(err)
	}
	history, err := groupInviteHistory(ctx, store, "history-room")
	if err != nil {
		t.Fatal(err)
	}
	if got := utf8.RuneCountInString(history); got > groupInviteHistoryRunes {
		t.Fatalf("history length = %d runes, want <= %d", got, groupInviteHistoryRunes)
	}
	if !strings.Contains(history, "başlangıç kırpıldı") || !strings.HasSuffix(history, "newest") || strings.Contains(history, "older context") {
		t.Fatalf("bounded history did not preserve newest content and mark truncation: %q", history)
	}
}

func TestRoomMessagesExposeOnlyExactTurnFileChanges(t *testing.T) {
	ctx := context.Background()
	workDir := t.TempDir()
	f := newRoomGroupAPIFixture(t, nil, workDir)
	const roomID = "group-files"
	const sessionID = "group-files.coder"
	if _, err := f.store.CreateRoomWithKind(ctx, roomID, "coder", sessionID, workDir, 40, 3, room.KindGroup); err != nil {
		t.Fatal(err)
	}
	message, err := f.store.PostTurn(ctx, roomID, "coder", "Dosyayı güncelledim", nil, "turn-message")
	if err != nil {
		t.Fatal(err)
	}
	lastMessage, err := f.store.PostTurn(ctx, roomID, "coder", "Tamamlandı", nil, message.TurnID)
	if err != nil {
		t.Fatal(err)
	}
	appendFileChange := func(turnID string) {
		t.Helper()
		payload, err := json.Marshal(router.StreamEvent{Type: "tool_result", Tool: "Write", FileChanges: []filechange.Change{{Path: "notes.md", Insertions: 3, Deletions: 1}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: sessionID, TurnID: turnID, ItemID: "file-call", Type: sessionlog.ToolCompleted, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		terminalPayload, _ := json.Marshal(map[string]any{"turn_id": turnID})
		if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: sessionID, TurnID: turnID, Type: sessionlog.TurnCompleted, Payload: terminalPayload}); err != nil {
			t.Fatal(err)
		}
	}
	appendFileChange("different-turn")
	readMessages := func(query string) roomMessagesResponse {
		t.Helper()
		response := f.do(t, http.MethodGet, "/v1/rooms/"+roomID+"/messages"+query, "")
		if response.Code != http.StatusOK {
			t.Fatalf("messages status = %d: %s", response.Code, response.Body.String())
		}
		var result roomMessagesResponse
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	if got := readMessages("").Messages[0]; len(got.Files) != 0 || !got.FilesReady {
		t.Fatalf("message without a matching turn should be ready = %+v", got)
	}
	toolCallPayload, err := json.Marshal(router.StreamEvent{Type: "tool_call", Tool: "SendMessage"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.events.Append(ctx, sessionlog.Event{SessionID: sessionID, TurnID: message.TurnID, Type: sessionlog.ToolCalled, Payload: toolCallPayload}); err != nil {
		t.Fatal(err)
	}
	if got := readMessages("").Messages[0]; got.FilesReady {
		t.Fatalf("message from an active matching turn should not be ready = %+v", got)
	}
	appendFileChange(message.TurnID)
	allMessages := readMessages("").Messages
	if got := allMessages[0]; len(got.Files) != 0 || !got.FilesReady {
		t.Fatalf("non-final message should be ready without turn file card = %+v", got)
	}
	got := allMessages[1]
	if !got.FilesReady || len(got.Files) != 1 || got.Files[0] != (filechange.Change{Path: "notes.md", Insertions: 3, Deletions: 1}) {
		t.Fatalf("exact-turn file card = %+v", got)
	}
	firstPage := readMessages("?limit=1").Messages
	if len(firstPage) != 1 || firstPage[0].Seq != message.Seq || len(firstPage[0].Files) != 0 || !firstPage[0].FilesReady {
		t.Fatalf("first page split turn card = %+v", firstPage)
	}
	secondPage := readMessages("?after_seq=" + strconv.Itoa(message.Seq) + "&limit=1").Messages
	if len(secondPage) != 1 || secondPage[0].Seq != lastMessage.Seq || !secondPage[0].FilesReady || len(secondPage[0].Files) != 1 {
		t.Fatalf("second page should contain the only turn file card = %+v", secondPage)
	}
}
