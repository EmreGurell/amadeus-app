package tools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"amadeus/internal/harness/checkpoint"
)

// ErrOutsideWorkdir is returned by Workdir's resolvers when a path escapes the
// session root. Callers turn it into a ClassOutsideWorkdir Result rather than
// propagating it - see the package doc's "never a Go error" rule.
var ErrOutsideWorkdir = errors.New("tools: path escapes workdir")

// Workdir is the filesystem boundary for one harness session. Every file tool
// resolves through it; nothing reaches os.Open without passing here first.
//
// The containment check runs AFTER symlink resolution, which is the whole
// point of this type. Checking a cleaned-but-unresolved path is the classic
// mistake: `notes -> /etc` passes a textual prefix check and then reads
// /etc/passwd. Both resolvers below therefore call filepath.EvalSymlinks and
// compare real paths.
//
// The root itself is resolved once at construction, because the root is very
// often a symlink in practice - on macOS /tmp is a link to /private/tmp, so a
// workdir created under t.TempDir() would fail every containment check if we
// compared a resolved target against an unresolved root.
type Workdir struct {
	mu            sync.RWMutex
	grants        map[string]bool
	calls         map[string]pathGrant
	allowedRoots  []string
	root          string   // absolute, symlink-resolved
	readOnlyRoots []string // trusted preconfigured read roots

	// spill is where full tool output goes (spill.go).
	spill SpillTarget
	// jobs is the session's background job manager (jobs.go).
	jobs JobScope
	// unsandbox is how Bash asks the person to run one command outside the
	// cage (H5.2e); nil where nobody can answer.
	unsandbox *UnsandboxHost
	// cageFails remembers the commands that failed inside the cage, the only
	// ones that may be asked for outside it (cageFailures).
	cageFails *CageFailLog
	// files is the session's read record for read-before-edit (filestate.go).
	files FileScope
	// checkpoint records what Write and Edit overwrite (checkpoint.go).
	checkpoint *checkpoint.Recorder
	// protectedRoots are directories no file tool may reach, even inside the
	// workdir or a granted root: the checkpoint store and the media store
	// (checkpoint.go). checkpointRoot is the one ConfigureCheckpoint set.
	protectedRoots []string
	checkpointRoot string
	// readOnlyOpenRoots are the protected roots a read-only root inside them
	// still opens (ProtectRootExceptReadOnlyRoots): the chat attachment
	// store, whose turn hands the model its own attachments' directories.
	readOnlyOpenRoots []string
	// workdirOpenRoots are the protected roots this Workdir's own root
	// still opens when it lies in their scratch directory
	// (ProtectRootExceptWorkdirIn): the chat records' directory, whose
	// scratch folders are chats' workdirs.
	workdirOpenRoots []workdirOpening
	// stateWriteRoots are directories closed to every write but open to
	// reads (ProtectStateRootForWrites): the harness state directory as a
	// whole, each with the scratch directory whose folder may be this
	// Workdir's own root.
	stateWriteRoots []workdirOpening
	// worker is set for an isolated worker: its cage is its own worktree, not
	// allowedRoots (ConfigureWorkerWorktree).
	worker *WorkerWorktreeRoots
}

// NewWorkdir resolves root and returns a Workdir rooted at it. root must exist
// and be a directory - a harness session cannot start against a path the user
// mistyped, and failing here is much clearer than failing on the first tool call.
func NewWorkdir(root string) (*Workdir, error) {
	return NewWorkdirWithReadOnlyRoots(root, nil)
}

// NewWorkdirWithReadOnlyRoots adds trusted external directories to read
// resolution. These roots remain read-only even when runtime access is granted.
func NewWorkdirWithReadOnlyRoots(root string, readOnlyRoots []string) (*Workdir, error) {
	realRoot, err := resolveWorkdirRoot(root)
	if err != nil {
		return nil, err
	}
	wd := &Workdir{root: realRoot}
	seen := map[string]struct{}{realRoot: {}}
	for _, readOnlyRoot := range readOnlyRoots {
		real, err := resolveWorkdirRoot(readOnlyRoot)
		if err != nil {
			return nil, err
		}
		if _, exists := seen[real]; exists {
			continue
		}
		if rootsOverlap(realRoot, real) {
			return nil, fmt.Errorf("tools: read-only root %q overlaps the workdir", readOnlyRoot)
		}
		for _, existing := range wd.readOnlyRoots {
			if rootsOverlap(existing, real) {
				return nil, fmt.Errorf("tools: read-only root %q overlaps another read-only root", readOnlyRoot)
			}
		}
		seen[real] = struct{}{}
		wd.readOnlyRoots = append(wd.readOnlyRoots, real)
	}
	return wd, nil
}

func resolveWorkdirRoot(root string) (string, error) {
	if root == "" {
		return "", errors.New("tools: workdir root is required")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("tools: workdir %q: %w", root, err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("tools: workdir %q: %w", root, err)
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", fmt.Errorf("tools: workdir %q: %w", root, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("tools: workdir %q is not a directory", root)
	}
	return real, nil
}

// Root returns the resolved absolute root.
func (w *Workdir) Root() string { return w.root }

// Resolve maps a model-supplied path to an absolute path inside the workdir
// or one of its permitted roots. Relative paths are joined onto the primary
// root; absolute paths may refer to any configured read root.
//
// Returns ErrOutsideWorkdir when the resolved target escapes, or an
// os.IsNotExist error when it does not exist.
func (w *Workdir) Resolve(path string) (string, error) {
	joined, err := w.join(path)
	if err != nil {
		return "", err
	}
	if err := w.checkSecretPath(joined, joined); err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(joined)
	if err != nil {
		// Preserve os.IsNotExist so callers can map it to ClassNotFound
		// rather than reporting a containment failure for a typo.
		return "", err
	}
	if err := w.checkSecretPath(joined, real); err != nil {
		return "", err
	}
	if !w.readablePath(joined, real) {
		return "", ErrOutsideWorkdir
	}
	return real, nil
}

// ResolveForCreate maps a path in the workdir or a granted write root for
// writing a file that may not exist yet.
//
// EvalSymlinks cannot resolve anything that is missing, and Write creates
// intermediate directories, so several trailing segments may be absent at once
// ("a/b/c.txt" where neither a nor b exists). The shared resolver climbs
// to the DEEPEST EXISTING ancestor, resolves and contains-checks that, then
// re-appends the missing segments.
//
// Security still holds: only the existing part of the path can carry a
// symlink, and that part is the part being resolved. Segments that do not
// exist yet cannot point anywhere, and MkdirAll will create them as real
// directories under an already-verified parent. This closes the
// write-through-symlink hole - `link -> /etc` plus a write to `link/passwd`
// resolves to /etc and is rejected here.
//
// When the target already exists it is resolved directly, so overwriting a
// symlink that points outside the workdir is rejected too.
func (w *Workdir) ResolveForCreate(path string) (string, error) {
	joined, err := w.join(path)
	if err != nil {
		return "", err
	}
	if err := w.checkSecretPath(joined, joined); err != nil {
		return "", err
	}
	real, err := ResolvePathForCreate(joined)
	if err != nil {
		return "", err
	}
	if err := w.checkSecretPath(joined, real); err != nil {
		return "", err
	}
	if w.stateWritePath(joined, real) {
		return "", ErrProtectedPath
	}
	if !w.writablePath(joined, real) {
		return "", ErrOutsideWorkdir
	}
	return real, nil
}

// join cleans path and anchors it to the root. This is a pre-filter only -
// it stops the obvious `../../etc/passwd` before touching the filesystem, but
// the real guarantee comes from the symlink-resolved check in contains.
func (w *Workdir) join(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("tools: path is required")
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}
	return filepath.Join(w.root, filepath.Clean(path)), nil
}

// contains checks the canonical target against the workdir boundary.
func (w *Workdir) contains(real string) bool {
	return pathWithinRoot(w.root, real)
}

func pathsEqual(first, second string) bool {
	return pathNamesEqual(first, second, runtime.GOOS == "darwin" || runtime.GOOS == "windows")
}

func pathNamesEqual(first, second string, fold bool) bool {
	if fold {
		return strings.EqualFold(first, second)
	}
	return first == second
}

func pathWithinRoot(root, real string) bool {
	return pathWithinRootCase(root, real, runtime.GOOS == "darwin" || runtime.GOOS == "windows")
}

func pathWithinRootCase(root, real string, fold bool) bool {
	rootParts := strings.Split(filepath.Clean(root), string(filepath.Separator))
	realParts := strings.Split(filepath.Clean(real), string(filepath.Separator))
	if len(rootParts) > len(realParts) {
		return false
	}
	for i, part := range rootParts {
		// The filesystem root is the empty leading component on Unix.
		if i == len(rootParts)-1 && part == "" {
			continue
		}
		if !pathNamesEqual(part, realParts[i], fold) {
			return false
		}
	}
	return true
}

// rootOf is the root that holds real: the primary root, else the deepest
// granted or read-only extra root; "" when none does.
func (w *Workdir) rootOf(real string) string {
	if w.contains(real) {
		return w.root
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	best := ""
	consider := func(root string) {
		if pathWithinRoot(root, real) && len(root) > len(best) {
			best = root
		}
	}
	for root := range w.grants {
		consider(root)
	}
	for _, root := range w.readOnlyRoots {
		consider(root)
	}
	return best
}

func (w *Workdir) containsReadable(real string) bool {
	if w.contains(real) {
		return true
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	for root := range w.grants {
		if pathWithinRoot(root, real) {
			return true
		}
	}
	for _, root := range w.readOnlyRoots {
		if pathWithinRoot(root, real) {
			return true
		}
	}
	return false
}

func rootsOverlap(first, second string) bool {
	return pathWithinRoot(first, second) || pathWithinRoot(second, first)
}

// Rel renders primary-root paths relative to the workdir and extra-root paths
// as absolute paths so they remain usable by another read tool call.
func (w *Workdir) Rel(abs string) string {
	if !w.contains(abs) && w.containsReadable(abs) {
		return abs
	}
	rel, err := filepath.Rel(w.root, abs)
	if err != nil {
		return abs
	}
	return rel
}
