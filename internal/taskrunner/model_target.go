package taskrunner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"amadeus/internal/harness/tools"
	"amadeus/internal/winpath"
)

type isolatedWorkdirExecutor interface {
	ExecuteInWorkDir(context.Context, Task, ApprovalHooks, string) (ExecutionResult, error)
}

func isModelTargetTask(task Task) bool {
	return strings.TrimSpace(task.RequestedAgentID) == "" &&
		strings.TrimSpace(task.TargetAgentID) == "" &&
		strings.TrimSpace(task.TargetBrand) != "" &&
		strings.TrimSpace(task.Model) != ""
}

func hasModelTargetOptions(task Task) bool {
	return strings.TrimSpace(task.Model) != "" || strings.TrimSpace(task.RequestedAccountID) != "" ||
		strings.TrimSpace(task.Effort) != "" || task.Fast
}

// executeModelTarget gives a flat brand/model task its own project worktree,
// then runs the same executor/router path as a single task. Model targets do
// not use the room dispatcher because they have no agent persona to bind to a
// room session.
func (r *Runner) executeModelTarget(ctx context.Context, task Task, hooks ApprovalHooks) (ExecutionResult, error) {
	req, err := r.loopCreateRequest(ctx, task)
	if err != nil {
		return ExecutionResult{}, err
	}

	workDir := req.WorkDir
	branchName := ""
	startSHA := ""
	if workDir == "" {
		if strings.TrimSpace(r.worktreeBaseDir) == "" {
			return ExecutionResult{}, fmt.Errorf("taskrunner: model hedefi için worktree kökü yapılandırılmamış")
		}
		branchName = fmt.Sprintf("automation-task-%d", task.ID)
		if err := validateWorktreeBase(r.worktreeBaseDir, r.allowedWorkdirRoots); err != nil {
			return ExecutionResult{}, err
		}
		startSHA, err = r.resolveWorktreeRef(req.RepoDir, "HEAD")
		if err != nil {
			return ExecutionResult{}, fmt.Errorf("taskrunner: proje HEAD çözümlenemedi: %w", err)
		}
		workDir, err = r.createWorktree(req.RepoDir, r.worktreeBaseDir, branchName, startSHA)
		if err != nil {
			return ExecutionResult{}, fmt.Errorf("taskrunner: model otomasyon worktree oluşturulamadı: %w", err)
		}
	}
	rawWorkDir := workDir
	workDir, err = validateTaskWorkdir(workDir, r.allowedWorkdirRoots)
	if err != nil {
		return ExecutionResult{WorktreePath: rawWorkDir, BranchName: branchName, StartCommitSHA: startSHA}, err
	}
	metadata := WorktreeMetadata{Path: workDir, BranchName: branchName, StartCommitSHA: startSHA}
	if hooks.WorktreeReady != nil {
		if err := hooks.WorktreeReady(metadata); err != nil {
			return ExecutionResult{
				WorktreePath: workDir, BranchName: branchName, StartCommitSHA: startSHA,
			}, err
		}
	}

	executor, ok := r.executor.(isolatedWorkdirExecutor)
	if !ok {
		return ExecutionResult{WorktreePath: workDir, BranchName: branchName, StartCommitSHA: startSHA},
			fmt.Errorf("taskrunner: executor yalıtılmış worktree kullanamıyor")
	}

	result, runErr := executor.ExecuteInWorkDir(ctx, task, hooks, workDir)
	result.WorktreePath = workDir
	if branchName != "" {
		result.BranchName = branchName
	}
	if startSHA != "" {
		result.StartCommitSHA = startSHA
	}
	return result, runErr
}

func validateTaskWorkdir(path string, roots []string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("taskrunner: çalışma dizini çözümlenemedi: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("taskrunner: çalışma dizini kullanılamıyor: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("taskrunner: çalışma dizini geçersiz: %s", resolved)
	}
	if err := pathWithinRoots(resolved, roots); err != nil {
		return "", err
	}
	return resolved, nil
}

func validateWorktreeBase(path string, roots []string) error {
	if len(roots) == 0 {
		return nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("taskrunner: worktree kökü çözümlenemedi: %w", err)
	}
	// Resolve the nearest existing ancestor before checking containment, so a
	// not-yet-created worktree base still honors symlinked allowed roots.
	ancestor := filepath.Clean(abs)
	var suffix []string
	for {
		if _, statErr := os.Stat(ancestor); statErr == nil {
			break
		} else if !os.IsNotExist(statErr) {
			return fmt.Errorf("taskrunner: worktree kökü incelenemedi: %w", statErr)
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return fmt.Errorf("taskrunner: worktree kökü için mevcut üst dizin bulunamadı")
		}
		suffix = append([]string{filepath.Base(ancestor)}, suffix...)
		ancestor = parent
	}
	resolved, err := filepath.EvalSymlinks(ancestor)
	if err != nil {
		return fmt.Errorf("taskrunner: worktree kökü çözümlenemedi: %w", err)
	}
	for _, part := range suffix {
		resolved = filepath.Join(resolved, part)
	}
	return pathWithinRoots(resolved, roots)
}

func pathWithinRoots(path string, roots []string) error {
	if len(roots) == 0 {
		return nil
	}
	roots = winpath.Roots(roots, path)
	for _, root := range roots {
		rootAbs, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		rootResolved, err := filepath.EvalSymlinks(rootAbs)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(rootResolved, path)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) &&
			!tools.ClosedInWideRoot(roots, rootResolved, path) {
			return nil
		}
	}
	return fmt.Errorf("taskrunner: çalışma dizini izin verilen köklerin dışında")
}
