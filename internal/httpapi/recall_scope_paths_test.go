package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/history"
	"amadeus/internal/harness/tools"
	"amadeus/internal/skills"
)

// H4.1d on the gateway's paths: the chat paths hand the engine the chat's
// dashboard id so recall leaves the calling chat out; the bridge offers
// scope all to a visible agent and not to an isolated one; /v1/mcp keeps
// today's Recall.

const (
	pathRecallHera = "martı planı: hera konuştu"
	pathRecallIris = "martı planı: yalıtılmış sır"
)

func recallHistory(t *testing.T) *history.Store {
	t.Helper()
	store, err := history.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	for _, m := range []history.Message{
		{SessionID: "h-1", Role: history.RoleUser, Content: pathRecallHera, AgentID: "hera"},
		{SessionID: "i-1", Role: history.RoleUser, Content: pathRecallIris, AgentID: "gizli"},
	} {
		if _, err := store.Append(context.Background(), m); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

func recallInputSchema(t *testing.T, url string) map[string]any {
	t.Helper()
	tool := toolNamed(mcpToolList(t, url), "Recall")
	if tool == nil {
		t.Fatal("no Recall tool over MCP")
	}
	schema, _ := tool["inputSchema"].(map[string]any)
	props, _ := schema["properties"].(map[string]any)
	return props
}

func recallOverMCP(t *testing.T, url, args string) string {
	t.Helper()
	raw, err := mcpPost(context.Background(), url,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"Recall","arguments":`+args+`}}`)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// The bridge (desktop Claude/Codex chat, queued CLI turn): kabul 4 over MCP.
func TestRecallScopeOverTheBridgeTools(t *testing.T) {
	agentTable := agents.New()
	for _, a := range []agents.Agent{
		{ID: "hera", Name: "Hera", Brand: "claude"},
		{ID: "zeus", Name: "Zeus", Brand: "claude"},
		{ID: "gizli", Name: "Gizli", Brand: "claude", Memory: agents.Memory{Isolated: true}},
	} {
		if err := agentTable.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	deps := &engine.Deps{Agents: agentTable, Skills: skills.New(), History: recallHistory(t)}
	bridgeURL := func(agentID string) string {
		args, _, cleanup, err := startHarnessBridge(context.Background(), deps,
			engine.Request{SessionID: "s-" + agentID, AgentID: agentID, WorkDir: t.TempDir()}, "claude")
		if err != nil {
			t.Fatalf("startHarnessBridge: %v", err)
		}
		t.Cleanup(cleanup)
		url, err := harnessMCPURL(args)
		if err != nil {
			t.Fatal(err)
		}
		return url
	}

	zeus := bridgeURL("zeus")
	scope, _ := recallInputSchema(t, zeus)["scope"].(map[string]any)
	if enum, _ := json.Marshal(scope["enum"]); string(enum) != `["self","all"]` {
		t.Fatalf("zeus bridge Recall scope = %v", scope)
	}
	raw := recallOverMCP(t, zeus, `{"query":"martı","scope":"all"}`)
	if strings.Contains(raw, `"isError":true`) || !strings.Contains(raw, pathRecallHera) || strings.Contains(raw, pathRecallIris) {
		t.Fatalf("zeus scope all over the bridge: %s", raw)
	}
	// No scope: self, as an open CLI session with the old schema calls it.
	if raw := recallOverMCP(t, zeus, `{"query":"martı"}`); strings.Contains(raw, pathRecallHera) {
		t.Fatalf("zeus without scope found hera: %s", raw)
	}

	gizli := bridgeURL("gizli")
	if _, ok := recallInputSchema(t, gizli)["scope"]; ok {
		t.Fatal("isolated agent's bridge Recall has a scope parameter")
	}
	// An open CLI session's call naming all (the schema it saw before
	// isolation) is refused by the tool.
	if raw := recallOverMCP(t, gizli, `{"query":"martı","scope":"all"}`); !strings.Contains(raw, `"isError":true`) || strings.Contains(raw, pathRecallHera) {
		t.Fatalf("isolated scope all over the bridge: %s", raw)
	}
	if raw := recallOverMCP(t, gizli, `{"query":"martı"}`); !strings.Contains(raw, pathRecallIris) || strings.Contains(raw, pathRecallHera) {
		t.Fatalf("isolated self over the bridge: %s", raw)
	}
}

// /v1/mcp: Recall stays bound to the claimed agent id with no scope all.
func TestRawMCPEndpointRecallHasNoScopeAll(t *testing.T) {
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))
	f.deps.Engine.History = recallHistory(t)
	query := "session=s1&workdir=" + f.workDir + "&agent_id=hera"
	call := func(body string) string {
		w := f.do(t, http.MethodPost, "/v1/mcp?"+query, body)
		if w.Code != http.StatusOK {
			t.Fatalf("/v1/mcp = %d: %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	list := call(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var parsed struct {
		Result struct {
			Tools []map[string]any `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(list), &parsed); err != nil {
		t.Fatalf("tools/list: %v\n%s", err, list)
	}
	recall := toolNamed(parsed.Result.Tools, "Recall")
	if recall == nil {
		t.Fatalf("no Recall over /v1/mcp: %s", list)
	}
	if props, _ := recall["inputSchema"].(map[string]any)["properties"].(map[string]any); props["scope"] != nil {
		t.Fatalf("/v1/mcp Recall has scope: %v", props)
	}
	raw := call(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"Recall","arguments":{"query":"martı","scope":"all"}}}`)
	if !strings.Contains(raw, `"isError":true`) {
		t.Fatalf("/v1/mcp scope all: %s", raw)
	}
	raw = call(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"Recall","arguments":{"query":"martı"}}}`)
	if !strings.Contains(raw, pathRecallHera) || strings.Contains(raw, pathRecallIris) {
		t.Fatalf("/v1/mcp self: %s", raw)
	}
}

// recordingRecaller remembers the store queries a session's Recall made.
type recordingRecaller struct {
	mu      sync.Mutex
	queries []tools.RecallQuery
}

func (r *recordingRecaller) RecallSessions(_ context.Context, q tools.RecallQuery) ([]tools.RecallHit, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.queries = append(r.queries, q)
	return nil, nil
}

// The native main chat names its dashboard chat (the provider id the
// "session" event carries, which the desktop stores as cli_session_id) and
// its own gateway session, so recall leaves both out.
func TestNativeMainChatRecallLeavesTheChatOut(t *testing.T) {
	f := newNativeChatFixture(t)
	rec := &recordingRecaller{}
	f.deps.Engine.Recaller = rec
	f.llm.queue(sseTools(llmCall{id: "c1", name: "Recall", args: `{"query":"martı","scope":"all"}`}))
	f.llm.queue(sseText("tamam"))

	s := f.start(t, nil)
	session := s.expect(t, "session")[0]
	s.rest(t)
	if session.CLISessionID == "" {
		t.Fatal("session event without a provider id")
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.queries) != 1 {
		t.Fatalf("recall queries = %+v, want one", rec.queries)
	}
	q := rec.queries[0]
	if !q.All || q.ExcludeChat != session.CLISessionID || q.ExcludeSession == "" {
		t.Fatalf("recall query = %+v, want scope all excluding chat %q", q, session.CLISessionID)
	}
}

// The bridge chat's engine request carries the chat's provider id the same
// way (empty on a first turn, before the CLI names its session).
func TestChatBridgeEngineRequestNamesTheChat(t *testing.T) {
	turn := &chatTurn{}
	req := turn.chatBridgeEngineRequest(&chatSession{chatMetadata: chatMetadata{ID: "g-1", ProviderID: "cli-1", WorkDir: "/w"}},
		"hera", "acc", nil, nil, 0)
	if req.ChatCLISessionID != "cli-1" || req.SessionID != "g-1" {
		t.Fatalf("bridge request = %+v", req)
	}
}
