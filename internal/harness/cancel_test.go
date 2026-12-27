package harness

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/history"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// stopAwareProvider fails a request on a dead context the way the adapters
// do (TransportError over the context's error), and answers the rest from
// the scripted turns.
type stopAwareProvider struct {
	*scriptedProvider
	// block, when set, makes the request with this index wait for its
	// context to end, after started is closed.
	block   int
	started chan struct{}
}

func (p *stopAwareProvider) Complete(ctx context.Context, req ProviderRequest, onEvent func(ProviderEvent)) (ProviderResult, error) {
	p.mu.Lock()
	idx := p.calls
	p.mu.Unlock()
	if p.started != nil && idx == p.block {
		p.mu.Lock()
		p.calls++
		p.gotReqs = append(p.gotReqs, req)
		p.mu.Unlock()
		onEvent(ProviderEvent{Type: EventText, Delta: "yarım"})
		close(p.started)
		<-ctx.Done()
	}
	if ctx.Err() != nil {
		return ProviderResult{}, TransportError(ctx, fmt.Errorf("test: sunucuya ulaşılamadı: %w", ctx.Err()))
	}
	return p.scriptedProvider.Complete(ctx, req, onEvent)
}

func errorEvents(events []router.StreamEvent) []router.StreamEvent {
	var out []router.StreamEvent
	for _, ev := range events {
		if ev.Type == "error" {
			out = append(out, ev)
		}
	}
	return out
}

// A Run stopped while its approval waits asks the provider nothing more:
// the denied result is the conversation's end and the Run ends canceled,
// without an error event (the live run showed "sunucuya ulaşılamadı ...
// context canceled" after a stop).
func TestStoppedRunAsksTheProviderNothingMore(t *testing.T) {
	reg := tools.NewRegistry()
	write := &echoTool{name: "Write"}
	reg.Register(write)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gate := approval.NewGate(approval.AskerFunc(func(ctx context.Context, _ approval.Request) (approval.Decision, error) {
		cancel()
		return approval.DecisionDeny, ctx.Err()
	}))
	p := &stopAwareProvider{scriptedProvider: &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("1", "Write", `{"path":"a.txt","content":"x"}`)}},
	}}}
	l := newLoop(t, p, reg, WithGate(gate))

	var events []router.StreamEvent
	res, err := l.Run(ctx, RunRequest{SessionID: "s1", Prompt: "yaz"}, func(ev router.StreamEvent) { events = append(events, ev) })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}
	if p.calls != 1 {
		t.Fatalf("provider asked %d times, want 1", p.calls)
	}
	if got := errorEvents(events); len(got) != 0 {
		t.Fatalf("error events %+v", got)
	}
	if len(write.inputs) != 0 {
		t.Fatal("the stopped call ran")
	}
	if n := len(res.Messages); n != 3 || res.Messages[2].Role != RoleTool || !res.Messages[2].IsError {
		t.Fatalf("messages %+v", res.Messages)
	}
}

// A Run stopped while a request is in flight ends canceled, not as the
// provider's failure: no error event, no "harness: turn" wrapping, the
// conversation as far as it got. Stopping between calls already ended so.
func TestRunStoppedDuringARequestIsNoProviderError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &stopAwareProvider{scriptedProvider: &scriptedProvider{}, block: 0, started: make(chan struct{})}
	l := newLoop(t, p, tools.NewRegistry())
	go func() { <-p.started; cancel() }()

	var events []router.StreamEvent
	res, err := l.Run(ctx, RunRequest{SessionID: "s1", Prompt: "say"}, func(ev router.StreamEvent) { events = append(events, ev) })
	if !errors.Is(err, context.Canceled) || err.Error() != context.Canceled.Error() {
		t.Fatalf("Run = %v, want context.Canceled itself", err)
	}
	if got := errorEvents(events); len(got) != 0 {
		t.Fatalf("error events %+v", got)
	}
	if len(res.Messages) != 1 || res.Messages[0].Content != "say" {
		t.Fatalf("messages %+v", res.Messages)
	}
}

// A provider that fails on its own still ends the Run with one error event:
// only a dead context changes how a failed request reads.
func TestProviderFailureIsStillAnErrorEvent(t *testing.T) {
	p := &scriptedProvider{err: Permanent("test", errors.New("test: HTTP 400"))}
	l := newLoop(t, p, tools.NewRegistry())
	var events []router.StreamEvent
	_, err := l.Run(context.Background(), RunRequest{Prompt: "x"}, func(ev router.StreamEvent) { events = append(events, ev) })
	if err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v", err)
	}
	if got := errorEvents(events); len(got) != 1 {
		t.Fatalf("error events %+v", got)
	}
}

// What was said before a stop reaches the history (Recall) even though the
// Run's context is dead when it is written: the answer that came back as the
// stop landed and the result of the call that ran.
func TestStoppedRunStillRecordsHistory(t *testing.T) {
	store, err := history.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reg := tools.NewRegistry()
	reg.Register(&echoTool{name: "Read"})
	p := &scriptedProvider{
		turns: []ProviderResult{{StopReason: StopToolUse, Content: "dosyaya bakıyorum", ToolCalls: []ToolCall{toolCall("1", "Read", `{}`)}}},
		// The stop lands while the response is coming back.
		emit: func(int, func(ProviderEvent)) { cancel() },
	}
	l := newLoop(t, p, reg, WithHistory(store))
	if _, err := l.Run(ctx, RunRequest{SessionID: "s1", AgentID: "hera", Prompt: "bak"}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v", err)
	}
	msgs, err := store.Session(context.Background(), "s1", 0)
	if err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, m := range msgs {
		roles = append(roles, m.Role+":"+m.Content)
	}
	if len(msgs) < 2 || msgs[1].Content != "dosyaya bakıyorum" {
		t.Fatalf("history %q", roles)
	}
}
