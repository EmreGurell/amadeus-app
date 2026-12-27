package cliexec

import "testing"

// Fixtures below are verbatim (only trimmed for length) JSONL lines captured
// 2026-08-24 from two real `codex exec --json` calls (one read-only ls+
// greeting, one workspace-write file creation to observe "file_change") -
// not hand-written guesses. See stream_codex.go's package doc.
//
// fixtureCodexReasoning added 2026-08-30 (Amadeus#19 Dilim 2) from a
// separate real `codex exec --json -c model_reasoning_summary=detailed`
// call - the item.type="reasoning" shape does NOT appear at all without
// that config override (confirmed: a first capture without it showed
// reasoning_output_tokens>0 in turn.completed.usage but zero reasoning
// items), see executor_stream.go's buildStreamArgs doc for where that
// override is now always passed for codex.

const fixtureCodexThreadStarted = `{"type":"thread.started","thread_id":"01a03276-b37f-7a83-af54-7db196561411"}`

const fixtureCodexAgentMessage = `{"type":"item.completed","item":{"id":"item_4","type":"agent_message","text":"Created hello.txt containing exactly hello from codex."}}`

const fixtureCodexCommandStarted = `{"type":"item.started","item":{"id":"item_1","type":"command_execution","command":"/bin/zsh -lc \"pwd && ls\"","aggregated_output":"","exit_code":null,"status":"in_progress"}}`

const fixtureCodexCommandCompleted = `{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"/bin/zsh -lc \"pwd && ls\"","aggregated_output":"/tmp\nhello.txt\n","exit_code":0,"status":"completed"}}`

const fixtureCodexCommandFailed = `{"type":"item.completed","item":{"id":"item_9","type":"command_execution","command":"/bin/zsh -lc \"exit 1\"","aggregated_output":"","exit_code":1,"status":"completed"}}`

const fixtureCodexFileChangeStarted = `{"type":"item.started","item":{"id":"item_2","type":"file_change","changes":[{"path":"/tmp/codex-write-probe/hello.txt","kind":"add"}],"status":"in_progress"}}`

const fixtureCodexFileChangeCompleted = `{"type":"item.completed","item":{"id":"item_2","type":"file_change","changes":[{"path":"/tmp/codex-write-probe/hello.txt","kind":"add"}],"status":"completed"}}`

const fixtureCodexTurnCompleted = `{"type":"turn.completed","usage":{"input_tokens":61733,"cached_input_tokens":54272,"output_tokens":560}}`

const fixtureCodexErrorItem = `{"type":"item.completed","item":{"id":"item_5","type":"error","message":"session limit reached"}}`

const fixtureCodexReasoning = `{"type":"item.completed","item":{"id":"item_0","type":"reasoning","text":"**Explaining divisor checking method**"}}`

// MCP item fields follow Codex's documented mcpToolCall item contract. The
// exec --json transport uses the same snake_case item type as the other
// captured fixtures in this file.
const fixtureCodexMCPStarted = `{"type":"item.started","item":{"id":"item_mcp","type":"mcp_tool_call","server":"amadeus","tool":"CodeGraph","arguments":{"question":"LiveGraphSymbol"},"status":"in_progress"}}`

const fixtureCodexMCPCompleted = `{"type":"item.completed","item":{"id":"item_mcp","type":"mcp_tool_call","server":"amadeus","tool":"CodeGraph","arguments":{"question":"LiveGraphSymbol"},"result":{"content":[{"type":"text","text":"NODE LiveGraphSymbol()"}]},"error":null,"status":"completed"}}`

const fixtureCodexMCPFailed = `{"type":"item.completed","item":{"id":"item_mcp","type":"mcp_tool_call","server":"amadeus","tool":"CodeGraph","arguments":{},"result":null,"error":{"message":"graph unavailable"},"status":"failed"}}`

func TestCodexStreamParser_ThreadStartedEmitsSessionID(t *testing.T) {
	p := NewCodexStreamParser()
	events := p.Parse(fixtureCodexThreadStarted)
	if len(events) != 1 || events[0].Type != "session" || events[0].CLISessionID != p.sessionID {
		t.Fatalf("expected early session event, got %+v", events)
	}
	if p.sessionID != "01a03276-b37f-7a83-af54-7db196561411" {
		t.Errorf("expected sessionID captured, got %q", p.sessionID)
	}
}

func TestCodexStreamParser_AgentMessageIsText(t *testing.T) {
	p := NewCodexStreamParser()
	events := p.Parse(fixtureCodexAgentMessage)
	if len(events) != 1 || events[0].Type != "text" {
		t.Fatalf("unexpected events: %+v", events)
	}
}

func TestCodexStreamParser_CommandExecutionStartedIsToolUse(t *testing.T) {
	p := NewCodexStreamParser()
	events := p.Parse(fixtureCodexCommandStarted)
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if events[0].Type != "tool_use" || events[0].Tool != "Bash" {
		t.Errorf("unexpected event: %+v", events[0])
	}
	// OA-09 (2026-09-13 audit): CallID must carry the raw item's own id -
	// the only thing that lets its later tool_result be matched back to
	// THIS call rather than whichever one a consumer recorded most recently.
	if events[0].CallID != "item_1" {
		t.Errorf("CallID = %q, want %q", events[0].CallID, "item_1")
	}
}

func TestCodexStreamParser_CommandExecutionCompletedIsToolResult(t *testing.T) {
	p := NewCodexStreamParser()
	events := p.Parse(fixtureCodexCommandCompleted)
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	e := events[0]
	if e.Type != "tool_result" || e.Tool != "Bash" || e.IsError {
		t.Errorf("unexpected event: %+v", e)
	}
	if e.Output == "" {
		t.Error("expected non-empty Output")
	}
	// OA-09: the completed item's CallID must equal item.started's own
	// CallID above ("item_1" both times) - same call, same id, both ends.
	if e.CallID != "item_1" {
		t.Errorf("CallID = %q, want %q (must match the started event's CallID)", e.CallID, "item_1")
	}
}

func TestCodexStreamParser_CommandExecutionNonZeroExitIsError(t *testing.T) {
	p := NewCodexStreamParser()
	events := p.Parse(fixtureCodexCommandFailed)
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if !events[0].IsError {
		t.Error("expected IsError true for non-zero exit code")
	}
}

func TestCodexStreamParser_FileChangeStartedIsToolUse(t *testing.T) {
	p := NewCodexStreamParser()
	events := p.Parse(fixtureCodexFileChangeStarted)
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if events[0].Type != "tool_use" || events[0].Tool != "Edit" {
		t.Errorf("unexpected event: %+v", events[0])
	}
	if string(events[0].Input) == "" {
		t.Error("expected non-empty Input (the changes array)")
	}
}

func TestCodexStreamParser_FileChangeCompletedIsToolResult(t *testing.T) {
	p := NewCodexStreamParser()
	events := p.Parse(fixtureCodexFileChangeCompleted)
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	e := events[0]
	if e.Type != "tool_result" || e.Tool != "Edit" {
		t.Errorf("unexpected event: %+v", e)
	}
	if e.Output != "/tmp/codex-write-probe/hello.txt (add)" {
		t.Errorf("unexpected Output summary: %q", e.Output)
	}
}

func TestCodexStreamParser_MCPCallIsNormalized(t *testing.T) {
	p := NewCodexStreamParser()
	started := p.Parse(fixtureCodexMCPStarted)
	if len(started) != 1 || started[0].Type != "tool_use" || started[0].Tool != "mcp__amadeus__CodeGraph" {
		t.Fatalf("started = %+v", started)
	}
	if string(started[0].Input) != `{"question":"LiveGraphSymbol"}` {
		t.Fatalf("input = %s", started[0].Input)
	}
	completed := p.Parse(fixtureCodexMCPCompleted)
	if len(completed) != 1 || completed[0].Type != "tool_result" || completed[0].IsError || completed[0].Output != "NODE LiveGraphSymbol()" {
		t.Fatalf("completed = %+v", completed)
	}
	// OA-09 (2026-09-13 audit): the live incident this closes was exactly an
	// MCP tool call (Penpot) whose result got cross-wired onto a concurrent
	// Bash call - started/completed CallID must agree for this exact item
	// type.
	if started[0].CallID != "item_mcp" || completed[0].CallID != "item_mcp" {
		t.Fatalf("CallID: started=%q completed=%q, want both %q", started[0].CallID, completed[0].CallID, "item_mcp")
	}
}

func TestCodexStreamParser_MCPFailureIsNormalized(t *testing.T) {
	events := NewCodexStreamParser().Parse(fixtureCodexMCPFailed)
	if len(events) != 1 || !events[0].IsError || events[0].Output != "graph unavailable" {
		t.Fatalf("events = %+v", events)
	}
}

func TestCodexStreamParser_TurnCompletedIsDoneWithSessionID(t *testing.T) {
	p := NewCodexStreamParser()
	p.Parse(fixtureCodexThreadStarted)
	events := p.Parse(fixtureCodexTurnCompleted)
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	e := events[0]
	if e.Type != "done" || e.CLISessionID != "01a03276-b37f-7a83-af54-7db196561411" {
		t.Errorf("unexpected event: %+v", e)
	}
	if e.InputTokens != 61733 || e.OutputTokens != 560 {
		t.Errorf("unexpected token usage: input=%d output=%d", e.InputTokens, e.OutputTokens)
	}
}

func TestCodexStreamParser_ErrorItemIsError(t *testing.T) {
	p := NewCodexStreamParser()
	events := p.Parse(fixtureCodexErrorItem)
	if len(events) != 1 || events[0].Type != "error" || events[0].Terminal || events[0].Message != "session limit reached" {
		t.Errorf("unexpected events: %+v", events)
	}
}

func TestCodexStreamParser_ReasoningItemIsThinking(t *testing.T) {
	p := NewCodexStreamParser()
	events := p.Parse(fixtureCodexReasoning)
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	e := events[0]
	if e.Type != "thinking" || e.Delta != "**Explaining divisor checking method**" {
		t.Errorf("unexpected event: %+v", e)
	}
}

func TestCodexStreamParser_ReasoningItemWithEmptyTextYieldsNoEvent(t *testing.T) {
	// Mirrors agent_message's own empty-text guard - a reasoning item can
	// in principle complete with no summary text.
	p := NewCodexStreamParser()
	events := p.Parse(`{"type":"item.completed","item":{"id":"item_0","type":"reasoning","text":""}}`)
	if events != nil {
		t.Errorf("expected no event for empty reasoning text, got %+v", events)
	}
}

func TestCodexStreamParser_NonJSONDiagnosticLineIgnored(t *testing.T) {
	// Confirmed live: a stderr-ish "ERROR codex_core::tools::router: ..."
	// line can leak onto the same stream as the JSONL events.
	p := NewCodexStreamParser()
	line := `2026-08-24T06:30:49.465965Z ERROR codex_core::tools::router: error=apply_patch verification failed`
	events := p.Parse(line)
	if events != nil {
		t.Errorf("expected nil for non-JSON diagnostic line, got %+v", events)
	}
}

func TestCodexStreamParser_TurnStartedIgnored(t *testing.T) {
	p := NewCodexStreamParser()
	events := p.Parse(`{"type":"turn.started"}`)
	if events != nil {
		t.Errorf("expected nil for turn.started, got %+v", events)
	}
}
