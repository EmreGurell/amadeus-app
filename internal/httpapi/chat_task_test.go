package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"amadeus/internal/chatjournal"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

// H2.9f: the Task tools in the native main chat behind -task-tools
// (HarnessDeps.TaskTools) - the tool list, a turn end to end, plan mode, the
// tasks event and journal notice, the compaction block and GET /v1/chat/tasks.

var taskToolNames = []string{"TaskCreate", "TaskGet", "TaskList", "TaskUpdate"}

type tasksBody struct {
	SessionID string              `json:"session_id"`
	Tasks     []tools.TaskSummary `json:"tasks"`
}

func getTasks(t *testing.T, f *nativeChatFixture, query string) tasksBody {
	t.Helper()
	rec := f.do(t, http.MethodGet, "/v1/chat/tasks?"+query, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET tasks: %d %s", rec.Code, rec.Body.String())
	}
	var out tasksBody
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func boardLine(list []tools.TaskSummary) string {
	parts := make([]string, len(list))
	for i, s := range list {
		parts[i] = s.ID + ":" + s.Status + ":" + strings.Join(s.BlockedBy, ",")
	}
	return strings.Join(parts, " ")
}

// Acceptance 1: with the flag off the list has TodoWrite and no Task tool, and
// it is the flag-on list with TodoWrite where the four are - nothing else
// moves.
func TestNativeChatTaskToolsFlagOff(t *testing.T) {
	off := newNativeChatFixture(t)
	withPlanStore(t, off)
	off.llm.queue(sseText("bir"))
	off.runTurn(t, map[string]any{"prompt": "merhaba"})
	on := newNativeChatFixture(t)
	withPlanStore(t, on)
	on.deps.TaskTools = true
	on.llm.queue(sseText("bir"))
	on.runTurn(t, map[string]any{"prompt": "merhaba"})

	offTools, onTools := off.llm.rawTools(t, 0), on.llm.rawTools(t, 0)
	offNames, onNames := toolNamesOf(t, offTools), toolNamesOf(t, onTools)
	if !slices.Contains(offNames, "TodoWrite") {
		t.Fatalf("flag off lost TodoWrite: %v", offNames)
	}
	for _, n := range taskToolNames {
		if slices.Contains(offNames, n) {
			t.Fatalf("flag off offers %s", n)
		}
		if !slices.Contains(onNames, n) {
			t.Fatalf("flag on lacks %s: %v", n, onNames)
		}
	}
	if slices.Contains(onNames, "TodoWrite") {
		t.Fatalf("flag on still offers TodoWrite: %v", onNames)
	}
	at := slices.Index(onNames, "TaskCreate")
	rebuilt := slices.Concat(onTools[:at], offTools[at:at+1], onTools[at+4:])
	if len(rebuilt) != len(offTools) {
		t.Fatalf("%d tools, want %d", len(rebuilt), len(offTools))
	}
	for i := range rebuilt {
		if string(rebuilt[i]) != string(offTools[i]) {
			t.Fatalf("tool %d differs beyond the swap:\n%s\n%s", i, rebuilt[i], offTools[i])
		}
	}
}

// Acceptance 2, 3 and 9: Create -> List -> Update(in_progress) ->
// Update(completed) -> Get over two turns; the same list on both; ids grow;
// deleted leaves the list; a tasks event per change with the board, the
// journal's notices, and GET /v1/chat/tasks.
func TestNativeChatTaskToolsEndToEnd(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	f := newNativeChatFixture(t, WithChatJournal(cj))
	withPlanStore(t, f)
	f.deps.TaskTools = true
	f.llm.queue(sseTools(
		llmCall{"c1", "TaskCreate", `{"subject":"Şemayı yaz","description":"tablo","activeForm":"Şema yazılıyor"}`},
		llmCall{"c2", "TaskCreate", `{"subject":"Testleri yaz","description":""}`},
		llmCall{"c3", "TaskList", `{}`},
		llmCall{"c4", "TaskUpdate", `{"taskId":"2","addBlockedBy":["1"]}`},
		llmCall{"c5", "TaskUpdate", `{"taskId":"1","status":"in_progress"}`},
	), sseText("başladım"))
	session, _, events := f.runTurn(t, map[string]any{"prompt": "iki adımlı iş", "approval_mode": "ask", "conversation_id": "c1"})
	if asks := eventsOfTypeTurn(events, "approval_request"); len(asks) != 0 {
		t.Fatalf("a card for a task tool: %+v", asks[0].StreamEvent)
	}
	results := resultsByCall(events)
	for _, id := range []string{"c1", "c2", "c3", "c4", "c5"} {
		if r := results[id]; r.IsError {
			t.Fatalf("%s: %s", id, r.Output)
		}
	}
	var list struct {
		Tasks []tools.TaskSummary `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(results["c3"].Output), &list); err != nil || boardLine(list.Tasks) != "1:pending: 2:pending:" {
		t.Fatalf("TaskList %s (%v)", results["c3"].Output, err)
	}

	f.llm.queue(sseTools(
		llmCall{"d1", "TaskUpdate", `{"taskId":"1","status":"completed"}`},
		llmCall{"d2", "TaskGet", `{"taskId":"2"}`},
		llmCall{"d3", "TaskCreate", `{"subject":"Silinecek","description":""}`},
		llmCall{"d4", "TaskUpdate", `{"taskId":"3","status":"deleted"}`},
	), sseText("bitti"))
	_, _, more := f.runTurn(t, map[string]any{"cli_session_id": session.CLISessionID, "approval_mode": "ask", "conversation_id": "c1"})
	results = resultsByCall(more)
	var got struct {
		Task  tools.TaskView      `json:"task"`
		Tasks []tools.TaskSummary `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(results["d2"].Output), &got); err != nil || got.Task.ID != "2" || len(got.Task.BlockedBy) != 0 {
		t.Fatalf("TaskGet after the blocker completed: %s", results["d2"].Output)
	}
	if !strings.Contains(results["d3"].Output, `"id":"3"`) {
		t.Fatalf("third id: %s", results["d3"].Output)
	}

	// The same tool list on every request of both turns.
	first := f.llm.rawTools(t, 0)
	for i := 1; i < f.llm.count(); i++ {
		other := f.llm.rawTools(t, i)
		if len(other) != len(first) {
			t.Fatalf("request %d: %d tools, want %d", i, len(other), len(first))
		}
		for j := range first {
			if string(first[j]) != string(other[j]) {
				t.Fatalf("request %d tool %d differs", i, j)
			}
		}
	}

	// The events: one per change, the board after it.
	all := append(append([]turnregistry.Event{}, events...), more...)
	tasks := eventsOfTypeTurn(all, chatEventTasks)
	var changes []string
	for _, ev := range tasks {
		changes = append(changes, ev.TaskChange)
		var board []tools.TaskSummary
		if err := json.Unmarshal(ev.Tasks, &board); err != nil {
			t.Fatalf("event board %s: %v", ev.Tasks, err)
		}
		if ev.Message == "" {
			t.Fatalf("event without a notice: %+v", ev.StreamEvent)
		}
	}
	if got := strings.Join(changes, ","); got != "created,created,updated,started,completed,created,deleted" {
		t.Fatalf("task events %s", got)
	}
	var last []tools.TaskSummary
	json.Unmarshal(tasks[len(tasks)-1].Tasks, &last)
	if boardLine(last) != "1:completed: 2:pending:" || last[0].Subject != "Şemayı yaz" {
		t.Fatalf("last event board %+v", last)
	}
	var started []tools.TaskSummary
	json.Unmarshal(tasks[3].Tasks, &started)
	if started[0].ActiveForm != "Şema yazılıyor" || strings.Join(started[1].BlockedBy, ",") != "1" {
		t.Fatalf("started board %+v", started)
	}

	if b := getTasks(t, f, "session_id="+session.SessionID); b.SessionID != session.SessionID || boardLine(b.Tasks) != "1:completed: 2:pending:" {
		t.Fatalf("GET tasks %+v", b)
	}
	if b := getTasks(t, f, "cli_session_id="+session.CLISessionID); boardLine(b.Tasks) != "1:completed: 2:pending:" {
		t.Fatalf("GET tasks by cli id %+v", b)
	}
	var notices []string
	for _, n := range journalNotices(t, f, cj, session.SessionID) {
		if strings.HasPrefix(n, "Görev") {
			notices = append(notices, n)
		}
	}
	// The reader's order is not the turns' order; what matters is each one.
	slices.Sort(notices)
	want := []string{"Görev başladı: #1 Şemayı yaz", "Görev eklendi: #1 Şemayı yaz", "Görev eklendi: #2 Testleri yaz",
		"Görev eklendi: #3 Silinecek", "Görev güncellendi: #2 Testleri yaz", "Görev silindi: #3 Silinecek", "Görev tamamlandı: #1 Şemayı yaz"}
	slices.Sort(want)
	if !slices.Equal(notices, want) {
		t.Fatalf("journal notices %q", notices)
	}
}

// Acceptance 8: in plan mode, in ask mode, the four run and no card opens.
func TestNativeChatTaskToolsUnderPlanMode(t *testing.T) {
	f := newNativeChatFixture(t)
	withPlanStore(t, f)
	f.deps.TaskTools = true
	f.llm.queue(sseTools(
		llmCall{"p1", "TaskCreate", `{"subject":"Planı çıkar","description":""}`},
		llmCall{"p2", "TaskUpdate", `{"taskId":"1","status":"in_progress"}`},
		llmCall{"p3", "TaskList", `{}`},
		llmCall{"p4", "TaskGet", `{"taskId":"1"}`},
		llmCall{"p5", "Write", `{"path":"a.txt","content":"x"}`},
	), sseText("plan"))
	_, _, events := f.runTurn(t, map[string]any{"prompt": "planla", "plan_mode": true, "approval_mode": "ask"})
	if asks := eventsOfTypeTurn(events, "approval_request"); len(asks) != 0 {
		t.Fatalf("card %+v", asks[0].StreamEvent)
	}
	results := resultsByCall(events)
	for _, id := range []string{"p1", "p2", "p3", "p4"} {
		if r := results[id]; r.IsError {
			t.Fatalf("%s under plan mode: %s", id, r.Output)
		}
	}
	if r := results["p5"]; !r.IsError {
		t.Fatalf("Write passed the plan lock: %+v", r.StreamEvent)
	}
}

// Acceptance 7: after a compaction the next request carries the open tasks;
// with none open it does not.
func TestNativeChatCompactionKeepsOpenTasks(t *testing.T) {
	for _, open := range []bool{true, false} {
		f := newNativeChatFixture(t)
		withPlanStore(t, f)
		f.deps.TaskTools = true
		f.llm.models = largeWindowModels
		session := chatWithTurns(t, f, 6)
		ctx := context.Background()
		store := f.deps.Engine.Room
		store.CreateTask(ctx, room.NewTask{BoardID: session.SessionID, Subject: "Bitmiş adım"})
		store.CreateTask(ctx, room.NewTask{BoardID: session.SessionID, Subject: "Açık adım"})
		done := room.TaskCompleted
		store.UpdateTask(ctx, room.TaskUpdate{BoardID: session.SessionID, ID: 1, Status: &done})
		if !open {
			store.UpdateTask(ctx, room.TaskUpdate{BoardID: session.SessionID, ID: 2, Status: &done})
		}
		f.llm.queue(sseText("ÖZET: altı soru."))
		s := f.start(t, f.compactBody(session.CLISessionID, nil))
		s.expect(t, "session", "compacting", "compact", "done")
		s.rest(t)
		f.llm.queue(sseText("devam"))
		f.runTurn(t, map[string]any{"cli_session_id": session.CLISessionID})
		raw := f.llm.raws[f.llm.count()-1]
		has := strings.Contains(raw, "untrusted_tasks") && strings.Contains(raw, "#2 [pending] Açık adım")
		if has != open {
			t.Fatalf("open %v: block in the next request = %v", open, has)
		}
		if strings.Contains(raw, "Bitmiş adım") {
			t.Fatal("a completed task is in the block")
		}
	}
}

// Acceptance 6, 9 and 10: GET /v1/chat/tasks - each chat its own board, read
// only, and the board outlives the gateway starting again.
func TestChatTasksEndpoint(t *testing.T) {
	f := newNativeChatFixture(t)
	if rec := f.do(t, http.MethodGet, "/v1/chat/tasks?session_id=chat-a", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("without a store: %d %s", rec.Code, rec.Body.String())
	}
	path := withPlanStore(t, f)
	ctx := context.Background()
	f.deps.Engine.Room.CreateTask(ctx, room.NewTask{BoardID: "chat-a", Subject: "A bir"})
	f.deps.Engine.Room.CreateTask(ctx, room.NewTask{BoardID: "chat-a", Subject: "A iki"})
	f.deps.Engine.Room.CreateTask(ctx, room.NewTask{BoardID: "chat-b", Subject: "B bir"})
	if b := getTasks(t, f, "session_id=chat-a"); boardLine(b.Tasks) != "1:pending: 2:pending:" || b.Tasks[1].Subject != "A iki" {
		t.Fatalf("chat-a %+v", b)
	}
	if b := getTasks(t, f, "session_id=chat-b"); len(b.Tasks) != 1 || b.Tasks[0].Subject != "B bir" {
		t.Fatalf("chat-b %+v", b)
	}
	if b := getTasks(t, f, "session_id=chat-none"); b.Tasks == nil || len(b.Tasks) != 0 {
		t.Fatalf("an empty board is [] %+v", b)
	}
	if b := getTasks(t, f, "session_id=task-1"); len(b.Tasks) != 0 {
		t.Fatalf("a non-chat id %+v", b)
	}
	if rec := f.do(t, http.MethodGet, "/v1/chat/tasks", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("no id: %d", rec.Code)
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		if rec := f.do(t, m, "/v1/chat/tasks?session_id=chat-a", `{}`); rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s: %d", m, rec.Code)
		}
	}
	reopenPlanStore(t, f, path)
	if b := getTasks(t, f, "session_id=chat-a"); boardLine(b.Tasks) != "1:pending: 2:pending:" {
		t.Fatalf("after a restart %+v", b)
	}
}

// The journal keeps a tasks event as its notice line.
func TestJournalKeepsTheTaskNotice(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	deps := chatStreamDeps{journal: cj}
	turn := deps.beginJournal(chatStreamRequest{ConversationID: "c1", Prompt: "görev"}, "turn-1")
	for _, ev := range []router.StreamEvent{
		{Type: chatEventTasks, TaskChange: "created", Tasks: json.RawMessage(`[{"id":"1"}]`), Message: "Görev eklendi: #1 Bir"},
		{Type: "done"},
	} {
		turn.Event(ev)
	}
	turn.Finish(context.Background(), nil)
	flushJournal(t, cj)
	h := testChatJournalHandler(t, testRouter(t, &fakeExecutor{}), cj)
	_, items := getItems(t, h, "")
	var notices []string
	for _, d := range lastItem(items.Rows) {
		if d.Type == journalTypeNotice {
			notices = append(notices, d.Text)
		}
	}
	if len(notices) != 1 || notices[0] != "Görev eklendi: #1 Bir" {
		t.Fatalf("notices %q", notices)
	}
}
