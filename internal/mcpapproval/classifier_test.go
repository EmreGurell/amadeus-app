package mcpapproval

import (
	"context"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpmediation"
	"amadeus/internal/skills"
)

// Fixtures below mirror the real, live-verified skill/policy shapes from
// the OA-02 design doc (section 5.2's per-product policy table) - GitHub's
// read-only vs Coder's write-scope binding of the SAME server/tool names,
// and Penpot's read-vs-execute split, not invented names.

func githubRO() skills.Skill {
	return skills.Skill{
		ID: "github-mcp-29be5f", Name: "GitHub RO", Type: "mcp",
		Connection: map[string]any{"transport": "stdio"},
		MCPPolicy: &skills.MCPPolicy{
			Version: 1, Revision: "r1",
			Servers: map[string]skills.MCPServerRules{
				"stdio": {
					Default: skills.MCPToolRule{Effect: "unknown", Approval: "prompt"},
					Tools: map[string]skills.MCPToolRule{
						"get_file_contents": {Effect: "read", Approval: "auto"},
					},
				},
			},
		},
	}
}

func githubCoderWrite() skills.Skill {
	return skills.Skill{
		ID: "github-mcp-coder-write-access-b0217d", Name: "GitHub Coder Write", Type: "mcp",
		Connection: map[string]any{"transport": "stdio"},
		MCPPolicy: &skills.MCPPolicy{
			Version: 1, Revision: "r1",
			Servers: map[string]skills.MCPServerRules{
				"stdio": {
					Default: skills.MCPToolRule{Effect: "unknown", Approval: "prompt"},
					Tools: map[string]skills.MCPToolRule{
						"get_file_contents":        {Effect: "read", Approval: "auto"},
						"create_or_update_file":    {Effect: "write", Approval: "prompt"},
						"push_files":               {Effect: "write", Approval: "prompt"},
						"delete_repo_deliberately": {Effect: "write", Approval: "deny"},
					},
				},
			},
		},
	}
}

func penpot() skills.Skill {
	return skills.Skill{
		ID: "penpot-mcp-2279e4", Name: "Penpot", Type: "mcp",
		Connection: map[string]any{"transport": "stdio"},
		MCPPolicy: &skills.MCPPolicy{
			Version: 1, Revision: "r1",
			Servers: map[string]skills.MCPServerRules{
				"stdio": {
					Default: skills.MCPToolRule{Effect: "unknown", Approval: "prompt"},
					Tools: map[string]skills.MCPToolRule{
						"high_level_overview": {Effect: "read", Approval: "auto"},
						"execute_code":        {Effect: "execute", Approval: "prompt", GrantScope: "exact_call"},
					},
				},
			},
		},
	}
}

// buildFixture returns a real mcpmediation AliasPlan (built the exact same
// way OA-02 phase 1-2's own code builds one) plus a Classifier wired to it,
// so alias strings in these tests are the real scheme, not fabricated.
func buildFixture(t *testing.T, agentID string, boundSkills ...skills.Skill) (*Classifier, map[string]string) {
	t.Helper()
	table := skills.New()
	var ids []string
	for _, s := range boundSkills {
		if err := table.Add(s); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, s.ID)
	}
	agent := agents.Agent{ID: agentID, SkillIDs: ids}
	plan := mcpmediation.BuildPlan(agent, table)
	if len(plan.Issues) != 0 {
		t.Fatalf("unexpected plan issues: %+v", plan.Issues)
	}

	var toolKeys []mcpmediation.ToolKey
	toolsByName := map[string][]string{
		"github-mcp-29be5f":                    {"get_file_contents"},
		"github-mcp-coder-write-access-b0217d": {"get_file_contents", "create_or_update_file", "push_files", "delete_repo_deliberately", "unlisted_tool"},
		"penpot-mcp-2279e4":                    {"high_level_overview", "execute_code"},
	}
	for _, s := range boundSkills {
		for _, name := range toolsByName[s.ID] {
			toolKeys = append(toolKeys, mcpmediation.ToolKey{SkillID: s.ID, UpstreamServerID: "stdio", OriginalToolName: name})
		}
	}
	aliases := mcpmediation.PlanAliases(plan, toolKeys)
	if len(aliases.Issues) != 0 {
		t.Fatalf("unexpected alias issues: %+v", aliases.Issues)
	}

	policies := make(map[string]*skills.MCPPolicy, len(boundSkills))
	for _, s := range boundSkills {
		policies[s.ID] = s.MCPPolicy
	}

	c := &Classifier{AgentID: agentID, Workdir: "/work/" + agentID, Aliases: aliases, Policies: policies}

	// aliasFor lets a test say "the alias for (skillID, toolName)" instead
	// of hand-computing the hash.
	aliasFor := make(map[string]string, len(aliases.ByKey))
	for key, alias := range aliases.ByKey {
		aliasFor[key.SkillID+"/"+key.OriginalToolName] = alias
	}
	return c, aliasFor
}

func TestClassifierUnrecognizedAliasFallsThrough(t *testing.T) {
	c, _ := buildFixture(t, "designer", penpot())
	_, ok := c.ClassifyExternal(tools.Call{Name: "Read", Input: []byte(`{}`)})
	if ok {
		t.Fatal("ClassifyExternal recognized a native tool name, want false")
	}
}

func TestClassifierOnlyReadAutoSkipsApproval(t *testing.T) {
	for _, effect := range []string{"read", "write", "execute", "unknown"} {
		skill := githubRO()
		server := skill.MCPPolicy.Servers["stdio"]
		server.Tools["get_file_contents"] = skills.MCPToolRule{Effect: effect, Approval: "auto"}
		skill.MCPPolicy.Servers["stdio"] = server
		classifier, aliases := buildFixture(t, "coder", skill)
		request, found := classifier.ClassifyExternal(tools.Call{Name: aliases[skill.ID+"/get_file_contents"]})
		if !found || request.NeedsApproval() != (effect != "read") {
			t.Fatalf("effect %s incorrectly skips approval", effect)
		}
	}
}

func TestClassifierExplicitReadAutoNeedsNoApproval(t *testing.T) {
	c, aliasFor := buildFixture(t, "designer", penpot())
	alias := aliasFor["penpot-mcp-2279e4/high_level_overview"]

	req, ok := c.ClassifyExternal(tools.Call{Name: alias, Input: []byte(`{}`)})
	if !ok {
		t.Fatal("ClassifyExternal did not recognize an assigned alias")
	}
	if req.NeedsApproval() {
		t.Fatalf("req = %+v, want RiskNone for an explicit read+auto rule", req)
	}
}

func TestClassifierServerDefaultNeverAutoApproves(t *testing.T) {
	// Sanity check on the fixture itself: penpot's execute_code is
	// effect=execute (never auto - mcp-policy.ts already forbids
	// approval=auto outside effect=read, and Classifier must not
	// second-guess that by treating an unrelated effect as safe).
	c, aliasFor := buildFixture(t, "designer", penpot())
	alias := aliasFor["penpot-mcp-2279e4/execute_code"]

	req, ok := c.ClassifyExternal(tools.Call{Name: alias, Input: []byte(`{"code":"1+1"}`)})
	if !ok {
		t.Fatal("ClassifyExternal did not recognize an assigned alias")
	}
	if !req.NeedsApproval() || req.Risk != approval.RiskExec {
		t.Fatalf("req = %+v, want RiskExec needing approval", req)
	}
}

func TestClassifierUnlistedToolFallsBackToServerDefault(t *testing.T) {
	c, aliasFor := buildFixture(t, "coder", githubCoderWrite())
	alias := aliasFor["github-mcp-coder-write-access-b0217d/unlisted_tool"]

	req, ok := c.ClassifyExternal(tools.Call{Name: alias, Input: []byte(`{}`)})
	if !ok {
		t.Fatal("ClassifyExternal did not recognize an assigned alias")
	}
	if req.Risk != approval.RiskExternal || !req.NeedsApproval() {
		t.Fatalf("req = %+v, want RiskExternal (unknown/prompt default) needing approval", req)
	}
}

func TestClassifierExplicitDenyIsNeverApprovable(t *testing.T) {
	c, aliasFor := buildFixture(t, "coder", githubCoderWrite())
	alias := aliasFor["github-mcp-coder-write-access-b0217d/delete_repo_deliberately"]

	req, ok := c.ClassifyExternal(tools.Call{Name: alias, Input: []byte(`{}`)})
	if !ok {
		t.Fatal("ClassifyExternal did not recognize an assigned alias")
	}
	if req.Risk != approval.RiskBlocked {
		t.Fatalf("req = %+v, want RiskBlocked", req)
	}
}

func TestClassifierSummaryNeverContainsArguments(t *testing.T) {
	c, aliasFor := buildFixture(t, "coder", githubCoderWrite())
	alias := aliasFor["github-mcp-coder-write-access-b0217d/create_or_update_file"]

	req, ok := c.ClassifyExternal(tools.Call{
		Name:  alias,
		Input: []byte(`{"path":"secrets/prod.env","content":"API_KEY=sk-live-very-secret-value"}`),
	})
	if !ok {
		t.Fatal("ClassifyExternal did not recognize an assigned alias")
	}
	if strings.Contains(req.Summary, "sk-live-very-secret-value") || strings.Contains(req.Summary, "secrets/prod.env") {
		t.Fatalf("Summary leaked call arguments: %q", req.Summary)
	}
	// Input itself is still available to a human deciding, same as the
	// native path - it just never gets copied into the audited Summary.
	if string(req.Input) == "" {
		t.Fatal("Input was dropped entirely")
	}
}

func TestClassifierSameToolDifferentSkillsNeverCollide(t *testing.T) {
	roClassifier, roAlias := buildFixture(t, "designer", githubRO())
	writeClassifier, writeAlias := buildFixture(t, "coder", githubCoderWrite())

	roCall := roAlias["github-mcp-29be5f/get_file_contents"]
	writeCall := writeAlias["github-mcp-coder-write-access-b0217d/get_file_contents"]
	if roCall == writeCall {
		t.Fatalf("RO and write-scope aliases for the same tool name collided: %q", roCall)
	}

	roReq, _ := roClassifier.ClassifyExternal(tools.Call{Name: roCall, Input: []byte(`{"path":"a"}`)})
	writeReq, _ := writeClassifier.ClassifyExternal(tools.Call{Name: writeCall, Input: []byte(`{"path":"a"}`)})
	if roReq.NeedsApproval() || writeReq.NeedsApproval() {
		t.Fatalf("both get_file_contents rules are explicit read+auto, want neither to need approval: ro=%+v write=%+v", roReq, writeReq)
	}
}

func TestClassifierNoPolicyAtAllDefaultsToUnknownPrompt(t *testing.T) {
	noPolicy := skills.Skill{ID: "no-policy-skill", Name: "No Policy", Type: "mcp", Connection: map[string]any{"transport": "stdio"}}
	table := skills.New()
	if err := table.Add(noPolicy); err != nil {
		t.Fatal(err)
	}
	agent := agents.Agent{ID: "designer", SkillIDs: []string{noPolicy.ID}}
	plan := mcpmediation.BuildPlan(agent, table)
	aliases := mcpmediation.PlanAliases(plan, []mcpmediation.ToolKey{
		{SkillID: noPolicy.ID, UpstreamServerID: "stdio", OriginalToolName: "anything"},
	})
	c := &Classifier{AgentID: "designer", Aliases: aliases, Policies: map[string]*skills.MCPPolicy{}}

	alias := aliases.ByKey[mcpmediation.ToolKey{SkillID: noPolicy.ID, UpstreamServerID: "stdio", OriginalToolName: "anything"}]
	req, ok := c.ClassifyExternal(tools.Call{Name: alias, Input: []byte(`{}`)})
	if !ok || req.Risk != approval.RiskExternal || !req.NeedsApproval() {
		t.Fatalf("req = %+v, ok=%v, want RiskExternal needing approval (no policy = unknown/prompt)", req, ok)
	}
}

func TestClassifierSignatureChangesWithArguments(t *testing.T) {
	c, aliasFor := buildFixture(t, "coder", githubCoderWrite())
	alias := aliasFor["github-mcp-coder-write-access-b0217d/push_files"]

	reqA, _ := c.ClassifyExternal(tools.Call{Name: alias, Input: []byte(`{"branch":"main"}`)})
	reqB, _ := c.ClassifyExternal(tools.Call{Name: alias, Input: []byte(`{"branch":"feature"}`)})
	if reqA.Signatures[0] == reqB.Signatures[0] {
		t.Fatalf("different arguments produced the same exact_call signature: %q", reqA.Signatures[0])
	}
}

func TestClassifierSignatureIsOrderIndependent(t *testing.T) {
	c, aliasFor := buildFixture(t, "coder", githubCoderWrite())
	alias := aliasFor["github-mcp-coder-write-access-b0217d/push_files"]

	reqA, _ := c.ClassifyExternal(tools.Call{Name: alias, Input: []byte(`{"branch":"main","force":true}`)})
	reqB, _ := c.ClassifyExternal(tools.Call{Name: alias, Input: []byte(`{"force":true,"branch":"main"}`)})
	if reqA.Signatures[0] != reqB.Signatures[0] {
		t.Fatalf("key-order-only difference produced different signatures: %q vs %q", reqA.Signatures[0], reqB.Signatures[0])
	}
}

func TestClassifierSignatureIsPerAgent(t *testing.T) {
	skill := githubCoderWrite()
	a, aliasForA := buildFixture(t, "coder", skill)
	b, aliasForB := buildFixture(t, "reviewer", skill)

	// Same skill, same tool, same alias hash inputs (skill/server/tool
	// identity) - but two different agents must never share a grant.
	aliasA := aliasForA["github-mcp-coder-write-access-b0217d/push_files"]
	aliasB := aliasForB["github-mcp-coder-write-access-b0217d/push_files"]
	reqA, _ := a.ClassifyExternal(tools.Call{Name: aliasA, Input: []byte(`{"branch":"main"}`)})
	reqB, _ := b.ClassifyExternal(tools.Call{Name: aliasB, Input: []byte(`{"branch":"main"}`)})
	if reqA.Signatures[0] == reqB.Signatures[0] {
		t.Fatalf("two different agents produced the same signature: %q", reqA.Signatures[0])
	}
}

// --- End-to-end through a real Gate: once/deny/session/always/cancel ---
//
// These prove the classifier's signatures actually behave correctly once
// namespaces meet the real grant machinery (Gate.permitted/session/
// allowlist), not just that Classify itself returns sane-looking values.

type fixedAsker struct {
	mu       sync.Mutex
	decision approval.Decision
	err      error
	asked    int
}

func (a *fixedAsker) Ask(ctx context.Context, req approval.Request) (approval.Decision, error) {
	a.mu.Lock()
	a.asked++
	a.mu.Unlock()
	if a.err != nil {
		return "", a.err
	}
	return a.decision, nil
}

func TestGateOnceGrantsExactlyOneCall(t *testing.T) {
	c, aliasFor := buildFixture(t, "coder", githubCoderWrite())
	alias := aliasFor["github-mcp-coder-write-access-b0217d/push_files"]
	asker := &fixedAsker{decision: approval.DecisionOnce}
	g := approval.NewGate(asker, approval.WithExternalClassifier(c))

	call := tools.Call{Name: alias, Input: []byte(`{"branch":"main"}`)}
	ok1, _ := g.Check(context.Background(), "s1", call)
	ok2, _ := g.Check(context.Background(), "s1", call)
	if !ok1 || !ok2 {
		t.Fatalf("ok1=%v ok2=%v, want both true (asker always says once)", ok1, ok2)
	}
	if asker.asked != 2 {
		t.Fatalf("asker was asked %d times, want 2 - a \"once\" decision must not grant a standing permission", asker.asked)
	}
}

func TestGateSessionGrantsRepeatCallsWithoutAsking(t *testing.T) {
	c, aliasFor := buildFixture(t, "coder", githubCoderWrite())
	alias := aliasFor["github-mcp-coder-write-access-b0217d/push_files"]
	asker := &fixedAsker{decision: approval.DecisionSession}
	g := approval.NewGate(asker, approval.WithExternalClassifier(c))

	call := tools.Call{Name: alias, Input: []byte(`{"branch":"main"}`)}
	for i := 0; i < 3; i++ {
		if ok, _ := g.Check(context.Background(), "s1", call); !ok {
			t.Fatalf("call %d refused", i)
		}
	}
	if asker.asked != 1 {
		t.Fatalf("asker was asked %d times, want 1 - session should cover the identical repeat calls", asker.asked)
	}

	// A different argument set is a different exact_call signature - the
	// session grant above must not cover it.
	other := tools.Call{Name: alias, Input: []byte(`{"branch":"other"}`)}
	if ok, _ := g.Check(context.Background(), "s1", other); !ok {
		t.Fatal("differently-argued call refused")
	}
	if asker.asked != 2 {
		t.Fatalf("asker was asked %d times, want 2 - a different exact_call signature must ask again", asker.asked)
	}
}

func TestGateAlwaysPersistsAcrossGates(t *testing.T) {
	c, aliasFor := buildFixture(t, "coder", githubCoderWrite())
	alias := aliasFor["github-mcp-coder-write-access-b0217d/push_files"]
	call := tools.Call{Name: alias, Input: []byte(`{"branch":"main"}`)}

	dir := t.TempDir() + "/allowlist.json"
	allow, err := approval.LoadAllowlist(dir)
	if err != nil {
		t.Fatalf("LoadAllowlist: %v", err)
	}

	asker := &fixedAsker{decision: approval.DecisionAlways}
	g1 := approval.NewGate(asker, approval.WithExternalClassifier(c), approval.WithAllowlist(allow))
	if ok, _ := g1.Check(context.Background(), "s1", call); !ok {
		t.Fatal("first call refused")
	}
	if asker.asked != 1 {
		t.Fatalf("asked = %d, want 1", asker.asked)
	}

	// A brand new Gate (a new turn/session, exactly like a real restart)
	// backed by the same allowlist file must honor the earlier "always".
	allow2, err := approval.LoadAllowlist(dir)
	if err != nil {
		t.Fatalf("LoadAllowlist (reload): %v", err)
	}
	g2 := approval.NewGate(asker, approval.WithExternalClassifier(c), approval.WithAllowlist(allow2))
	if ok, _ := g2.Check(context.Background(), "s2", call); !ok {
		t.Fatal("second gate refused a call its allowlist should already permit")
	}
	if asker.asked != 1 {
		t.Fatalf("asked = %d, want still 1 - the second gate should never have asked", asker.asked)
	}
}

func TestGateDenyRefusesAndNeverGrantsAnything(t *testing.T) {
	c, aliasFor := buildFixture(t, "coder", githubCoderWrite())
	alias := aliasFor["github-mcp-coder-write-access-b0217d/push_files"]
	asker := &fixedAsker{decision: approval.DecisionDeny}
	g := approval.NewGate(asker, approval.WithExternalClassifier(c))

	call := tools.Call{Name: alias, Input: []byte(`{"branch":"main"}`)}
	ok, res := g.Check(context.Background(), "s1", call)
	if ok || !res.IsError {
		t.Fatalf("Check = (%v, %+v), want a refusal", ok, res)
	}
	if ok2, _ := g.Check(context.Background(), "s1", call); ok2 {
		t.Fatal("a deny decision must not create a standing grant for the identical call")
	}
}

func TestGatePolicyDenyNeverReachesTheAskerRegardlessOfHumanIntent(t *testing.T) {
	c, aliasFor := buildFixture(t, "coder", githubCoderWrite())
	alias := aliasFor["github-mcp-coder-write-access-b0217d/delete_repo_deliberately"]
	// Even an asker that would say "always" must never be consulted - a
	// policy-level deny is administrative, not something a human decision
	// can override from inside one call.
	asker := &fixedAsker{decision: approval.DecisionAlways}
	g := approval.NewGate(asker, approval.WithExternalClassifier(c))

	ok, res := g.Check(context.Background(), "s1", tools.Call{Name: alias, Input: []byte(`{}`)})
	if ok || !res.IsError {
		t.Fatalf("Check = (%v, %+v), want a refusal", ok, res)
	}
	if asker.asked != 0 {
		t.Fatalf("asker was consulted %d times for a policy-denied tool, want 0", asker.asked)
	}
}

func TestGateCancelDuringAskIsARefusalNotAGrant(t *testing.T) {
	c, aliasFor := buildFixture(t, "coder", githubCoderWrite())
	alias := aliasFor["github-mcp-coder-write-access-b0217d/push_files"]
	asker := &fixedAsker{err: context.Canceled}
	g := approval.NewGate(asker, approval.WithExternalClassifier(c))

	call := tools.Call{Name: alias, Input: []byte(`{"branch":"main"}`)}
	ok, res := g.Check(context.Background(), "s1", call)
	if ok || !res.IsError {
		t.Fatalf("Check = (%v, %+v), want a refusal on cancellation", ok, res)
	}
	if ok2, _ := g.Check(context.Background(), "s1", call); ok2 {
		t.Fatal("a cancelled ask must not leave behind a standing grant")
	}
}
