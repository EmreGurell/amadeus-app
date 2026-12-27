package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"amadeus/internal/chatjournal"
	"amadeus/internal/router"
)

// goldenTurn feeds a StreamEvent sequence through journalTurn and returns the
// committed rows of the session.
func goldenTurn(t *testing.T, body chatStreamRequest, events []router.StreamEvent, ctx context.Context, finishErr error) []chatjournal.Row {
	t.Helper()
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	jt := chatStreamDeps{journal: cj}.beginJournal(body, "t1")
	if jt == nil {
		t.Fatal("beginJournal returned nil")
	}
	for _, ev := range events {
		jt.Event(ev)
	}
	jt.Finish(ctx, finishErr)
	flushJournal(t, cj)
	page, err := cj.J.Read(context.Background(), body.ConversationID, 0, 0, 500, 0)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return page.Rows
}

func goldenBody() chatStreamRequest {
	return chatStreamRequest{Prompt: "hello", ConversationID: "c1", ClientMessageID: "m1"}
}

func decodeRow[T any](t *testing.T, r chatjournal.Row) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(r.Data, &v); err != nil {
		t.Fatalf("decode %s: %v", r.Data, err)
	}
	return v
}

func rowsOfKind(rows []chatjournal.Row, kind string) []chatjournal.Row {
	var out []chatjournal.Row
	for _, r := range rows {
		if r.Kind == kind {
			out = append(out, r)
		}
	}
	return out
}

func TestJournalGoldenApprovalDecidedUpdatesCard(t *testing.T) {
	yes := true
	rows := goldenTurn(t, goldenBody(), []router.StreamEvent{
		{Type: "approval_request", ApprovalID: "a1", Tool: "Bash", CallID: "call-9", Risk: "exec",
			Summary: "run ls", Input: json.RawMessage(`{"command":"ls"}`), Signatures: []string{"Bash(ls:*)"}, OnceOnly: &yes},
		{Type: "approval.decided", ApprovalID: "a1", Decision: "once", Mode: "default"},
		{Type: "done"},
	}, context.Background(), nil)

	items := lastItem(rows)
	var card *chatjournal.ItemData
	for _, d := range items {
		d := d
		if d.Type == chatjournal.TypeApproval {
			card = &d
		}
	}
	if card == nil {
		t.Fatalf("no approval item in %v", kinds(rows))
	}
	if card.Status != chatjournal.StatusDecided || card.Decision != "once" || card.Mode != "default" {
		t.Fatalf("card not decided: %+v", card)
	}
	if card.CallID != "call-9" || string(card.Input) != `{"command":"ls"}` ||
		len(card.Signatures) != 1 || card.Signatures[0] != "Bash(ls:*)" || card.OnceOnly == nil || !*card.OnceOnly {
		t.Fatalf("card lost request fields: %+v", card)
	}
}

func TestJournalGoldenFullEventSequence(t *testing.T) {
	cost := 0.5
	rows := goldenTurn(t, goldenBody(), []router.StreamEvent{
		{Type: "text", Delta: "Hi"},
		{Type: "tool_use", Tool: "Bash", CallID: "c1", Input: json.RawMessage(`{"command":"ls"}`)},
		{Type: "tool_result", Tool: "Bash", CallID: "c1", Output: "x"},
		{Type: "approval_request", ApprovalID: "a1", Tool: "Edit", Risk: "write"},
		{Type: "approval.decided", ApprovalID: "a1", Decision: "deny"},
		{Type: "error", Message: "boom", Code: "e1"},
		{Type: "done", CLISessionID: "cli-1", InputTokens: 3, OutputTokens: 4, CostUSD: &cost,
			FastModeState: "cooldown", FastModeDisabledReason: "rate"},
	}, context.Background(), nil)

	if got := strings.Join(kinds(rowsOfKind(rows, chatjournal.KindItem)[:1]), ","); got != "item" {
		t.Fatalf("kinds = %s", got)
	}
	types := map[string]int{}
	for _, d := range lastItem(rows) {
		types[d.Type]++
	}
	want := map[string]int{"text": 1, "tool_call": 1, "approval": 1, "error": 1}
	for k, v := range want {
		if types[k] != v {
			t.Fatalf("item types = %v", types)
		}
	}
	term := decodeRow[chatjournal.TerminalData](t, rows[len(rows)-1])
	if term.Reason != chatjournal.TermDone || term.CLISessionID != "cli-1" ||
		term.FastModeState != "cooldown" || term.FastModeDisabledReason != "rate" || term.InputTokens != 3 {
		t.Fatalf("terminal = %+v", term)
	}
}

func TestJournalGoldenStoppedAndErrorTerminals(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rows := goldenTurn(t, goldenBody(), []router.StreamEvent{{Type: "text", Delta: "x"}}, ctx, context.Canceled)
	if r := decodeRow[chatjournal.TerminalData](t, rows[len(rows)-1]).Reason; r != chatjournal.TermStopped {
		t.Fatalf("reason = %s, want stopped", r)
	}
	rows = goldenTurn(t, goldenBody(), []router.StreamEvent{{Type: "error", Message: "bad", Terminal: true}}, context.Background(), errors.New("bad"))
	if td := decodeRow[chatjournal.TerminalData](t, rows[len(rows)-1]); td.Reason != chatjournal.TermError || td.Message != "bad" {
		t.Fatalf("terminal = %+v", td)
	}
}

func TestJournalGoldenDisplayPrompt(t *testing.T) {
	b := goldenBody()
	b.Prompt = strings.Repeat("context dump ", 50)
	b.DisplayPrompt = "what the user typed"
	u := decodeRow[chatjournal.UserMessageData](t, goldenTurn(t, b, nil, context.Background(), nil)[1])
	if u.Text != "what the user typed" {
		t.Fatalf("text = %q, want display_prompt", u.Text)
	}
	b.DisplayPrompt = ""
	u = decodeRow[chatjournal.UserMessageData](t, goldenTurn(t, b, nil, context.Background(), nil)[1])
	if u.Text != b.Prompt {
		t.Fatalf("without display_prompt the prompt must be used, got %q", u.Text)
	}
}

func TestJournalGoldenUserMessageMeta(t *testing.T) {
	b := goldenBody()
	b.Attachments = []string{"att-1", "att-2"}
	b.RoomDeliveredSeq = 7
	u := decodeRow[chatjournal.UserMessageData](t, goldenTurn(t, b, nil, context.Background(), nil)[1])
	if len(u.AttachmentIDs) != 2 || u.AttachmentIDs[0] != "att-1" || u.RoomDeliveredSeq != 7 {
		t.Fatalf("meta = %+v", u)
	}
}

func TestChatStreamDecodesDisplayPromptAndOldBodiesStillWork(t *testing.T) {
	var b chatStreamRequest
	if err := json.Unmarshal([]byte(`{"prompt":"p","display_prompt":"d","unknown_future":1}`), &b); err != nil || b.DisplayPrompt != "d" {
		t.Fatalf("decode: %v %+v", err, b)
	}
}

func TestMetaAdvertisesChatJournalOnlyWhenWritable(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	has := func(cfg handlerConfig) bool {
		for _, c := range gatewayCapabilities(cfg, nil, false, nil, nil, nil) {
			if c == "chat.journal" {
				return true
			}
		}
		return false
	}
	if has(handlerConfig{}) {
		t.Fatal("journal off must not advertise chat.journal")
	}
	if !has(handlerConfig{chatJournal: cj}) {
		t.Fatal("writable journal must advertise chat.journal")
	}
}
