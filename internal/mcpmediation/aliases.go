package mcpmediation

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

const (
	qualifiedNameBudget = 64
	claudeToolPrefix    = "mcp__amadeus__"
	aliasPrefix         = "ext_"
	bindingHashBytes    = 12 // 96 bits; actual collisions still fail explicitly.
	// MaxAliasLength reserves room for Claude's fully qualified MCP tool name.
	MaxAliasLength = qualifiedNameBudget - len(claudeToolPrefix)
	toolSlugBudget = MaxAliasLength - len(aliasPrefix) - bindingHashBytes*2 - len("_")
)

// ToolKey keeps the exact upstream name even when the alias is lossy.
type ToolKey struct {
	SkillID          string
	UpstreamServerID string
	OriginalToolName string
}

// AliasPlan is an owned bidirectional mapping for an explicitly supplied tool
// snapshot. It makes no discovery-completeness or tool-authorization claim.
// On any issue, neither map is published; callers must not use a partial catalog.
type AliasPlan struct {
	ByKey   map[ToolKey]string
	ByAlias map[string]ToolKey
	Issues  []Issue
}

// PlanAliases is pure: it validates tools against assigned bindings and checks
// duplicates and normalized/truncated/hash collisions before publishing maps.
// Tags and tool names never grant read/auto permission here.
func PlanAliases(plan Plan, tools []ToolKey) AliasPlan {
	result := AliasPlan{Issues: append([]Issue(nil), plan.Issues...)}
	if len(result.Issues) != 0 {
		return result
	}
	bindings := make(map[[2]string]bool, len(plan.Bindings))
	for _, binding := range plan.Bindings {
		bindings[[2]string{binding.SkillID, binding.UpstreamServerID}] = true
	}
	result.ByKey = make(map[ToolKey]string, len(tools))
	result.ByAlias = make(map[string]ToolKey, len(tools))
	for _, key := range tools {
		issue := result.addTool(key, bindings[[2]string{key.SkillID, key.UpstreamServerID}])
		if issue.Code != "" {
			result.Issues = append(result.Issues, issue)
		}
	}
	if len(result.Issues) != 0 {
		result.ByKey, result.ByAlias = nil, nil
	}
	return result
}

func (result *AliasPlan) addTool(key ToolKey, assigned bool) Issue {
	issue := Issue{SkillID: key.SkillID, UpstreamServerID: key.UpstreamServerID, OriginalToolName: key.OriginalToolName}
	switch {
	case !assigned:
		issue.Code = IssueUnknownBinding
	case strings.TrimSpace(key.OriginalToolName) == "":
		issue.Code = IssueInvalidToolName
	default:
		alias := aliasFor(key)
		issue.Alias = alias
		if previous, exists := result.ByAlias[alias]; exists {
			issue.Code = IssueAliasCollision
			issue.ConflictingToolName = previous.OriginalToolName
			if previous == key {
				issue.Code = IssueDuplicateTool
			}
		} else {
			result.ByKey[key], result.ByAlias[alias] = alias, key
		}
	}
	return issue
}

func aliasFor(key ToolKey) string {
	// Length framing prevents delimiter-containing IDs from sharing a hash input.
	identity := strconv.Itoa(len(key.SkillID)) + ":" + key.SkillID +
		strconv.Itoa(len(key.UpstreamServerID)) + ":" + key.UpstreamServerID
	hash := sha256.Sum256([]byte(identity))
	return aliasPrefix + hex.EncodeToString(hash[:bindingHashBytes]) + "_" + toolSlug(key.OriginalToolName)
}

func toolSlug(name string) string {
	var slug strings.Builder
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			slug.WriteByte(byte(r))
		} else {
			slug.WriteByte('_')
		}
	}
	result := strings.Trim(slug.String(), "_")
	// Preserve existing lossless aliases. Hash the ORIGINAL name whenever
	// normalization or truncation loses information; binding identity alone
	// cannot distinguish tools with the same slug prefix.
	if result == name && len(result) <= toolSlugBudget && result != "" {
		return result
	}
	const toolHashBytes = 3
	const prefixBudget = toolSlugBudget - 1 - toolHashBytes*2
	if len(result) > prefixBudget {
		result = result[:prefixBudget]
	}
	if result == "" {
		result = "tool"
	}
	hash := sha256.Sum256([]byte(name))
	return result + "_" + hex.EncodeToString(hash[:toolHashBytes])
}
