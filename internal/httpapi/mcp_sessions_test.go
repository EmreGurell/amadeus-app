package httpapi

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/approval"
)

// testClock is a settable clock for the bridge session map.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func newTestClock() *testClock { return &testClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)} }

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

const toolsList = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

func (f *harnessFixture) rpcAs(t *testing.T, device, session, workDir, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/v1/mcp?session="+session+"&workdir="+workDir, strings.NewReader(body))
	if device != "" {
		r.Header.Set(deviceIDHeader, device)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

func (b *bridgeSessions) has(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.by[id]
	return ok
}

func newBridgeFixture(t *testing.T, max int) (*harnessFixture, *testClock) {
	t.Helper()
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))
	clock := newTestClock()
	f.deps.Bridges.now = clock.Now
	f.deps.Bridges.max = max
	return f, clock
}

// An idle session is forgotten after the TTL; before it, it is still the same
// session (a workdir move is still refused).
func TestMCPBridgeSessionExpiresWhenIdle(t *testing.T) {
	f, clock := newBridgeFixture(t, maxBridgeSessions)
	if w := f.rpc(t, "s1", f.workDir, toolsList); w.Code != http.StatusOK {
		t.Fatalf("ilk çağrı = %d", w.Code)
	}
	other := t.TempDir()

	clock.Advance(bridgeSessionIdleTTL - time.Minute)
	if w := f.rpc(t, "s1", other, toolsList); w.Code != http.StatusBadRequest {
		t.Fatalf("süre dolmadan kök değişti: %d %s", w.Code, w.Body.String())
	}

	// The refused request above still counted as use; idle from there.
	clock.Advance(bridgeSessionIdleTTL)
	if w := f.rpc(t, "s1", other, toolsList); w.Code != http.StatusOK {
		t.Fatalf("süresi dolan oturum yeniden kurulmadı: %d %s", w.Code, w.Body.String())
	}
}

// Expired sessions are swept when a new one is created, not only when the
// same id returns.
func TestMCPBridgeSessionSweepsExpiredOnCreate(t *testing.T) {
	f, clock := newBridgeFixture(t, maxBridgeSessions)
	f.rpc(t, "s1", f.workDir, toolsList)
	f.rpc(t, "s2", f.workDir, toolsList)
	clock.Advance(bridgeSessionIdleTTL)
	f.rpc(t, "s3", f.workDir, toolsList)
	if f.deps.Bridges.has("s1") || f.deps.Bridges.has("s2") {
		t.Error("süresi dolan oturumlar silinmedi")
	}
	if got := f.deps.Bridges.len(); got != 1 {
		t.Errorf("oturum sayısı = %d, want 1", got)
	}
}

// Past the cap the least recently used idle session makes room.
func TestMCPBridgeSessionCapEvictsOldestIdle(t *testing.T) {
	f, clock := newBridgeFixture(t, 2)
	f.rpc(t, "s1", f.workDir, toolsList)
	clock.Advance(time.Second)
	f.rpc(t, "s2", f.workDir, toolsList)
	clock.Advance(time.Second)
	f.rpc(t, "s1", f.workDir, toolsList) // s1 is now the most recent
	clock.Advance(time.Second)

	if w := f.rpc(t, "s3", f.workDir, toolsList); w.Code != http.StatusOK {
		t.Fatalf("s3 = %d %s", w.Code, w.Body.String())
	}
	if f.deps.Bridges.has("s2") {
		t.Error("en eski boştaki oturum (s2) düşürülmedi")
	}
	if !f.deps.Bridges.has("s1") || !f.deps.Bridges.has("s3") {
		t.Error("yeni ya da yakın zamanda kullanılan oturum düşürüldü")
	}
	if got := f.deps.Bridges.len(); got != 2 {
		t.Errorf("oturum sayısı = %d, want 2", got)
	}
}

// A session with a call parked on the approval gate is neither expired nor
// evicted; with every slot busy a new session is refused instead.
func TestMCPBridgeSessionInFlightIsNeverDropped(t *testing.T) {
	f, clock := newBridgeFixture(t, 1)

	done := make(chan struct{})
	go func() {
		defer close(done)
		f.rpc(t, "s1", f.workDir,
			`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"Write","arguments":{"path":"a.txt","content":"x"}}}`)
	}()
	p := waitForBrokerPending(t, f)

	clock.Advance(3 * bridgeSessionIdleTTL)
	w := f.rpc(t, "s2", f.workDir, toolsList)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("s2 = %d, want 503: %s", w.Code, w.Body.String())
	}
	if !f.deps.Bridges.has("s1") {
		t.Fatal("onay bekleyen oturum düşürüldü")
	}

	if err := f.broker.Decide(p.ID, "deny"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	<-done

	// Idle again: now it can make room, but its idle time starts from the
	// end of its last request, not from when it began.
	if w := f.rpc(t, "s2", f.workDir, toolsList); w.Code != http.StatusOK {
		t.Fatalf("s1 boşaldıktan sonra s2 = %d %s", w.Code, w.Body.String())
	}
	if f.deps.Bridges.has("s1") {
		t.Error("boşalan s1 üst sınırda yer açmadı")
	}
}

// A turn running under the session id (no bridge request in flight) also
// keeps the session.
func TestMCPBridgeSessionBusyTurnIsNeverDropped(t *testing.T) {
	f, clock := newBridgeFixture(t, 1)
	f.rpc(t, "s1", f.workDir, toolsList)
	if !f.deps.startSession("s1") {
		t.Fatal("startSession")
	}

	clock.Advance(3 * bridgeSessionIdleTTL)
	if w := f.rpc(t, "s2", f.workDir, toolsList); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("s2 = %d, want 503", w.Code)
	}
	// Coming back after the TTL while its turn runs: same session, so a
	// workdir move is still refused.
	if w := f.rpc(t, "s1", t.TempDir(), toolsList); w.Code != http.StatusBadRequest {
		t.Fatalf("çalışan turun oturumu süre aşımıyla yeniden kuruldu: %d", w.Code)
	}

	f.deps.finishSession("s1")
	clock.Advance(bridgeSessionIdleTTL)
	if w := f.rpc(t, "s2", f.workDir, toolsList); w.Code != http.StatusOK {
		t.Fatalf("tur bittikten sonra s2 = %d", w.Code)
	}
}

// A session belongs to the identity that opened it: another device, or the
// owner's own clients, cannot attach to it by id.
func TestMCPBridgeSessionRefusesAnotherOwner(t *testing.T) {
	f, _ := newBridgeFixture(t, maxBridgeSessions)
	if w := f.rpcAs(t, "phone-a", "s1", f.workDir, toolsList); w.Code != http.StatusOK {
		t.Fatalf("ilk çağrı = %d %s", w.Code, w.Body.String())
	}
	for _, device := range []string{"phone-b", ""} {
		w := f.rpcAs(t, device, "s1", f.workDir, toolsList)
		if w.Code != http.StatusForbidden {
			t.Errorf("cihaz %q: status = %d, want 403: %s", device, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "phone-a") {
			t.Errorf("hata sahibin kimliğini sızdırıyor: %s", w.Body.String())
		}
	}
	if w := f.rpcAs(t, "phone-a", "s1", f.workDir, toolsList); w.Code != http.StatusOK {
		t.Errorf("sahibi kendi oturumuna dönemedi: %d", w.Code)
	}

	// And the reverse: an owner session is not open to a device.
	f.rpcAs(t, "", "s2", f.workDir, toolsList)
	if w := f.rpcAs(t, "phone-a", "s2", f.workDir, toolsList); w.Code != http.StatusForbidden {
		t.Errorf("cihaz sahibin oturumuna bağlandı: %d", w.Code)
	}
	if w := f.rpcAs(t, "bad id!", "s2", f.workDir, toolsList); w.Code != http.StatusBadRequest {
		t.Errorf("geçersiz cihaz kimliği = %d, want 400", w.Code)
	}
}

// An approval parked on the broker under the session id - its client already
// gone, so no bridge request is in flight - still holds the session: the
// grant the user is about to give must land on a session that exists.
func TestMCPBridgeSessionPendingApprovalIsNeverDropped(t *testing.T) {
	f, clock := newBridgeFixture(t, 1)
	if w := f.rpc(t, "s1", f.workDir, toolsList); w.Code != http.StatusOK {
		t.Fatalf("ilk çağrı = %d", w.Code)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	asked := make(chan struct{})
	go func() {
		defer close(asked)
		_, _ = f.broker.Ask(ctx, approval.Request{ID: "parked-1", SessionID: "s1", Tool: "Write"})
	}()
	waitForBrokerPending(t, f)

	clock.Advance(3 * bridgeSessionIdleTTL)
	if w := f.rpc(t, "s2", f.workDir, toolsList); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("s2 = %d, want 503: %s", w.Code, w.Body.String())
	}
	// Same session on return, not an expired rebuild: a workdir move is refused.
	if w := f.rpc(t, "s1", t.TempDir(), toolsList); w.Code != http.StatusBadRequest {
		t.Fatalf("onay bekleyen oturum süre aşımıyla yeniden kuruldu: %d", w.Code)
	}

	if err := f.broker.Decide("parked-1", "deny"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	<-asked
	clock.Advance(bridgeSessionIdleTTL)
	if w := f.rpc(t, "s2", f.workDir, toolsList); w.Code != http.StatusOK {
		t.Fatalf("onay bittikten sonra s2 = %d", w.Code)
	}
	if f.deps.Bridges.has("s1") {
		t.Error("onayı biten s1 üst sınırda yer açmadı")
	}
}

// Every current client (mcp-serve, claude --mcp-config, the desktop app,
// amadeus chat) calls without X-Amadeus-Device-Id. For them the owner check
// is invisible: the session is reused across requests and its grants hold,
// exactly as before sessions had owners.
func TestMCPBridgeSessionWithoutDeviceHeaderKeepsTheOldBehaviour(t *testing.T) {
	f, _ := newBridgeFixture(t, maxBridgeSessions)
	call := func(id, path string) *httptest.ResponseRecorder {
		return f.rpcAs(t, "", "s1", f.workDir,
			`{"jsonrpc":"2.0","id":`+id+`,"method":"tools/call","params":{"name":"Write","arguments":{"path":"`+path+`","content":"x"}}}`)
	}
	if w := f.rpcAs(t, "", "s1", f.workDir, toolsList); w.Code != http.StatusOK {
		t.Fatalf("başlıksız ilk çağrı = %d %s", w.Code, w.Body.String())
	}

	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- call("2", "a.txt") }()
	p := waitForBrokerPending(t, f)
	if err := f.broker.Decide(p.ID, "session"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if w := <-first; w.Code != http.StatusOK {
		t.Fatalf("onaylanan çağrı = %d %s", w.Code, w.Body.String())
	}

	// The grant from the previous request covers this one: no new approval.
	if w := call("3", "b.txt"); w.Code != http.StatusOK {
		t.Fatalf("ikinci çağrı = %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(f.workDir, "b.txt")); err != nil {
		t.Errorf("başlıksız istemcide oturum izni korunmadı: %v", err)
	}
	if got := f.deps.Bridges.len(); got != 1 {
		t.Errorf("oturum sayısı = %d, want 1", got)
	}
}

// P2-2: an expired session rebuilt from scratch drops its grants; the reset
// is logged with a shortened id, never the full one.
func TestMCPBridgeSessionExpiryIsLogged(t *testing.T) {
	var buf bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) })

	f, clock := newBridgeFixture(t, maxBridgeSessions)
	const id = "sess-0123456789abcdef"
	f.rpc(t, id, f.workDir, toolsList)
	clock.Advance(bridgeSessionIdleTTL - time.Minute)
	f.rpc(t, id, f.workDir, toolsList)
	if strings.Contains(buf.String(), "yeniden kuruluyor") {
		t.Fatalf("süresi dolmamış oturum için log yazıldı: %s", buf.String())
	}

	clock.Advance(bridgeSessionIdleTTL)
	f.rpc(t, id, f.workDir, toolsList)
	out := buf.String()
	if strings.Count(out, "yeniden kuruluyor") != 1 || !strings.Contains(out, "sess-012…") {
		t.Fatalf("süre dolumu log satırı = %q", out)
	}
	if strings.Contains(out, id) {
		t.Errorf("log tam oturum kimliğini içeriyor: %q", out)
	}
}
