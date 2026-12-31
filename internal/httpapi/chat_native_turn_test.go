package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/tools"
	"amadeus/internal/turnregistry"
)

// nativeTestKey is the account's key. The fake provider quotes it back in its
// errors, so a leak anywhere shows.
const nativeTestKey = "sk-yerel-gizli-anahtar-0123456789"

// fakeLLM is an OpenAI compatible server: every /chat/completions request is
// recorded and answered by the next reply in line.
type fakeLLM struct {
	mu       sync.Mutex
	requests []llmRequest
	// raws are the requests' bodies as they came (H3.6d).
	raws    []string
	replies []func(w http.ResponseWriter)
	auth    []string
	// models is the GET /models answer (H3.6b); empty answers 404.
	// modelLists counts the requests for it.
	models     string
	modelLists int
	// ollamaCaps, when set, makes this an Ollama server behind its OpenAI
	// compatible API (K5): /api/version answers, /api/show states each
	// model's capabilities (a model missing here gets HTTP 500).
	ollamaCaps map[string][]string
}

type llmRequest struct {
	Model    string       `json:"model"`
	Messages []llmMessage `json:"messages"`
}

type llmMessage struct {
	Role       string `json:"role"`
	Content    any    `json:"content"`
	ToolCallID string `json:"tool_call_id"`
	ToolCalls  []struct {
		ID       string `json:"id"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tool_calls"`
}

func (m llmMessage) text() string {
	s, _ := m.Content.(string)
	return s
}

func (l *fakeLLM) queue(replies ...func(w http.ResponseWriter)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.replies = append(l.replies, replies...)
}

func (l *fakeLLM) request(t *testing.T, i int) llmRequest {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if i >= len(l.requests) {
		t.Fatalf("provider got %d requests, want more than %d", len(l.requests), i)
	}
	return l.requests[i]
}

func (l *fakeLLM) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.requests)
}

func (l *fakeLLM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	ollamaCaps := l.ollamaCaps
	l.mu.Unlock()
	if ollamaCaps != nil && (r.URL.Path == "/api/version" || r.URL.Path == "/api/show") {
		if r.URL.Path == "/api/version" {
			fmt.Fprint(w, `{"version":"0.13.0"}`)
			return
		}
		var show struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&show)
		caps, ok := ollamaCaps[show.Model]
		if !ok {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"capabilities": caps})
		return
	}
	if strings.HasSuffix(r.URL.Path, "/models") {
		l.mu.Lock()
		models := l.models
		l.modelLists++
		l.mu.Unlock()
		if models == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, models)
		return
	}
	if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		http.NotFound(w, r)
		return
	}
	var req llmRequest
	data, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(data, &req)
	l.mu.Lock()
	l.requests = append(l.requests, req)
	l.raws = append(l.raws, string(data))
	l.auth = append(l.auth, r.Header.Get("Authorization"))
	var reply func(http.ResponseWriter)
	if len(l.replies) > 0 {
		reply, l.replies = l.replies[0], l.replies[1:]
	}
	l.mu.Unlock()
	if reply == nil {
		http.Error(w, "no reply queued", http.StatusTeapot)
		return
	}
	reply(w)
}

func sseText(text string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": text}}}})
		fmt.Fprintf(w, "data: %s\n\n", chunk)
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":3}}`+"\n\ndata: [DONE]\n\n")
	}
}

type llmCall struct{ id, name, args string }

func sseTools(calls ...llmCall) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		var wire []any
		for i, c := range calls {
			wire = append(wire, map[string]any{"index": i, "id": c.id, "type": "function", "function": map[string]any{"name": c.name, "arguments": c.args}})
		}
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": wire}}}})
		fmt.Fprintf(w, "data: %s\n\n", chunk)
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
	}
}

func llmStatus(status int, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}
}

type nativeChatFixture struct {
	*harnessFixture
	llm      *fakeLLM
	llmURL   string
	server   *httptest.Server
	sessions *ChatStreamSessions
	secrets  string
	// attachments is the chat attachment store, inside a "proj" folder of
	// its own (attachmentsParent), the way the local launcher keeps it in the
	// project folder.
	attachments       *AttachmentStore
	attachmentsParent string
}

func newNativeChatFixture(t *testing.T, opts ...HandlerOption) *nativeChatFixture {
	t.Helper()
	llm := &fakeLLM{}
	llmServer := httptest.NewServer(llm)
	t.Cleanup(llmServer.Close)
	sessions, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	secrets := t.TempDir()
	attachmentsParent := filepath.Join(t.TempDir(), "proj")
	attachmentStore, err := NewAttachmentStore(filepath.Join(attachmentsParent, "attachments"))
	if err != nil {
		t.Fatal(err)
	}
	f := newHarnessFixture(t, "http://127.0.0.1:1", append([]HandlerOption{WithSecretsDir(secrets), WithChatStreamSessions(sessions),
		WithAttachmentStore(attachmentStore)}, opts...)...)
	f.deps.Engine.SecretsDir = secrets
	for _, a := range []agents.Agent{
		{ID: "kirke", Name: "Kirke", Brand: "openai-compat", Engine: agents.EngineNative, AccountID: "oc-1", Model: "vendor/m"},
		{ID: "medea", Name: "Medea", Brand: "openai-compat", Engine: agents.EngineNative, AccountID: "oc-1", Model: "vendor/m"},
	} {
		if err := f.deps.Engine.Agents.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"oc-1", "oc-2"} {
		account := fmt.Sprintf(`{"id":%q,"brand":"openai-compat","auth":"api-key","api_key":%q,"active":true,"base_url":%q}`, id, nativeTestKey, llmServer.URL+"/v1")
		if rec := f.do(t, http.MethodPost, "/v1/accounts", account); rec.Code != http.StatusCreated {
			t.Fatalf("account %s: %d %s", id, rec.Code, rec.Body.String())
		}
	}
	server := httptest.NewServer(f.handler)
	t.Cleanup(server.Close)
	// No poppler unless a test installs fake ones (H3.6e): the PDF answers
	// do not depend on the machine.
	t.Cleanup(tools.SetPDFToolDirsForTest([]string{t.TempDir()}))
	return &nativeChatFixture{harnessFixture: f, llm: llm, llmURL: llmServer.URL, server: server, sessions: sessions, secrets: secrets,
		attachments: attachmentStore, attachmentsParent: attachmentsParent}
}

// nativeStream is one open /v1/chat/stream response.
type nativeStream struct {
	turnID  string
	decoder *json.Decoder
	cancel  context.CancelFunc
	events  []turnregistry.Event
}

func (f *nativeChatFixture) body(extra map[string]any) string {
	body := map[string]any{"agent_id": "kirke", "prompt": "selam", "workdir": f.workDir, "wait_for_account": true}
	for k, v := range extra {
		if v == nil {
			delete(body, k)
			continue
		}
		body[k] = v
	}
	data, _ := json.Marshal(body)
	return string(data)
}

func (f *nativeChatFixture) start(t *testing.T, extra map[string]any) *nativeStream {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.server.URL+"/v1/chat/stream", strings.NewReader(f.body(extra)))
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	if res.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(res.Body)
		t.Fatalf("chat status %d: %s", res.StatusCode, data)
	}
	return &nativeStream{turnID: res.Header.Get("X-Amadeus-Turn-Id"), decoder: json.NewDecoder(res.Body), cancel: cancel}
}

func (s *nativeStream) next(t *testing.T) turnregistry.Event {
	t.Helper()
	var ev turnregistry.Event
	if err := s.decoder.Decode(&ev); err != nil {
		t.Fatalf("after %s: %v", turnEventTypes(s.events), err)
	}
	s.events = append(s.events, ev)
	return ev
}

// expect reads the next events and checks their types. A goal's notice and the
// turn's session come from two goroutines: a "session", "notice" pair may arrive
// the other way round and is returned in the asked order.
func (s *nativeStream) expect(t *testing.T, types ...string) []turnregistry.Event {
	t.Helper()
	var out []turnregistry.Event
	var early *turnregistry.Event
	for i, want := range types {
		var ev turnregistry.Event
		if early != nil {
			ev, early = *early, nil
		} else {
			ev = s.next(t)
		}
		if want == "session" && ev.Type == "notice" && i+1 < len(types) && types[i+1] == "notice" {
			first := ev
			ev, early = s.next(t), &first
		}
		if ev.Type != want {
			t.Fatalf("event %d is %s (%+v), want %s; so far %s", len(s.events), ev.Type, ev.StreamEvent, want, turnEventTypes(s.events))
		}
		out = append(out, ev)
	}
	return out
}

// rest reads the stream to its end.
func (s *nativeStream) rest(t *testing.T) []turnregistry.Event {
	t.Helper()
	start := len(s.events)
	for {
		var ev turnregistry.Event
		err := s.decoder.Decode(&ev)
		if err == io.EOF {
			return s.events[start:]
		}
		if err != nil {
			t.Fatalf("stream did not end cleanly after %s: %v", turnEventTypes(s.events), err)
		}
		s.events = append(s.events, ev)
	}
}

func turnEventTypes(events []turnregistry.Event) string {
	types := make([]string, 0, len(events))
	for _, ev := range events {
		types = append(types, ev.Type)
	}
	return strings.Join(types, ",")
}

func (f *nativeChatFixture) decide(t *testing.T, approvalID, decision string) {
	t.Helper()
	if rec := f.do(t, http.MethodPost, "/v1/harness/approvals/"+approvalID, `{"decision":"`+decision+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("decision %s: %d %s", decision, rec.Code, rec.Body.String())
	}
}

func (f *nativeChatFixture) cancelTurn(t *testing.T, turnID string) {
	t.Helper()
	if rec := f.do(t, http.MethodPost, "/v1/chat/turns/"+turnID+"/cancel", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("cancel: %d %s", rec.Code, rec.Body.String())
	}
}

func (f *nativeChatFixture) conversation(t *testing.T, sessionID string) []harness.Message {
	t.Helper()
	store, err := f.sessions.nativeConversations()
	if err != nil {
		t.Fatal(err)
	}
	messages, err := store.Load(sessionID)
	if err != nil {
		t.Fatalf("conversation of %s: %v", sessionID, err)
	}
	return messages
}

// assertValidHistory: every tool call the provider is sent has its result
// right after it, and every result answers a call.
func assertValidHistory(t *testing.T, req llmRequest) {
	t.Helper()
	open := map[string]bool{}
	for i, m := range req.Messages {
		switch m.Role {
		case "tool":
			if !open[m.ToolCallID] {
				t.Fatalf("message %d answers no open call: %+v", i, req.Messages)
			}
			delete(open, m.ToolCallID)
		default:
			if len(open) > 0 {
				t.Fatalf("message %d (%s) follows unanswered calls %v", i, m.Role, open)
			}
			for _, c := range m.ToolCalls {
				open[c.ID] = true
			}
		}
	}
	if len(open) > 0 {
		t.Fatalf("history ends with unanswered calls %v", open)
	}
}

func assertNoKey(t *testing.T, where, text string) {
	t.Helper()
	if strings.Contains(text, nativeTestKey) || strings.Contains(text, nativeTestKey[8:]) {
		t.Fatalf("%s carries the key: %s", where, text)
	}
}

// 1. A plain turn: session, text, done; saved; the next turn resumes it and
// the provider reads the earlier messages.
func TestNativeChatTextTurnAndResume(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseText("merhaba"), sseText("yine merhaba"))

	s := f.start(t, nil)
	if s.turnID == "" {
		t.Fatal("no turn id")
	}
	events := s.expect(t, "session", "text", "done")
	session, text, done := events[0], events[1], events[2]
	if !room_IsChat(session.SessionID) || session.CLISessionID == "" || !chatForkIDPattern.MatchString(session.CLISessionID) {
		t.Fatalf("session event %+v", session.StreamEvent)
	}
	if text.Delta != "merhaba" || text.SessionID != session.SessionID {
		t.Fatalf("text %+v", text.StreamEvent)
	}
	if done.CLISessionID != session.CLISessionID || done.InputTokens != 11 || done.OutputTokens != 3 {
		t.Fatalf("done %+v", done.StreamEvent)
	}
	if rest := s.rest(t); len(rest) != 0 {
		t.Fatalf("after done: %s", turnEventTypes(rest))
	}
	saved := f.conversation(t, session.SessionID)
	if len(saved) != 2 || saved[0].Content != "selam" || saved[1].Content != "merhaba" {
		t.Fatalf("saved %+v", saved)
	}
	// Nothing went to the harness conversations or the pending store.
	if _, err := f.conversations.Load(session.SessionID); err == nil {
		t.Fatal("main chat conversation is in the harness store")
	}

	s2 := f.start(t, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "nasılsın"})
	events = s2.expect(t, "session", "text", "done")
	if events[0].SessionID != session.SessionID || events[0].CLISessionID != session.CLISessionID {
		t.Fatalf("resumed into another chat: %+v", events[0].StreamEvent)
	}
	s2.rest(t)
	req := f.llm.request(t, 1)
	var roles []string
	for _, m := range req.Messages {
		if m.Role != "system" {
			roles = append(roles, m.Role+":"+m.text())
		}
	}
	if got := strings.Join(roles, "|"); got != "user:selam|assistant:merhaba|user:nasılsın" {
		t.Fatalf("second request history %q", got)
	}
	if req.Model != "vendor/m" || f.llm.auth[1] != "Bearer "+nativeTestKey {
		t.Fatalf("request model %q", req.Model)
	}
	if got := f.conversation(t, session.SessionID); len(got) != 4 {
		t.Fatalf("saved after resume: %d messages", len(got))
	}
}

// The chat's folder feeds the turn as on a CLI chat: its instruction file
// reaches the model, and a chat without a folder gets a scratch folder of its
// own that later turns keep.
func TestNativeChatFolder(t *testing.T) {
	f := newNativeChatFixture(t)
	if err := os.WriteFile(filepath.Join(f.workDir, "AGENTS.md"), []byte("Proje kuralı: her zaman kısa yaz."), 0o600); err != nil {
		t.Fatal(err)
	}
	f.llm.queue(sseText("tamam"))
	s := f.start(t, nil)
	s.expect(t, "session", "text", "done")
	s.rest(t)
	if system := f.llm.request(t, 0).Messages[0]; system.Role != "system" || !strings.Contains(system.text(), "her zaman kısa yaz") {
		t.Fatalf("system message %+v", system)
	}

	f.llm.queue(sseTools(llmCall{"call_w", "Write", `{"path":"not.txt","content":"x"}`}), sseText("yazdım"), sseText("yine"))
	scratch := f.start(t, map[string]any{"workdir": nil})
	events := scratch.expect(t, "session", "tool_use", "approval_request")
	f.decide(t, events[2].ApprovalID, "once")
	scratch.rest(t)
	matches, _ := filepath.Glob(filepath.Join(f.sessions.workspace, events[0].SessionID, "not.txt"))
	if len(matches) != 1 {
		t.Fatalf("scratch write not in the chat's own folder")
	}
	again := f.start(t, map[string]any{"workdir": nil, "cli_session_id": events[0].CLISessionID})
	again.expect(t, "session", "text", "done")
	again.rest(t)
	// Another folder on a resumed chat is refused, as on a CLI chat.
	moved := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"cli_session_id": events[0].CLISessionID}))
	if moved.Code != http.StatusConflict {
		t.Fatalf("folder changed: %d %s", moved.Code, moved.Body.String())
	}
}

func room_IsChat(id string) bool { return strings.HasPrefix(id, "chat-") }

// 2. A tool call asks, runs on approval and is refused on deny; the model
// reads either outcome. No pending file: the approval ends with the turn.
func TestNativeChatToolApproval(t *testing.T) {
	for _, decision := range []string{"once", "deny"} {
		t.Run(decision, func(t *testing.T) {
			f := newNativeChatFixture(t)
			f.llm.queue(sseTools(llmCall{"call_w", "Write", `{"path":"yeni.txt","content":"onaylı"}`}), sseText("bitti"))
			s := f.start(t, nil)
			events := s.expect(t, "session", "tool_use", "approval_request")
			asked := events[2]
			if asked.Tool != "Write" || asked.ApprovalID == "" || asked.SessionID != events[0].SessionID {
				t.Fatalf("approval %+v", asked.StreamEvent)
			}
			if pending, _ := f.pending.List(); len(pending) != 0 {
				t.Fatalf("native chat approval was kept on disk: %+v", pending)
			}
			listing := f.do(t, http.MethodGet, "/v1/chat/turns", "")
			if !strings.Contains(listing.Body.String(), `"awaiting_approval":{"count":1`) {
				t.Fatalf("turn listing %s", listing.Body.String())
			}
			path := filepath.Join(f.workDir, "yeni.txt")
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("file written before the decision: %v", err)
			}
			f.decide(t, asked.ApprovalID, decision)
			events = s.expect(t, "approval.decided", "tool_result", "text", "done")
			if events[0].Decision != decision || events[0].ApprovalID != asked.ApprovalID {
				t.Fatalf("decided %+v", events[0].StreamEvent)
			}
			if events[1].IsError != (decision == "deny") || events[1].CallID != "call_w" {
				t.Fatalf("result %+v", events[1].StreamEvent)
			}
			s.rest(t)
			data, err := os.ReadFile(path)
			if decision == "once" && (err != nil || string(data) != "onaylı") {
				t.Fatalf("approved write: %q %v", data, err)
			}
			if decision == "deny" && !os.IsNotExist(err) {
				t.Fatalf("denied write ran: %v", err)
			}
			req := f.llm.request(t, 1)
			assertValidHistory(t, req)
			last := req.Messages[len(req.Messages)-1]
			if last.Role != "tool" || last.ToolCallID != "call_w" || strings.Contains(last.text(), "reddetti") != (decision == "deny") {
				t.Fatalf("model read %+v", last)
			}
		})
	}
}

// 3a. Stopped while the approval waits: the card is withdrawn, the tool never
// runs, a late answer finds nothing, the conversation is saved with the call
// closed, and the next turn sends the provider a valid history.
func TestNativeChatStopWhileApprovalWaits(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseTools(llmCall{"call_w", "Write", `{"path":"durdu.txt","content":"x"}`}), sseText("tamam"))
	s := f.start(t, nil)
	events := s.expect(t, "session", "tool_use", "approval_request")
	session, asked := events[0], events[2]
	f.cancelTurn(t, s.turnID)
	rest := s.rest(t)
	withdrawn := false
	for _, ev := range rest {
		if ev.Type == "approval.decided" && ev.ApprovalID == asked.ApprovalID && ev.Decision == approvalCanceledDecision {
			withdrawn = true
		}
		if ev.Type == "done" {
			t.Fatalf("stopped turn ended with done: %s", turnEventTypes(rest))
		}
	}
	if !withdrawn {
		t.Fatalf("after stop: %s", turnEventTypes(rest))
	}
	assertStoppedLikeACLIChat(t, f, s.turnID, rest)
	// The stop asked the provider nothing more (the live run showed a request
	// on the dead context, reported as "sunucuya ulaşılamadı").
	if f.llm.count() != 1 {
		t.Fatalf("provider requests after the stop: %d", f.llm.count())
	}
	if rec := f.do(t, http.MethodPost, "/v1/harness/approvals/"+asked.ApprovalID, `{"decision":"once"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("late decision: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(f.workDir, "durdu.txt")); !os.IsNotExist(err) {
		t.Fatalf("stopped write ran: %v", err)
	}
	saved := f.conversation(t, session.SessionID)
	if len(saved) != 4 || saved[1].Role != harness.RoleAssistant || saved[2].Role != harness.RoleTool || saved[2].ToolCallID != "call_w" ||
		saved[3].Role != harness.RoleAssistant || saved[3].Content != harness.InterruptedByUserNote {
		t.Fatalf("saved %+v", saved)
	}

	s2 := f.start(t, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "devam"})
	s2.expect(t, "session", "text", "done")
	s2.rest(t)
	req := f.llm.request(t, 1)
	assertValidHistory(t, req)
	assertRoles(t, req, "user|assistant|tool|assistant|user")
}

// assertStoppedLikeACLIChat: a stopped turn ends as a CLI chat's does - one
// error event with the context's own text, which the client shows as
// stopped (chat-journal-read.ts), and the turn listed as cancelled.
func assertStoppedLikeACLIChat(t *testing.T, f *nativeChatFixture, turnID string, events []turnregistry.Event) {
	t.Helper()
	errs := eventsOfTypeTurn(events, "error")
	if len(errs) != 1 || errs[0].Message != context.Canceled.Error() {
		t.Fatalf("stop ended with %s: %+v", turnEventTypes(events), errs)
	}
	listing := f.do(t, http.MethodGet, "/v1/chat/turns", "")
	if !strings.Contains(listing.Body.String(), `"turn_id":"`+turnID+`"`) || !strings.Contains(listing.Body.String(), `"state":"cancelled"`) {
		t.Fatalf("turn listing %s", listing.Body.String())
	}
}

// assertRoles: the roles of the request's non-system messages, in order.
func assertRoles(t *testing.T, req llmRequest, want string) {
	t.Helper()
	var roles []string
	for _, m := range req.Messages {
		if m.Role != "system" {
			roles = append(roles, m.Role)
		}
	}
	if got := strings.Join(roles, "|"); got != want {
		t.Fatalf("request roles %s, want %s", got, want)
	}
}

// 3b. Stopped while an approved tool runs: that call keeps its result, the
// call after it never runs and is closed as such.
func TestNativeChatStopWhileToolRuns(t *testing.T) {
	f := newNativeChatFixture(t)
	// The command says it started through a fifo before it sleeps: the stop
	// is sent once the tool really runs, not after a guessed wait.
	fifo := filepath.Join(f.workDir, "basladi.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	running := make(chan struct{})
	go func() {
		defer close(running)
		_, _ = os.ReadFile(fifo) // returns once the command has written and closed it
	}()
	f.llm.queue(sseTools(
		llmCall{"call_b", "Bash", `{"command":"printf x > basladi.fifo; sleep 30"}`},
		llmCall{"call_w", "Write", `{"path":"sonra.txt","content":"x"}`},
	), sseText("tamam"))
	s := f.start(t, nil)
	events := s.expect(t, "session", "tool_use", "approval_request")
	session := events[0]
	f.decide(t, events[2].ApprovalID, "once")
	s.expect(t, "approval.decided")
	select {
	case <-running:
	case <-time.After(15 * time.Second):
		t.Fatal("the command never started")
	}
	f.cancelTurn(t, s.turnID)
	rest := s.rest(t)
	if len(eventsOfTypeTurn(rest, "tool_result")) != 1 {
		t.Fatalf("after stop: %s", turnEventTypes(rest))
	}
	assertStoppedLikeACLIChat(t, f, s.turnID, rest)
	if _, err := os.Stat(filepath.Join(f.workDir, "sonra.txt")); !os.IsNotExist(err) {
		t.Fatalf("call after the stop ran: %v", err)
	}
	saved := f.conversation(t, session.SessionID)
	if len(saved) != 5 {
		t.Fatalf("saved %d messages: %+v", len(saved), saved)
	}
	if saved[2].ToolCallID != "call_b" || saved[3].ToolCallID != "call_w" || saved[3].Content != harness.UnansweredToolOutput || !saved[3].IsError {
		t.Fatalf("results %+v / %+v", saved[2], saved[3])
	}
	if saved[4].Role != harness.RoleAssistant || saved[4].Content != harness.InterruptedByUserNote {
		t.Fatalf("note %+v", saved[4])
	}
	if f.llm.count() != 1 {
		t.Fatalf("provider requests after the stop: %d", f.llm.count())
	}
	s2 := f.start(t, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "devam"})
	s2.expect(t, "session", "text", "done")
	s2.rest(t)
	req := f.llm.request(t, 1)
	assertValidHistory(t, req)
	assertRoles(t, req, "user|assistant|tool|tool|assistant|user")
}

// 3c. Stopped while the response streams: no provider error, and the
// conversation keeps the text the client saw, then the note, so the next
// turn's request is user, assistant, user and the model answers the new
// message (the live run: with user, user it answered the stopped one).
func TestNativeChatStopWhileResponseStreams(t *testing.T) {
	f := newNativeChatFixture(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.llm.queue(func(w http.ResponseWriter) {
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "1, 2, 3"}}}})
		fmt.Fprintf(w, "data: %s\n\n", chunk)
		w.(http.Flusher).Flush()
		<-release // the rest never comes before the stop
	}, sseText("devam"))
	s := f.start(t, map[string]any{"prompt": "1'den 200'e say"})
	session := s.expect(t, "session", "text")[0]
	f.cancelTurn(t, s.turnID)
	rest := s.rest(t)
	assertStoppedLikeACLIChat(t, f, s.turnID, rest)
	for _, ev := range s.events {
		if strings.Contains(ev.Message, "sunucuya") {
			t.Fatalf("a stop read as a provider error: %+v", ev.StreamEvent)
		}
	}
	saved := f.conversation(t, session.SessionID)
	if len(saved) != 2 || saved[1].Role != harness.RoleAssistant || saved[1].Content != "1, 2, 3\n\n"+harness.InterruptedByUserNote {
		t.Fatalf("saved %+v", saved)
	}

	s2 := f.start(t, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "yalnız 'devam' yaz"})
	s2.expect(t, "session", "text", "done")
	s2.rest(t)
	req := f.llm.request(t, 1)
	assertRoles(t, req, "user|assistant|user")
	if got := req.Messages[len(req.Messages)-2].text(); !strings.Contains(got, harness.InterruptedByUserNote) {
		t.Fatalf("the model did not read the note: %q", got)
	}
}

func eventsOfTypeTurn(events []turnregistry.Event, typ string) []turnregistry.Event {
	var out []turnregistry.Event
	for _, ev := range events {
		if ev.Type == typ {
			out = append(out, ev)
		}
	}
	return out
}

// doneTokens are the tokens a goal counts for a turn's events: its done
// events' input, output and cache-write tokens.
func doneTokens(events []turnregistry.Event) int64 {
	var n int64
	for _, ev := range eventsOfTypeTurn(events, "done") {
		n += int64(ev.InputTokens + ev.OutputTokens + ev.CacheCreationInputTokens)
	}
	return n
}

// 4. A provider error: one error event, the key masked everywhere, the turn
// saved so the next one carries the prompt.
func TestNativeChatProviderErrorIsOneMaskedEvent(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(llmStatus(http.StatusBadRequest, `{"error":{"message":"bu anahtar geçersiz: `+nativeTestKey+`"}}`), sseText("şimdi oldu"))
	s := f.start(t, nil)
	session := s.expect(t, "session")[0]
	rest := s.rest(t)
	if turnEventTypes(rest) != "error" {
		t.Fatalf("after session: %s", turnEventTypes(rest))
	}
	if !strings.Contains(rest[0].Message, "HTTP 400") {
		t.Fatalf("error %q", rest[0].Message)
	}
	for _, ev := range s.events {
		data, _ := json.Marshal(ev)
		assertNoKey(t, "event", string(data))
	}
	saved := f.conversation(t, session.SessionID)
	if len(saved) != 2 || saved[0].Content != "selam" || saved[1].Role != harness.RoleAssistant || saved[1].Content != harness.InterruptedByErrorNote {
		t.Fatalf("saved %+v", saved)
	}
	store, _ := f.sessions.nativeConversations()
	data, _ := os.ReadFile(filepath.Join(store.Dir(), session.SessionID+".json"))
	assertNoKey(t, "conversation", string(data))
	replay := f.do(t, http.MethodGet, "/v1/chat/turns/"+s.turnID+"/events", "")
	assertNoKey(t, "replay", replay.Body.String())

	s2 := f.start(t, map[string]any{"cli_session_id": session.CLISessionID, "prompt": "tekrar"})
	s2.expect(t, "session", "text", "done")
	s2.rest(t)
	req := f.llm.request(t, 1)
	var users []string
	for _, m := range req.Messages {
		if m.Role == "user" {
			users = append(users, m.text())
		}
	}
	if strings.Join(users, "|") != "selam|tekrar" {
		t.Fatalf("users %q", users)
	}
	assertRoles(t, req, "user|assistant|user")
}

// 5. One turn per chat; no resuming a chat without its conversation; no
// resuming on another account or endpoint.
func TestNativeChatConflicts(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseTools(llmCall{"call_w", "Write", `{"path":"a.txt","content":"x"}`}), sseText("tamam"))
	s := f.start(t, nil)
	events := s.expect(t, "session", "tool_use", "approval_request")
	session := events[0]

	second := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"cli_session_id": session.CLISessionID, "prompt": "ikinci"}))
	if second.Code != http.StatusConflict {
		t.Fatalf("concurrent turn: %d %s", second.Code, second.Body.String())
	}
	if f.deps.startSession(session.SessionID) {
		t.Fatal("the harness single flight did not see the running chat")
	}
	harnessTurn := f.do(t, http.MethodPost, "/v1/harness/stream", fmt.Sprintf(`{"prompt":"x","session_id":%q,"agent_id":"kirke","workdir":%q}`, session.SessionID, f.workDir))
	if harnessTurn.Code != http.StatusConflict {
		t.Fatalf("harness turn on the chat's session: %d %s", harnessTurn.Code, harnessTurn.Body.String())
	}
	f.decide(t, events[2].ApprovalID, "once")
	s.rest(t)
	if f.llm.count() != 2 {
		t.Fatalf("provider requests %d", f.llm.count())
	}

	// Another agent cannot take the chat over.
	other := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"agent_id": "medea", "cli_session_id": session.CLISessionID}))
	if other.Code != http.StatusConflict {
		t.Fatalf("other agent: %d %s", other.Code, other.Body.String())
	}
	// A chat the gateway never named.
	unknown := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"cli_session_id": "11111111-2222-4333-8444-555555555555"}))
	if unknown.Code != http.StatusConflict || !strings.Contains(unknown.Body.String(), "model geçmişi bulunamadı") {
		t.Fatalf("unknown chat: %d %s", unknown.Code, unknown.Body.String())
	}
	for _, bad := range []string{"../../etc/passwd", "chat-" + strings.TrimPrefix(session.SessionID, "chat-")} {
		rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"cli_session_id": bad}))
		if rec.Code != http.StatusConflict {
			t.Fatalf("cli_session_id %q: %d %s", bad, rec.Code, rec.Body.String())
		}
	}

	// The agent moved to another account: the chat stays on its own, which
	// is still usable (H3.2c: no conflict).
	agent, _ := f.deps.Engine.Agents.Resolve("kirke")
	agent.AccountID = "oc-2"
	if err := f.deps.Engine.Agents.Update(agent.ID, agent); err != nil {
		t.Fatal(err)
	}
	f.llm.queue(sseText("hâlâ aynı hesap"))
	moved := f.start(t, map[string]any{"cli_session_id": session.CLISessionID})
	if done := moved.expect(t, "session", "text", "done")[2]; done.Account != "oc-1" {
		t.Fatalf("moved agent: done %+v", done.StreamEvent)
	}
	moved.rest(t)
	if got := nativeRecordOf(t, f, session.CLISessionID).AccountID; got != "oc-1" {
		t.Fatalf("record account %q", got)
	}
	agent.AccountID = "oc-1"
	if err := f.deps.Engine.Agents.Update(agent.ID, agent); err != nil {
		t.Fatal(err)
	}
	// Every account now sends its requests to another server: none can
	// serve the chat at its endpoint.
	account, _ := f.deps.Engine.Accounts.Resolve("oc-1")
	accountTwo, _ := f.deps.Engine.Accounts.Resolve("oc-2")
	account.BaseURL = "http://127.0.0.1:1/v1"
	accountTwo.BaseURL = "http://127.0.0.1:1/v1"
	if err := f.deps.Engine.Accounts.ReplaceAll([]accounts.Account{account, accountTwo}); err != nil {
		t.Fatal(err)
	}
	endpoint := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"cli_session_id": session.CLISessionID}))
	if endpoint.Code != http.StatusConflict || !strings.Contains(endpoint.Body.String(), "hesap değiştiği için") {
		t.Fatalf("endpoint changed: %d %s", endpoint.Code, endpoint.Body.String())
	}
	if f.llm.count() != 3 {
		t.Fatalf("a refused turn reached the provider: %d requests", f.llm.count())
	}
}

// 5b. A chat whose conversation file is gone is not quietly restarted.
func TestNativeChatMissingConversationIsAnError(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseText("merhaba"))
	s := f.start(t, nil)
	session := s.expect(t, "session")[0]
	s.rest(t)
	store, _ := f.sessions.nativeConversations()
	if err := store.Remove(session.SessionID); err != nil {
		t.Fatal(err)
	}
	rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(map[string]any{"cli_session_id": session.CLISessionID}))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "model geçmişi bulunamadı") {
		t.Fatalf("missing conversation: %d %s", rec.Code, rec.Body.String())
	}
	if f.llm.count() != 1 {
		t.Fatalf("provider requests %d", f.llm.count())
	}
	// The refused turn left the chat usable for nothing else either: still
	// no conversation was made up for it.
	if _, err := store.Load(session.SessionID); err == nil {
		t.Fatal("an empty conversation was created")
	}
	// And the chat is not left busy.
	if !f.deps.startSession(session.SessionID) {
		t.Fatal("refused turn left the session running")
	}
	f.deps.finishSession(session.SessionID)
}

// 6. A client that drops off reads the turn back from the registry, all of
// it, in order.
func TestNativeChatReconnectReadsEveryEvent(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseTools(llmCall{"call_w", "Write", `{"path":"a.txt","content":"x"}`}), sseText("tamam"))
	s := f.start(t, nil)
	first := s.expect(t, "session", "tool_use", "approval_request")
	s.cancel() // the client goes away; the turn goes on
	f.decide(t, first[2].ApprovalID, "once")

	// The events endpoint follows a running turn to its end, so one request
	// reads all of it, however long the turn still takes.
	rec := f.do(t, http.MethodGet, "/v1/chat/turns/"+s.turnID+"/events?after=0", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("replay: %d %s", rec.Code, rec.Body.String())
	}
	all := decodeTurnEvents(t, rec.Body.String())
	if got := turnEventTypes(all); got != "session,tool_use,approval_request,approval.decided,tool_result,text,done" {
		t.Fatalf("replayed %s", got)
	}
	for i, ev := range all {
		if ev.Seq != uint64(i+1) || ev.SessionID != first[0].SessionID {
			t.Fatalf("event %d: seq %d session %q", i, ev.Seq, ev.SessionID)
		}
	}
	after := f.do(t, http.MethodGet, fmt.Sprintf("/v1/chat/turns/%s/events?after=%d", s.turnID, first[2].Seq), "")
	if got := turnEventTypes(decodeTurnEvents(t, after.Body.String())); got != "approval.decided,tool_result,text,done" {
		t.Fatalf("after the card: %s", got)
	}
}

func decodeTurnEvents(t *testing.T, body string) []turnregistry.Event {
	t.Helper()
	var out []turnregistry.Event
	for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
		if line == "" {
			continue
		}
		var ev turnregistry.Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatal(err)
		}
		out = append(out, ev)
	}
	return out
}

// 7. What a native chat cannot do yet is refused in words, before anything
// runs, without echoing what was sent.
func TestNativeChatRefusals(t *testing.T) {
	f := newNativeChatFixture(t)
	f.llm.queue(sseText("merhaba"))
	s := f.start(t, nil)
	session := s.expect(t, "session")[0]
	s.rest(t)
	const secretPrompt = "gizli soru metni 4242"
	for name, tc := range map[string]struct {
		extra  map[string]any
		status int
		want   string
	}{
		"attachments": {map[string]any{"attachments": []string{"att-1"}}, http.StatusBadRequest, "bilinmeyen veya silinmiş ek"},
		// Plan mode is no longer refused (H3.6g: chat_native_plan_test.go).
		// A compaction is no longer refused (H3.6c: chat_native_compact_test.go).
		// H3.6d: an effort is taken, but this endpoint lists no levels.
		"effort": {map[string]any{"effort": "high"}, http.StatusBadRequest, "efor düzeyleri okunamadı"},
		"fast":   {map[string]any{"fast": true}, http.StatusBadRequest, "fast cannot be used with agent_id"},
	} {
		extra := map[string]any{"prompt": secretPrompt}
		for k, v := range tc.extra {
			extra[k] = v
		}
		rec := f.do(t, http.MethodPost, "/v1/chat/stream", f.body(extra))
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.want) || strings.Contains(rec.Body.String(), secretPrompt) {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
		assertNoKey(t, name, rec.Body.String())
	}
	if f.llm.count() != 1 {
		t.Fatalf("a refused turn reached the provider: %d", f.llm.count())
	}

	// A message given to the running turn, while an approval waits, joins it
	// at the tool boundary once the call is answered (H3.6c).
	f.llm.queue(sseTools(llmCall{"call_w", "Write", `{"path":"a.txt","content":"x"}`}), sseText("tamam"))
	run := f.start(t, map[string]any{"cli_session_id": session.CLISessionID})
	asked := run.expect(t, "session", "tool_use", "approval_request")[2]
	input := f.do(t, http.MethodPost, "/v1/chat/turns/"+run.turnID+"/input", `{"client_message_id":"m1","prompt":"bir de şu"}`)
	if input.Code != http.StatusAccepted {
		t.Fatalf("mid-turn message: %d %s", input.Code, input.Body.String())
	}
	f.decide(t, asked.ApprovalID, "deny")
	if um := eventsOfTypeTurn(run.rest(t), "user_message"); len(um) != 1 || um[0].InputID != "m1" {
		t.Fatalf("mid-turn message events %+v", um)
	}
}

// 8. claude/codex agents never take the native path, whatever their engine.
// A turn the registry never starts (shutting down): a new chat leaves nothing
// behind (record, alias, conversation, scratch folder), a resumed one keeps its
// record and conversation, loses the mark and runs its next turn.
func TestNativeChatTurnTheRegistryRefuses(t *testing.T) {
	f := newNativeChatFixture(t)
	cli, sessionID := f.firstTurn(t)
	recordsBefore := chatRecordFiles(t, f.sessions)
	recordBefore := recordFile(t, f, cli)
	workspaceBefore, _ := os.ReadDir(f.sessions.workspace)
	store, _ := f.sessions.nativeConversations()
	conversationsBefore, _ := os.ReadDir(store.Dir())
	// The same gateway with a turn registry that starts nothing any more.
	registry := turnregistry.New()
	registry.Shutdown()
	shut := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t),
		f.deps.Engine.Agents, testRoomsDeps(t), testSkillsDeps(t), f.deps.Engine.Accounts, testAccountAuthDeps(t), f.deps,
		WithSecretsDir(f.secrets), WithChatStreamSessions(f.sessions), WithTurnRegistry(registry))

	for name, extra := range map[string]map[string]any{
		"new chat":         {"workdir": nil, "prompt": "ilk"},
		"new chat, folder": {"prompt": "ilk"},
		"resumed chat":     {"cli_session_id": cli, "prompt": "ikinci"},
	} {
		rec := httptest.NewRecorder()
		shut.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(f.body(extra))))
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), turnregistry.ErrClosed.Error()) {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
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
	if _, err := os.Stat(f.workDir); err != nil {
		t.Fatalf("the chosen folder: %v", err)
	}

	if got := recordFile(t, f, cli); got != recordBefore || strings.Contains(got, "history_unsaved") {
		t.Fatalf("record %s, before %s", got, recordBefore)
	}
	if saved := f.conversation(t, sessionID); len(saved) != 2 {
		t.Fatalf("saved %+v", saved)
	}
	if !f.deps.startSession(sessionID) {
		t.Fatal("a refused turn left the session running")
	}
	f.deps.finishSession(sessionID)
	if f.llm.count() != 1 {
		t.Fatalf("a refused turn reached the provider: %d", f.llm.count())
	}
	f.llm.queue(sseText("tamam"))
	s := f.start(t, map[string]any{"cli_session_id": cli, "prompt": "ikinci"})
	s.expect(t, "session")
	if rest := s.rest(t); len(eventsOfTypeTurn(rest, "done")) != 1 {
		t.Fatalf("resume %s", turnEventTypes(rest))
	}
	assertRoles(t, f.llm.request(t, 1), "user|assistant|user")
}

func TestNativeChatTargetIsAPIBrandsOnly(t *testing.T) {
	f := newNativeChatFixture(t)
	deps := chatStreamDeps{harness: f.deps, sessions: f.sessions}
	for _, tc := range []struct {
		body chatStreamRequest
		want bool
	}{
		{chatStreamRequest{AgentID: "kirke", Brand: "openai-compat"}, true},
		{chatStreamRequest{AgentID: "x", Brand: "openrouter"}, true},
		{chatStreamRequest{AgentID: "x", Brand: "claude"}, false},
		{chatStreamRequest{AgentID: "x", Brand: "codex"}, false},
		{chatStreamRequest{AgentID: "x", Brand: "ollama"}, false},
		{chatStreamRequest{Brand: "openai-compat"}, false},
	} {
		if got := deps.nativeChatTarget(tc.body); got != tc.want {
			t.Errorf("%+v: %v", tc.body, got)
		}
	}
	if (chatStreamDeps{harness: f.deps}).nativeChatTarget(chatStreamRequest{AgentID: "kirke", Brand: "openai-compat"}) {
		t.Error("native without a chat store")
	}
	// A claude agent on the native engine is a CLI chat turn still: it needs
	// the bridge and its session storage, as before.
	if err := f.deps.Engine.Agents.Add(agents.Agent{ID: "claude-native", Name: "C", Brand: "claude", Engine: agents.EngineNative}); err != nil {
		t.Fatal(err)
	}
	turn, err := (chatStreamDeps{harness: f.deps, agents: f.deps.Engine.Agents}).turn(chatStreamRequest{AgentID: "claude-native", Prompt: "x"}, func() {})
	if err == nil || (turn != nil && turn.native != nil) || !strings.Contains(err.Error(), "approval bridge and session storage must be configured") {
		t.Fatalf("claude agent: turn %+v err %v", turn, err)
	}
}
