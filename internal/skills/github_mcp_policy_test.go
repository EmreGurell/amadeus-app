package skills

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// deploy/skills/github-mcp-policy.json is the mcp_policy for the "GitHub MCP"
// skill (github-mcp-server v1.12.1). An empty policy makes every tool prompt,
// including pure reads; this one auto-approves only explicitly listed read
// tools and keeps everything else (and any tool added by a later server
// version) on prompt.
func loadGitHubMCPPolicy(t *testing.T) MCPPolicy {
	t.Helper()
	raw, err := os.ReadFile("../../deploy/skills/github-mcp-policy.json")
	if err != nil {
		t.Fatal(err)
	}
	var policy MCPPolicy
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&policy); err != nil {
		t.Fatal(err)
	}
	return policy
}

func TestGitHubMCPPolicyDefaultsToPrompt(t *testing.T) {
	policy := loadGitHubMCPPolicy(t)
	server, ok := policy.Servers["stdio"]
	if !ok {
		t.Fatal("policy must key the stdio transport server")
	}
	if server.Default.Effect != "unknown" || server.Default.Approval != "prompt" {
		t.Fatalf("server default must be unknown/prompt, got %+v", server.Default)
	}
}

func TestGitHubMCPPolicyAutoApprovesOnlyReadTools(t *testing.T) {
	policy := loadGitHubMCPPolicy(t)
	auto := map[string]bool{}
	for _, name := range policy.AutoApprovedTools("stdio") {
		auto[name] = true
	}
	for name, rule := range policy.Servers["stdio"].Tools {
		if rule.Approval == "auto" && rule.Effect != "read" {
			t.Errorf("%s: auto approval requires effect=read, got %q", name, rule.Effect)
		}
		if rule.Effect == "read" && !auto[name] {
			t.Errorf("%s: read tool should be auto-approved", name)
		}
	}
	// A name that mutates GitHub state must never be auto-approved, whatever its prefix.
	for name := range auto {
		for _, prefix := range []string{"create_", "update_", "delete_", "push_", "merge_", "fork_", "star_", "unstar_", "assign_", "dismiss_", "mark_", "manage_", "request_", "add_"} {
			if strings.HasPrefix(name, prefix) {
				t.Errorf("%s looks like a write tool but is auto-approved", name)
			}
		}
		for _, suffix := range []string{"_write", "_trigger"} {
			if strings.HasSuffix(name, suffix) {
				t.Errorf("%s looks like a write tool but is auto-approved", name)
			}
		}
	}
	for _, mustPrompt := range []string{"issue_write", "merge_pull_request", "delete_repository", "push_files", "actions_run_trigger", "projects_write"} {
		if auto[mustPrompt] {
			t.Errorf("%s must prompt", mustPrompt)
		}
		if rule, ok := policy.Servers["stdio"].Tools[mustPrompt]; !ok || rule.Approval != "prompt" {
			t.Errorf("%s must be listed with approval=prompt, got %+v", mustPrompt, rule)
		}
	}
	for _, mustAuto := range []string{"get_file_contents", "list_issues", "pull_request_read", "search_code"} {
		if !auto[mustAuto] {
			t.Errorf("%s should be auto-approved", mustAuto)
		}
	}
}
