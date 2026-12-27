package main

import (
	"path/filepath"
	"strings"

	"amadeus/internal/harness/tools"
	"amadeus/internal/httpapi"
)

const (
	workerWorktreesEnv   = "AMADEUS_WORKER_WORKTREES"
	workerWorktreeDirEnv = "AMADEUS_WORKER_WORKTREE_DIR"
)

// workerWorktreeDirSetting is where worker worktrees go when it is set: the
// -worker-worktree-dir flag, else AMADEUS_WORKER_WORKTREE_DIR; empty means
// -worktree-base-dir/workers.
func workerWorktreeDirSetting(flagValue string, getenv func(string) string) string {
	if v := strings.TrimSpace(flagValue); v != "" {
		return v
	}
	return strings.TrimSpace(getenv(workerWorktreeDirEnv))
}

// workerWorktreesEnabled is the single switch for InviteAgent's isolation
// parameter (H6.2a): the -worker-worktrees flag or AMADEUS_WORKER_WORKTREES=1.
// Either one turns it on; the local launcher cannot take a flag, so it has the
// variable. Fixed for the gateway's lifetime, so a session's tool list stays
// the same between turns.
func workerWorktreesEnabled(flagValue bool, getenv func(string) string) bool {
	return flagValue || envTruthy(getenv(workerWorktreesEnv))
}

// workerWorktreesConfig is the tools' view of the switch: nil (off) leaves every
// tool exactly as it was.
func workerWorktreesConfig(enabled bool, baseDir, workersDir string, allowedRoots []string) *tools.WorkerWorktrees {
	if !enabled {
		return nil
	}
	return &tools.WorkerWorktrees{BaseDir: baseDir, WorkersDir: workersDir, ValidateDir: httpapi.WorkdirValidator(allowedRoots)}
}

// workerWorktreesDir is the directory worker worktrees live in, whatever the
// switch says: the cleanup (H6.2b) must find the worktrees an earlier run made.
// Empty when it cannot be told (no setting and no base directory); the cleanup
// then removes nothing.
func workerWorktreesDir(baseDir, setting string) string {
	if setting != "" {
		return setting
	}
	if baseDir == "" {
		return ""
	}
	return filepath.Join(baseDir, "workers")
}
