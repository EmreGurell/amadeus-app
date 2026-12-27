package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/chatjournal"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

// H3.1f-2: what the native main chat adds on top of H3.1f-1.

const nativeQuestionArgs = `{"questions":[{"question":"Hangi veritabanı?","header":"Veritabanı","multiSelect":false,` +
	`"options":[{"label":"Postgres","description":"sunucu"},{"label":"SQLite","description":"dosya"}]}]}`

// The model asks the person a question: the card the Claude main chat shows,
// answered at the same endpoint, the answer reaches the model as the call's
// result, and the question text is in no error or log.
func TestNativeChatAskUserQuestion(t *testing.T) {
	f := newNativeChatFixture(t)
	logs := captureLog(t)
	f.llm.queue(sseTools(llmCall{"call_q", "AskUserQuestion", nativeQuestionArgs}), sseText("Postgres ile ilerliyorum"))
	s := f.start(t, nil)
	events := s.expect(t, "session", "tool_use", "approval_request")
	session, asked := events[0], events[2]
	if asked.Kind != approvalKindQuestion || asked.Tool != "AskUserQuestion" || asked.CallID != "call_q" ||
		asked.SessionID != session.SessionID || !strings.Contains(string(asked.Input), "Hangi veritabanı?") {
		t.Fatalf("question %+v", asked.StreamEvent)
	}
	listing := f.do(t, http.MethodGet, "/v1/chat/turns", "")
	if !strings.Contains(listing.Body.String(), `"kinds":["question"]`) {
		t.Fatalf("turn listing %s", listing.Body.String())
	}
	// A decision is no answer, and a bad answer leaves the question waiting.
	if rec := f.do(t, http.MethodPost, "/v1/harness/approvals/"+asked.ApprovalID, `{"decision":"once"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("decision on a question: %d %s", rec.Code, rec.Body.String())
	}
	bad := f.do(t, http.MethodPost, "/v1/harness/approvals/"+asked.ApprovalID+"/answer", `{"answers":{"Başka soru?":"x"}}`)
	if bad.Code != http.StatusBadRequest || strings.Contains(bad.Body.String(), "Hangi veritabanı?") {
		t.Fatalf("bad answer: %d %s", bad.Code, bad.Body.String())
	}
	answer := f.do(t, http.MethodPost, "/v1/harness/approvals/"+asked.ApprovalID+"/answer", `{"answers":{"Hangi veritabanı?":"Postgres"}}`)
	if answer.Code != http.StatusOK {
		t.Fatalf("answer: %d %s", answer.Code, answer.Body.String())
	}
	events = s.expect(t, string(sessionlog.ApprovalDecided), "tool_result", "text", "done")
	if events[0].ApprovalID != asked.ApprovalID || events[0].Decision != questionAnswered || events[0].Answers["Hangi veritabanı?"] != "Postgres" {
		t.Fatalf("decided %+v", events[0].StreamEvent)
	}
	if events[1].CallID != "call_q" || events[1].IsError || !strings.Contains(events[1].Output, `"Hangi veritabanı?":"Postgres"`) {
		t.Fatalf("result %+v", events[1].StreamEvent)
	}
	s.rest(t)
	req := f.llm.request(t, 1)
	assertValidHistory(t, req)
	if last := req.Messages[len(req.Messages)-1]; last.Role != "tool" || last.ToolCallID != "call_q" || !strings.Contains(last.text(), "Postgres") {
		t.Fatalf("model read %+v", last)
	}
	// Answered once: a second answer finds nothing.
	if rec := f.do(t, http.MethodPost, "/v1/harness/approvals/"+asked.ApprovalID+"/answer", `{"dismissed":true}`); rec.Code != http.StatusNotFound {
		t.Fatalf("second answer: %d", rec.Code)
	}
	if strings.Contains(logs.String(), "Hangi veritabanı?") || strings.Contains(logs.String(), "Postgres") {
		t.Fatalf("the question or its answer reached the log: %s", logs.String())
	}
}

// A dismissed question is no error: the model reads that and goes on.
func TestNativeChatQuestionDismissed(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseTools(llmCall{"call_q", "AskUserQuestion", nativeQuestionArgs}), sseText("kendim seçtim"))
	s := f.start(t, nil)
	asked := s.expect(t, "session", "tool_use", "approval_request")[2]
	if rec := f.do(t, http.MethodPost, "/v1/harness/approvals/"+asked.ApprovalID+"/answer", `{"dismissed":true}`); rec.Code != http.StatusOK {
		t.Fatalf("dismiss: %d %s", rec.Code, rec.Body.String())
	}
	events := s.expect(t, string(sessionlog.ApprovalDecided), "tool_result", "text", "done")
	if events[0].Decision != questionDismissed || events[1].IsError {
		t.Fatalf("dismissed %+v / %+v", events[0].StreamEvent, events[1].StreamEvent)
	}
	s.rest(t)
}

// Stopped while the question waits: the card is withdrawn, a late answer
// finds nothing, the conversation is saved with the call closed and the next
// turn's history is valid.
func TestNativeChatQuestionWithdrawnOnStop(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseTools(llmCall{"call_q", "AskUserQuestion", nativeQuestionArgs}), sseText("tamam"))
	s := f.start(t, nil)
	events := s.expect(t, "session", "tool_use", "approval_request")
	session, asked := events[0], events[2]
	f.cancelTurn(t, s.turnID)
	rest := s.rest(t)
	withdrawn := false
	for _, ev := range rest {
		if ev.Type == string(sessionlog.ApprovalDecided) && ev.ApprovalID == asked.ApprovalID && ev.Decision == approvalCanceledDecision {
			withdrawn = true
		}
	}
	if !withdrawn {
		t.Fatalf("after stop: %s", turnEventTypes(rest))
	}
	assertStoppedLikeACLIChat(t, f, s.turnID, rest)
	if rec := f.do(t, http.MethodPost, "/v1/harness/approvals/"+asked.ApprovalID+"/answer", `{"answers":{"Hangi veritabanı?":"Postgres"}}`); rec.Code != http.StatusNotFound {
		t.Fatalf("late answer: %d %s", rec.Code, rec.Body.String())
	}
	if pending := f.deps.Broker.Pending(); len(pending) != 0 {
		t.Fatalf("still pending: %+v", pending)
	}
	s2 := f.start(t, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "devam"})
	s2.expect(t, "session", "text", "done")
	s2.rest(t)
	assertValidHistory(t, f.llm.request(t, 1))
}

// questionClosures: the decisions of every approval.decided event of id.
func questionClosures(events []turnregistry.Event, id string) []string {
	var out []string
	for _, ev := range events {
		if ev.Type == string(sessionlog.ApprovalDecided) && ev.ApprovalID == id {
			out = append(out, ev.Decision)
		}
	}
	return out
}

// An answer the broker took, then the turn stopped before the answer reached
// the model: the answer endpoint said 200 and the card closes once, as
// answered; the stopped turn's conversation stays valid (the call closed
// unanswered).
func TestNativeChatQuestionAnsweredThenStopped(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseTools(llmCall{"call_q", "AskUserQuestion", nativeQuestionArgs}), sseText("tamam"))
	s := f.start(t, nil)
	events := s.expect(t, "session", "tool_use", "approval_request")
	session, asked := events[0], events[2]
	cancelled := make(chan int, 1)
	hook := func() {
		code := 0
		if res, err := http.Post(f.server.URL+"/v1/chat/turns/"+s.turnID+"/cancel", "application/json", nil); err == nil {
			code = res.StatusCode
			res.Body.Close()
		}
		cancelled <- code
	}
	testHookQuestionReplied.Store(&hook)
	defer testHookQuestionReplied.Store(nil)
	answer := f.do(t, http.MethodPost, "/v1/harness/approvals/"+asked.ApprovalID+"/answer", `{"answers":{"Hangi veritabanı?":"Postgres"}}`)
	if answer.Code != http.StatusOK {
		t.Fatalf("answer: %d %s", answer.Code, answer.Body.String())
	}
	if code := <-cancelled; code != http.StatusNoContent {
		t.Fatalf("cancel: %d", code)
	}
	rest := s.rest(t)
	testHookQuestionReplied.Store(nil)
	if got := questionClosures(s.events, asked.ApprovalID); len(got) != 1 || got[0] != questionAnswered {
		t.Fatalf("closures %v in %s", got, turnEventTypes(rest))
	}
	assertStoppedLikeACLIChat(t, f, s.turnID, rest)
	if pending := f.deps.Broker.Pending(); len(pending) != 0 {
		t.Fatalf("still pending: %+v", pending)
	}
	s2 := f.start(t, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "devam"})
	s2.expect(t, "session", "text", "done")
	s2.rest(t)
	assertValidHistory(t, f.llm.request(t, 1))
}

// Stopped first, answered after: the answer is refused (404) and the card
// closes once, withdrawn.
func TestNativeChatQuestionStoppedThenAnswered(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseTools(llmCall{"call_q", "AskUserQuestion", nativeQuestionArgs}))
	s := f.start(t, nil)
	events := s.expect(t, "session", "tool_use", "approval_request")
	asked := events[2]
	f.cancelTurn(t, s.turnID)
	// The withdrawal is on the stream before the answer is sent.
	withdrawn := s.expect(t, string(sessionlog.ApprovalDecided))[0]
	if withdrawn.ApprovalID != asked.ApprovalID || withdrawn.Decision != approvalCanceledDecision {
		t.Fatalf("closure %+v", withdrawn.StreamEvent)
	}
	if rec := f.do(t, http.MethodPost, "/v1/harness/approvals/"+asked.ApprovalID+"/answer", `{"answers":{"Hangi veritabanı?":"Postgres"}}`); rec.Code != http.StatusNotFound {
		t.Fatalf("answer after stop: %d %s", rec.Code, rec.Body.String())
	}
	rest := s.rest(t)
	if got := questionClosures(s.events, asked.ApprovalID); len(got) != 1 {
		t.Fatalf("closures %v in %s", got, turnEventTypes(rest))
	}
	assertStoppedLikeACLIChat(t, f, s.turnID, append([]turnregistry.Event{withdrawn}, rest...))
}

// The answer of one chat's question does not reach another chat: an answer is
// addressed by the question's own id, which only its own turn's stream gave.
func TestNativeChatQuestionStaysWithItsTurn(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseTools(llmCall{"call_q", "AskUserQuestion", nativeQuestionArgs}))
	first := f.start(t, nil)
	asked := first.expect(t, "session", "tool_use", "approval_request")[2]
	f.llm.queue(sseText("ikinci sohbet"))
	second := f.start(t, map[string]any{"agent_id": "medea", "prompt": "başka"})
	second.expect(t, "session", "text", "done")
	second.rest(t)
	for _, ev := range second.events {
		if ev.ApprovalID == asked.ApprovalID {
			t.Fatalf("the other chat saw the question: %+v", ev.StreamEvent)
		}
	}
	f.cancelTurn(t, first.turnID)
	first.rest(t)
}

// GET /v1/chat/approval-mode, the sub-agent panel and the delivered seq find a
// native chat by the id its session event gave; an unknown id, or the id of
// one brand's chat looked up as another's record, finds nothing.
func TestNativeChatSessionLookups(t *testing.T) {
	f := newNativeChatFixture(t)
	cli, sessionID := f.firstTurn(t)

	rec := f.do(t, http.MethodGet, "/v1/chat/approval-mode?cli_session_id="+url.QueryEscape(cli), "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"session_id":"`+sessionID+`"`) {
		t.Fatalf("approval mode: %d %s", rec.Code, rec.Body.String())
	}
	for _, other := range []string{"11111111-2222-4333-8444-555555555555", sessionID, "../" + cli} {
		rec := f.do(t, http.MethodGet, "/v1/chat/approval-mode?cli_session_id="+url.QueryEscape(other), "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"session_id":""`) {
			t.Fatalf("%q: %d %s", other, rec.Code, rec.Body.String())
		}
	}

	meta, err := f.sessions.chatMetadataForCLI(cli)
	if err != nil || meta.ID != sessionID || meta.Brand != "openai-compat" || meta.Target != "agent:kirke" {
		t.Fatalf("metadata %+v %v", meta, err)
	}
	// The delivered seq is written on the native record itself.
	got, found, err := f.sessions.acknowledgeRoomDelivery(cli, "", 7, 9)
	if err != nil || !found || got != 7 {
		t.Fatalf("ack %d %v %v", got, found, err)
	}
	if !strings.Contains(recordFile(t, f, cli), `"room_delivered_seq":7`) {
		t.Fatalf("record %s", recordFile(t, f, cli))
	}
	if meta, _ := f.sessions.chatMetadataForCLI(cli); meta.RoomDeliveredSeq != 7 {
		t.Fatalf("seq %d", meta.RoomDeliveredSeq)
	}
	// The chat goes on from its own record after that (the seq is no change
	// of target, folder or account).
	f.llm.queue(sseText("devam"))
	s := f.start(t, map[string]any{"cli_session_id": cli, "prompt": "ikinci"})
	s.expect(t, "session", "text", "done")
	s.rest(t)

}

// The sub-agent panel of a native chat whose agent invited another one: found
// by the chat's cli_session_id, as a CLI chat's is; the ack records the
// delivered seq on the native record; another chat's id sees nothing of it.
func TestNativeChatSubagentPanel(t *testing.T) {
	f := newNativeChatFixture(t)
	cli, sessionID := f.firstTurn(t)
	otherCLI, _ := f.firstTurn(t)
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	dispatcher := NewRoomDispatcher(f.events, f.deps.Engine.Accounts)
	rooms := &RoomsDeps{Store: store, Dispatcher: dispatcher, Agents: f.deps.Engine.Agents}
	handler := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t),
		f.deps.Engine.Agents, rooms, testSkillsDeps(t), f.deps.Engine.Accounts, testAccountAuthDeps(t), f.deps,
		WithChatStreamSessions(f.sessions))
	invite := tools.NewInviteAgentWithBrands(store, dispatcher, f.deps.Engine.Agents, f.deps.Engine.Accounts,
		"kirke", sessionID, f.workDir, room.DefaultMaxTurns, room.DefaultMaxCostUSD, nil)
	if result := invite.Execute(context.Background(), mustJSON(map[string]string{"agent_id": "medea", "task": "Gözden geçir"})); result.IsError {
		t.Fatalf("InviteAgent: %s", result.Output)
	}
	panel := requestChatSubagents(t, handler, "/v1/chat/subagents?cli_session_id="+url.QueryEscape(cli))
	if panel.Room == nil || panel.RootAgentID != "kirke" || len(panel.Subagents) != 1 || panel.Subagents[0].AgentID != "medea" {
		t.Fatalf("panel %+v", panel)
	}
	if other := requestChatSubagents(t, handler, "/v1/chat/subagents?cli_session_id="+url.QueryEscape(otherCLI)); other.Room != nil || len(other.Subagents) != 0 {
		t.Fatalf("another chat's panel %+v", other)
	}
	if _, err := store.Post(context.Background(), panel.Room.ID, "medea", "bitti", nil); err != nil {
		t.Fatal(err)
	}
	ack := doRequest(t, handler, http.MethodPost, "/v1/chat/subagents/ack", fmt.Sprintf(`{"cli_session_id":%q,"seq":99}`, cli), nil)
	if ack.Code != http.StatusOK {
		t.Fatalf("ack: %d %s", ack.Code, ack.Body.String())
	}
	if meta, _ := f.sessions.chatMetadataForCLI(cli); meta.RoomDeliveredSeq == 0 {
		t.Fatalf("delivered seq not recorded: %+v", meta)
	}
	if after := requestChatSubagents(t, handler, "/v1/chat/subagents?cli_session_id="+url.QueryEscape(cli)); after.DeliveredSeq == 0 {
		t.Fatalf("panel after ack %+v", after)
	}
	unknown := doRequest(t, handler, http.MethodPost, "/v1/chat/subagents/ack", `{"cli_session_id":"11111111-2222-4333-8444-555555555555","seq":1}`, nil)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("ack of an unknown chat: %d %s", unknown.Code, unknown.Body.String())
	}
}

// A CLI chat's record is found as before, next to a native one, and its file
// is the same bytes after the lookups.
func TestNativeChatLookupsLeaveCLIChatsAlone(t *testing.T) {
	f := newNativeChatFixture(t)
	nativeCLI, nativeSession := f.firstTurn(t)
	body := chatStreamRequest{Brand: "claude", SessionID: "hb-1"}
	rec, err := f.sessions.acquire(body, nil)
	if err != nil {
		t.Fatal(err)
	}
	const claudeCLI = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	if err := f.sessions.bind(rec, claudeCLI, "acct"); err != nil {
		t.Fatal(err)
	}
	f.sessions.release(rec)
	before := chatRecordBytes(t, f.sessions, claudeCLI, "claude")

	meta, err := f.sessions.chatMetadataForCLI(claudeCLI)
	if err != nil || meta.ID != rec.ID || meta.Brand != "claude" {
		t.Fatalf("claude record %+v %v", meta, err)
	}
	if meta, err := f.sessions.chatMetadataForCLI(nativeCLI); err != nil || meta.ID != nativeSession {
		t.Fatalf("native record %+v %v", meta, err)
	}
	if after := chatRecordBytes(t, f.sessions, claudeCLI, "claude"); after != before {
		t.Fatalf("claude record changed:\n%s\n%s", before, after)
	}
	// One brand's id is not another brand's record.
	if _, exists, _ := f.sessions.readAliasLocked(chatAlias(nativeCLI, "claude")); exists {
		t.Fatal("native chat has a claude alias")
	}
}

func chatRecordBytes(t *testing.T, s *ChatStreamSessions, provider, brand string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(s.dir, chatAlias(provider, brand)+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The 409s of a native chat say in Turkish what happened.
func TestNativeChatConflictsAreWorded(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseTools(llmCall{"call_w", "Write", `{"path":"a.txt","content":"x"}`}), sseText("tamam"))
	s := f.start(t, nil)
	events := s.expect(t, "session", "tool_use", "approval_request")
	cli := events[0].CLISessionID
	busy := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"cli_session_id": cli, "prompt": "ikinci"}))
	if busy.Code != http.StatusConflict || !strings.Contains(busy.Body.String(), "bir tur zaten sürüyor") {
		t.Fatalf("busy: %d %s", busy.Code, busy.Body.String())
	}
	f.decide(t, events[2].ApprovalID, "once")
	s.rest(t)
	other := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"agent_id": "medea", "cli_session_id": cli}))
	if other.Code != http.StatusConflict || !strings.Contains(other.Body.String(), "başka bir ajanla başladı") {
		t.Fatalf("other agent: %d %s", other.Code, other.Body.String())
	}
	for name, rec := range map[string]string{"busy": busy.Body.String(), "other": other.Body.String()} {
		if strings.Contains(rec, errChatConflict.Error()) {
			t.Errorf("%s: the bridge's English text: %s", name, rec)
		}
	}
}

// The folder conflict needs a folder the chat may use: one inside the
// allowed roots that is not the chat's own.
func TestNativeChatOtherFolderIsWorded(t *testing.T) {
	f := newNativeChatFixture(t)
	cli, _ := f.firstTurn(t)
	account, ok := f.deps.Engine.Accounts.Resolve("oc-1")
	if !ok {
		t.Fatal("no account")
	}
	_, err := f.sessions.acquireNative(chatStreamRequest{AgentID: "kirke", Brand: "openai-compat", CLISessionID: cli,
		WorkDir: t.TempDir()}, nil, fixedNativeAccount(account))
	if !errors.Is(err, errChatConflict) || !strings.Contains(err.Error(), "klasör değiştiği için") {
		t.Fatalf("err %v", err)
	}
}

// The attachment capabilities of a native agent whose provider has no model
// list (and no media store): text (H3.6a), image off with the reason
// (H3.6b), no PDF, and no error. A brand target of such a provider still has
// no main chat. TestNativeChatImageCapabilities covers the rest.
func TestNativeChatAttachmentCapabilities(t *testing.T) {
	f := newNativeChatFixture(t)
	rec := f.do(t, http.MethodGet, "/v1/chat/attachment-capabilities?agent_id=kirke", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("native agent: %d %s", rec.Code, rec.Body.String())
	}
	var got chatAttachmentCapabilities
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Brand != "openai-compat" || got.Image || got.PDF || !got.Text || got.Model != "vendor/m" ||
		got.Reason != nativeChatAttachmentReason(nativeImageListUnreadableNote, false, true) {
		t.Fatalf("capabilities %+v", got)
	}
	if rec := f.do(t, http.MethodGet, "/v1/chat/attachment-capabilities?agent_id=kirke&brand=claude", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("mismatched brand: %d %s", rec.Code, rec.Body.String())
	}
}

// The error that ends a native turn is marked terminal, as a CLI turn's is
// (the mobile client ends the turn on it); the turn limit's error, which a
// done follows, is not.
func TestNativeChatLastErrorIsTerminal(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(llmStatus(http.StatusBadRequest, `{"error":{"message":"bozuk istek"}}`))
	s := f.start(t, nil)
	s.expect(t, "session")
	errs := eventsOfTypeTurn(s.rest(t), "error")
	if len(errs) != 1 || !errs[0].Terminal {
		t.Fatalf("provider error %+v", errs)
	}

	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "kisa", Name: "Kısa", Brand: "openai-compat", Engine: agents.EngineNative,
		AccountID: "oc-1", Model: "vendor/m", MaxTurns: 1}); err != nil {
		t.Fatal(err)
	}
	f.llm.queue(sseTools(llmCall{"call_g", "Glob", `{"pattern":"*"}`}))
	limited := f.start(t, map[string]any{"agent_id": "kisa"})
	limited.expect(t, "session", "tool_use")
	rest := limited.rest(t)
	if got := turnEventTypes(rest); !strings.HasSuffix(got, "tool_result,error,done") {
		t.Fatalf("turn limit: %s", got)
	}
	if limitErr := eventsOfTypeTurn(rest, "error"); len(limitErr) != 1 || limitErr[0].Terminal || !strings.Contains(limitErr[0].Message, "tur sınırına ulaşıldı") {
		t.Fatalf("turn limit error %+v", limitErr)
	}
}

// provider_retry: what the failed attempt streamed is taken back from the
// journal, so a reloaded chat shows the answer once.
func TestJournalDropsAFailedAttempt(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	deps := chatStreamDeps{journal: cj}
	turn := deps.beginJournal(chatStreamRequest{ConversationID: "c1", Prompt: "say"}, "turn-1")
	for _, ev := range []router.StreamEvent{
		{Type: "thinking", Delta: "düşünüyorum"},
		{Type: "text", Delta: "1, 2"},
		{Type: "provider_retry", Attempt: 2, MaxAttempts: 5},
		{Type: "text", Delta: "1, 2, 3"},
		{Type: "done"},
	} {
		turn.Event(ev)
	}
	turn.Finish(context.Background(), nil)
	flushJournal(t, cj)
	h := testChatJournalHandler(t, testRouter(t, &fakeExecutor{}), cj)
	_, items := getItems(t, h, "")
	shown := []string{}
	for id, d := range lastItem(items.Rows) {
		if d.Status == chatjournal.StatusCanceled {
			if d.Text != "" {
				t.Fatalf("%s canceled with text %q", id, d.Text)
			}
			continue
		}
		shown = append(shown, d.Type+":"+d.Text)
	}
	if strings.Join(shown, "|") != "text:1, 2, 3" {
		t.Fatalf("journal shows %q", shown)
	}
}

// A native turn whose request fails mid-stream and is sent again: the stream
// carries provider_retry between the attempts, the conversation keeps only the
// answer that completed.
func TestNativeChatRetryKeepsOneAnswer(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(func(w http.ResponseWriter) {
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "yarım"}}}})
		fmt.Fprintf(w, "data: %s\n\n", chunk)
		fmt.Fprint(w, `data: {"error":{"message":"geçici aksaklık","code":503}}`+"\n\n")
	}, sseText("tam yanıt"))
	start := time.Now()
	s := f.start(t, nil)
	session := s.expect(t, "session", "text", "provider_retry", "text", "done")[0]
	s.rest(t)
	if time.Since(start) > 15*time.Second {
		t.Fatal("retry took too long")
	}
	saved := f.conversation(t, session.SessionID)
	if len(saved) != 2 || saved[1].Content != "tam yanıt" {
		t.Fatalf("saved %+v", saved)
	}
}
