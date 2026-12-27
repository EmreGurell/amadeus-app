package router

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/receipt"
	"amadeus/internal/skills"
)

// requireCodex skips the test if the codex CLI isn't on PATH - codex is a
// specific project dependency, not a universal dev tool (matches
// internal/skills/codexplugin_test.go's guard of the same name).
func requireCodex(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("codex"); err != nil {
		t.Skip("codex CLI not on PATH - skipping (see requireCodex)")
	}
}

// codexPoolWithIsolatedHome builds a Pool with a single active codex account
// whose CODEX_HOME is a fresh temp dir - never the developer's real ~/.codex
// (matches internal/skills/codexplugin_test.go's isolatedCodexHome).
//
// That home is the DERIVED one, <configBase>/codex-1, while the record's own
// config_path names a directory that only ever existed on another machine:
// provisioning has to follow the machine it runs on (H1), which is exactly
// what broke live on 2026-09-04.
func codexPoolWithIsolatedHome(t *testing.T) (pool *accounts.Table, codexHome, configBase string) {
	t.Helper()
	configBase = t.TempDir()
	codexHome = filepath.Join(configBase, "codex-1")
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatalf("mkdir derived CODEX_HOME: %v", err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.yaml")
	content := `
accounts:
  - id: codex-1
    brand: codex
    config_env: CODEX_HOME
    config_path: ` + filepath.Join(t.TempDir(), "another-machine", "codex-1") + `
    command: codex
    active: true
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write accounts.yaml: %v", err)
	}
	pool, err := accounts.Load(path)
	if err != nil {
		t.Fatalf("accounts.Load: %v", err)
	}
	return pool, codexHome, configBase
}

// makeCodexTestMarketplace mirrors internal/skills/codexplugin_test.go's
// helper of the same name - a real, minimal, single-plugin codex
// marketplace, schema verified live against codex v0.147.0 (2026-08-23).
func makeCodexTestMarketplace(t *testing.T, pluginName string) (repoDir string) {
	t.Helper()
	dir := t.TempDir()
	mkdir := func(path string) {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
	}
	writeJSON := func(path string, v any) {
		data, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			t.Fatalf("marshal %s: %v", path, err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	mkdir(filepath.Join(dir, ".agents", "plugins"))
	mkdir(filepath.Join(dir, "plugins", pluginName, ".codex-plugin"))
	writeJSON(filepath.Join(dir, ".agents", "plugins", "marketplace.json"), map[string]any{
		"name": pluginName,
		"plugins": []map[string]any{
			{"name": pluginName, "source": map[string]any{"source": "local", "path": "./plugins/" + pluginName}},
		},
	})
	writeJSON(filepath.Join(dir, "plugins", pluginName, ".codex-plugin", "plugin.json"), map[string]any{
		"name": pluginName, "version": "0.0.1",
	})
	return dir
}

func installedCodexPluginIDs(t *testing.T, codexHome string) []string {
	t.Helper()
	cmd := exec.Command("codex", "plugin", "list", "--json")
	cmd.Env = append(os.Environ(), "CODEX_HOME="+codexHome)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("codex plugin list: %v", err)
	}
	var result struct {
		Installed []struct {
			PluginID string `json:"pluginId"`
		} `json:"installed"`
	}
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("unmarshal plugin list: %v", err)
	}
	ids := make([]string, len(result.Installed))
	for i, p := range result.Installed {
		ids[i] = p.PluginID
	}
	return ids
}

func TestRouteProvisionsCodexPromptSkillBeforeInvocation(t *testing.T) {
	requireCodex(t)
	pool, codexHome, configBase := codexPoolWithIsolatedHome(t)
	repoDir := makeCodexTestMarketplace(t, "amadeushello")

	skillTable := skills.New()
	if err := skillTable.Add(skills.Skill{
		ID: "skill-1", Name: "Hello", Type: "prompt", Source: "github", RepoURL: repoDir,
	}); err != nil {
		t.Fatalf("skills.Add: %v", err)
	}
	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{ID: "crook", Name: "Crook", Brand: "codex", SkillIDs: []string{"skill-1"}}); err != nil {
		t.Fatalf("agents.Add: %v", err)
	}

	exec := &fakeExecutor{byAccount: map[string]Result{"codex-1": {Stdout: "hi", ExitCode: 0}}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(agentTable), WithSkills(skillTable, t.TempDir()), WithAccountsConfigBaseDir(configBase))

	if _, err := r.Route(context.Background(), Request{AgentID: "crook", Prompt: "hi"}); err != nil {
		t.Fatalf("Route: %v", err)
	}

	ids := installedCodexPluginIDs(t, codexHome)
	found := false
	for _, id := range ids {
		if id == "amadeushello@amadeushello" {
			found = true
		}
	}
	if !found {
		t.Fatalf("installed plugins after Route = %v, want amadeushello@amadeushello", ids)
	}
}

func TestRouteProvisionsAuthoredCodexSkillWithoutMarketplace(t *testing.T) {
	pool, codexHome, configBase := codexPoolWithIsolatedHome(t)
	base := t.TempDir()
	skill := skills.Skill{
		ID: "research-123abc", Name: "Research", Description: "Use for research.",
		Type: "prompt", Source: "authored", Content: "Check primary sources.",
	}
	if _, err := skills.Materialize(context.Background(), skill, base); err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	skillTable := skills.New()
	if err := skillTable.Add(skill); err != nil {
		t.Fatalf("skills.Add: %v", err)
	}
	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{ID: "crook", Name: "Crook", Brand: "codex", SkillIDs: []string{skill.ID}}); err != nil {
		t.Fatalf("agents.Add: %v", err)
	}

	exec := &fakeExecutor{byAccount: map[string]Result{"codex-1": {Stdout: "hi", ExitCode: 0}}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(agentTable), WithSkills(skillTable, base), WithAccountsConfigBaseDir(configBase))

	if _, err := r.Route(context.Background(), Request{AgentID: "crook", Prompt: "hi"}); err != nil {
		t.Fatalf("Route: %v", err)
	}
	content, err := os.ReadFile(filepath.Join(codexHome, "skills", "research", "SKILL.md"))
	if err != nil || !strings.Contains(string(content), "Check primary sources") {
		t.Fatalf("authored skill = %q, %v; want provisioned content", content, err)
	}
}

func TestRouteWritesCodexProfileForAssignedMCPSkill(t *testing.T) {
	pool, codexHome, configBase := codexPoolWithIsolatedHome(t)

	skillTable := skills.New()
	if err := skillTable.Add(skills.Skill{
		ID: "mcp-1", Name: "MCP Tool", Type: "mcp",
		Connection: map[string]any{"transport": "stdio", "command": "npx", "args": []any{"-y", "x"}},
	}); err != nil {
		t.Fatalf("skills.Add: %v", err)
	}
	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{ID: "crook", Name: "Crook", Brand: "codex", SkillIDs: []string{"mcp-1"}}); err != nil {
		t.Fatalf("agents.Add: %v", err)
	}

	exec := &fakeExecutor{byAccount: map[string]Result{"codex-1": {Stdout: "hi", ExitCode: 0}}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(agentTable), WithSkills(skillTable, t.TempDir()), WithAccountsConfigBaseDir(configBase))

	if _, err := r.Route(context.Background(), Request{AgentID: "crook", Prompt: "hi"}); err != nil {
		t.Fatalf("Route: %v", err)
	}

	content, err := os.ReadFile(filepath.Join(codexHome, "crook.config.toml"))
	if err != nil {
		t.Fatalf("read profile: %v", err)
	}
	if !strings.Contains(string(content), "[mcp_servers.mcp-1]") || !strings.Contains(string(content), `command = "npx"`) {
		t.Fatalf("profile content = %q, want an mcp_servers.mcp-1 block with command=npx", content)
	}
}

// An install that predates the derived layout still provisions - into the
// directory the executor will really use, with the fallback announced.
func TestCodexProvisioningFallsBackToLegacyConfigPath(t *testing.T) {
	legacyHome := t.TempDir()
	acc := accounts.Account{
		ID: "codex-1", Brand: "codex", ConfigEnv: "CODEX_HOME",
		ConfigPath: legacyHome, Command: "codex", Active: true,
	}
	skillTable := skills.New()
	if err := skillTable.Add(skills.Skill{
		ID: "mcp-1", Name: "MCP Tool", Type: "mcp",
		Connection: map[string]any{"transport": "stdio", "command": "npx", "args": []any{"-y", "x"}},
	}); err != nil {
		t.Fatalf("skills.Add: %v", err)
	}
	agent := agents.Agent{ID: "crook", Name: "Crook", Brand: "codex", SkillIDs: []string{"mcp-1"}}

	r := New(accounts.New(), &fakeExecutor{}, receipt.NewWriter(t.TempDir()),
		WithSkills(skillTable, t.TempDir()), WithAccountsConfigBaseDir(t.TempDir()))

	if errs := r.provisionCodexSkills(context.Background(), agent, acc, nil); len(errs) != 0 {
		t.Fatalf("provisionCodexSkills: %v", errs)
	}
	if _, err := os.Stat(filepath.Join(legacyHome, "crook.config.toml")); err != nil {
		t.Fatalf("profile not written to the legacy home: %v", err)
	}
}

// With no usable directory at all, provisioning reports the reason instead of
// writing a profile into a path nothing will read.
func TestCodexProvisioningWithoutConfigDirReportsIt(t *testing.T) {
	acc := accounts.Account{
		ID: "codex-1", Brand: "codex", ConfigEnv: "CODEX_HOME",
		ConfigPath: filepath.Join(t.TempDir(), "another-machine", "codex-1"),
		Command:    "codex", Active: true,
	}
	skillTable := skills.New()
	if err := skillTable.Add(skills.Skill{
		ID: "mcp-1", Name: "MCP Tool", Type: "mcp",
		Connection: map[string]any{"transport": "stdio", "command": "npx"},
	}); err != nil {
		t.Fatalf("skills.Add: %v", err)
	}
	agent := agents.Agent{ID: "crook", Name: "Crook", Brand: "codex", SkillIDs: []string{"mcp-1"}}

	r := New(accounts.New(), &fakeExecutor{}, receipt.NewWriter(t.TempDir()),
		WithSkills(skillTable, t.TempDir()), WithAccountsConfigBaseDir(t.TempDir()))

	errs := r.provisionCodexSkills(context.Background(), agent, acc, nil)
	if len(errs) != 1 || !errors.Is(errs[0], accounts.ErrNoConfigDir) {
		t.Fatalf("errs = %v, want one ErrNoConfigDir", errs)
	}
}

func TestRouteProvisioningFailureDoesNotBreakRouting(t *testing.T) {
	pool, _, configBase := codexPoolWithIsolatedHome(t)

	skillTable := skills.New()
	if err := skillTable.Add(skills.Skill{
		ID: "bad-skill", Name: "Bad", Type: "prompt", Source: "github", RepoURL: t.TempDir(), // not a real marketplace
	}); err != nil {
		t.Fatalf("skills.Add: %v", err)
	}
	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{ID: "crook", Name: "Crook", Brand: "codex", SkillIDs: []string{"bad-skill"}}); err != nil {
		t.Fatalf("agents.Add: %v", err)
	}

	exec := &fakeExecutor{byAccount: map[string]Result{"codex-1": {Stdout: "hi", ExitCode: 0}}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(agentTable), WithSkills(skillTable, t.TempDir()), WithAccountsConfigBaseDir(configBase))

	resp, err := r.Route(context.Background(), Request{AgentID: "crook", Prompt: "hi"})
	if err != nil {
		t.Fatalf("Route should still succeed despite a provisioning failure: %v", err)
	}
	if resp.AccountID != "codex-1" {
		t.Fatalf("AccountID = %q, want codex-1", resp.AccountID)
	}
}

// TestCodexProvisioningWritesProfileForAgentWithoutSkills: 3a-2 - the
// profile is what disables the account's unassigned resources, so an agent
// with no skills at all still gets one (previously provisioning returned
// early and no profile existed for --profile to select).
func TestCodexProvisioningWritesProfileForAgentWithoutSkills(t *testing.T) {
	configBase := t.TempDir()
	codexHome := filepath.Join(configBase, "codex-1")
	if err := os.MkdirAll(codexHome, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("[mcp_servers.personal]\ncommand = \"x\"\n"), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	acc := accounts.Account{ID: "codex-1", Brand: "codex", ConfigEnv: "CODEX_HOME", Command: "codex", Active: true}
	agent := agents.Agent{ID: "crook", Name: "Crook", Brand: "codex"}

	r := New(accounts.New(), &fakeExecutor{}, receipt.NewWriter(t.TempDir()), WithAccountsConfigBaseDir(configBase)) // no WithSkills at all

	if errs := r.provisionCodexSkills(context.Background(), agent, acc, nil); len(errs) != 0 {
		t.Fatalf("provisionCodexSkills: %v", errs)
	}
	content, err := os.ReadFile(filepath.Join(codexHome, "crook.config.toml"))
	if err != nil {
		t.Fatalf("profile not written: %v", err)
	}
	if !strings.Contains(string(content), "[mcp_servers.\"personal\"]\nenabled = false") {
		t.Fatalf("profile = %q, want the account's personal server disabled", content)
	}
}

// TestCodexCandidateSkippedWhenProfileCannotBeWritten: codex review
// (gpt-5.6-sol) on 3a-2 - the profile is the isolation boundary, so a
// candidate whose profile fails must not run; the router moves on (here to
// the claude fallback) instead of executing codex on a stale/missing layer.
func TestCodexCandidateSkippedWhenProfileCannotBeWritten(t *testing.T) {
	configBase := t.TempDir()
	codexHome := filepath.Join(configBase, "codex-1")
	if err := os.MkdirAll(codexHome, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// Bare-section form: valid TOML, refused by the scanner.
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("[mcp_servers]\npersonal = { command = \"x\" }\n"), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	table := agents.New()
	if err := table.Add(agents.Agent{ID: "crook", Name: "Crook", Brand: "codex"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	pool := testPool(t)
	exec := &fakeExecutor{byAccount: map[string]Result{
		"codex-1":  {Stdout: "must not run", ExitCode: 0},
		"claude-1": {Stdout: "hi", ExitCode: 0},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(table), WithAccountsConfigBaseDir(configBase))

	// Amadeus#27 1a: codex-1 is the only candidate for a codex-brand agent
	// (failover no longer crosses to claude-1) - once its profile can't be
	// written it is skipped and nothing is left to try.
	_, err := r.Route(context.Background(), Request{AgentID: "crook", Prompt: "hi"})
	if !errors.Is(err, ErrNoAvailableAccount) {
		t.Fatalf("err = %v, want ErrNoAvailableAccount (codex skipped, profile unavailable, no other provider to fall back to)", err)
	}
	if len(exec.calls) != 0 {
		t.Fatalf("nothing should have been executed: %v", exec.calls)
	}
}

// TestCodexCandidateSkippedWhenConfigDirUnresolvable: codex review 3a-2 - an
// account whose CODEX_HOME cannot be resolved has no profile to select, so
// running codex there would fall through to the gateway's own HOME config.
// The candidate is skipped like any other profile failure.
func TestCodexCandidateSkippedWhenConfigDirUnresolvable(t *testing.T) {
	table := agents.New()
	if err := table.Add(agents.Agent{ID: "crook", Name: "Crook", Brand: "codex"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	pool := accounts.New()
	// config_env set but no derived dir and no config_path: unresolvable.
	for _, a := range []accounts.Account{
		{ID: "codex-1", Brand: "codex", ConfigEnv: "CODEX_HOME", Command: "codex", Active: true},
		{ID: "claude-1", Brand: "claude", ConfigEnv: "CLAUDE_CONFIG_DIR", ConfigPath: t.TempDir(), Command: "claude", Active: true},
	} {
		if err := pool.Add(a); err != nil {
			t.Fatalf("pool.Add: %v", err)
		}
	}
	exec := &fakeExecutor{byAccount: map[string]Result{
		"codex-1":  {Stdout: "must not run", ExitCode: 0},
		"claude-1": {Stdout: "hi", ExitCode: 0},
	}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()), WithAgents(table), WithAccountsConfigBaseDir(t.TempDir()))

	// Amadeus#27 1a: codex-1 is the only codex account and has no
	// resolvable config dir here (6h's own candidates() filter rejects it
	// before the loop even starts) - failover no longer crosses to
	// claude-1, so nothing is left to try.
	_, err := r.Route(context.Background(), Request{AgentID: "crook", Prompt: "hi"})
	if !errors.Is(err, ErrNoAvailableAccount) {
		t.Fatalf("err = %v, want ErrNoAvailableAccount (codex has no resolvable config dir, no other provider to fall back to)", err)
	}
	if len(exec.calls) != 0 {
		t.Fatalf("nothing should have been executed: %v", exec.calls)
	}
}

// TestCodexProvisioningHonoursSkipMCP: OA-02's skip list applies to the
// codex profile the same way it applies to claude's --mcp-config (Sonnet
// review, 3a-2) - a mediated skill must not also be a direct server.
func TestCodexProvisioningHonoursSkipMCP(t *testing.T) {
	configBase := t.TempDir()
	codexHome := filepath.Join(configBase, "codex-1")
	if err := os.MkdirAll(codexHome, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	acc := accounts.Account{ID: "codex-1", Brand: "codex", ConfigEnv: "CODEX_HOME", Command: "codex", Active: true}
	skillTable := skills.New()
	for _, id := range []string{"mcp-direct", "mcp-mediated"} {
		if err := skillTable.Add(skills.Skill{ID: id, Name: id, Type: "mcp", Connection: map[string]any{"transport": "stdio", "command": "npx"}}); err != nil {
			t.Fatalf("skills.Add: %v", err)
		}
	}
	agent := agents.Agent{ID: "crook", Name: "Crook", Brand: "codex", SkillIDs: []string{"mcp-direct", "mcp-mediated"}}
	r := New(accounts.New(), &fakeExecutor{}, receipt.NewWriter(t.TempDir()), WithSkills(skillTable, t.TempDir()), WithAccountsConfigBaseDir(configBase))

	if errs := r.provisionCodexSkills(context.Background(), agent, acc, map[string]bool{"mcp-mediated": true}); len(errs) != 0 {
		t.Fatalf("provisionCodexSkills: %v", errs)
	}
	content, err := os.ReadFile(filepath.Join(codexHome, "crook.config.toml"))
	if err != nil {
		t.Fatalf("read profile: %v", err)
	}
	if !strings.Contains(string(content), "[mcp_servers.mcp-direct]") || strings.Contains(string(content), "mcp-mediated") {
		t.Fatalf("profile = %q, want mcp-direct present and mcp-mediated absent", content)
	}
}
