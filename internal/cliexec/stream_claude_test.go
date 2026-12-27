package cliexec

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"amadeus/internal/router"
)

// Fixtures below are verbatim (only trimmed for length) JSONL lines captured
// 2026-08-24 from a real `claude -p "..." --output-format stream-json
// --include-partial-messages --verbose` call - not hand-written guesses.
// See stream_claude.go's package doc for the capture context.

const fixtureAssistantText = `{"type":"assistant","message":{"model":"claude-sonnet-5","id":"msg_011CeM69D45JwC4cGHdfeG8T","type":"message","role":"assistant","content":[{"type":"text","text":"merhaba"}],"stop_reason":null},"session_id":"a5c76951-7059-48ae-9428-952d8faf9565"}`

// fixtureAssistantThinkingEmpty captured 2026-08-30 (Amadeus#19 Dilim 2) via
// two separate real `claude -p --output-format stream-json --verbose` calls
// (default effort, and --effort high) with prompts specifically designed to
// elicit visible reasoning ("düşün adım adım", "derinlemesine düşün"). Both
// times the block type was genuinely "thinking" with a real cryptographic
// signature, but the "thinking" text field itself came back EMPTY - this
// looks like a deliberate Claude Code CLI choice (unlike codex, no flag
// found that changes it, see stream_codex.go's parseCodexItemCompleted for
// the contrast). Kept as a real fixture, not a hand-written guess, because
// it's the actual observed shape: parseAssistant's empty-string guard on
// "thinking" exists BECAUSE of this, not defensively.
const fixtureAssistantThinkingEmpty = `{"type":"assistant","message":{"model":"claude-sonnet-5","id":"msg_011CeZiQhy2hRJk1rYs2u2na","type":"message","role":"assistant","content":[{"type":"thinking","thinking":"","signature":"EvoCCqgBCBEYAipAczCy+skP9qKN2MlWEi6dL9Uh..."}],"stop_reason":null},"session_id":"138b8b86-ab91-4e81-8790-f6fe2963f60f"}`

// fixtureAssistantThinkingWithText is hand-written (NOT live-captured - real
// calls only ever produced empty thinking text, see above) to exercise the
// non-empty path per Anthropic's documented block shape. If Claude Code CLI
// ever starts populating this field for real, this fixture's shape should
// already match - re-verify against a live capture if that day comes.
const fixtureAssistantThinkingWithText = `{"type":"assistant","message":{"model":"claude-sonnet-5","id":"msg_hand","type":"message","role":"assistant","content":[{"type":"thinking","thinking":"29'un asal olup olmadığını kontrol ediyorum.","signature":"sig_hand"}],"stop_reason":null},"session_id":"s1"}`

const fixtureAssistantToolUse = `{"type":"assistant","message":{"model":"claude-sonnet-5","id":"msg_011CeM694GjRYa7DojhdAFAx","type":"message","role":"assistant","content":[{"type":"tool_use","id":"toolu_01SHe5WQhPJ1x9SdcXwfoXCf","name":"Bash","input":{"command":"ls -la","description":"List files in current directory"}}],"stop_reason":null},"session_id":"a5c76951-7059-48ae-9428-952d8faf9565"}`

const fixtureUserToolResult = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_01SHe5WQhPJ1x9SdcXwfoXCf","type":"tool_result","content":"total 8\ndrwxr-xr-x 2 pilot wheel 64 file.txt","is_error":false}]},"session_id":"a5c76951-7059-48ae-9428-952d8faf9565"}`

const fixtureUserToolResultError = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_missing","type":"tool_result","content":"command not found","is_error":true}]},"session_id":"a5c76951-7059-48ae-9428-952d8faf9565"}`

const fixtureResultSuccess = `{"is_error":false,"duration_api_ms":3757,"num_turns":2,"stop_reason":"end_turn","session_id":"a5c76951-7059-48ae-9428-952d8faf9565","total_cost_usd":0.10097800000000001,"usage":{"input_tokens":4,"output_tokens":112},"subtype":"success","result":"merhaba","type":"result"}`

const fixtureResultError = `{"is_error":true,"session_id":"a5c76951-7059-48ae-9428-952d8faf9565","subtype":"error","result":"session limit reached","type":"result"}`

func TestClaudeStreamParser_Text(t *testing.T) {
	p := NewClaudeStreamParser()
	events := p.Parse(fixtureAssistantText)
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if events[0].Type != "text" || events[0].Delta != "merhaba" {
		t.Errorf("unexpected event: %+v", events[0])
	}
}

func TestClaudeStreamParser_ThinkingWithEmptyTextYieldsNoEvent(t *testing.T) {
	// The real-world case (see fixtureAssistantThinkingEmpty's doc) - every
	// live capture came back with an empty thinking field.
	p := NewClaudeStreamParser()
	events := p.Parse(fixtureAssistantThinkingEmpty)
	if events != nil {
		t.Errorf("expected no event for empty thinking text, got %+v", events)
	}
}

func TestClaudeStreamParser_ThinkingWithTextIsThinkingEvent(t *testing.T) {
	// Hand-written fixture (see its doc) - exercises the non-empty path in
	// case Claude Code CLI ever populates it for real.
	p := NewClaudeStreamParser()
	events := p.Parse(fixtureAssistantThinkingWithText)
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	e := events[0]
	if e.Type != "thinking" || e.Delta != "29'un asal olup olmadığını kontrol ediyorum." {
		t.Errorf("unexpected event: %+v", e)
	}
}

func TestClaudeStreamParser_ToolUse(t *testing.T) {
	p := NewClaudeStreamParser()
	events := p.Parse(fixtureAssistantToolUse)
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if events[0].Type != "tool_use" || events[0].Tool != "Bash" {
		t.Errorf("unexpected event: %+v", events[0])
	}
	if string(events[0].Input) == "" {
		t.Error("expected non-empty Input")
	}
	// OA-09 (2026-09-13 audit): CallID must carry the raw tool_use block's own
	// id, the only thing that lets a later tool_result be matched back to
	// THIS call rather than whichever one a consumer recorded most recently.
	if want := "toolu_01SHe5WQhPJ1x9SdcXwfoXCf"; events[0].CallID != want {
		t.Errorf("CallID = %q, want %q", events[0].CallID, want)
	}
}

func TestClaudeStreamParser_ToolResultResolvesToolName(t *testing.T) {
	p := NewClaudeStreamParser()
	p.Parse(fixtureAssistantToolUse) // registers toolu_01SHe5WQhPJ1x9SdcXwfoXCf -> "Bash"

	events := p.Parse(fixtureUserToolResult)
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if events[0].Type != "tool_result" || events[0].Tool != "Bash" {
		t.Errorf("expected tool_result resolved to Bash, got %+v", events[0])
	}
	if events[0].Output == "" {
		t.Error("expected non-empty Output")
	}
	if events[0].IsError {
		t.Error("expected IsError false")
	}
	// OA-09: the tool_result's CallID (from tool_use_id) must equal the
	// tool_use event's own CallID above - same call, same id, both ends.
	if want := "toolu_01SHe5WQhPJ1x9SdcXwfoXCf"; events[0].CallID != want {
		t.Errorf("CallID = %q, want %q (must match the tool_use event's CallID)", events[0].CallID, want)
	}
}

func TestClaudeStreamParser_ToolResultUnknownToolIsEmptyName(t *testing.T) {
	// A tool_result whose tool_use_id was never seen (e.g. parser started
	// mid-stream) resolves to an empty tool name rather than panicking or
	// erroring - degraded but safe.
	p := NewClaudeStreamParser()
	events := p.Parse(fixtureUserToolResultError)
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if events[0].Tool != "" {
		t.Errorf("expected empty tool name for unresolved id, got %q", events[0].Tool)
	}
	if !events[0].IsError {
		t.Error("expected IsError true")
	}
}

func TestClaudeStreamParser_ResultSuccessIsDone(t *testing.T) {
	p := NewClaudeStreamParser()
	events := p.Parse(fixtureResultSuccess)
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	e := events[0]
	if e.Type != "done" {
		t.Fatalf("expected type done, got %q", e.Type)
	}
	if e.CLISessionID != "a5c76951-7059-48ae-9428-952d8faf9565" {
		t.Errorf("unexpected CLISessionID: %q", e.CLISessionID)
	}
	if e.CostUSD == nil || *e.CostUSD != 0.10097800000000001 {
		t.Errorf("unexpected CostUSD: %v", e.CostUSD)
	}
	if e.InputTokens != 4 || e.OutputTokens != 112 {
		t.Errorf("unexpected token usage: input=%d output=%d", e.InputTokens, e.OutputTokens)
	}
}

// H7.1d-1: the result's cache writes ride on done beside input and output
// (a goal counts them); cache reads do not, and input and output are what
// they were (receipts, cost and the context gauge read those).
func TestClaudeStreamParser_DoneCarriesTheCacheWrites(t *testing.T) {
	line := `{"type":"result","is_error":false,"session_id":"s1","result":"ok","total_cost_usd":0.01,` +
		`"usage":{"input_tokens":4,"output_tokens":112,"cache_creation_input_tokens":900,"cache_read_input_tokens":12000}}`
	events := NewClaudeStreamParser().Parse(line)
	if len(events) != 1 || events[0].Type != "done" {
		t.Fatalf("events = %+v, want one done event", events)
	}
	e := events[0]
	if e.InputTokens != 4 || e.OutputTokens != 112 || e.CacheCreationInputTokens != 900 || e.CacheReadInputTokens != 0 {
		t.Fatalf("usage input=%d output=%d cache write=%d cache read=%d", e.InputTokens, e.OutputTokens, e.CacheCreationInputTokens, e.CacheReadInputTokens)
	}
	// A result without the field: no cache writes, nothing else changes.
	if e := NewClaudeStreamParser().Parse(fixtureResultSuccess)[0]; e.CacheCreationInputTokens != 0 || e.InputTokens != 4 {
		t.Fatalf("without the field: %+v", e)
	}
}

func TestClaudeStreamParser_ResultCarriesFastModeStatus(t *testing.T) {
	line := `{"type":"result","is_error":false,"session_id":"s-fast","result":"done","fast_mode_state":"off","fast_mode_disabled_reason":"extra_usage_disabled"}`
	events := NewClaudeStreamParser().Parse(line)
	if len(events) != 1 || events[0].Type != "done" {
		t.Fatalf("events = %+v, want one done event", events)
	}
	if events[0].FastModeState != "off" || events[0].FastModeDisabledReason != "extra_usage_disabled" {
		t.Fatalf("fast status = %q (%q)", events[0].FastModeState, events[0].FastModeDisabledReason)
	}
}

func TestClaudeStreamParser_ResultErrorIsError(t *testing.T) {
	p := NewClaudeStreamParser()
	events := p.Parse(fixtureResultError)
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	if events[0].Type != "error" || !events[0].Terminal || events[0].Message != "session limit reached" {
		t.Errorf("unexpected event: %+v", events[0])
	}
}

func TestClaudeStreamParser_UnknownLineTypeIgnored(t *testing.T) {
	p := NewClaudeStreamParser()
	events := p.Parse(`{"type":"system","subtype":"init"}`)
	if events != nil {
		t.Errorf("expected nil for unrecognized line type, got %+v", events)
	}
}

func TestClaudeStreamParser_MalformedLineIgnored(t *testing.T) {
	p := NewClaudeStreamParser()
	events := p.Parse(`not json at all`)
	if events != nil {
		t.Errorf("expected nil for malformed line, got %+v", events)
	}
}

func TestClaudeStreamParser_MultipleContentBlocksInOneLine(t *testing.T) {
	// A single assistant line can carry both a text block and a tool_use
	// block in the same turn - both must surface as separate events.
	line := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"checking now"},{"type":"tool_use","id":"toolu_x","name":"Read","input":{"file_path":"/tmp/x"}}]},"session_id":"s1"}`
	p := NewClaudeStreamParser()
	events := p.Parse(line)
	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %d: %+v", len(events), events)
	}
	if events[0].Type != "text" || events[1].Type != "tool_use" {
		t.Errorf("unexpected event order/types: %+v", events)
	}
}

// Context-usage fixtures (D2). The assistant message.usage key names and order
// are copied from a real Claude Code transcript (the same Anthropic message
// object stream-json emits); the token numbers are made up. result.modelUsage
// and its camelCase contextWindow key come from the Agent SDK's result type
// and the CLI binary, NOT from a live stream-json capture - re-verify against
// one when a turn is next captured.
func claudeAssistantWithUsage(model string, input, cacheCreate, cacheRead int, parent string) string {
	parentField := `"parent_tool_use_id":null`
	if parent != "" {
		parentField = fmt.Sprintf(`"parent_tool_use_id":%q`, parent)
	}
	return fmt.Sprintf(`{"type":"assistant","message":{"model":%q,"id":"msg_ctx","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":null,"usage":{"input_tokens":%d,"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d,"output_tokens":20}},%s,"session_id":"s-ctx"}`, model, input, cacheCreate, cacheRead, parentField)
}

func claudeAssistantNoCacheUsage(model string, input int) string {
	return fmt.Sprintf(`{"type":"assistant","message":{"model":%q,"id":"msg_ctx","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":null,"usage":{"input_tokens":%d,"output_tokens":20}},"parent_tool_use_id":null,"session_id":"s-ctx"}`, model, input)
}

const fixtureResultWithModelUsage = `{"type":"result","subtype":"success","is_error":false,"num_turns":2,"result":"ok","session_id":"s-ctx","total_cost_usd":0.05,"usage":{"input_tokens":12,"cache_creation_input_tokens":3000,"cache_read_input_tokens":40000,"output_tokens":300},"modelUsage":{"claude-sonnet-5":{"inputTokens":12,"outputTokens":300,"cacheReadInputTokens":40000,"cacheCreationInputTokens":3000,"webSearchRequests":0,"costUSD":0.05,"contextWindow":200000,"maxOutputTokens":64000}}}`

const fixtureResultTwoModels = `{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"s-ctx","usage":{"input_tokens":12,"output_tokens":300},"modelUsage":{"claude-haiku-5":{"inputTokens":500,"outputTokens":10,"contextWindow":100000},"claude-sonnet-5":{"inputTokens":12,"outputTokens":300,"contextWindow":200000}}}`

func parseClaudeDone(t *testing.T, lines ...string) router.StreamEvent {
	t.Helper()
	p := NewClaudeStreamParser()
	var last []router.StreamEvent
	for _, l := range lines {
		last = p.Parse(l)
	}
	if len(last) != 1 || last[0].Type != "done" {
		t.Fatalf("last line events = %+v, want one done", last)
	}
	return last[0]
}

func TestClaudeStreamParser_DoneContextIncludesCacheTokens(t *testing.T) {
	e := parseClaudeDone(t, claudeAssistantWithUsage("claude-sonnet-5", 3, 1200, 45000, ""), fixtureResultWithModelUsage)
	if e.ContextTokens != 3+1200+45000 || e.ContextWindow != 200000 {
		t.Fatalf("context = %d/%d, want %d/200000", e.ContextTokens, e.ContextWindow, 3+1200+45000)
	}
	// Receipt usage stays result.usage, untouched by the context fields.
	if e.InputTokens != 12 || e.OutputTokens != 300 {
		t.Fatalf("usage = %d/%d", e.InputTokens, e.OutputTokens)
	}
}

func TestClaudeStreamParser_DoneContextWithoutCacheFields(t *testing.T) {
	e := parseClaudeDone(t, claudeAssistantNoCacheUsage("claude-sonnet-5", 5000), fixtureResultWithModelUsage)
	if e.ContextTokens != 5000 || e.ContextWindow != 200000 {
		t.Fatalf("context = %d/%d, want 5000/200000", e.ContextTokens, e.ContextWindow)
	}
}

func TestClaudeStreamParser_DoneWithoutModelUsageHasNoContext(t *testing.T) {
	e := parseClaudeDone(t, claudeAssistantWithUsage("claude-sonnet-5", 3, 1200, 45000, ""), fixtureResultSuccess)
	if e.ContextTokens != 0 || e.ContextWindow != 0 {
		t.Fatalf("context = %d/%d, want both absent without a window", e.ContextTokens, e.ContextWindow)
	}
}

func TestClaudeStreamParser_DoneWithoutAssistantUsageHasNoContext(t *testing.T) {
	e := parseClaudeDone(t, fixtureAssistantText, fixtureResultWithModelUsage)
	if e.ContextTokens != 0 || e.ContextWindow != 0 {
		t.Fatalf("context = %d/%d, want both absent without a call's usage", e.ContextTokens, e.ContextWindow)
	}
}

func TestClaudeStreamParser_DoneContextUsesLastCallNotSum(t *testing.T) {
	e := parseClaudeDone(t,
		claudeAssistantWithUsage("claude-sonnet-5", 4, 30000, 10000, ""),
		fixtureUserToolResultError,
		claudeAssistantWithUsage("claude-sonnet-5", 2, 500, 40000, ""),
		fixtureResultWithModelUsage)
	if e.ContextTokens != 2+500+40000 {
		t.Fatalf("ContextTokens = %d, want last call's %d (not the turn sum)", e.ContextTokens, 2+500+40000)
	}
}

func TestClaudeStreamParser_DoneContextUsesLastCallModel(t *testing.T) {
	e := parseClaudeDone(t,
		claudeAssistantWithUsage("claude-haiku-5", 100, 0, 0, ""),
		claudeAssistantWithUsage("claude-sonnet-5", 7, 0, 8000, ""),
		fixtureResultTwoModels)
	if e.ContextTokens != 8007 || e.ContextWindow != 200000 {
		t.Fatalf("context = %d/%d, want 8007/200000 from claude-sonnet-5", e.ContextTokens, e.ContextWindow)
	}
	e = parseClaudeDone(t,
		claudeAssistantWithUsage("claude-sonnet-5", 7, 0, 8000, ""),
		claudeAssistantWithUsage("claude-haiku-5", 100, 0, 0, ""),
		fixtureResultTwoModels)
	if e.ContextTokens != 100 || e.ContextWindow != 100000 {
		t.Fatalf("context = %d/%d, want 100/100000 from claude-haiku-5", e.ContextTokens, e.ContextWindow)
	}
}

func TestClaudeStreamParser_DoneContextUnknownModelAmongSeveralHasNoContext(t *testing.T) {
	e := parseClaudeDone(t, claudeAssistantWithUsage("claude-opus-5", 7, 0, 8000, ""), fixtureResultTwoModels)
	if e.ContextTokens != 0 || e.ContextWindow != 0 {
		t.Fatalf("context = %d/%d, want absent when the model is not in modelUsage", e.ContextTokens, e.ContextWindow)
	}
}

func TestClaudeStreamParser_DoneContextIgnoresSubagentCalls(t *testing.T) {
	e := parseClaudeDone(t,
		claudeAssistantWithUsage("claude-sonnet-5", 2, 0, 9000, ""),
		claudeAssistantWithUsage("claude-sonnet-5", 1, 0, 150000, "toolu_task"),
		fixtureResultWithModelUsage)
	if e.ContextTokens != 9002 {
		t.Fatalf("ContextTokens = %d, want the main thread's 9002", e.ContextTokens)
	}
}

func TestClaudeStreamParser_DoneContextJSONOmittedUnlessSet(t *testing.T) {
	without, err := json.Marshal(parseClaudeDone(t, fixtureResultSuccess))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(without), "context_tokens") || strings.Contains(string(without), "context_window") {
		t.Fatalf("done JSON without a window = %s, want no context fields", without)
	}
	with, err := json.Marshal(parseClaudeDone(t, claudeAssistantWithUsage("claude-sonnet-5", 3, 1200, 45000, ""), fixtureResultWithModelUsage))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(with), `"context_tokens":46203`) || !strings.Contains(string(with), `"context_window":200000`) {
		t.Fatalf("done JSON = %s, want context_tokens and context_window", with)
	}
}

func TestM10105TypedAuthenticationFailureAppearsOncePerSubmission(t *testing.T) {
	for i := 0; i < 2; i++ {
		p := NewClaudeStreamParser()
		first := p.Parse(`{"type":"assistant","error":"authentication_failed","message":{"role":"assistant","content":[{"type":"text","text":"Authentication failed"}]}}`)
		if len(first) != 1 || first[0].Type != "error" || !first[0].Terminal || first[0].Code != "authentication_failed" {
			t.Fatalf("typed auth event=%+v", first)
		}
		later := p.Parse(`{"type":"result","is_error":true,"result":"Authentication failed"}`)
		if len(later) != 0 {
			t.Fatalf("duplicate auth result=%+v", later)
		}
	}
}

// Shape from a live capture (claude 2.1.308, see .context compact research);
// the numbers here are made up.
const fixtureCompactBoundary = `{"type":"system","subtype":"compact_boundary","session_id":"s-ctx","uuid":"u-1","logical_parent_uuid":"u-0","compact_metadata":{"trigger":"manual","pre_tokens":152000,"post_tokens":31000,"duration_ms":4200,"cumulative_dropped_tokens":121000}}`

func parseClaudeLines(lines ...string) []router.StreamEvent {
	p := NewClaudeStreamParser()
	var all []router.StreamEvent
	for _, l := range lines {
		all = append(all, p.Parse(l)...)
	}
	return all
}

func TestClaudeStreamParser_CompactBoundaryBecomesCompactEvent(t *testing.T) {
	events := parseClaudeLines(fixtureCompactBoundary)
	if len(events) != 1 {
		t.Fatalf("events = %+v, want one compact", events)
	}
	e := events[0]
	if e.Type != "compact" || e.CompactTrigger != "manual" || e.PreTokens != 152000 || e.PostTokens != 31000 {
		t.Fatalf("compact = %+v", e)
	}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"type":"compact"`, `"compact_trigger":"manual"`, `"pre_tokens":152000`, `"post_tokens":31000`} {
		if !strings.Contains(string(raw), field) {
			t.Fatalf("compact JSON = %s, want %s", raw, field)
		}
	}
}

func TestClaudeStreamParser_CompactBoundaryWithoutMetadata(t *testing.T) {
	for _, line := range []string{
		`{"type":"system","subtype":"compact_boundary","session_id":"s-ctx"}`,
		`{"type":"system","subtype":"compact_boundary","session_id":"s-ctx","compact_metadata":{"trigger":"later","pre_tokens":-5}}`,
	} {
		events := parseClaudeLines(line)
		if len(events) != 1 || events[0].Type != "compact" {
			t.Fatalf("%s: events = %+v, want one compact", line, events)
		}
		raw, _ := json.Marshal(events[0])
		for _, field := range []string{"compact_trigger", "pre_tokens", "post_tokens"} {
			if strings.Contains(string(raw), field) {
				t.Fatalf("%s: compact JSON = %s, want no unreported %s", line, raw, field)
			}
		}
	}
}

func TestClaudeStreamParser_SubagentCompactBoundaryDropped(t *testing.T) {
	line := strings.Replace(fixtureCompactBoundary, `"session_id"`, `"parent_tool_use_id":"toolu_task","session_id"`, 1)
	if events := parseClaudeLines(line); len(events) != 0 {
		t.Fatalf("events = %+v, want a subagent's compaction dropped", events)
	}
}

func TestClaudeStreamParser_DoneAfterCompactReportsPostSize(t *testing.T) {
	// /compact turn: the last model call before the boundary is the old, full context.
	e := parseClaudeDone(t, claudeAssistantWithUsage("claude-sonnet-5", 2, 0, 150000, ""), fixtureCompactBoundary, fixtureResultWithModelUsage)
	if e.ContextTokens != 31000 || e.ContextWindow != 200000 {
		t.Fatalf("context = %d/%d, want the post-compaction 31000/200000", e.ContextTokens, e.ContextWindow)
	}
	// A model call after the boundary reports its own, fresher size.
	e = parseClaudeDone(t, fixtureCompactBoundary, claudeAssistantWithUsage("claude-sonnet-5", 3, 0, 33000, ""), fixtureResultWithModelUsage)
	if e.ContextTokens != 33003 {
		t.Fatalf("ContextTokens = %d, want the later call's 33003", e.ContextTokens)
	}
	// Without a reported post size the old fullness must not survive the compaction.
	e = parseClaudeDone(t, claudeAssistantWithUsage("claude-sonnet-5", 2, 0, 150000, ""),
		`{"type":"system","subtype":"compact_boundary","session_id":"s-ctx"}`, fixtureResultWithModelUsage)
	if e.ContextTokens != 0 || e.ContextWindow != 0 {
		t.Fatalf("context = %d/%d, want absent after a compaction without post_tokens", e.ContextTokens, e.ContextWindow)
	}
}

func TestClaudeStreamParser_SyntheticAndReplayedUserLinesAddNothing(t *testing.T) {
	synthetic := `{"type":"user","isSynthetic":true,"message":{"role":"user","content":[{"type":"text","text":"This session is being continued from a previous conversation. Summary: ..."}]},"parent_tool_use_id":null,"session_id":"s-ctx"}`
	replay := `{"type":"user","isReplay":true,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"old output"}]},"parent_tool_use_id":null,"session_id":"s-ctx"}`
	replayText := `{"type":"user","isReplay":true,"message":{"role":"user","content":[{"type":"text","text":"/compact"}]},"parent_tool_use_id":null,"session_id":"s-ctx"}`
	if events := parseClaudeLines(synthetic, replay, replayText); len(events) != 0 {
		t.Fatalf("events = %+v, want none from synthetic or replayed user lines", events)
	}
}
