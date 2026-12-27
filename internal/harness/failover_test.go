package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/tools"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// H3.2c: account failover at a request boundary.

// failStep is one answer of a stepProvider: an error, or a result (streamed
// as text first when partial is set).
type failStep struct {
	res     ProviderResult
	err     error
	partial string
}

type stepProvider struct {
	mu    sync.Mutex
	name  string
	steps []failStep
	reqs  []ProviderRequest
}

func (p *stepProvider) Complete(_ context.Context, req ProviderRequest, onEvent func(ProviderEvent)) (ProviderResult, error) {
	p.mu.Lock()
	p.reqs = append(p.reqs, req)
	var s failStep
	if len(p.steps) > 0 {
		s, p.steps = p.steps[0], p.steps[1:]
	} else {
		s = failStep{res: ProviderResult{StopReason: StopEndTurn, Content: "bitti"}}
	}
	p.mu.Unlock()
	if s.partial != "" {
		onEvent(ProviderEvent{Type: EventText, Delta: s.partial})
	}
	return s.res, s.err
}

func (p *stepProvider) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.reqs)
}

func noSleepRetry() RetryPolicy {
	p := DefaultRetryPolicy()
	p.Sleep = func(context.Context, time.Duration) error { return nil }
	p.Jitter = func(d time.Duration) time.Duration { return d }
	return p
}

func httpFailure(status int, retryAfter string, class string) error {
	h := http.Header{}
	if retryAfter != "" {
		h.Set("Retry-After", retryAfter)
	}
	pe := HTTPError(status, h, fmt.Errorf("sağlayıcı: HTTP %d: ham gövde SIR-123", status))
	if class != "" {
		pe.Class, pe.Transient = class, false
	}
	return pe
}

func TestFailoverClass(t *testing.T) {
	exhausted := fmt.Errorf("5 denemeden sonra: %w", httpFailure(429, "", ""))
	for name, tc := range map[string]struct {
		err   error
		class string
		ok    bool
	}{
		"quota":            {httpFailure(429, "", "quota_exhausted"), FailoverQuotaExhausted, true},
		"payment":          {httpFailure(402, "", ""), FailoverPaymentRequired, true},
		"unauthorized":     {httpFailure(401, "", ""), FailoverAuth, true},
		"forbidden":        {httpFailure(403, "", ""), FailoverAuth, true},
		"exhausted 429":    {exhausted, FailoverRateLimited, true},
		"long retry-after": {httpFailure(429, "3600", ""), FailoverRateLimited, true},
		"500":              {httpFailure(500, "", ""), "", false},
		"503":              {httpFailure(503, "", ""), "", false},
		"400":              {httpFailure(400, "", ""), "", false},
		"overflow":         {httpFailure(400, "", "context_overflow"), "", false},
		"network":          {Transient("network", errors.New("bağlantı kesildi")), "", false},
		"canceled":         {Permanent("canceled", context.Canceled), "", false},
		"deadline":         {fmt.Errorf("x: %w", context.DeadlineExceeded), "", false},
		"unclassified":     {errors.New("HTTP 429 quota"), "", false},
	} {
		t.Run(name, func(t *testing.T) {
			class, ok := FailoverClass(tc.err)
			if class != tc.class || ok != tc.ok {
				t.Fatalf("FailoverClass = %q %v, want %q %v", class, ok, tc.class, tc.ok)
			}
		})
	}
}

// fixedFailover hands out targets in order and records what it was told.
type fixedFailover struct {
	mu       sync.Mutex
	next     []AccountTarget
	failures []AccountFailure
}

func (f *fixedFailover) fn(_ context.Context, failure AccountFailure) (AccountTarget, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures = append(f.failures, failure)
	if len(f.next) == 0 {
		return AccountTarget{}, false
	}
	t := f.next[0]
	f.next = f.next[1:]
	return t, true
}

type accountRecorder struct {
	mu       sync.Mutex
	accounts []string
	adapters []string
	ok       []bool
}

func (r *accountRecorder) RecordRequest(_ context.Context, rec RequestRecord) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.accounts = append(r.accounts, rec.AccountID)
	r.adapters = append(r.adapters, rec.Adapter)
	return fmt.Sprint(len(r.accounts) - 1), nil
}

func (r *accountRecorder) RecordResponse(_ context.Context, id string, rec ResponseRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ok = append(r.ok, rec.OK)
	return nil
}

// A tool ran on the first account; its next request fails on a spent quota
// and goes, unchanged, to the second account: the tool does not run again,
// the Run ends well, and each account's requests, tool lines and turn line
// are its own.
func TestFailoverResendsAtTheRequestBoundary(t *testing.T) {
	cost1, cost2 := 0.5, 0.25
	first := &stepProvider{name: "a", steps: []failStep{
		{res: ProviderResult{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("c1", "echo", `{"x":"1"}`)}, InputTokens: 10, OutputTokens: 2, CostUSD: &cost1}},
		{partial: "yarım yanıt", err: httpFailure(429, "", "quota_exhausted")},
	}}
	second := &stepProvider{name: "b", steps: []failStep{{partial: "tamam", res: ProviderResult{StopReason: StopEndTurn, Content: "tamam", InputTokens: 20, OutputTokens: 4, CostUSD: &cost2}}}}
	tool := &echoTool{name: "echo"}
	reg := tools.NewRegistry()
	reg.Register(tool)
	dir := t.TempDir()
	rec := &accountRecorder{}
	fo := &fixedFailover{next: []AccountTarget{{AccountID: "acc-b", Provider: second}}}
	l := newLoop(t, first, reg, WithRetryPolicy(noSleepRetry()), WithReceipts(receipt.NewWriter(dir)),
		WithRequestRecorder(rec), WithAccountFailover(fo.fn), WithModel("m"))

	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{SessionID: "s1", AccountID: "acc-a", Brand: "openai-compat", Prompt: "selam"}, collect(&events))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if tool.count() != 1 {
		t.Fatalf("tool ran %d times", tool.count())
	}
	if first.count() != 2 || second.count() != 1 {
		t.Fatalf("requests a=%d b=%d", first.count(), second.count())
	}
	// The resend is the failed request: the same conversation.
	if got, want := len(second.reqs[0].Messages), len(first.reqs[1].Messages); got != want {
		t.Fatalf("resend has %d messages, the failed one %d", got, want)
	}
	if len(fo.failures) != 1 || fo.failures[0].AccountID != "acc-a" || fo.failures[0].Class != FailoverQuotaExhausted {
		t.Fatalf("failover told %+v", fo.failures)
	}
	var types []string
	var sw router.StreamEvent
	for _, ev := range events {
		types = append(types, ev.Type)
		if ev.Type == "account_switch" {
			sw = ev
		}
	}
	if got := strings.Join(types, ","); got != "tool_use,tool_result,text,provider_retry,account_switch,text,done" {
		t.Fatalf("events %s", got)
	}
	if sw.FromAccount != "acc-a" || sw.ToAccount != "acc-b" || sw.ErrorClass != FailoverQuotaExhausted ||
		sw.Message != "Hesap değişti: acc-a → acc-b (kota doldu)" || strings.Contains(sw.Message, "SIR-123") {
		t.Fatalf("switch %+v", sw)
	}
	if res.InputTokens != 30 || res.OutputTokens != 6 {
		t.Fatalf("result tokens %d/%d", res.InputTokens, res.OutputTokens)
	}
	if strings.Join(rec.accounts, ",") != "acc-a,acc-a,acc-b" {
		t.Fatalf("request log accounts %v", rec.accounts)
	}
	var turns, toolLines []string
	for _, r := range readReceipts(t, dir) {
		switch r.Result {
		case receipt.ResultToolCall:
			toolLines = append(toolLines, r.AccountID)
		default:
			c := 0.0
			if r.CostUSD != nil {
				c = *r.CostUSD
			}
			turns = append(turns, fmt.Sprintf("%s:%s:%d/%d:%.2f", r.AccountID, r.Result, r.InputTokens, r.OutputTokens, c))
		}
	}
	if got := strings.Join(turns, " "); got != "acc-a:rate_limited:10/2:0.50 acc-b:success:20/4:0.25" {
		t.Fatalf("turn receipts %s", got)
	}
	if strings.Join(toolLines, ",") != "acc-a" {
		t.Fatalf("tool receipts %v", toolLines)
	}
}

// Every trigger moves the Run; nothing else does, and an error that is no
// account's leaves the Run exactly as without a failover.
func TestFailoverTriggers(t *testing.T) {
	for name, tc := range map[string]struct {
		err   error
		moves bool
	}{
		"quota":            {httpFailure(429, "", "quota_exhausted"), true},
		"payment":          {httpFailure(402, "", ""), true},
		"auth":             {httpFailure(401, "", ""), true},
		"exhausted 429":    {httpFailure(429, "", ""), true},
		"long retry-after": {httpFailure(429, "3600", ""), true},
		"500":              {httpFailure(500, "", ""), false},
		"400":              {httpFailure(400, "", ""), false},
		"network":          {Transient("network", errors.New("bağlantı kesildi")), false},
	} {
		t.Run(name, func(t *testing.T) {
			// Every attempt fails the same way, so a retried error is spent.
			var steps []failStep
			for i := 0; i < 6; i++ {
				steps = append(steps, failStep{err: tc.err})
			}
			first := &stepProvider{steps: steps}
			second := &stepProvider{}
			fo := &fixedFailover{next: []AccountTarget{{AccountID: "acc-b", Provider: second}}}
			l := newLoop(t, first, tools.NewRegistry(), WithRetryPolicy(noSleepRetry()), WithAccountFailover(fo.fn))
			var events []router.StreamEvent
			_, err := l.Run(context.Background(), RunRequest{AccountID: "acc-a", Prompt: "selam"}, collect(&events))
			if tc.moves {
				if err != nil || second.count() != 1 {
					t.Fatalf("err %v, second got %d", err, second.count())
				}
				return
			}
			if err == nil || second.count() != 0 || len(fo.failures) != 0 {
				t.Fatalf("err %v, second got %d, failover asked %d", err, second.count(), len(fo.failures))
			}
			last := events[len(events)-1]
			if last.Type != "error" || last.ErrorClass != "" || last.Account != "" {
				t.Fatalf("last event %+v", last)
			}
		})
	}
}

// A cancelled Run never fails over.
func TestFailoverNotOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	first := &stepProvider{steps: []failStep{{err: httpFailure(429, "", "quota_exhausted")}}}
	fo := &fixedFailover{next: []AccountTarget{{AccountID: "acc-b", Provider: &stepProvider{}}}}
	l := newLoop(t, cancelOnCall{first, cancel}, tools.NewRegistry(), WithAccountFailover(fo.fn))
	if _, err := l.Run(ctx, RunRequest{AccountID: "acc-a", Prompt: "selam"}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if len(fo.failures) != 0 {
		t.Fatalf("failover asked on a stop")
	}
}

type cancelOnCall struct {
	p      Provider
	cancel func()
}

func (c cancelOnCall) Complete(ctx context.Context, req ProviderRequest, onEvent func(ProviderEvent)) (ProviderResult, error) {
	c.cancel()
	return c.p.Complete(ctx, req, onEvent)
}

// Every account tried in turn; when none is left the Run ends on the last
// failure, its error event says the reason and the last account, and the
// text is the error's own.
func TestFailoverExhausted(t *testing.T) {
	first := &stepProvider{steps: []failStep{{err: httpFailure(402, "", "")}}}
	second := &stepProvider{steps: []failStep{{err: httpFailure(429, "", "quota_exhausted")}}}
	fo := &fixedFailover{next: []AccountTarget{{AccountID: "acc-b", Provider: second}}}
	l := newLoop(t, first, tools.NewRegistry(), WithAccountFailover(fo.fn))
	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{AccountID: "acc-a", Prompt: "selam"}, collect(&events))
	if err == nil {
		t.Fatal("no error")
	}
	if len(fo.failures) != 2 || fo.failures[1].AccountID != "acc-b" {
		t.Fatalf("failures %+v", fo.failures)
	}
	last := events[len(events)-1]
	if last.Type != "error" || last.ErrorClass != FailoverQuotaExhausted || last.Account != "acc-b" {
		t.Fatalf("last %+v", last)
	}
	if len(res.Messages) != 1 {
		t.Fatalf("conversation %+v", res.Messages)
	}
}

// Without a failover a Run's requests, events and receipts are what they
// were: the same failure ends it with the same single error event and one
// turn line.
func TestNoFailoverUnchanged(t *testing.T) {
	first := &stepProvider{steps: []failStep{{partial: "yarım", err: httpFailure(429, "", "quota_exhausted")}}}
	dir := t.TempDir()
	l := newLoop(t, first, tools.NewRegistry(), WithReceipts(receipt.NewWriter(dir)))
	var events []router.StreamEvent
	_, err := l.Run(context.Background(), RunRequest{AccountID: "acc-a", Prompt: "selam"}, collect(&events))
	if err == nil || first.count() != 1 {
		t.Fatalf("err %v, requests %d", err, first.count())
	}
	data, _ := json.Marshal(events)
	if got := string(data); strings.Contains(got, "account") || strings.Contains(got, "error_class") || len(events) != 2 {
		t.Fatalf("events %s", got)
	}
	lines := readReceipts(t, dir)
	if len(lines) != 1 || lines[0].AccountID != "acc-a" || lines[0].Result != receipt.ResultRateLimited {
		t.Fatalf("receipts %+v", lines)
	}
}
