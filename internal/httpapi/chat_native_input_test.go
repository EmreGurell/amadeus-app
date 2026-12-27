package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/chatjournal"
	"amadeus/internal/harness"
	"amadeus/internal/turnregistry"
)

// H3.6c (B): a native main chat turn takes messages while it runs, through
// POST /v1/chat/turns/{id}/input, at the loop's boundaries.

// llmGate holds one provider reply until the test opens it: entered says the
// request is in flight (the turn is waiting on the provider).
type llmGate struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newLLMGate(t *testing.T) *llmGate {
	g := &llmGate{entered: make(chan struct{}, 1), release: make(chan struct{})}
	t.Cleanup(g.open)
	return g
}

func (g *llmGate) open() { g.once.Do(func() { close(g.release) }) }

func (g *llmGate) reply(next func(http.ResponseWriter)) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		g.entered <- struct{}{}
		<-g.release
		next(w)
	}
}

func (g *llmGate) wait(t *testing.T) {
	t.Helper()
	select {
	case <-g.entered:
	case <-time.After(15 * time.Second):
		t.Fatal("the provider request never came")
	}
}

func (f *nativeChatFixture) give(t *testing.T, turnID, id, prompt string) inputAnswer {
	t.Helper()
	return postInput(t, f.server.URL, turnID, fmt.Sprintf(`{"client_message_id":%q,"prompt":%q}`, id, prompt))
}

func accepted(a inputAnswer, id string) bool {
	return a.status == http.StatusAccepted && a.body["status"] == "accepted" && a.body["input_id"] == id
}

func refused(a inputAnswer, reason string) bool {
	return a.status == http.StatusConflict && a.body["status"] == "refused" && a.body["reason"] == reason
}

// userMessageRows are the journal's user rows of conversation c1, in order.
func userMessageRows(t *testing.T, f *nativeChatFixture, cj *ChatJournal) []chatjournal.UserMessageData {
	t.Helper()
	flushJournal(t, cj)
	rec := f.do(t, http.MethodGet, "/v1/chat/conversations/c1/items", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("journal: %d %s", rec.Code, rec.Body.String())
	}
	var items journalItemsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatal(err)
	}
	var out []chatjournal.UserMessageData
	for _, r := range items.Rows {
		if r.Kind == chatjournal.KindUserMessage {
			out = append(out, decodeRow[chatjournal.UserMessageData](t, r))
		}
	}
	return out
}

func userMessageEvents(events []turnregistry.Event) []turnregistry.Event {
	return eventsOfTypeTurn(events, "user_message")
}

// (1) A message joins at the tool boundary and one at the end of a response
// without tools: a user_message event each, the provider's next request
// carries it, the conversation keeps it as a mid-turn message, the journal as
// a mid_turn row with its id.
func TestNativeChatInputJoinsAtBothBoundaries(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	f := newNativeChatFixture(t, WithChatJournal(cj))
	tool, answer := newLLMGate(t), newLLMGate(t)
	f.llm.queue(tool.reply(sseTools(llmCall{"call_g", "Glob", `{"pattern":"*"}`})),
		answer.reply(sseText("ilk yanıt")), sseText("son yanıt"))

	s := f.start(t, map[string]any{"conversation_id": "c1"})
	session := s.expect(t, "session")[0]
	tool.wait(t)
	if got := f.give(t, s.turnID, "q1", "araçtan sonra"); !accepted(got, "q1") {
		t.Fatalf("q1 = %+v", got)
	}
	tool.open()
	answer.wait(t)
	if got := f.give(t, s.turnID, "q2", "yanıttan sonra"); !accepted(got, "q2") {
		t.Fatalf("q2 = %+v", got)
	}
	answer.open()
	rest := s.rest(t)
	if got := turnEventTypes(rest); got != "tool_use,tool_result,user_message,text,user_message,text,done" {
		t.Fatalf("events %s", got)
	}
	um := userMessageEvents(rest)
	if um[0].InputID != "q1" || um[0].Delta != "araçtan sonra" || um[1].InputID != "q2" || um[1].Delta != "yanıttan sonra" {
		t.Fatalf("user_message events %+v / %+v", um[0].StreamEvent, um[1].StreamEvent)
	}
	if done := eventsOfTypeTurn(rest, "done")[0]; len(done.UnprocessedInputs) != 0 {
		t.Fatalf("done lists %v", done.UnprocessedInputs)
	}

	afterTool := f.llm.request(t, 1)
	assertValidHistory(t, afterTool)
	assertRoles(t, afterTool, "user|assistant|tool|user")
	if lastUserText(afterTool) != "araçtan sonra" {
		t.Fatalf("after the tool the provider read %q", lastUserText(afterTool))
	}
	afterAnswer := f.llm.request(t, 2)
	assertRoles(t, afterAnswer, "user|assistant|tool|user|assistant|user")
	if lastUserText(afterAnswer) != "yanıttan sonra" {
		t.Fatalf("after the answer the provider read %q", lastUserText(afterAnswer))
	}

	saved := f.conversation(t, session.SessionID)
	if len(saved) != 7 || !saved[3].MidTurn || saved[3].Content != "araçtan sonra" || saved[4].Content != "ilk yanıt" ||
		!saved[5].MidTurn || saved[5].Content != "yanıttan sonra" || saved[6].Content != "son yanıt" {
		t.Fatalf("saved %+v", saved)
	}
	rows := userMessageRows(t, f, cj)
	if len(rows) != 3 || rows[0].MidTurn || rows[0].Text != "selam" ||
		!rows[1].MidTurn || rows[1].InputID != "q1" || rows[1].Text != "araçtan sonra" ||
		!rows[2].MidTurn || rows[2].InputID != "q2" || rows[2].Text != "yanıttan sonra" {
		t.Fatalf("journal user rows %+v", rows)
	}
	// The turn is over: its id takes nothing more.
	if got := f.give(t, s.turnID, "q3", "geç"); got.status != http.StatusNotFound {
		t.Fatalf("after the turn: %+v", got)
	}
}

// (2) Stopped during the response that follows a message: the first answer is
// saved once (the text collected for the stop note starts again at the
// message), the message is there, then the stop note; the chat goes on.
func TestNativeChatStopAfterAMessageJoinedSavesTheFirstAnswerOnce(t *testing.T) {
	f := newNativeChatFixture(t)
	first := newLLMGate(t)
	stalled := make(chan struct{})
	t.Cleanup(func() { close(stalled) })
	f.llm.queue(first.reply(sseText("birinci yanıt")), func(w http.ResponseWriter) {
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "ikinci"}}}})
		fmt.Fprintf(w, "data: %s\n\n", chunk)
		w.(http.Flusher).Flush()
		<-stalled
	}, sseText("devam"))

	s := f.start(t, nil)
	session := s.expect(t, "session")[0]
	first.wait(t)
	if got := f.give(t, s.turnID, "q1", "ve bir şey daha"); !accepted(got, "q1") {
		t.Fatalf("q1 = %+v", got)
	}
	first.open()
	events := s.expect(t, "text", "user_message", "text")
	if events[2].Delta != "ikinci" {
		t.Fatalf("second response %+v", events[2].StreamEvent)
	}
	f.cancelTurn(t, s.turnID)
	rest := s.rest(t)
	assertStoppedLikeACLIChat(t, f, s.turnID, rest)
	if errs := eventsOfTypeTurn(rest, "error"); len(errs[0].UnprocessedInputs) != 0 {
		t.Fatalf("a message the model read is listed unprocessed: %v", errs[0].UnprocessedInputs)
	}

	saved := f.conversation(t, session.SessionID)
	if len(saved) != 4 || saved[1].Content != "birinci yanıt" || !saved[2].MidTurn || saved[2].Content != "ve bir şey daha" ||
		saved[3].Content != "ikinci\n\n"+harness.InterruptedByUserNote {
		t.Fatalf("saved %+v", saved)
	}
	n := 0
	for _, m := range saved {
		n += strings.Count(m.Content, "birinci yanıt")
	}
	if n != 1 {
		t.Fatalf("first answer saved %d times: %+v", n, saved)
	}

	s2 := f.start(t, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "sürdür"})
	s2.expect(t, "session", "text", "done")
	s2.rest(t)
	req := f.llm.request(t, 2)
	assertValidHistory(t, req)
	assertRoles(t, req, "user|assistant|user|assistant|user")
}

// (3) A message given after the loop's last read and before its input closes
// is listed in unprocessed_inputs; one given after the close is refused; once
// the turn is over its id is unknown. None of them reaches the model.
func TestNativeChatInputAfterTheLastReadIsListedAndAfterTheCloseRefused(t *testing.T) {
	f := newNativeChatFixture(t)
	lateCh, closedCh := make(chan inputAnswer, 1), make(chan inputAnswer, 1)
	f.sessions.nativeRunReturned = func(turnID string) { lateCh <- f.give(t, turnID, "q1", "son okumadan sonra") }
	f.sessions.nativeInputClosed = func(turnID string) { closedCh <- f.give(t, turnID, "q2", "kapanıştan sonra") }
	f.llm.queue(sseText("tamam"))

	s := f.start(t, nil)
	session := s.expect(t, "session")[0]
	rest := s.rest(t)
	late, closed := <-lateCh, <-closedCh
	if !accepted(late, "q1") {
		t.Fatalf("before the close: %+v", late)
	}
	if !refused(closed, chatInputTurnEnding) {
		t.Fatalf("after the close: %+v", closed)
	}
	if len(userMessageEvents(rest)) != 0 {
		t.Fatalf("events %s", turnEventTypes(rest))
	}
	done := eventsOfTypeTurn(rest, "done")
	if len(done) != 1 || strings.Join(done[0].UnprocessedInputs, ",") != "q1" {
		t.Fatalf("done %+v", done)
	}
	for _, m := range f.conversation(t, session.SessionID) {
		if strings.Contains(m.Content, "sonra") {
			t.Fatalf("a message never taken was saved: %+v", m)
		}
	}
	if f.llm.count() != 1 {
		t.Fatalf("provider requests %d", f.llm.count())
	}
	for _, id := range []string{"q1", "q3"} {
		if got := f.give(t, s.turnID, id, "bitti"); got.status != http.StatusNotFound {
			t.Fatalf("%s after the turn: %+v", id, got)
		}
	}
}

// (4) The same client_message_id twice: one message, the same answer. A turn
// that started with an attachment takes messages too.
func TestNativeChatInputSameIDJoinsOnce(t *testing.T) {
	f := newNativeChatFixture(t)
	a := f.uploadAttachment(t, "not.txt", "text/plain", "ek içerik", "")
	gate := newLLMGate(t)
	f.llm.queue(gate.reply(sseText("a")), sseText("b"))

	s := f.start(t, map[string]any{"attachments": []string{a.ID}})
	s.expect(t, "session")
	gate.wait(t)
	one, two := f.give(t, s.turnID, "q1", "tekrar"), f.give(t, s.turnID, "q1", "tekrar")
	if !accepted(one, "q1") || one.status != two.status || fmt.Sprint(one.body) != fmt.Sprint(two.body) {
		t.Fatalf("answers %+v / %+v", one, two)
	}
	gate.open()
	rest := s.rest(t)
	if um := userMessageEvents(rest); len(um) != 1 || um[0].InputID != "q1" {
		t.Fatalf("events %s", turnEventTypes(rest))
	}
	n := 0
	for _, text := range userTexts(f.llm.request(t, 1)) {
		if text == "tekrar" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("the provider read the message %d times", n)
	}
}

// (5) A finished turn's id, and one no turn has: 404. A message for another
// chat's turn cannot reach this chat's running turn.
func TestNativeChatInputForAnotherOrFinishedTurnIsUnknown(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseText("a yanıtı"))
	other := f.start(t, nil)
	otherSession := other.expect(t, "session")[0]
	other.rest(t)

	gate := newLLMGate(t)
	f.llm.queue(gate.reply(sseText("b yanıtı")))
	s := f.start(t, map[string]any{"agent_id": "medea"})
	session := s.expect(t, "session")[0]
	gate.wait(t)
	for _, turnID := range []string{other.turnID, "turn-bilinmiyor"} {
		if got := f.give(t, turnID, "q1", "yanlış tura"); got.status != http.StatusNotFound {
			t.Fatalf("%s: %+v", turnID, got)
		}
	}
	gate.open()
	if rest := s.rest(t); len(userMessageEvents(rest)) != 0 {
		t.Fatalf("events %s", turnEventTypes(rest))
	}
	for _, id := range []string{session.SessionID, otherSession.SessionID} {
		for _, m := range f.conversation(t, id) {
			if strings.Contains(m.Content, "yanlış tura") {
				t.Fatalf("%s saved %+v", id, m)
			}
		}
	}
}

// (6) A message with attachments or skills is refused and does not join; the
// same id without them then does.
func TestNativeChatInputWithAttachmentsIsRefused(t *testing.T) {
	f := newNativeChatFixture(t)
	gate := newLLMGate(t)
	f.llm.queue(gate.reply(sseText("a")), sseText("b"))
	s := f.start(t, nil)
	s.expect(t, "session")
	gate.wait(t)
	for _, body := range []string{
		`{"client_message_id":"q1","prompt":"ekli","attachments":["att-1"]}`,
		`{"client_message_id":"q1","prompt":"skill'li","skill_ids":["s1"]}`,
	} {
		if got := postInput(t, f.server.URL, s.turnID, body); !refused(got, chatInputAttachments) {
			t.Fatalf("%s: %+v", body, got)
		}
	}
	if got := f.give(t, s.turnID, "q1", "düz"); !accepted(got, "q1") {
		t.Fatalf("plain: %+v", got)
	}
	gate.open()
	um := userMessageEvents(s.rest(t))
	if len(um) != 1 || um[0].Delta != "düz" {
		t.Fatalf("user messages %+v", um)
	}
}

// (7) A turn that ends on its turn limit asks for no message: what it was
// given is listed on its done.
func TestNativeChatInputAtTheTurnLimitIsListed(t *testing.T) {
	f := newNativeChatFixture(t)
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "kisa", Name: "Kısa", Brand: "openai-compat", Engine: agents.EngineNative,
		AccountID: "oc-1", Model: "vendor/m", MaxTurns: 1}); err != nil {
		t.Fatal(err)
	}
	gate := newLLMGate(t)
	f.llm.queue(gate.reply(sseTools(llmCall{"call_g", "Glob", `{"pattern":"*"}`})))
	s := f.start(t, map[string]any{"agent_id": "kisa"})
	s.expect(t, "session")
	gate.wait(t)
	if got := f.give(t, s.turnID, "q1", "sınırda"); !accepted(got, "q1") {
		t.Fatalf("q1 = %+v", got)
	}
	gate.open()
	rest := s.rest(t)
	if got := turnEventTypes(rest); got != "tool_use,tool_result,error,done" {
		t.Fatalf("events %s", got)
	}
	if done := eventsOfTypeTurn(rest, "done")[0]; strings.Join(done.UnprocessedInputs, ",") != "q1" {
		t.Fatalf("done lists %v", done.UnprocessedInputs)
	}
	if f.llm.count() != 1 {
		t.Fatalf("provider requests %d", f.llm.count())
	}
}

// (8) Which turns take input: a native one (before the brand check, its
// brand is never claude), not a native compaction; the CLI brands as before.
func TestChatTurnInputEligibilityNative(t *testing.T) {
	native := newChatTurnInput(&chatTurn{brand: "openai-compat", native: &nativeChatTurn{}})
	if native.refusal != "" || native.pendingInput() == nil || native.turnInput() != nil {
		t.Fatalf("native: %+v", native)
	}
	compact := newChatTurnInput(&chatTurn{brand: "openai-compat", native: &nativeChatTurn{}, body: chatStreamRequest{Action: chatActionCompact}})
	if compact.refusal != chatInputCompact || compact.pendingInput() != nil {
		t.Fatalf("native compaction: %+v", compact)
	}
	if answer, ok := compact.give("q1", "ek"); !ok || !refused(inputAnswer{status: answer.status, body: map[string]string{"status": "refused", "reason": answer.reason}}, chatInputCompact) {
		t.Fatalf("native compaction answer %+v", answer)
	}
	for _, brand := range []string{"claude", "codex"} {
		in := newChatTurnInput(&chatTurn{brand: brand})
		if in.pendingInput() != nil || (brand == "codex") != (in.refusal == chatInputNotClaude) {
			t.Fatalf("%s: %+v", brand, in)
		}
	}
	// A closed native input refuses, and its queue is what is left.
	native.give("q1", "bir")
	if got := native.take(context.Background()); len(got) != 1 || got[0].ID != "q1" {
		t.Fatalf("take %+v", got)
	}
	native.give("q2", "iki")
	native.closeNative()
	if got := native.take(context.Background()); got != nil {
		t.Fatalf("take after close %+v", got)
	}
	if answer, _ := native.give("q3", "üç"); answer.reason != chatInputTurnEnding {
		t.Fatalf("after close %+v", answer)
	}
	native.processed["q1"] = true
	if got := native.unprocessed(); strings.Join(got, ",") != "q2" {
		t.Fatalf("unprocessed %v", got)
	}
}
