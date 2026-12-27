package cliexec

import (
	"encoding/json"
	"fmt"
	"strings"

	"amadeus/internal/router"
)

// codexStreamLine is one raw JSONL line of `codex exec --json`. Shape
// confirmed 2026-08-24 via two live calls (a read-only ls+greeting, and a
// workspace-write file creation to observe "file_change") - see
// stream_codex_test.go for verbatim captured fixtures. codex's stdout can
// also carry non-JSON diagnostic lines (confirmed: a stderr-ish
// apply_patch-retry ERROR line leaked into a captured run) - Parse's
// json.Unmarshal failure returns nil for those, same tolerant stance as
// the claude parser and the existing blocking parseCodexJSONL.
type codexStreamLine struct {
	Type     string     `json:"type"`
	ThreadID string     `json:"thread_id"` // "thread.started" only - codex's own session/resume id
	Item     *codexItem `json:"item"`      // "item.started" / "item.completed"
	Usage    *struct {  // "turn.completed" only
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
	// Message is a top-level "error" line's text; Error is a "turn.failed"
	// line's object with a message (L1). Raw: a shape that differs must not
	// void the rest of the line.
	Message json.RawMessage `json:"message"`
	Error   json.RawMessage `json:"error"`
}

// codexItem covers all observed item.type shapes in one struct - unused
// fields per shape are simply zero.
type codexItem struct {
	// ID correlates one item.started to its own item.completed (OA-09,
	// 2026-09-13 audit) - codex's real wire format carries this on every
	// item (confirmed live, cliexec_test.go's codexSuccessJSONL fixture:
	// "item_0", "item_2"), it was simply never decoded before this field
	// existed.
	ID   string `json:"id"`
	Type string `json:"type"` // agent_message | command_execution | file_change | mcp_tool_call | error

	// agent_message
	Text string `json:"text"`

	// command_execution
	Command          string `json:"command"`
	AggregatedOutput string `json:"aggregated_output"`
	ExitCode         *int   `json:"exit_code"`

	// file_change - Changes is already fully populated on item.started, not
	// just item.completed (confirmed live), so the tool_use event's Input
	// doesn't need to wait for completion.
	Changes []codexFileChange `json:"changes"`

	// mcp_tool_call. This item type is part of codex exec --json's documented
	// machine-readable stream. Result/error are deliberately RawMessage: MCP
	// servers may return text content, structured content, or both.
	Server    string          `json:"server"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Result    json.RawMessage `json:"result"`
	Error     json.RawMessage `json:"error"`

	// error - same field existing parseCodexJSONL already reads (Amadeus#5:
	// e.g. a hook-trust warning surfaces this way) - not observed in this
	// round's live probes, carried over from that precedent.
	Message string `json:"message"`
}

type codexFileChange struct {
	Path string `json:"path"`
	Kind string `json:"kind"` // "add" | "update" | "delete" (observed: "add")
}

// CodexStreamParser turns codex's raw --json JSONL lines into normalized
// router.StreamEvents. One parser instance per chat turn/stream - never
// share across concurrent streams (mirrors ClaudeStreamParser).
type CodexStreamParser struct {
	sessionID     string // thread_id, captured once from "thread.started"
	workDir       string
	fileSnapshots map[string]map[string]fileSnapshot
	rollout       *codexRolloutWatcher
	// usageBase turns turn.completed's thread totals into the turn's own
	// (codex_turn_usage.go). The zero value is a new thread.
	usageBase codexUsageBase
	// lastError is the last top-level error line's text: a turn.failed that
	// repeats it is the same failure.
	lastError string
}

func NewCodexStreamParser(workDirs ...string) *CodexStreamParser {
	workDir := ""
	if len(workDirs) > 0 {
		workDir = workDirs[0]
	}
	return &CodexStreamParser{workDir: workDir, fileSnapshots: make(map[string]map[string]fileSnapshot)}
}

func (p *CodexStreamParser) Parse(line string) []router.StreamEvent {
	var raw codexStreamLine
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		return nil
	}

	switch raw.Type {
	case "thread.started":
		p.sessionID = raw.ThreadID
		if p.rollout != nil {
			p.rollout.ThreadStarted(raw.ThreadID)
		}
		if raw.ThreadID != "" {
			return []router.StreamEvent{{Type: "session", CLISessionID: raw.ThreadID}}
		}
		return nil
	case "item.started":
		if raw.Item != nil && raw.Item.Type == "file_change" {
			p.fileSnapshots[raw.Item.ID] = snapshotFiles(p.workDir, codexChangedPaths(raw.Item.Changes))
		}
		return parseCodexItemStarted(raw.Item)
	case "item.completed":
		if p.rollout != nil && raw.Item != nil && raw.Item.Type == "mcp_tool_call" {
			p.rollout.MCPCallCompleted()
		}
		events := parseCodexItemCompleted(raw.Item)
		if raw.Item != nil && raw.Item.Type == "file_change" {
			if len(events) > 0 {
				events[0].FileChanges = measureFileSnapshots(p.fileSnapshots[raw.Item.ID])
			}
			delete(p.fileSnapshots, raw.Item.ID)
		}
		return events
	case "turn.completed":
		// No ContextTokens/ContextWindow here: usage is a total over the turn's calls (and, on a
		// resumed thread, the earlier turns) and the stream carries no window.
		// codexContextFiller fills them in from codex's rollout file (codex_context.go).
		e := router.StreamEvent{Type: "done", CLISessionID: p.sessionID}
		if raw.Usage != nil {
			e.InputTokens, e.OutputTokens = p.usageBase.turnTokens(raw.Usage.InputTokens, raw.Usage.OutputTokens)
		}
		return []router.StreamEvent{e}
	case "error":
		// A top-level error line (L1): the CLI's own report of a failure that
		// ends the turn (a turn.failed with the same text follows). It used to
		// be dropped, and with it the only text saying why, a usage limit
		// among them. Codex's exec --json shape as the fakes here use it; no
		// captured limit line yet.
		message := strings.TrimSpace(rawString(raw.Message))
		if message == "" {
			return nil
		}
		p.lastError = message
		return []router.StreamEvent{{Type: "error", Terminal: true, Message: message}}
	case "turn.failed":
		var failure struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw.Error, &failure)
		message := strings.TrimSpace(failure.Message)
		if message == "" || message == p.lastError {
			return nil
		}
		return []router.StreamEvent{{Type: "error", Terminal: true, Message: message}}
	default:
		// "turn.started" and anything else not part of the normalized
		// schema - silently skipped.
		return nil
	}
}

func codexChangedPaths(changes []codexFileChange) []string {
	paths := make([]string, 0, len(changes))
	for _, change := range changes {
		paths = append(paths, change.Path)
	}
	return paths
}

func parseCodexItemStarted(item *codexItem) []router.StreamEvent {
	if item == nil {
		return nil
	}
	switch item.Type {
	case "command_execution":
		input, _ := json.Marshal(map[string]string{"command": item.Command})
		return []router.StreamEvent{{Type: "tool_use", Tool: "Bash", Input: input, CallID: item.ID}}
	case "file_change":
		input, _ := json.Marshal(item.Changes)
		return []router.StreamEvent{{Type: "tool_use", Tool: "Edit", Input: input, CallID: item.ID}}
	case "mcp_tool_call":
		return []router.StreamEvent{{
			Type: "tool_use", Tool: codexMCPToolName(item), Input: item.Arguments, CallID: item.ID,
		}}
	default:
		return nil
	}
}

func parseCodexItemCompleted(item *codexItem) []router.StreamEvent {
	if item == nil {
		return nil
	}
	switch item.Type {
	case "agent_message":
		if item.Text == "" {
			return nil
		}
		return []router.StreamEvent{{Type: "text", Delta: item.Text}}
	case "reasoning":
		// Amadeus#19 Dilim 2 - only ever appears with buildStreamArgs'
		// -c model_reasoning_summary=detailed override (executor_stream.go's
		// doc); without it codex spends reasoning tokens silently. Reuses
		// the same Text field as agent_message (confirmed live 2026-08-30 -
		// codex's own wire format uses "text" for both item types, not a
		// separate "summary" field).
		if item.Text == "" {
			return nil
		}
		return []router.StreamEvent{{Type: "thinking", Delta: item.Text}}
	case "command_execution":
		isErr := item.ExitCode != nil && *item.ExitCode != 0
		return []router.StreamEvent{{Type: "tool_result", Tool: "Bash", Output: item.AggregatedOutput, IsError: isErr, CallID: item.ID}}
	case "file_change":
		return []router.StreamEvent{{Type: "tool_result", Tool: "Edit", Output: fileChangeSummary(item.Changes), CallID: item.ID}}
	case "mcp_tool_call":
		output, isError := codexMCPOutput(item)
		return []router.StreamEvent{{
			Type: "tool_result", Tool: codexMCPToolName(item), Output: output, IsError: isError, CallID: item.ID,
		}}
	case "error":
		return []router.StreamEvent{{Type: "error", Message: item.Message}}
	default:
		return nil
	}
}

func codexMCPToolName(item *codexItem) string {
	return "mcp__" + item.Server + "__" + item.Tool
}

func codexMCPOutput(item *codexItem) (string, bool) {
	if len(item.Error) > 0 && string(item.Error) != "null" {
		var message string
		if json.Unmarshal(item.Error, &message) == nil {
			return message, true
		}
		var object struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(item.Error, &object) == nil && object.Message != "" {
			return object.Message, true
		}
		return string(item.Error), true
	}
	if len(item.Result) == 0 || string(item.Result) == "null" {
		return "", false
	}
	var result struct {
		Content []codexMCPContent `json:"content"`
	}
	if json.Unmarshal(item.Result, &result) == nil {
		var parts, placeholders []string
		binary := false
		for _, content := range result.Content {
			if content.Type == "text" {
				if content.Text != "" {
					parts = append(parts, content.Text)
				}
				continue
			}
			placeholder, isBinary := content.placeholder()
			placeholders = append(placeholders, placeholder)
			binary = binary || isBinary
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n"), false
		}
		// H2.9a: a result with no text but an image, audio or a binary
		// resource must not fall through to the raw JSON below: that would
		// put the base64 into the tool_result event, the session log and the
		// chat journal. Short placeholders say what was there instead.
		if binary {
			return strings.Join(placeholders, "\n"), false
		}
	}
	return string(item.Result), false
}

// codexMCPContent is one MCP content block of a Codex mcp_tool_call result.
type codexMCPContent struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	Resource *struct {
		URI      string `json:"uri"`
		MimeType string `json:"mimeType"`
		Text     string `json:"text"`
		Blob     string `json:"blob"`
	} `json:"resource"`
}

// placeholder stands in for a non-text block in a text-only Output, and
// says whether the block carries binary (base64) data.
func (c codexMCPContent) placeholder() (string, bool) {
	switch c.Type {
	case "image":
		return "[görsel]", true
	case "audio":
		return "[ses]", true
	case "resource":
		if c.Resource != nil && c.Resource.Blob != "" {
			// The URI is left out: it may name a local path or carry
			// query parameters.
			if c.Resource.MimeType != "" {
				return "[ikili kaynak: " + c.Resource.MimeType + "]", true
			}
			return "[ikili kaynak]", true
		}
		if c.Resource != nil && c.Resource.Text != "" {
			return c.Resource.Text, false
		}
	}
	return "[" + c.Type + " içeriği]", false
}

func fileChangeSummary(changes []codexFileChange) string {
	parts := make([]string, 0, len(changes))
	for _, c := range changes {
		parts = append(parts, fmt.Sprintf("%s (%s)", c.Path, c.Kind))
	}
	return strings.Join(parts, ", ")
}
