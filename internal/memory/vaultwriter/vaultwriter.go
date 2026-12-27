// Package vaultwriter records a note the gateway wrote in the vaultsync clone
// (package notes writes the file) as a git commit, and sends it. The two are
// apart: a commit that could not be sent is still written and is sent by a
// later push or sync.
package vaultwriter

import (
	"context"
	"fmt"
	"time"

	"amadeus/internal/envfilter"
)

// pushTimeout bounds a send: the caller holds the sync lock meanwhile.
var pushTimeout = time.Minute

func git(clonePath string, args ...string) (string, error) {
	return gitContext(context.Background(), clonePath, args...)
}

func gitContext(ctx context.Context, clonePath string, args ...string) (string, error) {
	cmd := envfilter.CommandContext(ctx, "git", args...)
	// A helper git left behind may hold the output open after it is stopped.
	cmd.WaitDelay = 2 * time.Second
	cmd.Dir = clonePath
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("vaultwriter: git %s: %w (%s)", args[0], err, out)
	}
	return string(out), nil
}

// Commit commits relPath as it is on disk now, and nothing else; a path with
// nothing to commit is fine, so a retry is.
func Commit(clonePath, relPath, message string) error {
	if _, err := git(clonePath, "--literal-pathspecs", "add", "--all", "--", relPath); err != nil {
		return err
	}
	status, err := git(clonePath, "--literal-pathspecs", "status", "--porcelain", "--", relPath)
	if err != nil || status == "" {
		return err
	}
	_, err = git(clonePath, "--literal-pathspecs", "commit", "-m", message, "--", relPath)
	return err
}

// Push sends what is committed. The credentials come from the clone's own
// helper (see vaultsync); the token is not in the remote URL.
func Push(clonePath string) error {
	ctx, cancel := context.WithTimeout(context.Background(), pushTimeout)
	defer cancel()
	_, err := gitContext(ctx, clonePath, "push")
	return err
}
