package cliexec

import (
	"encoding/json"
	"strings"

	"amadeus/internal/router"
)

// claudeStreamLine is one raw JSONL line of `claude -p --output-format
// stream-json`. Shape confirmed 2026-08-24 via a live call (see
// stream_claude_test.go for verbatim captured fixtures) - claude's stdout
// also carries "system" and "stream_event" (raw Anthropic API deltas, only
// present with --include-partial-messages, which the gateway doesn't pass)
// lines this type ignores by design, not by accident.
type claudeStreamLine struct {
	RateLimitInfo json.RawMessage      `json:"rate_limit_info"`
	Error         string               `json:"error"`
	Subtype       string               `json:"subtype"`
	Type          string               `json:"type"`
	SessionID     string               `json:"session_id"`
	Message       *claudeStreamMessage `json:"message"`
	// result-envelope fields (raw.Type == "result")
	Result                 string   `json:"result"`
	IsError                bool     `json:"is_error"`
	TotalCostUSD           *float64 `json:"total_cost_usd"`
	FastModeState          string   `json:"fast_mode_state"`
	FastModeDisabledReason string   `json:"fast_mode_disabled_reason"`
	Usage                  *struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
		// CacheCreationInputTokens (H7.1d-1): the result's cache writes,
		// carried on done beside input and output, never added to them; a
		// chat's goal counts them. Cache reads are not read here.
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	} `json:"usage"`
	// ModelUsage is keyed by model name; only contextWindow is read here.
	// Like total_cost_usd it is a session total: a resumed process carries
	// the earlier turns' usage forward (claudeTurnCost).
	ModelUsage map[string]struct {
		ContextWindow int `json:"contextWindow"`
	} `json:"modelUsage"`
	// ModelUsageSinceLastResult is this result's own share of modelUsage,
	// keyed the same way; absent from CLIs that predate it.
	ModelUsageSinceLastResult map[string]claudeTurnModelUsage `json:"model_usage_since_last_result"`
	// ParentToolUseID is set on messages a subagent (Task tool) produced
	// inside this turn; their usage describes the subagent's own context.
	ParentToolUseID string `json:"parent_tool_use_id"`
	// CompactMetadata rides on system/compact_boundary. Field names are the
	// stream's snake_case ones from a live capture (claude 2.1.308; the
	// on-disk transcript spells them camelCase instead).
	CompactMetadata *struct {
		Trigger    string `json:"trigger"`
		PreTokens  int    `json:"pre_tokens"`
		PostTokens int    `json:"post_tokens"`
	} `json:"compact_metadata"`
	// IsReplay marks a user line the CLI echoes back from earlier input, not
	// a new message. (isSynthetic lines - e.g. the compaction summary - carry
	// text blocks only, which parseUser never turns into events anyway.)
	IsReplay bool `json:"isReplay"`
	// Status rides on system/status: "compacting" while a compaction runs,
	// null when it ends. Raw for the same reason as Response.
	Status json.RawMessage `json:"status"`
	// Response is a control_response's body, answering a control_request the
	// gateway wrote to the CLI's stdin. Raw so that an unrelated line using
	// the same key in another shape cannot fail the whole line's decode.
	Response json.RawMessage `json:"response"`
	// Fields that tell which stdin user messages the CLI has started on
	// (H2.8b, seen live on claude 2.1.325 with --replay-user-messages): a
	// replayed user line carries the uuid the gateway gave the message, a
	// command_lifecycle line names it in command_uuid with state "started",
	// and a result lists the messages it answered in user_message_uuids. Raw
	// for the same reason as Response; uuid is on almost every line and is
	// only read from replayed user lines.
	UUID             json.RawMessage `json:"uuid"`
	CommandUUID      json.RawMessage `json:"command_uuid"`
	State            json.RawMessage `json:"state"`
	UserMessageUUIDs json.RawMessage `json:"user_message_uuids"`
}

type claudeControlResponse struct {
	Subtype   string          `json:"subtype"`
	RequestID string          `json:"request_id"`
	Response  json.RawMessage `json:"response"`
	Error     string          `json:"error"`
}

type claudeStreamMessage struct {
	Role    string                     `json:"role"`
	Model   string                     `json:"model"`
	Content []claudeStreamContentBlock `json:"content"`
	Usage   *claudeMessageUsage        `json:"usage"`
}

// claudeMessageUsage is the Anthropic API usage of one model call. The three
// input fields are disjoint (input_tokens excludes cached input), so their sum
// is the size of the prompt that call actually sent.
type claudeMessageUsage struct {
	InputTokens              int `json:"input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
}

// claudeStreamContentBlock covers all four block shapes claude emits
// ("text", "thinking", "tool_use" on assistant messages; "tool_result" on
// user messages) in one struct - unused fields per shape are simply zero.
type claudeStreamContentBlock struct {
	Type string `json:"type"`

	// text block
	Text string `json:"text"`

	// thinking block (Amadeus#19 Dilim 2) - extended reasoning content.
	// Anthropic's own field name for it is "thinking", not "text" - a
	// separate field, not reusing Text, so a block that somehow carries
	// both never gets one silently overwritten by the other.
	Thinking string `json:"thinking"`

	// tool_use block
	Name  string          `json:"name"`
	ID    string          `json:"id"`
	Input json.RawMessage `json:"input"`

	// tool_result block - Content is a JSON string OR an array of
	// {"type":"text","text":...} blocks depending on the tool (confirmed:
	// Bash's tool_result.content was a plain string in the live capture) -
	// json.RawMessage lets toolResultText try both shapes.
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// ClaudeStreamParser turns claude's raw stream-json JSONL lines into
// router.StreamEvents. Stateful: a tool_result block only carries a
// tool_use_id, not the tool's name, so the parser remembers id->name from
// that stream's own earlier tool_use blocks. One parser instance per chat
// turn/stream - never share across concurrent streams.
type ClaudeStreamParser struct {
	OnRateLimit func(json.RawMessage)
	// OnControlResponse receives control_response lines (answers to requests
	// the gateway wrote to stdin). They never become stream events.
	OnControlResponse func(claudeControlResponse)
	// OnResult runs for every line whose type is "result", before it is
	// turned into events and even when the rest of it cannot be decoded.
	OnResult func()
	// OnInputProcessed receives the uuid of every stdin user message the CLI
	// reports it has started on (a replayed user line, a command_lifecycle
	// "started", a result's user_message_uuids), before that line's events.
	// The same uuid may come more than once, and uuids the gateway did not
	// give (the CLI's own) come too. Never an event.
	OnInputProcessed func(uuid string)
	// resumed: the process continues an earlier CLI session (--resume), so
	// total_cost_usd includes turns other processes already reported.
	resumed       bool
	authFailed    bool
	toolNames     map[string]string // tool_use id -> tool name
	workDir       string
	fileSnapshots map[string]map[string]fileSnapshot
	// Last top-level assistant call of the turn, for done's context fields.
	lastContextTokens int
	lastModel         string
	// forkAnchor is the uuid of the last top-level assistant line since the
	// previous result: the point a branch of this turn starts from (done's
	// ForkAnchor). Reset at every result, so a second CLI turn in the same
	// process (H2.8b) never reports the first one's point.
	forkAnchor string
	// sessionID is the last session event sent: a process that runs a second
	// CLI turn (a message written while the first was ending, H2.8b) inits
	// again with the same id, which is not news.
	sessionID string
	// results counts the result lines turned into done in this process, and
	// lastTotal is the latest total_cost_usd among them: a second result's
	// total also holds the first one's cost.
	results   int
	lastTotal *float64
	// limitSeen: an assistant line of this turn was typed a usage limit;
	// the turn's failed result carries that on (LimitSignal).
	limitSeen bool
}

func NewClaudeStreamParser(workDirs ...string) *ClaudeStreamParser {
	workDir := ""
	if len(workDirs) > 0 {
		workDir = workDirs[0]
	}
	return &ClaudeStreamParser{toolNames: map[string]string{}, workDir: workDir, fileSnapshots: make(map[string]map[string]fileSnapshot)}
}

// Parse turns one raw JSONL line into zero or more normalized events - an
// assistant message with multiple content blocks (e.g. text then tool_use
// in the same turn) produces multiple events from one line. Malformed or
// irrelevant lines return nil: the caller's line scanner should skip them,
// not fail the whole stream (same tolerant-scanning stance as the existing
// blocking parseClaudeJSON).
func (p *ClaudeStreamParser) Parse(line string) []router.StreamEvent {
	var raw claudeStreamLine
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		// A line whose shape changed may still be the turn's result: the
		// type alone is enough to know the turn is over (OnResult).
		// A replayed user line whose content is a plain string (how the CLI
		// echoes a string prompt) does not fit claudeStreamMessage either, and
		// still tells which input the CLI started on.
		var head struct {
			Type             string          `json:"type"`
			IsReplay         bool            `json:"isReplay"`
			UUID             json.RawMessage `json:"uuid"`
			CommandUUID      json.RawMessage `json:"command_uuid"`
			State            json.RawMessage `json:"state"`
			UserMessageUUIDs json.RawMessage `json:"user_message_uuids"`
		}
		if json.Unmarshal([]byte(line), &head) == nil {
			p.reportProcessed(claudeStreamLine{Type: head.Type, IsReplay: head.IsReplay, UUID: head.UUID,
				CommandUUID: head.CommandUUID, State: head.State, UserMessageUUIDs: head.UserMessageUUIDs})
			if head.Type == "result" && p.OnResult != nil {
				p.OnResult()
			}
		}
		return nil
	}
	p.reportProcessed(raw)
	if raw.Type == "result" && p.OnResult != nil {
		p.OnResult()
	}

	if p.authFailed {
		return nil
	}
	if raw.Error == "authentication_failed" {
		// Use the provider's typed signal; text alone cannot identify an auth failure.
		p.authFailed = true
		return []router.StreamEvent{{Type: "error", Terminal: true, Code: "authentication_failed", Message: "Authentication failed"}}
	}
	if raw.Type == "assistant" && raw.Error != "" {
		// Any other typed error on an assistant line (L1): the line is the
		// CLI's own error report shown as a reply, not the model's output, so
		// its text is what the limit detector reads. "rate_limit" is the
		// CLI's type for a usage limit (the Agent SDK's assistant message
		// error values; not yet seen in a captured stream here).
		events := p.parseAssistant(raw)
		limit := raw.Error == "rate_limit"
		if limit {
			p.limitSeen = true
		}
		for i := range events {
			if events[i].Type == "text" {
				events[i].CLIError, events[i].LimitSignal = true, limit
			}
		}
		return events
	}

	switch raw.Type {
	case "rate_limit_event":
		if p.OnRateLimit != nil && len(raw.RateLimitInfo) > 0 && string(raw.RateLimitInfo) != "null" {
			p.OnRateLimit(raw.RateLimitInfo)
		}
		return nil
	case "system":
		if raw.Subtype == "init" && raw.SessionID != "" {
			if raw.SessionID == p.sessionID {
				return nil
			}
			p.sessionID = raw.SessionID
			return []router.StreamEvent{{Type: "session", CLISessionID: raw.SessionID}}
		}
		if raw.Subtype == "compact_boundary" {
			return p.parseCompactBoundary(raw)
		}
		if raw.Subtype == "status" && string(raw.Status) == `"compacting"` && raw.ParentToolUseID == "" {
			return []router.StreamEvent{{Type: "compacting"}}
		}
		return nil
	case "control_response":
		var response claudeControlResponse
		if p.OnControlResponse != nil && json.Unmarshal(raw.Response, &response) == nil {
			p.OnControlResponse(response)
		}
		return nil
	case "assistant":
		return p.parseAssistant(raw)
	case "user":
		return p.parseUser(raw)
	case "result":
		return p.parseResult(raw)
	default:
		return nil
	}
}

// reportProcessed passes on what a line says about stdin user messages the CLI
// has started on (OnInputProcessed).
func (p *ClaudeStreamParser) reportProcessed(raw claudeStreamLine) {
	if p.OnInputProcessed == nil {
		return
	}
	switch raw.Type {
	case "user":
		if raw.IsReplay {
			if id := rawString(raw.UUID); id != "" {
				p.OnInputProcessed(id)
			}
		}
	case "command_lifecycle":
		if rawString(raw.State) == "started" {
			if id := rawString(raw.CommandUUID); id != "" {
				p.OnInputProcessed(id)
			}
		}
	case "result":
		var ids []string
		if json.Unmarshal(raw.UserMessageUUIDs, &ids) == nil {
			for _, id := range ids {
				if id != "" {
					p.OnInputProcessed(id)
				}
			}
		}
	}
}

func rawString(raw json.RawMessage) string {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

func (p *ClaudeStreamParser) parseAssistant(raw claudeStreamLine) []router.StreamEvent {
	if raw.Message == nil {
		return nil
	}
	if u := raw.Message.Usage; u != nil && raw.ParentToolUseID == "" {
		// Overwrite, never add: result.usage already sums the turn's calls,
		// but fullness is what the latest call sent.
		p.lastContextTokens = u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
		p.lastModel = raw.Message.Model
	}
	if raw.ParentToolUseID == "" {
		// A turn with thinking, text and tool calls streams one assistant line
		// per block, each with its own uuid; the last one ends the turn's
		// context (seen live on 2.1.325: a branch at the text line after a
		// thinking line, and at the reply after a tool result, both held the
		// whole turn). A subagent's lines are in its own context, not the chat's.
		if id := rawString(raw.UUID); id != "" {
			p.forkAnchor = id
		}
	}
	var events []router.StreamEvent
	for _, block := range raw.Message.Content {
		switch block.Type {
		case "text":
			if block.Text != "" {
				events = append(events, router.StreamEvent{Type: "text", Delta: block.Text})
			}
		case "thinking":
			if block.Thinking != "" {
				events = append(events, router.StreamEvent{Type: "thinking", Delta: block.Thinking})
			}
		case "tool_use":
			p.toolNames[block.ID] = block.Name
			if isClaudeFileChangeTool(block.Name) {
				p.fileSnapshots[block.ID] = snapshotFiles(p.workDir, []string{claudeFilePath(block.Input)})
			}
			events = append(events, router.StreamEvent{Type: "tool_use", Tool: block.Name, Input: block.Input, CallID: block.ID})
		}
	}
	return events
}

// parseCompactBoundary reports that the main conversation's context was
// compacted. A subagent's own compaction is not the chat's and is dropped.
// The pre-compaction fullness is no longer true, so done falls back to the
// post size (or to nothing) unless a later model call reports a fresh one.
func (p *ClaudeStreamParser) parseCompactBoundary(raw claudeStreamLine) []router.StreamEvent {
	if raw.ParentToolUseID != "" {
		return nil
	}
	e := router.StreamEvent{Type: "compact"}
	if m := raw.CompactMetadata; m != nil {
		if m.Trigger == "manual" || m.Trigger == "auto" {
			e.CompactTrigger = m.Trigger
		}
		e.PreTokens, e.PostTokens = max(m.PreTokens, 0), max(m.PostTokens, 0)
	}
	p.lastContextTokens = e.PostTokens
	return []router.StreamEvent{e}
}

func (p *ClaudeStreamParser) parseUser(raw claudeStreamLine) []router.StreamEvent {
	if raw.Message == nil || raw.IsReplay {
		// A replayed line repeats input the stream already handled; parsing
		// its tool_result blocks again would answer the same call twice.
		return nil
	}
	var events []router.StreamEvent
	for _, block := range raw.Message.Content {
		if block.Type != "tool_result" {
			continue
		}
		result := router.StreamEvent{
			Type:    "tool_result",
			Tool:    p.toolNames[block.ToolUseID],
			Output:  toolResultText(block.Content),
			IsError: block.IsError,
			CallID:  block.ToolUseID,
		}
		if isClaudeFileChangeTool(result.Tool) {
			if !block.IsError {
				result.FileChanges = measureFileSnapshots(p.fileSnapshots[block.ToolUseID])
			}
			delete(p.fileSnapshots, block.ToolUseID)
		}
		events = append(events, result)
	}
	return events
}

func isClaudeFileChangeTool(name string) bool {
	return name == "Write" || name == "Edit"
}

func claudeFilePath(input json.RawMessage) string {
	var fields struct {
		FilePath string `json:"file_path"`
		Path     string `json:"path"`
	}
	if json.Unmarshal(input, &fields) != nil {
		return ""
	}
	if fields.FilePath != "" {
		return fields.FilePath
	}
	return fields.Path
}

func (p *ClaudeStreamParser) parseResult(raw claudeStreamLine) []router.StreamEvent {
	anchor := p.forkAnchor
	p.forkAnchor = ""
	if raw.IsError {
		limit := p.limitSeen
		p.limitSeen = false
		return []router.StreamEvent{{Type: "error", Terminal: true, Message: raw.Result, LimitSignal: limit}}
	}
	p.limitSeen = false
	cost := claudeTurnCost(raw.TotalCostUSD, raw.ModelUsageSinceLastResult, p.resumed)
	if p.results > 0 && raw.ModelUsageSinceLastResult == nil && !p.resumed {
		// A later result of the same fresh process: its total holds the
		// earlier results too, so only the difference is this result's.
		cost = nil
		if raw.TotalCostUSD != nil && p.lastTotal != nil && *raw.TotalCostUSD >= *p.lastTotal {
			delta := *raw.TotalCostUSD - *p.lastTotal
			cost = &delta
		}
	}
	p.results++
	if raw.TotalCostUSD != nil {
		total := *raw.TotalCostUSD
		p.lastTotal = &total
	}
	e := router.StreamEvent{
		Type:                   "done",
		CLISessionID:           raw.SessionID,
		ForkAnchor:             anchor,
		CostUSD:                cost,
		FastModeState:          raw.FastModeState,
		FastModeDisabledReason: raw.FastModeDisabledReason,
	}
	if raw.Usage != nil {
		e.InputTokens = raw.Usage.InputTokens
		e.OutputTokens = raw.Usage.OutputTokens
		e.CacheCreationInputTokens = raw.Usage.CacheCreationInputTokens
	}
	if window := p.contextWindow(raw); window > 0 && p.lastContextTokens > 0 {
		e.ContextTokens, e.ContextWindow = p.lastContextTokens, window
	}
	return []router.StreamEvent{e}
}

// claudeTurnModelUsage is one model's entry in model_usage_since_last_result.
type claudeTurnModelUsage struct {
	CostUSD *float64 `json:"costUSD"`
}

// claudeTurnCost is the cost of this result alone. total_cost_usd is the CLI
// session's running total: a --resume process restores the earlier turns'
// cost from the session transcript (its cost-state records) and adds to it
// (confirmed live, claude 2.1.317: 0.00151 -> 0.00244 -> 0.00262 over three
// one-line turns, also with another session run in between). The CLI reports
// the turn's own share per model in model_usage_since_last_result, which is
// what a turn costs. Without that field only a fresh session's total is the
// turn's; a resumed one's is left unknown (nil) rather than summed again into
// receipts and room budgets. An empty map is a turn without a model call
// (e.g. a refused slash command, num_turns 0): it costs nothing. The field
// counts every model call since the last result, so a compaction's summary
// call should appear in it (not yet confirmed live for /compact).
func claudeTurnCost(total *float64, sinceLast map[string]claudeTurnModelUsage, resumed bool) *float64 {
	if sinceLast != nil {
		cost := 0.0
		for _, usage := range sinceLast {
			if usage.CostUSD != nil {
				cost += *usage.CostUSD
			}
		}
		return &cost
	}
	if resumed {
		return nil
	}
	return total
}

// contextWindow finds the window of the last assistant call's model in
// result.modelUsage. modelUsage also lists side models the CLI used on its own
// (e.g. a small model for titles), so with several entries only the matching
// model counts; a lone entry is the only model the turn used. Unknown means 0.
func (p *ClaudeStreamParser) contextWindow(raw claudeStreamLine) int {
	if mu, ok := raw.ModelUsage[p.lastModel]; ok && p.lastModel != "" {
		return mu.ContextWindow
	}
	if len(raw.ModelUsage) == 1 {
		for _, mu := range raw.ModelUsage {
			return mu.ContextWindow
		}
	}
	return 0
}

// toolResultText normalizes tool_result's Content field - a plain JSON
// string for most tools (confirmed live for Bash), or an array of
// {"type":"text","text":...} blocks for others. Unrecognized shapes yield "".
// Image blocks are skipped, and so is the text block the CLI adds after
// each MCP image to name the file it saved it to; any other image reference
// has its absolute path masked (stream_image_path.go).
func toolResultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return maskImagePaths(s)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err == nil {
		var parts []string
		for _, b := range blocks {
			if b.Type == "text" && !isClaudeImageSourceBlock(b.Text) {
				parts = append(parts, maskImagePaths(b.Text))
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}
