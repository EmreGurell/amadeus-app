package harness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/tools"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// snapshotProvider answers from a script and keeps a deep copy of every
// request as it arrived, so a later in-place rewrite of an earlier message by
// the loop would show up as a difference (a plain slice copy would alias the
// loop's backing array).
type snapshotProvider struct {
	mu    sync.Mutex
	turns []ProviderResult
	reqs  []ProviderRequest
}

func (p *snapshotProvider) Complete(_ context.Context, req ProviderRequest, _ func(ProviderEvent)) (ProviderResult, error) {
	data, err := json.Marshal(req)
	if err != nil {
		return ProviderResult{}, err
	}
	var copied ProviderRequest
	if err := json.Unmarshal(data, &copied); err != nil {
		return ProviderResult{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	idx := len(p.reqs)
	p.reqs = append(p.reqs, copied)
	if idx >= len(p.turns) {
		return ProviderResult{StopReason: StopEndTurn, Content: "bitti"}, nil
	}
	return p.turns[idx], nil
}

// assertPrefixStable is rule 1 of ProviderRequest's doc: identical Tools and
// System on every request, Messages only appended.
func assertPrefixStable(t *testing.T, reqs []ProviderRequest) {
	t.Helper()
	if len(reqs) < 2 {
		t.Fatalf("only %d requests; the test needs a multi-request run", len(reqs))
	}
	firstTools, _ := json.Marshal(reqs[0].Tools)
	for i := 1; i < len(reqs); i++ {
		tools, _ := json.Marshal(reqs[i].Tools)
		if !bytes.Equal(tools, firstTools) {
			t.Fatalf("request %d: tools differ from request 1", i+1)
		}
		if reqs[i].System != reqs[0].System {
			t.Fatalf("request %d: system differs from request 1\n%q\n%q", i+1, reqs[i].System, reqs[0].System)
		}
		prev, cur := reqs[i-1].Messages, reqs[i].Messages
		if len(cur) <= len(prev) {
			t.Fatalf("request %d: %d messages, previous had %d", i+1, len(cur), len(prev))
		}
		if !reflect.DeepEqual(cur[:len(prev)], prev) {
			t.Fatalf("request %d rewrote earlier messages\nprev %+v\ncur  %+v", i+1, prev, cur[:len(prev)])
		}
	}
}

func cacheRegistry() *tools.Registry {
	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Write"})
	reg.Register(&echoTool{name: "Read"})
	reg.Register(&echoTool{name: "Bash"})
	return reg
}

// TestRunKeepsThePromptPrefixStable (1a): a multi-turn run with several tool
// calls per turn, memory that is written mid-run, and a system prompt.
func TestRunKeepsThePromptPrefixStable(t *testing.T) {
	mem, err := memory.Open(filepath.Join(t.TempDir(), "mem"))
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.Write(memory.FileMemory, "ilk not"); err != nil {
		t.Fatal(err)
	}
	p := &snapshotProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, Content: "bakıyorum", ToolCalls: []ToolCall{
			toolCall("1", "Read", `{"path":"a"}`), toolCall("2", "Bash", `{"command":"ls"}`),
		}},
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("3", "Write", `{"path":"b"}`)}},
		{StopReason: StopToolUse, ToolCalls: []ToolCall{
			toolCall("4", "Read", `{"path":"b"}`), toolCall("5", "Read", `{"path":"c"}`), toolCall("6", "Bash", `{}`),
		}},
		{StopReason: StopEndTurn, Content: "tamam"},
	}}
	l := newLoop(t, p, cacheRegistry(), WithSystemPrompt("Sen Amadeus'sun."), WithMemory(mem))

	// A memory write between requests must not reach this run's system prompt.
	p2 := &memWritingProvider{inner: p, mem: mem}
	l.provider = p2

	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "işe başla"}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(p.reqs) != 4 {
		t.Fatalf("%d requests, want 4", len(p.reqs))
	}
	assertPrefixStable(t, p.reqs)
}

// memWritingProvider writes to memory before every request after the first,
// the way a Memory tool call would between turns.
type memWritingProvider struct {
	inner *snapshotProvider
	mem   *memory.Store
	n     int
}

func (m *memWritingProvider) Complete(ctx context.Context, req ProviderRequest, on func(ProviderEvent)) (ProviderResult, error) {
	m.n++
	if m.n > 1 {
		_ = m.mem.Write(memory.FileMemory, "yeni not")
	}
	return m.inner.Complete(ctx, req, on)
}

// TestResumeKeepsThePromptPrefixStable (1a, Resume path): the run continued
// after an approval sends the stored conversation unchanged, with the parked
// and remaining results appended, and keeps the prefix across its requests.
func TestResumeKeepsThePromptPrefixStable(t *testing.T) {
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		return approval.DecisionOnce, nil
	}))
	p := &snapshotProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("9", "Read", `{"path":"z"}`)}},
		{StopReason: StopEndTurn, Content: "devam ettim"},
	}}
	l := newLoop(t, p, cacheRegistry(), WithGate(gate), WithSystemPrompt("SYS"))

	call := toolCall("1", "Write", `{"path":"a.txt","content":"x"}`)
	prior := []Message{
		{Role: RoleUser, Content: "yaz ve oku"},
		{Role: RoleAssistant, Content: "yazıyorum", ToolCalls: []ToolCall{call, toolCall("2", "Read", `{"path":"a.txt"}`)}},
	}
	// The stored form is what a paused session is resumed from.
	stored, err := MarshalMessages(prior)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := UnmarshalMessages(stored)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Resume(context.Background(), ResumeRequest{
		RunRequest: RunRequest{SessionID: "s1", Messages: restored},
		Call:       call,
		Decision:   approval.DecisionOnce,
		Request:    approval.Classify(tools.Call{ID: "1", Name: "Write", Input: call.Input}),
		Remaining:  []ToolCall{toolCall("2", "Read", `{"path":"a.txt"}`)},
	}, nil); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if !reflect.DeepEqual(p.reqs[0].Messages[:len(prior)], prior) {
		t.Fatalf("resumed request does not start with the stored conversation\n got %+v\nwant %+v", p.reqs[0].Messages[:len(prior)], prior)
	}
	assertPrefixStable(t, p.reqs)
}

// TestNextUserTurnExtendsThePreviousRun: the conversation a Run returns,
// passed back in for the next prompt, is the next run's message prefix.
func TestNextUserTurnExtendsThePreviousRun(t *testing.T) {
	p := &snapshotProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("1", "Read", `{}`)}},
		{StopReason: StopEndTurn, Content: "ilk cevap"},
		{StopReason: StopEndTurn, Content: "ikinci cevap"},
	}}
	l := newLoop(t, p, cacheRegistry(), WithSystemPrompt("SYS"))
	first, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "bir"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := MarshalMessages(first.Messages)
	restored, _ := UnmarshalMessages(stored)
	if _, err := l.Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "iki", Messages: restored}, nil); err != nil {
		t.Fatal(err)
	}
	assertPrefixStable(t, p.reqs)
}

// TestDoneCarriesCacheCounters: the done event reports the cache counters
// summed over the run's requests.
func TestDoneCarriesCacheCounters(t *testing.T) {
	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("1", "Read", `{}`)},
			InputTokens: 10, OutputTokens: 2, CacheCreationInputTokens: 900},
		{StopReason: StopEndTurn, Content: "ok",
			InputTokens: 5, OutputTokens: 3, CacheReadInputTokens: 900, CacheCreationInputTokens: 40},
	}}
	l := newLoop(t, p, cacheRegistry())
	var events []router.StreamEvent
	if _, err := l.Run(context.Background(), RunRequest{Prompt: "q"}, collect(&events)); err != nil {
		t.Fatal(err)
	}
	done := events[len(events)-1]
	if done.Type != "done" || done.InputTokens != 15 || done.OutputTokens != 5 ||
		done.CacheReadInputTokens != 900 || done.CacheCreationInputTokens != 940 {
		t.Fatalf("done = %+v", done)
	}
	line, _ := json.Marshal(done)
	if !bytes.Contains(line, []byte(`"cache_read_input_tokens":900`)) || !bytes.Contains(line, []byte(`"cache_creation_input_tokens":940`)) {
		t.Fatalf("done JSON = %s", line)
	}
	// Omitted when zero, so a CLI done event is unchanged on the wire.
	empty, _ := json.Marshal(router.StreamEvent{Type: "done", InputTokens: 1})
	if bytes.Contains(empty, []byte("cache_")) {
		t.Fatalf("zero counters serialized: %s", empty)
	}
}

func readReceipts(t *testing.T, dir string) []receipt.Receipt {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []receipt.Receipt
	for _, e := range entries {
		f, err := os.Open(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			var r receipt.Receipt
			if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		f.Close()
	}
	return out
}

func turnLines(rs []receipt.Receipt) []receipt.Receipt {
	var out []receipt.Receipt
	for _, r := range rs {
		if r.Result != receipt.ResultToolCall {
			out = append(out, r)
		}
	}
	return out
}

// TestRunWritesOneTurnReceiptAndTheRollupsCountIt: one turn-level line per
// Run, with the counters, and the receipt package's rollups (the ones behind
// /v1/receipts/today, /v1/receipts/today/attempts and /v1/accounts/usage)
// count it once next to the tool lines.
func TestRunWritesOneTurnReceiptAndTheRollupsCountIt(t *testing.T) {
	dir := t.TempDir()
	w := receipt.NewWriter(dir)
	cost := 0.25
	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("1", "Read", `{}`), toolCall("2", "Bash", `{}`)},
			InputTokens: 10, OutputTokens: 2, CacheCreationInputTokens: 900, CostUSD: &cost},
		{StopReason: StopEndTurn, Content: "ok", InputTokens: 5, OutputTokens: 3, CacheReadInputTokens: 900},
	}}
	l := newLoop(t, p, cacheRegistry(), WithReceipts(w), WithModel("claude-haiku-5-5"))
	if _, err := l.Run(context.Background(), RunRequest{
		SessionID: "s1", AgentID: "hera", AccountID: "anthropic-1", Brand: "claude", Prompt: "q",
	}, nil); err != nil {
		t.Fatal(err)
	}
	all := readReceipts(t, dir)
	turns := turnLines(all)
	if len(all) != 3 || len(turns) != 1 {
		t.Fatalf("receipts = %+v, want 2 tool lines + 1 turn line", all)
	}
	r := turns[0]
	if r.Result != receipt.ResultSuccess || r.AccountID != "anthropic-1" || r.Brand != "claude" ||
		r.Model != "claude-haiku-5-5" || r.SessionID != "s1" || r.AgentID != "hera" ||
		r.InputTokens != 15 || r.OutputTokens != 5 || r.CacheReadInputTokens != 900 ||
		r.CacheCreationInputTokens != 900 || r.CostUSD == nil || *r.CostUSD != 0.25 {
		t.Fatalf("turn receipt = %+v", r)
	}

	summary, err := w.TodaySummary()
	if err != nil {
		t.Fatal(err)
	}
	if summary.AttemptCount != 1 || summary.ToolCallCount != 2 || summary.TotalCostUSD != 0.25 {
		t.Fatalf("summary = %+v", summary)
	}
	attempts, _, err := w.TodayAttempts()
	if err != nil {
		t.Fatal(err)
	}
	if len(attempts) != 1 || attempts[0].InputTokens != 15 || attempts[0].Model != "claude-haiku-5-5" {
		t.Fatalf("attempts = %+v", attempts)
	}
	_, byAccount, err := w.TodayByAccount()
	if err != nil {
		t.Fatal(err)
	}
	if len(byAccount) != 1 || byAccount[0].AttemptCount != 1 || byAccount[0].InputTokens != 15 || byAccount[0].OutputTokens != 5 {
		t.Fatalf("by account = %+v", byAccount)
	}
}

// TestResumeWritesExactlyOneTurnReceipt: Resume continues as one Run, so a
// paused-then-resumed turn adds one line, not two.
func TestResumeWritesExactlyOneTurnReceipt(t *testing.T) {
	dir := t.TempDir()
	w := receipt.NewWriter(dir)
	gate := approval.NewGate(approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
		return approval.DecisionOnce, nil
	}))
	p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopEndTurn, Content: "ok", InputTokens: 7}}}
	l := newLoop(t, p, cacheRegistry(), WithGate(gate), WithReceipts(w))
	call := toolCall("1", "Write", `{"path":"a"}`)
	if _, err := l.Resume(context.Background(), ResumeRequest{
		RunRequest: RunRequest{SessionID: "s1", AccountID: "a1", Messages: []Message{
			{Role: RoleUser, Content: "yaz"}, {Role: RoleAssistant, ToolCalls: []ToolCall{call}},
		}},
		Call: call, Decision: approval.DecisionOnce,
		Request: approval.Classify(tools.Call{ID: "1", Name: "Write", Input: call.Input}),
	}, nil); err != nil {
		t.Fatal(err)
	}
	turns := turnLines(readReceipts(t, dir))
	if len(turns) != 1 || turns[0].InputTokens != 7 {
		t.Fatalf("turn lines = %+v, want exactly one", turns)
	}
}

// TestFailedRunsWriteAnErrorTurnReceipt: a provider failure, a 429 that
// outlived the retries and a turn-cap stop each leave one line.
func TestFailedRunsWriteAnErrorTurnReceipt(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    Provider
		opts []Option
		want receipt.Result
	}{
		{"provider error", &scriptedProvider{err: errors.New("patladı")}, nil, receipt.ResultError},
		{"rate limited", &scriptedProvider{err: HTTPError(http.StatusTooManyRequests, nil, errors.New("429"))},
			[]Option{WithRetryPolicy(RetryPolicy{MaxRetries: 0})}, receipt.ResultRateLimited},
		{"max turns", &scriptedProvider{turns: []ProviderResult{
			{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("1", "Read", `{}`)}, InputTokens: 4},
		}}, []Option{WithMaxTurns(1)}, receipt.ResultError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			w := receipt.NewWriter(dir)
			l := newLoop(t, tc.p, cacheRegistry(), append([]Option{WithReceipts(w)}, tc.opts...)...)
			_, _ = l.Run(context.Background(), RunRequest{SessionID: "s1", AccountID: "a1", Prompt: "q"}, nil)
			turns := turnLines(readReceipts(t, dir))
			if len(turns) != 1 || turns[0].Result != tc.want || turns[0].ErrorMessage == "" {
				t.Fatalf("turn lines = %+v, want one %s", turns, tc.want)
			}
		})
	}
}

// TestCanceledRunsAreNotRecordedAsErrors: a Run that ends because its context
// was canceled (stop button, a client leaving during an approval wait) leaves
// a canceled line when it already spent tokens and nothing when it spent none.
// Neither is an error line: an account did not fail.
func TestCanceledRunsAreNotRecordedAsErrors(t *testing.T) {
	t.Run("canceled after a model request", func(t *testing.T) {
		dir := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		p := &scriptedProvider{
			turns: []ProviderResult{{
				StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("1", "Read", `{}`)},
				InputTokens: 7, OutputTokens: 2, CacheCreationInputTokens: 40,
			}},
			// Cancel while the first answer is arriving: the loop counts the
			// answer, then stops before running its tool call.
			emit: func(int, func(ProviderEvent)) { cancel() },
		}
		l := newLoop(t, p, cacheRegistry(), WithReceipts(receipt.NewWriter(dir)))
		_, err := l.Run(ctx, RunRequest{SessionID: "s1", AccountID: "a1", Prompt: "q"}, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		turns := turnLines(readReceipts(t, dir))
		if len(turns) != 1 {
			t.Fatalf("turn lines = %+v, want one", turns)
		}
		got := turns[0]
		if got.Result != receipt.ResultCanceled || got.InputTokens != 7 || got.OutputTokens != 2 ||
			got.CacheCreationInputTokens != 40 {
			t.Fatalf("line = %+v, want canceled with the spent tokens", got)
		}
	})

	t.Run("canceled before any tokens", func(t *testing.T) {
		dir := t.TempDir()
		p := &scriptedProvider{err: fmt.Errorf("istek kesildi: %w", context.Canceled)}
		l := newLoop(t, p, cacheRegistry(), WithReceipts(receipt.NewWriter(dir)))
		_, err := l.Run(context.Background(), RunRequest{SessionID: "s1", AccountID: "a1", Prompt: "q"}, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Fatalf("a run that spent nothing left receipts: %+v", readReceipts(t, dir))
		}
	})
}
