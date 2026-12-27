package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/history"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// ctxProvider is a fake model with a context window. It keeps a deep copy of
// every request, counts a request's "real" size as bytes/4 (fewer tokens than
// the loop's pessimistic bytes/3 estimate, as a real tokenizer would), refuses
// a request over limit with an Anthropic-shaped overflow error, and reports
// the real size as InputTokens unless the script sets its own counters.
type ctxProvider struct {
	mu        sync.Mutex
	window    int // what ContextWindow answers; 0 = unknown
	limit     int // server-side limit in real tokens; 0 = none
	reqs      []ProviderRequest
	kinds     []string // "normal" | "summary" | "overflow:normal" | "overflow:summary"
	normal    int
	summaries int
	// turn answers the n-th accepted normal request (0-based).
	turn func(n int, req ProviderRequest) (ProviderResult, error)
	// summary answers the n-th summary request (0-based, overflows included).
	summary func(n int, req ProviderRequest, onEvent func(ProviderEvent)) (ProviderResult, error)
	// keepUsage leaves the script's counters as they are.
	keepUsage bool
}

func (p *ctxProvider) ContextWindow(string) int { return p.window }

func isSummaryRequest(req ProviderRequest) bool {
	n := len(req.Messages)
	// HasPrefix: a conversation that loaded skills gets one more line
	// (compactSummarySkillNote).
	return n > 0 && req.Messages[n-1].Role == RoleUser && strings.HasPrefix(req.Messages[n-1].Content, compactSummaryInstruction)
}

func realTokens(req ProviderRequest) int {
	n := len(req.System)
	for _, t := range req.Tools {
		n += len(t.Name) + len(t.Description) + len(t.Parameters)
	}
	for _, m := range req.Messages {
		n += messageBytes(m)
	}
	return n / 4
}

func overflowError() error {
	return HTTPError(http.StatusBadRequest, nil, errors.New(
		`anthropic: HTTP 400: {"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}`))
}

func (p *ctxProvider) Complete(_ context.Context, req ProviderRequest, onEvent func(ProviderEvent)) (ProviderResult, error) {
	data, _ := json.Marshal(req)
	var copied ProviderRequest
	_ = json.Unmarshal(data, &copied)
	summary := isSummaryRequest(req)
	real := realTokens(req)

	p.mu.Lock()
	p.reqs = append(p.reqs, copied)
	kind := "normal"
	if summary {
		kind = "summary"
	}
	if p.limit > 0 && real > p.limit {
		p.kinds = append(p.kinds, "overflow:"+kind)
		if summary {
			p.summaries++
		}
		p.mu.Unlock()
		return ProviderResult{}, overflowError()
	}
	p.kinds = append(p.kinds, kind)
	var n int
	if summary {
		n = p.summaries
		p.summaries++
	} else {
		n = p.normal
		p.normal++
	}
	p.mu.Unlock()

	var (
		res ProviderResult
		err error
	)
	switch {
	case summary && p.summary != nil:
		res, err = p.summary(n, req, onEvent)
	case summary:
		res = ProviderResult{StopReason: StopEndTurn, Content: "ÖZET: kullanıcı dosyaları okutup inceletti."}
	case p.turn != nil:
		res, err = p.turn(n, req)
	default:
		res = ProviderResult{StopReason: StopEndTurn, Content: "bitti"}
	}
	if err == nil && !p.keepUsage && res.InputTokens == 0 {
		res.InputTokens, res.OutputTokens = real, len(res.Content)/4+1
	}
	return res, err
}

func (p *ctxProvider) snapshot() ([]ProviderRequest, []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]ProviderRequest(nil), p.reqs...), append([]string(nil), p.kinds...)
}

// bigTool returns output of a fixed size; parallel-safe when par is set.
type bigTool struct {
	name string
	size int
	par  bool
	mu   sync.Mutex
	n    int
}

func (b *bigTool) Name() string { return b.name }
func (b *bigTool) Schema() tools.Schema {
	return tools.Schema{Name: b.name, Description: "test", Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (b *bigTool) Execute(context.Context, json.RawMessage) tools.Result {
	b.mu.Lock()
	b.n++
	b.mu.Unlock()
	return tools.Ok(strings.Repeat("ç", b.size/2))
}
func (b *bigTool) ParallelSafe() bool { return b.par }
func (b *bigTool) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.n
}

func bigRegistry(size int, par bool) (*tools.Registry, *bigTool) {
	reg := tools.NewRegistry()
	bt := &bigTool{name: "Read", size: size, par: par}
	reg.Register(bt)
	reg.Register(&echoTool{name: "Write"})
	return reg, bt
}

// validConversation is the "a provider accepts it" check every compaction
// output must pass: the first message is the user's; every tool result
// answers a call of the assistant message right before its run of results,
// once; and every call is answered before the next non-tool message (a
// trailing assistant may still wait for its results when allowPending).
func validConversation(msgs []Message, allowPending bool) error {
	if len(msgs) == 0 {
		return errors.New("empty conversation")
	}
	if msgs[0].Role != RoleUser {
		return fmt.Errorf("first message is %q", msgs[0].Role)
	}
	var open map[string]bool
	for i, m := range msgs {
		switch m.Role {
		case RoleTool:
			if open == nil || !open[m.ToolCallID] {
				return fmt.Errorf("message %d: result %q answers no open call", i, m.ToolCallID)
			}
			delete(open, m.ToolCallID)
		default:
			if len(open) > 0 {
				return fmt.Errorf("message %d: calls %v left unanswered", i, open)
			}
			open = nil
			if m.Role == RoleAssistant && len(m.ToolCalls) > 0 {
				open = map[string]bool{}
				for _, c := range m.ToolCalls {
					open[c.ID] = true
				}
			}
		}
	}
	if len(open) > 0 && !allowPending {
		return fmt.Errorf("trailing calls %v unanswered", open)
	}
	return nil
}

// requestsAreCompactedOrExtended: Tools and System never change, and each
// normal request either extends the previous normal one or follows a
// compaction (a summary request in between, or a conversation that starts
// with a summary block / carries a new placeholder).
func requestsAreCompactedOrExtended(t *testing.T, reqs []ProviderRequest, kinds []string) {
	t.Helper()
	tools0, _ := json.Marshal(reqs[0].Tools)
	var prev *ProviderRequest
	compactedSince := false
	for i := range reqs {
		ts, _ := json.Marshal(reqs[i].Tools)
		if !bytes.Equal(ts, tools0) || reqs[i].System != reqs[0].System {
			t.Fatalf("request %d changed Tools or System", i+1)
		}
		if kinds[i] != "normal" {
			compactedSince = true
			continue
		}
		if err := validConversation(reqs[i].Messages, false); err != nil {
			t.Fatalf("request %d sent an invalid conversation: %v", i+1, err)
		}
		if prev != nil {
			extends := len(reqs[i].Messages) > len(prev.Messages) &&
				reflect.DeepEqual(reqs[i].Messages[:len(prev.Messages)], prev.Messages)
			if !extends && !compactedSince && !strings.HasPrefix(reqs[i].Messages[0].Content, compactSummaryHeader) &&
				!containsPlaceholder(reqs[i].Messages) {
				t.Fatalf("request %d neither extends the previous one nor follows a compaction", i+1)
			}
		}
		prev = &reqs[i]
		compactedSince = false
	}
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

func containsPlaceholder(msgs []Message) bool {
	for _, m := range msgs {
		if strings.HasPrefix(m.Content, prunedToolResultPrefix) {
			return true
		}
	}
	return false
}

func eventTypesOf(events []router.StreamEvent) []string {
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, e.Type)
	}
	return out
}

func countType(events []router.StreamEvent, typ string) int {
	n := 0
	for _, e := range events {
		if e.Type == typ {
			n++
		}
	}
	return n
}

// longTurns scripts n tool-calling turns with long assistant text, then an
// answer.
func longTurns(n, textBytes int) func(int, ProviderRequest) (ProviderResult, error) {
	return func(i int, _ ProviderRequest) (ProviderResult, error) {
		if i >= n {
			return ProviderResult{StopReason: StopEndTurn, Content: "tamam, bitti"}, nil
		}
		return ProviderResult{
			StopReason: StopToolUse,
			Content:    fmt.Sprintf("adım %d: ", i) + strings.Repeat("d", textBytes),
			ToolCalls:  []ToolCall{toolCall(fmt.Sprintf("c%d", i), "Read", fmt.Sprintf(`{"path":"f%d"}`, i))},
		}, nil
	}
}

// Criterion 1, end to end: a run that fills a small window compacts, finishes
// without an error, every request after the compaction carries the compacted
// prefix and only grows at the end, and the session's next Run works too.
func TestCompactRunThatFillsTheWindowCarriesOn(t *testing.T) {
	reg, _ := bigRegistry(1500, false)
	p := &ctxProvider{window: 8000, limit: 8000, turn: longTurns(14, 1200)}
	ledger := NewContextLedger()
	l := newLoop(t, p, reg, WithMaxTokens(1000), WithSystemPrompt("SYS"), WithContextLedger(ledger))

	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "dosyaları incele"}, collect(&events))
	if err != nil {
		t.Fatalf("Run: %v (events %v)", err, eventTypesOf(events))
	}
	if res.StopReason != StopEndTurn {
		t.Fatalf("StopReason = %q", res.StopReason)
	}
	reqs, kinds := p.snapshot()
	if p.summaries == 0 || countType(events, "compact") == 0 || countType(events, "compacting") == 0 {
		t.Fatalf("no compaction: kinds %v events %v", kinds, eventTypesOf(events))
	}
	for _, k := range kinds {
		if strings.HasPrefix(k, "overflow") {
			t.Fatalf("a request overflowed the window: %v", kinds)
		}
	}
	requestsAreCompactedOrExtended(t, reqs, kinds)
	if err := validConversation(res.Messages, false); err != nil {
		t.Fatalf("result conversation: %v", err)
	}
	if !strings.HasPrefix(res.Messages[0].Content, compactSummaryHeader) {
		t.Fatalf("result does not start with the summary: %.80q", res.Messages[0].Content)
	}
	// The summary's text and thinking never reached the stream.
	for _, e := range events {
		if e.Type == "text" && strings.Contains(e.Delta, "ÖZET") {
			t.Fatal("summary text was streamed to the user")
		}
	}

	// Next Run of the same session, on a fresh Loop sharing the ledger.
	p.turn = longTurns(1, 100)
	before := len(reqs)
	l2 := newLoop(t, p, reg, WithMaxTokens(1000), WithSystemPrompt("SYS"), WithContextLedger(ledger))
	res2, err := l2.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "devam", Messages: res.Messages}, nil)
	if err != nil {
		t.Fatalf("second Run: %v", err)
	}
	reqs, kinds = p.snapshot()
	first := reqs[before]
	if kinds[before] != "normal" || !reflect.DeepEqual(first.Messages[:len(res.Messages)], res.Messages) {
		t.Fatalf("second Run's first request does not extend the compacted conversation (kind %s)", kinds[before])
	}
	if err := validConversation(res2.Messages, false); err != nil {
		t.Fatal(err)
	}
}

// storedConversation builds n finished turns: a short assistant line, one
// Read call and a big result each.
func storedConversation(n, resultBytes, textBytes int) []Message {
	msgs := []Message{{Role: RoleUser, Content: "projeyi incele"}}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("old%d", i)
		msgs = append(msgs,
			Message{Role: RoleAssistant, Content: strings.Repeat("a", textBytes), ToolCalls: []ToolCall{toolCall(id, "Read", `{"path":"x"}`)}},
			Message{Role: RoleTool, ToolCallID: id, ToolName: "Read", Content: strings.Repeat("r", resultBytes)},
		)
	}
	return append(msgs, Message{Role: RoleAssistant, Content: "inceledim"})
}

// Criterion 1, locked session: a stored conversation larger than the window
// is compacted BEFORE the first request, so the session opens again. The
// summary request over the whole conversation does not fit either; the
// pruned form does.
func TestCompactLockedSessionOpensBeforeTheFirstRequest(t *testing.T) {
	reg, _ := bigRegistry(100, false)
	p := &ctxProvider{window: 8000, limit: 8000}
	l := newLoop(t, p, reg, WithMaxTokens(1000))
	stored := storedConversation(30, 3000, 300)
	if realTokens(ProviderRequest{Messages: stored}) <= p.limit {
		t.Fatal("test setup: stored conversation must exceed the window")
	}

	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "devam et", Messages: stored}, collect(&events))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	_, kinds := p.snapshot()
	want := []string{"overflow:summary", "summary", "normal"}
	if !reflect.DeepEqual(kinds, want) {
		t.Fatalf("requests = %v, want %v", kinds, want)
	}
	if got := eventTypesOf(events); got[0] != "compacting" || got[1] != "compact" {
		t.Fatalf("events = %v: compaction must come before anything else", got)
	}
	if !strings.HasPrefix(res.Messages[0].Content, compactSummaryHeader) || res.Messages[len(res.Messages)-2].Content != "devam et" {
		t.Fatalf("result = %+v", res.Messages)
	}
	if err := validConversation(res.Messages, false); err != nil {
		t.Fatal(err)
	}
}

// scriptedRun drives the same multi-turn script on a provider and returns its
// requests as JSON.
func scriptedRunJSON(t *testing.T, window int) ([]byte, []router.StreamEvent) {
	t.Helper()
	reg, _ := bigRegistry(600, false)
	p := &ctxProvider{window: window, turn: longTurns(4, 200)}
	l := newLoop(t, p, reg, WithSystemPrompt("SYS"), WithMaxTokens(1000))
	var events []router.StreamEvent
	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "q"}, collect(&events)); err != nil {
		t.Fatal(err)
	}
	reqs, _ := p.snapshot()
	data, _ := json.Marshal(reqs)
	return data, events
}

// Below the threshold nothing changes: the requests are byte-for-byte the
// ones a Loop with no known window sends, and no compaction event appears.
func TestCompactBelowThresholdChangesNothing(t *testing.T) {
	plain, plainEvents := scriptedRunJSON(t, 0)
	windowed, events := scriptedRunJSON(t, 1_000_000)
	if !bytes.Equal(plain, windowed) {
		t.Fatal("a known, roomy window changed the requests")
	}
	if countType(events, "compacting")+countType(events, "compact") != 0 {
		t.Fatalf("events = %v", eventTypesOf(events))
	}
	// done carries the context fill only when the window is known.
	last := events[len(events)-1]
	if last.Type != "done" || last.ContextWindow != 1_000_000 || last.ContextTokens <= 0 {
		t.Fatalf("done = %+v", last)
	}
	if d := plainEvents[len(plainEvents)-1]; d.ContextTokens != 0 || d.ContextWindow != 0 {
		t.Fatalf("done without a window = %+v", d)
	}
}

// done reports the last request's input total (input + cache read + cache
// write), not the run's sum.
func TestDoneCarriesTheLastRequestsContextFill(t *testing.T) {
	reg, _ := bigRegistry(10, false)
	p := &ctxProvider{window: 200_000, keepUsage: true, turn: func(n int, _ ProviderRequest) (ProviderResult, error) {
		if n == 0 {
			return ProviderResult{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("1", "Read", `{}`)},
				InputTokens: 10, CacheCreationInputTokens: 900, OutputTokens: 5}, nil
		}
		return ProviderResult{StopReason: StopEndTurn, Content: "ok", InputTokens: 7, CacheReadInputTokens: 900,
			CacheCreationInputTokens: 30, OutputTokens: 3}, nil
	}}
	l := newLoop(t, p, reg)
	var events []router.StreamEvent
	if _, err := l.Run(context.Background(), RunRequest{Prompt: "q"}, collect(&events)); err != nil {
		t.Fatal(err)
	}
	done := events[len(events)-1]
	if done.ContextTokens != 937 || done.ContextWindow != 200_000 || done.InputTokens != 17 {
		t.Fatalf("done = %+v", done)
	}
}

// When pruning alone reaches the target, no model is asked for anything.
func TestCompactPruningAloneSendsNoSummaryRequest(t *testing.T) {
	reg, _ := bigRegistry(3000, false)
	p := &ctxProvider{window: 8000, limit: 8000, turn: longTurns(12, 20)}
	l := newLoop(t, p, reg, WithMaxTokens(1000))
	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "oku"}, collect(&events))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	reqs, kinds := p.snapshot()
	if p.summaries != 0 {
		t.Fatalf("summary requests sent: %v", kinds)
	}
	if countType(events, "compact") == 0 || !containsPlaceholder(res.Messages) {
		t.Fatal("expected a pruning compaction")
	}
	requestsAreCompactedOrExtended(t, reqs, kinds)
}

func TestPruneToolResults(t *testing.T) {
	spill := "[... 900 satır (40 000 karakter) atlandı, 41. satırdan başlayarak; tam çıktı: /s/bash-1-ab.log — Read ile offset/limit vererek oku]"
	msgs := []Message{
		{Role: RoleUser, Content: "başla"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall("a", "Bash", `{}`), toolCall("b", "Read", `{}`)}},
		{Role: RoleTool, ToolCallID: "a", ToolName: "Bash", Content: strings.Repeat("x", 3000) + "\n" + spill + "\nson", IsError: true},
		{Role: RoleTool, ToolCallID: "b", ToolName: "Read", Content: "kısa"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall("c", "Read", `{}`)}},
		{Role: RoleTool, ToolCallID: "c", ToolName: "Read", Content: strings.Repeat("y", 3000)},
		{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall("d", "Read", `{}`)}},
		{Role: RoleTool, ToolCallID: "d", ToolName: "Read", Content: strings.Repeat("z", 3000)},
	}
	orig := append([]Message(nil), msgs...)
	keep := estimateMessage(msgs[7], mediaCost{}) // exactly the newest result
	out, changed := pruneToolResults(msgs, keep, 0, mediaCost{})
	if !changed {
		t.Fatal("nothing pruned")
	}
	if !reflect.DeepEqual(msgs, orig) {
		t.Fatal("input was modified")
	}
	if out[7].Content != msgs[7].Content {
		t.Fatal("the newest result within the budget was pruned")
	}
	if out[3].Content != "kısa" {
		t.Fatal("a short result was pruned")
	}
	for _, i := range []int{2, 5} {
		if !strings.HasPrefix(out[i].Content, prunedToolResultPrefix) {
			t.Fatalf("message %d not pruned: %.60q", i, out[i].Content)
		}
		if out[i].ToolCallID != msgs[i].ToolCallID || out[i].ToolName != msgs[i].ToolName || out[i].IsError != msgs[i].IsError {
			t.Fatalf("message %d lost its identity: %+v", i, out[i])
		}
	}
	if want := fmt.Sprintf("[Amadeus: eski araç sonucu budandı — Bash, %d bayt; içerik bağlamdan çıkarıldı, gerekirse aracı yeniden çağır]\n", len(msgs[2].Content)) + spill; out[2].Content != want {
		t.Fatalf("placeholder =\n%s\nwant\n%s", out[2].Content, want)
	}
	if !reflect.DeepEqual(out[1].ToolCalls, msgs[1].ToolCalls) {
		t.Fatal("assistant ToolCalls changed")
	}
	if err := validConversation(out, false); err != nil {
		t.Fatal(err)
	}
	// Idempotent: pruning the pruned conversation, even harder, changes
	// nothing more - placeholders do not pile up.
	again, changedAgain := pruneToolResults(out, keep, 0, mediaCost{})
	if changedAgain || !reflect.DeepEqual(again, out) {
		t.Fatal("second pruning changed the conversation")
	}
	all, _ := pruneToolResults(out, 0, 0, mediaCost{})
	if strings.Count(all[2].Content, prunedToolResultPrefix) != 1 {
		t.Fatal("placeholder pruned again")
	}
}

// The summary request extends the previous request (same System, same Tools,
// the conversation as a prefix): a prompt-cache hit. Its tool calls are never
// run, its streamed text never reaches the user, its tokens are counted, and
// the request log records it apart from loop turns.
func TestCompactSummaryRequestIsCacheFriendlyAndSilent(t *testing.T) {
	reg, bt := bigRegistry(1500, false)
	rec := &memRecorder{}
	cost := 0.5
	p := &ctxProvider{window: 8000, turn: longTurns(14, 1200),
		summary: func(_ int, _ ProviderRequest, onEvent func(ProviderEvent)) (ProviderResult, error) {
			onEvent(ProviderEvent{Type: EventText, Delta: "GİZLİ ÖZET"})
			onEvent(ProviderEvent{Type: EventThinking, Delta: "GİZLİ DÜŞÜNCE"})
			return ProviderResult{StopReason: StopToolUse, Content: "ÖZET metni",
				ToolCalls:   []ToolCall{toolCall("sx", "Read", `{}`)},
				InputTokens: 1000, OutputTokens: 77, CostUSD: &cost}, nil
		}}
	l := newLoop(t, p, reg, WithMaxTokens(1000), WithSystemPrompt("SYS"), WithRequestRecorder(rec))
	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "q"}, collect(&events))
	if err != nil {
		t.Fatal(err)
	}
	reqs, kinds := p.snapshot()
	si := -1
	for i, k := range kinds {
		if k == "summary" {
			si = i
			break
		}
	}
	if si < 1 {
		t.Fatalf("kinds = %v", kinds)
	}
	prev, sum := reqs[si-1], reqs[si]
	pt, _ := json.Marshal(prev.Tools)
	st, _ := json.Marshal(sum.Tools)
	if !bytes.Equal(pt, st) || prev.System != sum.System {
		t.Fatal("summary request changed Tools or System")
	}
	pm, _ := json.Marshal(prev.Messages)
	sm, _ := json.Marshal(sum.Messages[:len(prev.Messages)])
	if !bytes.Equal(pm, sm) {
		t.Fatal("summary request does not start with the previous request's messages")
	}
	if sum.MaxTokens != compactSummaryMaxTokens {
		t.Fatalf("summary MaxTokens = %d", sum.MaxTokens)
	}
	if bt.count() != p.normal-1 {
		t.Fatalf("Read ran %d times for %d tool turns: the summary's tool call was executed", bt.count(), p.normal-1)
	}
	for _, e := range events {
		if strings.Contains(e.Delta, "GİZLİ") {
			t.Fatalf("summary event reached the stream: %+v", e)
		}
	}
	if res.CostUSD == nil || *res.CostUSD < 0.5 || res.OutputTokens < 77 {
		t.Fatalf("summary usage not counted: %+v", res)
	}
	turnSeqs := rec.turnSeqs()
	if len(turnSeqs) != len(reqs) || turnSeqs[si] != 0 || turnSeqs[si-1] == 0 {
		t.Fatalf("recorded turn seqs = %v (summary at %d)", turnSeqs, si)
	}
}

// memRecorder is a RequestRecorder that keeps records in memory.
type memRecorder struct {
	mu   sync.Mutex
	recs []RequestRecord
}

func (m *memRecorder) RecordRequest(_ context.Context, rec RequestRecord) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recs = append(m.recs, rec)
	return fmt.Sprint(len(m.recs)), nil
}
func (m *memRecorder) RecordResponse(context.Context, string, ResponseRecord) error { return nil }
func (m *memRecorder) turnSeqs() []int {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]int, len(m.recs))
	for i, r := range m.recs {
		out[i] = r.TurnSeq
	}
	return out
}

// A transient failure of the summary request is retried by the normal policy.
func TestCompactSummaryRetriesATransientFailure(t *testing.T) {
	reg, _ := bigRegistry(1500, false)
	p := &ctxProvider{window: 8000, turn: longTurns(8, 1200),
		summary: func(n int, _ ProviderRequest, _ func(ProviderEvent)) (ProviderResult, error) {
			if n == 0 {
				return ProviderResult{}, HTTPError(http.StatusServiceUnavailable, nil, errors.New("HTTP 503"))
			}
			return ProviderResult{StopReason: StopEndTurn, Content: "ÖZET"}, nil
		}}
	l := newLoop(t, p, reg, WithMaxTokens(1000),
		WithRetryPolicy(RetryPolicy{MaxRetries: 2, Sleep: func(context.Context, time.Duration) error { return nil }}))
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "q"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.ProviderRetries != 1 || !strings.HasPrefix(res.Messages[0].Content, compactSummaryHeader) {
		t.Fatalf("retries = %d, first = %.40q", res.ProviderRetries, res.Messages[0].Content)
	}
}

// Criterion 2: every way compaction can fail to make room stops the run with
// context_full, a valid conversation, and exactly the requests expected - no
// loop, no second summary, no silent truncation.
func TestCompactStopsWhenNoRoomCanBeMade(t *testing.T) {
	checkStop := func(t *testing.T, res RunResult, err error, events []router.StreamEvent, wantReason string) {
		t.Helper()
		if !errors.Is(err, ErrContextFull) || res.StopReason != StopContextFull {
			t.Fatalf("err = %v, StopReason = %q", err, res.StopReason)
		}
		if !strings.Contains(err.Error(), wantReason) {
			t.Fatalf("err = %v, want reason %q", err, wantReason)
		}
		if last := events[len(events)-1]; last.Type != "error" || !strings.Contains(last.Message, "bağlam penceresi dolu") {
			t.Fatalf("last event = %+v", last)
		}
		if verr := validConversation(res.Messages, false); verr != nil {
			t.Fatalf("returned conversation invalid: %v", verr)
		}
	}

	t.Run("nothing to prune or summarize", func(t *testing.T) {
		reg, _ := bigRegistry(10, false)
		p := &ctxProvider{window: 8000}
		l := newLoop(t, p, reg, WithMaxTokens(1000))
		var events []router.StreamEvent
		res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: strings.Repeat("ü", 15000)}, collect(&events))
		checkStop(t, res, err, events, "budamak yetmedi")
		if _, kinds := p.snapshot(); len(kinds) != 0 {
			t.Fatalf("requests sent: %v", kinds)
		}
	})

	t.Run("still above the threshold after a summary", func(t *testing.T) {
		reg, _ := bigRegistry(10, false)
		p := &ctxProvider{window: 8000}
		l := newLoop(t, p, reg, WithMaxTokens(1000))
		var events []router.StreamEvent
		res, err := l.Run(context.Background(), RunRequest{SessionID: "s1",
			Messages: []Message{{Role: RoleUser, Content: "önce"}, {Role: RoleAssistant, Content: strings.Repeat("a", 6000)}},
			Prompt:   strings.Repeat("ü", 15000)}, collect(&events))
		checkStop(t, res, err, events, "eşiğin üstünde")
		if _, kinds := p.snapshot(); !reflect.DeepEqual(kinds, []string{"summary"}) {
			t.Fatalf("requests = %v", kinds)
		}
		if !strings.HasPrefix(res.Messages[0].Content, compactSummaryHeader) {
			t.Fatal("the smallest conversation reached was not returned")
		}
	})

	t.Run("overflow right after a compaction", func(t *testing.T) {
		reg, _ := bigRegistry(10, false)
		p := &ctxProvider{window: 8000, turn: func(int, ProviderRequest) (ProviderResult, error) {
			return ProviderResult{}, overflowError()
		}}
		l := newLoop(t, p, reg, WithMaxTokens(1000))
		var events []router.StreamEvent
		res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "devam",
			Messages: storedConversation(12, 50, 1500)}, collect(&events))
		checkStop(t, res, err, events, "hemen ardından")
		if _, kinds := p.snapshot(); !reflect.DeepEqual(kinds, []string{"summary", "normal"}) {
			t.Fatalf("requests = %v", kinds)
		}
	})

	t.Run("summary fails and pruning is not enough", func(t *testing.T) {
		reg, _ := bigRegistry(10, false)
		p := &ctxProvider{window: 8000, summary: func(int, ProviderRequest, func(ProviderEvent)) (ProviderResult, error) {
			return ProviderResult{StopReason: StopEndTurn, Content: "  "}, nil
		}}
		l := newLoop(t, p, reg, WithMaxTokens(1000))
		var events []router.StreamEvent
		stored := storedConversation(12, 50, 1500)
		res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "devam", Messages: stored}, collect(&events))
		checkStop(t, res, err, events, "boş özet")
		if _, kinds := p.snapshot(); !reflect.DeepEqual(kinds, []string{"summary"}) {
			t.Fatalf("requests = %v", kinds)
		}
		if len(res.Messages) != len(stored)+1 {
			t.Fatalf("conversation changed although nothing could be compacted: %d messages", len(res.Messages))
		}
	})

	t.Run("two compactions without a request in between", func(t *testing.T) {
		reg, _ := bigRegistry(10, false)
		p := &ctxProvider{window: 8000}
		l := newLoop(t, p, reg, WithMaxTokens(1000))
		msgs := storedConversation(12, 50, 1500)
		cs := l.newContextState("s1", msgs)
		cs.justCompacted = true
		var usage RunResult
		_, err := l.maybeCompact(context.Background(), RunRequest{SessionID: "s1"}, cs, "", l.schemas(context.Background(), cs.window), msgs, &usage, nil)
		if !errors.Is(err, ErrContextFull) || !strings.Contains(err.Error(), "iki sıkıştırma") {
			t.Fatalf("err = %v", err)
		}
		if _, kinds := p.snapshot(); len(kinds) != 0 {
			t.Fatalf("requests = %v", kinds)
		}
	})
}

// A long run with model requests in between may compact several times.
func TestCompactManyTimesInOneLongRun(t *testing.T) {
	reg, _ := bigRegistry(1500, false)
	p := &ctxProvider{window: 8000, limit: 8000, turn: longTurns(40, 1200)}
	l := newLoop(t, p, reg, WithMaxTokens(1000))
	var events []router.StreamEvent
	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "q"}, collect(&events)); err != nil {
		t.Fatal(err)
	}
	if n := countType(events, "compact"); n < 2 {
		t.Fatalf("%d compactions in a 40-turn run", n)
	}
	reqs, kinds := p.snapshot()
	requestsAreCompactedOrExtended(t, reqs, kinds)
}

// Reactive path: with no known window, an overflow refusal compacts and the
// request is resent exactly once. When pruning alone halves the context no
// model is asked; otherwise the summary request starts from the pruned
// conversation (the unpruned one was just refused) and falls back to pruning
// every tool result when that does not fit either.
func TestCompactReactsToAnOverflowOnce(t *testing.T) {
	for _, tc := range []struct {
		name      string
		limit     int
		textBytes int
		want      []string
	}{
		{"pruning is enough", 5000, 100, []string{"overflow:normal", "normal"}},
		{"summary of the fully pruned conversation", 7000, 2500,
			[]string{"overflow:normal", "overflow:summary", "summary", "normal"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg, _ := bigRegistry(10, false)
			p := &ctxProvider{limit: tc.limit}
			l := newLoop(t, p, reg)
			stored := storedConversation(10, 3000, tc.textBytes)
			var events []router.StreamEvent
			res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "devam", Messages: stored}, collect(&events))
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if _, kinds := p.snapshot(); !reflect.DeepEqual(kinds, tc.want) {
				t.Fatalf("requests = %v, want %v", kinds, tc.want)
			}
			if res.ProviderRetries != 0 || countType(events, "provider_retry") != 0 {
				t.Fatal("the overflow resend counted as a transient retry")
			}
			if countType(events, "error") != 0 || countType(events, "compact") != 1 {
				t.Fatalf("events = %v", eventTypesOf(events))
			}
			if err := validConversation(res.Messages, false); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestIsContextOverflow(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"anthropic 400", overflowError(), true},
		{"anthropic 413", HTTPError(413, nil, errors.New(`anthropic: HTTP 413: {"type":"error","error":{"type":"request_too_large","message":"Request exceeds the maximum allowed number of bytes."}}`)), true},
		{"openai 400", HTTPError(400, nil, errors.New(`openai: geçersiz istek (HTTP 400): {"error":{"message":"Your input exceeds the context window of this model. Please adjust your input and try again.","type":"invalid_request_error","param":"input","code":"context_length_exceeded"}}`)), true},
		{"openai in-stream", Permanent("response_failed", errors.New("openai: Your input exceeds the context window of this model. Please adjust your input and try again.")), true},
		{"ollama in-stream", Permanent("stream_error", errors.New("ollama: input length exceeds the context length")), true},
		{"wrapped", fmt.Errorf("2 denemeden sonra: %w", overflowError()), true},
		{"400 max_tokens", HTTPError(400, nil, errors.New(`anthropic: HTTP 400: {"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: 64001 > 64000, which is the maximum allowed number of output tokens for claude-opus-5"}}`)), false},
		{"400 model", HTTPError(400, nil, errors.New(`openai: bu model ChatGPT hesabıyla desteklenmiyor: not supported when using Codex`)), false},
		{"401 with the phrase", HTTPError(401, nil, errors.New("prompt is too long")), false},
		{"transient with the phrase", HTTPError(529, nil, errors.New("prompt is too long")), false},
		{"unclassified", errors.New("prompt is too long"), false},
		{"nil", nil, false},
	} {
		if got := IsContextOverflow(tc.err); got != tc.want {
			t.Errorf("%s: IsContextOverflow = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The ledger carries the last measurement to the next Run of the session, is
// ignored when the conversation was changed outside the loop, and a Run
// without one estimates from bytes.
func TestCompactLedgerAcrossRuns(t *testing.T) {
	reg, _ := bigRegistry(10, false)
	// Reports a context nearly as large as the window although the bytes are
	// few: only a real measurement can know that.
	p := &ctxProvider{window: 10_000, keepUsage: true, turn: func(int, ProviderRequest) (ProviderResult, error) {
		return ProviderResult{StopReason: StopEndTurn, Content: "cevap", InputTokens: 8_500, OutputTokens: 10}, nil
	}}
	ledger := NewContextLedger()
	l := newLoop(t, p, reg, WithMaxTokens(1000), WithContextLedger(ledger))
	// The bytes alone stay well under the threshold.
	stored := storedConversation(6, 1500, 100)
	var firstEvents []router.StreamEvent
	first, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "bir", Messages: stored}, collect(&firstEvents))
	if err != nil {
		t.Fatal(err)
	}
	if countType(firstEvents, "compacting") != 0 {
		t.Fatal("first Run compacted on bytes alone")
	}
	mark, ok := ledger.get("s1")
	if !ok || mark.Tokens != 8_510 || mark.Count != len(first.Messages) {
		t.Fatalf("mark = %+v (ok %v)", mark, ok)
	}

	// Same conversation, next prompt, fresh Loop: the measurement says the
	// window is past its threshold, so the run compacts first.
	var events []router.StreamEvent
	l2 := newLoop(t, p, reg, WithMaxTokens(1000), WithContextLedger(ledger))
	if _, err := l2.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "iki", Messages: first.Messages}, collect(&events)); err != nil {
		t.Fatal(err)
	}
	if countType(events, "compacting") != 1 || countType(events, "compact") != 1 {
		t.Fatalf("measured fill was not used: %v", eventTypesOf(events))
	}

	// Measured full, but nothing can be made smaller (a fixed prefix filling
	// the window): no summary is worth keeping, so the run stops instead of
	// looping, with no normal request sent.
	tiny := []Message{{Role: RoleUser, Content: "bir"}, {Role: RoleAssistant, Content: "cevap"}}
	ledger.put("s9", contextMark{Tokens: 8_510, Count: len(tiny), Sum: newFingerprint().advance(tiny)})
	_, kindsBefore := p.snapshot()
	_, err = newLoop(t, p, reg, WithMaxTokens(1000), WithContextLedger(ledger)).Run(context.Background(),
		RunRequest{SessionID: "s9", Prompt: "iki", Messages: tiny}, nil)
	if !errors.Is(err, ErrContextFull) || !strings.Contains(err.Error(), "küçültmedi") {
		t.Fatalf("err = %v", err)
	}
	if _, kinds := p.snapshot(); !reflect.DeepEqual(kinds[len(kindsBefore):], []string{"summary"}) {
		t.Fatalf("requests = %v", kinds[len(kindsBefore):])
	}

	// A conversation changed outside (here: /temizle-like edit of the first
	// message) does not match the mark; the small byte estimate rules.
	changed := append([]Message(nil), first.Messages...)
	changed[0].Content = "başka"
	cs := l2.newContextState("s1-other", changed)
	if cs.measured != 0 {
		t.Fatal("measurement for another session")
	}
	ledger.put("s2", contextMark{Tokens: 9_000, Count: len(first.Messages), Sum: newFingerprint().advance(first.Messages)})
	if cs := l2.newContextState("s2", changed); cs.measured != 0 {
		t.Fatal("a changed conversation trusted the old measurement")
	}
	if cs := l2.newContextState("s2", append(append([]Message(nil), first.Messages...), Message{Role: RoleUser, Content: "x"})); cs.measured != 9_000 {
		t.Fatalf("an extended conversation lost the measurement: %d", cs.measured)
	}
	// No ledger mark: an estimate of System + Tools + every message.
	fresh := l2.newContextState("yok", first.Messages)
	if got, want := fresh.estimate("SYS", l2.schemas(context.Background(), 0), first.Messages), estimatePrefix("SYS", l2.schemas(context.Background(), 0))+estimateMessages(first.Messages, mediaCost{}); got != want {
		t.Fatalf("estimate = %d, want %d", got, want)
	}
	// A session-less Run never shares the process ledger.
	if l2.ledgerFor("") == ledger {
		t.Fatal("id-less session uses the shared ledger")
	}
}

// The transcript hook receives the whole pre-compaction conversation and the
// summary names the path it returned; without the hook no path appears.
func TestCompactTranscriptHook(t *testing.T) {
	reg, _ := bigRegistry(10, false)
	var got []byte
	forgot := ""
	p := &ctxProvider{window: 8000}
	l := newLoop(t, p, reg, WithMaxTokens(1000), WithCompactHooks(CompactHooks{
		Compacted: func(s string) { forgot = s },
		SaveTranscript: func(_ string, text []byte) (string, error) {
			got = text
			return "/spill/compact-transcript-1.log", nil
		},
	}))
	stored := storedConversation(12, 50, 1500)
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "devam", Messages: stored}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(got, []byte("## [2] asistan")) || !bytes.Contains(got, []byte("→ araç çağrısı Read (old0)")) ||
		!bytes.Contains(got, []byte("devam")) {
		t.Fatalf("transcript = %.300s", got)
	}
	if !strings.Contains(res.Messages[0].Content, "/spill/compact-transcript-1.log") ||
		!strings.Contains(res.Messages[0].Content, "okuma kaydı sıfırlandı") {
		t.Fatalf("summary block = %q", res.Messages[0].Content)
	}
	if forgot != "s1" {
		t.Fatalf("Compacted hook got %q", forgot)
	}

	l2 := newLoop(t, &ctxProvider{window: 8000}, reg, WithMaxTokens(1000))
	res2, err := l2.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "devam", Messages: stored}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res2.Messages[0].Content, "dökümü") || strings.Contains(res2.Messages[0].Content, "okuma kaydı") {
		t.Fatalf("summary without hooks = %q", res2.Messages[0].Content)
	}
}

// Cancellation during compaction returns the conversation as it was.
func TestCompactCanceledMidwayLeavesTheConversation(t *testing.T) {
	reg, _ := bigRegistry(10, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &ctxProvider{window: 8000, summary: func(int, ProviderRequest, func(ProviderEvent)) (ProviderResult, error) {
		cancel()
		return ProviderResult{}, Permanent("canceled", context.Canceled)
	}}
	l := newLoop(t, p, reg, WithMaxTokens(1000))
	stored := storedConversation(12, 50, 1500)
	var events []router.StreamEvent
	res, err := l.Run(ctx, RunRequest{SessionID: "s1", Prompt: "devam", Messages: stored}, collect(&events))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	want := append(append([]Message(nil), stored...), Message{Role: RoleUser, Content: "devam"})
	if !reflect.DeepEqual(res.Messages, want) {
		t.Fatal("canceled compaction changed the conversation")
	}
	if countType(events, "compact") != 0 {
		t.Fatal("compact event for a canceled compaction")
	}
}

// A run parked on an approval after a compaction stores the compacted
// conversation, and Resume carries on from it.
func TestCompactedConversationSurvivesPauseAndResume(t *testing.T) {
	store := newPendingStore(t)
	reg, _ := bigRegistry(10, false)
	ctx, cancel := context.WithCancel(context.Background())
	gate := approval.NewGate(approval.AskerFunc(func(ctx context.Context, _ approval.Request) (approval.Decision, error) {
		cancel()
		<-ctx.Done()
		return approval.DecisionDeny, ctx.Err()
	}))
	write := toolCall("w1", "Write", `{"path":"a.txt","content":"x"}`)
	p := &ctxProvider{window: 8000, turn: func(n int, _ ProviderRequest) (ProviderResult, error) {
		if n == 0 {
			return ProviderResult{StopReason: StopToolUse, ToolCalls: []ToolCall{write}}, nil
		}
		return ProviderResult{StopReason: StopEndTurn, Content: "yazdım"}, nil
	}}
	l := newLoop(t, p, reg, WithMaxTokens(1000), WithGate(gate), WithPending(store))
	_, _ = l.Run(ctx, RunRequest{SessionID: "s1", Prompt: "yaz", Messages: storedConversation(12, 50, 1500)}, nil)

	sess, err := store.Load("s1")
	if err != nil {
		t.Fatalf("no paused session: %v", err)
	}
	parked, err := UnmarshalMessages(sess.Messages)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(parked[0].Content, compactSummaryHeader) {
		t.Fatal("the paused conversation is not the compacted one")
	}
	if err := validConversation(parked, true); err != nil {
		t.Fatal(err)
	}

	gate2 := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		return approval.DecisionOnce, nil
	}))
	l2 := newLoop(t, p, reg, WithMaxTokens(1000), WithGate(gate2))
	res, err := l2.Resume(context.Background(), ResumeRequest{
		RunRequest: RunRequest{SessionID: "s1", Messages: parked},
		Call:       write, Decision: approval.DecisionOnce,
		Request: approval.Classify(tools.Call{ID: write.ID, Name: write.Name, Input: write.Input}),
	}, nil)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	reqs, kinds := p.snapshot()
	last := reqs[len(reqs)-1]
	if kinds[len(kinds)-1] != "normal" || len(last.Messages) <= len(parked) || !jsonEqual(last.Messages[:len(parked)], parked) {
		t.Fatalf("resumed request does not carry the compacted conversation (kinds %v)", kinds)
	}
	if err := validConversation(res.Messages, false); err != nil {
		t.Fatal(err)
	}
}

// A parallel batch (H2.6) followed by a compaction keeps every call paired
// with its result.
func TestCompactAfterAParallelBatch(t *testing.T) {
	reg, bt := bigRegistry(2000, true)
	p := &ctxProvider{window: 8000, limit: 8000, turn: func(n int, _ ProviderRequest) (ProviderResult, error) {
		if n < 4 {
			var calls []ToolCall
			for j := 0; j < 3; j++ {
				calls = append(calls, toolCall(fmt.Sprintf("p%d-%d", n, j), "Read", `{}`))
			}
			return ProviderResult{StopReason: StopToolUse, Content: strings.Repeat("t", 900), ToolCalls: calls}, nil
		}
		return ProviderResult{StopReason: StopEndTurn, Content: "bitti"}, nil
	}}
	l := newLoop(t, p, reg, WithMaxTokens(1000))
	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "hepsini oku"}, collect(&events))
	if err != nil {
		t.Fatal(err)
	}
	if bt.count() != 12 || countType(events, "compact") == 0 {
		t.Fatalf("reads %d, events %v", bt.count(), eventTypesOf(events))
	}
	reqs, kinds := p.snapshot()
	requestsAreCompactedOrExtended(t, reqs, kinds)
	if err := validConversation(res.Messages, false); err != nil {
		t.Fatal(err)
	}
}

// Property: for random conversations, every compaction output (pruning,
// summary cut, manual compaction) is a valid conversation, and a tail never
// starts with a tool result.
func TestCompactOutputIsAlwaysAValidConversation(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for iter := 0; iter < 300; iter++ {
		msgs := randomConversation(rng)
		if err := validConversation(msgs, false); err != nil {
			t.Fatalf("generator produced an invalid conversation: %v", err)
		}
		keep := rng.Intn(3000)
		pruned, _ := pruneToolResults(msgs, keep, 0, mediaCost{})
		if err := validConversation(pruned, false); err != nil {
			t.Fatalf("iter %d prune: %v", iter, err)
		}
		budget := rng.Intn(4000)
		if cut := tailStart(pruned, budget, mediaCost{}); cut > 0 {
			if pruned[cut].Role == RoleTool {
				t.Fatalf("iter %d: tail starts with a tool result", iter)
			}
			next := append([]Message{{Role: RoleUser, Content: compactSummaryHeader}}, pruned[cut:]...)
			if err := validConversation(next, false); err != nil {
				t.Fatalf("iter %d cut %d: %v", iter, cut, err)
			}
		}
		reg, _ := bigRegistry(10, false)
		p := &ctxProvider{window: []int{0, 3000, 20_000}[rng.Intn(3)]}
		l := newLoop(t, p, reg, WithMaxTokens(500))
		res, err := l.Compact(context.Background(), CompactRequest{SessionID: "s", Messages: msgs}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := validConversation(res.Messages, false); err != nil {
			t.Fatalf("iter %d manual compaction: %v", iter, err)
		}
	}
}

func randomConversation(rng *rand.Rand) []Message {
	msgs := []Message{{Role: RoleUser, Content: strings.Repeat("u", rng.Intn(600))}}
	id := 0
	for turns := 1 + rng.Intn(12); turns > 0; turns-- {
		calls := rng.Intn(4)
		a := Message{Role: RoleAssistant, Content: strings.Repeat("a", rng.Intn(800))}
		for j := 0; j < calls; j++ {
			id++
			a.ToolCalls = append(a.ToolCalls, toolCall(fmt.Sprintf("r%d", id), "Read", `{}`))
		}
		msgs = append(msgs, a)
		for _, c := range a.ToolCalls {
			msgs = append(msgs, Message{Role: RoleTool, ToolCallID: c.ID, ToolName: c.Name, Content: strings.Repeat("o", rng.Intn(4000))})
		}
		if calls == 0 || rng.Intn(3) == 0 {
			msgs = append(msgs, Message{Role: RoleUser, Content: strings.Repeat("u", rng.Intn(300))})
		}
	}
	if msgs[len(msgs)-1].Role == RoleTool {
		msgs = append(msgs, Message{Role: RoleAssistant, Content: "tamam"})
	}
	return msgs
}

// Manual compaction: summarizes whenever there is an older part, keeps the
// result only when smaller, and says so when there is nothing to do.
func TestManualCompact(t *testing.T) {
	reg, _ := bigRegistry(10, false)
	p := &ctxProvider{}
	l := newLoop(t, p, reg)
	stored := storedConversation(6, 2000, 200)
	var events []router.StreamEvent
	res, err := l.Compact(context.Background(), CompactRequest{SessionID: "s1", Messages: stored}, collect(&events))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Compacted || res.Stage != "summary" || !strings.HasPrefix(res.Messages[0].Content, compactSummaryHeader) {
		t.Fatalf("result = %+v", res)
	}
	if got := eventTypesOf(events); !reflect.DeepEqual(got, []string{"compacting", "compact"}) || events[1].CompactTrigger != CompactTriggerManual {
		t.Fatalf("events = %+v", events)
	}
	if res.InputTokens == 0 || !strings.Contains(res.Note, "özet") {
		t.Fatalf("result = %+v", res)
	}

	single := []Message{{Role: RoleUser, Content: "merhaba"}}
	res, err = l.Compact(context.Background(), CompactRequest{SessionID: "s1", Messages: single}, nil)
	if err != nil || res.Compacted || res.Note != "sıkıştırılacak bir şey yok" || !reflect.DeepEqual(res.Messages, single) {
		t.Fatalf("nothing-to-do result = %+v, %v", res, err)
	}
	if res, _ := l.Compact(context.Background(), CompactRequest{}, nil); res.Compacted || res.Note == "" {
		t.Fatalf("empty = %+v", res)
	}
}

// The summary message is not written to history as if the user had said it.
func TestCompactSummaryIsNotRecordedAsAUserMessage(t *testing.T) {
	hist, err := history.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer hist.Close()
	reg, _ := bigRegistry(10, false)
	l := newLoop(t, &ctxProvider{window: 8000}, reg, WithMaxTokens(1000), WithHistory(hist))
	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "devam", Messages: storedConversation(12, 50, 1500)}, nil); err != nil {
		t.Fatal(err)
	}
	rows, err := hist.Session(context.Background(), "s1", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if strings.Contains(r.Content, compactSummaryHeader) || strings.Contains(r.Content, "ÖZET") {
			t.Fatalf("history holds the summary: %q", r.Content)
		}
	}
	if len(rows) == 0 {
		t.Fatal("history is empty")
	}
}
