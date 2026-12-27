package httpapi

import (
	"context"
	"testing"

	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpmediation"
)

// H8.3: with -mcp-resources a mediated Claude turn lists the two resource
// tools in its allowed tool names, a connector's server being up or not; with
// it off, the list is what it was.
func TestMCPResourcesToolsReachClaudesAllowedList(t *testing.T) {
	agentTable, skillTable := devopsLikeAgentWithSkills(t) // the connector's command does not exist: it is down
	wd, err := tools.NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registry := tools.NewCoreRegistry(wd)
	names := func(on bool) map[string]bool {
		deps := &engine.Deps{
			Agents: agentTable, Skills: skillTable, MCPResources: on,
			MediationCanaryAgentIDs: map[string]bool{"devops": true},
			MediationAuditPath:      t.TempDir() + "/audit.jsonl",
		}
		m, _, err := prepareMediation(context.Background(), deps, engine.Request{AgentID: "devops", WorkDir: t.TempDir()}, "claude")
		if err != nil || m == nil {
			t.Fatalf("prepareMediation: %v %v", m, err)
		}
		defer m.Close()
		out := map[string]bool{}
		for _, n := range claudeAllowedToolNames(registry, m) {
			out[n] = true
		}
		return out
	}

	off, on := names(false), names(true)
	if off[mcpmediation.ListResourcesTool] || off[mcpmediation.ReadResourceTool] {
		t.Fatalf("switch off: the resource tools are listed: %v", off)
	}
	if !on[mcpmediation.ListResourcesTool] || !on[mcpmediation.ReadResourceTool] {
		t.Fatalf("switch on: allowed names lack the resource tools: %v", on)
	}
	if len(on) != len(off)+2 {
		t.Fatalf("switch on adds %d names, want exactly 2", len(on)-len(off))
	}
}

// Plan mode and search workers get no Mediation, so no resource tools.
func TestMCPResourcesNotInPlanModeOrForSearchWorkers(t *testing.T) {
	agentTable, skillTable := devopsLikeAgentWithSkills(t)
	deps := &engine.Deps{
		Agents: agentTable, Skills: skillTable, MCPResources: true,
		MediationCanaryAgentIDs: map[string]bool{"devops": true},
		MediationAuditPath:      t.TempDir() + "/audit.jsonl",
	}
	for name, req := range map[string]engine.Request{
		"plan": {AgentID: "devops", PlanMode: true}, "search worker": {AgentID: "devops", ExploreWorker: true},
	} {
		if m, _, err := prepareMediation(context.Background(), deps, req, "claude"); m != nil || err != nil {
			t.Errorf("%s: mediation %v err %v, want none", name, m, err)
		}
	}
}
