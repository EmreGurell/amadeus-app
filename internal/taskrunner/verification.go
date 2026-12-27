package taskrunner

import (
	"amadeus/internal/envfilter"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const verificationTimeout = 2 * time.Minute
const maxVerificationBytes = 4 << 20

// VerificationPolicy is administrator configuration, never supplied by a prompt.
// This first version accepts tracked-file edits only, and does not auto-approve.
type VerificationPolicy struct {
	ID           string   `json:"id,omitempty"`
	AgentID      string   `json:"agent_id"`
	ChangedFiles []string `json:"changed_files"`
	TestCommand  []string `json:"test_command"`
}

type VerificationPolicies struct {
	Policies []VerificationPolicy `json:"policies"`
}

func LoadVerificationPolicy(path, workDir string) (*VerificationPolicy, error) {
	if path == "" {
		return nil, nil
	}
	policyPath, err := verificationPolicyPath(path, workDir)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(policyPath)
	if err != nil {
		return nil, err
	}
	policy, err := decodeVerificationPolicy(data)
	if err != nil {
		return nil, err
	}
	return &policy, nil
}

// LoadVerificationPolicies accepts the original single-policy document and a
// multi-agent {"policies": [...]} document. A policy only strengthens the
// matching agent; agents without a policy keep the existing manual review gate.
func LoadVerificationPolicies(path, workDir string) (*VerificationPolicies, error) {
	if path == "" {
		return nil, nil
	}
	policyPath, err := verificationPolicyPath(path, workDir)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(policyPath)
	if err != nil {
		return nil, err
	}
	var shape map[string]json.RawMessage
	if err = json.Unmarshal(data, &shape); err != nil {
		return nil, err
	}
	if _, multi := shape["policies"]; !multi {
		policy, err := decodeVerificationPolicy(data)
		if err != nil {
			return nil, err
		}
		return &VerificationPolicies{Policies: []VerificationPolicy{policy}}, nil
	}
	var policies VerificationPolicies
	if err = decodeStrictJSON(data, &policies); err != nil {
		return nil, err
	}
	if len(policies.Policies) == 0 {
		return nil, fmt.Errorf("verification policies cannot be empty")
	}
	seen := make(map[string]struct{}, len(policies.Policies))
	for i := range policies.Policies {
		policy := &policies.Policies[i]
		normalizeVerificationPolicy(policy)
		if err = validateVerificationPolicy(*policy); err != nil {
			return nil, err
		}
		if _, exists := seen[policy.ID]; exists {
			return nil, fmt.Errorf("duplicate verification profile id: %s", policy.ID)
		}
		seen[policy.ID] = struct{}{}
	}
	return &policies, nil
}

func decodeVerificationPolicy(data []byte) (VerificationPolicy, error) {
	var policy VerificationPolicy
	if err := decodeStrictJSON(data, &policy); err != nil {
		return VerificationPolicy{}, err
	}
	normalizeVerificationPolicy(&policy)
	if err := validateVerificationPolicy(policy); err != nil {
		return VerificationPolicy{}, err
	}
	return policy, nil
}

func normalizeVerificationPolicy(policy *VerificationPolicy) {
	if policy.ID == "" {
		policy.ID = policy.AgentID
	}
}

func decodeStrictJSON(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("invalid trailing verification policy data")
	}
	return nil
}

func validateVerificationPolicy(policy VerificationPolicy) error {
	if !validProfileID(policy.ID) || policy.AgentID == "" || len(policy.ChangedFiles) == 0 || len(policy.TestCommand) == 0 || !filepath.IsAbs(policy.TestCommand[0]) {
		return fmt.Errorf("verification requires a safe id, agent_id, changed_files and an absolute test executable")
	}
	for _, name := range policy.ChangedFiles {
		if name == "." || name == ".." || filepath.IsAbs(name) || filepath.Clean(name) != name || strings.HasPrefix(name, "../") {
			return fmt.Errorf("invalid verification file path: %q", name)
		}
	}
	return nil
}

func validProfileID(id string) bool {
	if id == "" {
		return false
	}
	for _, char := range id {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') &&
			(char < '0' || char > '9') && char != '-' && char != '_' && char != '.' {
			return false
		}
	}
	return true
}

func verificationPolicyPath(path, workDir string) (string, error) {
	policyPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		return "", err
	}
	policyPath, err = filepath.Abs(policyPath)
	if err != nil {
		return "", err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, policyPath)
	if err != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return "", fmt.Errorf("verification policy must be outside the task workspace")
	}
	return policyPath, nil
}

type VerifiedExecutor struct {
	Base            Executor
	WorkDir         string
	WorktreeBaseDir string
	Policy          VerificationPolicy
}

type AgentVerifiedExecutor struct {
	Base            Executor
	WorkDir         string
	WorktreeBaseDir string
	Policies        VerificationPolicies
}

func (e *AgentVerifiedExecutor) Execute(ctx context.Context, task Task, hooks ApprovalHooks) (ExecutionResult, error) {
	if task.VerificationProfile == "" {
		return e.Base.Execute(ctx, task, hooks)
	}
	for _, policy := range e.Policies.Policies {
		if policy.ID == task.VerificationProfile {
			if policy.AgentID != task.RequestedAgentID {
				return ExecutionResult{}, fmt.Errorf("verification: profile %s requires agent %s", policy.ID, policy.AgentID)
			}
			return (&VerifiedExecutor{Base: e.Base, WorkDir: e.WorkDir, WorktreeBaseDir: e.WorktreeBaseDir, Policy: policy}).Execute(ctx, task, hooks)
		}
	}
	return ExecutionResult{}, fmt.Errorf("verification: unknown profile %s", task.VerificationProfile)
}

// ExecuteInWorkDir keeps the outer runner's isolated project worktree intact.
// Agent-scoped verification cannot be applied to a persona-free model target,
// so such a task is accepted only when it has no verification profile.
func (e *AgentVerifiedExecutor) ExecuteInWorkDir(ctx context.Context, task Task, hooks ApprovalHooks, workDir string) (ExecutionResult, error) {
	if task.VerificationProfile != "" {
		return ExecutionResult{}, fmt.Errorf("verification: model hedefinde verification profile desteklenmiyor")
	}
	if executor, ok := e.Base.(interface {
		ExecuteInWorkDir(context.Context, Task, ApprovalHooks, string) (ExecutionResult, error)
	}); ok {
		return executor.ExecuteInWorkDir(ctx, task, hooks, workDir)
	}
	if workDir == e.WorkDir {
		return e.Base.Execute(ctx, task, hooks)
	}
	return ExecutionResult{}, fmt.Errorf("taskrunner: verification wrapper taban executor'ı yalıtılmış worktree kullanamıyor")
}

func (e *VerifiedExecutor) Execute(ctx context.Context, task Task, hooks ApprovalHooks) (ExecutionResult, error) {
	if task.RequestedAgentID != e.Policy.AgentID {
		return ExecutionResult{}, fmt.Errorf("verification: agent has no matching verification policy")
	}
	executionDir, err := e.prepareWorktree(ctx, task)
	if err != nil {
		return ExecutionResult{}, err
	}
	verifier := *e
	verifier.WorkDir = executionDir
	head, err := verifier.baseline(ctx)
	if err != nil {
		return ExecutionResult{WorktreePath: executionDir}, err
	}
	var result ExecutionResult
	if workDirExecutor, ok := e.Base.(interface {
		ExecuteInWorkDir(context.Context, Task, ApprovalHooks, string) (ExecutionResult, error)
	}); ok {
		result, err = workDirExecutor.ExecuteInWorkDir(ctx, task, hooks, executionDir)
	} else if executionDir == e.WorkDir {
		result, err = e.Base.Execute(ctx, task, hooks)
	} else {
		return ExecutionResult{WorktreePath: executionDir}, fmt.Errorf("verification: executor cannot use an isolated worktree")
	}
	result.WorktreePath = executionDir
	if err != nil {
		return result, err
	}
	evidence, err := verifier.verify(ctx, head)
	if err != nil {
		return result, fmt.Errorf("verification failed: %w", err)
	}
	result.Output += "\n\n[Runner verification; manual acceptance required]\n" + evidence
	return result, nil
}

func (e *VerifiedExecutor) prepareWorktree(ctx context.Context, task Task) (string, error) {
	if strings.TrimSpace(e.WorktreeBaseDir) == "" {
		return e.WorkDir, nil
	}
	base, err := filepath.Abs(e.WorktreeBaseDir)
	if err != nil {
		return "", fmt.Errorf("verification worktree base: %w", err)
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", fmt.Errorf("verification worktree base: %w", err)
	}
	dir := filepath.Join(base, fmt.Sprintf("verified-task-%d", task.ID))
	if _, err := os.Stat(dir); err == nil {
		return "", fmt.Errorf("verification worktree already exists: %s", dir)
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if _, err := e.command(ctx, "git", "worktree", "add", "--detach", dir, "HEAD"); err != nil {
		return "", fmt.Errorf("verification worktree could not be created: %w", err)
	}
	return dir, nil
}

// CleanupVerificationWorktree removes only the derived worktree registered for
// taskID. An unregistered directory is never deleted, even if it has the
// expected name, so a filesystem collision cannot turn cleanup into rm -rf.
func CleanupVerificationWorktree(ctx context.Context, workDir, worktreeBaseDir string, taskID int64) error {
	if taskID <= 0 {
		return fmt.Errorf("verification cleanup: task id must be positive")
	}
	if strings.TrimSpace(worktreeBaseDir) == "" {
		return fmt.Errorf("verification cleanup: worktree base is required")
	}
	base, err := filepath.Abs(worktreeBaseDir)
	if err != nil {
		return fmt.Errorf("verification cleanup: %w", err)
	}
	base, err = filepath.EvalSymlinks(base)
	if err != nil {
		return fmt.Errorf("verification cleanup: %w", err)
	}
	target := filepath.Join(base, fmt.Sprintf("verified-task-%d", taskID))
	executor := &VerifiedExecutor{WorkDir: workDir}
	listed, err := executor.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return fmt.Errorf("verification cleanup: worktree list failed: %w", err)
	}
	registered := false
	for _, line := range strings.Split(listed, "\n") {
		if strings.HasPrefix(line, "worktree ") && strings.TrimPrefix(line, "worktree ") == target {
			registered = true
			break
		}
	}
	if !registered {
		if _, statErr := os.Stat(target); os.IsNotExist(statErr) {
			return nil
		}
		return fmt.Errorf("verification cleanup: expected path is not a registered worktree")
	}
	if _, err = executor.git(ctx, "worktree", "remove", "--force", target); err != nil {
		return fmt.Errorf("verification cleanup: worktree removal failed: %w", err)
	}
	return nil
}

func (e *VerifiedExecutor) baseline(ctx context.Context) (string, error) {
	root, err := e.git(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	actual, err := filepath.EvalSymlinks(e.WorkDir)
	if err != nil {
		return "", err
	}
	actual, err = filepath.Abs(actual)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(root) != actual {
		return "", fmt.Errorf("verification: workspace must be the Git repository root")
	}

	status, err := e.git(ctx, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return "", err
	}
	if status != "" {
		return "", fmt.Errorf("verification: workspace must be clean before execution")
	}
	return e.git(ctx, "rev-parse", "HEAD")
}

func (e *VerifiedExecutor) fingerprint(ctx context.Context, head string) (string, error) {
	current, err := e.git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if current != head {
		return "", fmt.Errorf("HEAD changed during task")
	}
	untracked, err := e.git(ctx, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return "", err
	}
	if untracked != "" {
		return "", fmt.Errorf("untracked files require separate review")
	}
	names, err := e.git(ctx, "diff", "--no-ext-diff", "--no-textconv", "--name-only", "-z", "HEAD", "--")
	if err != nil {
		return "", err
	}
	actual := strings.Split(strings.TrimSuffix(names, "\x00"), "\x00")
	expected := append([]string(nil), e.Policy.ChangedFiles...)
	sort.Strings(actual)
	sort.Strings(expected)
	if strings.Join(actual, "\x00") != strings.Join(expected, "\x00") {
		return "", fmt.Errorf("changed files do not match the configured scope")
	}
	diff, err := e.git(ctx, "diff", "--no-ext-diff", "--no-textconv", "--binary", "HEAD", "--")
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(diff))), nil
}

func (e *VerifiedExecutor) verify(ctx context.Context, head string) (string, error) {
	before, err := e.fingerprint(ctx, head)
	if err != nil {
		return "", err
	}
	if _, err = e.command(ctx, e.Policy.TestCommand...); err != nil {
		return "", fmt.Errorf("configured test command did not pass: %w", err)
	}
	after, err := e.fingerprint(ctx, head)
	if err != nil {
		return "", err
	}
	if before != after {
		return "", fmt.Errorf("test command changed the reviewed files")
	}
	return fmt.Sprintf("Baseline: %s\nDiff SHA256: %s\nExpected file scope matched; configured test command exited 0.", strings.TrimSpace(head), after), nil
}

func (e *VerifiedExecutor) git(ctx context.Context, args ...string) (string, error) {
	return e.command(ctx, append([]string{"git"}, args...)...)
}

// Output is bounded and never included in errors: tests may print credentials.
func (e *VerifiedExecutor) command(ctx context.Context, args ...string) (string, error) {
	return runBoundedCommand(ctx, e.WorkDir, args...)
}

// runBoundedCommand is the one bounded, non-interactive subprocess runner the
// verification and no-progress git calls share.
func runBoundedCommand(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, verificationTimeout)
	defer cancel()
	cmd := envfilter.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = append(envfilter.HelperEnviron(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	configureVerificationProcess(cmd)
	out := &verificationBuffer{}
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if exit, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("command exited %d", exit.ExitCode())
		}
		return "", fmt.Errorf("command could not start (%T)", err)
	}
	if out.overflow {
		return "", fmt.Errorf("verification output exceeds limit")
	}
	return out.String(), nil
}

type verificationBuffer struct {
	bytes.Buffer
	overflow bool
}

func (b *verificationBuffer) Write(p []byte) (int, error) {
	n := len(p)
	remaining := maxVerificationBytes - b.Len()
	if n > remaining {
		b.overflow = true
		p = p[:remaining]
	}
	_, _ = b.Buffer.Write(p)
	return n, nil
}
