package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/chatjournal"
	"amadeus/internal/turnregistry"
)

// H3.6c (A): a native main chat compacts on action "compact".

const largeWindowModels = `{"data":[{"id":"vendor/m","context_length":200000}]}`

// summaryInstructionStart opens the loop's summary request's last message.
const summaryInstructionStart = "Bağlam penceresi doluyor"

// chatWithTurns runs n plain turns of a new chat (medium sized: a 600 byte
// question and a 1500 byte answer each) and returns its session event.
func chatWithTurns(t *testing.T, f *nativeChatFixture, n int) turnregistry.Event {
	t.Helper()
	var session turnregistry.Event
	for i := 0; i < n; i++ {
		f.llm.queue(sseText(fmt.Sprintf("yanıt %d: %s", i, strings.Repeat("y", 1500))))
		extra := map[string]any{"conversation_id": "c1", "prompt": fmt.Sprintf("soru %d: %s", i, strings.Repeat("s", 600))}
		if i > 0 {
			extra["cli_session_id"] = session.CLISessionID
		}
		s := f.start(t, extra)
		ev := s.expect(t, "session")[0]
		if i == 0 {
			session = ev
		}
		if done := eventsOfTypeTurn(s.rest(t), "done"); len(done) != 1 {
			t.Fatalf("turn %d: %s", i, turnEventTypes(s.events))
		}
	}
	return session
}

func (f *nativeChatFixture) compactBody(cliSessionID string, extra map[string]any) map[string]any {
	body := map[string]any{"action": "compact", "cli_session_id": cliSessionID, "conversation_id": "c1"}
	for k, v := range extra {
		body[k] = v
	}
	return body
}

// conversationFile is the chat's conversation as stored on disk.
func conversationFile(t *testing.T, f *nativeChatFixture, sessionID string) []byte {
	t.Helper()
	store, err := f.sessions.nativeConversations()
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), sessionID) {
			data, err := os.ReadFile(filepath.Join(store.Dir(), e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			return data
		}
	}
	t.Fatalf("no conversation file for %s", sessionID)
	return nil
}

func journalRows(t *testing.T, f *nativeChatFixture, cj *ChatJournal) []chatjournal.Row {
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
	return items.Rows
}

// assertChatGoesOn: the next plain turn runs on the chat and the provider
// reads first.
func assertChatGoesOn(t *testing.T, f *nativeChatFixture, cliSessionID, first string) {
	t.Helper()
	f.llm.queue(sseText("devam ediyorum"))
	s := f.start(t, map[string]any{"cli_session_id": cliSessionID, "prompt": "devam et"})
	s.expect(t, "session")
	if done := eventsOfTypeTurn(s.rest(t), "done"); len(done) != 1 {
		t.Fatalf("next turn: %s", turnEventTypes(s.events))
	}
	req := f.llm.request(t, f.llm.count()-1)
	assertValidHistory(t, req)
	if got := userTexts(req); len(got) == 0 || !strings.HasPrefix(got[0], first) || got[len(got)-1] != "devam et" {
		t.Fatalf("next turn's user messages %q", got)
	}
}

// (9) A medium chat in a large known window really gets shorter: session,
// compacting, compact, done; the conversation file is the compacted one; the
// journal has the compact item and no user row; nothing the request carried
// (a prompt, an attachment) reaches the model; the next turn goes on from the
// summary.
func TestNativeChatCompactShortensTheChat(t *testing.T) {
	cj, _ := openTestChatJournal(t, chatjournal.Options{})
	f := newNativeChatFixture(t, WithChatJournal(cj))
	f.llm.models = largeWindowModels
	session := chatWithTurns(t, f, 6)
	before := f.conversation(t, session.SessionID)
	userRowsBefore := len(userMessageRows(t, f, cj))
	a := f.uploadAttachment(t, "gizli.txt", "text/plain", "eklenmemeli 4242", "")

	f.llm.queue(sseText("ÖZET: kullanıcı altı soru sordu, hepsi yanıtlandı."))
	s := f.start(t, f.compactBody(session.CLISessionID, map[string]any{"prompt": "bunu görme", "attachments": []string{a.ID}}))
	s.expect(t, "session", "compacting", "compact", "done")
	if rest := s.rest(t); len(rest) != 0 {
		t.Fatalf("after done: %s", turnEventTypes(rest))
	}
	compact, done := s.events[2], s.events[3]
	if compact.CompactTrigger != "manual" || compact.PostTokens != 0 {
		t.Fatalf("compact %+v", compact.StreamEvent)
	}
	if done.CLISessionID != session.CLISessionID || done.ContextTokens != 0 || done.ContextWindow != 0 || done.InputTokens == 0 {
		t.Fatalf("done %+v", done.StreamEvent)
	}

	summaryReq := f.llm.request(t, f.llm.count()-1)
	if !strings.HasPrefix(lastUserText(summaryReq), summaryInstructionStart) {
		t.Fatalf("last request is not the summary request: %q", lastUserText(summaryReq))
	}
	for _, m := range summaryReq.Messages {
		if strings.Contains(m.text(), "bunu görme") || strings.Contains(m.text(), "4242") {
			t.Fatalf("the compaction request carried what the user sent: %q", m.text())
		}
	}

	saved := f.conversation(t, session.SessionID)
	if !saved[0].Summary || !strings.Contains(saved[0].Content, "ÖZET: kullanıcı altı soru sordu") {
		t.Fatalf("first saved message %+v", saved[0])
	}
	if len(saved)*2 > len(before) || saved[len(saved)-1].Content != before[len(before)-1].Content {
		t.Fatalf("kept %d of %d messages, last %q", len(saved), len(before), saved[len(saved)-1].Content)
	}
	if strings.Contains(recordFile(t, f, session.CLISessionID), "history_unsaved") {
		t.Fatal("a compaction marked the chat")
	}

	rows := journalRows(t, f, cj)
	if got := len(userMessageRows(t, f, cj)); got != userRowsBefore {
		t.Fatalf("user rows %d, before %d", got, userRowsBefore)
	}
	compactItems := 0
	for _, r := range rows {
		if r.Kind == chatjournal.KindItem && decodeRow[chatjournal.ItemData](t, r).Type == chatjournal.TypeCompact {
			compactItems++
		}
	}
	if compactItems != 1 {
		t.Fatalf("compact items %d", compactItems)
	}

	assertChatGoesOn(t, f, session.CLISessionID, "[Amadeus bağlam özeti]")
}

// (10) Stopped during the summary, or the summary failed: the conversation
// file is byte for byte the same, the chat is not marked, the turn ends on a
// terminal error (a provider's error masked, its key nowhere), and the chat
// goes on.
func TestNativeChatCompactThatFailsChangesNothing(t *testing.T) {
	for _, tc := range []string{"stop", "summary error"} {
		t.Run(tc, func(t *testing.T) {
			f := newNativeChatFixture(t)
			f.llm.models = largeWindowModels
			session := chatWithTurns(t, f, 3)
			file := conversationFile(t, f, session.SessionID)

			gate := newLLMGate(t)
			if tc == "stop" {
				f.llm.queue(gate.reply(sseText("ÖZET: hiç gelmeyecek")))
			} else {
				f.llm.queue(llmStatus(http.StatusBadRequest, `{"error":{"message":"geçersiz istek, anahtar `+nativeTestKey+`"}}`))
			}
			s := f.start(t, f.compactBody(session.CLISessionID, nil))
			s.expect(t, "session", "compacting")
			if tc == "stop" {
				gate.wait(t)
				// The compaction takes no message.
				if got := f.give(t, s.turnID, "q1", "ek"); !refused(got, chatInputCompact) {
					t.Fatalf("mid-compaction message: %+v", got)
				}
				f.cancelTurn(t, s.turnID)
			}
			rest := s.rest(t)
			if got := turnEventTypes(rest); got != "error" {
				t.Fatalf("after compacting: %s", got)
			}
			errEv := rest[0]
			if !errEv.Terminal {
				t.Fatalf("error not terminal: %+v", errEv.StreamEvent)
			}
			assertNoKey(t, "error event", errEv.Message)
			if tc == "stop" {
				assertStoppedLikeACLIChat(t, f, s.turnID, rest)
			} else if !strings.HasPrefix(errEv.Message, "Sıkıştırılamadı: özet alınamadı") {
				t.Fatalf("error %q", errEv.Message)
			}
			if got := conversationFile(t, f, session.SessionID); !bytes.Equal(got, file) {
				t.Fatal("a compaction that failed changed the conversation file")
			}
			if strings.Contains(recordFile(t, f, session.CLISessionID), "history_unsaved") {
				t.Fatal("a compaction that failed marked the chat")
			}
			assertChatGoesOn(t, f, session.CLISessionID, "soru 0:")
		})
	}
}

// (11) The compacted conversation cannot be saved: a terminal error, no
// compact and no done, the old conversation stays and the chat goes on.
func TestNativeChatCompactSaveFailureKeepsTheChat(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.models = largeWindowModels
	session := chatWithTurns(t, f, 4)
	file := conversationFile(t, f, session.SessionID)

	gate := newLLMGate(t)
	f.llm.queue(gate.reply(sseText("ÖZET: kaydedilemeyecek")))
	s := f.start(t, f.compactBody(session.CLISessionID, nil))
	s.expect(t, "session", "compacting")
	gate.wait(t)
	restore := breakConversations(t, f)
	gate.open()
	rest := s.rest(t)
	restore()
	if got := turnEventTypes(rest); got != "error" || !rest[0].Terminal || rest[0].Message != errNativeCompactNotSaved {
		t.Fatalf("after compacting: %s %+v", got, rest)
	}
	if got := conversationFile(t, f, session.SessionID); !bytes.Equal(got, file) {
		t.Fatal("the conversation file changed")
	}
	if strings.Contains(recordFile(t, f, session.CLISessionID), "history_unsaved") {
		t.Fatal("the chat was marked")
	}
	assertChatGoesOn(t, f, session.CLISessionID, "soru 0:")
}

// (12) One turn per chat: a compaction while a turn runs, and a turn while a
// compaction runs, are 409; so is a compaction on another account or
// endpoint. None reaches the provider.
func TestNativeChatCompactConflicts(t *testing.T) {
	f := newNativeChatFixture(t)
	session := chatWithTurns(t, f, 1)

	gate := newLLMGate(t)
	f.llm.queue(gate.reply(sseText("uzun bir yanıt")))
	running := f.start(t, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "ikinci"})
	running.expect(t, "session")
	gate.wait(t)
	if rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(f.compactBody(session.CLISessionID, nil))); rec.Code != http.StatusConflict {
		t.Fatalf("compaction during a turn: %d %s", rec.Code, rec.Body.String())
	}
	gate.open()
	running.rest(t)

	summary := newLLMGate(t)
	f.llm.queue(summary.reply(sseText("ÖZET: kısa")))
	compacting := f.start(t, f.compactBody(session.CLISessionID, nil))
	compacting.expect(t, "session", "compacting")
	summary.wait(t)
	if rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"cli_session_id": session.CLISessionID, "prompt": "araya"})); rec.Code != http.StatusConflict {
		t.Fatalf("turn during a compaction: %d %s", rec.Code, rec.Body.String())
	}
	summary.open()
	compacting.rest(t)
	requests := f.llm.count()

	// No account serves the chat's endpoint any more (H3.2c: a moved agent
	// alone is no conflict, the chat stays on its own account).
	var moved []accounts.Account
	for _, a := range f.deps.Engine.Accounts.List() {
		a.BaseURL = "http://127.0.0.1:1/v1"
		moved = append(moved, a)
	}
	if err := f.deps.Engine.Accounts.ReplaceAll(moved); err != nil {
		t.Fatal(err)
	}
	refused := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(f.compactBody(session.CLISessionID, nil)))
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), "hesap değiştiği için") {
		t.Fatalf("endpoint changed: %d %s", refused.Code, refused.Body.String())
	}
	if f.llm.count() != requests {
		t.Fatalf("a refused compaction reached the provider")
	}
}
