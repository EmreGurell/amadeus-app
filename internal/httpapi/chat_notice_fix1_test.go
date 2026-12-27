package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"amadeus/internal/chatjournal"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

// H7.3a fix round 1.

// fakeNoticeKeyBody is the body of an obviously fake key the tests put in a
// notice; it must be nowhere the call is shown or kept.
const fakeNoticeKeyBody = "SAHTE0000SAHTE0000"

func fakeNoticeInput(t *testing.T) string {
	t.Helper()
	data, err := json.Marshal(map[string]string{"message": "anahtar sk-" + string(rune(0x200b)) + fakeNoticeKeyBody + " burada", "title": "token=" + fakeNoticeKeyBody})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// journalRowsText is every row the journal kept for c1, as JSON.
func journalRowsText(t *testing.T, r *router.Router, cj *ChatJournal) string {
	t.Helper()
	flushJournal(t, cj)
	_, items := getItems(t, testChatJournalHandler(t, r, cj), "")
	data, err := json.Marshal(items.Rows)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Finding 1, native: the key the model put in the call is in none of the
// stream's events (tool_use included), the journal's rows, the approval
// audit or the tool's result.
func TestNativeChatNotifyUserCallIsMasked(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	f := newNativeChatFixture(t, WithChatJournal(cj))
	f.llm.queue(sseTools(llmCall{"c_n", "NotifyUser", fakeNoticeInput(t)}), sseText("devam"))
	_, _, events := f.runTurn(t, map[string]any{"approval_mode": "ask", "conversation_id": "c1"})
	if r := resultsByCall(events)["c_n"]; r.IsError {
		t.Fatalf("result %+v", r.StreamEvent)
	}
	var use *turnregistry.Event
	for i, ev := range events {
		data, _ := json.Marshal(ev)
		if strings.Contains(string(data), fakeNoticeKeyBody) {
			t.Fatalf("%s event carries the key: %s", ev.Type, data)
		}
		if ev.Type == "tool_use" && ev.CallID == "c_n" {
			use = &events[i]
		}
	}
	if use == nil || !strings.Contains(string(use.Input), "[gizlendi]") {
		t.Fatalf("tool_use %+v", use)
	}
	if rows := journalRowsText(t, f.router, cj); strings.Contains(rows, fakeNoticeKeyBody) || !strings.Contains(rows, "[gizlendi]") {
		t.Fatalf("journal rows %s", rows)
	}
	if audit, err := os.ReadFile(f.deps.Engine.AuditPath); err == nil && strings.Contains(string(audit), fakeNoticeKeyBody) {
		t.Fatalf("approval audit %s", audit)
	}
}

// Finding 1, bridge: the CLI's own tool_use of the call (Claude's and
// Codex's, as the gateway reads them from its output) is masked before it is
// published and journaled; the rest of the turn's events are as they were.
func TestChatStream_BridgeNotifyUserCallIsMasked(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			cj, _ := openTestChatJournal(t, chatjournal.Options{})
			f := newGoalBridgeFixture(t, WithChatJournal(cj))
			f.cli.queue(goalBridgeTurn{calls: []goalBridgeCall{{tools.ToolNotifyUser, fakeNoticeInput(t)}}})
			events := f.turn(t, map[string]any{"brand": brand, "approval_mode": "ask", "conversation_id": "c1"})
			if r := resultOf(t, events, 1); r.IsError {
				t.Fatalf("result %+v", r)
			}
			for _, ev := range events {
				data, _ := json.Marshal(ev)
				if strings.Contains(string(data), fakeNoticeKeyBody) {
					t.Fatalf("%s event carries the key: %s", ev.Type, data)
				}
			}
			uses := eventsOf(events, "tool_use")
			if len(uses) != 1 || !strings.Contains(string(uses[0].Input), "[gizlendi]") {
				t.Fatalf("tool_use %+v", uses)
			}
			if rows := journalRowsText(t, testRouter(t, &fakeExecutor{}), cj); strings.Contains(rows, fakeNoticeKeyBody) {
				t.Fatalf("journal rows %s", rows)
			}
		})
	}
}

// The bridge's mask reads the tool by both names the CLIs give it, and
// leaves every other event alone.
func TestMaskBridgeNoticeUse(t *testing.T) {
	in := json.RawMessage(fakeNoticeInput(t))
	for _, name := range []string{tools.ToolNotifyUser, "mcp__amadeus__NotifyUser"} {
		got := maskBridgeNoticeUse(router.StreamEvent{Type: "tool_use", Tool: name, CallID: "x", Input: in})
		if strings.Contains(string(got.Input), fakeNoticeKeyBody) || got.Tool != name || got.CallID != "x" {
			t.Fatalf("%s: %+v", name, got)
		}
	}
	for _, ev := range []router.StreamEvent{
		{Type: "tool_use", Tool: "mcp__amadeus__Bash", Input: in},
		{Type: "tool_result", Tool: "mcp__amadeus__NotifyUser", Output: "x"},
	} {
		if got := maskBridgeNoticeUse(ev); string(got.Input) != string(ev.Input) || got.Output != ev.Output {
			t.Fatalf("changed %+v", got)
		}
	}
}

// Finding 3: a turn's outlet, closed while a notice is on its way into the
// turn's stream, waits for it: the notice is in both the journal and the
// registry, and closing returns only after. A notice sent once the outlet is
// closed reaches neither, and the sender is told.
func TestNoticeOutletCloseWaitsForTheSend(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	deps := chatStreamDeps{journal: cj}
	reg := turnregistry.New()
	defer reg.Shutdown()
	outlet := &turnOutlet{}
	closing := make(chan struct{})
	outlet.closing = func() { close(closing) }
	var (
		ready   = make(chan struct{})
		inEmit  = make(chan struct{})
		release = make(chan struct{})
		finish  = make(chan struct{})
		closed  = make(chan struct{})
	)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	turn, err := reg.Start(turnregistry.Info{SessionID: "chat"}, cancel, func(emit func(router.StreamEvent)) error {
		journal := deps.beginJournal(chatStreamRequest{ConversationID: "c1", Prompt: "iş"}, "turn-1")
		closeOutlet := outlet.open(func(ev router.StreamEvent) {
			if ev.NoticeID == "ntc_1" {
				close(inEmit)
				<-release
			}
			journal.Event(ev)
			emit(ev)
		})
		close(ready)
		<-finish
		closeOutlet()
		close(closed)
		journal.Finish(ctx, nil)
		return nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	turn.InitialSubscription().Close()
	<-ready
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	notice := func(id string) router.StreamEvent {
		return router.StreamEvent{Type: turnregistry.EventUserNotice, NoticeID: id, Message: "bildirim " + id, At: &at}
	}
	sent := make(chan bool, 1)
	go func() { sent <- outlet.send(notice("ntc_1")) }()
	<-inEmit
	close(finish)
	<-closing
	// The outlet is closed now and still waits for the send in flight.
	if outlet.send(notice("ntc_2")) {
		t.Fatal("a closed outlet took a notice")
	}
	select {
	case <-closed:
		t.Fatal("closing did not wait for the send in flight")
	default:
	}
	close(release)
	if !<-sent {
		t.Fatal("the notice in flight was not delivered")
	}
	<-turn.Done()
	var listed *turnregistry.Info
	for _, info := range reg.List() {
		if info.TurnID == turn.ID() {
			listed = &info
		}
	}
	if listed == nil || listed.LastNotice == nil || listed.LastNotice.ID != "ntc_1" || listed.LastSeq != 1 {
		t.Fatalf("registry %+v", listed)
	}
	items := journalNoticeItems(t, testRouter(t, &fakeExecutor{}), cj)
	if len(items) != 1 || items[0].NoticeID != "ntc_1" {
		t.Fatalf("journal %+v", items)
	}
}

// Finding 3: the host of a turn whose outlet is not open (or no longer)
// refuses the notice: the tool reads an error, nothing is published.
func TestChatNoticeHostRefusesWithoutAnOpenTurn(t *testing.T) {
	deps := &HarnessDeps{}
	outlet := &turnOutlet{}
	host := chatNoticeHost(deps, "chat-1", outlet)
	n := tools.Notice{ID: "ntc_1", Message: "x", At: time.Now()}
	if err := host.Publish(context.Background(), n); err == nil {
		t.Fatal("published before the turn opened its outlet")
	}
	var got []router.StreamEvent
	closeOutlet := outlet.open(func(ev router.StreamEvent) { got = append(got, ev) })
	if err := host.Publish(context.Background(), n); err != nil || len(got) != 1 || got[0].Type != turnregistry.EventUserNotice {
		t.Fatalf("open: %v %+v", err, got)
	}
	closeOutlet()
	err := host.Publish(context.Background(), n)
	if err == nil || !strings.Contains(err.Error(), "tur") || len(got) != 1 {
		t.Fatalf("closed: %v %+v", err, got)
	}
	res := tools.NewNotifyUser(host).Execute(context.Background(), json.RawMessage(`{"message":"geç"}`))
	if !res.IsError || !strings.Contains(res.Output, "iletilemedi") {
		t.Fatalf("result %+v", res)
	}
}
