//go:build unix

package cliexec

import (
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"amadeus/internal/accounts"
)

// QA-1 açık 4. Stopping a task has to stop the agent's children too: a CLI
// agent runs shells, git and whatever else the model asked for, and those keep
// the workdir open long after the parent is gone. exec.CommandContext only
// signals the process it started, so cancellation used to leave them running.
func TestRunCancellationKillsTheWholeProcessGroup(t *testing.T) {
	dir := t.TempDir()
	childPIDFile := filepath.Join(dir, "child.pid")
	// A fake CLI that spawns a long-lived child, reports its pid, and then
	// waits - the shape of a real agent mid-tool-call.
	script := writeScript(t, `sleep 60 &
echo $! > "`+childPIDFile+`"
sleep 60`)
	acc := accounts.Account{ID: "claude-1", Brand: "claude", Command: script, Active: true}

	ctx, cancel := context.WithCancel(context.Background())
	executor := &Executor{Timeout: time.Minute}
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		_, _ = executor.Run(ctx, acc, "prompt", nil, dir, nil)
	}()

	childPID := waitForPID(t, childPIDFile)
	cancel()

	select {
	case <-runDone:
	case <-time.After(10 * time.Second):
		t.Fatal("iptal edilen çağrı zamanında dönmedi")
	}
	waitForProcessGone(t, childPID)
}

func waitForPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			if pid, convErr := strconv.Atoi(strings.TrimSpace(string(data))); convErr == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("alt süreç pid'i yazılmadı: %s", path)
	return 0
}

// waitForProcessGone polls signal 0, which reports whether the process still
// exists without disturbing it.
func waitForProcessGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL) // never leave a stray sleep behind
	t.Fatalf("alt süreç %d iptalden sonra da yaşıyor", pid)
}

func TestDurableTurnCancelAndShutdownKillStreamingProcessGroup(t *testing.T) {
	for _, stop := range []string{"cancel", "shutdown"} {
		t.Run(stop, func(t *testing.T) {
			dir := t.TempDir()
			childPIDFile := filepath.Join(dir, "child.pid")
			script := writeScript(t, `sleep 60 &
echo $! > "`+childPIDFile+`"
printf '%s\n' '{"type":"thread.started","thread_id":"durable-provider"}'
wait`)
			registry := turnregistry.New()
			defer registry.Shutdown()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			executor := New(t.TempDir())
			turn, err := registry.Start(turnregistry.Info{}, cancel, func(emit func(router.StreamEvent)) error {
				_, err := executor.RunStream(ctx, accounts.Account{ID: "fake", Brand: "codex", Command: script, Active: true}, "test", nil, dir, "", nil, emit)
				return err
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			sub := turn.InitialSubscription()
			defer sub.Close()
			childPID := waitForPID(t, childPIDFile)
			if stop == "cancel" {
				registry.Cancel(turn.ID())
			} else {
				registry.Shutdown()
			}
			select {
			case <-turn.Done():
			case <-time.After(10 * time.Second):
				t.Fatal("registry did not reap executor")
			}
			waitForProcessGone(t, childPID)
		})
	}
}
