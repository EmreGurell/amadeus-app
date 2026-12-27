package httpapi

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/chatjournal"
	"amadeus/internal/router"
)

func testChatJournalHandler(t *testing.T, r *router.Router, cj *ChatJournal) http.Handler {
	t.Helper()
	return testChatJournalHandlerWithToken(t, r, cj, "")
}

func testChatJournalHandlerWithToken(t *testing.T, r *router.Router, cj *ChatJournal, token string) http.Handler {
	t.Helper()
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	t.Cleanup(func() { _ = f.events.Close() })
	sessions, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatalf("NewChatStreamSessions: %v", err)
	}
	return NewHandler(r, testVaultStore(t), token, testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), f.deps,
		WithChatStreamSessions(sessions), WithAttachmentStore(nil), WithChatJournal(cj))
}

func openTestChatJournal(t *testing.T, opts chatjournal.Options) (*ChatJournal, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "chat-journal.db")
	j, err := chatjournal.Open(path, opts)
	if err != nil {
		t.Fatalf("chatjournal.Open: %v", err)
	}
	t.Cleanup(func() { _ = j.Close(context.Background()) })
	return NewChatJournal(j), path
}

func flushJournal(t *testing.T, cj *ChatJournal) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := cj.J.Flush(ctx); err != nil {
		t.Fatalf("flush: %v", err)
	}
}

type journalItemsResponse struct {
	OK      bool               `json:"ok"`
	Epoch   int64              `json:"epoch"`
	Rows    []chatjournal.Row  `json:"rows"`
	HasMore bool               `json:"has_more"`
	LastSeq int64              `json:"last_seq"`
	Next    journalCursor      `json:"next"`
	Reset   *chatjournal.Reset `json:"reset"`
}

func getItems(t *testing.T, h http.Handler, query string) (int, journalItemsResponse) {
	t.Helper()
	rec := doRequest(t, h, http.MethodGet, "/v1/chat/conversations/c1/items"+query, "", nil)
	var out journalItemsResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %q: %v", rec.Body.String(), err)
		}
	}
	return rec.Code, out
}

func lastItem(rows []chatjournal.Row) map[string]chatjournal.ItemData {
	out := map[string]chatjournal.ItemData{}
	for _, r := range rows {
		if r.Kind == chatjournal.KindItem {
			var d chatjournal.ItemData
			_ = json.Unmarshal(r.Data, &d)
			out[r.ItemID] = d
		}
	}
	return out
}

func kinds(rows []chatjournal.Row) []string {
	var k []string
	for _, r := range rows {
		k = append(k, r.Kind)
	}
	return k
}

const journalTurnBody = `{"brand":"claude","prompt":"hello journal","conversation_id":"c1","client_message_id":"m1"}`

func journalExec() *fakeStreamExecutor {
	return &fakeStreamExecutor{
		events: []router.StreamEvent{
			{Type: "text", Delta: "Hel"}, {Type: "text", Delta: "lo "}, {Type: "text", Delta: "there"},
			{Type: "tool_use", Tool: "Bash", CallID: "call-1", Input: json.RawMessage(`{"command":"ls"}`)},
			{Type: "tool_result", Tool: "Bash", CallID: "call-1", Output: "a.txt"},
			{Type: "done", CLISessionID: "cli-1", InputTokens: 7, OutputTokens: 9, ContextTokens: 4000, ContextWindow: 200000},
		},
		result: router.Result{ExitCode: 0},
	}
}

// With no journal configured (the default) a request that carries the new
// fields behaves exactly like one without, the journal routes do not exist and
// nothing is created on disk.
func TestChatJournalOffChangesNothing(t *testing.T) {
	dir := t.TempDir()
	h := testChatJournalHandler(t, testRouter(t, journalExec()), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", journalTurnBody, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", rec.Code, rec.Body.String())
	}
	events := decodeNDJSON(t, rec.Body.Bytes())
	if len(events) != 6 || events[5].Type != "done" {
		t.Fatalf("events changed with the journal off: %+v", events)
	}
	for _, p := range []string{"items", "events"} {
		if got := doRequest(t, h, http.MethodGet, "/v1/chat/conversations/c1/"+p, "", nil).Code; got != http.StatusNotFound {
			t.Fatalf("GET %s with the journal off = %d, want 404", p, got)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("files appeared on disk: %v", entries)
	}
}

// The journal holds transcripts: its routes sit behind the gateway's bearer auth like every other route.
func TestChatJournalRoutesRequireTheGatewayToken(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandlerWithToken(t, testRouter(t, journalExec()), cj, "s3cret")
	for _, p := range []string{"items", "events"} {
		if rec := doRequest(t, h, http.MethodGet, "/v1/chat/conversations/c1/"+p, "", nil); rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
			t.Fatalf("%s without a token = %d", p, rec.Code)
		}
	}
	rec := doRequest(t, h, http.MethodGet, "/v1/chat/conversations/c1/items", "", map[string]string{"Authorization": "Bearer s3cret"})
	if rec.Code != http.StatusOK {
		t.Fatalf("items with the token = %d %s", rec.Code, rec.Body.String())
	}
}

func TestChatJournalRecordsTurnAsShadow(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)

	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", journalTurnBody, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", rec.Code, rec.Body.String())
	}
	// the live stream is untouched by the journal
	if events := decodeNDJSON(t, rec.Body.Bytes()); len(events) != 6 {
		t.Fatalf("stream events = %d, want 6", len(events))
	}
	flushJournal(t, cj)

	code, resp := getItems(t, h, "")
	if code != http.StatusOK || !resp.OK || resp.Epoch != 1 {
		t.Fatalf("items = %d %+v", code, resp)
	}
	if got := strings.Join(kinds(resp.Rows), ","); got != "epoch,user_message,item,item,terminal" {
		t.Fatalf("row kinds = %s", got)
	}
	um := resp.Rows[1]
	var u chatjournal.UserMessageData
	_ = json.Unmarshal(um.Data, &u)
	if um.ClientMessageID != "m1" || u.Text != "hello journal" || um.TurnID == "" {
		t.Fatalf("user_message = %+v / %+v", um, u)
	}
	items := lastItem(resp.Rows)
	var text, tool *chatjournal.ItemData
	for id, d := range items {
		d := d
		switch d.Type {
		case chatjournal.TypeText:
			text = &d
		case chatjournal.TypeToolCall:
			tool = &d
		}
		if !strings.HasPrefix(id, "turn:"+um.TurnID+":") {
			t.Fatalf("item id %q does not follow turn:<turnID>:<seq>", id)
		}
	}
	if text == nil || text.Text != "Hello there" {
		t.Fatalf("token deltas must collapse into one snapshot, got %+v", text)
	}
	if tool == nil || tool.Status != chatjournal.StatusCompleted || tool.Output != "a.txt" || string(tool.Input) != `{"command":"ls"}` {
		t.Fatalf("tool call snapshot = %+v", tool)
	}
	term := resp.Rows[len(resp.Rows)-1]
	var td chatjournal.TerminalData
	_ = json.Unmarshal(term.Data, &td)
	if td.Reason != chatjournal.TermDone || td.InputTokens != 7 || td.OutputTokens != 9 || td.ContextTokens != 4000 || td.ContextWindow != 200000 || term.TurnID != um.TurnID {
		t.Fatalf("terminal = %+v / %+v", term, td)
	}
}

func TestChatJournalErrorTurnEndsInErrorTerminal(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	exec := &fakeStreamExecutor{events: []router.StreamEvent{{Type: "text", Delta: "partial"}}, err: errChatStreamFakeExec}
	h := testChatJournalHandler(t, testRouter(t, exec), cj)
	doRequest(t, h, http.MethodPost, "/v1/chat/stream", journalTurnBody, nil)
	flushJournal(t, cj)
	_, resp := getItems(t, h, "")
	last := resp.Rows[len(resp.Rows)-1]
	var td chatjournal.TerminalData
	_ = json.Unmarshal(last.Data, &td)
	if last.Kind != chatjournal.KindTerminal || td.Reason != chatjournal.TermError {
		t.Fatalf("last row = %+v / %+v, want terminal error", last, td)
	}
}

func TestChatJournalRequestWithoutConversationIDWritesNothing(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)
	// an old client, and a malformed id: both stream normally and journal nothing
	for _, body := range []string{`{"brand":"claude","prompt":"hi"}`, `{"brand":"claude","prompt":"hi","conversation_id":"../x y"}`} {
		rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", body, nil)
		if rec.Code != http.StatusOK || len(decodeNDJSON(t, rec.Body.Bytes())) != 6 {
			t.Fatalf("legacy request broke: %d %s", rec.Code, rec.Body.String())
		}
	}
	flushJournal(t, cj)
	if s := cj.J.Stats(); s.Enqueued != 0 || s.Written != 0 {
		t.Fatalf("journal saw legacy requests: %+v", s)
	}
}

func TestChatJournalDuplicateClientMessageIDIsNotWrittenTwice(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)
	for i := 0; i < 2; i++ {
		rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", journalTurnBody, nil)
		// the retried send is still answered: the journal is a shadow
		if rec.Code != http.StatusOK || len(decodeNDJSON(t, rec.Body.Bytes())) != 6 {
			t.Fatalf("send %d: %d %s", i, rec.Code, rec.Body.String())
		}
	}
	flushJournal(t, cj)
	_, resp := getItems(t, h, "")
	users, terms := 0, 0
	for _, r := range resp.Rows {
		switch r.Kind {
		case chatjournal.KindUserMessage:
			users++
		case chatjournal.KindTerminal:
			terms++
		}
	}
	if users != 1 || terms != 1 {
		t.Fatalf("user_message=%d terminal=%d, want 1 and 1 (kinds: %v)", users, terms, kinds(resp.Rows))
	}
	if s := cj.J.Stats(); s.Duplicates != 1 || s.DuplicateMuted == 0 {
		t.Fatalf("stats = %+v", s)
	}
}

// A journal that cannot append must not touch the turn.
func TestChatJournalAppendFailureDoesNotKillTheTurn(t *testing.T) {
	t.Run("closed journal", func(t *testing.T) {
		cj, _ := openTestChatJournal(t, chatjournal.Options{})
		if err := cj.J.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)
		rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", journalTurnBody, nil)
		if rec.Code != http.StatusOK || len(decodeNDJSON(t, rec.Body.Bytes())) != 6 {
			t.Fatalf("turn died with the journal closed: %d %s", rec.Code, rec.Body.String())
		}
		if cj.AppendErrors() == 0 {
			t.Fatal("append errors were not counted")
		}
	})
	t.Run("failing disk writes", func(t *testing.T) {
		cj, path := openTestChatJournal(t, chatjournal.Options{})
		raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		if _, err := raw.Exec(`ALTER TABLE journal_rows RENAME TO journal_rows_gone`); err != nil {
			t.Fatal(err)
		}
		h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)
		rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", journalTurnBody, nil)
		if rec.Code != http.StatusOK || len(decodeNDJSON(t, rec.Body.Bytes())) != 6 {
			t.Fatalf("turn died when the journal writes failed: %d %s", rec.Code, rec.Body.String())
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = cj.J.Flush(ctx)
		if cj.J.Stats().WriteErrors == 0 {
			t.Fatal("write errors were not counted")
		}
	})
}

func TestChatJournalItemsCursorAndResets(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)
	doRequest(t, h, http.MethodPost, "/v1/chat/stream", journalTurnBody, nil)
	flushJournal(t, cj)

	code, page := getItems(t, h, "?limit=2")
	if code != 200 || !page.OK || len(page.Rows) != 2 || !page.HasMore || page.Next.Seq != 2 {
		t.Fatalf("first page = %d %+v", code, page)
	}
	code, rest := getItems(t, h, "?epoch=1&after_seq=2&limit=100")
	if code != 200 || !rest.OK || len(rest.Rows) != 3 || rest.HasMore || rest.Rows[0].Seq != 3 {
		t.Fatalf("second page = %d %+v", code, rest)
	}
	for _, c := range []struct{ q, reason string }{
		{"?epoch=1&after_seq=99", chatjournal.ResetCursorAhead},
		{"?epoch=7&after_seq=0", chatjournal.ResetEpochMismatch},
	} {
		code, r := getItems(t, h, c.q)
		if code != 200 || r.OK || r.Reset == nil || r.Reset.Reason != c.reason || len(r.Rows) != 0 {
			t.Fatalf("%s = %d %+v reset=%+v", c.q, code, r, r.Reset)
		}
	}
	for _, q := range []string{"?after_seq=2", "?epoch=x", "?epoch=1&after_seq=-1", "?limit=0"} {
		if code, _ := getItems(t, h, q); code != http.StatusBadRequest {
			t.Fatalf("%s = %d, want 400", q, code)
		}
	}
	if rec := doRequest(t, h, http.MethodGet, "/v1/chat/conversations/bad%20id/items", "", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad id = %d", rec.Code)
	}
	if rec := doRequest(t, h, http.MethodPost, "/v1/chat/conversations/c1/items", "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST items = %d", rec.Code)
	}
}

// ndjsonReader pumps lines from a streaming response into a channel.
func ndjsonLines(t *testing.T, url string) (<-chan map[string]any, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	out := make(chan map[string]any, 256)
	go func() {
		defer close(out)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				out <- m
			}
		}
	}()
	return out, cancel
}

func nextLine(t *testing.T, ch <-chan map[string]any) map[string]any {
	t.Helper()
	select {
	case m, ok := <-ch:
		if !ok {
			t.Fatal("stream closed")
		}
		return m
	case <-time.After(5 * time.Second):
		t.Fatal("no line within 5s")
	}
	return nil
}

func TestChatJournalEventsReplayThenLiveWithSameCursor(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)
	srv := httptest.NewServer(h)
	defer srv.Close()

	post := func(body string) {
		resp, err := http.Post(srv.URL+"/v1/chat/stream", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = bufio.NewReader(resp.Body).WriteTo(discard{})
		resp.Body.Close()
	}
	post(journalTurnBody)
	flushJournal(t, cj)

	// history first (5 rows), from the start
	lines, stop := ndjsonLines(t, srv.URL+"/v1/chat/conversations/c1/events")
	defer stop()
	var lastSeq float64
	for i := 0; i < 5; i++ {
		m := nextLine(t, lines)
		if m["seq"].(float64) != float64(i+1) {
			t.Fatalf("history line %d has seq %v", i, m["seq"])
		}
		lastSeq = m["seq"].(float64)
	}
	// then live: a second turn arrives on the open stream
	post(`{"brand":"claude","prompt":"second","conversation_id":"c1","client_message_id":"m2"}`)
	var gotKinds []string
	for {
		m := nextLine(t, lines)
		if m["seq"].(float64) <= lastSeq {
			t.Fatalf("live line repeated seq %v", m["seq"])
		}
		lastSeq = m["seq"].(float64)
		gotKinds = append(gotKinds, m["kind"].(string))
		if m["kind"] == chatjournal.KindTerminal {
			break
		}
	}
	if gotKinds[0] != chatjournal.KindUserMessage {
		t.Fatalf("live rows = %v", gotKinds)
	}

	// resuming with the cursor yields only what is newer, nothing replayed
	resume, stop2 := ndjsonLines(t, srv.URL+"/v1/chat/conversations/c1/events?epoch=1&after=5")
	defer stop2()
	if m := nextLine(t, resume); m["seq"].(float64) != 6 {
		t.Fatalf("resume from after=5 started at seq %v", m["seq"])
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

func TestChatJournalEventsBadCursorGetsResetLineAndCloses(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	h := testChatJournalHandler(t, testRouter(t, journalExec()), cj)
	srv := httptest.NewServer(h)
	defer srv.Close()
	if resp, err := http.Post(srv.URL+"/v1/chat/stream", "application/json", strings.NewReader(journalTurnBody)); err == nil {
		_, _ = bufio.NewReader(resp.Body).WriteTo(discard{})
		resp.Body.Close()
	}
	flushJournal(t, cj)

	for _, c := range []struct{ q, reason string }{
		{"?epoch=1&after=500", chatjournal.ResetCursorAhead},
		{"?epoch=3&after=0", chatjournal.ResetEpochMismatch},
	} {
		lines, stop := ndjsonLines(t, srv.URL+"/v1/chat/conversations/c1/events"+c.q)
		m := nextLine(t, lines)
		reset, _ := m["reset"].(map[string]any)
		if m["kind"] != "reset" || reset["reason"] != c.reason {
			t.Fatalf("%s: first line = %v", c.q, m)
		}
		if _, ok := <-lines; ok {
			t.Fatalf("%s: stream continued after a reset (partial replay)", c.q)
		}
		stop()
	}
}

func TestChatJournalRecordsCompactItem(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	exec := &fakeStreamExecutor{
		events: []router.StreamEvent{
			{Type: "text", Delta: "before"},
			{Type: "compact", CompactTrigger: "auto", PreTokens: 152000, PostTokens: 31000},
			{Type: "compact"},
			{Type: "done", ContextTokens: 31000, ContextWindow: 200000},
		},
		result: router.Result{ExitCode: 0},
	}
	h := testChatJournalHandler(t, testRouter(t, exec), cj)
	doRequest(t, h, http.MethodPost, "/v1/chat/stream", journalTurnBody, nil)
	flushJournal(t, cj)

	_, resp := getItems(t, h, "")
	var compacts []chatjournal.Row
	for _, r := range resp.Rows {
		var d chatjournal.ItemData
		if r.Kind == chatjournal.KindItem && json.Unmarshal(r.Data, &d) == nil && d.Type == chatjournal.TypeCompact {
			compacts = append(compacts, r)
		}
	}
	if len(compacts) != 2 || compacts[0].ItemID == compacts[1].ItemID {
		t.Fatalf("compact rows = %+v, want two distinct items", compacts)
	}
	var full chatjournal.ItemData
	_ = json.Unmarshal(compacts[0].Data, &full)
	if full.CompactTrigger != "auto" || full.PreTokens != 152000 || full.PostTokens != 31000 || full.Status != chatjournal.StatusCompleted {
		t.Fatalf("compact item = %+v", full)
	}
	if string(compacts[1].Data) != `{"type":"compact","status":"completed"}` {
		t.Fatalf("bare compact row = %s, want no unreported fields", compacts[1].Data)
	}
	if last := resp.Rows[len(resp.Rows)-1]; last.Kind != chatjournal.KindTerminal {
		t.Fatalf("last row = %+v, want the terminal after the compact items", last)
	}
}

// H5.1f fix 1: the model entering plan mode (the plan_mode event) is kept as
// the notice line a reloaded chat shows, with the model's reason; one without
// a reason says it all the same.
func TestJournalKeepsThePlanModeEntry(t *testing.T) {
	for _, tc := range []struct{ reason, want string }{
		{"çok dosyalı değişiklik", "Model plan moduna geçti: çok dosyalı değişiklik"},
		{"", "Model plan moduna geçti."},
	} {
		cj, _ := openTestChatJournal(t, chatjournal.Options{})
		deps := chatStreamDeps{journal: cj}
		turn := deps.beginJournal(chatStreamRequest{ConversationID: "c1", Prompt: "planla"}, "turn-1")
		on := true
		for _, ev := range []router.StreamEvent{
			{Type: "tool_use", Tool: "EnterPlanMode", CallID: "c_in", Input: json.RawMessage(`{}`)},
			{Type: chatEventPlanMode, PlanMode: &on, PlanSource: chatPlanSourceModel, Message: tc.reason},
			{Type: "tool_result", Tool: "EnterPlanMode", CallID: "c_in", Output: "Plan moduna geçildi."},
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
		if len(notices) != 1 || notices[0] != tc.want {
			t.Fatalf("reason %q: notices %q", tc.reason, notices)
		}
	}
}
