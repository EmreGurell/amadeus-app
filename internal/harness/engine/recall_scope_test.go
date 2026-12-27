package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/history"
	"amadeus/internal/harness/tools"
)

// H4.1d: Recall's scope all. Sessions of every agent whose record is not
// memory-isolated, plus agent-less chats; never an isolated agent's, never an
// agent's with no record. Isolation is read when the search runs. An isolated
// agent's session, and the sessionless raw MCP endpoint, have no scope all.
//
// Fixture: hera and zeus (visible), iris (isolated), "gone" (sessions but no
// record), one agent-less chat, and zeus's own running session "zeus-now".

const (
	recallHeraText  = "kuzgun planı: depo taşıması"
	recallIrisText  = "kuzgun planı: yalıtılmış sır"
	recallGoneText  = "kuzgun planı: silinmiş ajan"
	recallPlainText = "kuzgun planı: ajansız sohbet"
	recallZeusText  = "kuzgun planı: zeusun eski oturumu"
	recallNowText   = "kuzgun planı: zeusun şimdiki oturumu"
)

func recallScopeDeps(t *testing.T) *Deps {
	t.Helper()
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{
		nativeAgent("hera", "ollama"),
		nativeAgent("zeus", "ollama"),
		{ID: "iris", Name: "iris", Brand: "ollama", Engine: agents.EngineNative, Memory: agents.Memory{Isolated: true}},
	})
	store, err := history.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	for _, m := range []history.Message{
		{SessionID: "hera-1", Role: history.RoleUser, Content: recallHeraText, AgentID: "hera"},
		{SessionID: "iris-1", Role: history.RoleUser, Content: recallIrisText, AgentID: "iris"},
		{SessionID: "gone-1", Role: history.RoleUser, Content: recallGoneText, AgentID: "gone"},
		{SessionID: "plain-1", Role: history.RoleUser, Content: recallPlainText},
		{SessionID: "zeus-1", Role: history.RoleUser, Content: recallZeusText, AgentID: "zeus"},
		{SessionID: "zeus-now", Role: history.RoleUser, Content: recallNowText, AgentID: "zeus"},
	} {
		if _, err := store.Append(context.Background(), m); err != nil {
			t.Fatal(err)
		}
	}
	d.History = store
	return d
}

func recallTool(t *testing.T, reg *tools.Registry) tools.Tool {
	t.Helper()
	tool, ok := reg.Get(tools.ToolRecall)
	if !ok {
		t.Fatal("registry has no Recall tool")
	}
	return tool
}

func recallCall(t *testing.T, reg *tools.Registry, args map[string]any) tools.Result {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return recallTool(t, reg).Execute(context.Background(), raw)
}

// recallScopeEnum is the Recall tool's scope enum; nil when the schema has no
// scope parameter at all.
func recallScopeEnum(t *testing.T, reg *tools.Registry) []string {
	t.Helper()
	var s struct {
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(recallTool(t, reg).Schema().Parameters, &s); err != nil {
		t.Fatal(err)
	}
	p, ok := s.Properties["scope"]
	if !ok {
		return nil
	}
	if p.Enum == nil {
		return []string{}
	}
	return p.Enum
}

// registries builds the session both ways, native Build and BuildBridge: the
// two share one binding.
func recallRegistries(t *testing.T, d *Deps, req Request) map[string]*tools.Registry {
	t.Helper()
	req.WorkDir = t.TempDir()
	built, err := d.Build(req)
	if err != nil {
		t.Fatalf("Build(%s): %v", req.AgentID, err)
	}
	bridge, err := d.BuildBridge(req)
	if err != nil {
		t.Fatalf("BuildBridge(%s): %v", req.AgentID, err)
	}
	return map[string]*tools.Registry{"Build": built.Registry, "BuildBridge": bridge.Registry}
}

func assertHas(t *testing.T, label, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("%s: output lacks %q:\n%s", label, w, out)
		}
	}
}

func assertLacks(t *testing.T, label, out string, leaks ...string) {
	t.Helper()
	for _, l := range leaks {
		if strings.Contains(out, l) {
			t.Errorf("%s: output has %q:\n%s", label, l, out)
		}
	}
}

// Kabul 1 and the security boundary, history.db source.
func TestRecallScopeAllAcrossAgentsOverHistory(t *testing.T) {
	d := recallScopeDeps(t)
	for name, reg := range recallRegistries(t, d, Request{SessionID: "zeus-now", AgentID: "zeus"}) {
		if got := strings.Join(recallScopeEnum(t, reg), ","); got != "self,all" {
			t.Errorf("%s: zeus scope enum = %q, want self,all", name, got)
		}
		res := recallCall(t, reg, map[string]any{"query": "kuzgun", "scope": "all"})
		if res.IsError {
			t.Fatalf("%s: scope all: %s", name, res.Output)
		}
		assertHas(t, name+" all", res.Output, recallHeraText, "(hera)", recallPlainText, recallZeusText)
		assertLacks(t, name+" all", res.Output, recallIrisText, recallGoneText, recallNowText)

		for _, args := range []map[string]any{{"query": "kuzgun"}, {"query": "kuzgun", "scope": "self"}} {
			res := recallCall(t, reg, args)
			assertHas(t, name+" self", res.Output, recallZeusText)
			assertLacks(t, name+" self", res.Output, recallHeraText, recallPlainText, recallIrisText, recallGoneText, recallNowText)
		}
	}
}

// The isolated agent's session has no scope all (no parameter, the old
// description), a call naming it is refused, and self still finds its own.
func TestRecallIsolatedAgentHasNoScopeAll(t *testing.T) {
	d := recallScopeDeps(t)
	for name, reg := range recallRegistries(t, d, Request{SessionID: "iris-now", AgentID: "iris"}) {
		if enum := recallScopeEnum(t, reg); enum != nil {
			t.Errorf("%s: iris has a scope parameter %v", name, enum)
		}
		res := recallCall(t, reg, map[string]any{"query": "kuzgun", "scope": "all"})
		if !res.IsError || !strings.HasPrefix(res.Output, tools.ClassInvalidInput+":") {
			t.Errorf("%s: iris scope all -> %q, want refused", name, res.Output)
		}
		for _, args := range []map[string]any{{"query": "kuzgun"}, {"query": "kuzgun", "scope": "self"}} {
			res := recallCall(t, reg, args)
			assertHas(t, name+" iris self", res.Output, recallIrisText)
			assertLacks(t, name+" iris self", res.Output, recallHeraText, recallPlainText, recallZeusText, recallGoneText)
		}
	}
}

// Isolation is read when the search runs: one built session sees hera's
// sessions leave scope all once hera is isolated, come back once it is not,
// and leave again when hera's record is deleted.
func TestRecallScopeAllReadsIsolationAtSearchTime(t *testing.T) {
	d := recallScopeDeps(t)
	bridge, err := d.BuildBridge(Request{SessionID: "zeus-now", AgentID: "zeus", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	all := func() string {
		return recallCall(t, bridge.Registry, map[string]any{"query": "kuzgun", "scope": "all"}).Output
	}
	setIsolated := func(id string, on bool) {
		a, ok := d.Agents.Resolve(id)
		if !ok {
			t.Fatalf("no agent %s", id)
		}
		a.Memory.Isolated = on
		if err := d.Agents.Update(id, a); err != nil {
			t.Fatal(err)
		}
	}

	assertHas(t, "before", all(), recallHeraText)
	setIsolated("hera", true)
	assertLacks(t, "hera isolated", all(), recallHeraText)
	setIsolated("hera", false)
	setIsolated("iris", false)
	out := all()
	assertHas(t, "hera back, iris opened", out, recallHeraText, recallIrisText)
	if err := d.Agents.Remove("hera"); err != nil {
		t.Fatal(err)
	}
	assertLacks(t, "hera deleted", all(), recallHeraText)
}

// The raw MCP endpoint (/v1/mcp, `amadeus mcp-serve`) keeps today's Recall:
// bound to the claimed agent id, no scope parameter, scope all refused.
func TestRawMCPSessionHasNoRecallScopeAll(t *testing.T) {
	d := recallScopeDeps(t)
	bridge, err := d.BuildBridge(Request{SessionID: "mcp-1", AgentID: "zeus", WorkDir: t.TempDir(), MemorySharedOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if enum := recallScopeEnum(t, bridge.Registry); enum != nil {
		t.Fatalf("raw MCP Recall has a scope parameter %v", enum)
	}
	if res := recallCall(t, bridge.Registry, map[string]any{"query": "kuzgun", "scope": "all"}); !res.IsError {
		t.Fatalf("raw MCP scope all -> %q, want refused", res.Output)
	}
	res := recallCall(t, bridge.Registry, map[string]any{"query": "kuzgun"})
	assertHas(t, "raw MCP self", res.Output, recallZeusText)
	assertLacks(t, "raw MCP self", res.Output, recallHeraText, recallPlainText, recallIrisText)
}

// fakeChatBackend is the dashboard's GET /chat/sessions/search over a fixed
// set of chats. With honorParams it applies the H4.1d parameters the way the
// new backend does, its own isolation list included; without, it is a
// backend older than them: scope and the exclusions are ignored and, with no
// agent_id either, every chat comes back.
type fakeChatBackend struct {
	honorParams bool
	isolated    map[string]bool // the backend's own memory_isolated
	known       map[string]bool // the backend's own agents table

	mu   sync.Mutex
	last url.Values
}

type fakeChat struct {
	id      int
	agentID string // "" stored as NULL
	cli     string
	text    string
}

var fakeChats = []fakeChat{
	{1, "hera", "cli-hera", recallHeraText},
	{2, "iris", "cli-iris", recallIrisText},
	{3, "gone", "cli-gone", recallGoneText},
	{4, "", "cli-plain", recallPlainText},
	{5, "zeus", "cli-zeus", recallZeusText},
	{6, "zeus", "cli-now", recallNowText},
}

func (b *fakeChatBackend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	values := r.URL.Query()
	b.mu.Lock()
	b.last = values
	b.mu.Unlock()
	_, hasAgent := values["agent_id"]
	excluded := map[string]bool{}
	for _, id := range strings.Split(values.Get("exclude_agent_ids"), ",") {
		excluded[strings.TrimSpace(id)] = true
	}
	var rows []map[string]any
	for _, c := range fakeChats {
		if b.honorParams {
			if values.Get("exclude_cli_session_id") == c.cli {
				continue
			}
			switch {
			case values.Get("scope") == "all":
				if c.agentID != "" && (!b.known[c.agentID] || b.isolated[c.agentID] || excluded[c.agentID]) {
					continue
				}
			case hasAgent:
				if c.agentID != values.Get("agent_id") {
					continue
				}
			}
		}
		var agent any
		if c.agentID != "" {
			agent = c.agentID
		}
		rows = append(rows, map[string]any{
			"id": c.id, "agent_id": agent,
			"match": map[string]any{"seq": 1, "role": "user", "snippet": c.text},
		})
	}
	if rows == nil {
		rows = []map[string]any{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rows)
}

func (b *fakeChatBackend) params() url.Values {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.last
}

func backendRecallDeps(t *testing.T, backend *fakeChatBackend) *Deps {
	t.Helper()
	d := recallScopeDeps(t)
	server := httptest.NewServer(backend)
	t.Cleanup(server.Close)
	r := NewDashboardChatRecaller(server.URL, "")
	r.client = server.Client()
	d.Recaller = r
	return d
}

// Kabul 1 and the security boundary, dashboard backend source, against the
// new backend and against one that ignores every new parameter.
func TestRecallScopeAllAcrossAgentsOverTheBackend(t *testing.T) {
	for _, tc := range []struct {
		name    string
		backend *fakeChatBackend
	}{
		{"new backend", &fakeChatBackend{honorParams: true,
			known: map[string]bool{"hera": true, "zeus": true, "iris": true}, isolated: map[string]bool{"iris": true}}},
		// The backend does not know iris is isolated (a failed push): the
		// gateway's own list still keeps iris out.
		{"new backend, stale isolation", &fakeChatBackend{honorParams: true,
			known: map[string]bool{"hera": true, "zeus": true, "iris": true, "gone": true}}},
		{"old backend", &fakeChatBackend{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := backendRecallDeps(t, tc.backend)
			bridge, err := d.BuildBridge(Request{SessionID: "zeus-now", AgentID: "zeus", ChatCLISessionID: "cli-now", WorkDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}

			res := recallCall(t, bridge.Registry, map[string]any{"query": "kuzgun", "scope": "all"})
			if res.IsError {
				t.Fatal(res.Output)
			}
			assertHas(t, "all", res.Output, recallHeraText, "(hera)", recallPlainText, recallZeusText)
			assertLacks(t, "all", res.Output, recallIrisText, recallGoneText)
			if tc.backend.honorParams {
				// The new backend also leaves out the calling chat; an old one
				// cannot (see the report).
				assertLacks(t, "all", res.Output, recallNowText)
			}
			p := tc.backend.params()
			if p.Get("scope") != "all" || p.Get("exclude_agent_ids") != "iris" || p.Get("exclude_cli_session_id") != "cli-now" {
				t.Errorf("all request params = %v", p)
			}
			if _, ok := p["agent_id"]; ok {
				t.Errorf("all request sent agent_id: %v", p)
			}

			res = recallCall(t, bridge.Registry, map[string]any{"query": "kuzgun"})
			assertHas(t, "self", res.Output, recallZeusText)
			assertLacks(t, "self", res.Output, recallHeraText, recallPlainText, recallIrisText, recallGoneText)
			p = tc.backend.params()
			if p.Get("agent_id") != "zeus" || p.Get("exclude_cli_session_id") != "cli-now" || p.Get("scope") != "" {
				t.Errorf("self request params = %v", p)
			}
		})
	}
}

// A backend row without an agent_id field has an unknown owner: scope all
// drops it, while an explicit null or empty agent_id is an agent-less chat.
// The server ignores every parameter (a backend that omits the field may be
// one that predates them).
func TestRecallScopeAllDropsBackendRowsWithNoAgentField(t *testing.T) {
	const (
		missingText = "kuzgun planı: sahibi bilinmeyen satır"
		nullText    = "kuzgun planı: null ajanlı sohbet"
		emptyText   = "kuzgun planı: boş ajanlı sohbet"
	)
	body := `[
		{"id": 1, "match": {"seq": 1, "role": "user", "snippet": "` + missingText + `"}},
		{"id": 2, "agent_id": null, "match": {"seq": 1, "role": "user", "snippet": "` + nullText + `"}},
		{"id": 3, "agent_id": "", "match": {"seq": 1, "role": "user", "snippet": "` + emptyText + `"}},
		{"id": 4, "agent_id": "iris", "match": {"seq": 1, "role": "user", "snippet": "` + recallIrisText + `"}},
		{"id": 5, "agent_id": "hera", "match": {"seq": 1, "role": "user", "snippet": "` + recallHeraText + `"}}
	]`
	d := recallScopeDeps(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	r := NewDashboardChatRecaller(server.URL, "")
	r.client = server.Client()
	d.Recaller = r
	bridge, err := d.BuildBridge(Request{SessionID: "zeus-now", AgentID: "zeus", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	res := recallCall(t, bridge.Registry, map[string]any{"query": "kuzgun", "scope": "all"})
	if res.IsError {
		t.Fatal(res.Output)
	}
	assertHas(t, "all", res.Output, nullText, emptyText, recallHeraText, "(hera)")
	assertLacks(t, "all", res.Output, missingText, recallIrisText)
}

// The isolated agent over the backend: no scope all, self finds its own.
func TestRecallIsolatedAgentOverTheBackend(t *testing.T) {
	backend := &fakeChatBackend{}
	d := backendRecallDeps(t, backend)
	bridge, err := d.BuildBridge(Request{SessionID: "iris-now", AgentID: "iris", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if res := recallCall(t, bridge.Registry, map[string]any{"query": "kuzgun", "scope": "all"}); !res.IsError {
		t.Fatalf("iris scope all over the backend -> %q", res.Output)
	}
	res := recallCall(t, bridge.Registry, map[string]any{"query": "kuzgun"})
	assertHas(t, "iris self", res.Output, recallIrisText)
	assertLacks(t, "iris self", res.Output, recallHeraText, recallPlainText, recallZeusText)
}

// Isolation at search time over the backend: the gateway's exclusion list
// and its own filter follow the agent table between two calls of one tool.
func TestRecallScopeAllOverTheBackendReadsIsolationAtSearchTime(t *testing.T) {
	backend := &fakeChatBackend{}
	d := backendRecallDeps(t, backend)
	bridge, err := d.BuildBridge(Request{SessionID: "zeus-now", AgentID: "zeus", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	hera, _ := d.Agents.Resolve("hera")
	hera.Memory.Isolated = true
	if err := d.Agents.Update("hera", hera); err != nil {
		t.Fatal(err)
	}
	res := recallCall(t, bridge.Registry, map[string]any{"query": "kuzgun", "scope": "all"})
	assertLacks(t, "hera isolated", res.Output, recallHeraText, recallIrisText)
	if got := backend.params().Get("exclude_agent_ids"); got != "hera,iris" {
		t.Errorf("exclude_agent_ids = %q, want hera,iris", got)
	}
}
