package taskrunner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type isolatedExecutorFunc func(context.Context, Task, ApprovalHooks, string) (ExecutionResult, error)

func (f isolatedExecutorFunc) Execute(ctx context.Context, task Task, hooks ApprovalHooks) (ExecutionResult, error) {
	return f(ctx, task, hooks, "")
}

func (f isolatedExecutorFunc) ExecuteInWorkDir(ctx context.Context, task Task, hooks ApprovalHooks, workDir string) (ExecutionResult, error) {
	return f(ctx, task, hooks, workDir)
}

func TestModelTargetRelativeWorktreeBasePersistsMetadataBeforeExecution(t *testing.T) {
	gatewayDir := t.TempDir()
	t.Chdir(gatewayDir)
	repoDir := t.TempDir()
	if repoDir == gatewayDir {
		t.Fatal("repo ve gateway dizinleri test için ayrı olmalı")
	}

	baseDir, err := ResolveWorktreeBaseDir("work")
	if err != nil {
		t.Fatalf("ResolveWorktreeBaseDir: %v", err)
	}
	wantBaseDir := filepath.Join(gatewayDir, "work")
	if baseDir != wantBaseDir || !filepath.IsAbs(baseDir) {
		t.Fatalf("worktree kökü = %q, istenen mutlak yol %q", baseDir, wantBaseDir)
	}

	projectID := int64(7)
	task := Task{
		ID: 41, Prompt: "işi yap", SessionID: "model-task-41", Mode: taskModeLoop,
		TargetBrand: "claude", Model: "claude-opus-4-1", ProjectID: &projectID,
	}
	backend := newFakeBackend(t, task)
	backend.setProject(projectID, repoDir)
	branchName, startSHA := "automation-task-41", "0123456789abcdef"
	createdPath := ""
	executor := isolatedExecutorFunc(func(_ context.Context, gotTask Task, _ ApprovalHooks, workDir string) (ExecutionResult, error) {
		if workDir != createdPath {
			t.Fatalf("executor worktree = %q, oluşturulan %q", workDir, createdPath)
		}
		saved := backend.snapshot(gotTask.ID)
		if saved.worktreePath != createdPath || saved.branchName != branchName || saved.startCommitSHA != startSHA {
			t.Fatalf("CLI başlamadan önce worktree metadata kaydı yok: %+v", saved)
		}
		return ExecutionResult{Output: "tamamlandı", AccountID: "claude-1"}, nil
	})
	runner := newTestRunner(t, backend, executor, time.Hour)
	runner.worktreeBaseDir = baseDir
	runner.allowedWorkdirRoots = []string{gatewayDir}
	runner.resolveWorktreeRef = func(gotRepo, ref string) (string, error) {
		if gotRepo != repoDir || ref != "HEAD" {
			t.Fatalf("ResolveRef argümanları = (%q, %q)", gotRepo, ref)
		}
		return startSHA, nil
	}
	runner.createWorktree = func(gotRepo, gotBase, gotBranch, gotSHA string) (string, error) {
		if gotRepo != repoDir || gotBase != wantBaseDir || gotBranch != branchName || gotSHA != startSHA {
			t.Fatalf("Create argümanları = (%q, %q, %q, %q)", gotRepo, gotBase, gotBranch, gotSHA)
		}
		createdPath = filepath.Join(gotBase, gotBranch)
		if err := os.MkdirAll(createdPath, 0o755); err != nil {
			t.Fatalf("test worktree dizini oluşturulamadı: %v", err)
		}
		resolvedPath, err := filepath.EvalSymlinks(createdPath)
		if err != nil {
			t.Fatalf("test worktree yolu çözümlenemedi: %v", err)
		}
		createdPath = resolvedPath
		return filepath.Join(gotBase, gotBranch), nil
	}

	claimed := backend.claimAs(t, "runner-1")
	if claimed == nil {
		t.Fatal("model görevi claim edilmedi")
	}
	runner.processWithExecutor(context.Background(), *claimed, runner.executeModelTarget)

	got := backend.snapshot(task.ID)
	if got.status != "done" || got.worktreePath != createdPath || got.branchName != branchName || got.startCommitSHA != startSHA {
		t.Fatalf("tamamlanan görev = %+v", got)
	}
}
