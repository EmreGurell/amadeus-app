package router

import (
	"context"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/receipt"
)

// forkImageExecutor is a stream executor that can branch and watch Codex
// image generation; it records the fork it was handed.
type forkImageExecutor struct {
	*fakeStreamExecutor
	forks []StreamFork
}

func (f *forkImageExecutor) RunForkStream(_ context.Context, a accounts.Account, fork StreamFork, _ string, _ []string, _ string, _ *agents.Agent, _ []StreamAttachment, onStart func() error, onEvent func(StreamEvent)) (Result, error) {
	f.calls = append(f.calls, a.ID)
	f.forks = append(f.forks, fork)
	if onStart != nil {
		if err := onStart(); err != nil {
			return Result{}, err
		}
	}
	onEvent(StreamEvent{Type: "done"})
	return Result{}, nil
}

func (f *forkImageExecutor) RunStreamWithImageGeneration(ctx context.Context, a accounts.Account, prompt string, args []string, workDir string, cliSessionID string, agent *agents.Agent, onEvent func(StreamEvent)) (Result, error) {
	return f.RunStream(ctx, a, prompt, args, workDir, cliSessionID, agent, onEvent)
}

// A Codex branch turn runs through RunForkStream instead of the image
// generation path, so the router hands it the watch decision (N45): the turn
// watches for generated images whichever way the executor runs it.
func TestRouteStreamHandsTheImageWatchToAForkTurn(t *testing.T) {
	for _, watch := range []bool{true, false} {
		exec := &forkImageExecutor{fakeStreamExecutor: newFakeStreamExecutor()}
		r := New(testPool(t), exec, receipt.NewWriter(t.TempDir()), withTestCodexHome(t))
		err := r.RouteStream(context.Background(), StreamRequest{
			Brand: "codex",
			PrepareCandidate: func(_ context.Context, c StreamCandidate) (PreparedStream, error) {
				return PreparedStream{WatchCodexImageGen: watch, Fork: &StreamFork{ParentCLISessionID: "p", Anchor: "a", Prompt: "x"}}, nil
			},
		}, func(StreamEvent) {})
		if err != nil {
			t.Fatalf("RouteStream: %v", err)
		}
		if len(exec.forks) != 1 || exec.forks[0].WatchCodexImageGen != watch || exec.forks[0].ParentCLISessionID != "p" {
			t.Fatalf("watch %v: forks = %+v", watch, exec.forks)
		}
	}
}
