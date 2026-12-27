package harness

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/history"
	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/tools"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// scriptedProvider replays a fixed sequence of turns, recording what it was
// asked. It stands in for a real model so the loop's own behavior - turn
// management, tool dispatch, gate integration - can be tested without a
// network call or a quota.
type scriptedProvider struct {
	mu      sync.Mutex
	turns   []ProviderResult
	err     error
	calls   int
	gotReqs []ProviderRequest
	// emit, when set, is called before returning each turn, to simulate
	// streaming.
	emit func(turn int, onEvent func(ProviderEvent))
}

func (p *scriptedProvider) Complete(_ context.Context, req ProviderRequest, onEvent func(ProviderEvent)) (ProviderResult, error) {
	p.mu.Lock()
	idx := p.calls
	p.calls++
	p.gotReqs = append(p.gotReqs, req)
	p.mu.Unlock()

	if p.err != nil {
		return ProviderResult{}, p.err
	}
	if p.emit != nil {
		p.emit(idx, onEvent)
	}
	if idx >= len(p.turns) {
		return ProviderResult{StopReason: StopEndTurn, Content: "bitti"}, nil
	}
	return p.turns[idx], nil
}

func (p *scriptedProvider) request(i int) ProviderRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.gotReqs[i]
}

// echoTool records its invocations and returns a fixed result.
type echoTool struct {
	mu     sync.Mutex
	name   string
	inputs []string
	result tools.Result
}

func (e *echoTool) Name() string { return e.name }
func (e *echoTool) Schema() tools.Schema {
	return tools.Schema{
		Name:        e.name,
		Description: "test",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"x":{"type":"string"}},"additionalProperties":false}`),
	}
}
func (e *echoTool) Execute(_ context.Context, input json.RawMessage) tools.Result {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.inputs = append(e.inputs, string(input))
	if e.result.Output == "" && !e.result.IsError {
		return tools.Ok("ok:" + e.name)
	}
	return e.result
}
func (e *echoTool) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.inputs)
}

func toolCall(id, name, input string) ToolCall {
	return ToolCall{ID: id, Name: name, Input: json.RawMessage(input)}
}

func newLoop(t *testing.T, p Provider, reg *tools.Registry, opts ...Option) *Loop {
	t.Helper()
	l, err := New(p, reg, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return l
}

func collect(events *[]router.StreamEvent) func(router.StreamEvent) {
	return func(e router.StreamEvent) { *events = append(*events, e) }
}

func TestNewRequiresProviderAndRegistry(t *testing.T) {
	if _, err := New(nil, tools.NewRegistry()); err == nil {
		t.Fatal("New(nil provider) = nil error")
	}
	if _, err := New(&scriptedProvider{}, nil); err == nil {
		t.Fatal("New(nil registry) = nil error")
	}
}

func TestSingleTurnWithoutTools(t *testing.T) {
	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopEndTurn, Content: "merhaba", InputTokens: 10, OutputTokens: 5},
	}}
	l := newLoop(t, p, tools.NewRegistry())

	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{Prompt: "selam"}, collect(&events))

	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Turns != 1 || res.ToolCalls != 0 {
		t.Fatalf("result = %+v, want one turn and no tools", res)
	}
	if res.InputTokens != 10 || res.OutputTokens != 5 {
		t.Fatalf("tokens = %d/%d", res.InputTokens, res.OutputTokens)
	}
	if len(events) != 1 || events[0].Type != "done" {
		t.Fatalf("events = %+v, want a single done", events)
	}
}

// TestToolLoopFeedsResultsBack is the core behavior: the model asks for a
// tool, the loop runs it and calls the model again WITH the result. Without
// this the loop is just Faz 4's one-shot call under a new name.
func TestToolLoopFeedsResultsBack(t *testing.T) {
	reg := tools.NewRegistry()
	tool := &echoTool{name: "Read"}
	reg.Register(tool)

	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("c1", "Read", `{"x":"a"}`)}},
		{StopReason: StopEndTurn, Content: "dosyayı okudum"},
	}}
	l := newLoop(t, p, reg)

	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{Prompt: "oku"}, collect(&events))

	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Turns != 2 || res.ToolCalls != 1 {
		t.Fatalf("result = %+v, want 2 turns and 1 tool call", res)
	}
	if tool.count() != 1 {
		t.Fatalf("tool ran %d times, want 1", tool.count())
	}

	// The second request must carry the tool result, or the model is answering
	// blind.
	second := p.request(1)
	last := second.Messages[len(second.Messages)-1]
	if last.Role != RoleTool || !strings.Contains(last.Content, "ok:Read") {
		t.Fatalf("second turn's last message = %+v, want the tool result", last)
	}
	if last.ToolCallID != "c1" {
		t.Fatalf("tool result lost its call id: %+v", last)
	}
}

// TestToolsRunSequentially: approval prompts must arrive one at a time, and
// two edits to the same file must not race.
func TestToolsRunSequentially(t *testing.T) {
	reg := tools.NewRegistry()
	var order []string
	var mu sync.Mutex
	for _, name := range []string{"a", "b", "c"} {
		n := name
		reg.Register(&recordingTool{name: n, onRun: func() {
			mu.Lock()
			order = append(order, n)
			mu.Unlock()
		}})
	}

	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("1", "a", `{}`), toolCall("2", "b", `{}`), toolCall("3", "c", `{}`),
		}},
		{StopReason: StopEndTurn, Content: "bitti"},
	}}
	l := newLoop(t, p, reg)

	if _, err := l.Run(context.Background(), RunRequest{Prompt: "x"}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if len(order) != 3 || order[0] != "a" || order[1] != "b" || order[2] != "c" {
		t.Fatalf("execution order = %v, want the model's own order", order)
	}
}

type recordingTool struct {
	name  string
	onRun func()
}

func (r *recordingTool) Name() string { return r.name }
func (r *recordingTool) Schema() tools.Schema {
	return tools.Schema{Name: r.name, Description: "t", Parameters: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)}
}
func (r *recordingTool) Execute(context.Context, json.RawMessage) tools.Result {
	r.onRun()
	return tools.Ok("done")
}

// TestDeniedToolDoesNotStopTheLoop: refusal is information the model acts on,
// not a crash. The remaining calls in the same turn still run.
func TestDeniedToolDoesNotStopTheLoop(t *testing.T) {
	reg := tools.NewRegistry()
	writeTool := &echoTool{name: "Write"}
	readTool := &echoTool{name: "Read"}
	reg.Register(writeTool)
	reg.Register(readTool)

	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		return approval.DecisionDeny, nil
	}))

	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("1", "Write", `{"path":"a.txt","content":"x"}`),
			toolCall("2", "Read", `{"path":"a.txt"}`),
		}},
		{StopReason: StopEndTurn, Content: "anladım"},
	}}
	l := newLoop(t, p, reg, WithGate(gate))

	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "yaz"}, collect(&events))

	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if writeTool.count() != 0 {
		t.Fatal("a denied tool was executed anyway")
	}
	// Read is read-only, so the gate lets it through even in the same turn.
	if readTool.count() != 1 {
		t.Fatalf("the second tool did not run; a refusal must not abort the turn")
	}
	if res.Turns != 2 {
		t.Fatalf("Turns = %d, want the loop to continue after the refusal", res.Turns)
	}

	var denied bool
	for _, e := range events {
		if e.Type == "tool_result" && e.IsError && strings.Contains(e.Output, tools.ClassDenied) {
			denied = true
		}
	}
	if !denied {
		t.Fatalf("no denied tool_result event was emitted: %+v", events)
	}
}

// TestBlocklistedToolNeverReachesTheRegistry: the gate has to intercept before
// dispatch, not after.
func TestBlocklistedToolNeverReachesTheRegistry(t *testing.T) {
	reg := tools.NewRegistry()
	bash := &echoTool{name: "Bash"}
	reg.Register(bash)

	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		t.Fatal("a blocklisted command was offered to the user")
		return approval.DecisionDeny, nil
	}))

	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("1", "Bash", `{"command":"rm -rf /"}`)}},
		{StopReason: StopEndTurn, Content: "tamam"},
	}}
	l := newLoop(t, p, reg, WithGate(gate))

	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "sil"}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if bash.count() != 0 {
		t.Fatal("a blocklisted command reached the tool")
	}
}

func TestMaxTurnsStopsRunawayLoop(t *testing.T) {
	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Read"})

	// A provider that always asks for another tool - the runaway shape.
	p := &scriptedProvider{}
	p.turns = make([]ProviderResult, 50)
	for i := range p.turns {
		p.turns[i] = ProviderResult{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("c", "Read", `{}`)}}
	}
	l := newLoop(t, p, reg, WithMaxTurns(5))

	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{Prompt: "döngü"}, collect(&events))

	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Turns != 5 || res.StopReason != "max_turns" {
		t.Fatalf("result = %+v, want a hard stop at 5 turns", res)
	}
	// Reported, not silent: the caller has to be able to see why it stopped.
	last := events[len(events)-1]
	if last.Type != "error" || !strings.Contains(last.Message, "tur sınırı") {
		t.Fatalf("last event = %+v, want an explanatory error", last)
	}
}

func TestProviderErrorSurfacesAsEventAndError(t *testing.T) {
	p := &scriptedProvider{err: errors.New("bağlantı koptu")}
	l := newLoop(t, p, tools.NewRegistry())

	var events []router.StreamEvent
	_, err := l.Run(context.Background(), RunRequest{Prompt: "x"}, collect(&events))

	if err == nil {
		t.Fatal("Run = nil error after a provider failure")
	}
	if len(events) != 1 || events[0].Type != "error" {
		t.Fatalf("events = %+v, want an error event", events)
	}
}

// TestMemoryBlockIsFrozenForTheRun: writes during a run reach disk but must
// not change this run's prompt. A block that shifted mid-conversation would
// break the prompt prefix every turn and throw away prefix caching.
func TestMemoryBlockIsFrozenForTheRun(t *testing.T) {
	store, err := memory.Open(filepath.Join(t.TempDir(), "mem"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Write(memory.FileMemory, "ilk gerçek"); err != nil {
		t.Fatal(err)
	}

	reg := tools.NewRegistry()
	reg.Register(tools.NewMemory(store))

	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("1", "Memory", `{"action":"write","file":"MEMORY","content":"ikinci gerçek"}`),
		}},
		{StopReason: StopEndTurn, Content: "yazdım"},
	}}
	l := newLoop(t, p, reg, WithMemory(store), WithSystemPrompt("Sen Amadeus'sun."))

	if _, err := l.Run(context.Background(), RunRequest{Prompt: "hatırla"}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}

	// Both turns must have seen the SAME system prompt, carrying the old fact.
	first, second := p.request(0).System, p.request(1).System
	if first != second {
		t.Fatalf("system prompt changed mid-run:\nfirst:  %q\nsecond: %q", first, second)
	}
	if !strings.Contains(first, "ilk gerçek") {
		t.Fatalf("system prompt missing the memory block: %q", first)
	}
	if strings.Contains(second, "ikinci gerçek") {
		t.Fatal("the in-run write leaked into this run's prompt; the block must stay frozen")
	}
	// It did reach disk, though - a new session (or this one after a
	// compaction) will see it; this session's later turns keep the pinned
	// block (H4.1a, memory_pin_test.go).
	if got, _ := store.Read(memory.FileMemory); got != "ikinci gerçek" {
		t.Fatalf("memory on disk = %q, want the new fact", got)
	}
	if !strings.HasPrefix(first, "Sen Amadeus'sun.") {
		t.Fatalf("base system prompt lost: %q", first)
	}
}

func TestConversationIsRecordedForRecall(t *testing.T) {
	store, err := history.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Read"})
	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("1", "Read", `{}`)}},
		{StopReason: StopEndTurn, Content: "worktree kalıcı tutuluyor"},
	}}
	l := newLoop(t, p, reg, WithHistory(store))

	if _, err := l.Run(context.Background(), RunRequest{
		SessionID: "s1", AgentID: "hera", Prompt: "worktree ne oluyor",
	}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}

	hits, err := store.Search(context.Background(), "worktree", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) < 2 {
		t.Fatalf("got %d hits, want both the question and the answer recorded", len(hits))
	}
	msgs, _ := store.Session(context.Background(), "s1", 0)
	if len(msgs) != 3 {
		t.Fatalf("got %d stored messages, want user + tool + assistant", len(msgs))
	}
}

// TestToolReceiptsRecordWhatTheAgentDid closes the gap named in Amadeus#20: a
// receipt used to say a call happened and what it cost, never which file was
// written or which command ran.
func TestToolReceiptsRecordWhatTheAgentDid(t *testing.T) {
	dir := t.TempDir()
	w := receipt.NewWriter(dir)

	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Bash"})
	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("1", "Bash", `{"command":"go test ./..."}`)}},
		{StopReason: StopEndTurn, Content: "testler geçti"},
	}}
	l := newLoop(t, p, reg, WithReceipts(w))

	if _, err := l.Run(context.Background(), RunRequest{
		SessionID: "s1", AgentID: "hera", AccountID: "ollama-1", Brand: "ollama", Prompt: "test",
	}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("no receipt file written: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var rec receipt.Receipt
	if err := json.Unmarshal([]byte(strings.Split(strings.TrimSpace(string(data)), "\n")[0]), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Result != receipt.ResultToolCall {
		t.Fatalf("Result = %q, want %q", rec.Result, receipt.ResultToolCall)
	}
	if rec.ToolName != "Bash" || !strings.Contains(rec.ToolInput, "go test") {
		t.Fatalf("receipt = %+v, want the tool and its arguments", rec)
	}
	if rec.SessionID != "s1" || rec.AgentID != "hera" {
		t.Fatalf("receipt lost its session/agent: %+v", rec)
	}

	// Tool lines must not inflate the dashboard's call count or cost. Since
	// H2.2a the Run itself writes one turn-level line, which is the turn's
	// single attempt; the tool line still counts only as a tool call.
	summary, err := w.TodaySummary()
	if err != nil {
		t.Fatal(err)
	}
	if summary.AttemptCount != 1 || summary.ToolCallCount != 1 {
		t.Fatalf("summary = %+v, want tool calls counted separately", summary)
	}
}

// TASKS.md item 7's named scenario, run for real rather than simulated: the
// production bash tool actually executes `env` as a subprocess, which
// actually inherits AMADEUS_GATEWAY_TOKEN from this test process's real
// environment - the exact live leak the task names, not a stand-in for it.
// The masked output has to reach the live dashboard event, the receipt AND
// the persisted history/next-turn message - a leak in any one still counts.
func TestToolOutputIsMaskedEverywhereItGoes(t *testing.T) {
	t.Setenv("AMADEUS_GATEWAY_TOKEN", "abcDEF1234567890xyz")

	dir := t.TempDir()
	w := receipt.NewWriter(dir)

	wd, err := tools.NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reg := tools.NewRegistry()
	reg.Register(tools.NewBash(wd))
	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("1", "Bash", `{"command":"env"}`)}},
		{StopReason: StopEndTurn, Content: "bitti"},
	}}
	hist, err := history.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer hist.Close()
	l := newLoop(t, p, reg, WithReceipts(w), WithHistory(hist))

	var events []router.StreamEvent
	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "env dump"}, collect(&events)); err != nil {
		t.Fatalf("Run: %v", err)
	}

	var toolResult *router.StreamEvent
	for i := range events {
		if events[i].Type == "tool_result" {
			toolResult = &events[i]
		}
	}
	if toolResult == nil {
		t.Fatal("no tool_result event")
	}
	if strings.Contains(toolResult.Output, "abcDEF1234567890xyz") {
		t.Fatalf("live event leaked the credential: %q", toolResult.Output)
	}

	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("no receipt file written: %v", err)
	}
	receiptData, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(receiptData), "abcDEF1234567890xyz") {
		t.Fatalf("receipt file leaked the credential: %s", receiptData)
	}

	msgs, err := hist.Session(context.Background(), "s1", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if strings.Contains(m.Content, "abcDEF1234567890xyz") {
			t.Fatalf("persisted history leaked the credential: %+v", m)
		}
	}
}

func TestStreamEventsMatchTheDashboardSchema(t *testing.T) {
	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Read"})
	p := &scriptedProvider{
		turns: []ProviderResult{
			{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("1", "Read", `{"path":"x"}`)}},
			{StopReason: StopEndTurn, Content: "tamam"},
		},
		emit: func(turn int, onEvent func(ProviderEvent)) {
			if turn == 0 {
				onEvent(ProviderEvent{Type: EventThinking, Delta: "düşünüyorum"})
			} else {
				onEvent(ProviderEvent{Type: EventText, Delta: "tamam"})
			}
		},
	}
	l := newLoop(t, p, reg)

	var events []router.StreamEvent
	if _, err := l.Run(context.Background(), RunRequest{Prompt: "x"}, collect(&events)); err != nil {
		t.Fatalf("Run: %v", err)
	}

	// The existing transcript reducer (Amadeus#18) understands exactly these
	// types - reusing them is what lets the native engine render with no
	// frontend change.
	var seen []string
	for _, e := range events {
		seen = append(seen, e.Type)
	}
	for _, want := range []string{"thinking", "tool_use", "tool_result", "text", "done"} {
		found := false
		for _, s := range seen {
			if s == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("event types = %v, missing %q", seen, want)
		}
	}
}

func TestResumeContinuesAnExistingConversation(t *testing.T) {
	p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopEndTurn, Content: "devam"}}}
	l := newLoop(t, p, tools.NewRegistry())

	prior := []Message{
		{Role: RoleUser, Content: "ilk soru"},
		{Role: RoleAssistant, Content: "ilk cevap"},
	}
	res, err := l.Run(context.Background(), RunRequest{Prompt: "ikinci soru", Messages: prior}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	got := p.request(0)
	if len(got.Messages) != 3 {
		t.Fatalf("provider saw %d messages, want the prior conversation plus the new prompt", len(got.Messages))
	}
	if got.Messages[0].Content != "ilk soru" {
		t.Fatalf("prior conversation lost: %+v", got.Messages)
	}
	if len(res.Messages) != 4 {
		t.Fatalf("result carries %d messages, want the full conversation for persistence", len(res.Messages))
	}
}

// TestMessagesRoundTripThroughJSON: a paused session is stored as these
// messages and resumed from them, possibly on a different provider. The shape
// has to survive the round trip intact.
func TestMessagesRoundTripThroughJSON(t *testing.T) {
	original := []Message{
		{Role: RoleUser, Content: "soru"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall("c1", "Bash", `{"command":"ls"}`)}},
		{Role: RoleTool, Content: "çıktı", ToolCallID: "c1", ToolName: "Bash", IsError: true},
	}

	data, err := MarshalMessages(original)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := UnmarshalMessages(data)
	if err != nil {
		t.Fatal(err)
	}

	if len(restored) != len(original) {
		t.Fatalf("got %d messages, want %d", len(restored), len(original))
	}
	if restored[1].ToolCalls[0].Name != "Bash" || string(restored[1].ToolCalls[0].Input) != `{"command":"ls"}` {
		t.Fatalf("tool call lost in the round trip: %+v", restored[1])
	}
	if !restored[2].IsError || restored[2].ToolCallID != "c1" {
		t.Fatalf("tool result lost its linkage: %+v", restored[2])
	}
}

func TestContextCancellationStopsBetweenTools(t *testing.T) {
	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "a"})
	reg.Register(&echoTool{name: "b"})

	ctx, cancel := context.WithCancel(context.Background())
	p := &scriptedProvider{
		turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("1", "a", `{}`), toolCall("2", "b", `{}`),
		}}},
		emit: func(int, func(ProviderEvent)) { cancel() },
	}
	l := newLoop(t, p, reg)

	_, err := l.Run(ctx, RunRequest{Prompt: "x"}, nil)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}
}

func TestDescribeSummarizesTheRun(t *testing.T) {
	cost := 0.1234
	got := RunResult{Turns: 3, ToolCalls: 7, InputTokens: 100, OutputTokens: 200, CostUSD: &cost, StopReason: StopEndTurn}.Describe()

	for _, want := range []string{"3 tur", "7 araç", "100/200", "0.1234"} {
		if !strings.Contains(got, want) {
			t.Fatalf("Describe() = %q, want it to mention %q", got, want)
		}
	}
}

// newPendingStore builds a pending store over a fresh temp directory.
func newPendingStore(t *testing.T) *pending.Store {
	t.Helper()
	s, err := pending.NewStore(filepath.Join(t.TempDir(), "pending"))
	if err != nil {
		t.Fatalf("pending.NewStore: %v", err)
	}
	return s
}

// The conversation has to be on disk WHILE the gate is blocked, not after -
// after is exactly when the process may no longer exist.
func TestPausedRunIsOnDiskWhileTheGateWaits(t *testing.T) {
	store := newPendingStore(t)

	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Write"})

	onDisk := make(chan pending.Session, 1)
	gate := approval.NewGate(approval.AskerFunc(func(_ context.Context, req approval.Request) (approval.Decision, error) {
		// Read the store from inside the wait: this is the only moment the
		// guarantee is actually testable.
		sess, err := store.Load("s1")
		if err != nil {
			t.Errorf("onay beklerken oturum diskte yok: %v", err)
		} else {
			onDisk <- sess
		}
		return approval.DecisionOnce, nil
	}))

	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, Content: "yazıyorum", ToolCalls: []ToolCall{
			toolCall("1", "Write", `{"path":"a.txt","content":"x"}`),
		}},
		{StopReason: StopEndTurn, Content: "bitti"},
	}}
	l := newLoop(t, p, reg, WithGate(gate), WithPending(store), WithModel("qwen3:8b"))

	_, err := l.Run(context.Background(), RunRequest{
		SessionID: "s1", AgentID: "hera", AccountID: "ollama-1", Brand: "ollama",
		WorkDir: "/tmp/work", Prompt: "a.txt yaz",
	}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	select {
	case sess := <-onDisk:
		if sess.ApprovalID == "" {
			t.Error("kaydedilen oturumda onay kimliği yok")
		}
		if sess.AgentID != "hera" || sess.AccountID != "ollama-1" || sess.Brand != "ollama" {
			t.Errorf("yönlendirme alanları eksik: %+v", sess)
		}
		if sess.WorkDir != "/tmp/work" {
			t.Errorf("WorkDir = %q - onaylanan çağrı başka bir kökte sürdürülemez", sess.WorkDir)
		}
		if sess.Model != "qwen3:8b" {
			t.Errorf("Model = %q", sess.Model)
		}
		if sess.PendingCall.Name != "Write" {
			t.Errorf("PendingCall = %+v", sess.PendingCall)
		}
		if sess.Request.Risk != approval.RiskWrite || len(sess.Request.Signatures) == 0 {
			t.Errorf("sınıflandırılmış istek eksik: %+v", sess.Request)
		}
		// The conversation must include the assistant turn that asked for the
		// tool, or a resumed run would re-ask the model instead of continuing.
		msgs, err := UnmarshalMessages(sess.Messages)
		if err != nil {
			t.Fatalf("kaydedilen konuşma çözümlenemedi: %v", err)
		}
		if len(msgs) != 2 || msgs[0].Role != RoleUser || msgs[1].Role != RoleAssistant {
			t.Fatalf("kaydedilen konuşma = %+v", msgs)
		}
		if len(msgs[1].ToolCalls) != 1 || msgs[1].ToolCalls[0].Name != "Write" {
			t.Errorf("araç çağrısı konuşmada yok: %+v", msgs[1])
		}
	default:
		t.Fatal("onay kapısı hiç beklemedi")
	}
}

// A decision retires the file. Leaving it would make a finished run look
// paused forever in the sessions listing.
func TestAnsweredApprovalRetiresThePendingFile(t *testing.T) {
	store := newPendingStore(t)

	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Write"})

	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		return approval.DecisionOnce, nil
	}))

	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("1", "Write", `{"path":"a.txt","content":"x"}`),
		}},
		{StopReason: StopEndTurn, Content: "bitti"},
	}}
	l := newLoop(t, p, reg, WithGate(gate), WithPending(store))

	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "yaz"}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}

	list, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("karar verildikten sonra oturum diskte kaldı: %+v", list)
	}
}

// A deny is still an answer, so the file goes too.
func TestDeniedApprovalAlsoRetiresThePendingFile(t *testing.T) {
	store := newPendingStore(t)

	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Write"})

	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		return approval.DecisionDeny, nil
	}))

	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("1", "Write", `{"path":"a.txt","content":"x"}`),
		}},
		{StopReason: StopEndTurn, Content: "peki"},
	}}
	l := newLoop(t, p, reg, WithGate(gate), WithPending(store))

	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "yaz"}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	list, _ := store.List()
	if len(list) != 0 {
		t.Errorf("reddedilen çağrıdan sonra oturum diskte kaldı: %+v", list)
	}
}

// The interrupted case: the wait ends because the context died, not because a
// human answered. A killed gateway and a closed dashboard look identical from
// disk, and both have to stay resumable - so the file survives.
func TestInterruptedWaitLeavesTheSessionOnDisk(t *testing.T) {
	store := newPendingStore(t)

	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Write"})

	ctx, cancel := context.WithCancel(context.Background())
	gate := approval.NewGate(approval.AskerFunc(func(ctx context.Context, _ approval.Request) (approval.Decision, error) {
		cancel() // stand-in for the process being killed mid-wait
		<-ctx.Done()
		return approval.DecisionDeny, ctx.Err()
	}))

	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("1", "Write", `{"path":"a.txt","content":"x"}`),
		}},
		{StopReason: StopEndTurn, Content: "bitti"},
	}}
	l := newLoop(t, p, reg, WithGate(gate), WithPending(store))

	_, _ = l.Run(ctx, RunRequest{SessionID: "s1", Prompt: "yaz"}, nil)

	sess, err := store.Load("s1")
	if err != nil {
		t.Fatalf("kesilen oturum diskte yok - yeniden başlatma sonrası kurtarılamaz: %v", err)
	}
	if sess.PendingCall.Name != "Write" {
		t.Errorf("PendingCall = %+v", sess.PendingCall)
	}
}

// Calls that never stop for a human must not touch the store at all: a
// read-only tool leaving a pending file would show up as a stuck session.
func TestCallsThatNeverAskWriteNoPendingFile(t *testing.T) {
	store := newPendingStore(t)

	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Read"})
	reg.Register(&echoTool{name: "Bash"})

	asked := 0
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		asked++
		return approval.DecisionDeny, nil
	}), approval.WithPreApproved([]string{"Bash:go test"}))

	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("1", "Read", `{"path":"a.txt"}`),
			toolCall("2", "Bash", `{"command":"go test ./..."}`),
		}},
		{StopReason: StopEndTurn, Content: "bitti"},
	}}
	l := newLoop(t, p, reg, WithGate(gate), WithPending(store))

	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "bak"}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}

	// Nothing was asked, so by construction nothing was ever persisted: the
	// store is only written on the path that is about to block.
	if asked != 0 {
		t.Errorf("salt okuma ve ön-onaylı çağrılar için %d kez soruldu", asked)
	}
	if list, _ := store.List(); len(list) != 0 {
		t.Errorf("çalıştırma sonrası artık dosya: %+v", list)
	}
}

// A blocklisted call is refused without anyone being asked, so nothing waits.
func TestBlocklistedCallWritesNoPendingFile(t *testing.T) {
	store := newPendingStore(t)

	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Bash"})

	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		t.Error("kara listedeki çağrı için soruldu")
		return approval.DecisionDeny, nil
	}))

	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("1", "Bash", `{"command":"rm -rf /"}`),
		}},
		{StopReason: StopEndTurn, Content: "peki"},
	}}
	l := newLoop(t, p, reg, WithGate(gate), WithPending(store))

	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "sil"}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if list, _ := store.List(); len(list) != 0 {
		t.Errorf("kara listedeki çağrı duraklatma dosyası bıraktı: %+v", list)
	}
}

// Wiring stays additive: no store configured means no persistence and no
// crash, the same contract every other collaborator on the Loop has.
func TestPendingIsOptional(t *testing.T) {
	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Write"})

	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		return approval.DecisionOnce, nil
	}))

	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("1", "Write", `{"path":"a.txt","content":"x"}`),
		}},
		{StopReason: StopEndTurn, Content: "bitti"},
	}}
	l := newLoop(t, p, reg, WithGate(gate))

	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "yaz"}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

// A session id the loop cannot name a file for must not stop the run: the
// approval still works, only the resumability is lost.
func TestPendingIsSkippedWithoutASessionID(t *testing.T) {
	store := newPendingStore(t)

	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Write"})

	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		return approval.DecisionOnce, nil
	}))

	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("1", "Write", `{"path":"a.txt","content":"x"}`),
		}},
		{StopReason: StopEndTurn, Content: "bitti"},
	}}
	l := newLoop(t, p, reg, WithGate(gate), WithPending(store))

	if _, err := l.Run(context.Background(), RunRequest{Prompt: "yaz"}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if list, _ := store.List(); len(list) != 0 {
		t.Errorf("oturum kimliği olmadan dosya yazıldı: %+v", list)
	}
}

// Providers require every tool_use in an assistant message to come back with a
// matching tool_result, so a pause has to remember the calls that were still
// queued behind it - otherwise a resumed conversation is one no provider will
// accept.
func TestPausedRunRemembersTheRestOfTheTurn(t *testing.T) {
	store := newPendingStore(t)

	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Write"})
	reg.Register(&echoTool{name: "Read"})

	saved := make(chan pending.Session, 1)
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		if sess, err := store.Load("s1"); err == nil {
			saved <- sess
		}
		return approval.DecisionOnce, nil
	}))

	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("1", "Write", `{"path":"a.txt","content":"x"}`),
			toolCall("2", "Read", `{"path":"a.txt"}`),
		}},
		{StopReason: StopEndTurn, Content: "bitti"},
	}}
	l := newLoop(t, p, reg, WithGate(gate), WithPending(store))

	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "yaz ve oku"}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}

	select {
	case sess := <-saved:
		if len(sess.RemainingCalls) != 1 {
			t.Fatalf("RemainingCalls = %d, want 1: %+v", len(sess.RemainingCalls), sess.RemainingCalls)
		}
		if sess.RemainingCalls[0].Name != "Read" {
			t.Errorf("RemainingCalls[0] = %+v", sess.RemainingCalls[0])
		}
	default:
		t.Fatal("onay kapısı hiç beklemedi")
	}
}

// Resume finishes the turn the pause interrupted: the parked call runs with
// the decision the human gave, the queued calls run normally, and only then
// does the conversation go back to the model.
func TestResumeFinishesTheInterruptedTurn(t *testing.T) {
	reg := tools.NewRegistry()
	writeTool := &echoTool{name: "Write"}
	readTool := &echoTool{name: "Read"}
	reg.Register(writeTool)
	reg.Register(readTool)

	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		t.Error("sürdürülen çağrı için tekrar soruldu - karar zaten verilmişti")
		return approval.DecisionDeny, nil
	}))

	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopEndTurn, Content: "devam ettim"},
	}}
	l := newLoop(t, p, reg, WithGate(gate))

	call := toolCall("1", "Write", `{"path":"a.txt","content":"x"}`)
	prior := []Message{
		{Role: RoleUser, Content: "yaz ve oku"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{call, toolCall("2", "Read", `{"path":"a.txt"}`)}},
	}

	var events []router.StreamEvent
	res, err := l.Resume(context.Background(), ResumeRequest{
		RunRequest: RunRequest{SessionID: "s1", Messages: prior},
		Call:       call,
		Decision:   approval.DecisionOnce,
		Request:    approval.Classify(tools.Call{ID: "1", Name: "Write", Input: call.Input}),
		Remaining:  []ToolCall{toolCall("2", "Read", `{"path":"a.txt"}`)},
	}, collect(&events))
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}

	if writeTool.count() != 1 {
		t.Errorf("onaylanan çağrı çalışmadı (%d kez)", writeTool.count())
	}
	if readTool.count() != 1 {
		t.Errorf("kuyruktaki çağrı çalışmadı (%d kez) - sağlayıcı eksik tool_result'ı reddeder", readTool.count())
	}
	if res.ToolCalls != 2 {
		t.Errorf("ToolCalls = %d, want 2", res.ToolCalls)
	}

	// The conversation handed back to the model must carry a result for every
	// call the assistant asked for.
	var results int
	for _, m := range res.Messages {
		if m.Role == RoleTool {
			results++
		}
	}
	if results != 2 {
		t.Errorf("tool sonucu = %d, want 2: %+v", results, res.Messages)
	}
	var done int
	for _, e := range events {
		if e.Type == "done" {
			done++
		}
	}
	if done != 1 {
		t.Errorf("done event'i = %d, want 1: %+v", done, events)
	}
}

// A deny that arrives late still means deny, and the tool must not run.
func TestResumeHonorsADenyDecision(t *testing.T) {
	reg := tools.NewRegistry()
	writeTool := &echoTool{name: "Write"}
	reg.Register(writeTool)

	gate := approval.NewGate(approval.DenyAll)
	p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopEndTurn, Content: "peki"}}}
	l := newLoop(t, p, reg, WithGate(gate))

	call := toolCall("1", "Write", `{"path":"a.txt","content":"x"}`)
	res, err := l.Resume(context.Background(), ResumeRequest{
		RunRequest: RunRequest{SessionID: "s1", Messages: []Message{
			{Role: RoleUser, Content: "yaz"},
			{Role: RoleAssistant, ToolCalls: []ToolCall{call}},
		}},
		Call:     call,
		Decision: approval.DecisionDeny,
		Request:  approval.Classify(tools.Call{ID: "1", Name: "Write", Input: call.Input}),
	}, nil)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if writeTool.count() != 0 {
		t.Error("reddedilen çağrı sürdürmede çalıştı")
	}

	var denied bool
	for _, m := range res.Messages {
		if m.Role == RoleTool && m.IsError && strings.Contains(m.Content, tools.ClassDenied) {
			denied = true
		}
	}
	if !denied {
		t.Errorf("modele red bildirilmedi: %+v", res.Messages)
	}
}

// "always" answered late has to stay "always". Degrading it to a one-off
// because the answer arrived at a different process would quietly lose a
// permission the user granted.
func TestResumeAppliesTheDecisionsScope(t *testing.T) {
	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Write"})

	asked := 0
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		asked++
		return approval.DecisionDeny, nil
	}))

	// After the resume, the model asks for a second write in the same
	// directory. The session grant from the resumed decision has to cover it.
	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("2", "Write", `{"path":"b.txt","content":"y"}`),
		}},
		{StopReason: StopEndTurn, Content: "bitti"},
	}}
	l := newLoop(t, p, reg, WithGate(gate))

	call := toolCall("1", "Write", `{"path":"a.txt","content":"x"}`)
	if _, err := l.Resume(context.Background(), ResumeRequest{
		RunRequest: RunRequest{SessionID: "s1", Messages: []Message{
			{Role: RoleUser, Content: "yaz"},
			{Role: RoleAssistant, ToolCalls: []ToolCall{call}},
		}},
		Call:     call,
		Decision: approval.DecisionSession,
		Request:  approval.Classify(tools.Call{ID: "1", Name: "Write", Input: call.Input}),
	}, nil); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	if asked != 0 {
		t.Errorf("oturum izni uygulanmadı, %d kez tekrar soruldu", asked)
	}
	if grants := gate.SessionGrants(); len(grants) == 0 {
		t.Error("oturum izni kaydedilmedi")
	}
}

// Every provider announces a tool call while streaming, and execute emits its
// own tool_use just before running it. Forwarding both put two cards on screen
// for one call - in the dashboard and on the terminal alike (found live on
// 2026-09-02 running `amadeus chat` against qwen3:8b).
func TestOneToolCallProducesOneToolUseEvent(t *testing.T) {
	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Read"})

	p := &scriptedProvider{
		turns: []ProviderResult{
			{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("c1", "Read", `{"path":"a.txt"}`)}},
			{StopReason: StopEndTurn, Content: "okudum"},
		},
		emit: func(turn int, onEvent func(ProviderEvent)) {
			if turn == 0 {
				// What a real adapter does as the call streams in.
				onEvent(ProviderEvent{
					Type: EventToolUse, ToolID: "c1", ToolName: "Read",
					Input: json.RawMessage(`{"path":"a.txt"}`),
				})
			}
		},
	}
	l := newLoop(t, p, reg)

	var events []router.StreamEvent
	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "oku"}, collect(&events)); err != nil {
		t.Fatalf("Run: %v", err)
	}

	var uses, results int
	for _, e := range events {
		switch e.Type {
		case "tool_use":
			uses++
		case "tool_result":
			results++
		}
	}
	if uses != 1 {
		t.Errorf("tool_use = %d, want 1: %+v", uses, events)
	}
	// The surviving event is the one paired with a result, which is what the
	// transcript reducer matches on.
	if results != 1 {
		t.Errorf("tool_result = %d, want 1", results)
	}
}

// Text and thinking still stream through from the provider - only tool_use is
// dropped.
func TestProviderTextAndThinkingStillReachTheStream(t *testing.T) {
	p := &scriptedProvider{
		turns: []ProviderResult{{StopReason: StopEndTurn, Content: "bitti"}},
		emit: func(turn int, onEvent func(ProviderEvent)) {
			onEvent(ProviderEvent{Type: EventThinking, Delta: "düşünüyorum"})
			onEvent(ProviderEvent{Type: EventText, Delta: "cevap"})
		},
	}
	l := newLoop(t, p, tools.NewRegistry())

	var events []router.StreamEvent
	if _, err := l.Run(context.Background(), RunRequest{Prompt: "selam"}, collect(&events)); err != nil {
		t.Fatalf("Run: %v", err)
	}

	var sawThinking, sawText bool
	for _, e := range events {
		if e.Type == "thinking" && e.Delta == "düşünüyorum" {
			sawThinking = true
		}
		if e.Type == "text" && e.Delta == "cevap" {
			sawText = true
		}
	}
	if !sawThinking || !sawText {
		t.Errorf("düşünme/metin akmadı: %+v", events)
	}
}

// The receipt records the decision that was actually made, not just whether
// the call passed. Flattening "always" and a pre-approved night-task signature
// into one "allowed" would erase exactly the distinction an audit exists for
// (Amadeus#20 AC 6).
func TestReceiptRecordsTheRealDecision(t *testing.T) {
	dir := t.TempDir()
	writer := receipt.NewWriter(dir)

	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Write"})
	reg.Register(&echoTool{name: "Read"})
	reg.Register(&echoTool{name: "Bash"})

	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		return approval.DecisionAlways, nil
	}), approval.WithPreApproved([]string{"Bash:go test"}))

	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("1", "Read", `{"path":"a.txt"}`),                          // hiç sorulmaz
			toolCall("2", "Bash", `{"command":"go test ./..."}`),               // ön-onaylı
			toolCall("3", "Write", `{"path":"a.txt","content":"x"}`),           // insan "always" dedi
			toolCall("4", "Bash", `{"command":"rm -rf / --no-preserve-root"}`), // kara liste
		}},
		{StopReason: StopEndTurn, Content: "bitti"},
	}}
	l := newLoop(t, p, reg, WithGate(gate), WithReceipts(writer))

	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "x"}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("makbuz yazılmadı: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	got := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var r struct {
			ToolName     string `json:"tool_name"`
			ToolInput    string `json:"tool_input"`
			ToolDecision string `json:"tool_decision"`
		}
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("makbuz satırı çözümlenemedi: %v", err)
		}
		got[r.ToolName+"|"+r.ToolInput[:min(len(r.ToolInput), 20)]] = r.ToolDecision
	}

	want := map[string]string{
		"Read":  string(approval.DecisionAuto),   // salt okuma - kimse sorulmadı
		"Write": string(approval.DecisionAlways), // insanın gerçek cevabı
	}
	for tool, decision := range want {
		var found string
		for k, v := range got {
			if strings.HasPrefix(k, tool+"|") {
				found = v
			}
		}
		if found != decision {
			t.Errorf("%s kararı = %q, want %q (tüm satırlar: %v)", tool, found, decision, got)
		}
	}

	// bash appears twice with different outcomes: pre-approved, then blocked.
	var bashDecisions []string
	for k, v := range got {
		if strings.HasPrefix(k, "Bash|") {
			bashDecisions = append(bashDecisions, v)
		}
	}
	if len(bashDecisions) != 2 {
		t.Fatalf("bash satırı = %d, want 2: %v", len(bashDecisions), got)
	}
	sawAuto, sawBlocked := false, false
	for _, d := range bashDecisions {
		switch approval.Decision(d) {
		case approval.DecisionAuto:
			sawAuto = true
		case approval.DecisionBlocked:
			sawBlocked = true
		}
	}
	if !sawAuto {
		t.Errorf("ön-onaylı çağrı 'auto' olarak kaydedilmedi: %v", bashDecisions)
	}
	if !sawBlocked {
		t.Errorf("kara liste reddi 'blocked' olarak kaydedilmedi: %v", bashDecisions)
	}
}

// TestTokenCountersAreSummedAcrossTurns: the run's usage is the sum of every
// provider call, cache counters included.
func TestTokenCountersAreSummedAcrossTurns(t *testing.T) {
	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Read"})

	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("c1", "Read", `{"x":"a"}`)},
			InputTokens: 10, OutputTokens: 3, CacheReadInputTokens: 0, CacheCreationInputTokens: 900},
		{StopReason: StopEndTurn, Content: "tamam",
			InputTokens: 4, OutputTokens: 6, CacheReadInputTokens: 900, CacheCreationInputTokens: 50},
	}}
	l := newLoop(t, p, reg)

	res, err := l.Run(context.Background(), RunRequest{Prompt: "oku"}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.InputTokens != 14 || res.OutputTokens != 9 {
		t.Errorf("tokens = %d/%d, want 14/9", res.InputTokens, res.OutputTokens)
	}
	if res.CacheReadInputTokens != 900 || res.CacheCreationInputTokens != 950 {
		t.Errorf("cache = read %d / write %d, want 900/950",
			res.CacheReadInputTokens, res.CacheCreationInputTokens)
	}
}
