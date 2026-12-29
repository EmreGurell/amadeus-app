package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/engine"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

var errChatStreamFakeExec = errors.New("fake exec failure")

// fakeStreamExecutor embeds the package's existing fakeExecutor (Run, for
// the plain Executor interface) and adds RunStream - RouteStream type-
// asserts the configured Executor to router.StreamExecutor, so a fake used
// with handleChatStream needs both, same reasoning as router package's own
// fakeStreamExecutor.
type fakeStreamExecutor struct {
	fakeExecutor
	events       []router.StreamEvent
	result       router.Result
	err          error
	gotWorkDir   string
	gotAccountID string
	gotArgs      []string
	gotAgent     *agents.Agent
	calls        int
	accountIDs   []string
	results      []router.Result
	eventsByCall [][]router.StreamEvent
}

func TestAttachGeneratedImageEventReturnsRetrievableAttachment(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "generated.png")
	writeAttachmentTestPNG(t, source)

	event := attachGeneratedImageEvent(router.StreamEvent{
		Type: "image_generation", Status: "completed", CallID: "call-image", ImagePath: source,
	}, store)
	if event.Status != "completed" || event.CallID != "call-image" || event.Attachment == nil || event.ImagePath != "" {
		t.Fatalf("completed event metadata is incomplete")
	}
	if event.Attachment.Kind != "image" || event.Attachment.Width != 2 || event.Attachment.Height != 3 {
		t.Fatalf("attachment dimensions or kind are incorrect")
	}
	if attachment, err := store.Get(event.Attachment.ID); err != nil || !attachment.Attached {
		t.Fatalf("stored generated attachment is unavailable or unbound: err=%v", err)
	}

	recorder := httptest.NewRecorder()
	store.handleGet(recorder, event.Attachment.ID, true, "")
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("attachment GET status=%d content-type=%q", recorder.Code, recorder.Header().Get("Content-Type"))
	}
	if recorder.Body.Len() != int(event.Attachment.Size) {
		t.Fatalf("attachment GET body size=%d want=%d", recorder.Body.Len(), event.Attachment.Size)
	}

	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(encoded, &payload); err != nil {
		t.Fatal(err)
	}
	if _, exists := payload["image_path"]; exists {
		t.Fatal("private source path was serialized")
	}
	attachment, ok := payload["attachment"].(map[string]any)
	if !ok || len(attachment) != 7 {
		t.Fatalf("serialized attachment fields = %v", payload["attachment"])
	}
	for _, key := range []string{"id", "name", "kind", "mime", "size", "width", "height"} {
		if _, exists := attachment[key]; !exists {
			t.Fatalf("serialized attachment is missing %q", key)
		}
	}
	if _, exists := payload["message"]; exists {
		t.Fatal("completed event unexpectedly contains a message")
	}
}

func TestAttachGeneratedImageEventUsesSafeFailureMessage(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "invalid.png")
	if err := os.WriteFile(source, []byte("not a png"), 0600); err != nil {
		t.Fatal(err)
	}
	event := attachGeneratedImageEvent(router.StreamEvent{
		Type: "image_generation", Status: "completed", CallID: "call-image", ImagePath: source,
	}, store)
	if event.Status != "failed" || event.Message != "Görsel oluşturulamadı." || event.Attachment != nil || event.ImagePath != "" {
		t.Fatalf("invalid image failure event is not sanitized")
	}
}

func TestChatStreamRetainsAllGeneratedImagesUntilAckWhenWriterFails(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	firstImage := filepath.Join(t.TempDir(), "first.png")
	secondImage := filepath.Join(t.TempDir(), "second.png")
	writeAttachmentTestPNG(t, firstImage)
	writeAttachmentTestPNG(t, secondImage)
	h, r := durableTestHandler(t, func(_ context.Context, emit func(router.StreamEvent)) (router.Result, error) {
		emit(router.StreamEvent{Type: "image_generation", Status: "completed", ImagePath: firstImage})
		emit(router.StreamEvent{Type: "image_generation", Status: "completed", ImagePath: secondImage})
		return router.Result{}, nil
	}, store)
	w := &failingChatStreamResponseWriter{}
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(`{"brand":"gemini","prompt":"draw"}`)))
	waitTurn(t, r)
	entries, err := os.ReadDir(store.root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("images lost before ack: %d", len(entries))
	}
	if w := turnRequest(h, "POST", "/v1/chat/turns/"+w.Header().Get("X-Amadeus-Turn-Id")+"/ack", ""); w.Code != 204 {
		t.Fatal(w.Code)
	}
	entries, err = os.ReadDir(store.root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatal("unreceived images leaked after ack")
	}
}

type failingChatStreamResponseWriter struct {
	header http.Header
}

func (w *failingChatStreamResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (*failingChatStreamResponseWriter) WriteHeader(int) {}

func (*failingChatStreamResponseWriter) Write([]byte) (int, error) {
	return 0, errors.New("response writer failed")
}

func (*failingChatStreamResponseWriter) Flush() {}

func (f *fakeStreamExecutor) RunStream(_ context.Context, account accounts.Account, _ string, args []string, workDir string, _ string, agent *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	f.gotWorkDir = workDir
	f.gotAccountID = account.ID
	f.gotArgs = append([]string(nil), args...)
	if agent != nil {
		copyAgent := *agent
		if agent.UserProfile != nil {
			profile := *agent.UserProfile
			copyAgent.UserProfile = &profile
		}
		f.gotAgent = &copyAgent
	}
	f.accountIDs = append(f.accountIDs, account.ID)
	call := f.calls
	f.calls++
	events := f.events
	if f.eventsByCall != nil {
		events = nil
		if call < len(f.eventsByCall) {
			events = f.eventsByCall[call]
		}
	}
	for _, e := range events {
		onEvent(e)
	}
	result := f.result
	if call < len(f.results) {
		result = f.results[call]
	}
	return result, f.err
}

// testChatStreamHandler supplies the same approval and session dependencies as
// gateway startup, while only the provider CLI is replaced by the test router.
func testChatStreamHandler(t *testing.T, r *router.Router, agentTables ...*agents.Table) http.Handler {
	return testChatStreamHandlerWithAttachmentStore(t, r, nil, agentTables...)
}

func testChatStreamHandlerWithAttachmentStore(t *testing.T, r *router.Router, store *AttachmentStore, agentTables ...*agents.Table) http.Handler {
	t.Helper()
	f := newHarnessFixture(t, "http://127.0.0.1:1")
	t.Cleanup(func() {
		if err := f.events.Close(); err != nil {
			t.Errorf("close event store: %v", err)
		}
	})
	sessions, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatalf("NewChatStreamSessions: %v", err)
	}
	var agentTable *agents.Table
	if len(agentTables) > 0 {
		agentTable = agentTables[0]
	}
	// A test may return with a turn still running (parked on a card, say): the
	// turns end before the stores above close (cleanups run last in, first out).
	registry := turnregistry.New()
	t.Cleanup(registry.Shutdown)
	return NewHandler(r, testVaultStore(t), "", testMemDeps(t), agentTable, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), f.deps,
		WithChatStreamSessions(sessions), WithAttachmentStore(store), WithTurnRegistry(registry))
}

func TestChatStreamLoadsProjectInstructionsIntoIdentity(t *testing.T) {
	projectCalls, sourceCalls := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet {
			t.Errorf("project request = %s %s", req.Method, req.URL.Path)
		}
		if got := req.Header.Get("Authorization"); got != "Bearer dashboard-test-token" {
			t.Errorf("project Authorization = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		var body string
		switch req.URL.Path {
		case "/chat-projects/64":
			projectCalls++
			body = `{"id":64,"name":"Backend project","instructions":"Use the project conventions."}`
		case "/chat-projects/64/sources":
			sourceCalls++
			body = `[{"id":14,"title":"Review guide","kind":"text","status":"ready","summary":"Check the release notes."}]`
		default:
			t.Errorf("unexpected project path: %s", req.URL.Path)
			body = `[]`
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Errorf("write project response: %v", err)
		}
	}))
	defer server.Close()

	profileStore := agents.NewUserProfileStore(filepath.Join(t.TempDir(), "user-profile.json"))
	if err := profileStore.Save(agents.UserProfile{Nickname: "Ada", Instructions: "User-level rule."}); err != nil {
		t.Fatal(err)
	}
	exec := &fakeStreamExecutor{}
	r := testRouter(t, exec,
		router.WithUserProfileStore(profileStore),
		router.WithProjectInstructions(agents.NewProjectInstructionsClient(server.URL, "dashboard-test-token")),
	)
	h := testChatStreamHandler(t, r)
	for turn := 0; turn < 2; turn++ {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(`{"brand":"claude","prompt":"review","chat_project_id":64}`))
		response := httptest.NewRecorder()
		h.ServeHTTP(response, req)
		if response.Code != http.StatusOK {
			t.Fatalf("turn %d chat status=%d project reads=%d source reads=%d body=%s", turn, response.Code, projectCalls, sourceCalls, response.Body.String())
		}
	}
	if projectCalls != 2 || sourceCalls != 2 {
		t.Fatalf("project reads=%d source reads=%d, want one of each per turn", projectCalls, sourceCalls)
	}
	if exec.gotAgent == nil || exec.gotAgent.UserProfile == nil {
		t.Fatal("stream invocation did not receive identity context")
	}
	identity := agents.RuntimeContext(*exec.gotAgent)
	projectBlock := "Project instructions (from the Amadeus project \"Backend project\"):\nUse the project conventions."
	sourceBlock := "Project sources (1 available in the Amadeus project \"Backend project\"). Search them with ProjectSourcesSearch or open one with ProjectSourcesRead"
	if !strings.Contains(identity, projectBlock) || !strings.Contains(identity, sourceBlock) || !strings.Contains(identity, "User's instructions for Amadeus:\nUser-level rule.") {
		t.Fatalf("stream identity missing user or project context: %q", identity)
	}
	if strings.Index(identity, "User-level rule.") > strings.Index(identity, projectBlock) || strings.Index(identity, projectBlock) > strings.Index(identity, sourceBlock) {
		t.Fatalf("project instructions did not follow the user profile: %q", identity)
	}
}

func TestChatStreamOmitsEmptyProjectInstructions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body := `{"id":65,"name":"Empty project","instructions":"  "}`
		if req.URL.Path == "/chat-projects/65/sources" {
			body = `[]`
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Errorf("write project response: %v", err)
		}
	}))
	defer server.Close()

	exec := &fakeStreamExecutor{}
	r := testRouter(t, exec, router.WithProjectInstructions(agents.NewProjectInstructionsClient(server.URL, "")))
	h := testChatStreamHandler(t, r)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(`{"brand":"claude","prompt":"hello","chat_project_id":65}`))
	response := httptest.NewRecorder()
	h.ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("chat status=%d body=%s", response.Code, response.Body.String())
	}
	if exec.gotAgent != nil && exec.gotAgent.UserProfile != nil && strings.Contains(agents.RuntimeContext(*exec.gotAgent), "Project instructions") {
		t.Fatalf("empty project instructions created an identity block: %q", agents.RuntimeContext(*exec.gotAgent))
	}
}

func TestChatStreamSourceIndexFailureDoesNotStopTurn(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.URL.Path == "/chat-projects/66/sources" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"id":66,"name":"Instructions stay","instructions":"Keep these rules."}`))
	}))
	defer server.Close()

	exec := &fakeStreamExecutor{}
	r := testRouter(t, exec, router.WithProjectInstructions(agents.NewProjectInstructionsClient(server.URL, "")))
	h := testChatStreamHandler(t, r)
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(`{"brand":"claude","prompt":"hello","chat_project_id":66}`))
	response := httptest.NewRecorder()
	h.ServeHTTP(response, request)
	if response.Code != http.StatusOK || exec.calls != 1 {
		t.Fatalf("source index failure stopped turn: status=%d calls=%d body=%s", response.Code, exec.calls, response.Body.String())
	}
	if exec.gotAgent == nil || !strings.Contains(agents.RuntimeContext(*exec.gotAgent), "Keep these rules.") || strings.Contains(agents.RuntimeContext(*exec.gotAgent), "Project sources") {
		t.Fatalf("source index failure changed instruction context: %#v", exec.gotAgent)
	}
}

func TestChatTurnCarriesProjectIDToRouter(t *testing.T) {
	projectID := 67
	turn := &chatTurn{body: chatStreamRequest{Brand: "claude", ChatProjectID: &projectID}}
	req := turn.request()
	if req.ChatProjectID == nil || *req.ChatProjectID != projectID {
		t.Fatalf("stream request ChatProjectID = %v, want %d", req.ChatProjectID, projectID)
	}
}

func TestChatStreamProjectReadErrorsStopBeforeProviderStart(t *testing.T) {
	cases := []struct {
		name       string
		statusCode int
		configure  bool
		wantStatus int
		wantError  string
	}{
		{name: "backend not configured", wantStatus: http.StatusBadGateway, wantError: "Proje talimatları okunamadı; backend'e ulaşılamıyor."},
		{name: "project not found", statusCode: http.StatusNotFound, configure: true, wantStatus: http.StatusNotFound, wantError: "Proje bulunamadı."},
		{name: "backend failed", statusCode: http.StatusServiceUnavailable, configure: true, wantStatus: http.StatusBadGateway, wantError: "Proje talimatları okunamadı; backend'e ulaşılamıyor."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exec := &fakeStreamExecutor{}
			var opts []router.Option
			var server *httptest.Server
			if tc.configure {
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tc.statusCode)
				}))
				defer server.Close()
				opts = append(opts, router.WithProjectInstructions(agents.NewProjectInstructionsClient(server.URL, "")))
			}
			h := testChatStreamHandler(t, testRouter(t, exec, opts...))
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/stream", strings.NewReader(`{"brand":"claude","prompt":"hello","chat_project_id":64}`))
			response := httptest.NewRecorder()
			h.ServeHTTP(response, req)
			if response.Code != tc.wantStatus || !strings.Contains(response.Body.String(), tc.wantError) {
				t.Fatalf("chat response = %d %s", response.Code, response.Body.String())
			}
			if exec.calls != 0 {
				t.Fatalf("provider started %d times after project read failure", exec.calls)
			}
		})
	}
}

func TestChatTurnSelectedCodexAgentAndRawBrandKeepSeparateTargets(t *testing.T) {
	sessions, err := NewChatStreamSessions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	roster := agents.New()
	if err := roster.Add(agents.Agent{ID: "codex-reviewer", Name: "Codex reviewer", Brand: "codex"}); err != nil {
		t.Fatal(err)
	}
	deps := chatStreamDeps{
		harness:  &HarnessDeps{Engine: &engine.Deps{}, Broker: approval.NewBroker()},
		sessions: sessions,
		agents:   roster,
	}

	selected, err := deps.turn(chatStreamRequest{AgentID: "codex-reviewer", Prompt: "review"}, func() {})
	if err != nil {
		t.Fatal(err)
	}
	if selected.brand != "codex" || selected.body.Brand != "codex" || selected.session.Target != "agent:codex-reviewer" {
		t.Fatalf("selected Codex turn = brand:%q body:%+v session:%+v", selected.brand, selected.body, selected.session.chatMetadata)
	}
	selected.close()

	raw, err := deps.turn(chatStreamRequest{Brand: "codex", Prompt: "hello"}, func() {})
	if err != nil {
		t.Fatal(err)
	}
	if raw.brand != "codex" || raw.session.Target != "brand:codex" {
		t.Fatalf("raw Codex turn = brand:%q session:%+v", raw.brand, raw.session.chatMetadata)
	}
	raw.close()
}

func decodeNDJSON(t *testing.T, body []byte) []router.StreamEvent {
	t.Helper()
	var events []router.StreamEvent
	sc := bufio.NewScanner(bytes.NewReader(body))
	for sc.Scan() {
		line := sc.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e router.StreamEvent
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatalf("decode NDJSON line %q: %v", line, err)
		}
		events = append(events, e)
	}
	return events
}

func TestChatStream_Success(t *testing.T) {
	exec := &fakeStreamExecutor{
		events: []router.StreamEvent{{Type: "text", Delta: "hi"}, {Type: "done", CLISessionID: "s1"}},
		result: router.Result{ExitCode: 0},
	}
	r := testRouter(t, exec)
	h := testChatStreamHandler(t, r)

	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", `{"brand":"claude","prompt":"hi"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/x-ndjson" {
		t.Errorf("Content-Type = %q, want application/x-ndjson", ct)
	}

	events := decodeNDJSON(t, rec.Body.Bytes())
	if len(events) != 2 || events[0].Type != "text" || events[1].Type != "done" {
		t.Fatalf("unexpected events: %+v", events)
	}
}

func TestChatStream_CodexEffortReachesCLI(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // no personal skills to disable
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "codex-one", Brand: "codex", Command: "codex", Active: true}); err != nil {
		t.Fatal(err)
	}
	exec := &fakeStreamExecutor{events: []router.StreamEvent{{Type: "done"}}}
	r := router.New(pool, exec, receipt.NewWriter(t.TempDir()))
	h := testChatStreamHandler(t, r)
	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream",
		`{"brand":"codex","prompt":"hi","effort":"ultra"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	want := []string{"-c", "model_reasoning_effort=ultra"}
	assertCodexBridgeArgs(t, exec.gotArgs, want)
}

func TestChatStream_CodexImageGenMonitoringFallsBackToPlainStream(t *testing.T) {
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "codex-one", Brand: "codex", Command: "codex", Active: true}); err != nil {
		t.Fatal(err)
	}
	exec := &fakeStreamExecutor{events: []router.StreamEvent{{Type: "text", Delta: "hi"}, {Type: "done", CLISessionID: "s1"}}}
	r := router.New(pool, exec, receipt.NewWriter(t.TempDir()))
	h := testChatStreamHandler(t, r)
	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", `{"brand":"codex","prompt":"hi"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/x-ndjson" {
		t.Fatalf("Content-Type = %q, want application/x-ndjson", ct)
	}
	if exec.calls != 1 {
		t.Fatalf("RunStream calls = %d, want 1", exec.calls)
	}
	events := decodeNDJSON(t, rec.Body.Bytes())
	if len(events) != 2 || events[0].Type != "text" || events[1].Type != "done" {
		t.Fatalf("events = %+v, want normal text and done events", events)
	}
	for _, event := range events {
		if event.Type == "image_generation" {
			t.Fatal("unsupported image generation monitoring published an image_generation event")
		}
	}
}

func newCodexUntrustedWorkdirHTTPTestRouter(t *testing.T) *router.Router {
	t.Helper()
	pool := accounts.New()
	for _, id := range []string{"codex-1", "codex-2"} {
		if err := pool.Add(accounts.Account{ID: id, Brand: "codex", Command: "codex", Active: true}); err != nil {
			t.Fatalf("add account: %v", err)
		}
	}
	result := router.Result{ExitCode: 1, Stderr: router.CodexUntrustedWorkdirStderrSignature}
	exec := &fakeExecutor{result: result}
	return router.New(pool, exec, receipt.NewWriter(t.TempDir()))
}

func TestCodexUntrustedWorkdirUsesSafeHTTPErrorBodies(t *testing.T) {
	r := newCodexUntrustedWorkdirHTTPTestRouter(t)
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		handleRoute(w, req, r)
	})
	rec := doRequest(t, h, http.MethodPost, "/v1/route", `{"brand":"codex","prompt":"hi"}`, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", rec.Code, rec.Body.String())
	}
	var routeBody errorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &routeBody); err != nil {
		t.Fatalf("decode route error body: %v", err)
	}
	if routeBody.Error != router.ErrCodexUntrustedWorkdir.Error() {
		t.Fatalf("route error body = %q, want safe message %q", routeBody.Error, router.ErrCodexUntrustedWorkdir.Error())
	}

	rec = httptest.NewRecorder()
	writeChatStreamError(rec, router.ErrCodexUntrustedWorkdir)
	var streamBody errorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &streamBody); err != nil {
		t.Fatalf("decode stream error body: %v", err)
	}
	if rec.Code != http.StatusInternalServerError || streamBody.Error != router.ErrCodexUntrustedWorkdir.Error() {
		t.Fatalf("stream status/body = %d/%q, want 500/%q", rec.Code, streamBody.Error, router.ErrCodexUntrustedWorkdir.Error())
	}
}

func TestChatStream_CodexRejectsUnsafeAgentArgsBeforeCLI(t *testing.T) {
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "codex-one", Brand: "codex", Command: "codex", Active: true}); err != nil {
		t.Fatal(err)
	}
	roster := agents.New()
	if err := roster.Add(agents.Agent{
		ID: "unsafe-codex", Name: "Unsafe Codex", Brand: "codex",
		ExtraArgs: []string{"-c", `mcp_servers.personal.url="http://127.0.0.1:7777"`},
	}); err != nil {
		t.Fatal(err)
	}
	exec := &fakeStreamExecutor{}
	r := router.New(pool, exec, receipt.NewWriter(t.TempDir()), router.WithAgents(roster))
	h := testChatStreamHandler(t, r, roster)
	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", `{"agent_id":"unsafe-codex","prompt":"hi"}`, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "approval bridge") {
		t.Fatalf("unsafe Codex turn = %d %s, want 400 rejected by the allowlist", rec.Code, rec.Body.String())
	}
	if exec.calls != 0 {
		t.Fatalf("unsafe Codex args reached CLI %d times", exec.calls)
	}
}

func TestChatStream_FastReachesSupportedProviderCLI(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // no personal skills to disable
	tests := []struct {
		brand string
		want  []string
	}{
		{brand: "claude"},
		{brand: "codex", want: []string{"-c", "service_tier=priority"}},
	}
	for _, tc := range tests {
		t.Run(tc.brand, func(t *testing.T) {
			pool := accounts.New()
			if err := pool.Add(accounts.Account{
				ID: tc.brand + "-one", Brand: tc.brand, Command: tc.brand, Active: true,
			}); err != nil {
				t.Fatal(err)
			}
			exec := &fakeStreamExecutor{events: []router.StreamEvent{{Type: "done"}}}
			r := router.New(pool, exec, receipt.NewWriter(t.TempDir()))
			h := testChatStreamHandler(t, r)
			rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream",
				`{"brand":"`+tc.brand+`","prompt":"hi","fast":true}`, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			if tc.brand == "claude" {
				settingsFlags := 0
				settingsValueIndex := -1
				for i, arg := range exec.gotArgs {
					if arg == "--settings" {
						settingsFlags++
						if i+1 >= len(exec.gotArgs) {
							t.Fatalf("--settings has no value: %v", exec.gotArgs)
						}
						settingsValueIndex = i + 1
					}
				}
				if settingsFlags != 1 {
					t.Fatalf("--settings flags = %d, want 1; CLI args = %v", settingsFlags, exec.gotArgs)
				}
				var settings map[string]json.RawMessage
				if err := json.Unmarshal([]byte(exec.gotArgs[settingsValueIndex]), &settings); err != nil {
					t.Fatalf("--settings value is not valid JSON: %v", err)
				}
				var fastMode, disableAllHooks bool
				if err := json.Unmarshal(settings["fastMode"], &fastMode); err != nil || !fastMode {
					t.Fatalf("fastMode = %s, want true", settings["fastMode"])
				}
				if err := json.Unmarshal(settings["disableAllHooks"], &disableAllHooks); err != nil || !disableAllHooks {
					t.Fatalf("disableAllHooks = %s, want true", settings["disableAllHooks"])
				}
				var enabledPlugins map[string]json.RawMessage
				if err := json.Unmarshal(settings["enabledPlugins"], &enabledPlugins); err != nil || enabledPlugins == nil {
					t.Fatalf("enabledPlugins = %s, want a JSON object", settings["enabledPlugins"])
				}
				return
			}
			if tc.brand == "codex" {
				assertCodexBridgeArgs(t, exec.gotArgs, tc.want)
			}
		})
	}
}

func assertCodexBridgeArgs(t *testing.T, args, providerArgs []string) {
	t.Helper()
	const bridgeArgCount = 25
	if len(args) != len(providerArgs)+bridgeArgCount || !reflect.DeepEqual(args[:len(providerArgs)], providerArgs) {
		t.Fatalf("Codex args = %v, want provider args %v followed by exactly %d bridge arguments", args, providerArgs, bridgeArgCount)
	}
	bridge := args[len(args)-bridgeArgCount:]
	if bridge[0] != "--ignore-user-config" || bridge[1] != "-c" || bridge[3] != "-c" ||
		!strings.HasPrefix(bridge[4], "mcp_servers.amadeus.http_headers_helper=") ||
		bridge[5] != "-c" || bridge[6] != "mcp_servers.amadeus.default_tools_approval_mode=\"approve\"" ||
		bridge[7] != "-c" || bridge[8] != "mcp_servers.amadeus.tool_timeout_sec=604800" {
		t.Fatalf("Codex bridge suffix = %v, want ignore-user-config, URL override, token headers helper, approval mode, then tool timeout", bridge)
	}
	if isolation := bridge[9:]; !reflect.DeepEqual(isolation, codexBridgeIsolationArgs) {
		t.Fatalf("Codex bridge isolation = %v, want %v", isolation, codexBridgeIsolationArgs)
	}
	if !regexp.MustCompile(`^mcp_servers\.amadeus\.url="http://127\.0\.0\.1:[0-9]+"$`).MatchString(bridge[2]) {
		t.Fatalf("Codex bridge URL override = %q, want a loopback URL on a random port", bridge[2])
	}
}

func TestChatStream_RejectsFastForUnsupportedTargets(t *testing.T) {
	for _, body := range []string{
		`{"brand":"ollama","prompt":"hi","fast":true}`,
		`{"agent_id":"hera","prompt":"hi","fast":true}`,
	} {
		exec := &fakeStreamExecutor{}
		h := testChatStreamHandler(t, testRouter(t, exec))
		rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", body, nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("status = %d, want 400 for %s; body=%s", rec.Code, body, rec.Body.String())
		}
		if exec.calls != 0 {
			t.Errorf("RunStream called %d times for unsupported fast target", exec.calls)
		}
	}
}

func TestChatStream_AccountIDSelectsOllamaAccount(t *testing.T) {
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "ollama-qwen", Brand: "ollama", Command: "ollama", Active: true, Local: true, Model: "qwen3:8b"}); err != nil {
		t.Fatal(err)
	}
	exec := &fakeStreamExecutor{events: []router.StreamEvent{{Type: "done"}}}
	r := router.New(pool, exec, receipt.NewWriter(t.TempDir()))
	h := testChatStreamHandler(t, r)

	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", `{"brand":"ollama","account_id":"ollama-qwen","prompt":"hi"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if exec.calls != 1 || exec.gotAccountID != "ollama-qwen" {
		t.Fatalf("RunStream account = %q after %d call(s), want ollama-qwen once", exec.gotAccountID, exec.calls)
	}
}

func TestChatStream_AccountIDWithAgentReturns400(t *testing.T) {
	exec := &fakeStreamExecutor{}
	r := testRouter(t, exec)
	h := testChatStreamHandler(t, r)

	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", `{"agent_id":"hera","account_id":"claude-1","prompt":"hi"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	if exec.calls != 0 {
		t.Fatalf("RunStream called %d times for agent_id + account_id", exec.calls)
	}
}

func TestChatStream_RejectsUnsupportedEffortValues(t *testing.T) {
	exec := &fakeStreamExecutor{}
	h := testChatStreamHandler(t, testRouter(t, exec))
	requests := []string{
		`{"brand":"claude","prompt":"hi","effort":"HIGH"}`,
		`{"brand":"claude","prompt":"hi","effort":"minimal"}`,
		`{"brand":"claude","prompt":"hi","effort":"ultra"}`,
		`{"brand":"codex","prompt":"hi","effort":"automatic"}`,
	}
	for _, body := range requests {
		rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", body, nil)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "effort") {
			t.Errorf("status/body = %d %q for %s, want invalid effort 400", rec.Code, rec.Body.String(), body)
		}
		if exec.calls != 0 {
			t.Fatalf("RunStream called %d times for invalid effort", exec.calls)
		}
	}
}

func TestValidChatEffortUsesBrandAllowlist(t *testing.T) {
	tests := []struct {
		brand    string
		accepted []string
		rejected []string
	}{
		{brand: "claude", accepted: []string{"low", "medium", "high", "xhigh", "max"}, rejected: []string{"minimal", "ultra"}},
		{brand: "codex", accepted: []string{"low", "minimal", "medium", "high", "xhigh", "max", "ultra"}},
		{brand: "ollama", rejected: []string{"low", "medium", "high"}},
	}
	for _, tc := range tests {
		for _, effort := range tc.accepted {
			if !validChatEffort(tc.brand, effort) {
				t.Errorf("validChatEffort(%q, %q) = false, want true", tc.brand, effort)
			}
		}
		for _, effort := range tc.rejected {
			if validChatEffort(tc.brand, effort) {
				t.Errorf("validChatEffort(%q, %q) = true, want false", tc.brand, effort)
			}
		}
	}
}

func TestChatStream_RejectsEffortForUnsupportedBrand(t *testing.T) {
	exec := &fakeStreamExecutor{}
	h := testChatStreamHandler(t, testRouter(t, exec))
	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream",
		`{"brand":"ollama","prompt":"hi","effort":"high"}`, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "efor seçimini desteklemiyor") {
		t.Fatalf("status/body = %d %q, want unsupported-brand 400", rec.Code, rec.Body.String())
	}
	if exec.calls != 0 {
		t.Fatalf("RunStream called %d times for unsupported-brand effort", exec.calls)
	}
}

func TestChatStream_RejectsEffortForAgentTarget(t *testing.T) {
	exec := &fakeStreamExecutor{}
	h := testChatStreamHandler(t, testRouter(t, exec))
	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream",
		`{"agent_id":"hera","prompt":"hi","effort":"high"}`, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "agent_id") {
		t.Fatalf("status/body = %d %q, want agent target 400", rec.Code, rec.Body.String())
	}
	if exec.calls != 0 {
		t.Fatalf("RunStream called %d times for agent_id effort", exec.calls)
	}
}

func TestChatStream_InvalidAccountIDReturns400(t *testing.T) {
	exec := &fakeStreamExecutor{}
	r := testRouter(t, exec)
	h := testChatStreamHandler(t, r)

	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", `{"brand":"claude","account_id":"missing","prompt":"hi"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	if exec.calls != 0 {
		t.Fatalf("RunStream called %d times for a missing account", exec.calls)
	}
}

func TestChatTurnKeepsAttachmentsPendingWhenCodexProvisioningSkipsCandidate(t *testing.T) {
	store, err := NewAttachmentStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deleteMe, err := store.Upload("delete.txt", "text/plain", strings.NewReader("delete"))
	if err != nil {
		t.Fatal(err)
	}
	cleanupMe, err := store.Upload("cleanup.txt", "text/plain", strings.NewReader("cleanup"))
	if err != nil {
		t.Fatal(err)
	}

	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "codex-1", Brand: "codex", Command: "codex", Active: true}); err != nil {
		t.Fatal(err)
	}
	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{ID: "codex-agent", Name: "Codex Agent", Brand: "codex"}); err != nil {
		t.Fatal(err)
	}
	exec := &fakeStreamExecutor{}
	r := router.New(pool, exec, receipt.NewWriter(t.TempDir()), router.WithAgents(agentTable))
	turn := &chatTurn{
		deps: chatStreamDeps{attachments: store},
		body: chatStreamRequest{
			AgentID: "codex-agent", Brand: "codex", Prompt: "review", Attachments: []string{deleteMe.ID, cleanupMe.ID},
		},
		brand:       "codex",
		attachments: []Attachment{deleteMe, cleanupMe},
	}
	err = r.RouteStream(context.Background(), turn.request(), func(router.StreamEvent) {})
	if !errors.Is(err, router.ErrNoAvailableAccount) {
		t.Fatalf("RouteStream error = %v, want Codex provisioning to skip before execution", err)
	}
	if exec.calls != 0 {
		t.Fatalf("executor calls = %d, want no provider call", exec.calls)
	}
	if err := store.Delete(deleteMe.ID); err != nil {
		t.Fatalf("Delete before send = %v, want pending attachment to remain deletable", err)
	}
	if err := store.CleanupExpired(time.Now().Add(attachmentRetention + time.Second)); err != nil {
		t.Fatalf("CleanupExpired: %v", err)
	}
	if _, err := store.Get(cleanupMe.ID); !errors.Is(err, errAttachmentNotFound) {
		t.Fatalf("expired pending attachment error = %v, want errAttachmentNotFound", err)
	}
}

func TestChatStream_FailsFastForRateLimitedAccountByDefault(t *testing.T) {
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "ollama-qwen", Brand: "ollama", Command: "ollama", Active: true, Local: true, Model: "qwen3:8b"}); err != nil {
		t.Fatal(err)
	}
	exec := &fakeStreamExecutor{
		results:      []router.Result{{ExitCode: 1, Stderr: "rate limit exceeded"}},
		eventsByCall: [][]router.StreamEvent{nil},
	}
	r := router.New(pool, exec, receipt.NewWriter(t.TempDir()),
		router.WithCooldown(100*time.Millisecond), router.WithAccountWaitPollInterval(5*time.Millisecond))
	h := testChatStreamHandler(t, r)

	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", `{"brand":"ollama","account_id":"ollama-qwen","prompt":"hi"}`, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
	if exec.calls != 1 || strings.Contains(rec.Body.String(), "waiting_account") {
		t.Fatalf("calls = %d, response = %s; want one call and no waiting_account event", exec.calls, rec.Body.String())
	}
}

func TestChatStream_WaitsForRateLimitedAccountWhenRequested(t *testing.T) {
	pool := accounts.New()
	for _, account := range []accounts.Account{
		{ID: "ollama-qwen", Brand: "ollama", Command: "ollama", Active: true, Local: true, Model: "qwen3:8b"},
		{ID: "ollama-mistral", Brand: "ollama", Command: "ollama", Active: true, Local: true, Model: "mistral:7b"},
	} {
		if err := pool.Add(account); err != nil {
			t.Fatal(err)
		}
	}
	exec := &fakeStreamExecutor{
		results:      []router.Result{{ExitCode: 1, Stderr: "rate limit exceeded"}, {ExitCode: 0}},
		eventsByCall: [][]router.StreamEvent{nil, {{Type: "done"}}},
	}
	r := router.New(pool, exec, receipt.NewWriter(t.TempDir()),
		router.WithCooldown(20*time.Millisecond), router.WithAccountWaitPollInterval(5*time.Millisecond))
	h := testChatStreamHandler(t, r)

	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", `{"brand":"ollama","account_id":"ollama-qwen","wait_for_account":true,"prompt":"hi"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var sawWaiting bool
	var sawDone bool
	for _, event := range decodeNDJSON(t, rec.Body.Bytes()) {
		sawWaiting = sawWaiting || event.Type == "waiting_account"
		sawDone = sawDone || event.Type == "done"
	}
	if !sawWaiting || !sawDone || exec.calls != 2 || len(exec.accountIDs) != 2 ||
		exec.accountIDs[0] != "ollama-qwen" || exec.accountIDs[1] != "ollama-qwen" {
		t.Fatalf("waiting=%t done=%t accounts=%v; events=%s", sawWaiting, sawDone, exec.accountIDs, rec.Body.String())
	}
}

func TestChatStream_MissingPromptReturns400(t *testing.T) {
	r := testRouter(t, &fakeStreamExecutor{})
	h := testChatStreamHandler(t, r)

	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", `{"brand":"claude"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

func TestChatStream_InvalidJSONReturns400(t *testing.T) {
	r := testRouter(t, &fakeStreamExecutor{})
	h := testChatStreamHandler(t, r)

	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", `not json`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

func TestChatStream_GetNotAllowed(t *testing.T) {
	r := testRouter(t, &fakeStreamExecutor{})
	h := testChatStreamHandler(t, r)

	rec := doRequest(t, h, http.MethodGet, "/v1/chat/stream", "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405; body=%s", rec.Code, rec.Body.String())
	}
}

func TestChatStream_NonexistentWorkdirReturns400(t *testing.T) {
	r := testRouter(t, &fakeStreamExecutor{})
	h := testChatStreamHandler(t, r)

	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", `{"brand":"claude","prompt":"hi","workdir":"/definitely/does/not/exist"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

func TestChatStream_ExistingWorkdirPasses(t *testing.T) {
	exec := &fakeStreamExecutor{
		events: []router.StreamEvent{{Type: "done", CLISessionID: "s1"}},
	}
	r := testRouter(t, exec)
	h := testChatStreamHandler(t, r)

	dir := t.TempDir()
	body, _ := json.Marshal(map[string]string{"brand": "claude", "prompt": "hi", "workdir": dir})
	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", string(body), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
}

func TestExpandHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("os.UserHomeDir unavailable: %v", err)
	}

	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty string is untouched", "", ""},
		{"absolute path is untouched", "/tmp/x", "/tmp/x"},
		{"relative path with no leading ~ is untouched", "Documents/x", "Documents/x"},
		{"bare ~ expands to home", "~", home},
		{"~/ prefix expands and joins", "~/Documents/amadeus", filepath.Join(home, "Documents/amadeus")},
		{"~username (no slash) is left alone - not the same user's home", "~ada", "~ada"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := expandHome(tc.in); got != tc.want {
				t.Errorf("expandHome(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestChatStream_TildeWorkdirIsExpandedToHomeDir(t *testing.T) {
	// Keep the home-directory fixture writable in sandboxed test runs, and
	// canonical so the existing exact workdir assertion also holds on macOS.
	testHome, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", testHome)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("os.UserHomeDir unavailable: %v", err)
	}
	// A real dashboard project.repo_path is always stored as "~/..." (see
	// apps/dashboard/src/ProjectList.tsx's own fixtures) - found live
	// 2026-08-26 that every such workdir 400'd until expandHome existed.
	// Create a real subdirectory under the isolated home.
	sub, err := os.MkdirTemp(home, "amadeus-chat-stream-test-")
	if err != nil {
		t.Skipf("cannot create a temp dir under home: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(sub) })
	rel, err := filepath.Rel(home, sub)
	if err != nil || strings.HasPrefix(rel, "..") {
		t.Fatalf("unexpected: %q is not under home %q", sub, home)
	}

	exec := &fakeStreamExecutor{events: []router.StreamEvent{{Type: "done", CLISessionID: "s1"}}}
	r := testRouter(t, exec)
	h := testChatStreamHandler(t, r)

	body, _ := json.Marshal(map[string]string{"brand": "claude", "prompt": "hi", "workdir": "~/" + rel})
	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", string(body), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if exec.gotWorkDir != sub {
		t.Fatalf("workdir passed to RunStream = %q, want %q", exec.gotWorkDir, sub)
	}
}

func TestChatStream_UnknownAgentReturns400BeforeAnyEvent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agents.yaml")
	if err := os.WriteFile(path, []byte("agents: []\n"), 0o600); err != nil {
		t.Fatalf("write agents.yaml: %v", err)
	}
	table, err := agents.Load(path)
	if err != nil {
		t.Fatalf("agents.Load: %v", err)
	}

	exec := &fakeStreamExecutor{}
	r := testRouter(t, exec, router.WithAgents(table))
	h := testChatStreamHandler(t, r)

	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", `{"agent_id":"nope","prompt":"hi"}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (real HTTP error, no event was ever sent); body=%s", rec.Code, rec.Body.String())
	}
}

func TestChatStream_PreFirstEventExecErrorReturns500NotEvent(t *testing.T) {
	exec := &fakeStreamExecutor{err: errChatStreamFakeExec}
	r := testRouter(t, exec)
	h := testChatStreamHandler(t, r)

	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", `{"brand":"claude","prompt":"hi"}`, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", rec.Code, rec.Body.String())
	}
}

func TestChatStream_PostFirstEventErrorBecomesNDJSONErrorLine(t *testing.T) {
	exec := &fakeStreamExecutor{
		events: []router.StreamEvent{{Type: "text", Delta: "partial"}},
		result: router.Result{ExitCode: 1, Stderr: "rate limit exceeded"},
	}
	r := testRouter(t, exec)
	h := testChatStreamHandler(t, r)

	rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", `{"brand":"claude","prompt":"hi"}`, nil)
	// Headers were already committed as 200 by the first event - the
	// failure can only surface inside the NDJSON body now.
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (headers already sent); body=%s", rec.Code, rec.Body.String())
	}
	events := decodeNDJSON(t, rec.Body.Bytes())
	if len(events) != 2 || events[0].Type != "text" || events[1].Type != "error" {
		t.Fatalf("unexpected events: %+v", events)
	}
}
