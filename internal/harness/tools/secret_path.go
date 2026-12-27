package tools

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

var ErrSecretPath = errors.New("gizli dosya: erişim verilmez")

// ErrProtectedPath is a path inside a harness state directory the file tools
// must never reach (the checkpoint store). It wraps ErrSecretPath, so every
// caller that refuses a secret path refuses this one the same way.
var ErrProtectedPath = fmt.Errorf("harness durum dizini: %w", ErrSecretPath)

// SecretPath applies the stronger file-name policy only to approval-opened roots.
// Components are checked as well as the leaf so protected directories cannot be traversed.
// The names are the secret rows of the protected path table (protected_paths.go)
// that match by name: .ssh, .aws, .gnupg, .secrets, private keys, and the
// project secret names when granted.
func SecretPath(path string, granted bool) bool {
	parts := strings.Split(filepath.Clean(path), string(filepath.Separator))
	for _, part := range parts {
		if secretComponent(part, granted) {
			return true
		}
	}
	return false
}

func secretFileName(name string) bool {
	for _, allowed := range []string{".env.example", ".env.sample", ".env.template"} {
		if strings.EqualFold(name, allowed) {
			return false
		}
	}
	for _, exact := range []string{".env", "credentials", "credentials.json", ".netrc", ".npmrc", ".pypirc", ".git-credentials"} {
		if strings.EqualFold(name, exact) {
			return true
		}
	}
	for _, suffix := range []string{".pem", ".key", ".p12", ".pfx", ".keystore", ".kdbx"} {
		if foldSuffix(name, suffix) {
			return true
		}
	}
	return foldPrefix(name, ".env.") || (foldPrefix(name, "service-account") && foldSuffix(name, ".json"))
}

func foldPrefix(name, prefix string) bool {
	parts, pattern := []rune(name), []rune(prefix)
	return len(parts) >= len(pattern) && strings.EqualFold(string(parts[:len(pattern)]), prefix)
}
func foldSuffix(name, suffix string) bool {
	parts, pattern := []rune(name), []rune(suffix)
	return len(parts) >= len(pattern) && strings.EqualFold(string(parts[len(parts)-len(pattern):]), suffix)
}

func (w *Workdir) checkSecretPath(alias, real string) error {
	if w.protectedPath(alias, real) {
		return ErrProtectedPath
	}
	// Trusted read-only roots retain their existing file-name policy.
	granted := !aliasWithinRoot(w.root, real)
	for _, root := range w.readOnlyRoots {
		if aliasWithinRoot(root, alias) && aliasWithinRoot(root, real) {
			granted = false
			break
		}
	}
	if SecretPath(alias, granted) || SecretPath(real, granted) {
		return ErrSecretPath
	}
	// The secret rows anchored at home (~/.kube, ~/.netrc…, H5.1e) hold
	// wherever the workdir is, the home directory itself included.
	if homeSecretPath(alias) || homeSecretPath(real) {
		return ErrSecretPath
	}
	return nil
}

// ProtectedStatePath reports whether a write to path would land in one of the
// Workdir's protected harness state roots (the checkpoint, media, attachment
// and chat record stores) or in the harness state directory closed to writes
// (ProtectStateRootForWrites), with the same openings the file tools honour.
// The approval gate refuses a Bash, Write or Edit write there (H5.1e, row
// harness-state); it asks only for writes.
func (w *Workdir) ProtectedStatePath(path string) bool {
	return w.protectedPath(path) || w.stateWritePath(path)
}

// SamePath reports whether two cleaned absolute paths name the same entry by
// name: case folded on darwin and windows, exact elsewhere.
func SamePath(first, second string) bool { return pathsEqual(first, second) }

// protectedPath reports whether any of paths is inside a protected root
// (stored resolved). Every caller checks the path as given and, once it
// exists, its resolved form, so a symlink into the store is caught by the
// second check.
//
// "Inside" is decided by name and by file system identity
// (fsIdentity.withinByIdentity): a name comparison alone misses spellings the
// file system treats as the same entry (APFS's NFC and NFD forms of a name),
// and EvalSymlinks keeps the spelling it was given. With no protected root
// nothing is stat'ed.
func (w *Workdir) protectedPath(paths ...string) bool {
	w.mu.RLock()
	roots, open, readOnly, workdirOpen := w.protectedRoots, w.readOnlyOpenRoots, w.readOnlyRoots, w.workdirOpenRoots
	w.mu.RUnlock()
	if len(roots) == 0 {
		return false
	}
	ids := fsIdentity{}
	for _, path := range paths {
		for _, root := range roots {
			if ids.within(root, path) && !openedByReadOnlyRoot(ids, root, path, open, readOnly) && !openedByWorkdir(ids, root, path, w.root, workdirOpen) {
				return true
			}
		}
	}
	return false
}

// openedByWorkdir: root is a store whose scratch folders may be a Workdir's
// own root (ProtectRootExceptWorkdirIn), workdir opens it (workdirOpensStore)
// and path lies in workdir, by name or its identity now.
func openedByWorkdir(ids fsIdentity, root, path, workdir string, open []workdirOpening) bool {
	for _, o := range open {
		if pathsEqual(o.store, root) && workdirOpensStore(ids, o, workdir) {
			return pathWithinRoot(workdir, path) || ids.withinCurrentIdentity(workdir, path)
		}
	}
	return false
}

// workdirOpensStore reports whether workdir (the Workdir's root, resolved
// when it was built) may open part of the store o.store: o.scratch lies in
// the store (by name), workdir lies strictly inside o.scratch - its parent is
// o.scratch or a directory in it, by name or identity - and workdir is still
// a real directory, not a symbolic link (Lstat). The store itself, scratch
// itself, a directory holding scratch and a workdir elsewhere in the store
// open nothing.
func workdirOpensStore(ids fsIdentity, o workdirOpening, workdir string) bool {
	if workdir == "" || !pathWithinRoot(o.store, o.scratch) || pathsEqual(o.store, o.scratch) {
		return false
	}
	parent := filepath.Dir(workdir)
	if parent == workdir || !(pathWithinRoot(o.scratch, parent) || ids.withinCurrentIdentity(o.scratch, parent)) {
		return false
	}
	info, err := os.Lstat(workdir)
	return err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0
}

// openedByReadOnlyRoot: root is a store whose read-only roots stay readable
// (ProtectRootExceptReadOnlyRoots) and path lies in one of them that is, now,
// a real directory directly inside root (readOnlyRootOpensStore).
func openedByReadOnlyRoot(ids fsIdentity, root, path string, open, readOnly []string) bool {
	opens := false
	for _, r := range open {
		// Both lists hold the same resolvedRoot string for a store.
		if pathsEqual(r, root) {
			opens = true
			break
		}
	}
	if !opens {
		return false
	}
	for _, r := range readOnly {
		if readOnlyRootOpensStore(ids, root, r) && (pathWithinRoot(r, path) || ids.withinCurrentIdentity(r, path)) {
			return true
		}
	}
	return false
}

// readOnlyRootOpensStore reports whether the read-only root r (resolved when
// the Workdir was built) may open part of the store root: its parent is root,
// by name or identity, and r is still a real directory, not a symbolic link
// (Lstat). The store itself, a directory deeper in it, and an attachment
// directory replaced by a link since the Workdir was built open nothing.
func readOnlyRootOpensStore(ids fsIdentity, root, r string) bool {
	parent := filepath.Dir(r)
	if parent == r || !ids.same(parent, root) {
		return false
	}
	info, err := os.Lstat(r)
	return err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0
}

// statForIdentity is os.Stat; a test counts the identity checks through it.
var statForIdentity = os.Stat

// fsIdentity memoizes Stat for one protection check, so the path as given
// and its resolved form share their ancestors' lookups. Not safe for
// concurrent use; one per check.
type fsIdentity map[string]statResult

type statResult struct {
	info os.FileInfo
	err  error
}

func (ids fsIdentity) lookup(path string) (os.FileInfo, error) {
	if r, ok := ids[path]; ok {
		return r.info, r.err
	}
	info, err := statForIdentity(path)
	if err != nil {
		info = nil
	}
	ids[path] = statResult{info: info, err: err}
	return info, err
}

// stat is lookup's FileInfo; nil when Stat failed for any reason.
func (ids fsIdentity) stat(path string) os.FileInfo {
	info, _ := ids.lookup(path)
	return info
}

// missingPath: Stat found nothing at path (ENOTDIR: a component is a file).
func missingPath(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// within reports whether path lies inside the protected root: by name
// (pathWithinRoot) or by identity (withinByIdentity). The root's identity is
// taken first, whatever the name comparison says, so a store made again
// under its name is known once it is moved away.
func (ids fsIdentity) within(root, path string) bool {
	known := ids.rootIdentities(root)
	return pathWithinRoot(root, path) || ids.withinIdentities(known, path)
}

// withinByIdentity reports whether path, or one of its ancestors, is a
// directory the protected root has been (os.SameFile: device and inode): its
// identity now, and every identity a Stat of it has returned before in this
// process (protectedRootIdentities). A store renamed away is therefore still
// the store under its new name, and a store deleted and made again is
// protected under both. A path that does not exist yet (a write creating it)
// starts at its nearest existing ancestor; an ancestor whose Stat fails for
// another reason (permission, I/O) could be the store and counts as inside.
// Each ancestor's Stat follows symlinks, which is sound for a cleaned path: no
// ".." can walk back out of what an ancestor resolves to.
//
// A root never seen (it does not exist yet, or its Stat has never succeeded)
// has no identity: the name comparison stands alone. It is re-stated on every
// check, so a store created later (the first upload makes the attachment
// directory) is seen.
func (ids fsIdentity) withinByIdentity(root, path string) bool {
	return ids.withinIdentities(ids.rootIdentities(root), path)
}

func (ids fsIdentity) withinIdentities(known []os.FileInfo, path string) bool {
	if len(known) == 0 {
		return false
	}
	for p := filepath.Clean(path); ; p = filepath.Dir(p) {
		info, err := ids.lookup(p)
		if err != nil && !missingPath(err) {
			return true
		}
		if info != nil && sameAsAny(info, known) {
			return true
		}
		if filepath.Dir(p) == p {
			return false
		}
	}
}

// withinCurrentIdentity is withinByIdentity for a directory that is not a
// protected root (a read-only root): its identity now only, and a failed Stat
// places nothing inside it.
func (ids fsIdentity) withinCurrentIdentity(root, path string) bool {
	rootInfo := ids.stat(root)
	if rootInfo == nil {
		return false
	}
	for p := filepath.Clean(path); ; p = filepath.Dir(p) {
		if info := ids.stat(p); info != nil && os.SameFile(info, rootInfo) {
			return true
		}
		if filepath.Dir(p) == p {
			return false
		}
	}
}

// rootIdentities is the protected root's identity now (remembered) and every
// identity remembered for it before.
func (ids fsIdentity) rootIdentities(root string) []os.FileInfo {
	if info := ids.stat(root); info != nil {
		protectedRootIdentities.remember(root, info)
	}
	return protectedRootIdentities.known(root)
}

// same reports whether first and second name the same directory, by name or
// identity.
func (ids fsIdentity) same(first, second string) bool {
	if pathsEqual(first, second) {
		return true
	}
	a, b := ids.stat(first), ids.stat(second)
	return a != nil && b != nil && os.SameFile(a, b)
}

func sameAsAny(info os.FileInfo, known []os.FileInfo) bool {
	for _, k := range known {
		if os.SameFile(info, k) {
			return true
		}
	}
	return false
}

// maxRootIdentities bounds what is remembered per protected root; past it the
// oldest identity is forgotten (a root replaced that many times in one
// process).
const maxRootIdentities = 16

// rootIdentitySet remembers, per protected root (its resolved path), the
// identities its Stat has returned, for the life of the process: every
// Workdir protecting the same store shares them. Safe for concurrent use.
type rootIdentitySet struct {
	mu   sync.Mutex
	seen map[string][]os.FileInfo
}

var protectedRootIdentities = &rootIdentitySet{seen: map[string][]os.FileInfo{}}

func (s *rootIdentitySet) remember(root string, info os.FileInfo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.seen[root]
	if sameAsAny(info, list) {
		return
	}
	if len(list) >= maxRootIdentities {
		list = append([]os.FileInfo(nil), list[1:]...)
	}
	s.seen[root] = append(list, info)
}

func (s *rootIdentitySet) known(root string) []os.FileInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]os.FileInfo(nil), s.seen[root]...)
}

// rememberRootIdentity records root's identity when it is protected, so a
// store renamed before the first check is still known. A failed Stat records
// nothing; later checks try again.
func rememberRootIdentity(root string) {
	if info, err := statForIdentity(root); err == nil {
		protectedRootIdentities.remember(root, info)
	}
}
