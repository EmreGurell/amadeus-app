package worktree

import (
	"context"
	"strings"
)

// What a worker's branch holds, for display (H6.2b). Read-only; every git
// process dies with ctx.

// BranchHeads returns the commit the branch names and the commit HEAD names in
// the source repository: the pair a summary is keyed by.
func BranchHeads(ctx context.Context, repoDir, branch string) (tip, head string, err error) {
	if tip, err = refTipCtx(ctx, repoDir, "refs/heads/"+branch); err != nil {
		return "", "", err
	}
	if head, err = refTipCtx(ctx, repoDir, "HEAD"); err != nil {
		return "", "", err
	}
	return tip, head, nil
}

func refTipCtx(ctx context.Context, dir, ref string) (string, error) {
	out, err := gitRunCtx(ctx, dir, "rev-parse", "--verify", "-q", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// Summary is what a branch brings beyond its starting commit and whether it is
// merged into the source repository's HEAD (no work counts as merged).
type Summary struct {
	CommitsAhead int
	FilesChanged int
	Merged       bool
}

// Summarize reads the summary of the branch whose tip is tip against baseSHA.
func Summarize(ctx context.Context, repoDir, baseSHA, tip string) (Summary, error) {
	stats, err := StatsContext(ctx, repoDir, baseSHA, tip)
	if err != nil {
		return Summary{}, err
	}
	merged := tip == baseSHA
	if !merged {
		if merged, err = isAncestorCtx(ctx, repoDir, tip, "HEAD"); err != nil {
			return Summary{}, err
		}
	}
	return Summary{CommitsAhead: stats.CommitsAhead, FilesChanged: stats.FilesChanged, Merged: merged}, nil
}
