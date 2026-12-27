package cliexec

import (
	"amadeus/internal/accounts"
	"amadeus/internal/router"
	"amadeus/internal/turnbudget"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestCLIContextBudgetTimeout(t *testing.T) {
	for _, budgeted := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy", true: "budget"}[budgeted], func(t *testing.T) {
			ctx := context.Background()
			if budgeted {
				var b *turnbudget.Budget
				ctx, b = turnbudget.New(ctx)
				defer b.Close()
			}
			ctx, cancel := turnbudget.WithTimeout(ctx, 30*time.Millisecond)
			defer cancel()
			cmd := exec.CommandContext(ctx, "sh", "-c", "sleep 5")
			isolateProcessGroup(cmd)
			_, err := (&Executor{}).runCommandStream(ctx, accounts.Account{Command: "sh", Brand: "claude"}, cmd, "", nil, nil, streamTurn{}, func(_ router.StreamEvent) {}, cancel)
			if budgeted && !errors.Is(err, turnbudget.ErrTimeout) {
				t.Fatal(err)
			}
			if !budgeted && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal(err)
			}
		})
	}
}

func TestExecutorUsesPausedBudget(t *testing.T) {
	script := filepath.Join(t.TempDir(), "fake-cli")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 0.8\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, b := turnbudget.New(context.Background())
	defer b.Close()
	b.Pause()
	done := make(chan error, 1)
	go func() {
		_, err := (&Executor{Timeout: 500 * time.Millisecond}).Run(ctx, accounts.Account{Command: script}, "", nil, "", nil)
		done <- err
	}()
	time.Sleep(600 * time.Millisecond)
	b.Resume()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
