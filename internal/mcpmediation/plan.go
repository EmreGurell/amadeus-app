// Package mcpmediation prepares external MCP bindings without connecting to
// servers, resolving credentials, materializing files, or starting processes.
package mcpmediation

import (
	"strings"

	"amadeus/internal/agents"
	"amadeus/internal/skills"
)

type Transport string

const (
	TransportStdio Transport = "stdio"
	TransportHTTP  Transport = "http"
)

// CredentialRef identifies the owning skill, never its resolved Connection.
// Resolving and pinning credential/revision context belongs to downstream setup.
type CredentialRef struct {
	SkillID string
}

type Binding struct {
	SkillID          string
	AgentID          string
	UpstreamServerID string
	Transport        Transport
	CredentialRef    CredentialRef
}

type IssueCode string

const (
	IssueMissingAgent     IssueCode = "missing_agent"
	IssueMissingSkill     IssueCode = "missing_skill"
	IssueDuplicateSkill   IssueCode = "duplicate_skill"
	IssueInvalidTransport IssueCode = "invalid_transport"
	IssueUnknownBinding   IssueCode = "unknown_binding"
	IssueInvalidToolName  IssueCode = "invalid_tool_name"
	IssueDuplicateTool    IssueCode = "duplicate_tool"
	IssueAliasCollision   IssueCode = "alias_collision"
)

// Issue contains only identity/name provenance, never connection values.
type Issue struct {
	Code                IssueCode
	SkillID             string
	UpstreamServerID    string
	OriginalToolName    string
	ConflictingToolName string
	Alias               string
}

// Plan owns its slices and retains no mutable source maps. Any Issues make the
// plan incomplete; partial Bindings are diagnostic, not startup authorization.
type Plan struct {
	AgentID        string
	Bindings       []Binding
	PromptSkillIDs []string
	Issues         []Issue
}

// BuildPlan uses the already-filtered active assignments in agent.SkillIDs.
// Skill has no Active/revision field; missing assignments are reported as stale
// references instead of guessing whether a deleted skill was prompt or MCP.
func BuildPlan(agent agents.Agent, table *skills.Table) Plan {
	plan := Plan{AgentID: agent.ID}
	if len(agent.SkillIDs) == 0 {
		return plan
	}
	if strings.TrimSpace(agent.ID) == "" {
		plan.Issues = append(plan.Issues, Issue{Code: IssueMissingAgent})
		return plan
	}
	snapshot := skillSnapshot(table)
	seen := make(map[string]bool)
	for _, id := range agent.SkillIDs {
		if seen[id] {
			plan.Issues = append(plan.Issues, Issue{Code: IssueDuplicateSkill, SkillID: id})
			continue
		}
		seen[id] = true
		skill, ok := snapshot[id]
		if !ok {
			plan.Issues = append(plan.Issues, Issue{Code: IssueMissingSkill, SkillID: id})
			continue
		}
		plan.addSkill(skill)
	}
	return plan
}

func skillSnapshot(table *skills.Table) map[string]skills.Skill {
	snapshot := make(map[string]skills.Skill)
	if table != nil {
		// List holds the table lock across the whole assignment view. Connections
		// are read only during planning; no map or slice escapes into the plan.
		for _, skill := range table.List() {
			snapshot[skill.ID] = skill
		}
	}
	return snapshot
}

func (plan *Plan) addSkill(skill skills.Skill) {
	if skill.Type == "prompt" {
		plan.PromptSkillIDs = append(plan.PromptSkillIDs, skill.ID)
		return
	}
	if skill.Type != "mcp" {
		return
	}
	raw, _ := skill.Connection["transport"].(string)
	transport := Transport(strings.ToLower(strings.TrimSpace(raw)))
	if transport != TransportStdio && transport != TransportHTTP {
		plan.Issues = append(plan.Issues, Issue{Code: IssueInvalidTransport, SkillID: skill.ID})
		return
	}
	// The current Skill model contains one server connection. Its binding-local
	// slot is transport-derived; SkillID separates even identical endpoints with
	// different credentials. This ID is not a connection or permission revision.
	plan.Bindings = append(plan.Bindings, Binding{
		SkillID: skill.ID, AgentID: plan.AgentID,
		UpstreamServerID: string(transport), Transport: transport,
		CredentialRef: CredentialRef{SkillID: skill.ID},
	})
}
