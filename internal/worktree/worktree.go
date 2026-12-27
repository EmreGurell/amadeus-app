// Package worktree manages persistent git worktrees for Amadeus#8's
// loop-execution orchestrator. Unlike Amadeus#4's throwaway comparison
// worktrees (removed once the comparison was over), these are never
// deleted - a loop task that pauses (all accounts exhausted, see
// router.ErrNoAvailableAccount) leaves its worktree exactly as it was so a
// later task (continue_of_task_id) can pick up where it left off.
package worktree

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"amadeus/internal/envfilter"
)

// Create adds a new git worktree checked out on a new branch named branch,
// starting from fromSHA in repoDir's history. The worktree directory itself
// lives at baseDir/branch - not inside repoDir - so these persistent
// worktrees never clutter the project's own working tree. Returns the new
// worktree's absolute path.
func Create(repoDir, baseDir, branch, fromSHA string) (string, error) {
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return "", fmt.Errorf("worktree: mkdir %s: %w", baseDir, err)
	}
	path := filepath.Join(baseDir, branch)
	if err := addWorktree(repoDir, path, branch, fromSHA, false); err != nil {
		return "", err
	}
	return path, nil
}

// addWorktree is the one `git worktree add` both Create (directory named after
// the branch) and CreateIsolated (directory named separately) go through; safe
// runs it with the hardened git settings of safeGit.
func addWorktree(repoDir, path, branch, fromSHA string, safe bool) error {
	_, err := gitRun(repoDir, safe, "worktree", "add", path, "-b", branch, fromSHA)
	return err
}

// ResolveRef resolves ref (e.g. "HEAD") to the full commit SHA it currently
// names in repoDir. Create's own fromSHA parameter accepts a moving ref
// name just fine (git resolves it at worktree-add time either way) - this
// is for a caller that wants to RECORD what a fresh worktree actually
// started from (Amadeus#27 6e-1), where "HEAD" alone would go stale the
// moment repoDir's own HEAD moves later.
func ResolveRef(repoDir, ref string) (string, error) {
	out, err := gitOutput(repoDir, "rev-parse", ref)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// Exists reports whether path looks like an already-created worktree
// directory - used to decide whether a task's continue_of_task_id still
// points at something real before reusing it.
func Exists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// CommitProgress stages and commits every change in the worktree at path,
// using message. A no-op (nil error, no commit made) when there is nothing
// to commit - a coder round that made no real file changes shouldn't
// produce an empty commit.
func CommitProgress(path, message string) error {
	_, err := commitAll(path, message, false)
	return err
}

// commitAll stages and commits everything under path's worktree. It reports
// whether a commit was made (false: nothing to commit).
func commitAll(path, message string, safe bool) (bool, error) {
	status, err := gitRun(path, safe, "status", "--porcelain")
	if err != nil {
		return false, err
	}
	if len(bytes.TrimSpace(status)) == 0 {
		return false, nil
	}
	if _, err := gitRun(path, safe, "add", "-A"); err != nil {
		return false, err
	}
	args := []string{"commit", "-q", "-m", message}
	if safe {
		args = []string{"commit", "-q", "--no-verify", "-m", message}
	}
	if _, err := gitRun(path, safe, args...); err != nil {
		return false, err
	}
	return true, nil
}

func runGit(dir string, args ...string) error {
	_, err := gitOutput(dir, args...)
	return err
}

func gitOutput(dir string, args ...string) ([]byte, error) {
	return gitRun(dir, false, args...)
}

// recordLocks holds one mutex per repository (its common git directory).
var recordLocks sync.Map

// lockWorktreeRecords serializes, within this process, the commands that write
// or walk a repository's worktree records (.git/worktrees): git does not lock
// them itself, and a command that meets a record another one is still writing
// fails ("failed to read .git/worktrees/X/commondir"). The key is the common
// git directory, so a repository named through a linked worktree shares the
// lock; other repositories do not wait. Returns the unlock.
func lockWorktreeRecords(dir string) func() {
	key, err := realCommonDir(dir)
	if err != nil {
		key = filepath.Clean(dir) // not a repository: the command itself will say so
	}
	mu, _ := recordLocks.LoadOrStore(key, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}

// gitRun runs git in dir. safe adds what a call on behalf of an agent needs
// (see safeGit); the loop callers keep their long-standing plain behavior.
func gitRun(dir string, safe bool, args ...string) ([]byte, error) {
	if len(args) > 0 && (args[0] == "worktree" || args[0] == "branch") {
		// Before the command is built: its time limit must not run while it waits.
		defer lockWorktreeRecords(dir)()
	}
	var cmd *exec.Cmd
	cancel := func() {}
	if safe {
		cmd, cancel = safeGit(args...)
	} else {
		cmd = envfilter.Command("git", args...)
	}
	defer cancel()
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("worktree: git %v: %w: %s", args, err, bytes.TrimSpace(out))
	}
	return out, nil
}

// gitRunCtx is gitRun (safe) whose process is killed when ctx ends.
func gitRunCtx(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd, cancel := safeGitCtx(ctx, args...)
	defer cancel()
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("worktree: git %v: %w: %s", args, err, bytes.TrimSpace(out))
	}
	return out, nil
}
