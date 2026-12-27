package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"amadeus/internal/chatjournal"
	"amadeus/internal/httpapi"
)

const (
	secretText   = "SECRET-BODY-TEXT-MUST-NEVER-APPEAR"
	gatewayToken = "gw-token-xyz"
	backendToken = "be-token-xyz"
)

// backendFixture is the fake backend: sessions and their messages by id.
type backendFixture struct {
	sessions map[int][]map[string]any
}

func (f *backendFixture) handler() http.Handler {
	mux := http.NewServeMux()
	auth := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+backendToken {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			next(w, r)
		}
	}
	mux.HandleFunc("GET /chat/sessions", auth(func(w http.ResponseWriter, _ *http.Request) {
		var out []map[string]any
		for id := range f.sessions {
			out = append(out, map[string]any{"id": id, "title": secretText})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	mux.HandleFunc("GET /chat/sessions/{id}/messages", auth(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.Atoi(r.PathValue("id"))
		items, ok := f.sessions[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(items)
	}))
	return mux
}

func user(id string) map[string]any {
	return map[string]any{"id": id, "kind": "user", "text": secretText}
}
func item(tid string, seq int, kind string) map[string]any {
	return map[string]any{"id": fmt.Sprintf("turn:%s:%d", tid, seq), "kind": kind, "text": secretText}
}

// journalFixture is a real temporary journal behind the real read routes.
type journalFixture struct {
	t *testing.T
	j *chatjournal.Journal
}

func newJournal(t *testing.T) *journalFixture {
	t.Helper()
	j, err := chatjournal.Open(filepath.Join(t.TempDir(), "journal.db"), chatjournal.Options{})
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}
	t.Cleanup(func() { _ = j.Close(context.Background()) })
	return &journalFixture{t: t, j: j}
}

func (f *journalFixture) add(e chatjournal.Entry) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := f.j.AppendSync(ctx, e); err != nil {
		f.t.Fatalf("append %s: %v", e.Kind, err)
	}
}

// turn writes a user_message, one item per type and, when done, a terminal row.
func (f *journalFixture) turn(conv, tid, cmid string, types []string, done bool) {
	f.t.Helper()
	f.add(chatjournal.Entry{Session: conv, Kind: chatjournal.KindUserMessage, TurnID: tid, ClientMessageID: cmid,
		Data: chatjournal.UserMessageData{Text: secretText}})
	for i, typ := range types {
		f.add(chatjournal.Entry{Session: conv, Kind: chatjournal.KindItem, TurnID: tid, ItemID: fmt.Sprintf("turn:%s:%d", tid, i+1), Revision: 1,
			Data: chatjournal.ItemData{Type: typ, Text: secretText}})
	}
	if done {
		f.add(chatjournal.Entry{Session: conv, Kind: chatjournal.KindTerminal, TurnID: tid, Data: chatjournal.TerminalData{Reason: chatjournal.TermDone}})
	}
}

func (f *journalFixture) handler() http.Handler {
	routes := httpapi.NewChatJournalRoutes(httpapi.NewChatJournal(f.j))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+gatewayToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		routes.ServeHTTP(w, r)
	})
}

type outcome struct {
	code     int
	out, err string
}

// runTool runs the command against the fakes and fails the test if anything it
// printed contains body text, a token or a server address.
func runTool(t *testing.T, be *backendFixture, gateway http.Handler, extra ...string) outcome {
	t.Helper()
	bs := httptest.NewServer(be.handler())
	defer bs.Close()
	gs := httptest.NewServer(gateway)
	defer gs.Close()
	env := map[string]string{"AMADEUS_GATEWAY_TOKEN": gatewayToken, "AMADEUS_BACKEND_TOKEN": backendToken}
	var stdout, stderr bytes.Buffer
	args := append([]string{"-gateway", gs.URL, "-backend", bs.URL}, extra...)
	code := run(context.Background(), args, &stdout, &stderr, func(k string) string { return env[k] })
	res := outcome{code: code, out: stdout.String(), err: stderr.String()}
	for name, text := range map[string]string{"stdout": res.out, "stderr": res.err} {
		for _, banned := range []string{secretText, gatewayToken, backendToken, gs.URL, bs.URL} {
			if strings.Contains(text, banned) {
				t.Fatalf("%s leaks %q:\n%s", name, banned, text)
			}
		}
	}
	return res
}

func backendWith(id int, items ...map[string]any) *backendFixture {
	return &backendFixture{sessions: map[int][]map[string]any{id: items}}
}

func TestAllMatched(t *testing.T) {
	jf := newJournal(t)
	jf.turn("chat-7", "t1", "m1", []string{"text", "tool_call", "text"}, true)
	jf.turn("chat-7", "t2", "m2", []string{"text"}, true)
	be := backendWith(7,
		user("m1"), item("t1", 3, "text"), item("t1", 5, "tool"), item("t1", 9, "text"), item("t1", 10, "done"),
		user("m2"), item("t2", 2, "text"))
	res := runTool(t, be, jf.handler())
	if res.code != 0 {
		t.Fatalf("exit %d\n%s%s", res.code, res.out, res.err)
	}
	for _, want := range []string{"chat-7", "eşleşen=4", "önek=0", "yalnız-backend=0", "yalnız-defter=0", "sıra-farkı=0", "tur-öğe-farkı=0"} {
		if !strings.Contains(res.out, want) {
			t.Errorf("output lacks %q:\n%s", want, res.out)
		}
	}
}

// A message the model read mid-turn (N41) is journaled without a client id but
// with its input_id; it is the same unit as the backend's user item of that id.
func TestMidTurnMessageMatchesTheBackendItem(t *testing.T) {
	jf := newJournal(t)
	jf.add(chatjournal.Entry{Session: "chat-7", Kind: chatjournal.KindUserMessage, TurnID: "t1", ClientMessageID: "m1",
		Data: chatjournal.UserMessageData{Text: secretText}})
	jf.add(chatjournal.Entry{Session: "chat-7", Kind: chatjournal.KindItem, TurnID: "t1", ItemID: "turn:t1:1", Revision: 1,
		Data: chatjournal.ItemData{Type: "text", Text: secretText}})
	jf.add(chatjournal.Entry{Session: "chat-7", Kind: chatjournal.KindUserMessage, TurnID: "t1",
		Data: chatjournal.UserMessageData{Text: secretText, MidTurn: true, InputID: "q1"}})
	jf.add(chatjournal.Entry{Session: "chat-7", Kind: chatjournal.KindItem, TurnID: "t1", ItemID: "turn:t1:2", Revision: 1,
		Data: chatjournal.ItemData{Type: "text", Text: secretText}})
	jf.add(chatjournal.Entry{Session: "chat-7", Kind: chatjournal.KindTerminal, TurnID: "t1", Data: chatjournal.TerminalData{Reason: chatjournal.TermDone}})
	be := backendWith(7, user("m1"), item("t1", 1, "text"), user("q1"), item("t1", 3, "text"), item("t1", 4, "done"))
	res := runTool(t, be, jf.handler())
	if res.code != 0 {
		t.Fatalf("exit %d\n%s%s", res.code, res.out, res.err)
	}
	for _, want := range []string{"eşleşen=3", "yalnız-backend=0", "yalnız-defter=0", "sıra-farkı=0"} {
		if !strings.Contains(res.out, want) {
			t.Errorf("output lacks %q:\n%s", want, res.out)
		}
	}
}

func TestHistoryPrefixIsNotADifference(t *testing.T) {
	jf := newJournal(t)
	jf.turn("chat-7", "t2", "m2", []string{"text"}, true)
	// The first two items are from before the journal was switched on.
	be := backendWith(7, user("old-user"), item("t0", 1, "text"), user("m2"), item("t2", 2, "text"))
	res := runTool(t, be, jf.handler())
	if res.code != 0 {
		t.Fatalf("exit %d\n%s", res.code, res.out)
	}
	if !strings.Contains(res.out, "önek=2") || !strings.Contains(res.out, "eşleşen=2") {
		t.Errorf("prefix not separated:\n%s", res.out)
	}
}

func TestConversationNeverJournaledIsAllPrefix(t *testing.T) {
	jf := newJournal(t)
	res := runTool(t, backendWith(7, user("a"), item("t0", 1, "text")), jf.handler())
	if res.code != 0 || !strings.Contains(res.out, "önek=2") {
		t.Fatalf("exit %d\n%s", res.code, res.out)
	}
}

func TestBackendOnlyAfterJournalStartsIsADifference(t *testing.T) {
	jf := newJournal(t)
	jf.turn("chat-7", "t1", "m1", []string{"text"}, true)
	be := backendWith(7, user("m1"), item("t1", 2, "text"), user("m-lost"), item("t-lost", 4, "text"))
	res := runTool(t, be, jf.handler())
	if res.code != 1 {
		t.Fatalf("exit %d\n%s", res.code, res.out)
	}
	for _, want := range []string{"yalnız-backend=2", "u:m-lost", "t:t-lost"} {
		if !strings.Contains(res.out, want) {
			t.Errorf("output lacks %q:\n%s", want, res.out)
		}
	}
}

func TestJournalOnlyIsADifferenceButAnOpenTurnIsNot(t *testing.T) {
	be := backendWith(7, user("m1"), item("t1", 2, "text"))

	jf := newJournal(t)
	jf.turn("chat-7", "t1", "m1", []string{"text"}, true)
	jf.turn("chat-7", "t-extra", "m-extra", []string{"text"}, true)
	res := runTool(t, be, jf.handler())
	if res.code != 1 || !strings.Contains(res.out, "yalnız-defter=2") || !strings.Contains(res.out, "u:m-extra") {
		t.Fatalf("exit %d\n%s", res.code, res.out)
	}

	open := newJournal(t)
	open.turn("chat-7", "t1", "m1", []string{"text"}, true)
	open.turn("chat-7", "t-live", "m-live", []string{"text"}, false) // still streaming: the backend saves it at the end
	res = runTool(t, be, open.handler())
	if res.code != 0 || !strings.Contains(res.out, "açık-tur=2") || !strings.Contains(res.out, "yalnız-defter=0") {
		t.Fatalf("an open turn must not fail the check: exit %d\n%s", res.code, res.out)
	}
}

func TestOrderDifference(t *testing.T) {
	jf := newJournal(t)
	jf.turn("chat-7", "t1", "m1", []string{"text"}, true)
	jf.turn("chat-7", "t2", "m2", []string{"text"}, true)
	be := backendWith(7, user("m2"), item("t2", 2, "text"), user("m1"), item("t1", 2, "text"))
	res := runTool(t, be, jf.handler())
	if res.code != 1 || strings.Contains(res.out, "sıra-farkı=0") || !strings.Contains(res.out, "sıra-farkı=") {
		t.Fatalf("exit %d\n%s", res.code, res.out)
	}
}

func TestTurnItemCountDifference(t *testing.T) {
	jf := newJournal(t)
	jf.turn("chat-7", "t1", "m1", []string{"text", "tool_call", "text"}, true)
	res := runTool(t, backendWith(7, user("m1"), item("t1", 2, "text"), item("t1", 3, "tool")), jf.handler())
	if res.code != 1 || !strings.Contains(res.out, "tur-öğe-farkı=1") || !strings.Contains(res.out, "t1 backend=2 defter=3") {
		t.Fatalf("exit %d\n%s", res.code, res.out)
	}
}

func TestGapRowIsADifferenceAndTruncationOnlyReported(t *testing.T) {
	gap := newJournal(t)
	gap.turn("chat-7", "t1", "m1", []string{"text"}, true)
	gap.add(chatjournal.Entry{Session: "chat-7", Kind: chatjournal.KindGap, Data: map[string]any{"dropped": 3, "reason": "queue_full"}})
	gap.add(chatjournal.Entry{Session: "chat-7", Kind: chatjournal.KindItem, TurnID: "t1", ItemID: "turn:t1:1", Revision: 2,
		Data: chatjournal.ItemData{Type: "text", Truncated: true}})
	be := backendWith(7, user("m1"), item("t1", 2, "text"))
	res := runTool(t, be, gap.handler())
	if res.code != 1 || !strings.Contains(res.out, "gap=1") || !strings.Contains(res.out, "kesik=1") {
		t.Fatalf("exit %d\n%s", res.code, res.out)
	}

	trunc := newJournal(t)
	trunc.turn("chat-7", "t1", "m1", []string{"text"}, true)
	trunc.add(chatjournal.Entry{Session: "chat-7", Kind: chatjournal.KindItem, TurnID: "t1", ItemID: "turn:t1:1", Revision: 2,
		Data: chatjournal.ItemData{Type: "text", Truncated: true}})
	res = runTool(t, be, trunc.handler())
	if res.code != 0 || !strings.Contains(res.out, "kesik=1") {
		t.Fatalf("truncation alone must not fail: exit %d\n%s", res.code, res.out)
	}
}

func TestSessionFilterAndOnlyDiff(t *testing.T) {
	jf := newJournal(t)
	jf.turn("chat-7", "t1", "m1", []string{"text"}, true)
	jf.turn("chat-8", "t9", "m9", []string{"text"}, true)
	be := &backendFixture{sessions: map[int][]map[string]any{
		7: {user("m1"), item("t1", 2, "text")},
		8: {user("m9"), item("t9", 2, "text")},
		9: {user("zz"), item("tz", 1, "text")},
	}}
	res := runTool(t, be, jf.handler(), "-session", "7,8")
	if res.code != 0 || strings.Contains(res.out, "chat-9") || !strings.Contains(res.out, "sohbet=2") {
		t.Fatalf("exit %d\n%s", res.code, res.out)
	}
	res = runTool(t, be, jf.handler(), "-only-diff")
	if strings.Contains(res.out, "chat-7 ") || !strings.Contains(res.out, "sohbet=3") {
		t.Fatalf("-only-diff must hide matching conversations but keep totals:\n%s", res.out)
	}
}

func TestJournalRoutesMissingIsAnErrorNotADifference(t *testing.T) {
	res := runTool(t, backendWith(7, user("m1")), http.NotFoundHandler())
	if res.code != 2 || !strings.Contains(res.err, "chat-journal") {
		t.Fatalf("exit %d\nout=%s\nerr=%s", res.code, res.out, res.err)
	}
}

func TestMissingBackendTokenIsAnError(t *testing.T) {
	jf := newJournal(t)
	bs := httptest.NewServer(backendWith(7, user("m1")).handler())
	defer bs.Close()
	gs := httptest.NewServer(jf.handler())
	defer gs.Close()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"-gateway", gs.URL, "-backend", bs.URL}, &stdout, &stderr, func(string) string { return "" })
	if code != 2 {
		t.Fatalf("exit %d\n%s%s", code, stdout.String(), stderr.String())
	}
}

func TestPagedJournalIsReadInFull(t *testing.T) {
	jf := newJournal(t)
	var backend []map[string]any
	for i := 0; i < 30; i++ {
		tid := fmt.Sprintf("t%d", i)
		jf.turn("chat-7", tid, fmt.Sprintf("m%d", i), []string{"text"}, true)
		backend = append(backend, user(fmt.Sprintf("m%d", i)), item(tid, 2, "text"))
	}
	res := runTool(t, backendWith(7, backend...), jf.handler(), "-page", "7")
	if res.code != 0 || !strings.Contains(res.out, "eşleşen=60") {
		t.Fatalf("exit %d\n%s", res.code, res.out)
	}
}

// terminalTurn writes a turn whose items are given as ItemData and which ends with reason.
func (f *journalFixture) terminalTurn(conv, tid, cmid, reason string, items ...chatjournal.ItemData) {
	f.t.Helper()
	f.add(chatjournal.Entry{Session: conv, Kind: chatjournal.KindUserMessage, TurnID: tid, ClientMessageID: cmid,
		Data: chatjournal.UserMessageData{Text: secretText}})
	for i, d := range items {
		f.add(chatjournal.Entry{Session: conv, Kind: chatjournal.KindItem, TurnID: tid, ItemID: fmt.Sprintf("turn:%s:%d", tid, i+1), Revision: 1, Data: d})
	}
	f.add(chatjournal.Entry{Session: conv, Kind: chatjournal.KindTerminal, TurnID: tid, Data: chatjournal.TerminalData{Reason: reason}})
}

func approvalData(status string) chatjournal.ItemData {
	return chatjournal.ItemData{Type: chatjournal.TypeApproval, Status: status, ApprovalID: "a1"}
}

func errorData() chatjournal.ItemData {
	return chatjournal.ItemData{Type: chatjournal.TypeError, Status: chatjournal.StatusError, Message: secretText}
}

// The backend never stores approval cards (toWire drops them), so a journal-only
// approval is expected: counted and reported, not a difference.
func TestApprovalsAreReportedNotDifferences(t *testing.T) {
	jf := newJournal(t)
	jf.terminalTurn("chat-7", "t1", "m1", chatjournal.TermDone, approvalData(chatjournal.StatusDecided),
		chatjournal.ItemData{Type: "text", Text: secretText})
	res := runTool(t, backendWith(7, user("m1"), item("t1", 2, "text")), jf.handler())
	if res.code != 0 || !strings.Contains(res.out, "onay=1") || !strings.Contains(res.out, "onay-bekleyen=0") {
		t.Fatalf("exit %d\n%s", res.code, res.out)
	}
}

func TestPendingApprovalInFinishedTurnIsReported(t *testing.T) {
	jf := newJournal(t)
	jf.terminalTurn("chat-7", "t1", "m1", chatjournal.TermDone, approvalData(chatjournal.StatusPending),
		chatjournal.ItemData{Type: "text", Text: secretText})
	res := runTool(t, backendWith(7, user("m1"), item("t1", 2, "text")), jf.handler())
	if res.code != 0 || !strings.Contains(res.out, "onay=1") || !strings.Contains(res.out, "onay-bekleyen=1") {
		t.Fatalf("exit %d\n%s", res.code, res.out)
	}
}

func TestErrorCountMatchesAndMismatches(t *testing.T) {
	jf := newJournal(t)
	jf.terminalTurn("chat-7", "t1", "m1", chatjournal.TermError, errorData())
	res := runTool(t, backendWith(7, user("m1"), item("t1", 2, "error")), jf.handler())
	if res.code != 0 || !strings.Contains(res.out, "hata-farkı=0") {
		t.Fatalf("matching error: exit %d\n%s", res.code, res.out)
	}
	res = runTool(t, backendWith(7, user("m1"), item("t1", 2, "done")), jf.handler())
	if res.code != 1 || !strings.Contains(res.out, "hata-farkı=1") || !strings.Contains(res.out, "t1") {
		t.Fatalf("missing backend error: exit %d\n%s", res.code, res.out)
	}
}

// The app hides the gateway's "context canceled" after its own stop marker, so
// an error count that differs on a stopped turn is unclassified, not a difference.
func TestErrorMismatchOnStoppedTurnIsUnclassified(t *testing.T) {
	jf := newJournal(t)
	jf.terminalTurn("chat-7", "t1", "m1", chatjournal.TermStopped, chatjournal.ItemData{Type: "text", Text: secretText}, errorData())
	be := backendWith(7, user("m1"), item("t1", 2, "text"), map[string]any{"id": "rand-uuid", "kind": "stopped", "text": secretText})
	res := runTool(t, be, jf.handler())
	if res.code != 0 || !strings.Contains(res.out, "hata-belirsiz=1") || !strings.Contains(res.out, "hata-farkı=0") {
		t.Fatalf("exit %d\n%s", res.code, res.out)
	}
	if !strings.Contains(res.out, "durdurma=backend:1/defter:1") {
		t.Fatalf("stop counts missing:\n%s", res.out)
	}
}
