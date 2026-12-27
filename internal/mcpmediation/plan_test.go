package mcpmediation

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/skills"
)

func skillTable(t *testing.T, entries ...skills.Skill) *skills.Table {
	t.Helper()
	table := skills.New()
	for _, entry := range entries {
		if err := table.Add(entry); err != nil {
			t.Fatal(err)
		}
	}
	return table
}

func mcpSkill(id, transport string) skills.Skill {
	return skills.Skill{ID: id, Name: id, Type: "mcp", Connection: map[string]any{
		"transport": transport,
	}}
}

func TestBuildPlanAssignedOnlyAndPromptUntouched(t *testing.T) {
	prompt := skills.Skill{ID: "deploy-operations-a1b2c3", Name: "Deploy", Type: "prompt", Content: "unchanged"}
	table := skillTable(t, mcpSkill("context7", " STDIO "), mcpSkill("excalidraw", "http"), prompt, mcpSkill("unassigned", "stdio"))
	agent := agents.Agent{ID: "designer", SkillIDs: []string{"context7", prompt.ID, "excalidraw"}}
	before := table.List()
	plan := BuildPlan(agent, table)
	want := []Binding{
		{SkillID: "context7", AgentID: agent.ID, UpstreamServerID: "stdio", Transport: TransportStdio, CredentialRef: CredentialRef{SkillID: "context7"}},
		{SkillID: "excalidraw", AgentID: agent.ID, UpstreamServerID: "http", Transport: TransportHTTP, CredentialRef: CredentialRef{SkillID: "excalidraw"}},
	}
	if len(plan.Issues) != 0 || plan.AgentID != agent.ID || !reflect.DeepEqual(plan.Bindings, want) {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if !reflect.DeepEqual(plan.PromptSkillIDs, []string{prompt.ID}) || !reflect.DeepEqual(before, table.List()) {
		t.Fatal("prompt references or source table changed")
	}
}

func TestBuildPlanMissingAndDuplicateReferences(t *testing.T) {
	table := skillTable(t, mcpSkill("github", "stdio"), mcpSkill("deleted", "http"))
	if err := table.Remove("deleted"); err != nil {
		t.Fatal(err)
	}
	agent := agents.Agent{ID: "amadeus", SkillIDs: []string{"github", "deleted", "absent", "github"}}
	plan := BuildPlan(agent, table)
	want := []Issue{
		{Code: IssueMissingSkill, SkillID: "deleted"},
		{Code: IssueMissingSkill, SkillID: "absent"},
		{Code: IssueDuplicateSkill, SkillID: "github"},
	}
	if !reflect.DeepEqual(plan.Issues, want) || len(plan.Bindings) != 1 {
		t.Fatalf("partial plan must expose every failure: %+v", plan)
	}
}

func TestBuildPlanNoImplicitCatalog(t *testing.T) {
	table := skillTable(t, mcpSkill("github", "stdio"))
	for _, agent := range []agents.Agent{{}, {ID: "companion"}} {
		plan := BuildPlan(agent, table)
		if len(plan.Bindings) != 0 || len(plan.Issues) != 0 {
			t.Fatalf("unassigned agent inherited tools: %+v", plan)
		}
	}
	plan := BuildPlan(agents.Agent{SkillIDs: []string{"github"}}, table)
	if len(plan.Bindings) != 0 || len(plan.Issues) != 1 || plan.Issues[0].Code != IssueMissingAgent {
		t.Fatalf("anonymous assignment was accepted: %+v", plan)
	}
	plan = BuildPlan(agents.Agent{ID: "amadeus", SkillIDs: []string{"github"}}, nil)
	if len(plan.Issues) != 1 || plan.Issues[0].Code != IssueMissingSkill {
		t.Fatalf("nil table hid missing assignment: %+v", plan)
	}
}

func TestBuildPlanInvalidTransportDoesNotLeakConnection(t *testing.T) {
	for _, transport := range []any{nil, 42, "", "sse", "secret-marker"} {
		skill := mcpSkill("broken", "")
		skill.Connection["transport"] = transport
		skill.Connection["env"] = map[string]any{"TOKEN": "secret-marker"}
		plan := BuildPlan(agents.Agent{ID: "agent", SkillIDs: []string{skill.ID}}, skillTable(t, skill))
		if len(plan.Bindings) != 0 || len(plan.Issues) != 1 || plan.Issues[0].Code != IssueInvalidTransport {
			t.Fatalf("invalid transport accepted: %+v", plan)
		}
		assertNoSecret(t, plan)
	}
}

func assertNoSecret(t *testing.T, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "secret-marker") {
		t.Fatal("plan copied credential material")
	}
}

func TestBuildPlanDetachedFromMutableSources(t *testing.T) {
	skill := mcpSkill("github", "stdio")
	skill.Connection["env"] = map[string]any{"TOKEN": "secret-marker"}
	skill.Connection["args"] = []any{"secret-marker"}
	skill.Connection["url"] = "https://secret-marker@example.invalid/?token=secret-marker"
	skill.Connection["headers"] = map[string]any{"Authorization": "secret-marker"}
	table := skillTable(t, skill)
	agent := agents.Agent{ID: "amadeus", SkillIDs: []string{skill.ID}}
	plan := BuildPlan(agent, table)
	before, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	assertNoSecret(t, plan)
	agent.SkillIDs[0] = "changed"
	skill.Connection["transport"] = "http"
	skill.Connection["env"].(map[string]any)["TOKEN"] = "rotated"
	if err := table.Remove(skill.ID); err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(plan)
	if err != nil || string(before) != string(after) {
		t.Fatal("source mutation changed existing plan")
	}
}

func TestBuildPlanConcurrentTableReplacement(t *testing.T) {
	table := skillTable(t, mcpSkill("github", "stdio"))
	agent := agents.Agent{ID: "amadeus", SkillIDs: []string{"github"}}
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 100 {
			if err := table.Update("github", mcpSkill("github", "http")); err != nil {
				t.Error(err)
			}
		}
	})
	for range 100 {
		plan := BuildPlan(agent, table)
		if len(plan.Issues) != 0 || len(plan.Bindings) != 1 {
			t.Errorf("inconsistent table snapshot: %+v", plan)
		}
	}
	wg.Wait()
}
