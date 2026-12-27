package cliexec

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"amadeus/internal/router"
)

// Bounds on what one breakdown carries; the CLI's lists are small in practice,
// these only keep a malformed answer from growing the done event.
const (
	maxContextCategories  = 32
	maxContextListEntries = 64
	maxContextLabelBytes  = 128
)

// claudeContextBreakdown maps the CLI's get_context_usage answer (the inner
// control_response.response) to done's breakdown. Each part is decoded on its
// own, so one field in an unexpected shape drops only that part. The CLI's
// English category names are not carried: clients name categories by id.
// Returns nil when nothing usable is left.
func claudeContextBreakdown(raw json.RawMessage) *router.ContextBreakdown {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil {
		return nil
	}
	out := &router.ContextBreakdown{Source: "claude"}
	out.Categories = claudeContextCategories(top["categories"])
	if len(out.Categories) == 0 {
		// Without categories the rest has nothing to hang on.
		return nil
	}
	deferred := false
	for _, c := range out.Categories {
		deferred = deferred || c.ID == "mcp_tools_deferred"
	}
	out.MCPServers = claudeContextMCPServers(top["mcpTools"], deferred)
	out.MemoryFiles = claudeContextMemoryFiles(top["memoryFiles"])
	out.Messages = claudeContextMessages(top["messageBreakdown"])
	var enabled *bool
	_ = json.Unmarshal(top["isAutoCompactEnabled"], &enabled)
	var threshold int
	if json.Unmarshal(top["autoCompactThreshold"], &threshold) == nil && threshold > 0 && (enabled == nil || *enabled) {
		out.AutocompactThreshold = threshold
	}
	return out
}

func claudeContextCategories(raw json.RawMessage) []router.ContextCategory {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	var out []router.ContextCategory
	for _, entry := range entries {
		var c struct {
			ID     string `json:"id"`
			Kind   string `json:"kind"`
			Tokens int    `json:"tokens"`
		}
		if json.Unmarshal(entry, &c) != nil || !validContextLabel(c.ID) || !validContextLabel(c.Kind) || c.Tokens < 0 {
			continue
		}
		out = append(out, router.ContextCategory{ID: c.ID, Kind: c.Kind, Tokens: c.Tokens})
		if len(out) == maxContextCategories {
			break
		}
	}
	return out
}

// claudeContextMCPServers sums MCP tools per server, as the split of the
// mcp_tools category. Live (claude 2.1.317, no tool search) mcp_tools was
// exactly the sum of every listed tool, isLoaded false ones included; only
// when the CLI reports a separate mcp_tools_deferred category are the unloaded
// tools counted there instead and left out here.
func claudeContextMCPServers(raw json.RawMessage, deferred bool) []router.ContextMCPServer {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	index := map[string]int{}
	var out []router.ContextMCPServer
	for _, entry := range entries {
		var tool struct {
			ServerName string `json:"serverName"`
			Tokens     int    `json:"tokens"`
			IsLoaded   *bool  `json:"isLoaded"`
		}
		if json.Unmarshal(entry, &tool) != nil || !validContextLabel(tool.ServerName) || tool.Tokens < 0 {
			continue
		}
		if deferred && tool.IsLoaded != nil && !*tool.IsLoaded {
			continue
		}
		if i, ok := index[tool.ServerName]; ok {
			out[i].Tokens += tool.Tokens
			continue
		}
		if len(out) == maxContextListEntries {
			continue
		}
		index[tool.ServerName] = len(out)
		out = append(out, router.ContextMCPServer{Server: tool.ServerName, Tokens: tool.Tokens})
	}
	return out
}

// claudeContextMemoryFiles keeps only each file's base name: the absolute path
// says where the user's files live and the panel does not need it.
func claudeContextMemoryFiles(raw json.RawMessage) []router.ContextMemoryFile {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	var out []router.ContextMemoryFile
	for _, entry := range entries {
		var file struct {
			Path   string `json:"path"`
			Tokens int    `json:"tokens"`
		}
		if json.Unmarshal(entry, &file) != nil || file.Tokens < 0 {
			continue
		}
		name := filepath.Base(strings.ReplaceAll(file.Path, "\\", "/"))
		if file.Path == "" || name == "." || name == "/" || !validContextLabel(name) {
			continue
		}
		out = append(out, router.ContextMemoryFile{Name: name, Tokens: file.Tokens})
		if len(out) == maxContextListEntries {
			break
		}
	}
	return out
}

func claudeContextMessages(raw json.RawMessage) *router.ContextMessages {
	var m struct {
		ToolCallTokens         int `json:"toolCallTokens"`
		ToolResultTokens       int `json:"toolResultTokens"`
		AttachmentTokens       int `json:"attachmentTokens"`
		AssistantMessageTokens int `json:"assistantMessageTokens"`
		UserMessageTokens      int `json:"userMessageTokens"`
		UnattributedTokens     int `json:"unattributedTokens"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil {
		return nil
	}
	parts := []int{m.ToolCallTokens, m.ToolResultTokens, m.AttachmentTokens, m.AssistantMessageTokens, m.UserMessageTokens, m.UnattributedTokens}
	for _, n := range parts {
		if n < 0 {
			return nil
		}
	}
	return &router.ContextMessages{
		ToolCallTokens: m.ToolCallTokens, ToolResultTokens: m.ToolResultTokens, AttachmentTokens: m.AttachmentTokens,
		AssistantTokens: m.AssistantMessageTokens, UserTokens: m.UserMessageTokens, OtherTokens: m.UnattributedTokens,
	}
}

func validContextLabel(s string) bool {
	if s == "" || len(s) > maxContextLabelBytes {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}
