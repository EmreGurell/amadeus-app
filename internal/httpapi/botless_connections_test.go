package httpapi

import (
	"context"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"net/http"

	"amadeus/internal/agents"
	"amadeus/internal/harness/engine"
	"amadeus/internal/mcpbridge"
	"amadeus/internal/skills"
)

// The person's own chat with no bot gets the connections given to such chats,
// and nothing else does: not a brand in a room, not plan mode, not a worker.
func TestBotlessChatGetsOnlyTheConnectionsGivenToIt(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "x", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "list_issues"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{}, nil, nil
	})
	web := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	defer web.Close()

	off := false
	at := map[string]any{"transport": "http", "url": web.URL}
	table := skills.New()
	for _, s := range []skills.Skill{
		{ID: "given", Name: "Given", Type: "mcp", Connection: at, Botless: true},
		{ID: "not-given", Name: "Not", Type: "mcp", Connection: at},
		{ID: "off", Name: "Off", Type: "mcp", Connection: at, Botless: true, Active: &off},
		{ID: "broken", Name: "Broken", Type: "mcp", Connection: map[string]any{"transport": "?"}, Botless: true},
		{ID: "broken-env", Name: "BrokenEnv", Type: "mcp", Tags: []string{"vault-scoped"}, Connection: map[string]any{"transport": "stdio", "command": "x", "env": "x"}, Botless: true},
	} {
		if err := table.Add(s); err != nil {
			t.Fatal(err)
		}
	}
	deps := &engine.Deps{Agents: agents.New(), Skills: table, MediationAuditPath: t.TempDir() + "/audit.jsonl"}
	prepare := func(d *engine.Deps, req engine.Request, brand string) *mcpbridge.Mediation {
		t.Helper()
		req.WorkDir = t.TempDir()
		m, _, err := prepareMediation(context.Background(), d, req, brand)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	for _, brand := range []string{"claude", "codex", "antigravity"} {
		m := prepare(deps, engine.Request{AgentID: "brand:" + brand, MainChat: true}, brand)
		if m == nil {
			t.Fatalf("%s: no connections", brand)
		}
		defer m.Close()
		var names []string
		for _, tool := range m.ExternalTools() {
			names = append(names, tool.Alias)
		}
		if len(names) != 1 || !strings.Contains(names[0], "list_issues") || len(m.Warnings()) != 0 {
			t.Errorf("%s: tools %v, warnings %v", brand, names, m.Warnings())
		}
	}
	for name, req := range map[string]engine.Request{
		"room":   {AgentID: "brand:claude"},
		"plan":   {AgentID: "brand:claude", MainChat: true, PlanMode: true},
		"worker": {AgentID: "brand:claude", MainChat: true, ExploreWorker: true},
	} {
		if m := prepare(deps, req, "claude"); m != nil {
			t.Errorf("%s: got connections", name)
		}
	}
	noAudit := *deps
	noAudit.MediationAuditPath = ""
	if m := prepare(&noAudit, engine.Request{AgentID: "brand:claude", MainChat: true}, "claude"); m != nil {
		t.Error("no audit path: got connections")
	}

	// A bot keeps to its own assignments, and a local model's chat follows the same rule.
	if err := deps.Agents.Add(agents.Agent{ID: "bot", Name: "Bot", Brand: "ollama"}); err != nil {
		t.Fatal(err)
	}
	if a, ok := nativeConnectionAgent(deps, chatStreamRequest{AgentID: "bot", Brand: "ollama"}); !ok || len(a.SkillIDs) != 0 {
		t.Errorf("bot: %v %v", a.SkillIDs, ok)
	}
	if a, ok := nativeConnectionAgent(deps, chatStreamRequest{Brand: "ollama"}); !ok || !slices.Equal(a.SkillIDs, []string{"given"}) {
		t.Errorf("local model: %v %v", a.SkillIDs, ok)
	}
}
