package taskrunner

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"amadeus/internal/agents"
)

// noProgressMarker is appended to a finished task's output when the guard saw
// no change. The task stays "done"; the review gate decides what that means.
const noProgressMarker = "[no-progress] Görev hatasız bitti ama çalışma dizininde (HEAD, git durumu, diff) hiçbir değişiklik yok."

// ProgressGuardExecutor wraps another Executor and reports, via
// ExecutionResult.NoProgress, a run that finished without error yet left the
// working tree exactly as it found it. An agent that only narrates "done"
// (the Phase 4 loser) passes every other check; this is the cheap one that
// catches it.
//
// It never fails a task and never blocks one: a directory that is not a git
// repository, or any git error while snapshotting, simply means "no verdict".
type ProgressGuardExecutor struct {
	Base    Executor
	WorkDir string
	// Agents resolves a task's agent so read-only agents can be skipped. May
	// be nil, in which case no agent is skipped on that ground.
	Agents *agents.Table
}

func (e *ProgressGuardExecutor) Execute(ctx context.Context, task Task, hooks ApprovalHooks) (ExecutionResult, error) {
	return e.ExecuteInWorkDir(ctx, task, hooks, e.WorkDir)
}

func (e *ProgressGuardExecutor) ExecuteInWorkDir(ctx context.Context, task Task, hooks ApprovalHooks, workDir string) (ExecutionResult, error) {
	if e.Base == nil {
		return ExecutionResult{}, fmt.Errorf("taskrunner: progress guard is not configured")
	}
	run := func() (ExecutionResult, error) {
		if base, ok := e.Base.(isolatedWorkdirExecutor); ok {
			return base.ExecuteInWorkDir(ctx, task, hooks, workDir)
		}
		if workDir == e.WorkDir {
			return e.Base.Execute(ctx, task, hooks)
		}
		return ExecutionResult{}, fmt.Errorf("taskrunner: progress guard base cannot use an isolated worktree")
	}
	if !e.guards(task) {
		return run()
	}

	before, beforeOK := takeProgressSnapshot(ctx, workDir)
	result, err := run()
	if err != nil || !beforeOK || ctx.Err() != nil {
		return result, err
	}
	// A base that ran the task in a worktree of its own (VerifiedExecutor)
	// changed that tree, not this one; comparing this one would be a false
	// positive.
	if result.WorktreePath != "" && filepath.Clean(result.WorktreePath) != filepath.Clean(workDir) {
		return result, err
	}
	if after, afterOK := takeProgressSnapshot(ctx, workDir); afterOK && after == before {
		result.NoProgress = true
	}
	return result, err
}

// guards reports whether the task is one a missing change says something
// about. Read-only agents cannot write by construction, and model-target
// tasks run in a fresh worktree of a flat brand/model with no agent persona.
func (e *ProgressGuardExecutor) guards(task Task) bool {
	if isModelTargetTask(task) {
		return false
	}
	if e.Agents != nil {
		if agent, ok := e.Agents.Resolve(strings.TrimSpace(task.RequestedAgentID)); ok {
			switch agent.FilesystemAccess {
			case agents.FilesystemAccessReadOnly, agents.FilesystemAccessNone:
				return false
			}
		}
	}
	return true
}

// progressSnapshot is a comparable digest of what git can see in a working
// tree: HEAD, the porcelain status, the content of tracked changes, and the
// identity of untracked files.
type progressSnapshot [sha256.Size]byte

// takeProgressSnapshot returns ok=false when dir is not a usable git
// repository (or a git call fails), so the caller makes no claim.
func takeProgressSnapshot(ctx context.Context, dir string) (progressSnapshot, bool) {
	git := func(args ...string) (string, bool) {
		out, err := runBoundedCommand(ctx, dir, append([]string{"git"}, args...)...)
		return out, err == nil
	}
	head, ok := git("rev-parse", "HEAD")
	if !ok {
		return progressSnapshot{}, false
	}
	status, ok := git("status", "--porcelain=v1", "-z", "--untracked-files=all")
	if !ok {
		return progressSnapshot{}, false
	}
	// The status line of a file that was already modified is the same before
	// and after a further edit, so the diff content has to be part of the key.
	diff, ok := git("diff", "--no-ext-diff", "--no-textconv", "--binary", "HEAD", "--")
	if !ok {
		return progressSnapshot{}, false
	}
	untracked, ok := git("ls-files", "--others", "--exclude-standard", "-z")
	if !ok {
		return progressSnapshot{}, false
	}

	h := sha256.New()
	fmt.Fprintf(h, "head:%s\nstatus:%s\ndiff:%x\n", strings.TrimSpace(head), status, sha256.Sum256([]byte(diff)))
	for _, name := range strings.Split(strings.TrimSuffix(untracked, "\x00"), "\x00") {
		if name == "" {
			continue
		}
		// Size and mtime stand in for content: a rewritten untracked file
		// counts as a change, and no large file is read just to compare.
		if info, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			fmt.Fprintf(h, "untracked:%s:%d:%d\n", name, info.Size(), info.ModTime().UnixNano())
		}
	}
	var snap progressSnapshot
	copy(snap[:], h.Sum(nil))
	return snap, true
}
