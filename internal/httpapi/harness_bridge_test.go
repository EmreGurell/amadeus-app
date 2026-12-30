package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpapproval"
	"amadeus/internal/mcpbridge"
	"amadeus/internal/mcpserver"
	"amadeus/internal/skills"
)

// fakeExternalDispatcher is a minimal mcpserver.ExternalDispatcher - just
// enough to prove claudeAllowedToolNames folds mediated aliases in,
// without a real mcpbridge.Prepare/dial.
type fakeExternalDispatcher struct{ toolList []mcpbridge.ExternalTool }

func (f fakeExternalDispatcher) ExternalTools() []mcpbridge.ExternalTool { return f.toolList }
func (f fakeExternalDispatcher) Dispatch(context.Context, mcpapproval.AuditRecorder, mcpbridge.DispatchRequest) (tools.Result, bool, error) {
	return tools.Result{}, false, nil
}

// devopsLikeAgentWithSkills builds a table holding one claude-brand agent
// assigned one prompt skill and one mcp skill - mediatedSkillIDs (OA-02
// phase 8) needs a real type=mcp assignment to have anything to report,
// unlike testAgentsTable's "hera" fixture which carries none.
func devopsLikeAgentWithSkills(t *testing.T) (*agents.Table, *skills.Table) {
	t.Helper()
	skillTable := skills.New()
	if err := skillTable.Add(skills.Skill{ID: "prompt-skill", Name: "Prompt", Type: "prompt", Content: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := skillTable.Add(skills.Skill{ID: "mcp-skill", Name: "MCP", Type: "mcp", Connection: map[string]any{"transport": "stdio", "command": "x"}}); err != nil {
		t.Fatal(err)
	}
	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{ID: "devops", Name: "DEVOPS", Brand: "claude", SkillIDs: []string{"prompt-skill", "mcp-skill"}}); err != nil {
		t.Fatal(err)
	}
	return agentTable, skillTable
}

// These tests cover prepareMediation/startHarnessBridge's OA-02 canary
// gating (phase 7c) using agents with no assigned type=mcp skills - real
// dial/discovery (internal/mcpclient, internal/mcpbridge) is already
// covered by those packages' own tests with fakes; this only proves the
// wiring: which calls actually reach mcpbridge.Prepare, and that a
// misconfigured canary agent fails the whole bridge setup rather than
// spawning a CLI it can't actually mediate for.

func TestStartHarnessBridgeWithoutCanaryConfigNeverPreparesMediation(t *testing.T) {
	deps := &engine.Deps{Agents: testAgentsTable(t), Skills: skills.New()}
	req := engine.Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()}

	args, gate, cleanup, err := startHarnessBridge(context.Background(), deps, req, "claude")
	if err != nil {
		t.Fatalf("startHarnessBridge: %v", err)
	}
	defer cleanup()
	if len(args) == 0 || gate == nil {
		t.Fatal("startHarnessBridge did not return usable args/gate")
	}
}

// TestStartHarnessBridgeAppliesFilesystemAccessRegardlessOfCanaryStatus is
// OA-03 Faz C's own coverage of the CLI/bridge path: a read_only agent with
// no OA-02 mediation configured at all must still lose bash - FilesystemAccess
// is not gated behind the canary allowlist the way ExternalClassifier is.
func TestStartHarnessBridgeAppliesFilesystemAccessRegardlessOfCanaryStatus(t *testing.T) {
	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{ID: "readonly", Name: "RO", Brand: "claude", FilesystemAccess: agents.FilesystemAccessReadOnly}); err != nil {
		t.Fatal(err)
	}
	deps := &engine.Deps{Agents: agentTable, Skills: skills.New()}
	req := engine.Request{SessionID: "s1", AgentID: "readonly", WorkDir: t.TempDir()}

	args, _, cleanup, err := startHarnessBridge(context.Background(), deps, req, "claude")
	if err != nil {
		t.Fatalf("startHarnessBridge: %v", err)
	}
	defer cleanup()

	allowedTools := claudeAllowedTools(args)
	allowedSet := make(map[string]bool, len(allowedTools))
	for _, name := range allowedTools {
		allowedSet[name] = true
	}
	if allowedSet[mcpserver.MCPToolName("bash")] {
		t.Fatalf("args = %v, a read_only agent's bridge must not allow bash", args)
	}
	if !allowedSet[mcpserver.MCPToolName("Read")] {
		t.Fatalf("args = %v, a read_only agent's bridge should still allow Read", args)
	}
}

func claudeAllowedTools(args []string) []string {
	for i, arg := range args {
		if arg != "--allowedTools" {
			continue
		}
		end := i + 1
		for end < len(args) && !strings.HasPrefix(args[end], "--") {
			end++
		}
		return args[i+1 : end]
	}
	return nil
}

func TestStartHarnessBridgeCodexNeverPreparesMediationEvenIfCanaryListed(t *testing.T) {
	deps := &engine.Deps{
		Agents: testAgentsTable(t), Skills: skills.New(),
		MediationCanaryAgentIDs: map[string]bool{"hera": true},
		MediationAuditPath:      t.TempDir() + "/audit.jsonl",
	}
	req := engine.Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()}

	// Codex loads assigned MCP skills through its invocation-local config,
	// while external mediation remains Claude-only. This checks that a
	// canary entry cannot enable that separate mediation path for Codex.
	mediation, rec, err := prepareMediation(context.Background(), deps, req, "codex")
	if err != nil {
		t.Fatalf("prepareMediation: %v", err)
	}
	if mediation != nil || rec != nil {
		t.Fatal("prepareMediation prepared mediation for a codex-brand call despite a canary-listed agent")
	}
}

func TestPrepareMediationSkipsWhenAgentNotCanaryListed(t *testing.T) {
	deps := &engine.Deps{
		Agents: testAgentsTable(t), Skills: skills.New(),
		MediationCanaryAgentIDs: map[string]bool{"someone-else": true},
		MediationAuditPath:      t.TempDir() + "/audit.jsonl",
	}
	req := engine.Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()}

	mediation, rec, err := prepareMediation(context.Background(), deps, req, "claude")
	if err != nil {
		t.Fatalf("prepareMediation: %v", err)
	}
	if mediation != nil || rec != nil {
		t.Fatal("prepareMediation ran for an agent not on the canary list")
	}
}

func TestPrepareMediationFailsClosedWithoutAnAuditPath(t *testing.T) {
	deps := &engine.Deps{
		Agents: testAgentsTable(t), Skills: skills.New(),
		MediationCanaryAgentIDs: map[string]bool{"hera": true},
		// MediationAuditPath deliberately unset.
	}
	req := engine.Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()}

	if _, _, err := prepareMediation(context.Background(), deps, req, "claude"); err == nil {
		t.Fatal("prepareMediation succeeded for a canary agent with no audit path configured, want an error")
	}
}

func TestPrepareMediationFailsClosedForUnknownAgent(t *testing.T) {
	deps := &engine.Deps{
		Agents: testAgentsTable(t), Skills: skills.New(),
		MediationCanaryAgentIDs: map[string]bool{"does-not-exist": true},
		MediationAuditPath:      t.TempDir() + "/audit.jsonl",
	}
	req := engine.Request{SessionID: "s1", AgentID: "does-not-exist", WorkDir: t.TempDir()}

	if _, _, err := prepareMediation(context.Background(), deps, req, "claude"); err == nil {
		t.Fatal("prepareMediation succeeded for an agent absent from the Agents table, want an error")
	}
}

func TestStartHarnessBridgeSucceedsForCanaryAgentWithNoMCPSkills(t *testing.T) {
	deps := &engine.Deps{
		Agents: testAgentsTable(t), Skills: skills.New(),
		MediationCanaryAgentIDs: map[string]bool{"hera": true},
		MediationAuditPath:      t.TempDir() + "/audit.jsonl",
	}
	req := engine.Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()}

	args, gate, cleanup, err := startHarnessBridge(context.Background(), deps, req, "claude")
	if err != nil {
		t.Fatalf("startHarnessBridge: %v", err)
	}
	defer cleanup()
	if len(args) == 0 || gate == nil {
		t.Fatal("startHarnessBridge did not return usable args/gate for a canary agent with an empty mediation")
	}
	// A tool the (empty) mediation classifier has never heard of must still
	// classify natively - the canary wiring must not change unrelated
	// tools' behavior.
	if _, willAsk := gate.WouldAsk(tools.Call{Name: "Read"}); willAsk {
		t.Fatal("Read needs approval even with an (empty) mediation classifier attached")
	}
}

func TestStartHarnessBridgeFailsClosedForCanaryAgentMissingAuditPath(t *testing.T) {
	deps := &engine.Deps{
		Agents: testAgentsTable(t), Skills: skills.New(),
		MediationCanaryAgentIDs: map[string]bool{"hera": true},
	}
	req := engine.Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()}

	if _, _, cleanup, err := startHarnessBridge(context.Background(), deps, req, "claude"); err == nil {
		if cleanup != nil {
			cleanup()
		}
		t.Fatal("startHarnessBridge succeeded despite a misconfigured canary agent, want an error - no CLI should be spawnable for it")
	}
}

func TestCodexBridgeArgsIncludeAssignedSkillsWithoutArgvSecrets(t *testing.T) {
	deps, req := codexBridgeSkillFixture(t)
	parentEnv := os.Environ()
	args, cleanup, err := codexBridgeArgs("http://127.0.0.1:12345", deps, req)
	if err != nil {
		t.Fatalf("codexBridgeArgs: %v", err)
	}
	defer cleanup()
	assertAssignedCodexBridgeArgs(t, args)
	if !reflect.DeepEqual(os.Environ(), parentEnv) {
		t.Fatal("Codex bridge changed the parent process environment")
	}
}

func TestCodexBridgeEnvFilesAreIsolatedRetryableAndCleanedUp(t *testing.T) {
	deps, req := codexBridgeSkillFixture(t)
	args, cleanup, err := codexBridgeArgs("http://127.0.0.1:12345", deps, req)
	if err != nil {
		t.Fatalf("codexBridgeArgs: %v", err)
	}
	defer cleanup()

	vaultPath, vaultEnv := codexServerEnvFile(t, args, "obsidian-vault")
	otherPath, otherEnv := codexServerEnvFile(t, args, "other-mcp")
	if filepath.Dir(vaultPath) != filepath.Dir(otherPath) {
		t.Fatal("server env files are outside the same bridge temp directory")
	}
	if vaultPath == otherPath {
		t.Fatal("assigned MCP servers share one env file")
	}
	info, err := os.Stat(filepath.Dir(vaultPath))
	if err != nil {
		t.Fatalf("stat bridge temp directory: %v", err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("bridge temp directory mode = %o, want 700", info.Mode().Perm())
	}

	for _, path := range []string{vaultPath, otherPath} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat per-server env file: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("per-server env file mode = %o, want 600", info.Mode().Perm())
		}
	}
	if vaultEnv["SHARED_KEY"] != "vault-server-test-value" || vaultEnv["OBSIDIAN_ALLOWED_DIRS"] != "Daily,Projects" {
		t.Fatal("vault server env file lacks its assigned or vault-scoped values")
	}
	if _, exists := vaultEnv["OPENAI_API_KEY"]; exists {
		t.Fatal("vault server env file contains another server's value")
	}
	if otherEnv["SHARED_KEY"] != "other-server-test-value" || otherEnv["OPENAI_API_KEY"] != "openai-test-value" || otherEnv["NODE_OPTIONS"] != "node-test-value" || otherEnv["PYTHONPATH"] != "python-test-value" {
		t.Fatal("other server env file lacks its own values")
	}
	if _, exists := otherEnv["API_TOKEN"]; exists {
		t.Fatal("other server env file contains the vault server's value")
	}

	for attempt := 1; attempt <= 2; attempt++ {
		gotVaultPath, gotVaultEnv := codexServerEnvFile(t, args, "obsidian-vault")
		gotOtherPath, gotOtherEnv := codexServerEnvFile(t, args, "other-mcp")
		if gotVaultPath != vaultPath || gotOtherPath != otherPath || gotVaultEnv["SHARED_KEY"] != "vault-server-test-value" || gotOtherEnv["SHARED_KEY"] != "other-server-test-value" {
			t.Fatalf("per-server env files did not survive retry %d", attempt)
		}
	}

	cleanup()
	if _, err := os.Stat(filepath.Dir(vaultPath)); !os.IsNotExist(err) {
		t.Fatalf("bridge temp directory still exists after cleanup (stat err: %v)", err)
	}
}

// An assigned plugin skill is no reason to turn plugins on: the feature cannot
// be opened for one plugin without the account's remote ones.
func TestCodexBridgeKeepsPluginsOffForAssignedPluginSkill(t *testing.T) {
	skillTable := skills.New()
	if err := skillTable.Add(skills.Skill{ID: "plugin-skill", Name: "Plugin", Type: "prompt", RepoURL: "https://example.invalid/plugin"}); err != nil {
		t.Fatal(err)
	}
	agentTable := agents.New()
	for _, agent := range []agents.Agent{
		{ID: "with-plugin", Name: "With", Brand: "codex", SkillIDs: []string{"plugin-skill"}},
		{ID: "without", Name: "Without", Brand: "codex"},
	} {
		if err := agentTable.Add(agent); err != nil {
			t.Fatal(err)
		}
	}
	deps := &engine.Deps{Agents: agentTable, Skills: skillTable}
	for _, agentID := range []string{"with-plugin", "without", ""} {
		args, cleanup, err := codexBridgeArgs("http://127.0.0.1:12345", deps, engine.Request{SessionID: "s1", AgentID: agentID, WorkDir: t.TempDir()})
		if err != nil {
			t.Fatalf("codexBridgeArgs(%q): %v", agentID, err)
		}
		cleanup()
		if got := codexConfigValue(args, "features.plugins"); got != "false" {
			t.Fatalf("agent %q: features.plugins = %q, want false", agentID, got)
		}
		if strings.Contains(strings.Join(args, " "), "-c plugins") {
			t.Fatalf("agent %q: bridge args carry a plugin record: %v", agentID, args)
		}
	}
}

func codexBridgeSkillFixture(t *testing.T) (*engine.Deps, engine.Request) {
	t.Helper()
	skillTable := skills.New()
	assigned := skills.Skill{
		ID:   "obsidian-vault",
		Name: "Vault",
		Type: "mcp",
		MCPPolicy: &skills.MCPPolicy{
			Version:  1,
			Revision: "fixture",
			Servers: map[string]skills.MCPServerRules{
				"stdio": {
					Default: skills.MCPToolRule{Effect: "unknown", Approval: "prompt"},
					Tools: map[string]skills.MCPToolRule{
						"read_auto":    {Effect: "read", Approval: "auto"},
						"write_auto":   {Effect: "write", Approval: "auto"},
						"unknown_auto": {Effect: "unknown", Approval: "auto"},
						"prompt_read":  {Effect: "read", Approval: "prompt"},
					},
				},
				"obsidian-vault": {
					Default: skills.MCPToolRule{Effect: "unknown", Approval: "prompt"},
					Tools: map[string]skills.MCPToolRule{
						"wrong_server": {Effect: "read", Approval: "auto"},
					},
				},
				"http": {
					Default: skills.MCPToolRule{Effect: "unknown", Approval: "prompt"},
					Tools: map[string]skills.MCPToolRule{
						"wrong_transport": {Effect: "read", Approval: "auto"},
					},
				},
			},
		},
		Tags: []string{"vault-scoped"},
		Connection: map[string]any{
			"transport": "stdio",
			"command":   "python3",
			"args":      []any{"server.py"},
			"env": map[string]any{
				"API_TOKEN":  "vault-api-test-value",
				"KEEP":       "vault-only-test-value",
				"SHARED_KEY": "vault-server-test-value",
			},
		},
	}
	for _, skill := range []skills.Skill{
		assigned,
		{ID: "other-mcp", Name: "Other", Type: "mcp", Connection: map[string]any{
			"transport": "stdio", "command": "other-command", "args": []any{"--other"},
			"env": map[string]any{
				"SHARED_KEY":     "other-server-test-value",
				"OPENAI_API_KEY": "openai-test-value",
				"NODE_OPTIONS":   "node-test-value",
				"PYTHONPATH":     "python-test-value",
			},
		}},
		{ID: "plain-mcp", Name: "Plain", Type: "mcp", Connection: map[string]any{
			"transport": "stdio", "command": "plain-command", "args": []any{"--plain"},
		}},
		{ID: "github-mcp", Name: "Unassigned", Type: "mcp", Connection: map[string]any{"transport": "stdio", "command": "unassigned-command"}},
	} {
		if err := skillTable.Add(skill); err != nil {
			t.Fatal(err)
		}
	}
	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{
		ID: "coder", Name: "Coder", Brand: "codex", SkillIDs: []string{"obsidian-vault", "other-mcp", "plain-mcp"},
		Memory: agents.Memory{ReadScopes: []string{"Daily", "Projects"}},
	}); err != nil {
		t.Fatal(err)
	}
	return &engine.Deps{Agents: agentTable, Skills: skillTable}, engine.Request{SessionID: "s1", AgentID: "coder", WorkDir: t.TempDir()}
}

func assertAssignedCodexBridgeArgs(t *testing.T, args []string) {
	t.Helper()
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--ignore-user-config",
		"mcp_servers.amadeus.default_tools_approval_mode=\"approve\"",
		"mcp_servers.amadeus.tool_timeout_sec=604800",
		"features.apps=false",
		"features.plugins=false",
		"features.remote_plugin=false",
		"features.hooks=false",
		"skills.bundled.enabled=false",
		"mcp_servers.obsidian-vault.command=",
		"mcp_servers.obsidian-vault.tools.read_auto.approval_mode=\"approve\"",
		"server.py",
		"mcp_servers.other-mcp.command=",
		"mcp_servers.plain-mcp.command=",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Codex bridge args are missing required setting %q", want)
		}
	}
	for _, absent := range []string{
		"vault-api-test-value", "vault-only-test-value", "vault-server-test-value", "other-server-test-value",
		"openai-test-value", "node-test-value", "python-test-value", "Daily,Projects", "env_vars",
		"github-mcp", "account-global", "skills.include_instructions", "mcp_servers.obsidian-vault.default_tools_approval_mode",
		"mcp_servers.other-mcp.default_tools_approval_mode", "mcp_servers.plain-mcp.default_tools_approval_mode",
		"tools.write_auto.approval_mode", "tools.unknown_auto.approval_mode",
		"tools.prompt_read.approval_mode", "tools.wrong_server.approval_mode", "tools.wrong_transport.approval_mode",
	} {
		if strings.Contains(joined, absent) {
			t.Fatal("Codex bridge args unexpectedly contain an MCP environment value or excluded setting")
		}
	}
	if plainCommand := codexConfigValue(args, "mcp_servers.plain-mcp.command"); plainCommand != `"plain-command"` {
		t.Fatal("env-free MCP server command was not preserved")
	}
	if plainArgs := codexConfigValue(args, "mcp_servers.plain-mcp.args"); plainArgs != `["--plain"]` {
		t.Fatal("env-free MCP server args were not preserved")
	}
	for _, serverID := range []string{"obsidian-vault", "other-mcp"} {
		command, err := strconv.Unquote(codexConfigValue(args, "mcp_servers."+serverID+".command"))
		if err != nil || command != executableForTest(t) {
			t.Fatal("env-bearing MCP server does not invoke the gateway shim")
		}
		shimArgs := parseCodexStringArray(t, codexConfigValue(args, "mcp_servers."+serverID+".args"))
		if len(shimArgs) < 6 || shimArgs[0] != "mcp-exec" || shimArgs[1] != "--env-file" || shimArgs[3] != "--" {
			t.Fatal("env-bearing MCP server has invalid gateway shim arguments")
		}
	}
}

func codexServerEnvFile(t *testing.T, args []string, serverID string) (string, map[string]string) {
	t.Helper()
	shimArgs := parseCodexStringArray(t, codexConfigValue(args, "mcp_servers."+serverID+".args"))
	if len(shimArgs) < 6 || shimArgs[0] != "mcp-exec" || shimArgs[1] != "--env-file" || shimArgs[3] != "--" {
		t.Fatal("MCP server has invalid gateway shim arguments")
	}
	path := shimArgs[2]
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat per-server environment file: %v", err)
	}
	if info.Mode().Perm() != 0o600 || !info.Mode().IsRegular() {
		t.Fatal("per-server environment file is not a regular 0600 file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read per-server environment file: %v", err)
	}
	var values map[string]string
	if err := json.Unmarshal(data, &values); err != nil {
		t.Fatalf("decode per-server environment file: %v", err)
	}
	return path, values
}

func codexConfigValue(args []string, key string) string {
	prefix := key + "="
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-c" && strings.HasPrefix(args[i+1], prefix) {
			return strings.TrimPrefix(args[i+1], prefix)
		}
	}
	return ""
}

func parseCodexStringArray(t *testing.T, value string) []string {
	t.Helper()
	if len(value) < 2 || value[0] != '[' || value[len(value)-1] != ']' {
		t.Fatal("Codex MCP args are not a string array")
	}
	remaining := strings.TrimSpace(value[1 : len(value)-1])
	var result []string
	for remaining != "" {
		if remaining[0] != '"' {
			t.Fatal("Codex MCP arg is not a quoted string")
		}
		end := 1
		escaped := false
		for end < len(remaining) {
			if escaped {
				escaped = false
			} else if remaining[end] == '\\' {
				escaped = true
			} else if remaining[end] == '"' {
				break
			}
			end++
		}
		if end == len(remaining) {
			t.Fatal("Codex MCP arg string is unterminated")
		}
		arg, err := strconv.Unquote(remaining[:end+1])
		if err != nil {
			t.Fatal("Codex MCP arg string is invalid")
		}
		result = append(result, arg)
		remaining = strings.TrimSpace(remaining[end+1:])
		if remaining == "" {
			break
		}
		if remaining[0] != ',' {
			t.Fatal("Codex MCP args are missing a separator")
		}
		remaining = strings.TrimSpace(remaining[1:])
	}
	return result
}

func executableForTest(t *testing.T) string {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}
	return path
}

// --- mediatedSkillIDs (OA-02 phase 8: which skills' old direct
// --mcp-config CLI source must be stripped) ---

func TestMediatedSkillIDsReturnsOnlyTheMCPSkillNeverThePromptOne(t *testing.T) {
	agentTable, skillTable := devopsLikeAgentWithSkills(t)
	deps := &engine.Deps{
		Agents: agentTable, Skills: skillTable,
		MediationCanaryAgentIDs: map[string]bool{"devops": true},
		MediationAuditPath:      t.TempDir() + "/audit.jsonl",
	}

	got := mediatedSkillIDs(deps, "devops", "claude")
	if len(got) != 1 || !got["mcp-skill"] {
		t.Fatalf("mediatedSkillIDs = %v, want exactly {mcp-skill: true}", got)
	}
}

func TestMediatedSkillIDsNilWhenNotCanaryListed(t *testing.T) {
	agentTable, skillTable := devopsLikeAgentWithSkills(t)
	deps := &engine.Deps{Agents: agentTable, Skills: skillTable, MediationAuditPath: t.TempDir() + "/audit.jsonl"}

	if got := mediatedSkillIDs(deps, "devops", "claude"); got != nil {
		t.Fatalf("mediatedSkillIDs = %v, want nil (agent not canary-listed)", got)
	}
}

func TestMediatedSkillIDsNilForCodexRegardlessOfCanaryList(t *testing.T) {
	agentTable, skillTable := devopsLikeAgentWithSkills(t)
	deps := &engine.Deps{
		Agents: agentTable, Skills: skillTable,
		MediationCanaryAgentIDs: map[string]bool{"devops": true},
		MediationAuditPath:      t.TempDir() + "/audit.jsonl",
	}

	if got := mediatedSkillIDs(deps, "devops", "codex"); got != nil {
		t.Fatalf("mediatedSkillIDs = %v, want nil for codex brand", got)
	}
}

func TestMediatedSkillIDsNilWithoutAuditPathEvenIfCanaryListed(t *testing.T) {
	agentTable, skillTable := devopsLikeAgentWithSkills(t)
	deps := &engine.Deps{
		Agents: agentTable, Skills: skillTable,
		MediationCanaryAgentIDs: map[string]bool{"devops": true},
		// MediationAuditPath deliberately unset - prepareMediation will
		// separately hard-fail the whole turn on this, so it is safe (and
		// simplest) for this pure helper to just strip nothing here.
	}

	if got := mediatedSkillIDs(deps, "devops", "claude"); got != nil {
		t.Fatalf("mediatedSkillIDs = %v, want nil without a configured audit path", got)
	}
}

// --- claudeAllowedToolNames (OA-02: Claude's own --allowedTools list must
// name a mediated alias too, or Claude refuses it before Amadeus's Gate
// ever sees the call - found live testing the first canary call) ---

func TestClaudeAllowedToolNamesIncludesMediatedAliases(t *testing.T) {
	wd, err := tools.NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registry := tools.NewCoreRegistry(wd)
	dispatcher := fakeExternalDispatcher{toolList: []mcpbridge.ExternalTool{
		{Alias: "ext_abc_resolve_library_id"},
		{Alias: "ext_abc_get_docs"},
	}}

	got := claudeAllowedToolNames(registry, dispatcher)

	nativeCount := len(registry.Names())
	if len(got) != nativeCount+2 {
		t.Fatalf("claudeAllowedToolNames returned %d names, want %d native + 2 mediated", len(got), nativeCount)
	}
	found := map[string]bool{}
	for _, n := range got {
		found[n] = true
	}
	if !found["ext_abc_resolve_library_id"] || !found["ext_abc_get_docs"] {
		t.Fatalf("claudeAllowedToolNames = %v, want it to include both mediated aliases", got)
	}
	for _, native := range registry.Names() {
		if !found[native] {
			t.Fatalf("claudeAllowedToolNames dropped native tool %q: %v", native, got)
		}
	}
}

func TestClaudeAllowedToolNamesNilDispatcherIsJustNativeNames(t *testing.T) {
	wd, err := tools.NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registry := tools.NewCoreRegistry(wd)

	got := claudeAllowedToolNames(registry, nil)
	if len(got) != len(registry.Names()) {
		t.Fatalf("claudeAllowedToolNames(nil dispatcher) = %v, want exactly the native names %v", got, registry.Names())
	}
}

func TestClaudeAutoApprovedMCPToolNamesAllowsOnlyReadAutoOnDirectSkills(t *testing.T) {
	skillTable := skills.New()
	policy := &skills.MCPPolicy{Servers: map[string]skills.MCPServerRules{
		"stdio": {
			Default: skills.MCPToolRule{Effect: "read", Approval: "auto"},
			Tools: map[string]skills.MCPToolRule{
				"read_note":    {Effect: "read", Approval: "auto"},
				"write_note":   {Effect: "write", Approval: "auto"},
				"execute_cmd":  {Effect: "execute", Approval: "auto"},
				"unknown_tool": {Effect: "unknown", Approval: "auto"},
				"prompt_read":  {Effect: "read", Approval: "prompt"},
			},
		},
	}}
	for _, skill := range []skills.Skill{
		{ID: "obsidian-vault-okuma-b58eac", Name: "Vault", Type: "mcp", MCPPolicy: policy, Connection: map[string]any{"transport": "stdio"}},
		{ID: "nil-policy", Name: "No policy", Type: "mcp", Connection: map[string]any{"transport": "stdio"}},
		{ID: "prompt-skill", Name: "Prompt", Type: "prompt", MCPPolicy: policy, Connection: map[string]any{"transport": "stdio"}},
	} {
		if err := skillTable.Add(skill); err != nil {
			t.Fatal(err)
		}
	}
	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{ID: "reader", Name: "Reader", Brand: "claude", SkillIDs: []string{"obsidian-vault-okuma-b58eac", "nil-policy", "prompt-skill"}}); err != nil {
		t.Fatal(err)
	}
	deps := &engine.Deps{Agents: agentTable, Skills: skillTable}

	got := claudeAutoApprovedMCPToolNames(deps, "reader", nil)
	want := []string{"mcp__obsidian-vault-okuma-b58eac__read_note"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Claude MCP allowed names = %v, want %v", got, want)
	}
}

func TestClaudeAutoApprovedMCPToolNamesSkipsMediatedSkill(t *testing.T) {
	agentTable, skillTable := devopsLikeAgentWithSkills(t)
	skill, _ := skillTable.Resolve("mcp-skill")
	skill.MCPPolicy = &skills.MCPPolicy{Servers: map[string]skills.MCPServerRules{
		"stdio": {Tools: map[string]skills.MCPToolRule{
			"read_note": {Effect: "read", Approval: "auto"},
		}},
	}}
	if err := skillTable.Update(skill.ID, skill); err != nil {
		t.Fatal(err)
	}
	deps := &engine.Deps{Agents: agentTable, Skills: skillTable}

	got := claudeAutoApprovedMCPToolNames(deps, "devops", map[string]bool{"mcp-skill": true})
	if len(got) != 0 {
		t.Fatalf("Claude MCP allowed names for mediated skill = %v, want none", got)
	}
}

func TestClaudeArgsAllowAssignedMCPReadAutoTools(t *testing.T) {
	skillTable := skills.New()
	if err := skillTable.Add(skills.Skill{
		ID: "obsidian-vault-okuma-b58eac", Name: "Vault", Type: "mcp",
		Connection: map[string]any{"transport": "stdio", "command": "unused"},
		MCPPolicy: &skills.MCPPolicy{Servers: map[string]skills.MCPServerRules{
			"stdio": {
				Default: skills.MCPToolRule{Effect: "read", Approval: "auto"},
				Tools: map[string]skills.MCPToolRule{
					"read_note":    {Effect: "read", Approval: "auto"},
					"write_note":   {Effect: "write", Approval: "auto"},
					"execute_cmd":  {Effect: "execute", Approval: "auto"},
					"unknown_tool": {Effect: "unknown", Approval: "auto"},
					"prompt_read":  {Effect: "read", Approval: "prompt"},
				},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	agentTable := agents.New()
	if err := agentTable.Add(agents.Agent{ID: "reader", Name: "Reader", Brand: "claude", SkillIDs: []string{"obsidian-vault-okuma-b58eac"}}); err != nil {
		t.Fatal(err)
	}
	deps := &engine.Deps{Agents: agentTable, Skills: skillTable}
	wd, err := tools.NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registry := tools.NewCoreRegistry(wd)
	bridgeToolNames := claudeAllowedToolNames(registry, nil)
	directServerToolNames := claudeAutoApprovedMCPToolNames(deps, "reader", nil)
	args := mcpserver.ClaudeArgsWithDirectMCPTools("/tmp/claude-test-mcp.json", bridgeToolNames, directServerToolNames)

	wantAllowed := make([]string, 0, len(bridgeToolNames)+len(directServerToolNames))
	for _, name := range bridgeToolNames {
		wantAllowed = append(wantAllowed, mcpserver.MCPToolName(name))
	}
	wantAllowed = append(wantAllowed, "mcp__obsidian-vault-okuma-b58eac__read_note")
	if got := claudeAllowedTools(args); !reflect.DeepEqual(got, wantAllowed) {
		t.Fatalf("Claude --allowedTools = %v, want exact entries %v", got, wantAllowed)
	}
}

func TestMediatedSkillIDsNilForUnknownAgent(t *testing.T) {
	agentTable, skillTable := devopsLikeAgentWithSkills(t)
	deps := &engine.Deps{
		Agents: agentTable, Skills: skillTable,
		MediationCanaryAgentIDs: map[string]bool{"does-not-exist": true},
		MediationAuditPath:      t.TempDir() + "/audit.jsonl",
	}

	if got := mediatedSkillIDs(deps, "does-not-exist", "claude"); got != nil {
		t.Fatalf("mediatedSkillIDs = %v, want nil for an agent absent from the table", got)
	}
}

func TestCanaryListedWildcardCoversEveryRealClaudeAgent(t *testing.T) {
	deps := &engine.Deps{
		Agents:                  agents.New(),
		Skills:                  skills.New(),
		MediationCanaryAgentIDs: map[string]bool{"*": true},
	}
	if !canaryListed(deps, "amadeus", "claude") {
		t.Fatal("wildcard must list a real Claude agent that is not named")
	}
	if canaryListed(deps, "brand:claude", "claude") {
		t.Fatal("wildcard must not cover brand-only sessions")
	}
	if canaryListed(deps, "amadeus", "codex") {
		t.Fatal("wildcard must keep Codex out, as the explicit list does")
	}
	named := &engine.Deps{Agents: agents.New(), Skills: skills.New(), MediationCanaryAgentIDs: map[string]bool{"devops": true}}
	if canaryListed(named, "amadeus", "claude") {
		t.Fatal("an explicit list without the wildcard must stay as narrow as before")
	}
	if !canaryListed(named, "devops", "claude") {
		t.Fatal("explicit entries must keep working")
	}
}

// A Codex agent with an address-based server gets its servers through the
// bridge in "ask" mode too: there is no direct way in for that one.
func TestCodexWithAnAddressBasedServerIsMediated(t *testing.T) {
	table := skills.New()
	for id, connection := range map[string]map[string]any{
		"web":   {"transport": "http", "url": "https://mcp.example/mcp"},
		"local": {"transport": "stdio", "command": "x"},
	} {
		if err := table.Add(skills.Skill{ID: id, Name: id, Type: "mcp", Connection: connection}); err != nil {
			t.Fatal(err)
		}
	}
	list := agents.New()
	for id, assigned := range map[string][]string{"both": {"web", "local"}, "stdio": {"local"}} {
		if err := list.Add(agents.Agent{ID: id, Name: id, Brand: "codex", SkillIDs: assigned}); err != nil {
			t.Fatal(err)
		}
	}
	deps := &engine.Deps{Agents: list, Skills: table, MediationAuditPath: t.TempDir() + "/audit.jsonl"}
	if got := mediatedSkillIDs(deps, "both", "codex"); !got["web"] || !got["local"] {
		t.Fatalf("mediated %v, want both servers", got)
	}
	if got := mediatedSkillIDs(deps, "stdio", "codex"); got != nil {
		t.Fatalf("mediated %v for stdio alone, want none", got)
	}
	deps.MediationAuditPath = ""
	if mediationRequested(deps, "both", "codex") {
		t.Fatal("no audit path: the turn must run as before, not fail")
	}
}
