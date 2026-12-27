package worktree

// Helpers for a worker agent's own worktree (H6.2a): finding the repository a
// working directory belongs to, creating a worktree in a directory named apart
// from its branch, and recording what the worker did. Every call goes through
// safeGit.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"amadeus/internal/envfilter"
)

// gitTimeout bounds every git call made on behalf of a worker.
const gitTimeout = 60 * time.Second

var (
	// ErrNotRepo: the directory is not inside a git working tree.
	ErrNotRepo = errors.New("worktree: not a git repository")
	// ErrNoHead: the repository has no commit to branch from.
	ErrNoHead = errors.New("worktree: the repository has no commit (HEAD)")
)

// scrubbedGitEnv are the variables that would point git somewhere other than
// the directory it is run in.
var scrubbedGitEnv = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_NAMESPACE", "GIT_PREFIX",
	// Dropped so that the single GIT_TERMINAL_PROMPT=0 safeGit adds is the only one.
	"GIT_TERMINAL_PROMPT",
}

// safeGit builds a git command that runs no repository hook (core.hooksPath
// points nowhere), never asks for a credential or a signing passphrase
// (GIT_TERMINAL_PROMPT=0, commit.gpgsign=false), cannot be redirected by an
// inherited GIT_DIR or GIT_WORK_TREE and is killed after gitTimeout. The
// caller sets Dir and must call the returned cancel.
func safeGit(args ...string) (*exec.Cmd, context.CancelFunc) {
	return safeGitCtx(context.Background(), args...)
}

// safeGitCtx is safeGit whose process is also killed when parent ends.
func safeGitCtx(parent context.Context, args ...string) (*exec.Cmd, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(parent, gitTimeout)
	full := append([]string{"-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false"}, args...)
	cmd := envfilter.CommandContext(ctx, "git", full...)
	env := make([]string, 0, len(cmd.Env)+1)
	for _, kv := range cmd.Env {
		name, _, _ := strings.Cut(kv, "=")
		drop := false
		for _, banned := range scrubbedGitEnv {
			if name == banned {
				drop = true
				break
			}
		}
		if !drop {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, "GIT_TERMINAL_PROMPT=0")
	return cmd, cancel
}

// RepoRoot returns the top of the working tree dir is in and dir's path
// relative to it ("." at the top). Symlinks are resolved on both sides.
func RepoRoot(dir string) (root, rel string, err error) {
	out, err := gitRun(dir, true, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrNotRepo, err)
	}
	root = strings.TrimSpace(string(out))
	if resolved, rerr := filepath.EvalSymlinks(root); rerr == nil {
		root = resolved
	}
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrNotRepo, err)
	}
	rel, err = filepath.Rel(root, resolvedDir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", "", fmt.Errorf("%w: %s is outside %s", ErrNotRepo, dir, root)
	}
	return root, rel, nil
}

// HeadSHA is the commit HEAD names in dir, or ErrNoHead.
func HeadSHA(dir string) (string, error) {
	out, err := gitRun(dir, true, "rev-parse", "--verify", "-q", "HEAD^{commit}")
	if err != nil {
		return "", ErrNoHead
	}
	return strings.TrimSpace(string(out)), nil
}

// DirtyFiles lists up to max paths that differ from HEAD in dir's working tree
// (modified, staged, untracked) and how many there are in all.
func DirtyFiles(dir string, max int) (names []string, total int, err error) {
	out, err := gitRun(dir, true, "status", "--porcelain=v1", "-z")
	if err != nil {
		return nil, 0, err
	}
	entries := strings.Split(string(out), "\x00")
	for i := 0; i < len(entries); i++ {
		entry := entries[i]
		if len(entry) < 4 {
			continue
		}
		total++
		if len(names) < max {
			names = append(names, entry[3:])
		}
		// A rename or copy carries its source as one more entry.
		if entry[0] == 'R' || entry[0] == 'C' || entry[1] == 'R' || entry[1] == 'C' {
			i++
		}
	}
	return names, total, nil
}

// ErrRollbackFailed marks an error that carries, besides its cause, a failure to
// take back what the call had made: something is left on disk that the caller
// has to deal with (and must not forget).
var ErrRollbackFailed = errors.New("worktree: could not take back what was made")

// beforeAdd is a seam for tests: it runs between the checks and the creation of
// the branch, where a competing process could create the directory or the branch.
var beforeAdd func()

// CreateIsolated adds a worktree at path (any directory, not tied to the
// branch's name) on a new branch starting at fromSHA. path must lie under base.
// A directory or a branch that already exists is refused untouched. The branch
// is made first, on its own (git refuses if it exists, so a branch this call
// made is provably this call's), then the worktree is added on it. When that
// fails (or git is killed by the time limit) the worktree git lists at path on
// that branch and the branch, if it still points at fromSHA, are taken back:
// never the repository's other records, never a directory that was there
// already. A rollback that fails is part of the returned error
// (ErrRollbackFailed).
func CreateIsolated(repoDir, path, branch, fromSHA, base string) error {
	if !isUnder(base, path) {
		return fmt.Errorf("worktree: %s is not under %s", path, base)
	}
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("worktree: %s already exists", path)
	}
	if _, err := refTip(repoDir, "refs/heads/"+branch); err == nil {
		return fmt.Errorf("worktree: branch %s already exists", branch)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("worktree: mkdir %s: %w", filepath.Dir(path), err)
	}
	if beforeAdd != nil {
		beforeAdd()
	}
	if _, err := gitRun(repoDir, true, "branch", "--no-track", branch, fromSHA); err != nil {
		// Refused before anything was made (an existing branch, a missing commit).
		return err
	}
	_, err := gitRun(repoDir, true, "worktree", "add", path, branch)
	if err == nil {
		return nil
	}
	var rbErr error
	if registeredFor(repoDir, path, branch) {
		rbErr = removeWorktreeDir(repoDir, path, branch, base)
	} else if info, lerr := os.Lstat(path); lerr == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
		_ = os.Remove(path) // git may have left an empty directory; only that goes
	}
	if rbErr == nil {
		rbErr = dropBranch(repoDir, branch, fromSHA)
	}
	if rbErr != nil {
		return fmt.Errorf("%w; %w: %v", err, ErrRollbackFailed, rbErr)
	}
	return err
}

// worktreeEntry is one record of `git worktree list --porcelain`.
type worktreeEntry struct{ path, branch string }

func listWorktrees(repoDir string) ([]worktreeEntry, error) {
	out, err := gitRun(repoDir, true, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var entries []worktreeEntry
	for _, line := range strings.Split(string(out), "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			entries = append(entries, worktreeEntry{path: strings.TrimPrefix(line, "worktree ")})
		case strings.HasPrefix(line, "branch ") && len(entries) > 0:
			entries[len(entries)-1].branch = strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
		}
	}
	return entries, nil
}

// samePath compares two paths that may differ by symlinks in the part that exists.
func samePath(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

// registeredFor reports whether git lists a worktree at path (on branch, when
// branch is not empty).
func registeredFor(repoDir, path, branch string) bool {
	entries, err := listWorktrees(repoDir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if samePath(e.path, path) && (branch == "" || e.branch == branch) {
			return true
		}
	}
	return false
}

// removeWorktreeDir takes the worktree at path (under base, not a symlink) away
// through `git worktree remove --force` and removes the empty directory that may
// remain. No repository-wide prune, no recursive delete by hand. A directory git
// does not list as a worktree is removed only if it is empty.
func removeWorktreeDir(repoDir, path, branch, base string) error {
	if !isUnder(base, path) {
		return fmt.Errorf("%s is not under %s: left alone", path, base)
	}
	info, lerr := os.Lstat(path)
	if lerr == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink: left alone", path)
	}
	if registeredFor(repoDir, path, "") && !registeredFor(repoDir, path, branch) {
		// Another worktree took the path (another branch): it is not ours.
		return fmt.Errorf("%s holds a worktree that is not on %s: left alone", path, branch)
	}
	if registeredFor(repoDir, path, branch) {
		if _, err := gitRun(repoDir, true, "worktree", "remove", "--force", path); err != nil {
			return err
		}
	} else if lerr == nil {
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("%s is not a worktree of %s and not empty: left alone", path, repoDir)
		}
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// dropBranch deletes branch if it still points at fromSHA (a branch that moved
// on holds somebody's work and stays).
func dropBranch(repoDir, branch, fromSHA string) error {
	tip, err := refTip(repoDir, "refs/heads/"+branch)
	if err != nil || tip != fromSHA {
		return nil
	}
	_, err = gitRun(repoDir, true, "branch", "-D", branch)
	return err
}

// removeOwned takes back a worktree this gateway made: removeWorktreeDir, then
// the branch when ownsBranch.
func removeOwned(repoDir, path, branch, fromSHA, base string, ownsBranch bool) error {
	if err := removeWorktreeDir(repoDir, path, branch, base); err != nil {
		return err
	}
	if ownsBranch {
		return dropBranch(repoDir, branch, fromSHA)
	}
	return nil
}

// isUnder reports whether path is strictly inside base (lexically).
func isUnder(base, path string) bool {
	if base == "" || path == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(path))
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// IsUnder is isUnder for callers that hold real paths.
func IsUnder(base, path string) bool { return isUnder(base, path) }

// refTip is the commit ref names in dir.
func refTip(dir, ref string) (string, error) {
	out, err := gitRun(dir, true, "rev-parse", "--verify", "-q", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// BranchTip is the commit the local branch names in dir.
func BranchTip(dir, branch string) (string, error) { return refTip(dir, "refs/heads/"+branch) }

// CurrentBranch is the branch HEAD is on in dir ("" when HEAD is detached).
func CurrentBranch(dir string) (string, error) {
	out, err := gitRun(dir, true, "symbolic-ref", "-q", "--short", "HEAD")
	if err != nil {
		// symbolic-ref exits 1, with no output, for a detached HEAD.
		if _, headErr := HeadSHA(dir); headErr == nil {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// Recorded is what the gateway wrote down about a worker's worktree.
type Recorded struct {
	// Path is the directory the worker's turns run in: Root itself or a
	// subdirectory of it (a real path).
	Path string
	// Root is the worktree's own top level (real path).
	Root string
	// RepoDir is the main checkout (or linked worktree) it was made from.
	RepoDir string
	// CommonDir is the repository's common git directory (real path).
	CommonDir string
}

// Identity reads what a worktree at dir made from repoDir is recorded by: its
// own top level and the repository's common git directory, both real paths. The
// common directory comes from git (`rev-parse --git-common-dir` in repoDir), so
// a repoDir that is a linked worktree itself works.
func Identity(dir, repoDir string) (root, commonDir string, err error) {
	out, err := gitRun(dir, true, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrNotRepo, err)
	}
	if root, err = filepath.EvalSymlinks(strings.TrimSpace(string(out))); err != nil {
		return "", "", fmt.Errorf("worktree top of %s: %w", dir, err)
	}
	if commonDir, err = realCommonDir(repoDir); err != nil {
		return "", "", err
	}
	return root, commonDir, nil
}

// CommonDir is the common git directory of the repository dir belongs to (a real
// path), asked of git: dir's own .git is a file when dir is a linked worktree.
func CommonDir(dir string) (string, error) { return realCommonDir(dir) }

// realCommonDir is the common git directory of the repository dir belongs to.
func realCommonDir(dir string) (string, error) {
	out, err := gitRun(dir, true, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", fmt.Errorf("git common dir of %s: %w", dir, err)
	}
	common := strings.TrimSpace(string(out))
	if !filepath.IsAbs(common) {
		common = filepath.Join(dir, common)
	}
	if common, err = filepath.EvalSymlinks(common); err != nil {
		return "", fmt.Errorf("git common dir of %s: %w", dir, err)
	}
	return common, nil
}

// VerifyLinked checks that the recorded path is still the worker's own linked
// worktree and not something that was put in its place: no component of the path
// is a symlink (Path is the real path that was recorded), the path lies in the
// recorded Root, git says the working tree's top level IS that Root (another
// linked worktree of the same repository standing there does not pass), it is
// not the main checkout, and its common git directory is the recorded one.
func VerifyLinked(r Recorded) error {
	path := r.Path
	if r.Root == "" || r.CommonDir == "" {
		return fmt.Errorf("the record of %s holds no worktree root or git directory", path)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("worktree directory is gone: %s", path)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink", path)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", path)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("%s cannot be resolved: %w", path, err)
	}
	if real != filepath.Clean(path) {
		return fmt.Errorf("%s is not its own real path (%s): a path component is a symlink", path, real)
	}
	if real != filepath.Clean(r.Root) && !isUnder(r.Root, real) {
		return fmt.Errorf("%s is outside the worktree root %s", path, r.Root)
	}
	out, err := gitRun(real, true, "rev-parse", "--show-toplevel", "--git-common-dir")
	if err != nil {
		return fmt.Errorf("%s is not a git working tree: %w", path, err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		return fmt.Errorf("unexpected git answer for %s: %q", path, out)
	}
	top, err := filepath.EvalSymlinks(lines[0])
	if err != nil {
		return fmt.Errorf("worktree top %s: %w", lines[0], err)
	}
	if top != filepath.Clean(r.Root) {
		return fmt.Errorf("%s belongs to the working tree %s, not to the recorded %s", path, top, r.Root)
	}
	repo, err := filepath.EvalSymlinks(r.RepoDir)
	if err != nil {
		return fmt.Errorf("repository %s: %w", r.RepoDir, err)
	}
	if top == repo {
		return fmt.Errorf("%s is the main checkout of %s, not a linked worktree", path, r.RepoDir)
	}
	common := lines[1]
	if !filepath.IsAbs(common) {
		common = filepath.Join(real, common)
	}
	if common, err = filepath.EvalSymlinks(common); err != nil {
		return fmt.Errorf("git common dir: %w", err)
	}
	if common != filepath.Clean(r.CommonDir) {
		return fmt.Errorf("%s belongs to another repository (%s), not %s", path, common, r.CommonDir)
	}
	return nil
}

// RemoveCreated undoes a CreateIsolated whose result was refused afterwards (or
// that a crash left half done): the worktree and its new branch, as removeOwned
// does. It is not a cleanup of finished work.
func RemoveCreated(repoDir, path, branch, fromSHA, base string) error {
	return removeOwned(repoDir, path, branch, fromSHA, base, true)
}

// CommitAll commits every change under path's worktree on its current branch,
// running no hook. It reports whether it made a commit.
func CommitAll(path, message string) (bool, error) {
	return commitAll(path, message, true)
}

// WorkStats is what a worker's branch holds beyond its starting commit.
type WorkStats struct {
	HeadSHA      string
	CommitsAhead int
	FilesChanged int
}

// Stats counts the commits and the files that differ between baseSHA and ref
// (the worker's branch: what a merge of it would bring).
func Stats(path, baseSHA, ref string) (WorkStats, error) {
	return StatsContext(context.Background(), path, baseSHA, ref)
}

// StatsContext is Stats whose git processes die with ctx.
func StatsContext(ctx context.Context, path, baseSHA, ref string) (WorkStats, error) {
	head, err := gitRunCtx(ctx, path, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return WorkStats{}, err
	}
	ahead, err := gitRunCtx(ctx, path, "rev-list", "--count", baseSHA+".."+ref)
	if err != nil {
		return WorkStats{}, err
	}
	n, err := strconv.Atoi(string(bytes.TrimSpace(ahead)))
	if err != nil {
		return WorkStats{}, fmt.Errorf("worktree: rev-list count %q: %w", ahead, err)
	}
	names, err := gitRunCtx(ctx, path, "diff", "--name-only", "-z", baseSHA, ref)
	if err != nil {
		return WorkStats{}, err
	}
	files := 0
	for _, name := range strings.Split(string(names), "\x00") {
		if name != "" {
			files++
		}
	}
	return WorkStats{HeadSHA: strings.TrimSpace(string(head)), CommitsAhead: n, FilesChanged: files}, nil
}
