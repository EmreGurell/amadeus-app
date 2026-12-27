package httpapi

import (
	"context"
	"strings"
	"testing"
)

// A worktree is checked against the roots allowed now on the paths that
// validate nothing else (a queued turn, a continuation after an approval).
func TestWorkerWorkDirHoldsToTheCurrentAllowedRoots(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	dir, err := f.deps.workerWorkDir(ctx, f.session, "/parent")
	if err != nil || dir != f.wt {
		t.Fatalf("workerWorkDir = %q, %v; want the worktree", dir, err)
	}
	// The policy is tightened after the invite: the worktree is outside it now.
	f.deps.Engine.AllowedWorkdirRoots = []string{t.TempDir()}
	if dir, err := f.deps.workerWorkDir(ctx, f.session, "/parent"); err == nil || !strings.Contains(err.Error(), "izinli") {
		t.Fatalf("a worktree outside the allowed roots was accepted: %q, %v", dir, err)
	}
	// Also when the command already carries the worktree as its directory (what
	// the room dispatcher queues).
	if dir, err := f.deps.workerWorkDir(ctx, f.session, f.wt); err == nil {
		t.Fatalf("the check was skipped when the fallback is the worktree: %q", dir)
	}
	if _, err := f.deps.beginWorkerTurn(f.session); err != nil {
		t.Fatalf("the gate itself does not depend on the roots: %v", err)
	}
	// A session that is no isolated worker's is not touched by this check.
	if dir, err := f.deps.workerWorkDir(ctx, "s-owner", "/parent"); err != nil || dir != "/parent" {
		t.Fatalf("ordinary session = %q, %v", dir, err)
	}
}
