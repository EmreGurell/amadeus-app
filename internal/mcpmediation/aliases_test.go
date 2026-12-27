package mcpmediation

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"amadeus/internal/agents"
)

func TestInventoryGitHubReadOnlyAndCoderWriteAliases(t *testing.T) {
	// Assignment roles come from design section 11, live-verified by Claude.
	// IDs and credential-free connections are fixture values, not a DB export.
	ro := mcpSkill("github-ro", "stdio")
	ro.Connection["command"] = "docker"
	ro.Connection["env"] = map[string]any{"GITHUB_READ_ONLY": "1"}
	ro.Tags = []string{"readonly-agent:amadeus"}
	write := mcpSkill("github-coder-write", "stdio")
	write.Connection["command"] = "docker"
	write.Connection["env"] = map[string]any{"GITHUB_READ_ONLY": "0"}
	write.Tags = []string{"write-scope:test-repo"}
	table := skillTable(t, ro, write)
	var aliases []string
	for _, agent := range []agents.Agent{
		{ID: "amadeus", SkillIDs: []string{ro.ID}},
		{ID: "coder", SkillIDs: []string{write.ID}},
	} {
		plan := BuildPlan(agent, table)
		key := ToolKey{SkillID: agent.SkillIDs[0], UpstreamServerID: "stdio", OriginalToolName: "get_file_contents"}
		result := PlanAliases(plan, []ToolKey{key})
		if len(result.Issues) != 0 || len(result.ByKey) != 1 || result.ByAlias[result.ByKey[key]] != key {
			t.Fatalf("mapping lost binding provenance: %+v", result)
		}
		if plan.Bindings[0].CredentialRef.SkillID != key.SkillID || plan.Bindings[0].AgentID != agent.ID {
			t.Fatal("read/write credential scopes merged")
		}
		aliases = append(aliases, result.ByKey[key])
	}
	if aliases[0] == aliases[1] {
		t.Fatal("GitHub RO and Coder Write tools collided")
	}
}

func TestAliasesWhitelistBudgetAndFullOriginalName(t *testing.T) {
	plan := BuildPlan(agents.Agent{ID: "agent", SkillIDs: []string{"github"}}, skillTable(t, mcpSkill("github", "stdio")))
	for _, name := range []string{"get_file_contents", "Read/FILE.v2", "日本語", strings.Repeat("long_name", 100)} {
		key := ToolKey{"github", "stdio", name}
		result := PlanAliases(plan, []ToolKey{key})
		alias := result.ByKey[key]
		if len(result.Issues) != 0 || !regexp.MustCompile(`^ext_[0-9a-f]{24}_[a-z0-9_]+$`).MatchString(alias) {
			t.Fatalf("invalid alias: %+v", result)
		}
		if len(alias) > MaxAliasLength || len("mcp__amadeus__"+alias) > 64 || result.ByAlias[alias] != key {
			t.Fatal("name budget or original mapping lost")
		}
	}
}

func TestAliasesDisambiguateNormalizationAndTruncation(t *testing.T) {
	plan := BuildPlan(agents.Agent{ID: "agent", SkillIDs: []string{"github"}}, skillTable(t, mcpSkill("github", "stdio")))
	for _, names := range [][2]string{
		{"browser_network_request", "browser_network_requests"},
		{"read/file", "read.file"}, {"READ", "read"}, {"日本語", "中文"},
		{strings.Repeat("a", 100) + "x", strings.Repeat("a", 100) + "y"},
	} {
		keys := []ToolKey{{"github", "stdio", names[0]}, {"github", "stdio", names[1]}}
		result := PlanAliases(plan, keys)
		if len(result.Issues) != 0 || len(result.ByKey) != 2 || len(result.ByAlias) != 2 {
			t.Fatalf("distinct originals must have distinct aliases: %+v", result)
		}
		for _, key := range keys {
			alias := result.ByKey[key]
			if len(alias) > MaxAliasLength || result.ByAlias[alias] != key {
				t.Fatalf("alias exceeded budget or lost original: %q", alias)
			}
		}
	}
}

func TestAliasesRejectDuplicateUnknownAndEmptyTool(t *testing.T) {
	plan := BuildPlan(agents.Agent{ID: "agent", SkillIDs: []string{"github"}}, skillTable(t, mcpSkill("github", "stdio")))
	key := ToolKey{"github", "stdio", "read"}
	cases := []struct {
		keys []ToolKey
		code IssueCode
	}{
		{[]ToolKey{key, key}, IssueDuplicateTool},
		{[]ToolKey{{"other", "stdio", "read"}}, IssueUnknownBinding},
		{[]ToolKey{{"github", "http", "read"}}, IssueUnknownBinding},
		{[]ToolKey{{"github", "stdio", ""}}, IssueInvalidToolName},
	}
	for _, tc := range cases {
		result := PlanAliases(plan, tc.keys)
		if len(result.Issues) != 1 || result.Issues[0].Code != tc.code || len(result.ByKey) != 0 {
			t.Fatalf("expected %s, got %+v", tc.code, result)
		}
	}
}

func TestAliasesPropagatePlanFailures(t *testing.T) {
	plan := BuildPlan(agents.Agent{ID: "agent", SkillIDs: []string{"missing"}}, nil)
	result := PlanAliases(plan, nil)
	if !reflect.DeepEqual(result.Issues, plan.Issues) || len(result.ByAlias) != 0 {
		t.Fatal("binding errors hidden by alias planner")
	}
	result.Issues[0].SkillID = "changed"
	if plan.Issues[0].SkillID != "missing" {
		t.Fatal("alias result shares mutable issues with input")
	}
}

func TestAliasesStableAcrossOrderAndCredentialRotation(t *testing.T) {
	skill := mcpSkill("github", "stdio")
	table := skillTable(t, skill)
	agent := agents.Agent{ID: "amadeus", SkillIDs: []string{skill.ID}}
	keys := []ToolKey{{"github", "stdio", "read"}, {"github", "stdio", "write"}}
	before := PlanAliases(BuildPlan(agent, table), keys)
	skill.Connection = map[string]any{"transport": "stdio", "env": map[string]any{"TOKEN": "rotated"}}
	if err := table.Update(skill.ID, skill); err != nil {
		t.Fatal(err)
	}
	after := PlanAliases(BuildPlan(agent, table), []ToolKey{keys[1], keys[0]})
	if len(before.Issues) != 0 || !reflect.DeepEqual(before, after) {
		t.Fatal("discovery order or secret rotation changed aliases")
	}
	keys[0].OriginalToolName = "changed"
	if _, exists := before.ByKey[ToolKey{"github", "stdio", "read"}]; !exists {
		t.Fatal("input mutation changed mapping")
	}
}

func TestAliasHashUsesBothBindingIDsWithUnambiguousFraming(t *testing.T) {
	keys := []ToolKey{
		{"github", "stdio", "read"}, {"github", "http", "read"},
		{"other", "stdio", "read"}, {"ab", "c", "read"}, {"a", "bc", "read"},
		{"a:b", "c", "read"}, {"a", "b:c", "read"},
	}
	seen := make(map[string]bool)
	for _, key := range keys {
		alias := aliasFor(key)
		if seen[alias] {
			t.Fatalf("binding identity collision for %+v", key)
		}
		seen[alias] = true
	}
}

func TestAliasesKeepLosslessGoldenNames(t *testing.T) {
	for name, want := range map[string]string{
		"read":                  "ext_0e280de16595a30c382a4774_read",
		"get_file_contents":     "ext_0e280de16595a30c382a4774_get_file_contents",
		"aaaaaaaaaaaaaaaaaaaaa": "ext_0e280de16595a30c382a4774_aaaaaaaaaaaaaaaaaaaaa",
	} {
		if got := aliasFor(ToolKey{"github", "stdio", name}); got != want {
			t.Fatalf("alias for %q = %q, want %q", name, got, want)
		}
	}
}

func TestAliasesStillRejectActualHashCollisions(t *testing.T) {
	plan := BuildPlan(agents.Agent{ID: "agent", SkillIDs: []string{"github"}}, skillTable(t, mcpSkill("github", "stdio")))
	keys := []ToolKey{
		{"github", "stdio", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa1561"},
		{"github", "stdio", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa5217"},
	}
	result := PlanAliases(plan, keys)
	if len(result.Issues) != 1 || result.Issues[0].Code != IssueAliasCollision || result.ByKey != nil || result.ByAlias != nil {
		t.Fatalf("real hash collision must fail closed: %+v", result)
	}
	if result.Issues[0].OriginalToolName != keys[1].OriginalToolName || result.Issues[0].ConflictingToolName != keys[0].OriginalToolName {
		t.Fatal("collision provenance missing")
	}
}
