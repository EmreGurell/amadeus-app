package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"amadeus/internal/chatjournal"
	"amadeus/internal/harness/tools"
)

const importPath = "/v1/chat/conversations/c1/import"

func importBody(items ...string) string {
	return `{"source":"backend.chat_messages","source_version":1,"source_tip":{"count":` + itoaInt(len(items)) + `,"last_id":77},"items":[` + strings.Join(items, ",") + `]}`
}

func itoaInt(n int) string { b, _ := json.Marshal(n); return string(b) }

const (
	wireUser = `{"id":"m-user-1","kind":"user","text":"merhaba","tool":null,"input":null,"output":null,"is_error":null,"cost_usd":null,"input_tokens":null,"output_tokens":null}`
	wireText = `{"id":"turn:T1:3","kind":"text","text":"selam","tool":null,"input":null,"output":null,"is_error":null,"cost_usd":null,"input_tokens":null,"output_tokens":null}`
	wireTool = `{"id":"turn:T1:5","kind":"tool","text":null,"tool":"Bash","input":{"command":"ls"},"output":"a.txt","is_error":false,"cost_usd":null,"input_tokens":null,"output_tokens":null}`
	wireOpen = `{"id":"turn:T1:6","kind":"tool","text":null,"tool":"Bash","input":{"command":"sleep"},"output":null,"is_error":null,"cost_usd":null,"input_tokens":null,"output_tokens":null}`
	wireDone = `{"id":"turn:T1:9","kind":"done","text":null,"tool":null,"input":null,"output":null,"is_error":null,"cost_usd":0.5,"input_tokens":10,"output_tokens":20}`
)

func postImport(t *testing.T, h http.Handler, body string) (int, map[string]any) {
	t.Helper()
	rec := doRequest(t, h, http.MethodPost, importPath, body, nil)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestChatJournalImportWritesNewEpochWithLegacyIdentities(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)

	code, out := postImport(t, h, importBody(wireUser, wireText, wireTool, wireOpen, wireDone))
	if code != http.StatusOK || out["imported"] != true || out["epoch"] != float64(1) || out["tip"] != float64(5) {
		t.Fatalf("import = %d %v", code, out)
	}
	code, items := getItems(t, h, "")
	if code != http.StatusOK || !items.OK || len(items.Rows) != 6 {
		t.Fatalf("items = %d %+v", code, items)
	}
	want := []string{chatjournal.KindEpoch, chatjournal.KindUserMessage, chatjournal.KindItem, chatjournal.KindItem, chatjournal.KindItem, chatjournal.KindItem}
	for i, r := range items.Rows {
		if r.Kind != want[i] || r.Fence != 0 {
			t.Fatalf("row %d = %+v", i, r)
		}
	}
	if r := items.Rows[1]; r.ItemID != "legacy:m-user-1" || r.ClientMessageID != "m-user-1" {
		t.Fatalf("user row = %+v", r)
	}
	if r := items.Rows[2]; r.ItemID != "legacy:turn:T1:3" || r.TurnID != "T1" {
		t.Fatalf("text row = %+v", r)
	}
	var tool, open, done chatjournal.ItemData
	_ = json.Unmarshal(items.Rows[3].Data, &tool)
	_ = json.Unmarshal(items.Rows[4].Data, &open)
	_ = json.Unmarshal(items.Rows[5].Data, &done)
	if tool.Type != chatjournal.TypeToolCall || tool.Status != chatjournal.StatusCompleted || tool.Output != "a.txt" || tool.Tool != "Bash" {
		t.Fatalf("tool = %+v", tool)
	}
	if open.Status != chatjournal.StatusCanceled { // no writer will ever finish an old running call
		t.Fatalf("open tool = %+v", open)
	}
	if done.Type != "done" || done.InputTokens != 10 || done.OutputTokens != 20 || done.CostUSD == nil || *done.CostUSD != 0.5 {
		t.Fatalf("done = %+v", done)
	}
	reason, origin, _ := chatjournal.ParseEpochData(items.Rows[0].Data)
	if reason != "legacy_import" || origin == nil || origin.Tip != 5 || string(origin.SourceTip) != `{"count":5,"last_id":77}` {
		t.Fatalf("epoch = %s", items.Rows[0].Data)
	}
}

func TestChatJournalImportIsIdempotent(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)
	postImport(t, h, importBody(wireUser, wireText))
	code, out := postImport(t, h, importBody(wireUser, wireText, wireTool))
	if code != http.StatusOK || out["imported"] != false || out["reason"] != "already_imported" || out["epoch"] != float64(1) {
		t.Fatalf("second import = %d %v", code, out)
	}
	if _, items := getItems(t, h, ""); len(items.Rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(items.Rows))
	}
}

func TestChatJournalImportIsRefusedWhileATurnIsActive(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)
	if _, err := cj.J.AppendSync(context.Background(), chatjournal.Entry{Session: "c1", Kind: chatjournal.KindUserMessage, TurnID: "live",
		ClientMessageID: "cm1", Data: chatjournal.UserMessageData{Text: "x"}}); err != nil {
		t.Fatal(err)
	}
	code, out := postImport(t, h, importBody(wireUser))
	if code != http.StatusConflict || out["error"] != "turn_active" {
		t.Fatalf("import during a turn = %d %v", code, out)
	}
	if _, items := getItems(t, h, ""); len(items.Rows) != 2 {
		t.Fatalf("rows = %d: nothing may be written by a refused import", len(items.Rows))
	}
}

func TestChatJournalImportBoundsBodyAndRecords(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)

	huge := `{"id":"big","kind":"text","text":"` + strings.Repeat("a", maxImportBodyBytes) + `"}`
	if code, _ := postImport(t, h, importBody(huge)); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body = %d", code)
	}
	for name, body := range map[string]string{
		"not json":       `{`,
		"no items":       `{"source":"backend.chat_messages","source_version":1,"items":[]}`,
		"bad source":     `{"source":"","source_version":1,"items":[` + wireUser + `]}`,
		"unknown schema": `{"source":"backend.chat_messages","source_version":2,"items":[` + wireUser + `]}`,
		"item no id":     importBody(`{"kind":"text","text":"x"}`),
		"bad id":         importBody(`{"id":"a b\n","kind":"text","text":"x"}`),
	} {
		if code, _ := postImport(t, h, body); code != http.StatusBadRequest {
			t.Fatalf("%s = %d, want 400", name, code)
		}
	}
	if code, _ := postImport(t, h, importBody(wireUser)); code != http.StatusOK { // a refused request leaves no trace
		t.Fatalf("clean import after refusals = %d", code)
	}
}

func TestChatJournalImportCutsLongRecordsAndKeepsTheTail(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)

	long := `{"id":"turn:T1:2","kind":"tool","tool":"Bash","input":null,"output":"` + strings.Repeat("o", chatjournal.MaxOutputBytes*2) + `","is_error":false}`
	code, out := postImport(t, h, importBody(wireUser, long))
	if code != http.StatusOK || out["imported"] != true {
		t.Fatalf("import = %d %v", code, out)
	}
	_, items := getItems(t, h, "")
	var d chatjournal.ItemData
	_ = json.Unmarshal(items.Rows[2].Data, &d)
	if !d.Truncated || len(d.Output) != chatjournal.MaxOutputBytes {
		t.Fatalf("output not bounded: truncated=%v len=%d", d.Truncated, len(d.Output))
	}

	// Whole-import budget: with the history over it, only the tail is kept and the origin says so.
	cj2, _ := openTestChatJournal(t, chatjournal.Options{})
	h2 := testChatJournalHandler(t, testRouter(t, journalExec()), cj2)
	var items2 []string
	for i := 0; i < 100; i++ {
		items2 = append(items2, `{"id":"m`+itoaInt(i)+`","kind":"text","text":"`+strings.Repeat("x", 100<<10)+`"}`)
	}
	code, out = postImport(t, h2, importBody(items2...))
	if code != http.StatusOK || out["truncated_head"] != true || out["dropped"] == float64(0) {
		t.Fatalf("big import = %d %v", code, out)
	}
	_, got := getItems(t, h2, "?limit=1000")
	reason, origin, _ := chatjournal.ParseEpochData(got.Rows[0].Data)
	// 100 x ~100 KiB against the 8 MiB budget: the oldest 19 are dropped, the page starts at the first kept one.
	firstKept := got.Rows[1]
	if reason != "legacy_import" || origin == nil || !origin.TruncatedHead || origin.Dropped != 19 || firstKept.ItemID != "legacy:m19" {
		t.Fatalf("origin=%+v firstKept=%s", origin, firstKept.ItemID)
	}
}

func TestChatJournalOldEpochIsMismatchByDefaultAndArchiveOnRequest(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)
	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", journalTurnBody, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("stream = %d", rec.Code)
	}
	flushJournal(t, cj)
	_, before := getItems(t, h, "")
	if code, out := postImport(t, h, importBody(wireUser, wireText)); code != http.StatusOK || out["epoch"] != float64(2) {
		t.Fatalf("import = %d %v", code, out)
	}

	_, now := getItems(t, h, "")
	if now.Epoch != 2 || len(now.Rows) != 3 {
		t.Fatalf("default read = epoch %d rows %d", now.Epoch, len(now.Rows))
	}
	code, stale := getItems(t, h, "?epoch=1&after_seq=2")
	if code != http.StatusOK || stale.OK || stale.Reset == nil || stale.Reset.Reason != chatjournal.ResetEpochMismatch {
		t.Fatalf("old cursor = %d %+v", code, stale)
	}
	code, arch := getItems(t, h, "?epoch=1&archive=1")
	if code != http.StatusOK || !arch.OK || arch.Epoch != 1 || len(arch.Rows) != len(before.Rows) {
		t.Fatalf("archive = %d %+v", code, arch)
	}
	// archive of the current epoch is not an archive.
	if _, cur := getItems(t, h, "?epoch=2&archive=1"); cur.OK || cur.Reset == nil {
		t.Fatalf("archive of current epoch = %+v", cur)
	}
}

func TestChatJournalImportRouteIsAbsentWhenFlagIsOff(t *testing.T) {
	dir := t.TempDir()
	h := testChatJournalHandler(t, testRouter(t, journalExec()), nil)
	if code, _ := postImport(t, h, importBody(wireUser)); code != http.StatusNotFound {
		t.Fatalf("import with the journal off = %d, want 404", code)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("files appeared: %v", entries)
	}
}

func TestChatJournalImportRequiresTheGatewayToken(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandlerWithToken(t, testRouter(t, journalExec()), cj, "s3cret")
	if rec := doRequest(t, h, http.MethodPost, importPath, importBody(wireUser), nil); rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
		t.Fatalf("import without a token = %d", rec.Code)
	}
	rec := doRequest(t, h, http.MethodPost, importPath, importBody(wireUser), map[string]string{"Authorization": "Bearer s3cret"})
	if rec.Code != http.StatusOK {
		t.Fatalf("import with the token = %d %s", rec.Code, rec.Body.String())
	}
}

func TestChatJournalImportKeepsCompactAndDoneContext(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)
	compact := `{"id":"turn:T1:4","kind":"compact","text":null,"tool":null,"input":{"compact_trigger":"manual","pre_tokens":152000,"post_tokens":31000},"output":null,"is_error":null,"cost_usd":null,"input_tokens":null,"output_tokens":null}`
	oddCompact := `{"id":"turn:T1:5","kind":"compact","text":null,"tool":null,"input":{"compact_trigger":"later","pre_tokens":"x"},"output":null,"is_error":null,"cost_usd":null,"input_tokens":null,"output_tokens":null}`
	done := `{"id":"turn:T1:9","kind":"done","text":null,"tool":null,"input":{"context_tokens":31000,"context_window":200000,"_amadeusTurn":{"id":"T1","seq":9,"settled":true}},"output":null,"is_error":null,"cost_usd":0.5,"input_tokens":10,"output_tokens":20}`

	if code, out := postImport(t, h, importBody(wireUser, compact, oddCompact, done)); code != http.StatusOK || out["imported"] != true {
		t.Fatalf("import = %d %v", code, out)
	}
	_, items := getItems(t, h, "")
	if len(items.Rows) != 5 {
		t.Fatalf("rows = %d, want epoch + 4", len(items.Rows))
	}
	var c, odd, d chatjournal.ItemData
	_ = json.Unmarshal(items.Rows[2].Data, &c)
	_ = json.Unmarshal(items.Rows[3].Data, &odd)
	_ = json.Unmarshal(items.Rows[4].Data, &d)
	if c.Type != chatjournal.TypeCompact || c.CompactTrigger != "manual" || c.PreTokens != 152000 || c.PostTokens != 31000 {
		t.Fatalf("compact = %+v", c)
	}
	if odd.Type != chatjournal.TypeCompact || odd.CompactTrigger != "" || odd.PreTokens != 0 || odd.PostTokens != 0 {
		t.Fatalf("unreadable compact = %+v, want a bare marker", odd)
	}
	if d.Type != "done" || d.ContextTokens != 31000 || d.ContextWindow != 200000 {
		t.Fatalf("done = %+v", d)
	}
}

// H7.3a fix round 1, finding 4: a stored notice to the person (chat-core's
// user_notice: the message as text, {notice_id, title, at} as input) is
// imported as the live writer journals it: the notice line's type with the
// notice's fields. A time that is not one is left out.
func TestChatJournalImportKeepsUserNotices(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)
	notice := `{"id":"turn:T1:4","kind":"user_notice","text":"Derleme bitti","tool":null,"input":{"notice_id":"ntc_1","title":"Durum","at":"2026-12-09T10:00:00Z"},"output":null,"is_error":null,"cost_usd":null,"input_tokens":null,"output_tokens":null}`
	bare := `{"id":"turn:T1:5","kind":"user_notice","text":"Testler bitti","tool":null,"input":{"notice_id":"ntc_2","at":"dün"},"output":null,"is_error":null,"cost_usd":null,"input_tokens":null,"output_tokens":null}`
	if code, out := postImport(t, h, importBody(wireUser, notice, bare)); code != http.StatusOK || out["imported"] != true || out["skipped"] != float64(0) {
		t.Fatalf("import = %d %v", code, out)
	}
	_, items := getItems(t, h, "")
	if len(items.Rows) != 4 {
		t.Fatalf("rows = %d, want epoch + 3", len(items.Rows))
	}
	var n, b chatjournal.ItemData
	_ = json.Unmarshal(items.Rows[2].Data, &n)
	_ = json.Unmarshal(items.Rows[3].Data, &b)
	if n.Type != journalTypeNotice || n.Status != chatjournal.StatusCompleted || n.Text != "Derleme bitti" || n.NoticeID != "ntc_1" ||
		n.Title != "Durum" || n.At != "2026-12-09T10:00:00Z" || items.Rows[2].TurnID != "T1" {
		t.Fatalf("notice = %+v", n)
	}
	if b.Type != journalTypeNotice || b.Text != "Testler bitti" || b.NoticeID != "ntc_2" || b.Title != "" || b.At != "" {
		t.Fatalf("notice without a title or a time = %+v", b)
	}
}

// Fix round 3, finding 3: an imported notice goes through what the tool's
// does (tools.NoticeShownText): cleaned, masked, on one line, cut to 200 / 60
// runes. One with nothing left to show is skipped.
func TestChatJournalImportBoundsUserNotices(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)
	long := strings.Repeat("a", 300)
	longTitle := "durum token=SAHTE0000SAHTE0000 " + strings.Repeat("b", 80)
	raw := `{"id":"turn:T1:4","kind":"user_notice","text":"bir\nsatır password=hunter2x ` + long + `","tool":null,"input":{"notice_id":"ntc_1","title":"` + longTitle + `","at":"2026-12-09T10:00:00Z"},"output":null,"is_error":null,"cost_usd":null,"input_tokens":null,"output_tokens":null}`
	blank := `{"id":"turn:T1:5","kind":"user_notice","text":" \u001b[31m \n","tool":null,"input":{"notice_id":"ntc_2"},"output":null,"is_error":null,"cost_usd":null,"input_tokens":null,"output_tokens":null}`
	if code, out := postImport(t, h, importBody(wireUser, raw, blank)); code != http.StatusOK || out["imported"] != true || out["skipped"] != float64(1) {
		t.Fatalf("import = %d %v", code, out)
	}
	_, items := getItems(t, h, "")
	if len(items.Rows) != 3 {
		t.Fatalf("rows = %d, want epoch + user + one notice", len(items.Rows))
	}
	var n chatjournal.ItemData
	_ = json.Unmarshal(items.Rows[2].Data, &n)
	if n.Type != journalTypeNotice || n.NoticeID != "ntc_1" {
		t.Fatalf("notice = %+v", n)
	}
	if strings.Contains(n.Text+n.Title, "hunter2x") || strings.Contains(n.Text+n.Title, "SAHTE0000") || strings.Contains(n.Text, "\n") {
		t.Fatalf("notice not masked: %q / %q", n.Text, n.Title)
	}
	if !strings.HasPrefix(n.Text, "bir satır password=[gizlendi] aaa") || !strings.HasPrefix(n.Title, "durum token=[gizlendi] bbb") {
		t.Fatalf("notice %q / %q", n.Text, n.Title)
	}
	if c := utf8.RuneCountInString(n.Text); c != tools.NoticeMessageMaxChars {
		t.Fatalf("message %d runes", c)
	}
	if c := utf8.RuneCountInString(n.Title); c != tools.NoticeTitleMaxChars {
		t.Fatalf("title %d runes", c)
	}
}

// A stored mid-turn message (N41) is imported the way the live writer journals
// it: a user row of its turn, marked mid_turn with the client's id as input_id
// and no client_message_id, so a read sees it inside the turn, not opening one.
func TestChatJournalImportKeepsMidTurnMessagesInsideTheirTurn(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)

	wire := func(id, kind, text, input string) string {
		return `{"id":"` + id + `","kind":"` + kind + `","text":"` + text + `","tool":null,"input":` + input + `,"output":null,"is_error":null,"cost_usd":null,"input_tokens":null,"output_tokens":null}`
	}
	body := importBody(
		wire("m1", "user", "ilk iş", "null"),
		wire("turn:T1:2", "text", "önce", "null"),
		wire("q1", "user", "ek", `{"mid_turn":true}`),
		wire("turn:T1:4", "text", "sonra", "null"),
		wire("turn:T1:5", "done", "", "null"),
		wire("m2", "user", "ikinci iş", "null"),
		// Given before the turn streamed anything: the turn comes from the records after it.
		wire("q2", "user", "hemen ek", `{"mid_turn":true}`),
		wire("turn:T2:3", "text", "tamam", "null"),
		wire("turn:T2:4", "done", "", "null"),
	)
	if code, out := postImport(t, h, body); code != http.StatusOK || out["imported"] != true || out["tip"] != float64(9) {
		t.Fatalf("import = %d %v", code, out)
	}
	code, items := getItems(t, h, "")
	if code != http.StatusOK || !items.OK {
		t.Fatalf("items = %d %+v", code, items)
	}
	var order []string
	for _, r := range items.Rows[1:] {
		order = append(order, strings.TrimPrefix(r.ItemID, chatjournal.LegacyIDPrefix))
	}
	if got := strings.Join(order, ","); got != "m1,turn:T1:2,q1,turn:T1:4,turn:T1:5,m2,q2,turn:T2:3,turn:T2:4" {
		t.Fatalf("rows = %s", got)
	}
	type userRow struct {
		turn, client string
		data         chatjournal.UserMessageData
	}
	var users []userRow
	for _, r := range items.Rows {
		if r.Kind != chatjournal.KindUserMessage {
			continue
		}
		var d chatjournal.UserMessageData
		if err := json.Unmarshal(r.Data, &d); err != nil {
			t.Fatal(err)
		}
		users = append(users, userRow{r.TurnID, r.ClientMessageID, d})
	}
	if len(users) != 4 {
		t.Fatalf("user rows = %+v", users)
	}
	openers := 0
	for _, u := range users {
		if !u.data.MidTurn {
			openers++
		}
	}
	if openers != 2 {
		t.Fatalf("turn openers = %d, want 2: %+v", openers, users)
	}
	for i, want := range []userRow{
		{"", "m1", chatjournal.UserMessageData{Text: "ilk iş"}},
		{"T1", "", chatjournal.UserMessageData{Text: "ek", MidTurn: true, InputID: "q1"}},
		{"", "m2", chatjournal.UserMessageData{Text: "ikinci iş"}},
		{"T2", "", chatjournal.UserMessageData{Text: "hemen ek", MidTurn: true, InputID: "q2"}},
	} {
		got := users[i]
		if got.turn != want.turn || got.client != want.client || got.data.Text != want.data.Text ||
			got.data.MidTurn != want.data.MidTurn || got.data.InputID != want.data.InputID {
			t.Fatalf("user row %d = %+v, want %+v", i, got, want)
		}
	}

	// The same history again is answered, not applied: nothing doubles.
	if code, out := postImport(t, h, body); code != http.StatusOK || out["imported"] != false || out["reason"] != "already_imported" {
		t.Fatalf("second import = %d %v", code, out)
	}
	if _, again := getItems(t, h, ""); len(again.Rows) != len(items.Rows) {
		t.Fatalf("rows after the second import = %d, want %d", len(again.Rows), len(items.Rows))
	}
}
