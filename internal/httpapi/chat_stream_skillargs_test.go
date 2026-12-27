package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/engine"
	"amadeus/internal/router"
	"amadeus/internal/skills"
)

func TestNormalizeChatCLIArgsPreservesSkillSources(t *testing.T) {
	for _, args := range [][]string{
		{"--plugin-dir", "/skills/prompt", "--mcp-config", "/skills/mcp/mcp-config.json"},
		{"--plugin-dir=/skills/prompt", "--mcp-config=/skills/mcp/mcp-config.json"},
	} {
		want := []string{"--plugin-dir", "/skills/prompt", "--mcp-config", "/skills/mcp/mcp-config.json"}
		got, err := normalizeChatCLIArgs(args)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("normalized skill args = %v, err = %v; want %v", got, err, want)
		}
	}
	for _, flag := range []string{"--plugin-dir", "--mcp-config"} {
		if _, err := normalizeChatCLIArgs([]string{flag}); err == nil || !strings.Contains(err.Error(), "missing value") {
			t.Errorf("missing %s value: %v", flag, err)
		}
	}
}

func TestChatStreamRequestDoesNotForwardBodyArgs(t *testing.T) {
	for _, key := range []string{"args", "Args"} {
		for _, args := range chatSkillInjectionArgs() {
			data, err := json.Marshal(map[string]any{"brand": "claude", "prompt": "hi", key: args})
			if err != nil {
				t.Fatal(err)
			}
			var body chatStreamRequest
			if err := json.NewDecoder(strings.NewReader(string(data))).Decode(&body); err != nil {
				t.Fatal(err)
			}
			turn := &chatTurn{body: body}
			if req := turn.request(); len(req.Args) != 0 {
				t.Fatalf("chat body %s reached router request: %v", data, req.Args)
			}
		}
	}
}

func chatSkillInjectionArgs() [][]string {
	return [][]string{
		{"--plugin-dir", "/untrusted/plugin"},
		{"--plugin-dir=/untrusted/plugin"},
		{"--mcp-config", "/untrusted/mcp.json"},
		{"--mcp-config=/untrusted/mcp.json"},
	}
}

type skillArgsStreamExecutor struct {
	fakeStreamExecutor
	args []string
}

func (f *skillArgsStreamExecutor) RunStream(_ context.Context, _ accounts.Account, _ string, args []string, _ string, _ string, _ *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	f.args = append([]string(nil), args...)
	onEvent(router.StreamEvent{Type: "done", CLISessionID: "skill-session"})
	return router.Result{}, nil
}

func newChatSkillRouter(t *testing.T, exec router.Executor) (*router.Router, []string) {
	t.Helper()
	baseDir := t.TempDir()
	table := skills.New()
	for _, skill := range []skills.Skill{
		{ID: "prompt-skill", Name: "Prompt Skill", Type: "prompt", Source: "authored", Content: "Answer concisely."},
		{ID: "mcp-skill", Name: "MCP Skill", Type: "mcp", Connection: map[string]any{"type": "http", "url": "http://127.0.0.1:1"}},
	} {
		if err := table.Add(skill); err != nil {
			t.Fatal(err)
		}
		if _, err := skills.Materialize(context.Background(), skill, baseDir); err != nil {
			t.Fatal(err)
		}
	}
	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{ID: "skill-agent", Name: "Skill Agent", Brand: "claude", SkillIDs: []string{"prompt-skill", "mcp-skill"}}); err != nil {
		t.Fatal(err)
	}
	r := testRouter(t, exec, router.WithAgents(agentTable), router.WithSkills(table, baseDir))
	return r, []string{"--plugin-dir", skills.MaterializedDir(baseDir, "prompt-skill"), "--mcp-config", skills.MaterializedMCPConfigPath(baseDir, "mcp-skill")}
}

func TestChatStreamSkillCandidateNormalization(t *testing.T) {
	exec := &skillArgsStreamExecutor{}
	r, want := newChatSkillRouter(t, exec)
	turn := &chatTurn{body: chatStreamRequest{AgentID: "skill-agent", Prompt: "hi"}}
	req := turn.request()
	// Exercise real skill resolution without the approval bridge's loopback
	// listener; the HTTP test below covers the full preparation and tool policy.
	req.PrepareCandidate = func(_ context.Context, c router.StreamCandidate) (router.PreparedStream, error) {
		args, err := normalizeChatCLIArgs(c.Args)
		return router.PreparedStream{Args: args, WorkDir: c.WorkDir}, err
	}
	var completed bool
	err := r.RouteStream(context.Background(), req, func(event router.StreamEvent) {
		completed = event.Type == "done"
	})
	if err != nil || !completed || !reflect.DeepEqual(exec.args, want) {
		t.Fatalf("skill candidate: completed=%v, args=%v, err=%v; want %v", completed, exec.args, err, want)
	}
}

// TestChatStreamCanaryMediatedAgentStripsItsOwnDirectMCPConfig is OA-02
// phase 8's own regression: a canary-mediated agent's assigned type=mcp
// skill must not reach the CLI through BOTH its old direct --mcp-config
// source AND (later, via startHarnessBridge) Amadeus's mediated bridge -
// only the latter. The prompt skill's --plugin-dir is untouched; this is a
// skip-set keyed by skill id, not a blanket "no skill args for mediated
// agents" rule.
func TestChatStreamCanaryMediatedAgentStripsItsOwnDirectMCPConfig(t *testing.T) {
	exec := &skillArgsStreamExecutor{}
	baseDir := t.TempDir()
	skillTable := skills.New()
	for _, skill := range []skills.Skill{
		{ID: "prompt-skill", Name: "Prompt Skill", Type: "prompt", Source: "authored", Content: "Answer concisely."},
		{ID: "mcp-skill", Name: "MCP Skill", Type: "mcp", Connection: map[string]any{"transport": "stdio", "command": "x"}},
	} {
		if err := skillTable.Add(skill); err != nil {
			t.Fatal(err)
		}
		if _, err := skills.Materialize(context.Background(), skill, baseDir); err != nil {
			t.Fatal(err)
		}
	}
	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{ID: "skill-agent", Name: "Skill Agent", Brand: "claude", SkillIDs: []string{"prompt-skill", "mcp-skill"}}); err != nil {
		t.Fatal(err)
	}
	r := testRouter(t, exec, router.WithAgents(agentTable), router.WithSkills(skillTable, baseDir))

	turn := &chatTurn{
		deps: chatStreamDeps{harness: &HarnessDeps{Engine: &engine.Deps{
			Agents: agentTable, Skills: skillTable,
			MediationCanaryAgentIDs: map[string]bool{"skill-agent": true},
			MediationAuditPath:      t.TempDir() + "/audit.jsonl",
		}}},
		body:  chatStreamRequest{AgentID: "skill-agent", Brand: "claude", Prompt: "hi"},
		brand: "claude",
	}
	req := turn.request()
	if len(req.SkipMCPSkillIDs) != 1 || !req.SkipMCPSkillIDs["mcp-skill"] {
		t.Fatalf("request().SkipMCPSkillIDs = %v, want exactly {mcp-skill: true}", req.SkipMCPSkillIDs)
	}
	// Bypass the real approval bridge (needs a live broker/session store);
	// this test is only about which args resolveBrandAndArgs hands the CLI.
	req.PrepareCandidate = func(_ context.Context, c router.StreamCandidate) (router.PreparedStream, error) {
		args, err := normalizeChatCLIArgs(c.Args)
		return router.PreparedStream{Args: args, WorkDir: c.WorkDir}, err
	}

	var completed bool
	if err := r.RouteStream(context.Background(), req, func(event router.StreamEvent) {
		completed = event.Type == "done"
	}); err != nil || !completed {
		t.Fatalf("RouteStream: completed=%v err=%v", completed, err)
	}
	want := []string{"--plugin-dir", skills.MaterializedDir(baseDir, "prompt-skill")}
	if !reflect.DeepEqual(exec.args, want) {
		t.Fatalf("CLI args = %v, want %v (mcp-skill's --mcp-config stripped, prompt-skill's --plugin-dir untouched)", exec.args, want)
	}
}

func TestChatStream_AssignedSkillsSucceedAndBodySourcesAreIgnored(t *testing.T) {
	for _, injected := range append([][]string{nil}, chatSkillInjectionArgs()...) {
		t.Run(strings.Join(injected, " "), func(t *testing.T) {
			exec := &skillArgsStreamExecutor{}
			r, want := newChatSkillRouter(t, exec)
			h := testChatStreamHandler(t, r)
			body, err := json.Marshal(map[string]any{"agent_id": "skill-agent", "brand": "claude", "prompt": "hi", "args": injected})
			if err != nil {
				t.Fatal(err)
			}
			rec := doRequest(t, h, http.MethodPost, "/v1/chat/stream", string(body), nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("skill chat status = %d: %s", rec.Code, rec.Body.String())
			}
			assertChatSkillArgs(t, exec.args, want)
			events := decodeNDJSON(t, rec.Body.Bytes())
			if len(events) != 1 || events[0].Type != "done" {
				t.Fatalf("skill chat did not complete: %+v", events)
			}
		})
	}
}

func assertChatSkillArgs(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) < len(want) || !reflect.DeepEqual(got[:len(want)], want) {
		t.Fatalf("skill args = %v, want prefix %v", got, want)
	}
	var nativeToolsDisabled bool
	for i, arg := range got {
		if strings.Contains(arg, "/untrusted/") {
			t.Fatalf("chat body source reached CLI: %v", got)
		}
		if arg == "--tools" && i+1 < len(got) {
			nativeToolsDisabled = got[i+1] == ""
		}
	}
	if !nativeToolsDisabled {
		t.Fatalf("native tools are not disabled: %v", got)
	}
}

func TestChatSkillTargetAvailability(t *testing.T) {
	table := agents.New()
	if err := table.Add(agents.Agent{ID: "cli", Name: "CLI", Brand: "codex", Engine: agents.EngineCLI, SkillIDs: []string{"plugin"}}); err != nil {
		t.Fatal(err)
	}
	if err := table.Add(agents.Agent{ID: "native", Name: "Native", Brand: "codex", Engine: agents.EngineNative, SkillIDs: []string{"plugin"}}); err != nil {
		t.Fatal(err)
	}
	disabled := false
	known := map[string]chatSkill{
		"text":     {ID: "text", Name: "Text", Type: "prompt", Source: "authored", Content: "Do work"},
		"plugin":   {ID: "plugin", Name: "Plugin", Type: "prompt", Source: "github"},
		"disabled": {ID: "disabled", Name: "Disabled", Type: "prompt", Source: "authored", Content: "Work", Active: &disabled},
		"legacy":   {ID: "legacy", Name: "Legacy", Type: "prompt", Content: "Work"},
	}
	deps := chatStreamDeps{agents: table, resolveSkill: func(id string) (chatSkill, bool) { s, ok := known[id]; return s, ok }}
	cases := []struct {
		name, agent, brand, id string
		ok                     bool
	}{
		{"one-off raw", "", "ollama", "text", true},
		{"one-off agent", "native", "codex", "text", true},
		{"assigned CLI", "cli", "codex", "plugin", true},
		{"assigned agent ignores empty body brand", "cli", "", "plugin", true},
		{"assigned agent ignores misleading body brand", "cli", "ollama", "plugin", true},
		{"native agent ignores misleading body brand", "native", "claude", "plugin", false},
		{"native agent", "native", "codex", "plugin", false},
		{"raw brand", "", "codex", "plugin", false},
		{"inactive", "cli", "codex", "disabled", false},
		{"legacy active omitted", "cli", "codex", "legacy", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := deps.validateChatSkillTarget(chatStreamRequest{AgentID: tc.agent, Brand: tc.brand, SkillIDs: []string{tc.id}})
			if (err == nil) != tc.ok {
				t.Fatalf("availability error=%v, want success=%v", err, tc.ok)
			}
		})
	}
}
