package engine

import (
	"slices"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

// H8.2-1b: the bridge has the Skill tool under the native condition, and the
// same catalog is what BridgeSkillCatalog hands to the CLI's identity text.
func TestBridgeSkillToolAndCatalog(t *testing.T) {
	agent := nativeAgent("hera", "ollama")
	agent.SkillIDs = []string{"memory-curation", "inactive", "empty", "mcp"}
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{agent})
	d.Skills = promptSkillTable(t)
	req := Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()}

	bridge, err := d.BuildBridge(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := bridge.Registry.Get(tools.ToolSkill); !ok {
		t.Fatalf("no Skill on the bridge: %v", registryNames(bridge.Registry))
	}
	want := tools.SkillCatalog([]tools.SkillEntry{{ID: "memory-curation", Name: "Memory curation", Description: "Use when memories pile up.", Content: "Curate memories."}})
	got := d.BridgeSkillCatalog(req)
	if got != want {
		t.Fatalf("catalog = %q, want %q", got, want)
	}
	for _, absent := range []string{"Inactive", "Empty", "MCP", "Curate memories"} {
		if strings.Contains(got, absent) {
			t.Fatalf("catalog carries %q: %s", absent, got)
		}
	}
}

// Without a usable prompt skill the bridge's tool list is what it was.
func TestBridgeSkillLessAgentKeepsItsToolList(t *testing.T) {
	names := func(ids []string) ([]string, string) {
		agent := nativeAgent("hera", "ollama")
		agent.SkillIDs = ids
		d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{agent})
		d.Skills = promptSkillTable(t)
		req := Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()}
		bridge, err := d.BuildBridge(req)
		if err != nil {
			t.Fatal(err)
		}
		return registryNames(bridge.Registry), d.BridgeSkillCatalog(req)
	}
	baseline, _ := names(nil)
	if slices.Contains(baseline, tools.ToolSkill) {
		t.Fatalf("Skill without skills: %v", baseline)
	}
	for _, ids := range [][]string{{"mcp"}, {"empty"}, {"inactive"}, {"deleted"}} {
		got, catalog := names(ids)
		if !slices.Equal(got, baseline) || catalog != "" {
			t.Fatalf("ids %v: tools %v, catalog %q", ids, got, catalog)
		}
	}
}

// A search worker gets neither, even under an id that has skills.
func TestExploreWorkerHasNoSkill(t *testing.T) {
	f := newSharedTasksFixture(t)
	exploreOn(f)
	worker := f.seatWorker(t, "explore-aaaa111111")
	agent := nativeAgent("explore-aaaa111111", "ollama")
	agent.SkillIDs = []string{"memory-curation"}
	if err := f.d.Agents.Add(agent); err != nil {
		t.Fatal(err)
	}
	f.d.Skills = promptSkillTable(t)
	bridge, err := f.d.BuildBridge(worker)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := bridge.Registry.Get(tools.ToolSkill); ok {
		t.Fatalf("search worker has Skill: %v", registryNames(bridge.Registry))
	}
	if got := f.d.BridgeSkillCatalog(worker); got != "" {
		t.Fatalf("search worker has a catalog: %q", got)
	}
}
