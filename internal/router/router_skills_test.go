package router

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/receipt"
	"amadeus/internal/skills"
)

// testSkills builds a Table with one prompt skill and one mcp skill -
// callers pick which (if either) an agent references via SkillIDs.
func testSkills(t *testing.T) *skills.Table {
	t.Helper()
	table := skills.New()
	if err := table.Add(skills.Skill{ID: "prompt-skill", Name: "Prompt Skill", Type: "prompt"}); err != nil {
		t.Fatalf("skills.Add: %v", err)
	}
	if err := table.Add(skills.Skill{ID: "mcp-skill", Name: "MCP Skill", Type: "mcp"}); err != nil {
		t.Fatalf("skills.Add: %v", err)
	}
	return table
}

func agentWithSkills(id, brand string, skillIDs ...string) agents.Agent {
	return agents.Agent{ID: id, Name: id, Brand: brand, SkillIDs: skillIDs}
}

func mustSkillArgs(t *testing.T, r *Router, agent agents.Agent, skipMCP map[string]bool) []string {
	t.Helper()
	got, err := r.skillArgs(agent, skipMCP)
	if err != nil {
		t.Fatalf("skillArgs: %v", err)
	}
	return got
}

func TestSkillArgsNilWithoutSkillsTable(t *testing.T) {
	r := &Router{} // r.skills is nil, WithSkills was never applied
	agent := agentWithSkills("hera", "claude", "prompt-skill")

	if got := mustSkillArgs(t, r, agent, nil); got != nil {
		t.Fatalf("skillArgs without a skills table = %v, want nil", got)
	}
}

func TestSkillArgsNilWithNoSkillIDs(t *testing.T) {
	r := &Router{skills: testSkills(t), skillsBaseDir: "/base"}
	agent := agentWithSkills("hera", "claude")

	if got := mustSkillArgs(t, r, agent, nil); got != nil {
		t.Fatalf("skillArgs with no SkillIDs = %v, want nil", got)
	}
}

func TestSkillArgsClaudePromptSkill(t *testing.T) {
	r := &Router{skills: testSkills(t), skillsBaseDir: "/base"}
	agent := agentWithSkills("hera", "claude", "prompt-skill")

	got := mustSkillArgs(t, r, agent, nil)
	want := []string{"--plugin-dir", filepath.Join("/base", "prompt-skill")}
	if !equalSlices(got, want) {
		t.Fatalf("skillArgs = %v, want %v", got, want)
	}
}

func TestSkillArgsClaudeMCPSkill(t *testing.T) {
	r := &Router{skills: testSkills(t), skillsBaseDir: "/base"}
	agent := agentWithSkills("hera", "claude", "mcp-skill")

	got := mustSkillArgs(t, r, agent, nil)
	want := []string{"--mcp-config", filepath.Join("/base", "mcp-skill", "mcp-config.json")}
	if !equalSlices(got, want) {
		t.Fatalf("skillArgs = %v, want %v", got, want)
	}
}

func TestSkillArgsClaudeBothTypes(t *testing.T) {
	r := &Router{skills: testSkills(t), skillsBaseDir: "/base"}
	agent := agentWithSkills("hera", "claude", "prompt-skill", "mcp-skill")

	got := mustSkillArgs(t, r, agent, nil)
	want := []string{
		"--plugin-dir", filepath.Join("/base", "prompt-skill"),
		"--mcp-config", filepath.Join("/base", "mcp-skill", "mcp-config.json"),
	}
	if !equalSlices(got, want) {
		t.Fatalf("skillArgs = %v, want %v (prompt skill's flag before mcp skill's, matching SkillIDs order)", got, want)
	}
}

// TestSkillArgsSkipMCPOmitsOnlyTheMatchingSkill covers OA-02 phase 8: a
// caller that has separately arranged to mediate a specific type=mcp
// skill can suppress its old direct --mcp-config source without touching
// any other assigned skill, prompt or mcp.
func TestSkillArgsSkipMCPOmitsOnlyTheMatchingSkill(t *testing.T) {
	r := &Router{skills: testSkills(t), skillsBaseDir: "/base"}
	agent := agentWithSkills("hera", "claude", "prompt-skill", "mcp-skill")

	got := mustSkillArgs(t, r, agent, map[string]bool{"mcp-skill": true})
	want := []string{"--plugin-dir", filepath.Join("/base", "prompt-skill")}
	if !equalSlices(got, want) {
		t.Fatalf("skillArgs with mcp-skill skipped = %v, want %v (--mcp-config gone, --plugin-dir untouched)", got, want)
	}
}

// TestSkillArgsSkipMCPIgnoresUnrelatedSkillIDs guards against a skip-set
// entry that doesn't match anything actually assigned - it must change
// nothing, not accidentally suppress a different skill by coincidence.
func TestSkillArgsSkipMCPIgnoresUnrelatedSkillIDs(t *testing.T) {
	r := &Router{skills: testSkills(t), skillsBaseDir: "/base"}
	agent := agentWithSkills("hera", "claude", "mcp-skill")

	got := mustSkillArgs(t, r, agent, map[string]bool{"some-other-skill": true})
	want := []string{"--mcp-config", filepath.Join("/base", "mcp-skill", "mcp-config.json")}
	if !equalSlices(got, want) {
		t.Fatalf("skillArgs = %v, want %v (unrelated skip entry must not affect this skill)", got, want)
	}
}

// TestSkillArgsCodexMCPSkillAddsNoArgs: since 3a-2 the codex "--profile"
// flag is not a skill arg at all - withIsolation adds it to every codex
// candidate of an agent turn, skills or not. skillArgs has nothing to say
// for codex.
func TestSkillArgsCodexMCPSkillAddsNoArgs(t *testing.T) {
	r := &Router{skills: testSkills(t), skillsBaseDir: "/base"}
	agent := agentWithSkills("crook", "codex", "mcp-skill")

	if got := mustSkillArgs(t, r, agent, nil); got != nil {
		t.Fatalf("skillArgs(codex+mcp) = %v, want nil (--profile comes from withIsolation)", got)
	}
}

func TestSkillArgsCodexPromptSkillAddsNoArgs(t *testing.T) {
	// codex-brand type=prompt skills are installed globally onto the
	// account at assignment time (InstallCodexPlugin, adım 5) - nothing to
	// add at invocation time.
	r := &Router{skills: testSkills(t), skillsBaseDir: "/base"}
	agent := agentWithSkills("crook", "codex", "prompt-skill")

	if got := mustSkillArgs(t, r, agent, nil); got != nil {
		t.Fatalf("skillArgs(codex+prompt) = %v, want nil", got)
	}
}

func TestSkillArgsUnresolvableSkillIDIsSkippedNotFatal(t *testing.T) {
	r := &Router{skills: testSkills(t), skillsBaseDir: "/base"}
	agent := agentWithSkills("hera", "claude", "prompt-skill", "deleted-skill-id")

	got := mustSkillArgs(t, r, agent, nil)
	want := []string{"--plugin-dir", filepath.Join("/base", "prompt-skill")}
	if !equalSlices(got, want) {
		t.Fatalf("skillArgs with one stale id = %v, want %v (stale id silently skipped)", got, want)
	}
}

func TestSkillArgsClaudeVaultScopedMCPGetsAgentConfig(t *testing.T) {
	table := skills.New()
	skill := skills.Skill{
		ID: "vault-reader", Name: "Vault Reader", Type: "mcp", Tags: []string{"vault-scoped"},
		Connection: map[string]any{
			"transport": "stdio", "command": "python", "args": []any{"server.py"},
			"env": map[string]any{"EXISTING": "preserved"},
		},
	}
	if err := table.Add(skill); err != nil {
		t.Fatalf("skills.Add: %v", err)
	}
	r := &Router{skills: table, skillsBaseDir: t.TempDir()}
	agent := agentWithSkills("hera", "claude", skill.ID)
	agent.Memory.ReadScopes = []string{"Daily", "Projects"}

	args := mustSkillArgs(t, r, agent, nil)
	if len(args) != 2 || args[0] != "--mcp-config" {
		t.Fatalf("skill args = %v, want one --mcp-config path", args)
	}
	if args[1] == skills.MaterializedMCPConfigPath(r.skillsBaseDir, skill.ID) {
		t.Fatal("vault-scoped MCP reused the shared materialized config")
	}
	data, err := os.ReadFile(args[1])
	if err != nil {
		t.Fatalf("read per-agent MCP config: %v", err)
	}
	var config struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatalf("decode per-agent MCP config: %v", err)
	}
	env, ok := config.MCPServers[skill.ID]["env"].(map[string]any)
	if !ok || env["OBSIDIAN_ALLOWED_DIRS"] != "Daily,Projects" || env["EXISTING"] != "preserved" {
		t.Fatalf("server env = %#v, want scopes and existing env", config.MCPServers[skill.ID]["env"])
	}
}

func TestSkillArgsClaudeVaultScopedMCPConfigFailureStopsRouting(t *testing.T) {
	base := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(base, []byte("file"), 0o600); err != nil {
		t.Fatalf("write base file: %v", err)
	}
	table := skills.New()
	if err := table.Add(skills.Skill{ID: "vault-reader", Name: "Vault Reader", Type: "mcp", Tags: []string{"vault-scoped"}}); err != nil {
		t.Fatalf("skills.Add: %v", err)
	}
	r := &Router{skills: table, skillsBaseDir: base}
	agent := agentWithSkills("hera", "claude", "vault-reader")
	if _, err := r.skillArgs(agent, nil); err == nil {
		t.Fatal("skillArgs error = nil, want config write failure")
	}
}

func TestProvisionCodexProfileInjectsScopesOnlyForVaultScopedMCP(t *testing.T) {
	configBase := t.TempDir()
	codexHome := filepath.Join(configBase, "codex-1")
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatalf("mkdir CODEX_HOME: %v", err)
	}
	table := skills.New()
	for _, skill := range []skills.Skill{
		{
			ID: "vault-reader", Name: "Vault Reader", Type: "mcp", Tags: []string{"vault-scoped"},
			Connection: map[string]any{"transport": "stdio", "command": "python", "env": map[string]any{"EXISTING": "preserved"}},
		},
		{
			ID: "other-server", Name: "Other Server", Type: "mcp",
			Connection: map[string]any{"transport": "stdio", "command": "python", "env": map[string]any{"EXISTING": "untouched"}},
		},
	} {
		if err := table.Add(skill); err != nil {
			t.Fatalf("skills.Add: %v", err)
		}
	}
	agent := agents.Agent{
		ID: "hera", Name: "Hera", Brand: "codex", SkillIDs: []string{"vault-reader", "other-server"},
		Memory: agents.Memory{ReadScopes: []string{"Daily", "Projects"}},
	}
	account := accounts.Account{ID: "codex-1", Brand: "codex", ConfigEnv: "CODEX_HOME", Command: "codex", Active: true}
	r := New(accounts.New(), &fakeExecutor{}, receipt.NewWriter(t.TempDir()),
		WithSkills(table, t.TempDir()), WithAccountsConfigBaseDir(configBase))
	if errs := r.provisionCodexSkills(context.Background(), agent, account, nil); len(errs) != 0 {
		t.Fatalf("provisionCodexSkills: %v", errs)
	}
	content, err := os.ReadFile(filepath.Join(codexHome, skills.CodexProfileName(agent.ID)+".config.toml"))
	if err != nil {
		t.Fatalf("read codex profile: %v", err)
	}
	profile := string(content)
	if !strings.Contains(profile, "OBSIDIAN_ALLOWED_DIRS = \"Daily,Projects\"") ||
		!strings.Contains(profile, "EXISTING = \"preserved\"") ||
		!strings.Contains(profile, "EXISTING = \"untouched\"") {
		t.Fatalf("codex profile missing scoped or existing env values:\n%s", profile)
	}
	if strings.Count(profile, "OBSIDIAN_ALLOWED_DIRS") != 1 {
		t.Fatalf("codex profile injected scopes into an untagged server:\n%s", profile)
	}
}

func TestRouteAgentWithSkillsResolvesArgsEndToEnd(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stdout: "hi", ExitCode: 0},
	}}
	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{
		ID: "hera", Name: "Hera", Brand: "claude",
		ExtraArgs: []string{"--model", "sonnet"},
		SkillIDs:  []string{"prompt-skill"},
	}); err != nil {
		t.Fatalf("agents.Add: %v", err)
	}

	r := New(pool, exec, receipt.NewWriter(t.TempDir()),
		WithAgents(agentTable),
		WithSkills(testSkills(t), "/base"),
	)

	_, err := r.Route(context.Background(), Request{AgentID: "hera", Prompt: "hi", Args: []string{"--verbose"}})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}

	want := append([]string{"--model", "sonnet", "--plugin-dir", filepath.Join("/base", "prompt-skill"), "--verbose"}, claudeIsolation()...)
	if len(exec.argCalls) != 1 || !equalSlices(exec.argCalls[0], want) {
		t.Fatalf("args = %v, want %v (agent's extra_args, skill args, request Args, isolation last)", exec.argCalls, want)
	}
}

func TestRouteAgentWithoutSkillsOptionIgnoresSkillIDs(t *testing.T) {
	// An agent with SkillIDs set but the Router built without WithSkills
	// (e.g. an older gateway build, or the option simply omitted) must
	// still route successfully - skill args degrade to a no-op, not an error.
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"claude-1": {Stdout: "hi", ExitCode: 0},
	}}
	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{
		ID: "hera", Name: "Hera", Brand: "claude", SkillIDs: []string{"prompt-skill"},
	}); err != nil {
		t.Fatalf("agents.Add: %v", err)
	}

	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(agentTable)) // no WithSkills

	_, err := r.Route(context.Background(), Request{AgentID: "hera", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if len(exec.argCalls) != 1 || !equalSlices(exec.argCalls[0], claudeIsolation()) {
		t.Fatalf("args = %v, want only the isolation flags (no skills table configured)", exec.argCalls)
	}
}
