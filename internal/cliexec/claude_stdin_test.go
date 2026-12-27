package cliexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/router"
	"amadeus/internal/turnbudget"
)

// Shaped after a live get_context_usage(summary) answer (claude 2.1.317,
// 2026-11-09): gridRows dropped, MCP tools trimmed, one memory file and a
// broken category added to exercise the mapping.
const fixtureContextUsageResponse = `{"type":"control_response","response":{"subtype":"success","request_id":"amadeus_context_usage","response":{` +
	`"categories":[` +
	`{"name":"System prompt","tokens":3175,"color":"promptBorder","id":"system_prompt","kind":"used"},` +
	`{"name":"MCP tools","tokens":1200,"color":"cyan_FOR_SUBAGENTS_ONLY","id":"mcp_tools","kind":"used"},` +
	`{"name":"MCP server instructions","tokens":631,"id":"mcp_instructions","kind":"used"},` +
	`{"name":"Memory files","tokens":800,"id":"memory_files","kind":"used"},` +
	`{"name":"Messages","tokens":960,"id":"messages","kind":"used"},` +
	`{"name":"Broken","tokens":-4,"id":"broken","kind":"used"},` +
	`{"name":"Autocompact buffer","tokens":33000,"id":"autocompact_buffer","kind":"buffer"},` +
	`{"name":"Free space","tokens":960234,"id":"free_space","kind":"free"}],` +
	`"totalTokens":6766,"maxTokens":1000000,"rawMaxTokens":1000000,"percentage":1,"model":"claude-haiku-5-5",` +
	`"isAutoCompactEnabled":true,"autoCompactThreshold":967000,"autocompactSource":"model-default",` +
	`"memoryFiles":[{"path":"/Users/someone/project/CLAUDE.md","type":"Project","tokens":800}],` +
	`"mcpTools":[{"name":"mcp__amadeus__Bash","serverName":"amadeus","tokens":700,"isLoaded":true},` +
	`{"name":"mcp__amadeus__Read","serverName":"amadeus","tokens":300,"isLoaded":false},` +
	`{"name":"mcp__docs__guide","serverName":"docs","tokens":200,"isLoaded":true}],` +
	`"mcpInstructions":{"tokens":631},"agents":[],` +
	`"messageBreakdown":{"toolCallTokens":10,"toolResultTokens":20,"attachmentTokens":128,"assistantMessageTokens":7,"userMessageTokens":485,"redirectedContextTokens":0,"unattributedTokens":310,"toolCallsByType":[],"attachmentsByType":[]},` +
	`"apiUsage":{"input_tokens":2,"output_tokens":4,"cache_creation_input_tokens":3003,"cache_read_input_tokens":649}}}}`

// Live turn shape (same capture): init, one assistant call, result.
const fixtureClaudeTurn = `{"type":"system","subtype":"init","session_id":"s1"}
{"type":"assistant","message":{"role":"assistant","model":"claude-haiku-5-5","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":2,"cache_read_input_tokens":649,"cache_creation_input_tokens":3003}},"session_id":"s1"}
{"type":"result","subtype":"success","is_error":false,"session_id":"s1","result":"ok","total_cost_usd":0.0006,"usage":{"input_tokens":2,"output_tokens":4},"modelUsage":{"claude-haiku-5-5":{"contextWindow":1000000}}}`

// The live /compact event order (research §1 and the 2026-11-09 capture).
const fixtureClaudeCompactTurn = `{"type":"system","subtype":"status","status":"compacting","session_id":"s1"}
{"type":"system","subtype":"status","status":null,"compact_result":"success","session_id":"s1"}
{"type":"system","subtype":"init","session_id":"s1"}
{"type":"system","subtype":"compact_boundary","session_id":"s1","compact_metadata":{"trigger":"manual","pre_tokens":3954,"post_tokens":739,"cumulative_dropped_tokens":3215,"duration_ms":4355}}
{"type":"user","isSynthetic":true,"message":{"role":"user","content":[{"type":"text","text":"This session is being continued from a previous conversation."}]},"session_id":"s1"}
{"type":"user","isReplay":true,"message":{"role":"user","content":"/compact"},"session_id":"s1"}
{"type":"result","subtype":"success","is_error":false,"session_id":"s1","result":"","num_turns":0,"total_cost_usd":0.0011,"usage":{"input_tokens":0,"output_tokens":0},"modelUsage":{"claude-haiku-5-5":{"contextWindow":1000000}}}`

// claudeStdinScript is a fake claude that behaves like the real one in
// stream-json input mode: it reads the user message line, answers it, then
// reads the control request line, runs reply (shell), and waits for stdin to
// close. It records argv, the input line and the request line under dir.
func claudeStdinScript(t *testing.T, dir, turn, reply string) string {
	t.Helper()
	return writeScript(t, fmt.Sprintf(`printf '%%s\n' "$@" > %[1]s/args
IFS= read -r input; printf '%%s\n' "$input" > %[1]s/input
cat <<'EOF'
%[2]s
EOF
IFS= read -r request; printf '%%s\n' "$request" > %[1]s/request
%[3]s
cat > /dev/null
printf done > %[1]s/closed
`, shellQuote(dir), turn, reply))
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Base(path), err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func eventTypes(events []router.StreamEvent) []string {
	var types []string
	for _, e := range events {
		types = append(types, e.Type)
	}
	return types
}

func lastDone(t *testing.T, events []router.StreamEvent) router.StreamEvent {
	t.Helper()
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type == "done" {
			return events[i]
		}
	}
	t.Fatalf("no done event in %v", eventTypes(events))
	return router.StreamEvent{}
}

func shortenContextUsageWait(t *testing.T, wait time.Duration) {
	t.Helper()
	old := claudeContextUsageWait
	claudeContextUsageWait = wait
	t.Cleanup(func() { claudeContextUsageWait = old })
}

func TestRunStream_ClaudePromptGoesToStdinAndDoneCarriesBreakdown(t *testing.T) {
	dir := t.TempDir()
	script := claudeStdinScript(t, dir, fixtureClaudeTurn, "printf '%s\\n' "+shellQuote(fixtureContextUsageResponse))
	onEvent, got := collectStreamEvents()
	result, err := New(t.TempDir()).RunStream(context.Background(), streamAccount("claude", script), "-p looks like a flag", []string{"--model", "haiku"}, "", "s0", nil, onEvent)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("RunStream = %+v, %v", result, err)
	}
	if strings.Join(eventTypes(*got), ",") != "session,text,done" {
		t.Fatalf("events = %v", eventTypes(*got))
	}
	for _, arg := range readLines(t, filepath.Join(dir, "args")) {
		if strings.Contains(arg, "looks like a flag") {
			t.Fatalf("prompt reached argv: %q", arg)
		}
	}
	var input struct {
		Type    string `json:"type"`
		Message struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(readLines(t, filepath.Join(dir, "input"))[0]), &input); err != nil ||
		input.Type != "user" || input.Message.Role != "user" || input.Message.Content != "-p looks like a flag" {
		t.Fatalf("stdin user message = %+v (%v)", input, err)
	}
	var request struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
		Request   struct {
			Subtype string `json:"subtype"`
			Detail  string `json:"detail"`
		} `json:"request"`
	}
	if err := json.Unmarshal([]byte(readLines(t, filepath.Join(dir, "request"))[0]), &request); err != nil ||
		request.Type != "control_request" || request.RequestID != claudeContextUsageRequestID ||
		request.Request.Subtype != "get_context_usage" || request.Request.Detail != "summary" {
		t.Fatalf("control request = %+v (%v)", request, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "closed")); err != nil {
		t.Fatal("stdin must be closed after the answer so the CLI exits")
	}
	done := lastDone(t, *got)
	if done.ContextTokens != 3654 || done.ContextWindow != 1000000 || result.InputTokens != 2 || result.OutputTokens != 4 {
		t.Fatalf("done numbers = %+v / result %+v", done, result)
	}
	want := &router.ContextBreakdown{
		Source: "claude",
		Categories: []router.ContextCategory{
			{ID: "system_prompt", Kind: "used", Tokens: 3175}, {ID: "mcp_tools", Kind: "used", Tokens: 1200},
			{ID: "mcp_instructions", Kind: "used", Tokens: 631}, {ID: "memory_files", Kind: "used", Tokens: 800},
			{ID: "messages", Kind: "used", Tokens: 960}, {ID: "autocompact_buffer", Kind: "buffer", Tokens: 33000},
			{ID: "free_space", Kind: "free", Tokens: 960234},
		},
		// No mcp_tools_deferred category: every listed tool is in mcp_tools.
		MCPServers:           []router.ContextMCPServer{{Server: "amadeus", Tokens: 1000}, {Server: "docs", Tokens: 200}},
		MemoryFiles:          []router.ContextMemoryFile{{Name: "CLAUDE.md", Tokens: 800}},
		Messages:             &router.ContextMessages{ToolCallTokens: 10, ToolResultTokens: 20, AttachmentTokens: 128, AssistantTokens: 7, UserTokens: 485, OtherTokens: 310},
		AutocompactThreshold: 967000,
	}
	gotJSON, _ := json.Marshal(done.ContextBreakdown)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("breakdown =\n%s\nwant\n%s", gotJSON, wantJSON)
	}
	if strings.Contains(string(gotJSON), "System prompt") || strings.Contains(string(gotJSON), "/Users/") {
		t.Fatalf("breakdown carries a name or an absolute path: %s", gotJSON)
	}
}

func TestRunStream_ClaudeDoneWithoutBreakdownWhenTheAnswerNeverComes(t *testing.T) {
	shortenContextUsageWait(t, 300*time.Millisecond)
	dir := t.TempDir()
	script := claudeStdinScript(t, dir, fixtureClaudeTurn, ":")
	onEvent, got := collectStreamEvents()
	started := time.Now()
	result, err := New(t.TempDir()).RunStream(context.Background(), streamAccount("claude", script), "hi", nil, "", "", nil, onEvent)
	elapsed := time.Since(started)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("RunStream = %+v, %v", result, err)
	}
	done := lastDone(t, *got)
	if done.ContextBreakdown != nil || done.ContextTokens != 3654 {
		t.Fatalf("done = %+v, want the numbers without a breakdown", done)
	}
	if elapsed < 250*time.Millisecond || elapsed > 5*time.Second {
		t.Fatalf("elapsed = %v, want about the wait", elapsed)
	}
}

func TestRunStream_ClaudeDoneWithoutBreakdownWhenTheAnswerIsBroken(t *testing.T) {
	shortenContextUsageWait(t, 10*time.Second)
	for name, reply := range map[string]string{
		"error":     `{"type":"control_response","response":{"subtype":"error","request_id":"amadeus_context_usage","error":"Unsupported control request subtype: get_context_usage"}}`,
		"shape":     `{"type":"control_response","response":{"subtype":"success","request_id":"amadeus_context_usage","response":{"categories":"nope"}}}`,
		"not json":  `{"type":"control_response","response":{"subtype":"success","request_id":"amadeus_context_usage","response":[1,2]}}`,
		"empty":     `{"type":"control_response","response":{"subtype":"success","request_id":"amadeus_context_usage","response":{}}}`,
		"bad label": `{"type":"control_response","response":{"subtype":"success","request_id":"amadeus_context_usage","response":{"categories":[{"id":"bad\nid","kind":"used","tokens":1}]}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			script := claudeStdinScript(t, dir, fixtureClaudeTurn, "printf '%s\\n' "+shellQuote(reply))
			onEvent, got := collectStreamEvents()
			started := time.Now()
			if _, err := New(t.TempDir()).RunStream(context.Background(), streamAccount("claude", script), "hi", nil, "", "", nil, onEvent); err != nil {
				t.Fatal(err)
			}
			if elapsed := time.Since(started); elapsed > 5*time.Second {
				t.Fatalf("a broken answer must release done at once, took %v", elapsed)
			}
			if done := lastDone(t, *got); done.ContextBreakdown != nil || done.ContextTokens != 3654 {
				t.Fatalf("done = %+v", done)
			}
		})
	}
}

// A CLI that exits right after its result (never reads the request) must not
// hold the turn for the whole wait.
func TestRunStream_ClaudeExitAfterResultIsNotDelayed(t *testing.T) {
	shortenContextUsageWait(t, 10*time.Second)
	script := writeScript(t, "IFS= read -r input\ncat <<'EOF'\n"+fixtureClaudeTurn+"\nEOF\n")
	onEvent, got := collectStreamEvents()
	started := time.Now()
	if _, err := New(t.TempDir()).RunStream(context.Background(), streamAccount("claude", script), "hi", nil, "", "", nil, onEvent); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("took %v", elapsed)
	}
	if done := lastDone(t, *got); done.ContextBreakdown != nil {
		t.Fatalf("done = %+v", done)
	}
}

// After a failed result no answer will be useful: stdin closes so a CLI that
// keeps waiting for input exits, and no usage request is written.
func TestRunStream_ClaudeTerminalErrorClosesStdin(t *testing.T) {
	shortenContextUsageWait(t, 10*time.Second)
	dir := t.TempDir()
	script := writeScript(t, fmt.Sprintf(`IFS= read -r input
printf '%%s\n' '{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"s1","result":"boom"}'
cat > %s/rest
`, shellQuote(dir)))
	onEvent, got := collectStreamEvents()
	started := time.Now()
	if _, err := New(t.TempDir()).RunStream(context.Background(), streamAccount("claude", script), "hi", nil, "", "", nil, onEvent); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("took %v", elapsed)
	}
	if strings.Join(eventTypes(*got), ",") != "error" {
		t.Fatalf("events = %v", eventTypes(*got))
	}
	if rest, _ := os.ReadFile(filepath.Join(dir, "rest")); len(rest) != 0 {
		t.Fatalf("nothing may follow a failed result on stdin, got %q", rest)
	}
}

// A result line the parser cannot read (here "result" is an object, which
// fails the whole line's decode) becomes neither done nor an error. stdin must
// still close after the wait, or a CLI waiting for its next message would hold
// the turn until the inactivity timeout.
func TestRunStream_ClaudeUnreadableResultStillClosesStdin(t *testing.T) {
	shortenContextUsageWait(t, 300*time.Millisecond)
	dir := t.TempDir()
	script := writeScript(t, fmt.Sprintf(`IFS= read -r input
printf '%%s\n' '{"type":"system","subtype":"init","session_id":"s1"}'
printf '%%s\n' '{"type":"result","subtype":"success","is_error":false,"session_id":"s1","result":{"text":"ok"}}'
cat > /dev/null
printf done > %s/closed
`, shellQuote(dir)))
	e := New(t.TempDir())
	e.Timeout = time.Minute
	onEvent, got := collectStreamEvents()
	started := time.Now()
	if _, err := e.RunStream(context.Background(), streamAccount("claude", script), "hi", nil, "", "", nil, onEvent); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("an unreadable result held the turn for %v", elapsed)
	}
	if _, err := os.Stat(filepath.Join(dir, "closed")); err != nil {
		t.Fatal("stdin must close after an unreadable result")
	}
	if strings.Join(eventTypes(*got), ",") != "session" {
		t.Fatalf("events = %v", eventTypes(*got))
	}
}

// Whatever the CLI prints after its result (a turn it starts on its own while
// stdin is still open) is not this turn's and must not follow done.
func TestRunStream_ClaudeEventsAfterDoneAreDropped(t *testing.T) {
	shortenContextUsageWait(t, 10*time.Second)
	dir := t.TempDir()
	after := `{"type":"assistant","message":{"role":"assistant","model":"claude-haiku-5-5","content":[{"type":"text","text":"late"}]},"session_id":"s1"}`
	reply := "printf '%s\\n' " + shellQuote(after) + "; printf '%s\\n' " + shellQuote(fixtureContextUsageResponse) + "; printf '%s\\n' " + shellQuote(after)
	script := claudeStdinScript(t, dir, fixtureClaudeTurn, reply)
	onEvent, got := collectStreamEvents()
	if _, err := New(t.TempDir()).RunStream(context.Background(), streamAccount("claude", script), "hi", nil, "", "", nil, onEvent); err != nil {
		t.Fatal(err)
	}
	if strings.Join(eventTypes(*got), ",") != "session,text,done" {
		t.Fatalf("events = %v", eventTypes(*got))
	}
	if lastDone(t, *got).ContextBreakdown == nil {
		t.Fatal("done lost its breakdown")
	}
}

func TestRunStream_ClaudeCancelStopsAProcessWaitingOnStdin(t *testing.T) {
	script := writeScript(t, "IFS= read -r input\nsleep 30\n")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	onEvent, _ := collectStreamEvents()
	started := time.Now()
	_, err := New(t.TempDir()).RunStream(ctx, streamAccount("claude", script), "hi", nil, "", "", nil, onEvent)
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want cancellation", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("cancel took %v", elapsed)
	}
}

func TestRunStream_ClaudeInactivityTimeoutStillApplies(t *testing.T) {
	script := writeScript(t, "IFS= read -r input\nsleep 30\n")
	e := New(t.TempDir())
	e.Timeout = 300 * time.Millisecond
	onEvent, _ := collectStreamEvents()
	started := time.Now()
	_, err := e.RunStream(context.Background(), streamAccount("claude", script), "hi", nil, "", "", nil, onEvent)
	if !errors.Is(err, turnbudget.ErrTimeout) {
		t.Fatalf("err = %v, want the inactivity timeout", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("timeout took %v", elapsed)
	}
}

// Turns with and without attachments run the same argv (prompt never in it,
// resume, identity, caller flags), send one stream-json user message with the
// prompt text, and both get the in-process breakdown.
func TestClaudeTurnsWithAndWithoutAttachmentsAreEquivalent(t *testing.T) {
	agent := &agents.Agent{ID: "a1", Name: "Tester"}
	extra := []string{"--model", "haiku", "--mcp-config", "bridge.json", "--disable-slash-commands"}
	run := func(t *testing.T, attachments []router.StreamAttachment) (string, []string, []router.StreamEvent) {
		dir := t.TempDir()
		script := claudeStdinScript(t, dir, fixtureClaudeTurn, "printf '%s\\n' "+shellQuote(fixtureContextUsageResponse))
		var mu sync.Mutex
		var events []router.StreamEvent
		onEvent := func(e router.StreamEvent) { mu.Lock(); events = append(events, e); mu.Unlock() }
		var err error
		if attachments == nil {
			_, err = New(t.TempDir()).RunStream(context.Background(), streamAccount("claude", script), "Same prompt.", extra, "", "resume-1", agent, onEvent)
		} else {
			_, err = New(t.TempDir()).RunStreamWithAttachments(context.Background(), streamAccount("claude", script), "Same prompt.", extra, "", "resume-1", agent, attachments, nil, onEvent)
		}
		if err != nil {
			t.Fatal(err)
		}
		return readLines(t, filepath.Join(dir, "input"))[0], readLines(t, filepath.Join(dir, "args")), events
	}
	imagePath := filepath.Join(t.TempDir(), "a.png")
	if err := os.WriteFile(imagePath, []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}
	plainInput, plainArgs, plainEvents := run(t, nil)
	attachedInput, attachedArgs, attachedEvents := run(t, []router.StreamAttachment{{Name: "a.png", Kind: "image", MIME: "image/png", Path: imagePath}})

	if !equalSlices(plainArgs, attachedArgs) {
		t.Fatalf("argv differs:\nplain    %q\nattached %q", plainArgs, attachedArgs)
	}
	joined := strings.Join(plainArgs, "\n")
	for _, want := range []string{"--input-format\nstream-json", "--resume\nresume-1", "--append-system-prompt", "--disable-slash-commands"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("argv lacks %q: %q", want, plainArgs)
		}
	}
	if !strings.Contains(plainInput, `"content":"Same prompt."`) || !strings.Contains(attachedInput, `{"type":"text","text":"Same prompt."}`) {
		t.Fatalf("stdin messages:\nplain    %s\nattached %s", plainInput, attachedInput)
	}
	if strings.Join(eventTypes(plainEvents), ",") != strings.Join(eventTypes(attachedEvents), ",") {
		t.Fatalf("events differ: %v / %v", eventTypes(plainEvents), eventTypes(attachedEvents))
	}
	if lastDone(t, plainEvents).ContextBreakdown == nil || lastDone(t, attachedEvents).ContextBreakdown == nil {
		t.Fatal("both turns must carry the breakdown")
	}
}

func TestRunCompactStream_ClaudeSendsOnlyTheFixedCommand(t *testing.T) {
	dir := t.TempDir()
	script := claudeStdinScript(t, dir, fixtureClaudeCompactTurn, "printf '%s\\n' "+shellQuote(fixtureContextUsageResponse))
	extra := []string{"--model", "haiku", "--mcp-config", "bridge.json", "--strict-mcp-config", "--tools", "",
		"--setting-sources", "", "--settings", `{"disableAllHooks":true}`, "--disable-slash-commands", "--no-chrome"}
	onEvent, got := collectStreamEvents()
	result, err := New(t.TempDir()).RunCompactStream(context.Background(), streamAccount("claude", script), extra, "", "s1", nil, onEvent)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("RunCompactStream = %+v, %v", result, err)
	}
	args := readLines(t, filepath.Join(dir, "args"))
	wantArgs := append([]string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--thinking-display", "summarized", "--resume", "s1"},
		claudeCompactArgs(extra)...)
	if !equalSlices(args, wantArgs) {
		t.Fatalf("compact argv = %q, want %q", args, wantArgs)
	}
	if strings.Contains(strings.Join(args, " "), "--disable-slash-commands") {
		t.Fatal("the compaction turn must drop --disable-slash-commands")
	}
	if input := readLines(t, filepath.Join(dir, "input"))[0]; input != `{"type":"user","message":{"role":"user","content":"/compact"}}` {
		t.Fatalf("compact input = %s", input)
	}
	if types := strings.Join(eventTypes(*got), ","); types != "compacting,session,compact,done" {
		t.Fatalf("events = %s, want no text from the empty result or the synthetic/replayed user lines", types)
	}
	compact := (*got)[2]
	if compact.CompactTrigger != "manual" || compact.PreTokens != 3954 || compact.PostTokens != 739 {
		t.Fatalf("compact = %+v", compact)
	}
	done := lastDone(t, *got)
	if done.ContextTokens != 739 || done.ContextWindow != 1000000 || done.ContextBreakdown == nil {
		t.Fatalf("done = %+v", done)
	}
}

// The flag stays on every ordinary turn; only the compaction drops it.
func TestClaudeCompactArgsDropOnlyTheSlashCommandFlag(t *testing.T) {
	args := []string{"--model", "haiku", "--disable-slash-commands", "--no-chrome", "--settings", "--disable-slash-commands"}
	if got := claudeCompactArgs(args); !equalSlices(got, []string{"--model", "haiku", "--no-chrome", "--settings"}) {
		t.Fatalf("claudeCompactArgs = %q", got)
	}
	if !equalSlices(args, []string{"--model", "haiku", "--disable-slash-commands", "--no-chrome", "--settings", "--disable-slash-commands"}) {
		t.Fatal("caller's args must not be modified")
	}
	dir := t.TempDir()
	script := claudeStdinScript(t, dir, fixtureClaudeTurn, ":")
	shortenContextUsageWait(t, 50*time.Millisecond)
	onEvent, _ := collectStreamEvents()
	if _, err := New(t.TempDir()).RunStream(context.Background(), streamAccount("claude", script), "/compact", args, "", "s1", nil, onEvent); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(readLines(t, filepath.Join(dir, "args")), " "), "--disable-slash-commands") {
		t.Fatal("an ordinary turn - even one whose text is /compact - keeps --disable-slash-commands")
	}
}

func TestRunCompactStream_RequiresASessionAndASupportedBrand(t *testing.T) {
	e := New(t.TempDir())
	onEvent, got := collectStreamEvents()
	if _, err := e.RunCompactStream(context.Background(), streamAccount("claude", "/bin/false"), nil, "", "", nil, onEvent); err == nil {
		t.Fatal("compaction without a session must fail")
	}
	if _, err := e.RunCompactStream(context.Background(), streamAccount("ollama", "/bin/false"), nil, "", "s1", nil, onEvent); err == nil {
		t.Fatal("ollama compaction must fail")
	}
	if len(*got) != 0 {
		t.Fatalf("no events expected, got %v", eventTypes(*got))
	}
}

func TestClaudeStreamParser_CompactingStatus(t *testing.T) {
	p := NewClaudeStreamParser()
	for line, want := range map[string]string{
		`{"type":"system","subtype":"status","status":"compacting"}`:                              "compacting",
		`{"type":"system","subtype":"status","status":null}`:                                      "",
		`{"type":"system","subtype":"status","status":"compacting","parent_tool_use_id":"t1"}`:    "",
		`{"type":"system","subtype":"status","status":{"unexpected":"shape"}}`:                    "",
		`{"type":"control_response","response":{"subtype":"success","request_id":"x"}}`:           "",
		`{"type":"control_response","response":"a string where an object usually is"}`:            "",
		`{"type":"assistant","response":"x","message":{"content":[{"type":"text","text":"hi"}]}}`: "text",
	} {
		events := p.Parse(line)
		got := ""
		if len(events) == 1 {
			got = events[0].Type
		}
		if got != want || len(events) > 1 {
			t.Errorf("Parse(%s) = %v, want %q", line, events, want)
		}
	}
}

func TestClaudeContextBreakdownCountsUnloadedToolsElsewhereOnlyWithADeferredCategory(t *testing.T) {
	raw := json.RawMessage(`{"categories":[{"id":"mcp_tools","kind":"used","tokens":700},{"id":"mcp_tools_deferred","kind":"deferred","tokens":300}],` +
		`"mcpTools":[{"serverName":"amadeus","tokens":700,"isLoaded":true},{"serverName":"amadeus","tokens":300,"isLoaded":false},{"serverName":"bad","tokens":-1}],` +
		`"memoryFiles":[{"path":"","tokens":3},{"path":"C:\\\\Users\\\\x\\\\AGENTS.md","tokens":5}],"autoCompactThreshold":100,"isAutoCompactEnabled":false}`)
	b := claudeContextBreakdown(raw)
	if b == nil || len(b.MCPServers) != 1 || b.MCPServers[0] != (router.ContextMCPServer{Server: "amadeus", Tokens: 700}) {
		t.Fatalf("breakdown = %+v", b)
	}
	if len(b.MemoryFiles) != 1 || b.MemoryFiles[0].Name != "AGENTS.md" {
		t.Fatalf("memory files = %+v", b.MemoryFiles)
	}
	if b.AutocompactThreshold != 0 || b.Messages != nil {
		t.Fatalf("threshold with autocompact off, or messages from nothing: %+v", b)
	}
}
