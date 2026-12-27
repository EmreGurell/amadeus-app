package mcpserver

import (
	"slices"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
	"amadeus/internal/skills"
)

// H8.2-1b: a bridged Claude turn runs with --tools "", and then a --plugin-dir
// skill never reaches the model (measured, claude 2.1.353). So the bridge
// serves the Amadeus Skill tool; the CLI's own Skill tool stays disabled.
func TestBridgeServesSkillTool(t *testing.T) {
	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{ID: "a1", Name: "a1", Brand: "claude", SkillIDs: []string{"review"}}); err != nil {
		t.Fatal(err)
	}
	skillTable := skills.New()
	if err := skillTable.Add(skills.Skill{ID: "review", Name: "review", Type: "prompt", Source: "authored", Content: "Testleri oku."}); err != nil {
		t.Fatal(err)
	}
	// DenyAll: a call that asked for approval would be refused.
	deps := &engine.Deps{Asker: approval.DenyAll, Agents: agentTable, Skills: skillTable}
	bridge, err := deps.BuildBridge(engine.Request{SessionID: "sess-S", AgentID: "a1", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(bridge.Registry, WithGate(bridge.Gate), WithSessionID("sess-S"))
	if err != nil {
		t.Fatal(err)
	}
	list := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var names []string
	for _, raw := range list["result"].(map[string]any)["tools"].([]any) {
		names = append(names, raw.(map[string]any)["name"].(string))
	}
	if i := slices.Index(names, tools.ToolTodoWrite); i < 0 || i+1 >= len(names) || names[i+1] != tools.ToolSkill {
		t.Fatalf("Skill is not right after TodoWrite: %v", names)
	}
	args := ClaudeArgs("/tmp/mcp.json", names)
	i := slices.Index(args, "--disallowedTools")
	j := slices.Index(args, "--allowedTools")
	if i < 0 || j < i || !slices.Contains(args[i:j], "Skill") {
		t.Fatalf("Claude's own Skill tool is no longer disabled: %v", args)
	}
	if !slices.Contains(args[j:], "mcp__amadeus__Skill") {
		t.Fatalf("--allowedTools lacks the bridge's Skill tool: %v", args)
	}

	invoke := func(name string) (string, bool) {
		res := call(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"Skill","arguments":{"skill":"`+name+`"}}}`)
		result := res["result"].(map[string]any)
		isError, _ := result["isError"].(bool)
		return result["content"].([]any)[0].(map[string]any)["text"].(string), isError
	}
	if text, isError := invoke("review"); isError || !strings.Contains(text, "### Skill: review\nTestleri oku.") {
		t.Fatalf("Skill(review) = %q, isError=%v", text, isError)
	}
	if text, isError := invoke("yok"); !isError || !strings.Contains(text, "bilinmeyen skill") {
		t.Fatalf("Skill(yok) = %q, isError=%v", text, isError)
	}
}
