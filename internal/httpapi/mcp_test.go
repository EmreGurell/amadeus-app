package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/harness/approval"
)

// rpc posts one JSON-RPC message to /v1/mcp for a session and returns the
// recorder.
func (f *harnessFixture) rpc(t *testing.T, session, workDir, body string) *httptest.ResponseRecorder {
	t.Helper()
	path := "/v1/mcp?session=" + session + "&workdir=" + workDir
	return f.do(t, http.MethodPost, path, body)
}

// waitForBrokerPending blocks until exactly one approval is parked, so tests
// never race the goroutine that is about to park.
func waitForBrokerPending(t *testing.T, f *harnessFixture) approval.PendingRequest {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if p := f.broker.Pending(); len(p) == 1 {
			return p[0]
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("köprü çağrısı onay kapısında beklemedi")
	return approval.PendingRequest{}
}

func decodeRPC(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("JSON-RPC yanıtı çözümlenemedi (%s): %v", w.Body.String(), err)
	}
	return out
}

func TestMCPHandshakeAndToolListing(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))

	init := f.rpc(t, "s1", f.workDir,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","clientInfo":{"name":"claude","version":"2.1"}}}`)
	if init.Code != http.StatusOK {
		t.Fatalf("initialize = %d: %s", init.Code, init.Body.String())
	}
	if _, ok := decodeRPC(t, init)["result"]; !ok {
		t.Fatalf("initialize sonucu yok: %s", init.Body.String())
	}

	list := f.rpc(t, "s1", f.workDir, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if list.Code != http.StatusOK {
		t.Fatalf("tools/list = %d: %s", list.Code, list.Body.String())
	}
	body := list.Body.String()
	// The bridge has to offer the SAME set the native engine runs, or one
	// engine quietly becomes more capable than the other.
	for _, tool := range []string{"Read", "Write", "Edit", "Bash", "Grep", "Glob", "WebFetch"} {
		if !strings.Contains(body, `"`+tool+`"`) {
			t.Errorf("%s aracı listede yok: %s", tool, body)
		}
	}
}

// A notification gets no body: the client is not waiting for one, and
// answering would desync its bookkeeping.
func TestMCPNotificationGetsNoBody(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))

	w := f.rpc(t, "s1", f.workDir, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", w.Code)
	}
	if strings.TrimSpace(w.Body.String()) != "" {
		t.Errorf("bildirime gövde döndü: %q", w.Body.String())
	}
}

// A read-only tool runs through the bridge without anyone being asked - the
// same rule table the native engine uses.
func TestMCPReadOnlyToolCallRuns(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))
	if err := os.WriteFile(filepath.Join(f.workDir, "notes.md"), []byte("durum: eski"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	w := f.rpc(t, "s1", f.workDir,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"Read","arguments":{"path":"notes.md"}}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("tools/call = %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "durum: eski") {
		t.Errorf("araç sonucu dönmedi: %s", w.Body.String())
	}
}

// The bridge passes through the same gate: with nobody attached to answer, a
// write is refused rather than waved through.
func TestMCPWriteGoesThroughTheApprovalGate(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))

	done := make(chan struct{})
	go func() {
		defer close(done)
		f.rpc(t, "s1", f.workDir,
			`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"Write","arguments":{"path":"a.txt","content":"x"}}}`)
	}()

	// The call parks on the broker exactly like a native one would - that is
	// the point of one gate for two engines.
	p := waitForBrokerPending(t, f)
	if p.Tool != "Write" {
		t.Fatalf("bekleyen istek = %+v", p)
	}
	if err := f.broker.Decide(p.ID, "deny"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	<-done

	if _, err := os.Stat(filepath.Join(f.workDir, "a.txt")); !os.IsNotExist(err) {
		t.Error("reddedilen yazma yine de gerçekleşti")
	}
}

// An approved bridge call actually changes the filesystem - the same proof
// every other engine in this issue had to produce.
func TestMCPApprovedWriteChangesTheFile(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))

	done := make(chan struct{})
	go func() {
		defer close(done)
		f.rpc(t, "s1", f.workDir,
			`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"Write","arguments":{"path":"a.txt","content":"köprüden"}}}`)
	}()

	p := waitForBrokerPending(t, f)
	if err := f.broker.Decide(p.ID, "once"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	<-done

	data, err := os.ReadFile(filepath.Join(f.workDir, "a.txt"))
	if err != nil {
		t.Fatalf("onaylanan yazma gerçekleşmedi: %v", err)
	}
	if string(data) != "köprüden" {
		t.Errorf("dosya içeriği = %q", data)
	}
}

// A session grant has to survive from one JSON-RPC message to the next, which
// only works if the gate is kept per session rather than rebuilt per request.
func TestMCPSessionGrantSurvivesTheNextMessage(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))

	first := make(chan struct{})
	go func() {
		defer close(first)
		f.rpc(t, "s1", f.workDir,
			`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"Write","arguments":{"path":"a.txt","content":"bir"}}}`)
	}()
	p := waitForBrokerPending(t, f)
	if err := f.broker.Decide(p.ID, "session"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	<-first

	// Same directory, so the same signature - it must not ask again.
	w := f.rpc(t, "s1", f.workDir,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"Write","arguments":{"path":"b.txt","content":"iki"}}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("ikinci çağrı = %d: %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(f.workDir, "b.txt")); err != nil {
		t.Errorf("oturum izni ikinci çağrıya uygulanmadı: %v", err)
	}
}

// Permissions were granted against one root. Silently moving that root would
// run an approved call somewhere the user never approved.
func TestMCPRefusesToMoveASessionToAnotherWorkdir(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))

	if w := f.rpc(t, "s1", f.workDir, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); w.Code != http.StatusOK {
		t.Fatalf("ilk çağrı = %d", w.Code)
	}

	other := t.TempDir()
	w := f.rpc(t, "s1", other, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "kök") {
		t.Errorf("hata sebebi açık değil: %s", w.Body.String())
	}
}

// TestMCPRefusesToMoveASessionToAnotherAgentID mirrors
// TestMCPRefusesToMoveASessionToAnotherWorkdir for Amadeus#21 R3's agent_id
// query parameter - the same "a session grant means something" reasoning
// bridgeSessions.get already applies to workdir applies here too.
func TestMCPRefusesToMoveASessionToAnotherAgentID(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))

	if w := f.do(t, http.MethodPost, "/v1/mcp?session=s1&workdir="+f.workDir+"&agent_id=hera",
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); w.Code != http.StatusOK {
		t.Fatalf("ilk çağrı = %d", w.Code)
	}

	w := f.do(t, http.MethodPost, "/v1/mcp?session=s1&workdir="+f.workDir+"&agent_id=someone-else",
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "kimlik") {
		t.Errorf("hata sebebi açık değil: %s", w.Body.String())
	}
}

// TestMCPWithAgentIDOffersRoomTools proves the CLI-driven bridge path (not
// just the native engine) gets Amadeus#21's room tools once a caller sends
// its own agent_id - the exact gap R3 closed for cross-brand rooms.
func TestMCPWithAgentIDOffersRoomTools(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{}).start(t), (&fakeOllama{}).start(t))

	list := f.do(t, http.MethodPost, "/v1/mcp?session=s1&workdir="+f.workDir+"&agent_id=pilot",
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if list.Code != http.StatusOK {
		t.Fatalf("tools/list = %d: %s", list.Code, list.Body.String())
	}
	body := list.Body.String()
	for _, tool := range []string{"InviteAgent", "SendMessage", "LeaveRoom", "CloseRoom"} {
		if !strings.Contains(body, `"`+tool+`"`) {
			t.Errorf("%s aracı listede yok: %s", tool, body)
		}
	}
}

// TestMCPWithoutAgentIDOmitsRoomTools confirms an older/plain caller that
// never sends agent_id keeps working exactly as before - no room tools, no
// error either.
func TestMCPWithoutAgentIDOmitsRoomTools(t *testing.T) {
	f := newRoomHarnessFixture(t, (&fakeOllama{}).start(t), (&fakeOllama{}).start(t))

	list := f.rpc(t, "s1", f.workDir, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if list.Code != http.StatusOK {
		t.Fatalf("tools/list = %d: %s", list.Code, list.Body.String())
	}
	if strings.Contains(list.Body.String(), "InviteAgent") {
		t.Errorf("InviteAgent agent_id olmadan sunuldu: %s", list.Body.String())
	}
}

// TestMCPWithReadOnlyAgentIDOmitsMutatingTools covers OA-03 Faz C on the raw
// MCP endpoint (internal/httpapi/mcp.go's bridgeSessions.get): a caller that
// sends a read_only agent's id must get a tool list without bash/Write/
// Edit, the same enforcement every other bridge entry point applies.
func TestMCPWithReadOnlyAgentIDOmitsMutatingTools(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))

	list := f.do(t, http.MethodPost, "/v1/mcp?session=s2&workdir="+f.workDir+"&agent_id=cli-readonly",
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if list.Code != http.StatusOK {
		t.Fatalf("tools/list = %d: %s", list.Code, list.Body.String())
	}
	body := list.Body.String()
	if !strings.Contains(body, `"Read"`) {
		t.Errorf("Read listede yok: %s", body)
	}
	for _, tool := range []string{"bash", "Write", "Edit"} {
		if strings.Contains(body, `"`+tool+`"`) {
			t.Errorf("%s aracı read_only ajan için listede olmamalı: %s", tool, body)
		}
	}
}

func TestMCPValidatesSessionAndWorkdir(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))

	for _, tc := range []struct{ name, path, want string }{
		{"session yok", "/v1/mcp?workdir=" + f.workDir, "session"},
		{"workdir yok", "/v1/mcp?session=s1", "workdir"},
		{"workdir yok olan yol", "/v1/mcp?session=s1&workdir=/yok/boyle/bir/yer", "workdir"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := f.do(t, http.MethodPost, tc.path, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", w.Code, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), tc.want) {
				t.Errorf("hata %q içermiyor: %s", tc.want, w.Body.String())
			}
		})
	}
}

func TestMCPRejectsWorkdirOutsideAllowedRoots(t *testing.T) {
	f := newHarnessFixture(t, "http://127.0.0.1:1", WithAllowedWorkdirRoots([]string{t.TempDir()}))

	w := f.rpc(t, "s1", f.workDir, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), errWorkdirOutsideRoots.Error()) {
		t.Errorf("hata dış kökü açıklamıyor: %s", w.Body.String())
	}
	if strings.Contains(w.Body.String(), f.workDir) {
		t.Errorf("hata denenen yolu sızdırıyor: %s", w.Body.String())
	}
}

func TestMCPRejectsWrongMethod(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))
	if w := f.do(t, http.MethodGet, "/v1/mcp?session=s1&workdir="+f.workDir, ""); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET = %d, want 405", w.Code)
	}
}

func TestMCPReportsNotConfigured(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil,
		testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/mcp?session=s1&workdir=/tmp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)))
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", w.Code)
	}
}

// The bridge's whole promise is that both engines ask the same question. A
// bridge session has no loop, so it writes no pending file, and no stream is
// attached to it, so no approval_request event is raised - the broker is the
// ONLY record. Measured live 2026-09-03: before this, a Write through
// /v1/mcp blocked forever while the sessions listing reported an empty list,
// which made the call unanswerable.
func TestBridgeApprovalIsVisibleInTheSessionsListing(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))

	done := make(chan struct{})
	go func() {
		defer close(done)
		f.rpc(t, "bridge-1", f.workDir,
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"Write","arguments":{"path":"a.txt","content":"x"}}}`)
	}()
	parked := waitForBrokerPending(t, f)

	w := f.do(t, http.MethodGet, "/v1/harness/sessions?state=pending", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	var body struct {
		Sessions []harnessSessionResponse `json:"sessions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("cevap çözümlenemedi: %v", err)
	}
	if len(body.Sessions) != 1 {
		t.Fatalf("sessions = %d, want 1 - köprü onayı görünmüyor, cevaplanamaz", len(body.Sessions))
	}

	s := body.Sessions[0]
	if s.ApprovalID != parked.ID || s.SessionID != "bridge-1" {
		t.Errorf("oturum = %+v", s)
	}
	// The engine says what the answer means: a bridge pause dies with the
	// process, a native one is on disk.
	if s.Engine != "bridge" {
		t.Errorf("engine = %q, want bridge", s.Engine)
	}
	if s.Tool != "Write" || len(s.Signatures) == 0 {
		t.Errorf("karar için gereken alanlar eksik: %+v", s)
	}
	if s.CreatedAt == "" {
		t.Error("created_at boş - ne kadardır beklediği görünmüyor")
	}

	if err := f.broker.Decide(parked.ID, "deny"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	<-done
}

// A native pause lands in both places - the loop wrote the file, then the gate
// asked the broker. It must be listed once, from the richer record.
func TestNativePauseIsNotListedTwice(t *testing.T) {
	fake := &fakeOllama{turns: []string{
		toolTurn("Write", `{"path":"a.txt","content":"x"}`),
		finalTurn("yazdım"),
	}}
	f := newHarnessFixture(t, fake.start(t))

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- f.do(t, http.MethodPost, "/v1/harness/stream",
			`{"prompt":"a.txt yaz","session_id":"s1","agent_id":"hera","workdir":"`+f.workDir+`"}`)
	}()
	parked := waitForBrokerPending(t, f)

	w := f.do(t, http.MethodGet, "/v1/harness/sessions?state=pending", "")
	var body struct {
		Sessions []harnessSessionResponse `json:"sessions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("cevap çözümlenemedi: %v", err)
	}
	if len(body.Sessions) != 1 {
		t.Fatalf("sessions = %d, want 1 (aynı duraklama iki kez listelendi)", len(body.Sessions))
	}
	if body.Sessions[0].Engine != "native" {
		t.Errorf("engine = %q, want native", body.Sessions[0].Engine)
	}
	if body.Sessions[0].WorkDir == "" {
		t.Error("native kaydın workdir'i yok - zengin kayıt seçilmemiş")
	}

	if err := f.broker.Decide(parked.ID, "deny"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if response := <-done; response.Code != http.StatusOK {
		t.Errorf("native stream = %d: %s", response.Code, response.Body.String())
	}
}
