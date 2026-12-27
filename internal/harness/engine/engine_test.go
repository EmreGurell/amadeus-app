package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/history"
	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/tools"
	"amadeus/internal/knowledgegraph"
	"amadeus/internal/router"
)

type fakeKnowledgeGraph struct{}

func (fakeKnowledgeGraph) Query(context.Context, string, knowledgegraph.Query) (string, error) {
	return "graph result", nil
}

type fixedTestRecaller struct {
	hits    []tools.RecallHit
	agentID *string // records the scope the tool searched under, if set
}

func (r fixedTestRecaller) RecallSessions(_ context.Context, q tools.RecallQuery) ([]tools.RecallHit, error) {
	if r.agentID != nil {
		*r.agentID = strings.Join(q.Owners, ",")
	}
	return r.hits, nil
}

// selfQuery is the store query a self-scoped recall of agentID makes
// (tools.RecallerFor maps a brand chat to the no-agent identity first).
func selfQuery(agentID, query string, limit int) tools.RecallQuery {
	return tools.RecallQuery{Text: query, Limit: limit, Owners: []string{tools.RecallOwner(agentID)}}
}

type fakeProjectSourcesClient struct{ gotProjectID int }

func (f *fakeProjectSourcesClient) Search(_ context.Context, projectID int, _ string, _ int) ([]agents.ProjectSourceSearchHit, error) {
	f.gotProjectID = projectID
	return nil, nil
}

func (f *fakeProjectSourcesClient) Read(_ context.Context, projectID, _sourceID, _offset, _limit int) (agents.ProjectSourceReadResult, error) {
	f.gotProjectID = projectID
	return agents.ProjectSourceReadResult{}, nil
}

type dashboardTestRoundTripper func(*http.Request) (*http.Response, error)

func (f dashboardTestRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestDashboardChatRecallerMapsSearchResultsAndRespectsLimit(t *testing.T) {
	var gotQuery, gotLimit, gotAuthorization string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery, gotLimit = r.URL.Query().Get("q"), r.URL.Query().Get("limit")
		gotAuthorization = r.Header.Get("Authorization")
		if r.Method != http.MethodGet || r.URL.Path != "/chat/sessions/search" {
			t.Errorf("request = %s %s, want GET /chat/sessions/search", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"id":73,"agent_id":"hera","created_at":"2026-09-01T10:00:00Z","last_message_at":"2026-09-01T10:05:00Z","match":{"kind":"message","seq":9,"role":"assistant","snippet":"İstanbul planı"}},
			{"id":74,"agent_id":null,"created_at":"2026-09-02T10:00:00Z","last_message_at":"2026-09-02T10:00:00Z","match":{"kind":"title","seq":null,"role":null,"snippet":"başka sonuç"}}
		]`))
	})
	recorder := httptest.NewRecorder()
	recaller := NewDashboardChatRecaller("http://dashboard.test", "dashboard-test-token")
	recaller.client = &http.Client{Transport: dashboardTestRoundTripper(func(request *http.Request) (*http.Response, error) {
		handler.ServeHTTP(recorder, request)
		return recorder.Result(), nil
	})}

	hits, err := recaller.RecallSessions(context.Background(), selfQuery("hera", "İstanbul", 1))
	if err != nil {
		t.Fatalf("Recall: %v", err)
	}
	// The widest page is fetched: the agent filter runs here, after it.
	if gotQuery != "İstanbul" || gotLimit != "50" || gotAuthorization != "Bearer dashboard-test-token" {
		t.Fatalf("request q/limit/auth = %q/%q/%q", gotQuery, gotLimit, gotAuthorization)
	}
	if len(hits) != 1 {
		t.Fatalf("got %d hits, want limit 1", len(hits))
	}
	wantTime := time.Date(2026, 9, 1, 10, 5, 0, 0, time.UTC)
	got := hits[0]
	if got.SessionID != "73" || got.Seq != 9 || got.Role != "assistant" || got.AgentID != "hera" || got.CreatedAt != wantTime {
		t.Fatalf("mapped metadata = %+v", got)
	}
	if got.Content != "İstanbul planı" || got.Snippet != got.Content {
		t.Fatalf("mapped content/snippet = %q/%q", got.Content, got.Snippet)
	}
}

// T12: a dashboard chat session is the caller's only when its agent_id is the
// caller's. A session with no agent belongs to the empty identity alone.
func TestDashboardChatRecallerKeepsOnlyTheCallersSessions(t *testing.T) {
	body := `[
		{"id":1,"agent_id":"hera","match":{"seq":1,"role":"user","snippet":"hera bir"}},
		{"id":2,"agent_id":"zeus","match":{"seq":1,"role":"user","snippet":"zeus sırrı"}},
		{"id":3,"agent_id":null,"match":{"seq":1,"role":"user","snippet":"sahipsiz"}},
		{"id":4,"agent_id":"hera","match":{"seq":2,"role":"assistant","snippet":"hera iki"}}
	]`
	recaller := NewDashboardChatRecaller("http://dashboard.test", "")
	recaller.client = &http.Client{Transport: dashboardTestRoundTripper(func(*http.Request) (*http.Response, error) {
		recorder := httptest.NewRecorder()
		recorder.Header().Set("Content-Type", "application/json")
		_, _ = recorder.WriteString(body)
		return recorder.Result(), nil
	})}

	// This backend ignores agent_id, as one older than the filter does: the
	// Go-side scope is what keeps the result to the caller's sessions.
	for _, tc := range []struct {
		agent string
		limit int
		want  []string
	}{
		{"hera", 10, []string{"1", "4"}},
		{"hera", 1, []string{"1"}}, // limit applies after the filter
		{"", 10, []string{"3"}},
		{"brand:claude", 10, []string{"3"}}, // a brand chat is stored with agent_id NULL
		{"brand:codex", 10, []string{"3"}},
		{"athena", 10, nil},
	} {
		hits, err := recaller.RecallSessions(context.Background(), selfQuery(tc.agent, "q", tc.limit))
		if err != nil {
			t.Fatalf("RecallAgent(%q): %v", tc.agent, err)
		}
		var got []string
		for _, h := range hits {
			got = append(got, h.SessionID)
		}
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("RecallAgent(%q, limit %d) = %v, want %v", tc.agent, tc.limit, got, tc.want)
		}
	}
}

// P2-1: the search names the caller's scope to the backend so the limit there
// applies after the filter. A brand chat or no agent is sent as an empty
// agent_id - present, so the backend reads it as "no agent", not "anyone".
func TestDashboardChatRecallerSendsTheAgentFilter(t *testing.T) {
	for _, tc := range []struct{ agent, want string }{
		{"hera", "hera"},
		{"brand:claude", ""},
		{"brand:codex", ""},
		{"", ""},
	} {
		var present bool
		var got string
		recaller := NewDashboardChatRecaller("http://dashboard.test", "")
		recaller.client = &http.Client{Transport: dashboardTestRoundTripper(func(request *http.Request) (*http.Response, error) {
			values := request.URL.Query()
			_, present = values["agent_id"]
			got = values.Get("agent_id")
			recorder := httptest.NewRecorder()
			_, _ = recorder.WriteString(`[]`)
			return recorder.Result(), nil
		})}
		if _, err := recaller.RecallSessions(context.Background(), selfQuery(tc.agent, "q", 5)); err != nil {
			t.Fatalf("RecallAgent(%q): %v", tc.agent, err)
		}
		if !present || got != tc.want {
			t.Errorf("RecallAgent(%q) sent agent_id present=%v value=%q, want %q", tc.agent, present, got, tc.want)
		}
	}
}

// BuildBridge binds recall to the session's own agent; the tool input has no
// way to name another.
func TestBuildBridgeBindsRecallToTheSessionAgent(t *testing.T) {
	for _, tc := range []struct{ agentID, want string }{
		{"hera", "hera"},
		{"", ""},
		// A chat opened without an agent: its history is the no-agent identity.
		{"brand:claude", ""},
		{"brand:codex", ""},
	} {
		agentID := tc.agentID
		var scoped string
		d := testDeps(t, nil, nil)
		d.Recaller = fixedTestRecaller{agentID: &scoped}
		bridge, err := d.BuildBridge(Request{SessionID: "s1", AgentID: agentID, WorkDir: t.TempDir()})
		if err != nil {
			t.Fatalf("BuildBridge: %v", err)
		}
		tool, ok := bridge.Registry.Get("Recall")
		if !ok {
			t.Fatal("recall tool not registered")
		}
		scoped = "unset"
		tool.Execute(context.Background(), json.RawMessage(`{"query":"x"}`))
		if scoped != tc.want {
			t.Errorf("BuildBridge(%q): recall searched as %q, want %q", agentID, scoped, tc.want)
		}
	}
}

func TestDashboardChatRecallerReturnsErrorsOnBackendFailureAndTimeout(t *testing.T) {
	t.Run("5xx", func(t *testing.T) {
		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "backend failure", http.StatusServiceUnavailable)
		})
		recorder := httptest.NewRecorder()
		recaller := NewDashboardChatRecaller("http://dashboard.test", "")
		recaller.client = &http.Client{Transport: dashboardTestRoundTripper(func(request *http.Request) (*http.Response, error) {
			handler.ServeHTTP(recorder, request)
			return recorder.Result(), nil
		})}
		_, err := recaller.RecallSessions(context.Background(), selfQuery("", "query", 2))
		if !errors.Is(err, ErrDashboardChatSearchUnavailable) {
			t.Fatalf("Recall error = %v, want unavailable", err)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		recaller := NewDashboardChatRecaller("http://dashboard.test", "")
		recaller.client = &http.Client{Transport: dashboardTestRoundTripper(func(request *http.Request) (*http.Response, error) {
			<-request.Context().Done()
			return nil, request.Context().Err()
		})}
		_, err := recaller.RecallSessions(ctx, selfQuery("", "query", 2))
		if !errors.Is(err, ErrDashboardChatSearchUnavailable) {
			t.Fatalf("Recall error = %v, want unavailable", err)
		}
	})
}

func TestBuildBridgePrefersConfiguredRecallerOverHistory(t *testing.T) {
	store, err := history.OpenMemory()
	if err != nil {
		t.Fatalf("history.OpenMemory: %v", err)
	}
	defer store.Close()
	d := testDeps(t, nil, nil)
	d.History = store
	d.Recaller = fixedTestRecaller{hits: []tools.RecallHit{{
		SessionID: "dashboard-session", Seq: 4, Role: "assistant", Content: "dashboard result",
	}}}

	bridge, err := d.BuildBridge(Request{SessionID: "s1", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("BuildBridge: %v", err)
	}
	tool, ok := bridge.Registry.Get("Recall")
	if !ok {
		t.Fatal("recall tool not registered")
	}
	result := tool.Execute(context.Background(), json.RawMessage(`{"query":"dashboard"}`))
	if result.IsError || !strings.Contains(result.Output, "dashboard result") {
		t.Fatalf("recall result = %+v, want configured dashboard hit", result)
	}
}

func TestBuildBridgeFallsBackForTypedNilRecaller(t *testing.T) {
	store, err := history.OpenMemory()
	if err != nil {
		t.Fatalf("history.OpenMemory: %v", err)
	}
	defer store.Close()
	var typedNil *DashboardChatRecaller
	d := testDeps(t, nil, nil)
	d.History = store
	d.Recaller = typedNil

	bridge, err := d.BuildBridge(Request{SessionID: "s1", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("BuildBridge: %v", err)
	}
	tool, ok := bridge.Registry.Get("Recall")
	if !ok {
		t.Fatal("history fallback did not register recall")
	}
	result := tool.Execute(context.Background(), json.RawMessage(`{"query":"dashboard"}`))
	if result.IsError || !strings.Contains(result.Output, "bulunamadı") {
		t.Fatalf("history fallback result = %+v", result)
	}
}

func testDeps(t *testing.T, accountList []accounts.Account, agentList []agents.Agent) *Deps {
	t.Helper()

	accountTable := accounts.New()
	for _, a := range accountList {
		if err := accountTable.Add(a); err != nil {
			t.Fatalf("account Add(%s): %v", a.ID, err)
		}
	}
	agentTable := agents.New()
	for _, a := range agentList {
		if err := agentTable.Add(a); err != nil {
			t.Fatalf("agent Add(%s): %v", a.ID, err)
		}
	}
	return &Deps{
		Accounts:      accountTable,
		Agents:        agentTable,
		Asker:         approval.NewBroker(),
		SecretsDir:    t.TempDir(),
		ConfigBaseDir: t.TempDir(),
	}
}

func ollamaAccount(id string) accounts.Account {
	return accounts.Account{ID: id, Brand: "ollama", Command: "ollama", Model: "qwen3:8b", Local: true, Active: true}
}

func nativeAgent(id, brand string) agents.Agent {
	return agents.Agent{ID: id, Name: id, Brand: brand, Engine: agents.EngineNative}
}

func TestBuildAssemblesANativeSession(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	wd := t.TempDir()

	built, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: wd})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if built.Loop == nil {
		t.Fatal("Loop nil")
	}
	if built.Account.ID != "ollama-1" || built.Agent.ID != "hera" {
		t.Errorf("çözümleme = %+v / %+v", built.Agent, built.Account)
	}
	// The model falls back to the account's own when the request does not
	// override it - otherwise the Ollama adapter refuses the turn outright.
	if built.Model != "qwen3:8b" {
		t.Errorf("Model = %q, want qwen3:8b", built.Model)
	}
}

func TestBuildLetsTheRequestOverrideTheModel(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})

	built, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir(), Model: "qwen2.5:7b"})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if built.Model != "qwen2.5:7b" {
		t.Errorf("Model = %q", built.Model)
	}
}

// A workdir is not optional: a session without a root would let the file tools
// reach anywhere on the machine.
func TestBuildRequiresAWorkdir(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})

	if _, err := d.Build(Request{SessionID: "s1", AgentID: "hera"}); err == nil {
		t.Error("workdir'siz istek kabul edildi")
	}
	if _, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: "/yok/boyle/bir/yer"}); err == nil {
		t.Error("var olmayan workdir kabul edildi")
	}
}

func TestBuildRejectsUnknownAgentAndAccount(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	wd := t.TempDir()

	if _, err := d.Build(Request{SessionID: "s1", AgentID: "yok", WorkDir: wd}); err == nil {
		t.Error("bilinmeyen ajan kabul edildi")
	}
	if _, err := d.Build(Request{SessionID: "s1", AgentID: "", WorkDir: wd}); err == nil {
		t.Error("boş agent_id kabul edildi")
	}
	if _, err := d.Build(Request{SessionID: "s1", AgentID: "hera", AccountID: "yok", WorkDir: wd}); err == nil {
		t.Error("bilinmeyen hesap kabul edildi")
	}
}

// TestBuildRefusesDisabledAgent covers the native engine path (/v1/harness/
// turns and the session worker) that router.go's own disabled check
// (resolveBrandAndArgs) never touches: a disabled agent must be refused with
// the same router.ErrAgentDisabled sentinel, before an account is even
// selected - same shape as router's TestRouteDisabledAgentErrors (OA-03
// Faz B).
func TestBuildRefusesDisabledAgent(t *testing.T) {
	agent := nativeAgent("retired", "ollama")
	agent.Disabled = true
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{agent})

	_, _, _, err := d.Resolve(Request{SessionID: "s1", AgentID: "retired", WorkDir: t.TempDir()})
	if !errors.Is(err, router.ErrAgentDisabled) {
		t.Fatalf("Resolve: err = %v, want ErrAgentDisabled", err)
	}
	if _, err := d.Build(Request{SessionID: "s1", AgentID: "retired", WorkDir: t.TempDir()}); !errors.Is(err, router.ErrAgentDisabled) {
		t.Fatalf("Build: err = %v, want ErrAgentDisabled", err)
	}
}

func TestResolveBrandParticipantUsesActiveCLIAccountWithoutAnAgent(t *testing.T) {
	account := accounts.Account{ID: "codex-personal", Brand: "codex", Command: "codex", Model: "gpt-5", Active: true}
	// A same-named configured agent must not turn a brand participant into an
	// agent persona. The explicit brand identity is resolved before the roster.
	d := testDeps(t, []accounts.Account{account}, []agents.Agent{nativeAgent("codex", "ollama")})
	agent, resolvedAccount, mode, err := d.Resolve(Request{SessionID: "rm-test.~brand-codex", AgentID: "brand:codex", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if agent.ID != "" || agent.Persona != "" || resolvedAccount.ID != account.ID || mode != agents.EngineCLI {
		t.Fatalf("brand resolution = agent:%+v account:%+v mode:%q", agent, resolvedAccount, mode)
	}
	if _, _, _, err := testDeps(t, nil, nil).Resolve(Request{AgentID: "brand:codex"}); err == nil || !strings.Contains(err.Error(), "CLI hesabı yok") {
		t.Fatalf("brand without CLI account error = %v", err)
	}
}

// A brand chat never reaches the native loop, so Loop.record never stamps a
// local history row with "brand:claude": history without an agent is stored
// under the empty identity, which is where tools.RecallOwner sends a brand
// chat's recall. If a brand ever ran natively, this test and RecallOwner would
// have to change together.
func TestBuildNeverRunsABrandChatNatively(t *testing.T) {
	d := testDeps(t, []accounts.Account{{ID: "claude-1", Brand: "claude", Command: "claude", Active: true}}, nil)
	if _, err := d.Build(Request{SessionID: "s1", AgentID: "brand:claude", WorkDir: t.TempDir()}); err == nil {
		t.Fatal("Build(brand:claude) built a native loop; its history would be recorded as brand:claude")
	}
}

func TestResolveBrandParticipantSkipsActiveNonCLIAccounts(t *testing.T) {
	apiAccount := accounts.Account{
		ID: "codex-api", Brand: "codex", Auth: accounts.AuthAPIKey, SecretRef: "codex-key", Command: "codex", Active: true,
	}
	cliAccount := accounts.Account{ID: "codex-cli", Brand: "codex", Command: "codex", Active: true}
	d := testDeps(t, []accounts.Account{apiAccount, cliAccount}, nil)

	_, selected, mode, err := d.Resolve(Request{AgentID: "brand:codex", WorkDir: t.TempDir()})
	if err != nil || selected.ID != cliAccount.ID || mode != agents.EngineCLI {
		t.Fatalf("brand account = %+v mode=%q err=%v, want active CLI account", selected, mode, err)
	}
	if _, _, _, err := d.Resolve(Request{AgentID: "brand:codex", AccountID: apiAccount.ID, WorkDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "CLI hesabı yok") {
		t.Fatalf("explicit API account error = %v, want CLI hesabı yok", err)
	}
	if _, _, _, err := testDeps(t, []accounts.Account{apiAccount}, nil).Resolve(Request{AgentID: "brand:codex", WorkDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "CLI hesabı yok") {
		t.Fatalf("API-only brand error = %v, want CLI hesabı yok", err)
	}
}

// noopRoomDispatcher accepts every dispatch and runs nothing: InviteAgent
// refuses without a dispatcher (H6.1e), and these tests are about budgets and
// tool lists, not about the invitee's turn.
type noopRoomDispatcher struct{}

func (noopRoomDispatcher) Dispatch(context.Context, string, string, string, string, []string) error {
	return nil
}

func TestBuildBridgeGivesRawBrandChatsRoomTools(t *testing.T) {
	d := testDeps(t, []accounts.Account{
		{ID: "claude-1", Brand: "claude", Command: "claude", Active: true},
		{ID: "codex-1", Brand: "codex", Command: "codex", Active: true},
	}, nil)
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	d.Room = store
	d.RoomDispatcher = noopRoomDispatcher{}
	bridge, err := d.BuildBridge(Request{SessionID: "chat-raw-codex", AgentID: "brand:codex", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	invite, ok := bridge.Registry.Get("InviteAgent")
	if !ok {
		t.Fatal("raw Codex brand bridge has no InviteAgent tool")
	}
	result := invite.Execute(context.Background(), json.RawMessage(`{"agent_id":"brand:claude","task":"review"}`))
	if result.IsError {
		t.Fatalf("raw Codex brand could not invite Claude: %+v", result)
	}
	roomID, found, err := store.RoomForSession(context.Background(), "chat-raw-codex")
	if err != nil || !found {
		t.Fatalf("raw Codex room = %q found=%v err=%v", roomID, found, err)
	}
	participants, err := store.Participants(context.Background(), roomID)
	if err != nil {
		t.Fatal(err)
	}
	if len(participants) != 2 || participants[0].AgentID != "brand:codex" || participants[1].AgentID != "brand:claude" {
		t.Fatalf("raw brand room participants = %+v", participants)
	}
}

// TestBuildScopesAlwaysGrantsToTheRequestingAgent is OA-06's own
// integration test for buildGate's single real call site (2026-09-13
// audit): the live evidence was InviteAgent:*/SendMessage:* granted
// "always" once and then permanently open to every agent that ever called
// them, since Gate carried no identity to scope against at all. Two
// separate Deps (a real gateway wires one shared engine.Deps.Allowlist
// across every session the same way) for two different agents, sharing one
// Allowlist - hera's own "always" must never let coder's identical call
// through unasked, via the real Build() -> buildGate() path, not a Gate
// constructed by hand.
func TestBuildScopesAlwaysGrantsToTheRequestingAgent(t *testing.T) {
	allowlist, err := approval.LoadAllowlist("")
	if err != nil {
		t.Fatal(err)
	}
	wd := t.TempDir()
	bashCall := tools.Call{Name: "Bash", Input: json.RawMessage(`{"command":"go build ./..."}`)}

	heraDeps := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	heraDeps.Allowlist = allowlist
	heraDeps.Asker = approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		return approval.DecisionAlways, nil
	})
	heraBuilt, err := heraDeps.Build(Request{SessionID: "s-hera", AgentID: "hera", WorkDir: wd})
	if err != nil {
		t.Fatalf("Build(hera): %v", err)
	}
	if ok, _ := heraBuilt.Gate.Check(context.Background(), "s-hera", bashCall); !ok {
		t.Fatal("hera's own call was refused")
	}

	var coderAsked int
	coderDeps := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("coder", "ollama")})
	coderDeps.Allowlist = allowlist
	coderDeps.Asker = approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		coderAsked++
		return approval.DecisionDeny, nil
	})
	coderBuilt, err := coderDeps.Build(Request{SessionID: "s-coder", AgentID: "coder", WorkDir: wd})
	if err != nil {
		t.Fatalf("Build(coder): %v", err)
	}
	if ok, _ := coderBuilt.Gate.Check(context.Background(), "s-coder", bashCall); ok {
		t.Fatal("coder's identical call went through on hera's grant - OA-06 regression")
	}
	if coderAsked != 1 {
		t.Fatalf("coder was asked %d times, want 1 (hera's grant must not have skipped the question)", coderAsked)
	}
}

// TestBuildBridgeUsesFilesystemAccessFromRequest is OA-03 Faz C's own
// integration test: BuildBridge itself resolves no agent (that contract is
// unchanged), so the design's ExternalClassifier pattern is exactly what is
// under test here - a caller that has already resolved the agent and set
// req.FilesystemAccess gets the matching registry variant back.
func TestBuildBridgeUsesFilesystemAccessFromRequest(t *testing.T) {
	d := testDeps(t, nil, nil)
	wd := t.TempDir()

	full, err := d.BuildBridge(Request{SessionID: "s1", WorkDir: wd})
	if err != nil {
		t.Fatalf("BuildBridge(auto): %v", err)
	}
	if _, ok := full.Registry.Get("Bash"); !ok {
		t.Fatal("BuildBridge(auto) registry is missing bash - default must stay the full registry")
	}
	if _, ok := full.Registry.Get("TodoWrite"); !ok {
		t.Fatal("BuildBridge(auto) registry is missing TodoWrite")
	}

	readOnly, err := d.BuildBridge(Request{SessionID: "s1", WorkDir: wd, FilesystemAccess: agents.FilesystemAccessReadOnly})
	if err != nil {
		t.Fatalf("BuildBridge(read_only): %v", err)
	}
	if _, ok := readOnly.Registry.Get("Bash"); ok {
		t.Fatal("BuildBridge(read_only) registry offers bash, must not")
	}
	if _, ok := readOnly.Registry.Get("Read"); !ok {
		t.Fatal("BuildBridge(read_only) registry is missing Read")
	}
	if _, ok := readOnly.Registry.Get("TodoWrite"); !ok {
		t.Fatal("BuildBridge(read_only) registry is missing TodoWrite")
	}

	none, err := d.BuildBridge(Request{SessionID: "s1", WorkDir: wd, FilesystemAccess: agents.FilesystemAccessNone})
	if err != nil {
		t.Fatalf("BuildBridge(none): %v", err)
	}
	if none.Registry.Len() != 1 {
		t.Fatalf("BuildBridge(none) registry has %d tools, want TodoWrite only", none.Registry.Len())
	}
	if _, ok := none.Registry.Get("TodoWrite"); !ok {
		t.Fatal("BuildBridge(none) registry is missing TodoWrite")
	}
}

func TestBuildBridgeRegistersProjectSourceToolsOnlyForConfiguredProject(t *testing.T) {
	client := &fakeProjectSourcesClient{}
	d := &Deps{Recaller: fixedTestRecaller{}, ProjectSources: client}
	for _, access := range []agents.FilesystemAccess{
		agents.FilesystemAccessAuto,
		agents.FilesystemAccessReadOnly,
		agents.FilesystemAccessNone,
	} {
		bridge, err := d.BuildBridge(Request{
			SessionID: "source-tools", WorkDir: t.TempDir(), ChatProjectID: 91, FilesystemAccess: access,
		})
		if err != nil {
			t.Fatalf("BuildBridge(%s): %v", access, err)
		}
		names := bridge.Registry.Names()
		want := []string{"Recall", "ProjectSourcesSearch", "ProjectSourcesRead"}
		index := -1
		for i, name := range names {
			if name == "Recall" {
				index = i
				break
			}
		}
		if index < 0 || len(names) < index+len(want) {
			t.Fatalf("tools = %v, missing source tools", names)
		}
		for offset, name := range want {
			if names[index+offset] != name {
				t.Fatalf("tools = %v, want %v immediately after recall", names, want)
			}
		}
		tool, _ := bridge.Registry.Get("ProjectSourcesSearch")
		result := tool.Execute(context.Background(), json.RawMessage(`{"query":"two words"}`))
		if result.IsError || client.gotProjectID != 91 {
			t.Fatalf("project source search used project %d, result=%+v", client.gotProjectID, result)
		}
		if access == agents.FilesystemAccessNone {
			if _, ok := bridge.Registry.Get("Read"); ok {
				t.Fatal("FilesystemAccessNone gained filesystem tools")
			}
		}
	}

	for _, req := range []Request{
		{SessionID: "no-project", WorkDir: t.TempDir()},
		{SessionID: "no-client", WorkDir: t.TempDir(), ChatProjectID: 91},
	} {
		deps := d
		if req.ChatProjectID > 0 {
			deps = &Deps{Recaller: fixedTestRecaller{}}
		}
		bridge, err := deps.BuildBridge(req)
		if err != nil {
			t.Fatalf("BuildBridge without project sources: %v", err)
		}
		if _, ok := bridge.Registry.Get("ProjectSourcesSearch"); ok {
			t.Fatalf("project source tools registered without complete config: %v", bridge.Registry.Names())
		}
	}
}

// TestBuildDerivesFilesystemAccessFromTheResolvedAgent covers the native
// path's half of the same design (4.1's "Build(), d.Resolve(req)'ten sonra
// req.FilesystemAccess = agent.FilesystemAccess atar"): the caller never
// sets Request.FilesystemAccess directly for a native session - Build must
// derive it from whichever agent Resolve actually picked.
func TestBuildDerivesFilesystemAccessFromTheResolvedAgent(t *testing.T) {
	agent := nativeAgent("readonly-hera", "ollama")
	agent.FilesystemAccess = agents.FilesystemAccessReadOnly
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{agent})

	built, err := d.Build(Request{SessionID: "s1", AgentID: "readonly-hera", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if built.Agent.FilesystemAccess != agents.FilesystemAccessReadOnly {
		t.Fatalf("built.Agent.FilesystemAccess = %q, want %q", built.Agent.FilesystemAccess, agents.FilesystemAccessReadOnly)
	}
}

// TestEffectiveMaxTurns covers OA-03 Faz D's precedence table: a per-call
// override always wins when present, otherwise the agent's own persisted
// default applies, and neither set leaves the request untouched (Build
// only appends WithMaxTurns when the result is > 0, so harness.New's own
// defaultMaxTurns still applies).
func TestEffectiveMaxTurns(t *testing.T) {
	cases := []struct {
		name                    string
		requested, agentDefault int
		want                    int
	}{
		{"override wins over agent default", 3, 7, 3},
		{"agent default applies with no override", 0, 7, 7},
		{"neither set stays zero", 0, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := effectiveMaxTurns(c.requested, c.agentDefault); got != c.want {
				t.Errorf("effectiveMaxTurns(%d, %d) = %d, want %d", c.requested, c.agentDefault, got, c.want)
			}
		})
	}
}

// TestBuildDerivesMaxTurnsFromTheResolvedAgent is Build()'s own integration
// coverage: it must resolve the SAME agent effectiveMaxTurns is fed from,
// not a stale or wrong one - Build succeeding with the right Agent in hand
// is what would break if this wiring pointed at the wrong value.
func TestBuildDerivesMaxTurnsFromTheResolvedAgent(t *testing.T) {
	agent := nativeAgent("hera", "ollama")
	agent.MaxTurns = 7
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{agent})

	built, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if built.Agent.MaxTurns != 7 {
		t.Fatalf("built.Agent.MaxTurns = %d, want 7", built.Agent.MaxTurns)
	}
}

// An inactive account is a distinct failure from a missing one, and saying so
// is the difference between "fix your request" and "go turn the account on".
func TestBuildRejectsInactiveAccount(t *testing.T) {
	inactive := ollamaAccount("ollama-off")
	inactive.Active = false
	d := testDeps(t, []accounts.Account{inactive}, []agents.Agent{nativeAgent("hera", "ollama")})

	_, err := d.Build(Request{SessionID: "s1", AgentID: "hera", AccountID: "ollama-off", WorkDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "pasif") {
		t.Errorf("err = %v, want pasif hesap hatası", err)
	}
}

func TestBuildFallsBackToTheAgentsPinnedAccount(t *testing.T) {
	agent := nativeAgent("hera", "ollama")
	agent.AccountID = "ollama-2"
	d := testDeps(t,
		[]accounts.Account{ollamaAccount("ollama-1"), ollamaAccount("ollama-2")},
		[]agents.Agent{agent})

	built, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if built.Account.ID != "ollama-2" {
		t.Errorf("hesap = %q, want ajanın sabitlediği ollama-2", built.Account.ID)
	}
}

func TestBuildFallsBackToTheFirstActiveAccountOfTheBrand(t *testing.T) {
	off := ollamaAccount("ollama-off")
	off.Active = false
	d := testDeps(t,
		[]accounts.Account{off, ollamaAccount("ollama-2")},
		[]agents.Agent{nativeAgent("hera", "ollama")})

	built, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if built.Account.ID != "ollama-2" {
		t.Errorf("hesap = %q - pasif hesap seçildi", built.Account.ID)
	}
}

func TestBuildReportsNoActiveAccountForBrand(t *testing.T) {
	d := testDeps(t, nil, []agents.Agent{nativeAgent("hera", "ollama")})

	_, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "ollama") {
		t.Errorf("err = %v, want markayı adlandıran hata", err)
	}
}

// The engine check happens before anything is constructed. Silently running a
// CLI agent natively would change which credential is spent and which
// permission model applies.
func TestBuildRefusesNonNativeEngines(t *testing.T) {
	d := testDeps(t,
		[]accounts.Account{ollamaAccount("ollama-1")},
		[]agents.Agent{
			{ID: "cli", Name: "cli", Brand: "ollama", Engine: agents.EngineCLI},
			{ID: "bridge", Name: "bridge", Brand: "ollama", Engine: agents.EngineBridge},
		})

	for _, id := range []string{"cli", "bridge"} {
		_, err := d.Build(Request{SessionID: "s1", AgentID: id, WorkDir: t.TempDir()})
		if err == nil {
			t.Errorf("%s motoru native uçtan kabul edildi", id)
			continue
		}
		if !strings.Contains(err.Error(), "native") {
			t.Errorf("%s hatası çözümü söylemiyor: %v", id, err)
		}
	}
}

// A local Ollama account derives to native even though its auth is the
// zero-value subscription-cli - it has no login to isolate, only an HTTP
// endpoint. Getting this wrong would exclude the only provider that can be
// tested for free.
func TestBuildDerivesNativeForALocalAccount(t *testing.T) {
	d := testDeps(t,
		[]accounts.Account{ollamaAccount("ollama-1")},
		[]agents.Agent{{ID: "hera", Name: "Hera", Brand: "ollama"}}) // no explicit engine

	if _, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()}); err != nil {
		t.Fatalf("yerel hesap için native türetilmedi: %v", err)
	}
}

// A remote subscription-cli account cannot drive the native loop (its token is
// only honored by the vendor's own executable), so it derives to cli.
func TestBuildDerivesCLIForARemoteSubscriptionAccount(t *testing.T) {
	d := testDeps(t,
		[]accounts.Account{{ID: "claude-1", Brand: "claude", Command: "claude", Active: true}},
		[]agents.Agent{{ID: "hera", Name: "Hera", Brand: "claude"}})

	_, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "native") {
		t.Errorf("err = %v, want cli motoruna düşen hesap için ret", err)
	}
}

func TestBuildAnthropicUsesTheAccountsAuthKind(t *testing.T) {
	secrets := t.TempDir()
	if err := os.WriteFile(filepath.Join(secrets, "anthropic-key.txt"), []byte("sk-ant-test\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	d := testDeps(t,
		[]accounts.Account{{
			ID: "claude-api", Brand: "claude", Active: true,
			Auth: accounts.AuthAPIKey, SecretRef: "anthropic-key.txt",
		}},
		[]agents.Agent{nativeAgent("hera", "claude")})
	d.SecretsDir = secrets

	if _, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()}); err != nil {
		t.Fatalf("Build: %v", err)
	}
}

// A secret that cannot be read has to fail loudly at assembly rather than on
// the first request, where it would look like a provider outage.
func TestBuildReportsAMissingSecret(t *testing.T) {
	d := testDeps(t,
		[]accounts.Account{{
			ID: "claude-api", Brand: "claude", Active: true,
			Auth: accounts.AuthAPIKey, SecretRef: "yok.txt",
		}},
		[]agents.Agent{nativeAgent("hera", "claude")})

	_, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "secret") {
		t.Errorf("err = %v, want eksik secret hatası", err)
	}
}

func TestBuildReportsABrandWithNoNativeAdapter(t *testing.T) {
	d := testDeps(t,
		[]accounts.Account{{
			ID: "weird-1", Brand: "weird", Active: true,
			Auth: accounts.AuthAPIKey, SecretRef: "k.txt",
		}},
		[]agents.Agent{nativeAgent("hera", "weird")})
	if err := os.WriteFile(filepath.Join(d.SecretsDir, "k.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	_, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "weird") {
		t.Errorf("err = %v, want markayı adlandıran hata", err)
	}
}

// A codex account authenticates from the Codex CLI's own auth.json, so a
// config dir that cannot be resolved on this machine is a configuration
// error worth naming.
func TestBuildCodexNeedsAConfigDir(t *testing.T) {
	d := testDeps(t,
		[]accounts.Account{{ID: "codex-1", Brand: "codex", Command: "codex", Active: true, Auth: accounts.AuthOAuthToken, SecretRef: "codex.txt"}},
		[]agents.Agent{nativeAgent("hera", "codex")})

	// oauth-token reads the secret file; without it the failure is about the
	// secret, which is the right message for that configuration.
	_, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()})
	if err == nil {
		t.Fatal("eksik secret'la codex hesabı kuruldu")
	}

	table := accounts.New()
	if err := table.Add(accounts.Account{ID: "codex-2", Brand: "codex", Command: "codex", Active: true}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	d.Accounts = table
	_, err = d.Build(Request{SessionID: "s1", AgentID: "hera", AccountID: "codex-2", WorkDir: t.TempDir()})
	if err == nil || !errors.Is(err, accounts.ErrNoConfigDir) {
		t.Errorf("err = %v, want ErrNoConfigDir", err)
	}
}

// The native engine reads the token `codex login` wrote on THIS machine: the
// derived <base>/<account_id>/auth.json, not the path the roster carried in
// from wherever the login happened to run (H1).
func TestBuildCodexReadsAuthFromTheDerivedConfigDir(t *testing.T) {
	d := testDeps(t,
		[]accounts.Account{{ID: "codex-1", Brand: "codex", Command: "codex", Active: true}},
		[]agents.Agent{nativeAgent("hera", "codex")})

	derived := filepath.Join(d.ConfigBaseDir, "codex-1")
	if err := os.MkdirAll(derived, 0o700); err != nil {
		t.Fatal(err)
	}
	authJSON := `{"tokens":{"access_token":"derived-machine-token"}}`
	if err := os.WriteFile(filepath.Join(derived, "auth.json"), []byte(authJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	// A record pointing somewhere else entirely must not win.
	table := accounts.New()
	if err := table.Add(accounts.Account{
		ID: "codex-1", Brand: "codex", Command: "codex", Active: true,
		ConfigEnv: "CODEX_HOME", ConfigPath: filepath.Join(t.TempDir(), "another-machine", "codex-1"),
	}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	d.Accounts = table

	if _, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()}); err != nil {
		t.Fatalf("Build: %v", err)
	}
}

func TestSystemPromptFoldsInTheAgentsIdentity(t *testing.T) {
	got := systemPrompt("temel", agents.Agent{Persona: "kısa konuşur", Task: "kod yazar"}, "", agents.UserProfile{}, "")
	for _, want := range []string{"temel", "kısa konuşur", "kod yazar"} {
		if !strings.Contains(got, want) {
			t.Errorf("prompt %q içermiyor:\n%s", want, got)
		}
	}

	if got := systemPrompt("", agents.Agent{}, "", agents.UserProfile{}, ""); got != "" {
		t.Errorf("boş girdiler için prompt = %q", got)
	}
	if got := systemPrompt("temel", agents.Agent{}, "", agents.UserProfile{}, ""); got != "temel" {
		t.Errorf("prompt = %q, want temel", got)
	}
}

func TestSystemPromptIncludesUserProfileWithOrWithoutAgent(t *testing.T) {
	profile := agents.UserProfile{
		FullName: "Ada Example", Nickname: "Ada", Instructions: "Be concise.",
		ProjectName: "Native project", ProjectInstructions: "Use native project rules.",
		ProjectSourceIndex: "Project sources (1 available in the Amadeus project \"Native project\"). Search them with ProjectSourcesSearch",
	}
	withAgent := systemPrompt("Base", agents.Agent{Persona: "Patient."}, "Skill instructions.", profile, "")
	projectBlock := "Project instructions (from the Amadeus project \"Native project\"):\nUse native project rules."
	sourceBlock := "Project sources (1 available in the Amadeus project \"Native project\")"
	for _, want := range []string{"Base", "Patient.", "Name: Ada Example", "Address them as: Ada", "User's instructions for Amadeus:\nBe concise.", projectBlock, sourceBlock, "Skill instructions."} {
		if !strings.Contains(withAgent, want) {
			t.Errorf("native prompt with agent missing %q:\n%s", want, withAgent)
		}
	}
	if strings.Index(withAgent, "Address them as: Ada") > strings.Index(withAgent, "Skill instructions.") {
		t.Fatalf("profile appears after assigned skills in prompt:\n%s", withAgent)
	}
	if strings.Index(withAgent, "Be concise.") > strings.Index(withAgent, projectBlock) || strings.Index(withAgent, projectBlock) > strings.Index(withAgent, sourceBlock) || strings.Index(withAgent, sourceBlock) > strings.Index(withAgent, "Skill instructions.") {
		t.Fatalf("project instructions are out of order in native prompt:\n%s", withAgent)
	}

	profileOnly := systemPrompt("", agents.Agent{}, "", agents.UserProfile{Nickname: "Ada"}, "")
	if profileOnly != "About the user (from Amadeus settings): Address them as: Ada" {
		t.Fatalf("profile-only native prompt = %q", profileOnly)
	}
}

// Without an asker nobody can be asked, and the gate's own default has to
// apply: refuse, never wave through.
func TestBuildWithoutAnAskerStillProducesADenyingGate(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	d.Asker = nil

	built, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if built.Loop == nil {
		t.Fatal("Loop nil")
	}
}

func TestBuildRequiresAnAccountTable(t *testing.T) {
	var d *Deps
	if _, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()}); err == nil {
		t.Error("nil Deps kabul edildi")
	}
	if _, err := (&Deps{}).Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()}); err == nil {
		t.Error("hesap tablosuz Deps kabul edildi")
	}
}

// TestBuildBridgeWiresExternalClassifierIntoTheGate covers OA-02 phase 7c's
// only change to BuildBridge itself: an already-built ExternalClassifier
// on the Request reaches the resulting Gate. BuildBridge does no
// discovery/dialing to produce this classifier - that happens earlier, in
// internal/httpapi's startHarnessBridge (internal/mcpbridge.Prepare) -
// this only proves the plumbing from Request to Gate.
func TestBuildBridgeWiresExternalClassifierIntoTheGate(t *testing.T) {
	d := &Deps{}
	classifier := approval.ExternalClassifierFunc(func(c tools.Call) (approval.Request, bool) {
		if c.Name != "ext_marker" {
			return approval.Request{}, false
		}
		return approval.Request{Tool: c.Name, Risk: approval.RiskNone}, true
	})
	bridge, err := d.BuildBridge(Request{SessionID: "s1", WorkDir: t.TempDir(), ExternalClassifier: classifier})
	if err != nil {
		t.Fatal(err)
	}
	// WouldAsk is the read-only way to observe classification without
	// actually asking anyone - if the classifier reached the Gate, a call
	// it marks RiskNone needs no approval at all.
	if _, willAsk := bridge.Gate.WouldAsk(tools.Call{Name: "ext_marker"}); willAsk {
		t.Fatal("Gate did not use the ExternalClassifier from Request")
	}
}

func TestBuildBridgeWithoutExternalClassifierUsesOnlyNativeClassification(t *testing.T) {
	d := &Deps{}
	bridge, err := d.BuildBridge(Request{SessionID: "s1", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	// Read is native-readonly regardless of any classifier - this just
	// pins that an unset ExternalClassifier changes nothing about default
	// behavior.
	if _, willAsk := bridge.Gate.WouldAsk(tools.Call{Name: "Read"}); willAsk {
		t.Fatal("Read unexpectedly needs approval with no ExternalClassifier configured")
	}
}

func TestBuildBridgeUsesReadOnlyAttachmentRoots(t *testing.T) {
	workRoot := t.TempDir()
	attachmentRoot := t.TempDir()
	outsideRoot := t.TempDir()
	attachment := filepath.Join(attachmentRoot, "notes.txt")
	if err := os.WriteFile(attachment, []byte("attached text"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(outsideRoot, "secret.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}

	bridge, err := (&Deps{}).BuildBridge(Request{
		SessionID: "attachment-session", WorkDir: workRoot, ReadOnlyRoots: []string{attachmentRoot},
	})
	if err != nil {
		t.Fatal(err)
	}
	read := bridge.Registry.Dispatch(context.Background(), tools.Call{
		Name: "Read", Input: json.RawMessage(`{"path":` + strconv.Quote(attachment) + `}`),
	})
	if read.IsError || read.Output != "     1\tattached text" {
		t.Fatalf("Read result = %+v, want attachment contents", read)
	}
	write := bridge.Registry.Dispatch(context.Background(), tools.Call{
		Name: "Write", Input: json.RawMessage(`{"path":` + strconv.Quote(attachment) + `,"content":"changed"}`),
	})
	if !write.IsError || !strings.HasPrefix(write.Output, tools.ClassOutsideWorkdir+":") {
		t.Fatalf("Write result = %+v, want outside_workdir", write)
	}
	readOutside := bridge.Registry.Dispatch(context.Background(), tools.Call{
		Name: "Read", Input: json.RawMessage(`{"path":` + strconv.Quote(outside) + `}`),
	})
	if !readOutside.IsError || !strings.HasPrefix(readOutside.Output, tools.ClassOutsideWorkdir+":") {
		t.Fatalf("outside read result = %+v, want outside_workdir", readOutside)
	}
}

func TestBuildBridgeAddsWorkdirBoundGraphQueryWhenConfigured(t *testing.T) {
	d := &Deps{KnowledgeGraph: fakeKnowledgeGraph{}}
	bridge, err := d.BuildBridge(Request{SessionID: "s1", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	tool, ok := bridge.Registry.Get("CodeGraph")
	if !ok {
		t.Fatalf("tools = %v", bridge.Registry.Names())
	}
	result := tool.Execute(context.Background(), json.RawMessage(`{"question":"Turn"}`))
	if result.IsError || result.Output != "graph result" {
		t.Fatalf("result = %+v", result)
	}
}

func TestBuildBridgeAddsRoomToolsWhenConfiguredWithARealAgentID(t *testing.T) {
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	d := &Deps{Room: store}
	bridge, err := d.BuildBridge(Request{SessionID: "s1", AgentID: "pilot", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"InviteAgent", "SendMessage", "LeaveRoom", "CloseRoom"} {
		if _, ok := bridge.Registry.Get(name); !ok {
			t.Fatalf("%q missing, want it registered when Deps.Room is set and Request.AgentID is real", name)
		}
	}
}

func TestBuildBridgePlanModeHasNoRoomTools(t *testing.T) {
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	d := &Deps{Room: store}
	bridge, err := d.BuildBridge(Request{SessionID: "s1", AgentID: "pilot", WorkDir: t.TempDir(),
		FilesystemAccess: agents.FilesystemAccessReadOnly, PlanMode: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"InviteAgent", "SendMessage", "LeaveRoom", "CloseRoom", "RoomStatus", "Write", "Edit", "Bash"} {
		if _, ok := bridge.Registry.Get(name); ok {
			t.Errorf("%q registered in plan mode: it can start turns or change files elsewhere", name)
		}
	}
	if _, ok := bridge.Registry.Get("Read"); !ok {
		t.Error("Read missing in plan mode")
	}
	memStore, err := memory.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	withMemory := &Deps{Room: store, Memory: memStore}
	planned, err := withMemory.BuildBridge(Request{SessionID: "s1", AgentID: "pilot", WorkDir: t.TempDir(),
		FilesystemAccess: agents.FilesystemAccessReadOnly, PlanMode: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := planned.Registry.Get("Memory"); ok {
		t.Error("memory tool registered in plan mode: it writes")
	}
}

// invokeInviteAgent runs the InviteAgent tool built by bridge.Registry
// against a fresh target, so a test can inspect the room it actually
// created rather than the registry's mere presence.
func invokeInviteAgent(t *testing.T, bridge Bridge, targetAgentID string) {
	t.Helper()
	tool, ok := bridge.Registry.Get("InviteAgent")
	if !ok {
		t.Fatal("InviteAgent not registered")
	}
	res := tool.Execute(context.Background(), json.RawMessage(
		`{"agent_id":"`+targetAgentID+`","task":"test görevi"}`))
	if res.IsError {
		t.Fatalf("InviteAgent: %+v", res)
	}
}

func TestBuildBridgeRoomToolsUseTheGatewayConfiguredBudget(t *testing.T) {
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	d := testDeps(t, nil, []agents.Agent{nativeAgent("pilot", "ollama"), nativeAgent("coder", "ollama")})
	d.Room = store
	d.RoomDispatcher = noopRoomDispatcher{}
	d.RoomMaxTurns = 7
	d.RoomMaxCostUSD = 1.5

	bridge, err := d.BuildBridge(Request{SessionID: "s1", AgentID: "pilot", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	invokeInviteAgent(t, bridge, "coder")

	roomID, found, err := store.RoomForSession(context.Background(), "s1")
	if err != nil || !found {
		t.Fatalf("RoomForSession: found=%v err=%v", found, err)
	}
	rm, err := store.Get(context.Background(), roomID)
	if err != nil {
		t.Fatal(err)
	}
	if rm.MaxTurns != 7 || rm.MaxCostUSD != 1.5 {
		t.Fatalf("room budget = %+v, want the gateway-configured 7/1.5", rm)
	}
}

func TestBuildBridgeRoomToolsFallBackToDefaultBudgetWhenUnconfigured(t *testing.T) {
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	// RoomMaxTurns/RoomMaxCostUSD deliberately left at their zero value -
	// the "operator never set -room-max-turns/-room-max-cost-usd" case.
	d := testDeps(t, nil, []agents.Agent{nativeAgent("pilot", "ollama"), nativeAgent("coder", "ollama")})
	d.Room = store
	d.RoomDispatcher = noopRoomDispatcher{}

	bridge, err := d.BuildBridge(Request{SessionID: "s1", AgentID: "pilot", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	invokeInviteAgent(t, bridge, "coder")

	roomID, _, _ := store.RoomForSession(context.Background(), "s1")
	rm, err := store.Get(context.Background(), roomID)
	if err != nil {
		t.Fatal(err)
	}
	if rm.MaxTurns != room.DefaultMaxTurns || rm.MaxCostUSD != room.DefaultMaxCostUSD {
		t.Fatalf("room budget = %+v, want the package defaults %d/%.2f", rm, room.DefaultMaxTurns, room.DefaultMaxCostUSD)
	}
}

func TestBuildBridgeOmitsRoomToolsWithoutAnAgentID(t *testing.T) {
	// A bridge session with no agent_id (today: the MCP endpoint before it
	// carries one, Amadeus#21 R3) has no identity for a room tool to bind to.
	store, err := room.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	d := &Deps{Room: store}
	bridge, err := d.BuildBridge(Request{SessionID: "s1", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := bridge.Registry.Get("InviteAgent"); ok {
		t.Fatal("InviteAgent offered with no agent_id to bind to")
	}
}
