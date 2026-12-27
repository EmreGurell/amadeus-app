package mcpapproval

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpmediation"
	"amadeus/internal/skills"
)

func resourceClassifier(policy *skills.MCPPolicy, ids ...string) *Classifier {
	servers := map[string]string{}
	policies := map[string]*skills.MCPPolicy{}
	for _, id := range ids {
		servers[id] = "stdio"
		policies[id] = policy
	}
	return &Classifier{AgentID: "coder", Workdir: "/w", Policies: policies, ResourceServers: servers}
}

func readCall(server, uri string) tools.Call {
	in, _ := json.Marshal(map[string]string{"server": server, "uri": uri})
	return tools.Call{Name: mcpmediation.ReadResourceTool, Input: in}
}

func policyWith(rule *skills.MCPToolRule, def skills.MCPToolRule) *skills.MCPPolicy {
	server := skills.MCPServerRules{Default: def, Tools: map[string]skills.MCPToolRule{}}
	if rule != nil {
		server.Tools["resources/read"] = *rule
	}
	return &skills.MCPPolicy{Version: 1, Revision: "r7", Servers: map[string]skills.MCPServerRules{"stdio": server}}
}

func TestResourceToolsAreInvisibleWithoutTheSwitch(t *testing.T) {
	c := &Classifier{AgentID: "coder", Policies: map[string]*skills.MCPPolicy{"a": nil}}
	for _, name := range []string{mcpmediation.ListResourcesTool, mcpmediation.ReadResourceTool} {
		if _, ok := c.ClassifyExternal(tools.Call{Name: name, Input: json.RawMessage(`{}`)}); ok {
			t.Fatalf("%s classified with no resource servers", name)
		}
	}
}

func TestListResourcesNeedsNoApproval(t *testing.T) {
	c := resourceClassifier(nil, "a")
	req, ok := c.ClassifyExternal(tools.Call{Name: mcpmediation.ListResourcesTool, Input: json.RawMessage(`{}`)})
	if !ok || req.Risk != approval.RiskNone || len(req.Signatures) != 0 {
		t.Fatalf("list = %+v ok=%v, want no risk and no signature", req, ok)
	}
}

// The policy's rule for resources/read decides; with no rule the server's
// default does, and with no policy at all the unknown-tool default (prompt).
func TestReadResourceFollowsThePolicy(t *testing.T) {
	cases := []struct {
		name   string
		policy *skills.MCPPolicy
		risk   approval.Risk
	}{
		{"rule auto read", policyWith(&skills.MCPToolRule{Effect: "read", Approval: "auto"}, skills.MCPToolRule{Effect: "unknown", Approval: "prompt"}), approval.RiskNone},
		{"rule deny", policyWith(&skills.MCPToolRule{Effect: "read", Approval: "deny"}, skills.MCPToolRule{Effect: "read", Approval: "auto"}), approval.RiskBlocked},
		{"rule prompt", policyWith(&skills.MCPToolRule{Effect: "read", Approval: "prompt"}, skills.MCPToolRule{Effect: "read", Approval: "auto"}), approval.RiskExternal},
		{"server default prompt", policyWith(nil, skills.MCPToolRule{Effect: "unknown", Approval: "prompt"}), approval.RiskExternal},
		{"server default auto read", policyWith(nil, skills.MCPToolRule{Effect: "read", Approval: "auto"}), approval.RiskNone},
		{"write auto is not free", policyWith(&skills.MCPToolRule{Effect: "write", Approval: "auto"}, skills.MCPToolRule{}), approval.RiskWrite},
		{"no policy", nil, approval.RiskExternal},
	}
	for _, tc := range cases {
		req, ok := resourceClassifier(tc.policy, "a").ClassifyExternal(readCall("a", "file:///notes.md"))
		if !ok || req.Risk != tc.risk {
			t.Errorf("%s: risk = %q ok=%v, want %q", tc.name, req.Risk, ok, tc.risk)
		}
	}
}

// Nothing to ask about a call that can never reach a server.
func TestReadResourceWithBadArgumentsAsksNothing(t *testing.T) {
	c := resourceClassifier(nil, "a")
	for _, call := range []tools.Call{
		readCall("nope", "file:///x"),
		readCall("a", ""),
		readCall("a", "bad\nuri"),
		{Name: mcpmediation.ReadResourceTool, Input: json.RawMessage(`[1]`)},
		{Name: mcpmediation.ReadResourceTool, Input: json.RawMessage(`{"server":1}`)},
	} {
		req, ok := c.ClassifyExternal(call)
		if !ok || req.Risk != approval.RiskNone || len(req.Signatures) != 0 {
			t.Errorf("%s = %+v ok=%v, want no risk and no signature", call.Input, req, ok)
		}
	}
}

// The card shows the uri; the signature is the connector's resources/read
// grant: another connector, another uri on the same connector, and a real
// tool of the same name never share or lose it.
func TestReadResourceSignature(t *testing.T) {
	c := resourceClassifier(nil, "a", "b")
	one, _ := c.ClassifyExternal(readCall("a", "file:///one.md"))
	two, _ := c.ClassifyExternal(readCall("a", "file:///two.md"))
	other, _ := c.ClassifyExternal(readCall("b", "file:///one.md"))
	if !strings.Contains(one.Summary, "file:///one.md") {
		t.Fatalf("summary %q does not show the uri", one.Summary)
	}
	if len(one.Signatures) != 1 || one.Signatures[0] != two.Signatures[0] {
		t.Fatalf("one grant per connector expected: %v vs %v", one.Signatures, two.Signatures)
	}
	if one.Signatures[0] == other.Signatures[0] {
		t.Fatal("a grant is shared between connectors")
	}
	if !strings.HasPrefix(one.Signatures[0], "mcp_resource:") {
		t.Fatalf("signature %q is not in the resource namespace", one.Signatures[0])
	}
	// A real server tool called "resources/read" has its own exact signature.
	real := &Classifier{AgentID: "coder", Workdir: "/w", Policies: map[string]*skills.MCPPolicy{"a": nil}}
	real.Aliases = aliasPlanFor(t, "a", "resources/read")
	rq, ok := real.ClassifyExternal(tools.Call{Name: real.Aliases.ByKey[mcpmediation.ToolKey{SkillID: "a", UpstreamServerID: "stdio", OriginalToolName: "resources/read"}], Input: json.RawMessage(`{}`)})
	if !ok || len(rq.Signatures) != 1 || rq.Signatures[0] == one.Signatures[0] || strings.HasPrefix(rq.Signatures[0], "mcp_resource:") {
		t.Fatalf("real tool signature %v collides with the resource grant %v", rq.Signatures, one.Signatures)
	}
}

func TestReadResourceSummaryIsCleaned(t *testing.T) {
	c := resourceClassifier(nil, "a")
	long := "file:///" + strings.Repeat("x", 600)
	req, _ := c.ClassifyExternal(readCall("a", long))
	if len([]rune(req.Summary)) > 400 {
		t.Fatalf("summary is %d runes, want it cut", len([]rune(req.Summary)))
	}
	req, _ = c.ClassifyExternal(readCall("a", "https://u:Sup3rS3cretTokenValue123456@host/x?token=ghp_abcdefghijklmnopqrstuvwxyz0123456789"))
	if strings.Contains(req.Summary, "ghp_abcdefghijklmnop") {
		t.Fatalf("summary leaks a secret: %q", req.Summary)
	}
}

func TestValidResourceURI(t *testing.T) {
	good := []string{"file:///a/b.md", "mem://x y", "https://h/p?q=1", strings.Repeat("a", 2048)}
	bad := []string{"", strings.Repeat("a", 2049), "a\nb", "a\x00b", "a\u202eb", "a\u200bb", "a\tb", "\xff\xfe", "a\u2028b"}
	for _, u := range good {
		if err := ValidResourceURI(u); err != nil {
			t.Errorf("%q refused: %v", u, err)
		}
	}
	for _, u := range bad {
		if err := ValidResourceURI(u); err == nil {
			t.Errorf("%q accepted", u)
		}
	}
}

func TestParseResourceRead(t *testing.T) {
	server, uri, err := ParseResourceRead(json.RawMessage(`{"server":"a","uri":"file:///x"}`))
	if err != nil || server != "a" || uri != "file:///x" {
		t.Fatalf("parsed %q %q %v", server, uri, err)
	}
	for _, in := range []string{``, `[]`, `{}`, `{"server":"a"}`, `{"uri":"x"}`, `{"server":"","uri":"x"}`, `{"server":"a","uri":1}`, `{"server":"a","uri":"a\nb"}`, `{"server":"a","uri":"x","extra":1}`} {
		if _, _, err := ParseResourceRead(json.RawMessage(in)); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

// The begin and end records of a resource read say it is one.
func TestAuditedCallRecordsTheSurface(t *testing.T) {
	rec := &fakeRecorder{}
	meta := CallMeta{Alias: mcpmediation.ReadResourceTool, Key: mcpmediation.ToolKey{SkillID: "a", UpstreamServerID: "stdio", OriginalToolName: mcpmediation.ResourceReadName}, Surface: SurfaceResource}
	if _, err := AuditedCall(context.Background(), rec, meta, map[string]any{}, &fakeUpstream{res: nil}); err != nil {
		t.Fatal(err)
	}
	if len(rec.events) != 2 || rec.events[0].Surface != SurfaceResource || rec.events[1].Surface != SurfaceResource {
		t.Fatalf("events = %+v", rec.events)
	}
	plain := &fakeRecorder{}
	if _, err := AuditedCall(context.Background(), plain, CallMeta{Key: mcpmediation.ToolKey{SkillID: "a"}}, nil, &fakeUpstream{}); err != nil {
		t.Fatal(err)
	}
	line, _ := json.Marshal(plain.events[0])
	if strings.Contains(string(line), "Surface") {
		t.Fatalf("an ordinary tool's record gained a field: %s", line)
	}
}

func aliasPlanFor(t *testing.T, skillID, tool string) mcpmediation.AliasPlan {
	t.Helper()
	plan := mcpmediation.Plan{AgentID: "coder", Bindings: []mcpmediation.Binding{{SkillID: skillID, AgentID: "coder", UpstreamServerID: "stdio", Transport: mcpmediation.TransportStdio}}}
	aliases := mcpmediation.PlanAliases(plan, []mcpmediation.ToolKey{{SkillID: skillID, UpstreamServerID: "stdio", OriginalToolName: tool}})
	if len(aliases.Issues) != 0 {
		t.Fatalf("alias issues: %+v", aliases.Issues)
	}
	return aliases
}
