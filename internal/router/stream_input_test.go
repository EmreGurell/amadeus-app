package router

import (
	"context"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/receipt"
)

// inputStreamExecutor records whether RouteStream chose RunStreamWithInput.
type inputStreamExecutor struct {
	*fakeStreamExecutor
	inputs []*TurnInput
}

func (f *inputStreamExecutor) RunStreamWithInput(ctx context.Context, a accounts.Account, prompt string, args []string, workDir, sessionID string, agent *agents.Agent, input *TurnInput, onEvent func(StreamEvent)) (Result, error) {
	f.inputs = append(f.inputs, input)
	return f.RunStream(ctx, a, prompt, args, workDir, sessionID, agent, onEvent)
}

func (f *inputStreamExecutor) RunCompactStream(ctx context.Context, a accounts.Account, args []string, workDir, sessionID string, agent *agents.Agent, onEvent func(StreamEvent)) (Result, error) {
	return f.RunStream(ctx, a, "", args, workDir, sessionID, agent, onEvent)
}

// H2.8b: a plain streamed turn that carries a TurnInput runs through
// RunStreamWithInput; without one, or on a compaction turn, through the usual
// paths. An executor without the method runs the turn as before.
func TestRouteStreamHandsTheTurnInputToAnInputExecutor(t *testing.T) {
	pool := testPool(t)
	exec := &inputStreamExecutor{fakeStreamExecutor: newFakeStreamExecutor()}
	exec.eventsByAccount["claude-1"] = []StreamEvent{{Type: "done"}}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))
	input := NewTurnInput(nil)

	if err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi", Input: input}, func(StreamEvent) {}); err != nil {
		t.Fatal(err)
	}
	if len(exec.inputs) != 1 || exec.inputs[0] != input {
		t.Fatalf("inputs = %v", exec.inputs)
	}
	if err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi"}, func(StreamEvent) {}); err != nil {
		t.Fatal(err)
	}
	compact := func(ctx context.Context, c StreamCandidate) (PreparedStream, error) {
		return PreparedStream{Args: c.Args, Compact: true}, nil
	}
	if err := r.RouteStream(context.Background(), StreamRequest{Brand: "claude", CLISessionID: "s", Input: input, PrepareCandidate: compact}, func(StreamEvent) {}); err != nil {
		t.Fatal(err)
	}
	if len(exec.inputs) != 1 || len(exec.calls) != 3 {
		t.Fatalf("inputs = %d calls = %v", len(exec.inputs), exec.calls)
	}

	plain := newFakeStreamExecutor()
	plain.eventsByAccount["claude-1"] = []StreamEvent{{Type: "done"}}
	if err := New(pool, plain, receipt.NewWriter(t.TempDir())).RouteStream(context.Background(), StreamRequest{Brand: "claude", Prompt: "hi", Input: input}, func(StreamEvent) {}); err != nil {
		t.Fatal(err)
	}
	if len(plain.calls) != 1 {
		t.Fatalf("plain calls = %v", plain.calls)
	}
}

type countingPort struct{ reserves int }

func (p *countingPort) Reserve() (TurnInputReservation, bool) { p.reserves++; return nil, false }

// TurnInput: nothing to reserve before Open or after Close; deliveries add up
// across processes; Close of an old process does not drop a newer one.
func TestTurnInputLifecycle(t *testing.T) {
	opened := 0
	input := NewTurnInput(func() { opened++ })
	if _, ok := input.Reserve(); ok {
		t.Fatal("reserve before open")
	}
	first, second := &countingPort{}, &countingPort{}
	input.Open(first)
	input.Open(second)
	input.Close(first, []TurnInputDelivery{{Message: TurnInputMessage{ID: "a"}}})
	_, _ = input.Reserve()
	if opened != 2 || first.reserves != 0 || second.reserves != 1 {
		t.Fatalf("opened=%d first=%d second=%d", opened, first.reserves, second.reserves)
	}
	input.Close(second, []TurnInputDelivery{{Message: TurnInputMessage{ID: "b"}, Processed: true}})
	if _, ok := input.Reserve(); ok || second.reserves != 1 {
		t.Fatal("reserve after close reached the port")
	}
	if d := input.Deliveries(); len(d) != 2 || d[0].Message.ID != "a" || !d[1].Processed {
		t.Fatalf("deliveries = %+v", d)
	}
	var none *TurnInput
	if _, ok := none.Reserve(); ok || none.Deliveries() != nil {
		t.Fatal("nil TurnInput")
	}
}
