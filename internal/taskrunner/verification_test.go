package taskrunner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func verificationRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, data := range map[string]string{"value.txt": "broken\n", "check.sh": "test \"$(cat value.txt)\" = fixed\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "baseline"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	return dir
}

func TestVerifiedExecutorEvidence(t *testing.T) {
	for _, tc := range []struct{ name, change, check, want string }{
		{"valid fix", "fixed\n", "", ""},
		{"no work", "", "", "changed files"},
		{"tests fail", "still broken\n", "", "test command did not pass"},
		{"tests edited", "fixed\n", "true\n", "changed files"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := verificationRepo(t)
			e := &VerifiedExecutor{WorkDir: dir, Policy: VerificationPolicy{AgentID: "coder", ChangedFiles: []string{"value.txt"}, TestCommand: []string{"/bin/sh", "check.sh"}}}
			e.Base = executorFunc(func(context.Context, Task, ApprovalHooks) (ExecutionResult, error) {
				if tc.change != "" {
					if err := os.WriteFile(filepath.Join(dir, "value.txt"), []byte(tc.change), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if tc.check != "" {
					if err := os.WriteFile(filepath.Join(dir, "check.sh"), []byte(tc.check), 0600); err != nil {
						t.Fatal(err)
					}
				}
				return ExecutionResult{Output: "I completed everything", AccountID: "account"}, nil
			})
			result, err := e.Execute(context.Background(), Task{RequestedAgentID: "coder"}, ApprovalHooks{})
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error: %v", err)
				}
				return
			}
			if err != nil || !strings.Contains(result.Output, "Diff SHA256:") || result.AccountID != "account" {
				t.Fatalf("result=%+v err=%v", result, err)
			}
		})
	}
}

func TestVerifiedExecutorRejectsUnsafeState(t *testing.T) {
	for _, scenario := range []string{"dirty baseline", "wrong agent", "untracked", "head changed", "test mutates files"} {
		t.Run(scenario, func(t *testing.T) {
			dir := verificationRepo(t)
			called := false
			write := func(name, data string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			e := &VerifiedExecutor{WorkDir: dir, Policy: VerificationPolicy{AgentID: "coder", ChangedFiles: []string{"value.txt"}, TestCommand: []string{"/bin/sh", "check.sh"}}}
			if scenario == "dirty baseline" {
				write("value.txt", "dirty")
			}
			task := Task{RequestedAgentID: "coder"}
			if scenario == "wrong agent" {
				task.RequestedAgentID = "other"
			}
			if scenario == "test mutates files" {
				e.Policy.TestCommand = []string{"/bin/sh", "-c", "echo mutated > value.txt"}
			}
			e.Base = executorFunc(func(context.Context, Task, ApprovalHooks) (ExecutionResult, error) {
				called = true
				write("value.txt", "fixed\n")
				if scenario == "untracked" {
					write("extra.txt", "unexpected")
				}
				if scenario == "head changed" {
					cmd := exec.Command("git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qam", "agent commit")
					cmd.Dir = dir
					if out, err := cmd.CombinedOutput(); err != nil {
						t.Fatalf("%s %v", out, err)
					}
				}
				return ExecutionResult{}, nil
			})
			if _, err := e.Execute(context.Background(), task, ApprovalHooks{}); err == nil {
				t.Fatal("unsafe result accepted")
			}
			if (scenario == "dirty baseline" || scenario == "wrong agent") && called {
				t.Fatal("agent ran despite failed precondition")
			}
		})
	}
}

func TestVerificationPolicyOutsideWorkspace(t *testing.T) {
	dir := verificationRepo(t)
	data := []byte(`{"agent_id":"coder","changed_files":["value.txt"],"test_command":["/bin/sh","check.sh"]}`)
	inside := filepath.Join(dir, "policy.json")
	outside := filepath.Join(t.TempDir(), "policy.json")
	for _, p := range []string{inside, outside} {
		if err := os.WriteFile(p, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := LoadVerificationPolicy(inside, dir); err == nil {
		t.Fatal("workspace policy accepted")
	}
	if _, err := LoadVerificationPolicy(outside, dir); err != nil {
		t.Fatal(err)
	}
	policies, err := LoadVerificationPolicies(outside, dir)
	if err != nil || len(policies.Policies) != 1 || policies.Policies[0].ID != "coder" {
		t.Fatalf("legacy policies=%+v err=%v", policies, err)
	}
}

func TestVerificationPoliciesSupportMultipleAgentsAndRejectDuplicates(t *testing.T) {
	dir := verificationRepo(t)
	policyPath := filepath.Join(t.TempDir(), "policies.json")
	data := []byte(`{"policies":[{"id":"code-safe","agent_id":"coder","changed_files":["value.txt"],"test_command":["/bin/sh","check.sh"]},{"id":"docs-safe","agent_id":"coder","changed_files":["README.md"],"test_command":["/bin/true"]}]}`)
	if err := os.WriteFile(policyPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	policies, err := LoadVerificationPolicies(policyPath, dir)
	if err != nil || len(policies.Policies) != 2 {
		t.Fatalf("policies=%+v err=%v", policies, err)
	}

	duplicate := []byte(`{"policies":[{"id":"safe","agent_id":"coder","changed_files":["value.txt"],"test_command":["/bin/true"]},{"id":"safe","agent_id":"docs","changed_files":["README.md"],"test_command":["/bin/true"]}]}`)
	if err := os.WriteFile(policyPath, duplicate, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadVerificationPolicies(policyPath, dir); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate error=%v", err)
	}
}

func TestAgentVerifiedExecutorOnlyChecksSelectedProfile(t *testing.T) {
	called := 0
	base := executorFunc(func(context.Context, Task, ApprovalHooks) (ExecutionResult, error) {
		called++
		return ExecutionResult{Output: "manual review only"}, nil
	})
	policies := VerificationPolicies{Policies: []VerificationPolicy{{
		ID: "code-safe", AgentID: "coder", ChangedFiles: []string{"value.txt"}, TestCommand: []string{"/bin/sh", "check.sh"},
	}}}
	e := &AgentVerifiedExecutor{Base: base, WorkDir: t.TempDir(), Policies: policies}
	result, err := e.Execute(context.Background(), Task{RequestedAgentID: "coder"}, ApprovalHooks{})
	if err != nil || result.Output != "manual review only" || called != 1 {
		t.Fatalf("result=%+v called=%d err=%v", result, called, err)
	}

	dir := verificationRepo(t)
	e.WorkDir = dir
	e.Base = executorFunc(func(context.Context, Task, ApprovalHooks) (ExecutionResult, error) {
		return ExecutionResult{Output: "fixed"}, os.WriteFile(filepath.Join(dir, "value.txt"), []byte("fixed\n"), 0600)
	})
	result, err = e.Execute(context.Background(), Task{RequestedAgentID: "coder", VerificationProfile: "code-safe"}, ApprovalHooks{})
	if err != nil || !strings.Contains(result.Output, "Diff SHA256:") {
		t.Fatalf("matching result=%+v err=%v", result, err)
	}
	if _, err = e.Execute(context.Background(), Task{RequestedAgentID: "other", VerificationProfile: "code-safe"}, ApprovalHooks{}); err == nil || !strings.Contains(err.Error(), "requires agent coder") {
		t.Fatalf("profile/agent mismatch error=%v", err)
	}
	if _, err = e.Execute(context.Background(), Task{RequestedAgentID: "coder", VerificationProfile: "missing"}, ApprovalHooks{}); err == nil || !strings.Contains(err.Error(), "unknown profile") {
		t.Fatalf("unknown profile error=%v", err)
	}
}

func TestVerifiedExecutorCreatesAnIsolatedWorktree(t *testing.T) {
	source := verificationRepo(t)
	worktrees := t.TempDir()
	var usedDir string
	base := workDirExecutorFunc(func(_ context.Context, _ Task, _ ApprovalHooks, dir string) (ExecutionResult, error) {
		usedDir = dir
		return ExecutionResult{Output: "fixed"}, os.WriteFile(filepath.Join(dir, "value.txt"), []byte("fixed\n"), 0600)
	})
	e := &VerifiedExecutor{
		Base: base, WorkDir: source, WorktreeBaseDir: worktrees,
		Policy: VerificationPolicy{AgentID: "coder", ChangedFiles: []string{"value.txt"}, TestCommand: []string{"/bin/sh", "check.sh"}},
	}
	result, err := e.Execute(context.Background(), Task{ID: 42, RequestedAgentID: "coder"}, ApprovalHooks{})
	if err != nil {
		t.Fatal(err)
	}
	wantDir := filepath.Join(worktrees, "verified-task-42")
	if usedDir != wantDir || result.WorktreePath != wantDir || !strings.Contains(result.Output, "Diff SHA256:") {
		t.Fatalf("used=%q result=%+v", usedDir, result)
	}
	status := exec.Command("git", "-C", source, "status", "--porcelain")
	if out, err := status.Output(); err != nil || len(out) != 0 {
		t.Fatalf("source changed: %q err=%v", out, err)
	}
}

func TestCleanupVerificationWorktreeRemovesOnlyRegisteredTaskWorktree(t *testing.T) {
	source := verificationRepo(t)
	base := t.TempDir()
	executor := &VerifiedExecutor{WorkDir: source, WorktreeBaseDir: base}
	dir, err := executor.prepareWorktree(context.Background(), Task{ID: 73})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "dirty.txt"), []byte("reviewed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = CleanupVerificationWorktree(context.Background(), source, base, 73); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("worktree still exists: %v", err)
	}
	if err = CleanupVerificationWorktree(context.Background(), source, base, 73); err != nil {
		t.Fatalf("idempotent cleanup failed: %v", err)
	}

	collision := filepath.Join(base, "verified-task-74")
	if err = os.Mkdir(collision, 0o700); err != nil {
		t.Fatal(err)
	}
	if err = CleanupVerificationWorktree(context.Background(), source, base, 74); err == nil {
		t.Fatal("unregistered directory was accepted for cleanup")
	}
	if _, err = os.Stat(collision); err != nil {
		t.Fatalf("unregistered directory was removed: %v", err)
	}
}

type workDirExecutorFunc func(context.Context, Task, ApprovalHooks, string) (ExecutionResult, error)

func (f workDirExecutorFunc) Execute(context.Context, Task, ApprovalHooks) (ExecutionResult, error) {
	return ExecutionResult{}, fmt.Errorf("fixed workdir execution should not be used")
}

func (f workDirExecutorFunc) ExecuteInWorkDir(ctx context.Context, task Task, hooks ApprovalHooks, dir string) (ExecutionResult, error) {
	return f(ctx, task, hooks, dir)
}

func TestVerificationCommandCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e := &VerifiedExecutor{WorkDir: t.TempDir()}
	if _, err := e.command(ctx, "/bin/sh", "-c", "sleep 30"); err == nil {
		t.Fatal("cancelled command succeeded")
	}
}

func TestRunBoundedCommandDropsGatewaySecrets(t *testing.T) {
	t.Setenv("AMADEUS_GATEWAY_TOKEN", "fake-gateway-token")
	t.Setenv("OPENAI_API_KEY", "fake-user-key")
	out, err := runBoundedCommand(context.Background(), t.TempDir(), "/usr/bin/env")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "AMADEUS_GATEWAY_TOKEN=") {
		t.Fatal("a verification command received the gateway's token")
	}
	if !strings.Contains(out, "GIT_TERMINAL_PROMPT=0") || !strings.Contains(out, "OPENAI_API_KEY=") {
		t.Fatal("a verification command lost its own or the user's variables")
	}
}
