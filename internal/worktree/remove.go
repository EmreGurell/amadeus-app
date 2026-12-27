package worktree

// Removing a worker's worktree and branch once its work is safe elsewhere
// (H6.2b). Deleting is irreversible, so everything that cannot be shown safe
// keeps the worktree. The source repository's working tree, index, HEAD and
// other branches are never written; no --force, no repository-wide prune.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// beforeRemove is a seam for tests: it runs after every check and before the
// worktree is removed, where a late commit could land.
var beforeRemove func()

// Removal is the outcome of RemoveMerged.
type Removal struct {
	// Removed: the worktree and its branch are both gone.
	Removed bool
	// Reason says why something stays (short, for the person and the log).
	Reason string
}

// RemoveMerged removes the worker's worktree and branch when ALL of this holds:
// the record is still the worker's own linked worktree under base, its HEAD is on
// branch, the tree is clean, nothing ignored in it is more than output a build
// makes again (see cleanTree), it holds no submodule, and the work is merged: the
// source repository's HEAD is on a branch B and the worker branch's tip is an
// ancestor of B's tip (read once). Squash and rebase merges are not recognized
// and keep the worktree.
//
// The worktree goes through `git worktree remove` (no --force), then the branch
// in one `update-ref --stdin` transaction that verifies B's tip and the worker
// tip together (see settleBranch). A removal that stopped half way (directory
// gone, branch left) is finished by calling it again, and a finished one stays
// finished.
//
// The caller holds the worker's gate: no turn runs while this does.
func RemoveMerged(r Recorded, branch, baseSHA, base string) Removal {
	keep := func(format string, args ...any) Removal {
		return Removal{Reason: fmt.Sprintf(format, args...)}
	}
	if branch == "" || baseSHA == "" || r.Root == "" || r.RepoDir == "" || r.CommonDir == "" {
		return keep("kayıtta worktree bilgisi eksik")
	}
	root := filepath.Clean(r.Root)
	if !isUnder(base, root) {
		return keep("worktree işçi tabanının (%s) altında değil", base)
	}
	_, lerr := os.Lstat(root)
	switch {
	case errors.Is(lerr, fs.ErrNotExist):
		// The directory is gone (a removal that stopped half way): only the branch
		// may be left. A record git still lists is not ours to prune.
		if registeredFor(r.RepoDir, root, "") {
			return keep("dizin yok ama git worktree kaydını hâlâ listeliyor (%s)", root)
		}
		return finishBranch(r.RepoDir, branch)
	case lerr != nil:
		return keep("worktree dizini okunamadı: %v", lerr)
	}
	if err := VerifyLinked(r); err != nil {
		return keep("worktree doğrulanamadı: %v", err)
	}
	cur, err := CurrentBranch(root)
	if err != nil {
		return keep("worktree HEAD'i okunamadı: %v", err)
	}
	if cur != branch {
		where := "detached HEAD"
		if cur != "" {
			where = "dal " + cur
		}
		return keep("worktree HEAD'i kayıtlı dalda değil (%s; kayıtlı %s)", where, branch)
	}
	if why := cleanTree(r.RepoDir, root); why != "" {
		return keep("%s", why)
	}
	src, why := mergeTarget(r.RepoDir, branch)
	if why != "" {
		return keep("%s", why)
	}
	tip, err := refTip(r.RepoDir, "refs/heads/"+branch)
	if err != nil {
		return keep("dal okunamadı: %v", err)
	}
	merged, err := isAncestor(r.RepoDir, tip, src.tip)
	if err != nil {
		return keep("birleşme denetlenemedi: %v", err)
	}
	if !merged {
		return keep("dal kaynak deponun dalına (%s) birleşmemiş (squash / rebase birleşmesi tanınmaz)", src.name)
	}
	if beforeRemove != nil {
		beforeRemove()
	}
	// Looked at once more right before the removal: git itself does not refuse
	// over ignored files, and the checks above took time.
	if err := VerifyLinked(r); err != nil {
		return keep("worktree doğrulanamadı: %v", err)
	}
	if why := cleanTree(r.RepoDir, root); why != "" {
		return keep("%s", why)
	}
	if _, err := gitRun(r.RepoDir, true, "worktree", "remove", root); err != nil {
		return keep("worktree silinemedi: %v", err)
	}
	if info, err := os.Lstat(root); err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
		_ = os.Remove(root) // only an empty leftover directory goes
	}
	return settleBranch(r.RepoDir, branch, src, tip)
}

// sourceBranch is the branch the source repository's HEAD is on and its tip.
type sourceBranch struct{ name, tip string }

// mergeTarget reads the branch the source HEAD is on (detached proves nothing)
// and its tip, once. The worker's own branch is never the target.
func mergeTarget(repoDir, workerBranch string) (sourceBranch, string) {
	name, err := CurrentBranch(repoDir)
	if err != nil {
		return sourceBranch{}, fmt.Sprintf("kaynak deponun HEAD'i okunamadı: %v", err)
	}
	if name == "" {
		return sourceBranch{}, "kaynak deponun HEAD'i bir dalda değil (detached), birleşme kanıtlanamaz"
	}
	if name == workerBranch {
		return sourceBranch{}, "kaynak depo işçinin dalında duruyor"
	}
	tip, err := refTip(repoDir, "refs/heads/"+name)
	if err != nil {
		return sourceBranch{}, fmt.Sprintf("kaynak dalı (%s) okunamadı: %v", name, err)
	}
	return sourceBranch{name: name, tip: tip}, ""
}

// reproducibleDirs lists what counts as output that can be made again: a
// directory with one of these as a path component, or a file with one of the
// names in reproducibleIgnored.
var reproducibleDirs = map[string]bool{
	"node_modules": true, ".next": true, ".turbo": true, ".cache": true, "__pycache__": true,
	".pytest_cache": true, ".venv": true, "target": true, "dist": true, "build": true, "coverage": true,
}

func reproducibleIgnored(entry string) bool {
	isDir := strings.HasSuffix(entry, "/")
	parts := strings.Split(strings.TrimSuffix(entry, "/"), "/")
	for i, part := range parts {
		if (i < len(parts)-1 || isDir) && reproducibleDirs[part] {
			return true
		}
	}
	if isDir {
		return false
	}
	name := parts[len(parts)-1]
	return name == ".DS_Store" || strings.HasSuffix(name, ".pyc") || strings.HasSuffix(name, ".tsbuildinfo")
}

// cleanTree returns why the worktree at root must stay, or "" when it holds
// nothing that would be lost: no change, no untracked file, no ignored file that
// is neither reproducible nor still in the source repository (CopyIncluded brought
// it), no installed submodule. Ignored files are somebody's
// data (.env.local, a database) until shown otherwise.
func cleanTree(repoDir, root string) string {
	out, err := gitRun(root, true, "status", "--porcelain", "-z", "--untracked-files=all", "--ignored=matching")
	if err != nil {
		return fmt.Sprintf("worktree durumu okunamadı: %v", err)
	}
	var keepers []string
	for _, entry := range strings.Split(string(out), "\x00") {
		if entry == "" {
			continue
		}
		path, ignored := strings.CutPrefix(entry, "!! ")
		if !ignored {
			return "worktree'de işlenmemiş değişiklik ya da izlenmeyen dosya var"
		}
		if !reproducibleIgnored(path) && !sameAsSource(repoDir, root, path) {
			keepers = append(keepers, path)
		}
	}
	if len(keepers) > 0 {
		shown := keepers
		if len(shown) > 3 {
			shown = shown[:3]
		}
		return fmt.Sprintf("worktree'de yok sayılan ama silinmemesi gereken dosya var (%s)", strings.Join(shown, ", "))
	}
	if _, err := os.Lstat(filepath.Join(root, ".gitmodules")); err == nil {
		subs, err := gitRun(root, true, "submodule", "status")
		if err != nil {
			return fmt.Sprintf("alt modüller okunamadı: %v", err)
		}
		for _, line := range strings.Split(string(subs), "\n") {
			if line != "" && !strings.HasPrefix(line, "-") {
				return "worktree'de kurulu alt modül var"
			}
		}
	}
	return ""
}

// finishBranch is the second half of a removal whose directory is already gone:
// the branch goes when it is merged, and is kept otherwise.
func finishBranch(repoDir, branch string) Removal {
	out, err := gitRun(repoDir, true, "for-each-ref", "--format=%(objectname)", "refs/heads/"+branch)
	if err != nil {
		return Removal{Reason: fmt.Sprintf("dal okunamadı: %v", err)}
	}
	tip := strings.TrimSpace(string(out))
	if tip == "" {
		return Removal{Removed: true}
	}
	src, why := mergeTarget(repoDir, branch)
	if why != "" {
		return Removal{Reason: why}
	}
	merged, err := isAncestor(repoDir, tip, src.tip)
	if err != nil {
		return Removal{Reason: fmt.Sprintf("birleşme denetlenemedi: %v", err)}
	}
	if !merged {
		return Removal{Reason: "dizin yok ama dal birleşmemiş iş taşıyor, dal korundu"}
	}
	return settleBranch(repoDir, branch, src, tip)
}

// maxBranchTries bounds how often a source branch that keeps moving is chased.
const maxBranchTries = 3

// settleBranch deletes the worker branch in one transaction that also verifies the
// source branch still stands at src.tip and the worker branch at tip. If it
// does not, both are read again and the ancestor check is repeated (at most
// maxBranchTries times); the branch is kept when the source HEAD left its
// branch or no longer holds the work.
func settleBranch(repoDir, branch string, src sourceBranch, tip string) Removal {
	var lastErr error
	for try := 0; try < maxBranchTries; try++ {
		if cur, err := CurrentBranch(repoDir); err != nil || cur != src.name {
			return Removal{Reason: "worktree silindi ama dal korundu (kaynak depo HEAD'i artık " + src.name + " dalında değil)"}
		}
		if lastErr = deleteBranchTx(repoDir, src.name, src.tip, branch, tip); lastErr == nil {
			return Removal{Removed: true}
		}
		next, err := refTip(repoDir, "refs/heads/"+src.name)
		if err != nil {
			return Removal{Reason: fmt.Sprintf("worktree silindi ama dal korundu (kaynak dal okunamadı): %v", err)}
		}
		out, err := gitRun(repoDir, true, "for-each-ref", "--format=%(objectname)", "refs/heads/"+branch)
		if err != nil {
			return Removal{Reason: fmt.Sprintf("worktree silindi ama dal korundu (dal okunamadı): %v", err)}
		}
		nextTip := strings.TrimSpace(string(out))
		if nextTip == "" {
			return Removal{Removed: true}
		}
		merged, err := isAncestor(repoDir, nextTip, next)
		if err != nil || !merged {
			return Removal{Reason: "worktree silindi ama dal korundu (silme sırasında ilerlemiş ya da kaynak dalda artık yok)"}
		}
		src.tip, tip = next, nextTip
	}
	return Removal{Reason: fmt.Sprintf("worktree silindi ama dal korundu (kaynak dal sürekli ilerliyor): %v", lastErr)}
}

// deleteBranchTx deletes refs/heads/<branch> only while it names tip and
// refs/heads/<source> names sourceTip, atomically.
func deleteBranchTx(repoDir, source, sourceTip, branch, tip string) error {
	input := fmt.Sprintf("start\nverify refs/heads/%s %s\ndelete refs/heads/%s %s\nprepare\ncommit\n", source, sourceTip, branch, tip)
	cmd, cancel := safeGit("update-ref", "--stdin")
	defer cancel()
	cmd.Dir = repoDir
	cmd.Stdin = strings.NewReader(input)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git update-ref --stdin: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// isAncestor: commit is an ancestor of (or equal to) of.
func isAncestor(repoDir, commit, of string) (bool, error) {
	return isAncestorCtx(context.Background(), repoDir, commit, of)
}

func isAncestorCtx(ctx context.Context, repoDir, commit, of string) (bool, error) {
	cmd, cancel := safeGitCtx(ctx, "merge-base", "--is-ancestor", commit, of)
	defer cancel()
	cmd.Dir = repoDir
	out, err := cmd.CombinedOutput()
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("git merge-base --is-ancestor: %w: %s", err, strings.TrimSpace(string(out)))
}
