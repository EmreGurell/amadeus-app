package skills

import "sort"

// MCPPolicy mirrors the dashboard-backend's validated mcp_policy JSON
// contract (apps/dashboard/backend/src/skills/mcp-policy.ts, OA-02 design
// doc section 5.1). The gateway decodes this off the wire as already
// validated - source of truth for the effect/approval enum rules (unknown
// fields rejected, approval=auto restricted to an explicit per-tool
// effect=read rule) is the dashboard backend, not this package.
//
// A nil MCPPolicy on a type=mcp Skill means every tool is unknown
// effect/prompt approval - that default is applied by the Gate classifier
// (OA-02 phase 6), not here.
type MCPPolicy struct {
	Version  int                       `json:"version"`
	Revision string                    `json:"revision"`
	Servers  map[string]MCPServerRules `json:"servers"`
}

type MCPServerRules struct {
	Default MCPToolRule            `json:"default"`
	Tools   map[string]MCPToolRule `json:"tools,omitempty"`
}

type MCPToolRule struct {
	Effect     string `json:"effect"`                // "read" | "write" | "execute" | "unknown"
	Approval   string `json:"approval"`              // "auto" | "prompt" | "deny"
	GrantScope string `json:"grant_scope,omitempty"` // "exact_call"
}

// AutoApprovedTools returns the explicitly declared read tools that the
// policy allows without prompting on one transport-derived upstream server.
// It deliberately ignores the server default: an implicit rule can never
// grant a non-interactive CLI permission.
func (p *MCPPolicy) AutoApprovedTools(upstreamServerID string) []string {
	if p == nil {
		return nil
	}
	server, ok := p.Servers[upstreamServerID]
	if !ok {
		return nil
	}

	var approved []string
	for name, rule := range server.Tools {
		if name == "" || rule.Effect != "read" || rule.Approval != "auto" {
			continue
		}
		approved = append(approved, name)
	}
	sort.Strings(approved)
	return approved
}
