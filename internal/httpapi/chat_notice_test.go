package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"amadeus/internal/chatjournal"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

// H7.3a: NotifyUser in the gateway's main chat - native (a person's turn and
// a goal turn nobody reads) and the Claude / Codex bridge - its user_notice
// event, the journal's item, the turn listing's last_notice, and the
// -notify-user switch.

type noticeListing struct {
	TurnID     string                  `json:"turn_id"`
	LastNotice *turnregistry.NoticeRef `json:"last_notice"`
}

func noticeListings(t *testing.T, h http.Handler) ([]noticeListing, string) {
	t.Helper()
	rec := doRequest(t, h, http.MethodGet, "/v1/chat/turns", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET turns: %d %s", rec.Code, rec.Body.String())
	}
	var out []noticeListing
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out, rec.Body.String()
}

func noticeEvents(events []turnregistry.Event) []turnregistry.Event {
	return eventsOfTypeTurn(events, "user_notice")
}

// journalNoticeItems are the user_notice items the journal kept, in order.
func journalNoticeItems(t *testing.T, r *router.Router, cj *ChatJournal) []chatjournal.ItemData {
	t.Helper()
	flushJournal(t, cj)
	_, items := getItems(t, testChatJournalHandler(t, r, cj), "")
	var out []chatjournal.ItemData
	seen := map[string]bool{}
	latest := lastItem(items.Rows)
	for _, row := range items.Rows {
		if row.Kind != chatjournal.KindItem || seen[row.ItemID] {
			continue
		}
		seen[row.ItemID] = true
		if d := latest[row.ItemID]; d.NoticeID != "" {
			out = append(out, d)
		}
	}
	return out
}

// A person's native turn: the notice is on the stream (id, title, message,
// at), the tool answers delivered, no card in ask, full_auto or plan mode;
// the journal keeps it as an item a reload reads back; the turn listing names
// it by id and time only.
func TestNativeChatNotifyUser(t *testing.T) {
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"ask", map[string]any{"approval_mode": "ask"}},
		{"full_auto", map[string]any{"approval_mode": "full_auto"}},
		{"plan", map[string]any{"approval_mode": "ask", "plan_mode": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cj, _ := openTestChatJournal(t, chatjournal.Options{})
			f := newNativeChatFixture(t, WithChatJournal(cj))
			withPlanStore(t, f)
			calls := []llmCall{{"c_n", "NotifyUser", `{"message":"Derleme bitti,\ntestler sürüyor","title":"Durum"}`}}
			plan := tc.body["plan_mode"] == true
			if plan {
				// The lock is really closed: a write is refused beside it.
				calls = append(calls, llmCall{"c_w", "Write", toolInput(t, map[string]any{"path": "x.txt", "content": "x"})})
			}
			f.llm.queue(sseTools(calls...), sseText("devam"))
			body := map[string]any{"conversation_id": "c1"}
			for k, v := range tc.body {
				body[k] = v
			}
			_, _, events := f.runTurn(t, body)
			if r := resultsByCall(events)["c_w"]; plan && (!r.IsError || !strings.Contains(r.Output, "plan")) {
				t.Fatalf("Write in plan mode %+v", r.StreamEvent)
			}
			if asks := eventsOfTypeTurn(events, "approval_request"); len(asks) != 0 {
				t.Fatalf("card %+v", asks[0].StreamEvent)
			}
			if r := resultsByCall(events)["c_n"]; r.IsError || r.Output != `{"delivered":true}` {
				t.Fatalf("result %+v", r.StreamEvent)
			}
			notices := noticeEvents(events)
			if len(notices) != 1 {
				t.Fatalf("notices %d in %s", len(notices), turnEventTypes(events))
			}
			n := notices[0]
			if n.NoticeID == "" || n.Title != "Durum" || n.Message != "Derleme bitti, testler sürüyor" || n.At == nil {
				t.Fatalf("notice %+v", n.StreamEvent)
			}
			// The journal keeps it as its own item; the conversation reads it back.
			items := journalNoticeItems(t, f.router, cj)
			if len(items) != 1 || items[0].NoticeID != n.NoticeID || items[0].Text != n.Message || items[0].Title != "Durum" ||
				items[0].At != n.At.UTC().Format(time.RFC3339Nano) || items[0].Status != chatjournal.StatusCompleted {
				t.Fatalf("journal items %+v", items)
			}
			// The listing: id and time, no text.
			turns, raw := noticeListings(t, f.handler)
			var found *noticeListing
			for i := range turns {
				if turns[i].LastNotice != nil {
					found = &turns[i]
				}
			}
			if found == nil || found.LastNotice.ID != n.NoticeID || !found.LastNotice.At.Equal(*n.At) {
				t.Fatalf("listing %s", raw)
			}
			if strings.Contains(raw, "Derleme") || strings.Contains(raw, "Durum") {
				t.Fatalf("the listing carries the notice's text: %s", raw)
			}
		})
	}
}

// -chat-journal off: the stream still carries the notice.
func TestNativeChatNotifyUserWithoutJournal(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseTools(llmCall{"c_n", "NotifyUser", `{"message":"bitti"}`}), sseText("tamam"))
	_, _, events := f.runTurn(t, map[string]any{"approval_mode": "full_auto"})
	if n := noticeEvents(events); len(n) != 1 || n[0].Message != "bitti" {
		t.Fatalf("notices %+v (%s)", n, turnEventTypes(events))
	}
}

// The turn's five, then a refusal the model reads (no card, the turn goes
// on); the gap between two of a session: a second notice right after the
// first is refused.
func TestNativeChatNotifyUserLimits(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseTools(
		llmCall{"c1", "NotifyUser", `{"message":"bir"}`},
		llmCall{"c2", "NotifyUser", `{"message":"iki"}`},
	), sseText("tamam"))
	_, _, events := f.runTurn(t, map[string]any{"approval_mode": "full_auto"})
	results := resultsByCall(events)
	if r := results["c1"]; r.IsError {
		t.Fatalf("first %+v", r.StreamEvent)
	}
	if r := results["c2"]; !r.IsError || !strings.Contains(r.Output, "20 saniye") {
		t.Fatalf("second %+v", r.StreamEvent)
	}
	if n := noticeEvents(events); len(n) != 1 || len(eventsOfTypeTurn(events, "approval_request")) != 0 || len(eventsOfTypeTurn(events, "done")) != 1 {
		t.Fatalf("events %s", turnEventTypes(events))
	}
}

// The tool list: NotifyUser right before the goal tools on every turn of the
// chat; with -notify-user=false it is in none, and the rest of the list is
// what it was.
func TestNativeChatNotifyUserToolList(t *testing.T) {
	f := newNativeChatFixture(t)
	withPlanStore(t, f)
	f.llm.queue(sseText("bir"))
	session, _, _ := f.runTurn(t, map[string]any{})
	f.llm.queue(sseText("iki"))
	f.runTurn(t, map[string]any{"cli_session_id": session.CLISessionID, "plan_mode": true})
	first, second := f.llm.rawTools(t, 0), f.llm.rawTools(t, 1)
	if len(first) != len(second) {
		t.Fatalf("%d and %d tools", len(first), len(second))
	}
	for i := range first {
		if string(first[i]) != string(second[i]) {
			t.Fatalf("tool %d differs", i)
		}
	}
	names := toolNamesOf(t, first)
	n := len(names)
	if got := strings.Join(names[n-7:], ","); got != "NotifyUser,CreateGoal,GetGoal,UpdateGoal,SetGoalBudget,EnterPlanMode,ExitPlanMode" {
		t.Fatalf("last tools %s", got)
	}

	off := newNativeChatFixture(t)
	withPlanStore(t, off)
	off.deps.NotifyUserOff = true
	off.llm.queue(sseText("bir"))
	off.runTurn(t, map[string]any{})
	offNames := toolNamesOf(t, off.llm.rawTools(t, 0))
	if strings.Join(offNames, ",") != strings.Join(append(append([]string{}, names[:n-7]...), names[n-6:]...), ",") {
		t.Fatalf("with the switch off:\n%v\n%v", offNames, names)
	}
}

// The goal turn the gateway starts on its own (nobody reads it) has the tool
// too: the place it is for.
func TestGoalTurnCanNotifyUser(t *testing.T) {
	f, p := newGoalLoopFixture(t, false)
	f.llm.queue(
		sseTools(llmCall{"c_goal", "CreateGoal", `{"objective":"Göçü bitir","success_criteria":["testler geçiyor"]}`}), sseText("hedef açıldı"),
		sseTools(llmCall{"g_n", "NotifyUser", `{"message":"Göç bitti, testler temiz"}`}),
		sseTools(llmCall{"g_done", "UpdateGoal", `{"status":"complete","evidence":["go test temiz"]}`}), sseText("bitti"),
	)
	s := f.start(t, map[string]any{"approval_mode": "ask"})
	s.expect(t, "session")
	card := s.expect(t, "tool_use", "approval_request")[1]
	f.decide(t, card.ApprovalID, "once")
	s.rest(t)
	d := p.expect(t, goalStarted)
	events := f.follow(t, d.TurnID).rest(t)
	if r := resultsByCall(events)["g_n"]; r.IsError {
		t.Fatalf("NotifyUser in the goal turn %+v", r.StreamEvent)
	}
	if n := noticeEvents(events); len(n) != 1 || n[0].Message != "Göç bitti, testler temiz" {
		t.Fatalf("notices %+v (%s)", n, turnEventTypes(events))
	}
	if asks := eventsOfTypeTurn(events, "approval_request"); len(asks) != 0 {
		t.Fatalf("card in a goal turn %+v", asks[0].StreamEvent)
	}
	p.expect(t, goalSkipInactive)
}

// The bridge (Claude and Codex): tools/list offers NotifyUser right before
// the goal tools; the call through the MCP server reaches the turn's stream
// and journal as user_notice; the listing names it. With the switch off the
// bridge offers none.
func TestChatStream_BridgeNotifyUser(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			cj, _ := openTestChatJournal(t, chatjournal.Options{})
			f := newGoalBridgeFixture(t, WithChatJournal(cj))
			f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{tools.ToolNotifyUser, `{"message":"Kurulum bitti","title":"Amadeus"}`}}})
			events := f.turn(t, map[string]any{"brand": brand, "approval_mode": "ask", "conversation_id": "c1"})
			if r := resultOf(t, events, 1); r.IsError || !strings.Contains(r.Output, `"delivered":true`) {
				t.Fatalf("result %+v", r)
			}
			if cards := eventsOf(events, "approval_request"); len(cards) != 0 {
				t.Fatalf("card %+v", cards[0])
			}
			notices := eventsOf(events, "user_notice")
			if len(notices) != 1 || notices[0].Message != "Kurulum bitti" || notices[0].Title != "Amadeus" || notices[0].NoticeID == "" || notices[0].At == nil {
				t.Fatalf("notices %+v (%v)", notices, streamTypes(events))
			}
			names, _ := f.cli.offered()
			n := len(names[0])
			if got := strings.Join(names[0][n-5:], ","); got != "NotifyUser,CreateGoal,GetGoal,UpdateGoal,SetGoalBudget" {
				t.Fatalf("last tools %s", got)
			}
			items := journalNoticeItems(t, testRouter(t, &fakeExecutor{}), cj)
			if len(items) != 1 || items[0].NoticeID != notices[0].NoticeID || items[0].Text != "Kurulum bitti" {
				t.Fatalf("journal %+v", items)
			}
			turns, raw := noticeListings(t, f.h)
			found := false
			for _, lt := range turns {
				found = found || (lt.LastNotice != nil && lt.LastNotice.ID == notices[0].NoticeID)
			}
			if !found || strings.Contains(raw, "Kurulum") {
				t.Fatalf("listing %s", raw)
			}

			f.deps.NotifyUserOff = true
			f.cli.queue(goalBridgeTurn{})
			f.turn(t, map[string]any{"brand": brand, "cli_session_id": brand + "-session", "approval_mode": "ask"})
			names, _ = f.cli.offered()
			for _, name := range names[1] {
				if name == tools.ToolNotifyUser {
					t.Fatal("the switch off, the bridge still offers NotifyUser")
				}
			}
			if strings.Join(names[1], ",") != strings.Join(append(append([]string{}, names[0][:n-5]...), names[0][n-4:]...), ",") {
				t.Fatalf("the switch changed the rest of the list:\n%v\n%v", names[1], names[0])
			}
		})
	}
}

// Claude's bridge in plan mode: the plan lock lets NotifyUser through (it is
// read-only, as its readOnlyHint says) while it refuses a write.
func TestChatStream_BridgeNotifyUserUnderPlanMode(t *testing.T) {
	f := newGoalBridgeFixture(t)
	f.chat(t, "claude", nil)
	f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{
		{tools.ToolNotifyUser, `{"message":"plan hazırlanıyor"}`},
		{tools.ToolWrite, `{"path":"x.txt","content":"x"}`},
	}})
	events := f.turn(t, map[string]any{"brand": "claude", "cli_session_id": "claude-session", "approval_mode": "full_auto", "plan_mode": true})
	if r := resultOf(t, events, 1); r.IsError {
		t.Fatalf("NotifyUser in plan mode %+v", r)
	}
	if r := resultOf(t, events, 2); !r.IsError {
		t.Fatalf("Write in plan mode %+v", r)
	}
	if n := eventsOf(events, "user_notice"); len(n) != 1 || n[0].Message != "plan hazırlanıyor" {
		t.Fatalf("notices %+v", n)
	}
	if cards := eventsOf(events, "approval_request"); len(cards) != 0 {
		t.Fatalf("card %+v", cards[0])
	}
}

// The raw /v1/mcp endpoint (no main chat) has no NotifyUser.
func TestRawMCPHasNoNotifyUser(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	t.Cleanup(func() { _ = f.events.Close() })
	list := f.rpc(t, "chat-raw", f.workDir, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`).Body.String()
	if !strings.Contains(list, `"name":"Read"`) || strings.Contains(list, `"name":"NotifyUser"`) {
		t.Fatalf("tools/list %s", list)
	}
}

// The journal row of a notice, written straight: the item's fields, and a
// notice without a title or a time keeps what it has.
func TestJournalKeepsTheUserNotice(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	deps := chatStreamDeps{journal: cj}
	turn := deps.beginJournal(chatStreamRequest{ConversationID: "c1", Prompt: "iş"}, "turn-1")
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for _, ev := range []router.StreamEvent{
		{Type: "text", Delta: "çalışıyorum"},
		{Type: "user_notice", NoticeID: "ntc_1", Title: "Durum", Message: "yarısı bitti", At: &at},
		{Type: "text", Delta: "devam"},
		{Type: "done"},
	} {
		turn.Event(ev)
	}
	turn.Finish(context.Background(), nil)
	items := journalNoticeItems(t, testRouter(t, &fakeExecutor{}), cj)
	if len(items) != 1 {
		t.Fatalf("items %+v", items)
	}
	if d := items[0]; d.NoticeID != "ntc_1" || d.Title != "Durum" || d.Text != "yarısı bitti" || d.At != "2026-12-09T10:00:00Z" {
		t.Fatalf("item %+v", d)
	}
	// The notice line's type, not one of its own: the desktop's journal
	// reader (chat-journal-read.ts) refuses a resumed turn holding an item
	// type it does not know (unprojectable), so a reader before the client
	// slice shows the message as a notice line instead; notice_id tells a
	// newer one it is a notice to the person.
	if d := items[0]; d.Type != journalTypeNotice || d.Status != chatjournal.StatusCompleted {
		t.Fatalf("item type %q status %q", d.Type, d.Status)
	}
}
