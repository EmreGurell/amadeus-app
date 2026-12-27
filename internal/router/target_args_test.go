package router

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"amadeus/internal/receipt"
)

func TestRoute_ModelTargetUsesBrandCLIOptions(t *testing.T) {
	tests := []struct {
		name   string
		brand  string
		model  string
		effort string
		fast   bool
		want   []string
	}{
		{
			name:   "Claude",
			brand:  "claude",
			model:  "claude-opus-4-1-20250805",
			effort: "high",
			fast:   true,
			want:   []string{"--model", "claude-opus-4-1-20250805", "--effort", "high", "--settings", `{"fastMode":true}`},
		},
		{
			name:   "Codex",
			brand:  "codex",
			model:  "gpt-5-codex",
			effort: "ultra",
			fast:   true,
			want:   []string{"-m", "gpt-5-codex", "-c", "model_reasoning_effort=ultra", "-c", "service_tier=priority"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pool := testPool(t)
			exec := &fakeExecutor{byAccount: map[string]Result{tc.brand + "-1": {ExitCode: 0}}, errs: map[string]error{}}
			r := New(pool, exec, receipt.NewWriter(t.TempDir()))
			resp, err := r.Route(context.Background(), Request{
				Brand: tc.brand, Model: tc.model, Effort: tc.effort, Fast: tc.fast, Prompt: "run",
			})
			if err != nil {
				t.Fatalf("Route: %v", err)
			}
			if resp.AccountID != tc.brand+"-1" {
				t.Fatalf("account = %q, want %s-1", resp.AccountID, tc.brand)
			}
			if len(exec.argCalls) != 1 || !reflect.DeepEqual(exec.argCalls[0], tc.want) {
				t.Fatalf("args = %v, want %v", exec.argCalls, tc.want)
			}
		})
	}
}

func TestRoute_ModelTargetDoesNotCrossProviderOnRateLimit(t *testing.T) {
	pool := testPool(t)
	exec := &fakeExecutor{
		byAccount: map[string]Result{
			"claude-1": {ExitCode: 1, Stderr: "rate limit 429"},
			"claude-2": {ExitCode: 1, Stderr: "rate limit 429"},
			"codex-1":  {ExitCode: 0, Stdout: "wrong provider must not run"},
		},
		errs: map[string]error{},
	}
	r := New(pool, exec, receipt.NewWriter(t.TempDir()))
	_, err := r.Route(context.Background(), Request{
		Brand: "claude", Model: "claude-opus-4-1-20250805", Prompt: "run",
	})
	if !errors.Is(err, ErrNoAvailableAccount) {
		t.Fatalf("Route error = %v, want ErrNoAvailableAccount", err)
	}
	if !reflect.DeepEqual(exec.calls, []string{"claude-1", "claude-2"}) {
		t.Fatalf("accounts called = %v, want Claude accounts only", exec.calls)
	}
}
