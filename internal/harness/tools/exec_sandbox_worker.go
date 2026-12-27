package tools

// The cage of an isolated worker (H6.2e). Every other session may write in all
// of the gateway's allowed roots; a worker with its own worktree may write in
// that worktree, in the folders a person granted it, and in the part of the
// main repository's git directory a commit on its own branch needs. The main
// tree, the other workers' trees and every other branch are closed to it.
// File tools and sessions without a cage are not affected.

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"amadeus/internal/harness/sandbox"
)

// WorkerWorktreeRoots names an isolated worker's worktree, from the gateway's
// record of it (room.Workspace), never from the model.
type WorkerWorktreeRoots struct {
	// Root is the top of the worktree, CommonDir the main repository's git
	// directory, Branch the worker's branch without refs/heads/.
	Root, CommonDir, Branch string
}

// ConfigureWorkerWorktree narrows the session's cage to the worker's worktree.
func (w *Workdir) ConfigureWorkerWorktree(roots WorkerWorktreeRoots) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.worker = &roots
}

// cageRules are the directories the worker's commands may write in, the single
// git paths next to them (allows) and what stays closed inside them (denies).
//
// Nothing here may follow a link the worker can make: the profile resolves a
// write root, so a root that can be swapped for a link to the main tree would
// open the main tree for the next command. The roots themselves are therefore
// closed to being moved or replaced, and the branch's files are patterns of
// their real path, which the profile never resolves. What does not look as
// expected is left closed: the worker's own commit then fails, and the gateway
// commits its files when the turn ends, as it does anyway.
func (r WorkerWorktreeRoots) cageRules() (roots []string, allows, denies []sandbox.Rule) {
	keep := func(p string) {
		roots = append(roots, p)
		denies = append(denies, sandbox.Rule{Op: sandbox.DenyWrite, Kind: sandbox.Literal, Value: p})
	}
	keep(r.Root)
	common, admin := realOrClean(r.CommonDir), linkedGitDir(r.Root)
	objects := filepath.Join(common, "objects")
	if admin == "" || !pathsEqual(filepath.Dir(admin), filepath.Join(common, "worktrees")) || !isPlainPath(objects) {
		return roots, nil, denies // not the worktree the record describes
	}
	if _, err := os.Lstat(filepath.Join(common, "reftable")); !os.IsNotExist(err) {
		return roots, nil, denies // this format keeps every branch in shared files
	}
	branch := filepath.FromSlash(r.Branch)
	if branch == "" || !filepath.IsLocal(branch) || strings.ContainsFunc(filepath.Join(common, branch), unpatternable) {
		return roots, nil, denies
	}
	keep(admin)
	keep(objects)
	// Every commit takes this lock to look for old copies of refs it clears, and
	// prints an error when it cannot. Only the lock: packed-refs itself, which
	// holds the other branches, cannot be replaced.
	allows = append(allows, sandbox.Rule{Op: sandbox.AllowWrite, Kind: sandbox.Regex, Value: "^" + regexQuote(filepath.Join(common, "packed-refs.lock")) + "$"})
	for _, top := range []string{filepath.Join(common, "refs", "heads"), filepath.Join(common, "logs", "refs", "heads")} {
		ref := filepath.Join(top, branch)
		// `git pack-refs` removes a directory it emptied, and the worker may not
		// make it again (a directory it may make it may also move).
		if !isPlainPath(filepath.Dir(ref)) || os.MkdirAll(filepath.Dir(ref), 0o755) != nil {
			continue
		}
		allows = append(allows, sandbox.Rule{Op: sandbox.AllowWrite, Kind: sandbox.Regex, Value: "^" + regexQuote(ref) + `(\.lock)?$`})
	}
	return roots, allows, denies
}

// unpatternable: a character a profile pattern cannot carry (it would refuse
// the whole profile, and with it every command).
func unpatternable(r rune) bool { return r == '"' || unicode.IsControl(r) }

// isPlainPath says that p is its own real path: no part of it that exists is a link.
func isPlainPath(p string) bool {
	real, err := realPathOf(p)
	return err == nil && real == filepath.Clean(p)
}

// linkedGitDir is the git directory root's .git FILE points at, or "" when .git
// is a directory, missing or something else.
func linkedGitDir(root string) string {
	info, err := os.Lstat(filepath.Join(root, ".git"))
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(root, ".git"))
	if err != nil {
		return ""
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0]), "gitdir:")
	if dir = strings.TrimSpace(dir); !ok || dir == "" {
		return ""
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}
	return realOrClean(dir)
}
