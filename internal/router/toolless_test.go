package router

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/receipt"
)

type toolLessTestExecutor struct {
	fakeExecutor
	call func(context.Context, accounts.Account, string, string, string, string) (Result, error)
}

func (e *toolLessTestExecutor) RunToolless(ctx context.Context, account accounts.Account, prompt, system, model, workDir string) (Result, error) {
	return e.call(ctx, account, prompt, system, model, workDir)
}

func TestToollessRoutingUsesEmptyTemporaryDirectoryAndSkipsProfile(t *testing.T) {
	profile := agents.NewUserProfileStore(filepath.Join(t.TempDir(), "user-profile.json"))
	if err := profile.Save(agents.UserProfile{Nickname: "profile-private", Instructions: "profile-instruction"}); err != nil {
		t.Fatal(err)
	}
	var directory string
	executor := &toolLessTestExecutor{call: func(_ context.Context, account accounts.Account, prompt, system, model, workDir string) (Result, error) {
		directory = workDir
		entries, err := os.ReadDir(workDir)
		if err != nil || len(entries) != 0 || account.ID != "claude-1" || prompt != "untrusted-source" || system != "summary-system" || model != "claude-haiku-test" {
			t.Fatalf("unsafe tool-free invocation: %v, %v", entries, err)
		}
		return Result{Stdout: "A summary."}, nil
	}}
	r := New(testPool(t), executor, receipt.NewWriter(t.TempDir()), WithUserProfileStore(profile))
	response, err := r.RouteToolless(context.Background(), Request{Brand: "claude", AccountID: "claude-1", Model: "claude-haiku-test", Prompt: "untrusted-source",
		AgentID: "untrusted-agent", Role: "untrusted-role", WorkDir: t.TempDir(), Args: []string{"--tools", "default"}}, "summary-system")
	if err != nil || response.Output != "A summary." {
		t.Fatalf("tool-free response = %+v, %v", response, err)
	}
	if len(executor.calls) != 0 {
		t.Fatal("tool-free request entered the normal agent executor")
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("temporary source directory was not removed")
	}
}

func TestToollessRateLimitSharesCooldownAndKeepsReceiptsContentFree(t *testing.T) {
	calls := 0
	executor := &toolLessTestExecutor{call: func(context.Context, accounts.Account, string, string, string, string) (Result, error) {
		calls++
		return Result{ExitCode: 1, Stderr: "rate limit: source-private title-private"}, nil
	}}
	path := t.TempDir()
	r := New(testPool(t), executor, receipt.NewWriter(path))
	req := Request{Brand: "claude", AccountID: "claude-1", Model: "claude-haiku-test", Prompt: "source-private title-private"}
	for i := 0; i < 2; i++ {
		if _, err := r.RouteToolless(context.Background(), req, "summary-system"); !errors.Is(err, ErrNoAvailableAccount) {
			t.Fatalf("limit error = %v", err)
		}
	}
	if calls != 1 {
		t.Fatalf("cooldown allowed %d model calls", calls)
	}
	entries, err := os.ReadDir(path)
	if err != nil || len(entries) != 1 {
		t.Fatalf("receipt files: %v, %v", entries, err)
	}
	data, err := os.ReadFile(filepath.Join(path, entries[0].Name()))
	if err != nil || strings.Contains(string(data), "source-private") || strings.Contains(string(data), "title-private") {
		t.Fatal("source content leaked into receipt")
	}
}

func TestToollessRoutingRejectsCodexAndMasksModelFailures(t *testing.T) {
	executor := &toolLessTestExecutor{call: func(context.Context, accounts.Account, string, string, string, string) (Result, error) {
		return Result{}, errors.New("source-private")
	}}
	r := New(testPool(t), executor, receipt.NewWriter(t.TempDir()))
	if _, err := r.RouteToolless(context.Background(), Request{Brand: "codex", AccountID: "codex-1", Model: "test"}, "summary-system"); !errors.Is(err, ErrToollessUnsupported) {
		t.Fatalf("Codex error = %v", err)
	}
	if _, err := r.RouteToolless(context.Background(), Request{Brand: "claude", AccountID: "claude-1", Model: "test"}, "summary-system"); err == nil || strings.Contains(err.Error(), "source-private") {
		t.Fatalf("unsafe model error = %v", err)
	}
}

func TestToollessRoutingPreservesChatCapabilityErrorWithoutSourceDiagnostics(t *testing.T) {
	resultErr := fmt.Errorf("source-private: %w", ErrModelChatUnsupported)
	executor := &toolLessTestExecutor{call: func(context.Context, accounts.Account, string, string, string, string) (Result, error) {
		return Result{}, resultErr
	}}
	r := New(testPool(t), executor, receipt.NewWriter(t.TempDir()))
	_, err := r.RouteToolless(context.Background(), Request{Brand: "claude", AccountID: "claude-1", Model: "test", Prompt: "source-private"}, "system")
	if !errors.Is(err, ErrModelChatUnsupported) || strings.Contains(err.Error(), "source-private") {
		t.Fatalf("capability error masked: %v", err)
	}
}

// H4.2a: a call that names an account stays on it. When that account cannot
// take the call (cooling down), the call fails; the other account of the same
// brand is never tried, and the call's limits reach the executor.
func TestToollessRoutingNeverMovesAPinnedCallToAnotherAccount(t *testing.T) {
	var seen []string
	var limits ToollessLimits
	executor := &toolLessTestExecutor{call: func(ctx context.Context, account accounts.Account, _, _, _, _ string) (Result, error) {
		seen = append(seen, account.ID)
		limits = ToollessLimitsFrom(ctx)
		return Result{Stdout: "{}"}, nil
	}}
	r := New(testPool(t), executor, receipt.NewWriter(t.TempDir()))
	r.MarkAccountCooldown("claude-2", time.Hour)
	_, err := r.RouteToolless(context.Background(), Request{Brand: "claude", AccountID: "claude-2", Model: "m", Prompt: "p"}, "s")
	if !errors.Is(err, ErrNoAvailableAccount) || len(seen) != 0 {
		t.Fatalf("a cooling account's call: err=%v, executed on %v (want none, claude-1 included)", err, seen)
	}
	ctx := WithToollessLimits(context.Background(), ToollessLimits{Timeout: 2 * time.Minute, MaxOutputTokens: 1024})
	if _, err := r.RouteToolless(ctx, Request{Brand: "claude", AccountID: "claude-1", Model: "m", Prompt: "p"}, "s"); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "claude-1" || limits.MaxOutputTokens != 1024 || limits.Timeout != 2*time.Minute {
		t.Errorf("executed on %v with limits %+v", seen, limits)
	}
	if got := ToollessLimitsFrom(context.Background()); got != (ToollessLimits{}) {
		t.Errorf("limits on a bare context: %+v", got)
	}
}
