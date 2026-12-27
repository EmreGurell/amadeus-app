//go:build !windows

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"amadeus/internal/harness/tools"
)

// appKillWindow is how long the desktop app waits after SIGTERM before it
// SIGKILLs the gateway (src-tauri services.rs SHUTDOWN_WAIT).
const appKillWindow = 2 * time.Second

// startShutdownJob starts, through Bash, a job whose shell dies on SIGTERM
// while its child ignores SIGTERM and holds the output pipe - the job that
// used to outlive shutdown - and returns the child's pid once it runs.
func startShutdownJob(t *testing.T, jobs *tools.JobManager) int {
	t.Helper()
	dir := t.TempDir()
	wd, err := tools.NewWorkdir(dir)
	if err != nil {
		t.Fatal(err)
	}
	wd.ConfigureJobs(tools.JobScope{Manager: jobs, Session: "kapanis"})
	reg := tools.NewCoreRegistry(wd)
	call := func(name string, args map[string]any) tools.Result {
		input, _ := json.Marshal(args)
		return reg.Dispatch(context.Background(), tools.Call{ID: "call-1", Name: name, Input: input})
	}
	res := call(tools.ToolBash, map[string]any{
		"command":           `(trap "" TERM; sh -c 'echo $$ > child.pid; echo hazir; exec sleep 300') & wait`,
		"run_in_background": true,
	})
	id := regexp.MustCompile(`\bbg-[0-9a-f]{6}\b`).FindString(res.Output)
	if res.IsError || id == "" {
		t.Fatalf("start = %q", res.Output)
	}
	if mon := call(tools.ToolMonitor, map[string]any{"job_id": id, "wait_ms": 20000, "pattern": "^hazir$"}); !strings.Contains(mon.Output, "desen eşleşti") {
		t.Fatalf("Monitor = %q", mon.Output)
	}
	data, err := os.ReadFile(filepath.Join(dir, "child.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	return pid
}

// waitProcessGone blocks until pid has exited (gone, or a zombie its new
// parent has not reaped yet); the timeout only fails a process that lives.
func waitProcessGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		if out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output(); err != nil || strings.HasPrefix(strings.TrimSpace(string(out)), "Z") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("process %d is still alive", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestBackgroundJobsStopWhenShutdownBegins: the shutdown signal (ctx done)
// starts killing jobs at once, on its own goroutine, and they are dead
// within the app's SIGTERM-to-SIGKILL window - not after the HTTP server's
// drain. New jobs are refused from that moment.
func TestBackgroundJobsStopWhenShutdownBegins(t *testing.T) {
	jobs := tools.NewJobManager() // the gateway's real limits
	child := startShutdownJob(t, jobs)

	ctx, cancel := context.WithCancel(context.Background())
	done := stopBackgroundJobsOnShutdown(ctx, jobs, t.Logf)
	select {
	case <-done:
		t.Fatal("jobs stopped before shutdown began")
	default:
	}
	start := time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("shutdown never finished stopping jobs")
	}
	if took := time.Since(start); took >= appKillWindow {
		t.Fatalf("stopping jobs took %s, the app kills the gateway after %s", took, appKillWindow)
	}
	waitProcessGone(t, child)
	if jobs.Running() != 0 {
		t.Fatalf("%d jobs still running", jobs.Running())
	}

	// The late call at the end of main returns at once: nothing left to stop.
	start = time.Now()
	closeBackgroundJobs(jobs, t.Logf)
	if took := time.Since(start); took > time.Second {
		t.Fatalf("the second close took %s", took)
	}
}

// A nil manager (no harness dir) is fine: the returned channel is closed.
func TestStopBackgroundJobsOnShutdownWithoutManager(t *testing.T) {
	select {
	case <-stopBackgroundJobsOnShutdown(context.Background(), nil, t.Logf):
	case <-time.After(time.Second):
		t.Fatal("nil manager: channel not closed")
	}
}
