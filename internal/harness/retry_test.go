package harness

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// step is one Complete call of flakyProvider: it streams events, then either
// fails with err (returning partial as the adapters do mid-stream) or
// succeeds with result.
type step struct {
	events  []ProviderEvent
	partial ProviderResult
	err     error
	result  ProviderResult
}

type flakyProvider struct {
	mu    sync.Mutex
	steps []step
	calls int
	reqs  []ProviderRequest
}

func (p *flakyProvider) Complete(_ context.Context, req ProviderRequest, onEvent func(ProviderEvent)) (ProviderResult, error) {
	p.mu.Lock()
	i := p.calls
	p.calls++
	p.reqs = append(p.reqs, req)
	p.mu.Unlock()
	if i >= len(p.steps) {
		return ProviderResult{StopReason: StopEndTurn, Content: "bitti"}, nil
	}
	s := p.steps[i]
	for _, e := range s.events {
		onEvent(e)
	}
	if s.err != nil {
		return s.partial, s.err
	}
	return s.result, nil
}

func (p *flakyProvider) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// fakeSleep records requested waits without sleeping.
type fakeSleep struct {
	mu    sync.Mutex
	waits []time.Duration
	// onSleep, when set, runs inside the wait (e.g. to cancel the context).
	onSleep func()
}

func (f *fakeSleep) sleep(ctx context.Context, d time.Duration) error {
	f.mu.Lock()
	f.waits = append(f.waits, d)
	hook := f.onSleep
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return ctx.Err()
}

func testPolicy(fs *fakeSleep) RetryPolicy {
	p := DefaultRetryPolicy()
	p.Sleep = fs.sleep
	p.Jitter = func(d time.Duration) time.Duration { return d }
	return p
}

func eofErr() error {
	return Transient("stream_read", fmt.Errorf("anthropic: akış okunamadı: %w", io.ErrUnexpectedEOF))
}

// (a) Two transient failures, then success: the turn completes, only the
// successful request's tokens count, and nothing from the failed attempts is
// in the conversation.
func TestTransientFailuresAreRetriedAndDiscarded(t *testing.T) {
	partialText := ProviderEvent{Type: EventText, Delta: "yarım cevap"}
	p := &flakyProvider{steps: []step{
		{events: []ProviderEvent{partialText}, err: eofErr(),
			partial: ProviderResult{Content: "yarım cevap", InputTokens: 900, OutputTokens: 50}},
		{err: HTTPError(520, http.Header{}, errors.New("anthropic: HTTP 520: <!DOCTYPE html>")),
			partial: ProviderResult{InputTokens: 900}},
		{result: ProviderResult{StopReason: StopEndTurn, Content: "tam cevap", InputTokens: 100, OutputTokens: 7,
			CacheReadInputTokens: 3}},
	}}
	fs := &fakeSleep{}
	l := newLoop(t, p, tools.NewRegistry(), WithRetryPolicy(testPolicy(fs)))

	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{Prompt: "soru"}, collect(&events))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if p.count() != 3 {
		t.Fatalf("requests = %d, want 3", p.count())
	}
	if res.ProviderRetries != 2 {
		t.Fatalf("ProviderRetries = %d, want 2", res.ProviderRetries)
	}
	if res.InputTokens != 100 || res.OutputTokens != 7 || res.CacheReadInputTokens != 3 {
		t.Fatalf("tokens = %d/%d/%d, want only the successful request's 100/7/3",
			res.InputTokens, res.OutputTokens, res.CacheReadInputTokens)
	}
	if len(res.Messages) != 2 || res.Messages[1].Content != "tam cevap" {
		t.Fatalf("messages = %+v, want [user, assistant 'tam cevap']", res.Messages)
	}
	for _, m := range res.Messages {
		if strings.Contains(m.Content, "yarım") {
			t.Fatalf("partial content leaked into history: %+v", m)
		}
	}
	// Each resend carries the identical conversation.
	for i := 1; i < 3; i++ {
		if len(p.reqs[i].Messages) != len(p.reqs[0].Messages) {
			t.Fatalf("request %d has %d messages, want %d (same request)", i, len(p.reqs[i].Messages), len(p.reqs[0].Messages))
		}
	}
	if want := []time.Duration{time.Second, 2 * time.Second}; fmt.Sprint(fs.waits) != fmt.Sprint(want) {
		t.Fatalf("waits = %v, want %v", fs.waits, want)
	}

	var retries []router.StreamEvent
	for _, ev := range events {
		if ev.Type == "provider_retry" {
			retries = append(retries, ev)
		}
		if ev.Type == "error" {
			t.Fatalf("error event on a run that recovered: %+v", ev)
		}
	}
	if len(retries) != 2 || retries[0].Attempt != 2 || retries[1].Attempt != 3 || retries[0].MaxAttempts != 5 {
		t.Fatalf("retry events = %+v, want attempts 2 and 3 of 5", retries)
	}
	if !strings.Contains(retries[0].Message, "2/5") {
		t.Fatalf("retry message = %q, want it to show 2/5", retries[0].Message)
	}
	// The retry event comes after the failed attempt's text, so a consumer
	// can tell where the discarded part ends.
	if events[0].Type != "text" || events[1].Type != "provider_retry" {
		t.Fatalf("event order = %+v, want text then provider_retry", events[:2])
	}
}

// (b) A permanent failure is not retried.
func TestPermanentFailureIsNotRetried(t *testing.T) {
	p := &flakyProvider{steps: []step{
		{err: HTTPError(401, http.Header{}, errors.New("anthropic: kimlik reddedildi (HTTP 401)"))},
	}}
	fs := &fakeSleep{}
	l := newLoop(t, p, tools.NewRegistry(), WithRetryPolicy(testPolicy(fs)))

	res, err := l.Run(context.Background(), RunRequest{Prompt: "x"}, nil)
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v, want the 401", err)
	}
	if p.count() != 1 || len(fs.waits) != 0 || res.ProviderRetries != 0 {
		t.Fatalf("requests = %d, waits = %v, retries = %d; want 1, none, 0", p.count(), fs.waits, res.ProviderRetries)
	}
}

// An adapter error with no classification keeps the old fail-fast behavior.
func TestUnclassifiedErrorIsNotRetried(t *testing.T) {
	p := &flakyProvider{steps: []step{{err: errors.New("bilinmeyen")}}}
	l := newLoop(t, p, tools.NewRegistry(), WithRetryPolicy(testPolicy(&fakeSleep{})))
	if _, err := l.Run(context.Background(), RunRequest{Prompt: "x"}, nil); err == nil || p.count() != 1 {
		t.Fatalf("err = %v, requests = %d; want an error after 1 request", err, p.count())
	}
}

// (c) Five transient failures: the run fails after exactly 5 requests.
func TestRetriesAreCapped(t *testing.T) {
	var steps []step
	for i := 0; i < 6; i++ {
		steps = append(steps, step{err: eofErr()})
	}
	p := &flakyProvider{steps: steps}
	fs := &fakeSleep{}
	l := newLoop(t, p, tools.NewRegistry(), WithRetryPolicy(testPolicy(fs)))

	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{Prompt: "x"}, collect(&events))
	if err == nil {
		t.Fatal("Run = nil error after every attempt failed")
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(err.Error(), "5 denemeden sonra") {
		t.Fatalf("err = %v, want the last cause after 5 attempts", err)
	}
	if p.count() != 5 {
		t.Fatalf("requests = %d, want 5", p.count())
	}
	if res.ProviderRetries != 4 {
		t.Fatalf("ProviderRetries = %d, want 4", res.ProviderRetries)
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
	if fmt.Sprint(fs.waits) != fmt.Sprint(want) {
		t.Fatalf("waits = %v, want %v", fs.waits, want)
	}
	if last := events[len(events)-1]; last.Type != "error" {
		t.Fatalf("last event = %+v, want the terminal error", last)
	}
}

// (d) Cancelling while waiting returns context.Canceled at once, without
// another request.
func TestCancelDuringBackoffReturnsImmediately(t *testing.T) {
	p := &flakyProvider{steps: []step{{err: eofErr()}, {err: eofErr()}}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fs := &fakeSleep{onSleep: cancel}
	l := newLoop(t, p, tools.NewRegistry(), WithRetryPolicy(testPolicy(fs)))

	res, err := l.Run(ctx, RunRequest{Prompt: "x"}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if p.count() != 1 || res.ProviderRetries != 0 {
		t.Fatalf("requests = %d, retries = %d; want 1 and 0", p.count(), res.ProviderRetries)
	}
}

// The default sleep really honors cancellation (no fake): a 30 s wait on a
// cancelled context returns at once.
func TestDefaultSleepHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if err := DefaultRetryPolicy().sleep(ctx, 30*time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("sleep did not return on cancellation")
	}
}

// (e) A tool call that arrived in a failed attempt is never executed; only
// the successful attempt's call runs.
func TestToolCallFromFailedAttemptIsNotExecuted(t *testing.T) {
	reg := tools.NewRegistry()
	tool := &echoTool{name: "Write"}
	reg.Register(tool)

	p := &flakyProvider{steps: []step{
		{
			events:  []ProviderEvent{{Type: EventToolUse, ToolID: "bad", ToolName: "Write", Input: []byte(`{"x":"yarım"}`)}},
			partial: ProviderResult{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("bad", "Write", `{"x":"yarım"}`)}},
			err:     eofErr(),
		},
		{result: ProviderResult{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("good", "Write", `{"x":"tam"}`)}}},
		{result: ProviderResult{StopReason: StopEndTurn, Content: "yazdım"}},
	}}
	l := newLoop(t, p, reg, WithRetryPolicy(testPolicy(&fakeSleep{})))

	var events []router.StreamEvent
	res, err := l.Run(context.Background(), RunRequest{Prompt: "yaz"}, collect(&events))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	tool.mu.Lock()
	inputs := append([]string(nil), tool.inputs...)
	tool.mu.Unlock()
	if len(inputs) != 1 || inputs[0] != `{"x":"tam"}` {
		t.Fatalf("tool inputs = %v, want only the successful attempt's call", inputs)
	}
	if res.ToolCalls != 1 {
		t.Fatalf("ToolCalls = %d, want 1", res.ToolCalls)
	}
	for _, m := range res.Messages {
		for _, c := range m.ToolCalls {
			if c.ID == "bad" {
				t.Fatalf("failed attempt's call in history: %+v", m)
			}
		}
		if m.ToolCallID == "bad" {
			t.Fatalf("result for failed attempt's call in history: %+v", m)
		}
	}
	for _, ev := range events {
		if ev.CallID == "bad" {
			t.Fatalf("event for failed attempt's call: %+v", ev)
		}
	}
}

// (f) A Retry-After hint replaces the computed backoff, up to the 60 s cap.
func TestRetryAfterIsHonored(t *testing.T) {
	h := http.Header{}
	h.Set("Retry-After", "7")
	long := http.Header{}
	long.Set("Retry-After", "60")
	p := &flakyProvider{steps: []step{
		{err: HTTPError(429, h, errors.New("anthropic: hız/kota sınırı (HTTP 429)"))},
		{err: HTTPError(503, long, errors.New("anthropic: HTTP 503"))},
	}}
	fs := &fakeSleep{}
	l := newLoop(t, p, tools.NewRegistry(), WithRetryPolicy(testPolicy(fs)))

	res, err := l.Run(context.Background(), RunRequest{Prompt: "x"}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := []time.Duration{7 * time.Second, 60 * time.Second}
	if fmt.Sprint(fs.waits) != fmt.Sprint(want) {
		t.Fatalf("waits = %v, want %v", fs.waits, want)
	}
	if res.ProviderRetries != 2 {
		t.Fatalf("ProviderRetries = %d, want 2", res.ProviderRetries)
	}
}

// A hint longer than the policy will wait (a usage limit that resets in hours)
// ends the retrying at once: resending sooner than asked cannot succeed.
func TestRetryAfterBeyondTheCapIsNotRetried(t *testing.T) {
	long := http.Header{}
	long.Set("Retry-After", "7200")
	p := &flakyProvider{steps: []step{
		{err: HTTPError(429, long, errors.New("anthropic: hız/kota sınırı (HTTP 429)"))},
	}}
	fs := &fakeSleep{}
	l := newLoop(t, p, tools.NewRegistry(), WithRetryPolicy(testPolicy(fs)))

	res, err := l.Run(context.Background(), RunRequest{Prompt: "x"}, nil)
	if err == nil {
		t.Fatal("Run succeeded, want the 429 back")
	}
	if p.count() != 1 || len(fs.waits) != 0 || res.ProviderRetries != 0 {
		t.Fatalf("requests = %d, waits = %v, retries = %d; want 1, none, 0", p.count(), fs.waits, res.ProviderRetries)
	}
}

// MaxRetries 0 turns retrying off: one request, the transient error returned.
func TestZeroMaxRetriesDisablesRetrying(t *testing.T) {
	p := &flakyProvider{steps: []step{{err: eofErr()}}}
	fs := &fakeSleep{}
	policy := testPolicy(fs)
	policy.MaxRetries = 0
	l := newLoop(t, p, tools.NewRegistry(), WithRetryPolicy(policy))

	res, err := l.Run(context.Background(), RunRequest{Prompt: "x"}, nil)
	if err == nil || !IsRetryable(err) {
		t.Fatalf("err = %v, want the transient error unchanged in kind", err)
	}
	if p.count() != 1 || len(fs.waits) != 0 || res.ProviderRetries != 0 {
		t.Fatalf("requests = %d, waits = %v, retries = %d; want 1, none, 0", p.count(), fs.waits, res.ProviderRetries)
	}
}

func TestBackoffIsCappedAndJittered(t *testing.T) {
	p := DefaultRetryPolicy()
	p.Jitter = func(d time.Duration) time.Duration { return d }
	if got := p.Delay(10, eofErr()); got != 30*time.Second {
		t.Fatalf("Delay(10) = %v, want the 30s cap", got)
	}
	// Real jitter stays within ±20% of the nominal value.
	p.Jitter = nil
	for i := 0; i < 100; i++ {
		if d := p.Delay(3, eofErr()); d < 3200*time.Millisecond || d > 4800*time.Millisecond {
			t.Fatalf("Delay(3) = %v, want 4s ±20%%", d)
		}
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	cases := map[string]time.Duration{
		"":                              0,
		"5":                             5 * time.Second,
		"1.5":                           1500 * time.Millisecond,
		"-3":                            0,
		"soon":                          0,
		"Sat, 14 Nov 2026 12:00:20 GMT": 20 * time.Second,
		"Sat, 14 Nov 2026 11:00:00 GMT": 0,
		"NaN":                           0,
		"+Inf":                          24 * time.Hour,
		"1e300":                         24 * time.Hour,
		"Sat, 14 Nov 2027 12:00:00 GMT": 24 * time.Hour,
	}
	for in, want := range cases {
		if got := ParseRetryAfter(in, now); got != want {
			t.Errorf("ParseRetryAfter(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestStatusClassification(t *testing.T) {
	transient := []int{408, 409, 425, 429, 500, 502, 503, 504, 520, 521, 522, 523, 524, 529}
	permanent := []int{400, 401, 402, 403, 404, 413, 422, 501, 505}
	for _, s := range transient {
		if !TransientStatus(s) {
			t.Errorf("status %d should be transient", s)
		}
	}
	for _, s := range permanent {
		if TransientStatus(s) {
			t.Errorf("status %d should be permanent", s)
		}
	}
}

// bodyReader is a provider that reads a real response body and reports a failed
// read the way the adapters do.
type bodyReader struct {
	url string
	// got says the headers arrived: the server resets during the body read.
	got chan struct{}
}

func (p bodyReader) Complete(ctx context.Context, _ ProviderRequest, _ func(ProviderEvent)) (ProviderResult, error) {
	resp, err := http.Get(p.url)
	if err != nil {
		return ProviderResult{}, TransportError(ctx, WithoutURL(err))
	}
	defer resp.Body.Close()
	p.got <- struct{}{}
	_, err = io.ReadAll(resp.Body)
	return ProviderResult{}, StreamError(ctx, fmt.Errorf("test: akış okunamadı: %w", WithoutAddress(err)))
}

// A connection reset in the middle of an answer: neither the run's error nor
// any event names an address or a port, and it is resent as before.
func TestMidStreamResetNamesNoAddress(t *testing.T) {
	got := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 500\r\n\r\nyarım")
		buf.Flush()
		select {
		case <-got:
		case <-time.After(10 * time.Second):
			t.Error("the client never got the headers")
		}
		// Linger 0: the close is a reset, not a clean end.
		conn.(*net.TCPConn).SetLinger(0)
	}))
	defer srv.Close()
	host, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	fs := &fakeSleep{}
	l := newLoop(t, bodyReader{url: srv.URL, got: got}, tools.NewRegistry(), WithRetryPolicy(testPolicy(fs)))

	var events []router.StreamEvent
	_, err = l.Run(context.Background(), RunRequest{Prompt: "soru"}, collect(&events))

	var opErr *net.OpError
	if !errors.As(err, &opErr) || !strings.Contains(opErr.Error(), port) {
		t.Fatalf("the test needs a read error naming the address, got %v", err)
	}
	var pe *ProviderError
	if !errors.As(err, &pe) || pe.Class != "stream_read" || !pe.Transient || len(fs.waits) != 4 {
		t.Fatalf("classification changed: %#v after %d retries", pe, len(fs.waits))
	}
	if !strings.Contains(err.Error(), "bağlantı kesildi") {
		t.Fatalf("error lost its cause: %v", err)
	}
	texts := []string{err.Error()}
	failed := false
	for _, ev := range events {
		texts = append(texts, ev.Message)
		failed = failed || ev.Type == "error" && strings.Contains(ev.Message, "bağlantı kesildi")
	}
	if !failed {
		t.Fatalf("no error event says what failed: %+v", events)
	}
	for _, text := range texts {
		for _, leak := range []string{host, ":" + port, "read tcp", "->"} {
			if strings.Contains(text, leak) {
				t.Fatalf("text carries %q: %s", leak, text)
			}
		}
	}
}

func TestStreamAndTransportClassification(t *testing.T) {
	live := context.Background()
	dead, cancel := context.WithCancel(context.Background())
	cancel()

	if !IsRetryable(StreamError(live, fmt.Errorf("x: %w", io.ErrUnexpectedEOF))) {
		t.Error("mid-stream EOF should be transient")
	}
	if IsRetryable(StreamError(dead, fmt.Errorf("x: %w", io.ErrUnexpectedEOF))) {
		t.Error("a read error after cancellation should be permanent")
	}
	if IsRetryable(StreamError(live, fmt.Errorf("x: %w", context.Canceled))) {
		t.Error("context.Canceled should be permanent")
	}
	if IsRetryable(TransportError(dead, errors.New("dial"))) {
		t.Error("transport error on a cancelled context should be permanent")
	}
	if !IsRetryable(TransportError(live, fmt.Errorf("x: %w", io.EOF))) {
		t.Error("connection closed before response should be transient")
	}
	if IsRetryable(TransportError(live, errors.New(`unsupported protocol scheme ""`))) {
		t.Error("a malformed request should be permanent")
	}
}
