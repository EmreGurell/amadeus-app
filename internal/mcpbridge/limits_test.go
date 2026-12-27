package mcpbridge

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/mcpapproval"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func shorten(t *testing.T, connect, call time.Duration) {
	t.Helper()
	oldConnect, oldCall := connectTimeout, callTimeout
	connectTimeout, callTimeout = connect, call
	t.Cleanup(func() { connectTimeout, callTimeout = oldConnect, oldCall })
}

// silentServer accepts every request and never answers it until the test ends.
func silentServer(t *testing.T) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	return srv
}

// blockingToolServer is a real MCP server whose one tool never returns until
// the test ends.
func blockingToolServer(t *testing.T) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	impl := &mcp.Implementation{Name: "blocking", Version: "0.0.1"}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		server := mcp.NewServer(impl, nil)
		mcp.AddTool(server, &mcp.Tool{Name: "read_thing"},
			func(ctx context.Context, req *mcp.CallToolRequest, args struct{}) (*mcp.CallToolResult, any, error) {
				select {
				case <-release:
				case <-ctx.Done():
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "late"}}}, nil, nil
			})
		return server
	}, nil)
	srv := httptest.NewServer(handler)
	t.Cleanup(func() { close(release); srv.Close() })
	return srv
}

func httpAgent(t *testing.T, id, endpoint string) (agents.Agent, PrepareRequest) {
	t.Helper()
	s := mcpSkill(id, simplePolicy())
	s.Connection = map[string]any{"transport": "http", "url": endpoint}
	agent := agents.Agent{ID: "a", SkillIDs: []string{id}}
	return agent, PrepareRequest{Agent: agent, Skills: skillTable(t, s)}
}

func prepareAsync(ctx context.Context, req PrepareRequest) <-chan error {
	done := make(chan error, 1)
	go func() {
		m, err := Prepare(ctx, req)
		if m != nil {
			m.Close()
		}
		done <- err
	}()
	return done
}

// logged collects the log's lines while fn runs.
func logged(t *testing.T, fn func()) string {
	t.Helper()
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	fn()
	return buf.String()
}

func waitErr(t *testing.T, done <-chan error, within time.Duration, what string) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(within):
		t.Fatalf("%s did not return within %s", what, within)
		return nil
	}
}

// İ4: a server that accepts the connection and never answers is given up on
// after connectTimeout: the turn goes on with a warning, and neither it nor the
// log names an address.
func TestPrepareGivesUpOnSilentServer(t *testing.T) {
	shorten(t, 300*time.Millisecond, time.Minute)
	srv := silentServer(t)
	_, req := httpAgent(t, "silent", srv.URL+"/mcp?token=SECRET")

	start := time.Now()
	var m *Mediation
	var err error
	text := logged(t, func() { m, err = Prepare(context.Background(), req) })
	if err != nil {
		t.Fatalf("Prepare on a silent server: %v", err)
	}
	defer m.Close()
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("Prepare took %s, want about connectTimeout", took)
	}
	ws := m.Warnings()
	if len(ws) != 1 || ws[0].Reason != reasonTimeout || !strings.Contains(text, "içinde tamamlanmadı") {
		t.Fatalf("warnings %+v, log %q; want the connect limit", ws, text)
	}
	u, _ := url.Parse(srv.URL)
	for _, leak := range []string{u.Host, "SECRET", "/mcp"} {
		if strings.Contains(text+WarningText(ws), leak) {
			t.Fatalf("log %q or warning %q leaks %q", text, WarningText(ws), leak)
		}
	}
}

// İ4: a stopped turn stops the wait at once (the SDK alone takes ~10s).
func TestPrepareReturnsAtOnceWhenTurnStops(t *testing.T) {
	srv := silentServer(t)
	_, req := httpAgent(t, "silent", srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	done := prepareAsync(ctx, req)
	time.Sleep(150 * time.Millisecond)
	cancel()
	start := time.Now()
	err := waitErr(t, done, 2*time.Second, "cancelled Prepare")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled Prepare error = %v, want context.Canceled in the chain", err)
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("cancelled Prepare took %s to return", took)
	}
}

// İ4: a stdio server that never answers initialize is killed when its
// connect limit runs out - no subprocess outlives it.
func TestPrepareKillsSilentStdioServer(t *testing.T) {
	shorten(t, 300*time.Millisecond, time.Minute)
	pidFile := filepath.Join(t.TempDir(), "pid")
	s := mcpSkill("mute", simplePolicy())
	s.Connection = map[string]any{
		"transport": "stdio", "command": "/bin/sh",
		"args": []any{"-c", "echo $$ > " + pidFile + "; exec sleep 300"},
	}
	req := PrepareRequest{Agent: agents.Agent{ID: "a", SkillIDs: []string{"mute"}}, Skills: skillTable(t, s)}

	if err := waitErr(t, prepareAsync(context.Background(), req), 15*time.Second, "Prepare"); err != nil {
		t.Fatalf("Prepare on a mute stdio server: %v", err)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("server never started: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("stdio server pid %d still running after Prepare failed", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A server that opens after its limit ran out is closed, never used; the one
// that opened in time stays.
func TestPrepareClosesASessionThatOpensAfterItsLimit(t *testing.T) {
	shorten(t, 200*time.Millisecond, time.Minute)
	table := skillTable(t, mcpSkill("fast", simplePolicy()), mcpSkill("slow", simplePolicy()))
	agent := agents.Agent{ID: "a", SkillIDs: []string{"fast", "slow"}}
	fast := &fakeSession{tools: []*mcp.Tool{{Name: "read_thing", InputSchema: map[string]any{"type": "object"}}}}
	slowOpened := make(chan *fakeSession, 1)
	dial := func(ctx context.Context, skillID string, _ map[string]any) (session, error) {
		if skillID == "fast" {
			return fast, nil
		}
		<-ctx.Done()
		late := &fakeSession{}
		slowOpened <- late
		return late, nil // a dial that ignores its ctx and opens anyway
	}
	m, err := prepare(context.Background(), PrepareRequest{Agent: agent, Skills: table}, dial)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if fast.isClosed() || len(m.ExternalTools()) != 1 || len(m.Warnings()) != 1 || m.Warnings()[0].Reason != reasonTimeout {
		t.Fatalf("fast closed=%v tools %+v warnings %+v", fast.isClosed(), m.ExternalTools(), m.Warnings())
	}
	late := <-slowOpened
	deadline := time.Now().Add(2 * time.Second)
	for {
		late.mu.Lock()
		closed := late.closed
		late.mu.Unlock()
		if closed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("session opened after the limit was never closed")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type recordingRecorder struct {
	mu     sync.Mutex
	events []mcpapproval.AuditEvent
}

func (r *recordingRecorder) Record(e mcpapproval.AuditEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
	return nil
}

func (r *recordingRecorder) end(t *testing.T) mcpapproval.AuditEvent {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.events {
		if e.Phase == "end" {
			return e
		}
	}
	t.Fatal("no end audit record")
	return mcpapproval.AuditEvent{}
}

func dispatchAsync(m *Mediation, ctx context.Context, rec mcpapproval.AuditRecorder, alias string) <-chan string {
	done := make(chan string, 1)
	go func() {
		res, _, err := m.Dispatch(ctx, rec, DispatchRequest{Alias: alias, Arguments: map[string]any{}})
		if err != nil {
			done <- "go error: " + err.Error()
			return
		}
		done <- res.Output
	}()
	return done
}

func waitText(t *testing.T, done <-chan string, within time.Duration, what string) string {
	t.Helper()
	select {
	case s := <-done:
		return s
	case <-time.After(within):
		t.Fatalf("%s did not return within %s", what, within)
		return ""
	}
}

// İ4: one tool call that never returns is cut off at callTimeout; the model
// and the audit record get a plain timeout without the address.
func TestDispatchCutsOffCallAtCallTimeout(t *testing.T) {
	shorten(t, 10*time.Second, 300*time.Millisecond)
	srv := blockingToolServer(t)
	_, req := httpAgent(t, "slow", srv.URL)
	m, err := Prepare(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	rec := &recordingRecorder{}
	out := waitText(t, dispatchAsync(m, context.Background(), rec, m.ExternalTools()[0].Alias), 3*time.Second, "Dispatch")
	if !strings.Contains(out, "içinde tamamlanmadı") {
		t.Fatalf("result = %q, want the call limit", out)
	}
	u, _ := url.Parse(srv.URL)
	if end := rec.end(t); strings.Contains(end.Err, u.Host) || strings.Contains(out, u.Host) || end.ResultClass != "protocol_error" {
		t.Fatalf("end record %+v / result %q: want protocol_error without the address", end, out)
	}
}

// İ4: closing the Mediation (turn end) while a call is in flight neither
// waits on the call nor leaves it running.
func TestCloseCutsOffInFlightCall(t *testing.T) {
	srv := blockingToolServer(t)
	_, req := httpAgent(t, "slow", srv.URL)
	m, err := Prepare(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	done := dispatchAsync(m, context.Background(), noopRecorder{}, m.ExternalTools()[0].Alias)
	time.Sleep(150 * time.Millisecond)
	closed := make(chan struct{})
	go func() { m.Close(); close(closed) }()
	out := waitText(t, done, 2*time.Second, "in-flight Dispatch after Close")
	if !strings.Contains(out, "durduruldu") {
		t.Fatalf("result = %q, want a stopped call", out)
	}
	select {
	case <-closed:
	case <-time.After(8 * time.Second):
		t.Fatal("Close still waiting on the in-flight call")
	}
}

// İ4: a stopped turn (the CLI's request ctx) ends the call at once.
func TestDispatchReturnsAtOnceWhenTurnStops(t *testing.T) {
	srv := blockingToolServer(t)
	_, req := httpAgent(t, "slow", srv.URL)
	m, err := Prepare(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := dispatchAsync(m, ctx, noopRecorder{}, m.ExternalTools()[0].Alias)
	time.Sleep(150 * time.Millisecond)
	cancel()
	if out := waitText(t, done, time.Second, "cancelled Dispatch"); !strings.Contains(out, "durduruldu") {
		t.Fatalf("result = %q, want a stopped call", out)
	}
}

// İ5 (call): a transport failure's address is gone from the tool result
// the model reads and from the audit record.
func TestDispatchCallErrorCarriesNoAddress(t *testing.T) {
	table := skillTable(t, mcpSkill("remote", simplePolicy()))
	skill, _ := table.Resolve("remote")
	skill.Connection = map[string]any{"transport": "http", "url": "https://user:pw@mcp.example.test:8443/mcp?token=SECRET"}
	table = skillTable(t, skill)
	agent := agents.Agent{ID: "a", SkillIDs: []string{"remote"}}
	urlErr := &url.Error{Op: "Post", URL: "https://user:***@mcp.example.test:8443/mcp?token=SECRET", Err: syscall.ECONNREFUSED}
	fake := &fakeSession{
		tools:   []*mcp.Tool{{Name: "read_thing", InputSchema: map[string]any{"type": "object"}}},
		callErr: errors.Join(errors.New(`mcpclient: call tool "read_thing": calling "tools/call": rejected by transport: `+urlErr.Error()), urlErr),
	}
	m, err := prepare(context.Background(), PrepareRequest{Agent: agent, Skills: table}, dialerFor(t, map[string]*fakeSession{"remote": fake}))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	rec := &recordingRecorder{}
	res, _, err := m.Dispatch(context.Background(), rec, DispatchRequest{Alias: m.ExternalTools()[0].Alias, Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	end := rec.end(t)
	for _, text := range []string{res.Output, end.Err} {
		for _, leak := range []string{"mcp.example.test", "SECRET", "user:", "8443", "https://"} {
			if strings.Contains(text, leak) {
				t.Fatalf("text %q leaks %q", text, leak)
			}
		}
	}
	if !strings.Contains(res.Output, "bağlantı reddedildi") {
		t.Fatalf("result %q, want the kind of failure kept", res.Output)
	}
}
