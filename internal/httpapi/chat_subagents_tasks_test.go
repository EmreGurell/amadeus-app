package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/conversation"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
)

// H6.2d: GET /v1/chat/subagents carries the chat's board as `tasks`, only with
// -shared-tasks and a board that is not empty.

type subagentTasksFixture struct {
	handler http.Handler
	rooms   *room.Store
	deps    *HarnessDeps
	chat    string
}

func newSubagentTasksFixture(t *testing.T, shared bool) *subagentTasksFixture {
	t.Helper()
	sessions, err := NewChatStreamSessions(t.TempDir())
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
	// Still running: session_id finds a chat only while a turn of it is active.
	t.Cleanup(func() { sessions.release(chat) })
	events, err := sessionlog.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { events.Close() })
	roomStore, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { roomStore.Close() })
	conversations, err := conversation.NewStore(filepath.Join(t.TempDir(), "conversations"))
	if err != nil {
		t.Fatal(err)
	}
	harness := &HarnessDeps{Engine: &engine.Deps{Room: roomStore}, Broker: approval.NewBroker(), Conversations: conversations, Events: events}
	if shared {
		harness.EnableSharedTasks()
	}
	rooms := &RoomsDeps{Store: roomStore, Dispatcher: NewRoomDispatcher(events)}
	handler := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil,
		rooms, testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), harness, WithChatStreamSessions(sessions))
	return &subagentTasksFixture{handler: handler, rooms: roomStore, deps: harness, chat: chat.ID}
}

func (f *subagentTasksFixture) addTasks(t *testing.T, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		if _, err := f.rooms.CreateTask(context.Background(), room.NewTask{BoardID: f.chat, Subject: fmt.Sprintf("görev %d", i)}); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *subagentTasksFixture) get(t *testing.T, path string) (string, map[string]json.RawMessage) {
	t.Helper()
	w := doRequest(t, f.handler, http.MethodGet, path, "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", path, w.Code, w.Body.String())
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &root); err != nil {
		t.Fatal(err)
	}
	return w.Body.String(), root
}

func (f *subagentTasksFixture) update(t *testing.T, u room.TaskUpdate) {
	t.Helper()
	u.BoardID = f.chat
	if _, err := f.rooms.UpdateTask(context.Background(), u); err != nil {
		t.Fatal(err)
	}
}

func TestChatSubagentsTasksFieldWithAndWithoutARoom(t *testing.T) {
	f := newSubagentTasksFixture(t, true)
	cli := "/v1/chat/subagents?cli_session_id=provider-session"
	hb := "/v1/chat/subagents?session_id=heartbeat-cli"

	// An empty board: the field is absent, not null or [].
	for _, path := range []string{cli, hb} {
		if _, root := f.get(t, path); root["tasks"] != nil {
			t.Fatalf("empty board has tasks: %s", root["tasks"])
		}
	}
	f.addTasks(t, 3)
	f.update(t, room.TaskUpdate{ID: 3, AddBlockedBy: []int64{2}})
	f.update(t, room.TaskUpdate{ID: 1, Status: strp(room.TaskDeleted)})
	f.update(t, room.TaskUpdate{ID: 2, Status: strp(room.TaskInProgress), Owner: strp("coder"), ActiveForm: strp("Görev 2 yapılıyor")})
	want := `[{"id":"2","subject":"görev 2","status":"in_progress","activeForm":"Görev 2 yapılıyor","owner":"coder","blockedBy":[]},` +
		`{"id":"3","subject":"görev 3","status":"pending","blockedBy":["2"]}]`

	// No sub-agent room yet: room null, the board is there.
	for _, path := range []string{cli, hb} {
		_, root := f.get(t, path)
		if string(root["room"]) != "null" || string(root["tasks"]) != want {
			t.Fatalf("%s: room=%s tasks=%s", path, root["room"], root["tasks"])
		}
	}
	// With a room too.
	if _, err := f.rooms.CreateRoomFrom(context.Background(), room.OriginChat, "rm-t", "hera", f.chat, t.TempDir(), 0, 0); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{cli, hb} {
		_, root := f.get(t, path)
		if string(root["room"]) == "null" || string(root["tasks"]) != want {
			t.Fatalf("%s: room=%s tasks=%s", path, root["room"], root["tasks"])
		}
	}
	// Every task deleted: absent again.
	f.update(t, room.TaskUpdate{ID: 2, Status: strp(room.TaskDeleted)})
	f.update(t, room.TaskUpdate{ID: 3, Status: strp(room.TaskDeleted)})
	if _, root := f.get(t, cli); root["tasks"] != nil {
		t.Fatalf("all deleted, still: %s", root["tasks"])
	}
}

func TestChatSubagentsWithoutTheSwitchIsWhatItWas(t *testing.T) {
	f := newSubagentTasksFixture(t, false)
	f.addTasks(t, 2)
	path := "/v1/chat/subagents?cli_session_id=provider-session"
	raw, root := f.get(t, path)
	if root["tasks"] != nil || strings.Contains(raw, `"tasks"`) {
		t.Fatalf("switch off, tasks in the response: %s", raw)
	}
	// Same keys as the switch on with an empty board.
	_, onRoot := newSubagentTasksFixture(t, true).get(t, path)
	var a, b []string
	for k := range root {
		a = append(a, k)
	}
	for k := range onRoot {
		b = append(b, k)
	}
	slices.Sort(a)
	slices.Sort(b)
	if !slices.Equal(a, b) {
		t.Fatalf("keys differ: %v vs %v", a, b)
	}
}

func TestChatSubagentsUnreadableBoardLeavesTheFieldOut(t *testing.T) {
	f := newSubagentTasksFixture(t, true)
	f.addTasks(t, 1)
	if got := sharedBoardSummaries(context.Background(), f.deps, f.chat); len(got) != 1 {
		t.Fatalf("board = %+v", got)
	}
	if err := f.rooms.Close(); err != nil {
		t.Fatal(err)
	}
	if got := sharedBoardSummaries(context.Background(), f.deps, f.chat); got != nil {
		t.Fatalf("unreadable board gave %+v", got)
	}
}

// Timing, for the report only: the route with a 200-task board against none.
func TestChatSubagentsTasksTiming(t *testing.T) {
	f := newSubagentTasksFixture(t, true)
	path := "/v1/chat/subagents?cli_session_id=provider-session"
	run := func() time.Duration {
		const n = 200
		start := time.Now()
		for i := 0; i < n; i++ {
			doRequest(t, f.handler, http.MethodGet, path, "", nil)
		}
		return time.Since(start) / n
	}
	empty := run()
	f.addTasks(t, 200)
	full := run()
	t.Logf("TIMING empty=%v board200=%v added=%v", empty, full, full-empty)
}

func strp(s string) *string { return &s }
