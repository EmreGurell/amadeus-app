package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/engine"
	"amadeus/internal/receipt"
)

// lockedBuffer is a log destination tests read while the gateway writes.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureLog sends the standard logger to a buffer for the test.
func captureLog(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	prev := log.Writer()
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return buf
}

// recordingRequestLog keeps every request log record as JSON.
type recordingRequestLog struct {
	mu   sync.Mutex
	text []string
}

func (r *recordingRequestLog) RecordRequest(_ context.Context, rec harness.RequestRecord) (string, error) {
	data, _ := json.Marshal(rec)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.text = append(r.text, string(data))
	return fmt.Sprint(len(r.text)), nil
}

func (r *recordingRequestLog) RecordResponse(_ context.Context, _ string, rec harness.ResponseRecord) error {
	data, _ := json.Marshal(rec)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.text = append(r.text, string(data))
	return nil
}

func (r *recordingRequestLog) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.text, "\n")
}

// treeText is every file under dir, concatenated.
func treeText(t *testing.T, dir string) string {
	t.Helper()
	var out strings.Builder
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&fs.ModeNamedPipe != 0 {
			return nil
		}
		data, _ := os.ReadFile(path)
		out.WriteString(path + "\n" + string(data) + "\n")
		return nil
	})
	return out.String()
}

// D1. A request that never reaches the server names what failed, not the
// URL: a base URL's path may carry a secret redact.Text does not know. The
// mark in the path reaches no event, replay, receipt, request log record,
// saved conversation, chat record or log line.
func TestNativeChatTransportErrorHidesTheBaseURL(t *testing.T) {
	f := newNativeChatFixture(t)
	const mark = "yol-gizli-isaret-5150"
	// TLS to a plain HTTP server: a transport failure that is final (no
	// retries), with a *url.Error naming the whole URL.
	u, _ := url.Parse(f.llmURL)
	base := "https://" + u.Host + "/" + mark + "/v1"
	account := fmt.Sprintf(`{"id":"oc-yol","brand":"openai-compat","auth":"api-key","api_key":%q,"active":true,"base_url":%q}`, nativeTestKey, base)
	if rec := f.do(t, http.MethodPost, "/v1/accounts", account); rec.Code != http.StatusCreated {
		t.Fatalf("account: %d %s", rec.Code, rec.Body.String())
	}
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "pasifae", Name: "Pasifae", Brand: "openai-compat", Engine: agents.EngineNative, AccountID: "oc-yol", Model: "vendor/m"}); err != nil {
		t.Fatal(err)
	}
	receipts := t.TempDir()
	f.deps.Engine.Receipts = receipt.NewWriter(receipts)
	requests := &recordingRequestLog{}
	f.deps.Engine.RequestLog = requests
	logs := captureLog(t)

	s := f.start(t, map[string]any{"agent_id": "pasifae"})
	session := s.expect(t, "session")[0]
	rest := s.rest(t)
	errs := eventsOfTypeTurn(rest, "error")
	if len(errs) != 1 || !strings.Contains(errs[0].Message, "sunucuya ulaşılamadı") {
		t.Fatalf("after session: %s %+v", turnEventTypes(rest), errs)
	}
	if strings.TrimSpace(requests.String()) == "" || treeText(t, receipts) == "" {
		t.Fatal("the request log or the receipts saw nothing: the check below would prove nothing")
	}
	var events strings.Builder
	for _, ev := range s.events {
		data, _ := json.Marshal(ev)
		events.Write(data)
	}
	replay := f.do(t, http.MethodGet, "/v1/chat/turns/"+s.turnID+"/events", "")
	store, _ := f.sessions.nativeConversations()
	for where, text := range map[string]string{
		"events":      events.String(),
		"replay":      replay.Body.String(),
		"receipts":    treeText(t, receipts),
		"request log": requests.String(),
		"chat store":  treeText(t, f.sessions.dir),
		"log":         logs.String(),
	} {
		if strings.Contains(text, mark) {
			t.Errorf("%s carries the base URL's path: %s", where, text)
		}
		assertNoKey(t, where, text)
	}
	if saved := f.conversation(t, session.SessionID); len(saved) != 2 {
		t.Fatalf("saved %+v", saved)
	}
	if _, err := os.Stat(filepath.Join(store.Dir(), session.SessionID+".json")); err != nil {
		t.Fatal(err)
	}
}

// chatRecordFiles is the chat store's record and alias files.
func chatRecordFiles(t *testing.T, s *ChatStreamSessions) []string {
	t.Helper()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}

// D4. A turn whose loop cannot be built (here: the account's key is gone) is
// answered before the stream opens, with the error, and a new chat leaves
// nothing behind: no record, alias, conversation or scratch folder.
func TestNativeChatBuildFailureIsAnHTTPErrorAndLeavesNothing(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseText("merhaba"))
	first := f.start(t, nil)
	session := first.expect(t, "session")[0]
	first.rest(t)
	recordsBefore := chatRecordFiles(t, f.sessions)

	keys, _ := os.ReadDir(f.secrets)
	for _, k := range keys {
		if err := os.RemoveAll(filepath.Join(f.secrets, k.Name())); err != nil {
			t.Fatal(err)
		}
	}
	// What fails is Build, after the record was made: the agent and its
	// account still resolve.
	if _, _, _, err := f.deps.Engine.Resolve(engine.Request{AgentID: "kirke"}); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	workspaceBefore, _ := os.ReadDir(f.sessions.workspace)
	store, _ := f.sessions.nativeConversations()
	conversationsBefore, _ := os.ReadDir(store.Dir())

	for name, extra := range map[string]map[string]any{
		"new chat":         {"workdir": nil, "prompt": "ilk mesaj"},
		"new chat, folder": {"prompt": "ilk mesaj"},
		"resumed chat":     {"cli_session_id": session.CLISessionID, "prompt": "ikinci"},
	} {
		rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(extra))
		if rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) == "" {
			t.Fatalf("%s: %d %q", name, rec.Code, rec.Body.String())
		}
		assertNoKey(t, name, rec.Body.String())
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
	f.sessions.mu.Lock()
	records := len(f.sessions.records)
	f.sessions.mu.Unlock()
	if records != 1 {
		t.Fatalf("in-memory records %d", records)
	}
	// The resumed chat is untouched and not left busy.
	if saved := f.conversation(t, session.SessionID); len(saved) != 2 {
		t.Fatalf("saved %+v", saved)
	}
	if !f.deps.startSession(session.SessionID) {
		t.Fatal("a refused turn left the session running")
	}
	f.deps.finishSession(session.SessionID)
	if f.llm.count() != 1 {
		t.Fatalf("a refused turn reached the provider: %d", f.llm.count())
	}
}

// breakConversations makes the native conversation store unwritable (its
// directory becomes a file) until the returned func puts it back.
func breakConversations(t *testing.T, f *nativeChatFixture) func() {
	t.Helper()
	store, _ := f.sessions.nativeConversations()
	dir := store.Dir()
	if err := os.Rename(dir, dir+".kenarda"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("dizin değil"), 0o600); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(dir+".kenarda", dir); err != nil {
			t.Fatal(err)
		}
	}
}

// D5. A turn whose conversation cannot be saved says so in its one error
// event (with what else ended the turn), ends without done, and the chat is
// not resumed from the stale conversation: 409, also after a restart.
func TestNativeChatSaveFailureReachesTheClient(t *testing.T) {
	for name, tc := range map[string]struct {
		reply     func(http.ResponseWriter)
		alsoNamed string
	}{
		"turn succeeded": {sseText("tamam"), ""},
		"turn failed":    {llmStatus(http.StatusBadRequest, `{"error":{"message":"bozuk istek"}}`), "HTTP 400"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newNativeChatFixture(t)
			f.llm.queue(sseText("merhaba"))
			first := f.start(t, nil)
			session := first.expect(t, "session")[0]
			first.rest(t)
			before := f.conversation(t, session.SessionID)

			broken := make(chan struct{})
			f.llm.queue(func(w http.ResponseWriter) {
				<-broken
				tc.reply(w)
			})
			s := f.start(t, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "ikinci"})
			s.expect(t, "session")
			restore := breakConversations(t, f)
			close(broken)
			rest := s.rest(t)
			errs := eventsOfTypeTurn(rest, "error")
			if len(errs) != 1 || len(eventsOfTypeTurn(rest, "done")) != 0 {
				t.Fatalf("after session: %s", turnEventTypes(rest))
			}
			if !strings.Contains(errs[0].Message, errNativeChatHistoryNotSaved) || !strings.Contains(errs[0].Message, tc.alsoNamed) {
				t.Fatalf("error %q", errs[0].Message)
			}
			restore()

			if got := f.conversation(t, session.SessionID); len(got) != len(before) {
				t.Fatalf("conversation changed: %+v", got)
			}
			resume := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"cli_session_id": session.CLISessionID, "prompt": "üçüncü"}))
			if resume.Code != http.StatusConflict || !strings.Contains(resume.Body.String(), errNativeChatUnsaved.Error()) {
				t.Fatalf("resume: %d %s", resume.Code, resume.Body.String())
			}
			// A restarted gateway reads the mark from the record.
			restarted, err := NewChatStreamSessions(filepath.Dir(f.sessions.dir))
			if err != nil {
				t.Fatal(err)
			}
			account, _ := f.deps.Engine.Accounts.Resolve("oc-1")
			_, err = restarted.acquireNative(chatStreamRequest{AgentID: "kirke", Brand: "openai-compat", CLISessionID: session.CLISessionID, WorkDir: f.workDir}, nil, fixedNativeAccount(account))
			if err != errNativeChatUnsaved {
				t.Fatalf("after restart: %v", err)
			}
			if f.llm.count() != 2 {
				t.Fatalf("provider requests %d", f.llm.count())
			}
		})
	}
}
