package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"amadeus/internal/winpath"
)

type pathGrant struct {
	root  string
	write bool
}
type pathCallKey struct{}
type pathCall struct {
	owner *Workdir
	id    string
}

// ConfigurePathAccess supplies the gateway's trusted boundary, never model input.
func (w *Workdir) ConfigurePathAccess(roots []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.allowedRoots = append([]string(nil), roots...)
}

// PathAccessTarget returns a single derived root only when a file call needs
// external access. Non-filesystem tools retain their existing approval policy.
func (w *Workdir) PathAccessTarget(call Call) (string, bool, error) {
	name := CanonicalToolName(call.Name)
	write := name == ToolWrite || name == ToolEdit
	switch name {
	case ToolRead, ToolReadMediaFile, ToolGlob, ToolGrep, ToolWrite, ToolEdit:
	default:
		return "", false, nil
	}
	var in struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(call.Input, &in) != nil || in.Path == "" {
		return "", write, nil
	}
	joined, err := w.join(in.Path)
	if err != nil {
		return "", write, err
	}
	if err := w.checkSecretPath(joined, joined); err != nil {
		return "", write, fmt.Errorf("%s: %w", in.Path, err)
	}
	real, err := ResolvePathForCreate(joined)
	if err != nil {
		return "", write, err
	}
	if err := w.checkSecretPath(joined, real); err != nil {
		return "", write, fmt.Errorf("%s: %w", in.Path, err)
	}
	if w.readablePath(joined, real) && !write {
		return "", write, nil
	}
	if w.contains(real) && aliasWithinRoot(w.root, joined) && write {
		return "", write, nil
	}
	// An alias originating inside an existing root cannot request a grant for
	// its destination; that would turn a symlink escape into an approval prompt.
	if w.hasAliasRoot(joined, write) && !w.allowedPath(joined, real, write) {
		return "", write, errors.New("symlink hedefi izin verilen kökün dışında")
	}
	return w.externalAccessTarget(joined, real, write)
}

func (w *Workdir) externalAccessTarget(joined, real string, write bool) (string, bool, error) {
	root, err := deriveAccessRoot(joined)
	if err != nil {
		return "", write, err
	}
	if !pathWithinRoot(root, real) {
		return "", write, errors.New("symlink hedefi istenen kökün dışında")
	}
	return root, write, w.validateAccessRoot(root)
}

func deriveAccessRoot(target string) (string, error) {
	dir := target
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		dir = filepath.Dir(dir)
	}
	return deriveFolderRoot(dir)
}

// deriveFolderRoot is deriveAccessRoot for anything in the folder dir.
func deriveFolderRoot(dir string) (string, error) {
	fallback := dir
	// Search existing ancestors for a repository, preserving the intended
	// parent as the fallback even when Write will create it.
	for {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("hedef klasör bulunamadı")
		}
		dir = parent
	}
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return resolveWorkdirRoot(dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return resolveAccessRoot(fallback)
}

func (w *Workdir) validateAccessRoot(root string) error {
	real, err := resolveAccessRoot(root)
	if err != nil {
		return err
	}
	if !pathsEqual(real, root) || rootsOverlap(w.root, real) {
		return errors.New("istenen kök çalışma diziniyle örtüşüyor veya değişmiş")
	}
	if err := w.checkRootOverlap(real); err != nil {
		return err
	}
	if err := w.checkAllowedRoot(real); err != nil {
		return err
	}
	return forbiddenAccessRoot(real)
}

func (w *Workdir) checkRootOverlap(real string) error {
	w.mu.RLock()
	defer w.mu.RUnlock()
	for existing := range w.grants {
		if existing != real && rootsOverlap(existing, real) {
			return errors.New("istenen kök verilmiş başka bir kökle örtüşüyor")
		}
	}
	for _, existing := range w.readOnlyRoots {
		if rootsOverlap(existing, real) {
			return errors.New("istenen kök mevcut salt okunur kökle örtüşüyor")
		}
	}
	return nil
}

func (w *Workdir) checkAllowedRoot(real string) error {
	w.mu.RLock()
	allowed := winpath.Roots(w.allowedRoots, real)
	w.mu.RUnlock()
	within := false
	for _, candidate := range allowed {
		resolved, err := resolveConfiguredRoot(candidate)
		if err == nil && !pathsEqual(real, resolved) && pathWithinRoot(resolved, real) && !ClosedInWideRoot(allowed, resolved, real) {
			within = true
		}
		if err == nil && pathsEqual(real, resolved) {
			return errors.New("izinli kök dizininin tamamına erişim verilemez")
		}
	}
	if !within {
		return errors.New("hedef izinli köklerin dışında")
	}
	return nil
}

func resolveConfiguredRoot(candidate string) (string, error) {
	if candidate == "~" || strings.HasPrefix(candidate, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		if candidate == "~" {
			candidate = home
		} else {
			candidate = filepath.Join(home, strings.TrimPrefix(candidate, "~/"))
		}
	}
	return resolveWorkdirRoot(candidate)
}

func forbiddenAccessRoot(root string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	home, err = ResolvePathForCreate(home)
	if err != nil {
		return err
	}
	if root == string(filepath.Separator) || pathsEqual(root, home) {
		return errors.New("bu köke erişim verilemez")
	}
	// The protected path table's access-root guards (protected_paths.go):
	// .ssh, .aws, .gnupg, .secrets, .amadeus/secrets and Library.
	for _, name := range rootGuardHomePaths() {
		forbidden, err := ResolvePathForCreate(filepath.Join(home, filepath.FromSlash(name)))
		if err != nil {
			return err
		}
		if rootsOverlap(root, forbidden) {
			return errors.New("istenen kök korunan bir yolu kapsıyor")
		}
	}
	return rejectSecretsScope(root)
}

func rejectSecretsScope(root string) error {
	for _, segment := range strings.Split(filepath.ToSlash(root), "/") {
		if strings.EqualFold(segment, ".secrets") {
			return errors.New(".secrets köküne erişim verilemez")
		}
	}
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return nil
	}
	return filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("kök güvenlik kontrolü başarısız: %w", err)
		}
		if strings.EqualFold(entry.Name(), ".secrets") {
			return errors.New("istenen kök .secrets yolunu kapsıyor")
		}
		return nil
	})
}

// GrantRoot revalidates even persisted approvals: an old signature cannot
// grant a root whose symlinks or security boundary have since changed.
func (w *Workdir) GrantRoot(root string, write bool) error {
	return w.grantPathRoot(root, write, "")
}
func (w *Workdir) GrantCallRoot(root string, write bool, id string) error {
	if id == "" {
		return errors.New("tek seferlik erişim için çağrı kimliği zorunlu")
	}
	return w.grantPathRoot(root, write, id)
}
func (w *Workdir) grantPathRoot(root string, write bool, id string) error {
	if err := w.validateAccessRoot(root); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for existing := range w.grants {
		if existing != root && rootsOverlap(existing, root) {
			return errors.New("istenen kök verilmiş başka bir kökle örtüşüyor")
		}
	}
	if id != "" {
		if w.calls == nil {
			w.calls = make(map[string]pathGrant)
		}
		w.calls[id] = pathGrant{root, write}
	} else {
		if w.grants == nil {
			w.grants = make(map[string]bool)
		}
		w.grants[root] = w.grants[root] || write
	}
	return nil
}

func (w *Workdir) CallContext(ctx context.Context, id string) (context.Context, func()) {
	return context.WithValue(ctx, pathCallKey{}, pathCall{w, id}), func() { w.mu.Lock(); delete(w.calls, id); w.mu.Unlock() }
}

// ForContext snapshots a call's one-time grant without making it readable by
// other calls sharing this Workdir. The original boundary stays authoritative.
func (w *Workdir) ForContext(ctx context.Context) *Workdir {
	call, ok := ctx.Value(pathCallKey{}).(pathCall)
	if !ok || call.owner != w {
		return w
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	grant, ok := w.calls[call.id]
	if !ok {
		return w
	}
	scoped := &Workdir{root: w.root, readOnlyRoots: w.readOnlyRoots, grants: make(map[string]bool), files: w.files,
		checkpoint: w.checkpoint, protectedRoots: w.protectedRoots, checkpointRoot: w.checkpointRoot,
		readOnlyOpenRoots: w.readOnlyOpenRoots, workdirOpenRoots: w.workdirOpenRoots, stateWriteRoots: w.stateWriteRoots}
	for root, write := range w.grants {
		scoped.grants[root] = write
	}
	scoped.grants[grant.root] = scoped.grants[grant.root] || grant.write
	return scoped
}

func (w *Workdir) readablePath(alias, real string) bool { return w.allowedPath(alias, real, false) }
func (w *Workdir) writablePath(alias, real string) bool { return w.allowedPath(alias, real, true) }
func (w *Workdir) allowedPath(alias, real string, write bool) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	candidates := []pathGrant{{w.root, true}}
	for _, root := range w.readOnlyRoots {
		candidates = append(candidates, pathGrant{root, false})
	}
	for root, rw := range w.grants {
		candidates = append(candidates, pathGrant{root, rw})
	}
	boundary, length := pathGrant{}, 0
	for _, candidate := range candidates {
		size := aliasRootLength(candidate.root, alias)
		if size > 0 && (length == 0 || size < length) {
			boundary, length = candidate, size
		}
	}
	return length > 0 && (!write || boundary.write) && pathWithinRoot(boundary.root, real)
}
func (w *Workdir) hasAliasRoot(alias string, write bool) bool {
	return w.allowedPath(alias, alias, write)
}

// System aliases such as /var -> /private/var are valid root spellings.
// Resolve an ancestor equal to the trusted root, rather than resolving the
// whole target and losing evidence of an escape below that root.
func aliasWithinRoot(root, alias string) bool { return aliasRootLength(root, alias) > 0 }
func aliasRootLength(root, alias string) int {
	if pathWithinRoot(root, alias) {
		return len(root)
	}
	for ancestor := alias; ; ancestor = filepath.Dir(ancestor) {
		if real, err := filepath.EvalSymlinks(ancestor); err == nil && pathsEqual(real, root) {
			return len(ancestor)
		}
		if filepath.Dir(ancestor) == ancestor {
			return 0
		}
	}
}

func resolveAccessRoot(root string) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	real, err := ResolvePathForCreate(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(real)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	if err == nil && !info.IsDir() {
		return "", errors.New("istenen kök klasör değil")
	}
	return real, nil
}
