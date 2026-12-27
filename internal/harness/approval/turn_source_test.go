package approval

import (
	"context"
	"testing"
)

// turnOf is the TurnID Pending reports for id.
func turnOf(t *testing.T, b *Broker, id string) string {
	t.Helper()
	for _, p := range b.Pending() {
		if p.ID == id {
			return p.TurnID
		}
	}
	t.Fatalf("%s is not pending", id)
	return ""
}

// A request is a turn's only when the turn asked it (WithTurn) and the
// turn's own stream is attached to the session (AttachTurn) as it is raised.
func TestAskTiesARequestToItsTurnOnlyWhenBothAgree(t *testing.T) {
	b := NewBroker()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n := 0
	ask := func(ctx context.Context, id, session string) string {
		t.Helper()
		n++
		askAsync(t, b, ctx, cancel, Request{ID: id, SessionID: session, Tool: "Bash"})
		waitForPending(t, b, n)
		return turnOf(t, b, id)
	}

	if got := ask(WithTurn(ctx, "turn-1"), "ap-no-stream", "s"); got != "" {
		t.Fatalf("no stream attached: %q", got)
	}
	detach := b.AttachTurn("s", "turn-1", func(Request) {}, nil)
	if got := ask(WithTurn(ctx, "turn-1"), "ap-mine", "s"); got != "turn-1" {
		t.Fatalf("the turn's own request: %q", got)
	}
	if got := ask(ctx, "ap-untagged", "s"); got != "" {
		t.Fatalf("a request asked for no turn: %q", got)
	}
	if got := ask(WithTurn(ctx, "turn-2"), "ap-other-turn", "s"); got != "" {
		t.Fatalf("another turn's request: %q", got)
	}
	if got := ask(WithTurn(ctx, "turn-1"), "ap-other-session", "s2"); got != "" {
		t.Fatalf("the turn's context on another session: %q", got)
	}

	// Another stream takes the session over (Attach, as /v1/harness/stream
	// does): the turn's next request is shown there, so it is not the turn's.
	other := b.Attach("s", func(Request) {})
	if got := ask(WithTurn(ctx, "turn-1"), "ap-shown-elsewhere", "s"); got != "" {
		t.Fatalf("shown on another stream: %q", got)
	}
	other()
	detach()

	// A new turn attaches: what is open stays whose it was.
	defer b.AttachTurn("s", "turn-3", func(Request) {}, nil)()
	if got := turnOf(t, b, "ap-mine"); got != "turn-1" {
		t.Fatalf("an open request moved to %q", got)
	}
	if got := ask(WithTurn(ctx, "turn-3"), "ap-next", "s"); got != "turn-3" {
		t.Fatalf("the new turn's request: %q", got)
	}
	// AttachWithWithdrawals and Attach behave as AttachTurn with no turn.
	defer b.AttachWithWithdrawals("s3", func(Request) {}, nil)()
	if got := ask(WithTurn(ctx, ""), "ap-plain", "s3"); got != "" {
		t.Fatalf("a plain stream: %q", got)
	}
}

// askAsync runs b.Ask in the background and, when the test ends, cancels ctx
// and waits for the call to return: an Ask left running past its test reads
// package-level test hooks while the next test writes them.
func askAsync(t *testing.T, b *Broker, ctx context.Context, cancel context.CancelFunc, req Request) {
	t.Helper()
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() { defer close(done); b.Ask(ctx, req) }()
}

func TestWithTurnRoundTrip(t *testing.T) {
	ctx := context.Background()
	if TurnFrom(ctx) != "" || WithTurn(ctx, "") != ctx {
		t.Fatal("empty turn")
	}
	if got := TurnFrom(WithTurn(ctx, "turn-x")); got != "turn-x" {
		t.Fatalf("TurnFrom = %q", got)
	}
}
