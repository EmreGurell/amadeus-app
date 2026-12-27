package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/room"
	"amadeus/internal/receipt"
)

// recordFile is the bytes of a native chat's record (its alias file).
func recordFile(t *testing.T, f *nativeChatFixture, cliSessionID string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.sessions.dir, chatAlias(cliSessionID, "openai-compat")+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// acquireAfterRestart is what a restarted gateway answers a resume with: a
// new store over the same directory, nothing kept in memory.
func acquireAfterRestart(t *testing.T, f *nativeChatFixture, cliSessionID string) error {
	t.Helper()
	restarted, err := NewChatStreamSessions(filepath.Dir(f.sessions.dir))
	if err != nil {
		t.Fatal(err)
	}
	account, _ := f.deps.Engine.Accounts.Resolve("oc-1")
	_, err = restarted.acquireNative(chatStreamRequest{AgentID: "kirke", Brand: "openai-compat", CLISessionID: cliSessionID, WorkDir: f.workDir}, nil, fixedNativeAccount(account))
	return err
}

func (f *nativeChatFixture) setFailSave(fail func(chatMetadata) error) {
	f.sessions.mu.Lock()
	f.sessions.failSave = fail
	f.sessions.mu.Unlock()
}

// firstTurn runs a plain first turn and returns its session event.
func (f *nativeChatFixture) firstTurn(t *testing.T) (cliSessionID, sessionID string) {
	t.Helper()
	f.llm.queue(sseText("merhaba"))
	s := f.start(t, nil)
	session := s.expect(t, "session")[0]
	s.rest(t)
	return session.CLISessionID, session.SessionID
}

// E1 (b, d). The record is marked before the turn runs: a gateway that dies
// mid-turn (here: a second store reads the disk while the provider has the
// request) refuses the chat. Once the turn is saved the mark is gone, the
// record's bytes carry no field for it, and the chat resumes.
func TestNativeChatMarkIsOnDiskWhileTheTurnRuns(t *testing.T) {
	f := newNativeChatFixture(t)
	cli, _ := f.firstTurn(t)
	if strings.Contains(recordFile(t, f, cli), "history_unsaved") {
		t.Fatalf("a saved chat's record carries the mark: %s", recordFile(t, f, cli))
	}

	inFlight, release := make(chan struct{}), make(chan struct{})
	f.llm.queue(func(w http.ResponseWriter) {
		close(inFlight)
		<-release
		sseText("tamam")(w)
	})
	s := f.start(t, map[string]any{"cli_session_id": cli, "prompt": "ikinci"})
	s.expect(t, "session")
	<-inFlight
	if !strings.Contains(recordFile(t, f, cli), `"history_unsaved":true`) {
		t.Fatalf("mid-turn record %s", recordFile(t, f, cli))
	}
	if err := acquireAfterRestart(t, f, cli); err != errNativeChatUnsaved {
		t.Fatalf("restart mid-turn: %v", err)
	}
	close(release)
	if rest := s.rest(t); len(eventsOfTypeTurn(rest, "done")) != 1 || len(eventsOfTypeTurn(rest, "error")) != 0 {
		t.Fatalf("turn %s", turnEventTypes(rest))
	}

	if strings.Contains(recordFile(t, f, cli), "history_unsaved") {
		t.Fatalf("saved turn left the mark: %s", recordFile(t, f, cli))
	}
	if err := acquireAfterRestart(t, f, cli); err != nil {
		t.Fatalf("restart after a saved turn: %v", err)
	}
	f.llm.queue(sseText("üçüncü yanıt"))
	third := f.start(t, map[string]any{"cli_session_id": cli, "prompt": "üçüncü"})
	third.expect(t, "session")
	if rest := third.rest(t); len(eventsOfTypeTurn(rest, "done")) != 1 {
		t.Fatalf("resume %s", turnEventTypes(rest))
	}
	assertRoles(t, f.llm.request(t, 2), "user|assistant|user|assistant|user")
}

// E1 (a). Whatever write fails at the end of the turn - the conversation,
// or the record once the conversation is saved - the client is told in the
// one error event and the mark stays on disk: the chat is refused, also by
// a restarted gateway.
func TestNativeChatFailedSaveOrClearKeepsTheMark(t *testing.T) {
	for name, tc := range map[string]struct {
		breakConversation bool
		message           string
	}{
		"conversation and record writes fail":  {true, errNativeChatHistoryNotSaved},
		"conversation saved, mark not cleared": {false, errNativeChatRecordNotUpdated},
	} {
		t.Run(name, func(t *testing.T) {
			f := newNativeChatFixture(t)
			cli, sessionID := f.firstTurn(t)

			broken := make(chan struct{})
			f.llm.queue(func(w http.ResponseWriter) {
				<-broken
				sseText("tamam")(w)
			})
			s := f.start(t, map[string]any{"cli_session_id": cli, "prompt": "ikinci"})
			s.expect(t, "session")
			restore := func() {}
			if tc.breakConversation {
				restore = breakConversations(t, f)
			}
			f.setFailSave(func(meta chatMetadata) error {
				if meta.ID == sessionID {
					return errors.New("disk dolu")
				}
				return nil
			})
			close(broken)
			rest := s.rest(t)
			errs := eventsOfTypeTurn(rest, "error")
			if len(errs) != 1 || len(eventsOfTypeTurn(rest, "done")) != 0 || !strings.Contains(errs[0].Message, tc.message) {
				t.Fatalf("after session: %s %+v", turnEventTypes(rest), errs)
			}
			restore()
			f.setFailSave(nil)

			if !strings.Contains(recordFile(t, f, cli), `"history_unsaved":true`) {
				t.Fatalf("record %s", recordFile(t, f, cli))
			}
			resume := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"cli_session_id": cli, "prompt": "üçüncü"}))
			if resume.Code != http.StatusConflict || !strings.Contains(resume.Body.String(), errNativeChatUnsaved.Error()) {
				t.Fatalf("resume: %d %s", resume.Code, resume.Body.String())
			}
			if err := acquireAfterRestart(t, f, cli); err != errNativeChatUnsaved {
				t.Fatalf("after restart: %v", err)
			}
			if f.llm.count() != 2 {
				t.Fatalf("provider requests %d", f.llm.count())
			}
		})
	}
}

// E1 (c). A record that cannot be marked before the turn means no turn: an
// HTTP error before any event, nothing sent to the provider, the session not
// left busy, a new chat leaving nothing behind; the chat itself stays
// resumable.
func TestNativeChatUnmarkableRecordStartsNoTurn(t *testing.T) {
	f := newNativeChatFixture(t)
	cli, sessionID := f.firstTurn(t)
	recordsBefore := chatRecordFiles(t, f.sessions)
	workspaceBefore, _ := os.ReadDir(f.sessions.workspace)
	store, _ := f.sessions.nativeConversations()
	conversationsBefore, _ := os.ReadDir(store.Dir())

	f.setFailSave(func(meta chatMetadata) error {
		if meta.HistoryUnsaved {
			return errors.New("disk dolu")
		}
		return nil
	})
	for name, extra := range map[string]map[string]any{
		"resumed chat":     {"cli_session_id": cli, "prompt": "ikinci"},
		"new chat":         {"workdir": nil, "prompt": "ilk"},
		"new chat, folder": {"prompt": "ilk"},
	} {
		rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(extra))
		if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), errNativeChatNotMarked.Error()) {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "disk dolu") {
			t.Fatalf("%s: the write error reached the client: %s", name, rec.Body.String())
		}
	}
	f.setFailSave(nil)

	if f.llm.count() != 1 {
		t.Fatalf("a turn that never started reached the provider: %d", f.llm.count())
	}
	if got := chatRecordFiles(t, f.sessions); strings.Join(got, ",") != strings.Join(recordsBefore, ",") {
		t.Fatalf("records %v, before %v", got, recordsBefore)
	}
	if got, _ := os.ReadDir(f.sessions.workspace); len(got) != len(workspaceBefore) {
		t.Fatalf("scratch folders %d, before %d", len(got), len(workspaceBefore))
	}
	if got, _ := os.ReadDir(store.Dir()); len(got) != len(conversationsBefore) {
		t.Fatalf("conversations %d, before %d", len(got), len(conversationsBefore))
	}
	if strings.Contains(recordFile(t, f, cli), "history_unsaved") {
		t.Fatalf("record %s", recordFile(t, f, cli))
	}
	if !f.deps.startSession(sessionID) {
		t.Fatal("a refused turn left the session running")
	}
	f.deps.finishSession(sessionID)
	f.llm.queue(sseText("tamam"))
	s := f.start(t, map[string]any{"cli_session_id": cli, "prompt": "ikinci"})
	s.expect(t, "session")
	if rest := s.rest(t); len(eventsOfTypeTurn(rest, "done")) != 1 {
		t.Fatalf("resume %s", turnEventTypes(rest))
	}
}

// E2. A stop that lands before the session event (here: while the approval
// mode is written to the room store) ends the turn as a stop during its
// first request does: session, one "context canceled" error, the turn
// cancelled, nothing sent to the provider, the prompt saved with the stop
// note, the mark off and the session free. The chat resumes.
func TestNativeChatStopBeforeTheSessionEvent(t *testing.T) {
	f := newNativeChatFixture(t)
	rooms, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rooms.Close() })
	f.deps.Engine.Room = rooms
	var stops atomic.Int32
	f.sessions.beforeNativeRun = func(turnID string) {
		if stops.Add(1) != 1 {
			return
		}
		if rec := f.do(t, http.MethodPost, "/v1/chat/turns/"+turnID+"/cancel", ""); rec.Code != http.StatusNoContent {
			t.Errorf("cancel: %d %s", rec.Code, rec.Body.String())
		}
	}

	s := f.start(t, map[string]any{"workdir": nil, "prompt": "ilk", "approval_mode": "ask"})
	session := s.expect(t, "session")[0]
	s.rest(t)
	assertStoppedLikeACLIChat(t, f, s.turnID, s.events)
	if f.llm.count() != 0 {
		t.Fatalf("a turn stopped before it began reached the provider: %d", f.llm.count())
	}
	saved := f.conversation(t, session.SessionID)
	if len(saved) != 2 || saved[0].Content != "ilk" || saved[1].Role != "assistant" {
		t.Fatalf("saved %+v", saved)
	}
	if strings.Contains(recordFile(t, f, session.CLISessionID), "history_unsaved") {
		t.Fatalf("record %s", recordFile(t, f, session.CLISessionID))
	}
	if !f.deps.startSession(session.SessionID) {
		t.Fatal("the stopped turn left the session running")
	}
	f.deps.finishSession(session.SessionID)

	f.llm.queue(sseText("tamam"))
	next := f.start(t, map[string]any{"workdir": nil, "cli_session_id": session.CLISessionID, "prompt": "ikinci"})
	next.expect(t, "session")
	if rest := next.rest(t); len(eventsOfTypeTurn(rest, "done")) != 1 {
		t.Fatalf("resume %s", turnEventTypes(rest))
	}
	req := f.llm.request(t, 0)
	assertRoles(t, req, "user|assistant|user")
	assertValidHistory(t, req)
}

// E3. A request that never reaches the server names the kind of failure,
// not the server: neither a host that does not resolve nor the port a dial
// was refused at reaches an event, the replay, a receipt, the request log,
// the chat store or the log. The refused dial is still retried.
func TestNativeChatTransportErrorNamesNoServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	ln.Close()
	for name, tc := range map[string]struct {
		base, mark, text string
		retried          bool
	}{
		"no such host": {"http://gizli-sunucu-6620.invalid/v1", "gizli-sunucu", "sunucu adı çözülemedi", false},
		"refused":      {"http://127.0.0.1:" + port + "/v1", ":" + port, "bağlantı reddedildi", true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newNativeChatFixture(t)
			account := fmt.Sprintf(`{"id":"oc-adres","brand":"openai-compat","auth":"api-key","api_key":%q,"active":true,"base_url":%q}`, nativeTestKey, tc.base)
			if rec := f.do(t, http.MethodPost, "/v1/accounts", account); rec.Code != http.StatusCreated {
				t.Fatalf("account: %d %s", rec.Code, rec.Body.String())
			}
			if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "pasifae", Name: "Pasifae", Brand: "openai-compat", Engine: agents.EngineNative, AccountID: "oc-adres", Model: "vendor/m"}); err != nil {
				t.Fatal(err)
			}
			receipts := t.TempDir()
			f.deps.Engine.Receipts = receipt.NewWriter(receipts)
			requests := &recordingRequestLog{}
			f.deps.Engine.RequestLog = requests
			logs := captureLog(t)

			s := f.start(t, map[string]any{"agent_id": "pasifae"})
			s.expect(t, "session")
			var shown string
			if tc.retried {
				// The first failure is retried as before; the stop ends the
				// wait. The retry event names only the class; the log line
				// before it carries the failure's text.
				s.expect(t, "provider_retry")
				f.cancelTurn(t, s.turnID)
				s.rest(t)
				shown = logs.String()
			} else {
				errs := eventsOfTypeTurn(s.rest(t), "error")
				if len(errs) != 1 {
					t.Fatalf("events %s", turnEventTypes(s.events))
				}
				shown = errs[0].Message
			}
			if !strings.Contains(shown, "sunucuya ulaşılamadı: "+tc.text) {
				t.Fatalf("shown %q", shown)
			}
			var events strings.Builder
			for _, ev := range s.events {
				data, _ := json.Marshal(ev)
				events.Write(data)
			}
			replay := f.do(t, http.MethodGet, "/v1/chat/turns/"+s.turnID+"/events", "")
			for where, text := range map[string]string{
				"events":      events.String(),
				"replay":      replay.Body.String(),
				"receipts":    treeText(t, receipts),
				"request log": requests.String(),
				"chat store":  treeText(t, f.sessions.dir),
				"log":         logs.String(),
			} {
				if strings.Contains(text, tc.mark) {
					t.Errorf("%s names the server (%s): %s", where, tc.mark, text)
				}
			}
			if !strings.Contains(logs.String(), tc.text) {
				t.Fatalf("the log saw no failure: the check above would prove nothing: %s", logs.String())
			}
		})
	}
}

// E4. A new chat refused because every record slot is taken by a running
// chat makes no scratch folder.
func TestNativeChatAtTheSessionLimitLeavesNoFolder(t *testing.T) {
	f := newNativeChatFixture(t)
	f.sessions.mu.Lock()
	for i := 0; len(f.sessions.records) < maxChatSessions; i++ {
		f.sessions.records[fmt.Sprintf("dolu-%d", i)] = &chatSession{active: true}
	}
	f.sessions.mu.Unlock()
	workspaceBefore, _ := os.ReadDir(f.sessions.workspace)
	recordsBefore := chatRecordFiles(t, f.sessions)

	for i := 0; i < 3; i++ {
		rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"workdir": nil}))
		if rec.Code == http.StatusOK {
			t.Fatalf("a chat past the limit started: %s", rec.Body.String())
		}
	}
	if got, _ := os.ReadDir(f.sessions.workspace); len(got) != len(workspaceBefore) {
		t.Fatalf("scratch folders %d, before %d", len(got), len(workspaceBefore))
	}
	if got := chatRecordFiles(t, f.sessions); strings.Join(got, ",") != strings.Join(recordsBefore, ",") {
		t.Fatalf("records %v, before %v", got, recordsBefore)
	}
	if f.llm.count() != 0 {
		t.Fatalf("provider requests %d", f.llm.count())
	}
}
