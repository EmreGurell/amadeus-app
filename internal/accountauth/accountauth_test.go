package accountauth

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeBuilder returns a CommandBuilder that ignores brand/configDir and
// always runs script via `sh -c` - the same "real subprocess, fake CLI"
// pattern internal/router's tests use (a real sh process, not a mocked
// exec.Cmd), since what's under test is JobTable's own parsing/timeout/
// cancel logic, not RealCommand's brand dispatch (covered separately below).
func fakeBuilder(script string) CommandBuilder {
	return func(ctx context.Context, brand, configDir string) (*exec.Cmd, error) {
		return exec.CommandContext(ctx, "sh", "-c", script), nil
	}
}

func waitForStatus(t *testing.T, table *JobTable, sessionID string, want Status) LoginJob {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		job, ok := table.Get(sessionID)
		if !ok {
			t.Fatalf("Get(%s): not found", sessionID)
		}
		if job.Status == want {
			return job
		}
		time.Sleep(10 * time.Millisecond)
	}
	job, _ := table.Get(sessionID)
	t.Fatalf("timed out waiting for status %s, last seen: %+v", want, job)
	return LoginJob{}
}

func TestStartParsesCodexURLAndCode(t *testing.T) {
	script := `
echo "Follow these steps to sign in with ChatGPT using device code authorization:"
echo "1. Open this link in your browser and sign in to your account"
echo "   https://auth.openai.com/codex/device"
echo "2. Enter this one-time code (expires in 15 minutes)"
echo "   93F8-QIDRQ"
exit 0
`
	table := NewJobTable(fakeBuilder(script), 5*time.Second)
	sessionID, err := table.Start("codex-2", "codex", t.TempDir())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	job := waitForStatus(t, table, sessionID, StatusDone)
	if job.AuthURL != "https://auth.openai.com/codex/device" {
		t.Fatalf("AuthURL = %q, want the real captured device URL", job.AuthURL)
	}
	if job.UserCode != "93F8-QIDRQ" {
		t.Fatalf("UserCode = %q, want 93F8-QIDRQ", job.UserCode)
	}
}

func TestStartParsesClaudeURLWithNoCode(t *testing.T) {
	script := `
echo "Opening browser to sign in..."
echo "If the browser didn't open, visit: https://claude.com/cai/oauth/authorize?code=true&client_id=abc"
echo "Login successful."
exit 0
`
	table := NewJobTable(fakeBuilder(script), 5*time.Second)
	sessionID, err := table.Start("claude-3", "claude", t.TempDir())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	job := waitForStatus(t, table, sessionID, StatusDone)
	if !strings.HasPrefix(job.AuthURL, "https://claude.com/cai/oauth/authorize") {
		t.Fatalf("AuthURL = %q, want the real captured claude oauth URL", job.AuthURL)
	}
	if job.UserCode != "" {
		t.Fatalf("UserCode = %q, want empty (claude's flow never prints one)", job.UserCode)
	}
}

func TestStartExitNonZeroIsError(t *testing.T) {
	table := NewJobTable(fakeBuilder(`echo "denied"; exit 1`), 5*time.Second)
	sessionID, err := table.Start("claude-3", "claude", t.TempDir())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	job := waitForStatus(t, table, sessionID, StatusError)
	if job.ErrorMessage == "" {
		t.Fatal("ErrorMessage empty, want the real exec error")
	}
}

func TestStartTimesOut(t *testing.T) {
	table := NewJobTable(fakeBuilder(`sleep 5`), 100*time.Millisecond)
	sessionID, err := table.Start("claude-3", "claude", t.TempDir())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	job := waitForStatus(t, table, sessionID, StatusError)
	if !strings.Contains(job.ErrorMessage, "timed out") {
		t.Fatalf("ErrorMessage = %q, want a timeout message", job.ErrorMessage)
	}
}

func TestCancelKillsSubprocessAndMarksCancelled(t *testing.T) {
	table := NewJobTable(fakeBuilder(`sleep 5`), 5*time.Second)
	sessionID, err := table.Start("claude-3", "claude", t.TempDir())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Give the subprocess a moment to actually start before cancelling.
	time.Sleep(50 * time.Millisecond)
	if err := table.Cancel(sessionID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	job, ok := table.Get(sessionID)
	if !ok {
		t.Fatal("Get after Cancel: not found")
	}
	if job.Status != StatusCancelled {
		t.Fatalf("Status = %q, want cancelled", job.Status)
	}

	// The background wait() goroutine racing in afterward must not
	// clobber the cancelled status with an error status.
	time.Sleep(200 * time.Millisecond)
	job, _ = table.Get(sessionID)
	if job.Status != StatusCancelled {
		t.Fatalf("Status after wait() settles = %q, want it to stay cancelled", job.Status)
	}
}

func TestCancelUnknownSessionReturnsErrNotFound(t *testing.T) {
	table := NewJobTable(fakeBuilder(`exit 0`), 5*time.Second)
	if err := table.Cancel("does-not-exist"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Cancel: err = %v, want ErrNotFound", err)
	}
}

func TestSecondStartWhileRunningReturnsErrLoginInProgress(t *testing.T) {
	table := NewJobTable(fakeBuilder(`sleep 5`), 5*time.Second)
	if _, err := table.Start("claude-3", "claude", t.TempDir()); err != nil {
		t.Fatalf("first Start: %v", err)
	}

	_, err := table.Start("codex-2", "codex", t.TempDir())
	if !errors.Is(err, ErrLoginInProgress) {
		t.Fatalf("second Start: err = %v, want ErrLoginInProgress", err)
	}
}

func TestStartAllowedAgainAfterPreviousJobFinished(t *testing.T) {
	table := NewJobTable(fakeBuilder(`exit 0`), 5*time.Second)
	firstID, err := table.Start("claude-3", "claude", t.TempDir())
	if err != nil {
		t.Fatalf("first Start: %v", err)
	}
	waitForStatus(t, table, firstID, StatusDone)

	secondID, err := table.Start("codex-2", "codex", t.TempDir())
	if err != nil {
		t.Fatalf("second Start after first finished: %v", err)
	}
	if secondID == firstID {
		t.Fatal("second Start returned the same sessionID as the first")
	}
}

func TestUnsupportedBrandRecordsErrorJob(t *testing.T) {
	table := NewJobTable(RealCommand, 5*time.Second)
	sessionID, err := table.Start("ollama-1", "ollama", t.TempDir())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	job := waitForStatus(t, table, sessionID, StatusError)
	if !strings.Contains(job.ErrorMessage, "no login flow") {
		t.Fatalf("ErrorMessage = %q, want a no-login-flow message", job.ErrorMessage)
	}
}

// TestStartCreatesConfigDirIfMissing covers a real bug found dogfooding
// this feature (2026-08-24): both claude and codex refuse to run at all if
// CLAUDE_CONFIG_DIR/CODEX_HOME points at a directory that doesn't exist yet
// (codex: "CODEX_HOME points to ..., but that path does not exist", exit 1,
// before ever printing a URL) - a fresh account's configDir never exists on
// first login, so Start must create it.
func TestStartCreatesConfigDirIfMissing(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "does-not-exist-yet")
	table := NewJobTable(fakeBuilder(`exit 0`), 5*time.Second)

	sessionID, err := table.Start("claude-3", "claude", configDir)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForStatus(t, table, sessionID, StatusDone)

	if info, statErr := os.Stat(configDir); statErr != nil || !info.IsDir() {
		t.Fatalf("configDir %s was not created: stat err=%v", configDir, statErr)
	}
}

func TestRealCommandBuildsClaudeAndCodexInvocations(t *testing.T) {
	claudeCmd, err := RealCommand(context.Background(), "claude", "/tmp/x")
	if err != nil {
		t.Fatalf("RealCommand(claude): %v", err)
	}
	if got := strings.Join(claudeCmd.Args, " "); !strings.Contains(got, "auth login --claudeai") {
		t.Fatalf("claude args = %q, want it to contain 'auth login --claudeai'", got)
	}
	if !containsEnv(claudeCmd.Env, "CLAUDE_CONFIG_DIR=/tmp/x") {
		t.Fatalf("claude env = %v, want CLAUDE_CONFIG_DIR=/tmp/x", claudeCmd.Env)
	}

	codexCmd, err := RealCommand(context.Background(), "codex", "/tmp/y")
	if err != nil {
		t.Fatalf("RealCommand(codex): %v", err)
	}
	if got := strings.Join(codexCmd.Args, " "); !strings.Contains(got, "login --device-auth") {
		t.Fatalf("codex args = %q, want it to contain 'login --device-auth'", got)
	}
	if !containsEnv(codexCmd.Env, "CODEX_HOME=/tmp/y") {
		t.Fatalf("codex env = %v, want CODEX_HOME=/tmp/y", codexCmd.Env)
	}

	if _, err := RealCommand(context.Background(), "copilot", "/tmp/z"); err == nil || !strings.Contains(err.Error(), "no login flow") {
		t.Fatalf("RealCommand(copilot) err = %v, want no login flow", err)
	}
}

func containsEnv(env []string, want string) bool {
	for _, e := range env {
		if e == want {
			return true
		}
	}
	return false
}

// A CLI with one login for the whole computer (agy): when it is signed in the
// job ends with that login, and only otherwise a browser login starts.
func TestRealCommandUsesTheComputersOwnLogin(t *testing.T) {
	for name, tc := range map[string]struct {
		exit string
		want string
	}{"signed in": {"0", "login --status"}, "signed out": {"1", "login"}} {
		t.Run(name, func(t *testing.T) {
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "agy"), []byte("#!/bin/sh\nexit "+tc.exit+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			cmd, err := RealCommand(context.Background(), "antigravity", "/tmp/z")
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(cmd.Args[1:], " "); got != tc.want {
				t.Fatalf("args = %q, want %q", got, tc.want)
			}
		})
	}
}
