package tools

import (
	"path/filepath"

	"amadeus/internal/harness/checkpoint"
)

// ConfigureCheckpoint gives this session's Write and Edit a checkpoint
// recorder (H2.5b): before a file is first written in a turn its old state is
// kept, so the turn can be undone (internal/harness/checkpoint). root is the
// checkpoint store's directory; it becomes a protected root that no file tool
// (Read, Write, Edit, Grep, Glob, Bash's workdir) can reach, even when the
// workdir or a granted root contains the harness state directory. rec may be
// nil (a session without an id keeps no records) while root still protects
// the store. Gateway-side configuration, never model input.
func (w *Workdir) ConfigureCheckpoint(root string, rec *checkpoint.Recorder) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.checkpoint = rec
	// Only the previous checkpoint root is replaced; other protected roots
	// (ProtectRoot) stay.
	roots := make([]string, 0, len(w.protectedRoots)+1)
	for _, r := range w.protectedRoots {
		if r != w.checkpointRoot {
			roots = append(roots, r)
		}
	}
	w.checkpointRoot = ""
	if root != "" {
		w.checkpointRoot = resolvedRoot(root)
		rememberRootIdentity(w.checkpointRoot)
		roots = appendRoot(roots, w.checkpointRoot)
	}
	w.protectedRoots = roots
}

// ProtectRoot puts root out of every file tool's reach, the way
// ConfigureCheckpoint protects the checkpoint store: another harness state
// directory the workdir may contain (the media store, H2.9a-2). Empty is a
// no-op. Gateway-side configuration, never model input.
func (w *Workdir) ProtectRoot(root string) {
	if root == "" {
		return
	}
	resolved := resolvedRoot(root)
	// Its identity from the start: a store renamed before the first check is
	// still the store (fsIdentity.withinByIdentity).
	rememberRootIdentity(resolved)
	w.mu.Lock()
	defer w.mu.Unlock()
	// A fresh slice: a ForContext copy may share the old one.
	w.protectedRoots = appendRoot(append([]string(nil), w.protectedRoots...), resolved)
}

// ProtectRootExceptReadOnlyRoots is ProtectRoot for a store whose own
// gateway-configured read-only roots (NewWorkdirWithReadOnlyRoots) stay
// readable: the chat attachment store, where a turn is handed the directories
// of its own attachments and nothing else. A read-only root opens only what
// lies inside it, and only when it lies strictly inside root: one equal to or
// containing the store opens nothing of it. Writes stay refused (read-only
// roots are never writable). Empty is a no-op. Gateway-side configuration,
// never model input.
func (w *Workdir) ProtectRootExceptReadOnlyRoots(root string) {
	if root == "" {
		return
	}
	w.ProtectRoot(root)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.readOnlyOpenRoots = appendRoot(append([]string(nil), w.readOnlyOpenRoots...), resolvedRoot(root))
}

// ProtectRootExceptWorkdirIn is ProtectRoot for a store that holds the
// folders the gateway makes as sessions' workdirs (the chat records'
// directory, whose scratch folders are chats' workdirs, H3.6e): the store is
// out of every file tool's reach, but for this Workdir's own root, and only
// when that root lies strictly inside scratch (a directory in root). The
// opening is the workdir's exact root and what lies in it - by name or its
// identity now - checked on every call (workdirOpensStore): the rest of the
// store (its records, other sessions' scratch folders) stays closed, and no
// external access grant opens it. A workdir equal to or holding scratch, or
// elsewhere in root, opens nothing. Empty root is a no-op; empty scratch
// protects root whole. Gateway-side configuration, never model input.
func (w *Workdir) ProtectRootExceptWorkdirIn(root, scratch string) {
	if root == "" {
		return
	}
	w.ProtectRoot(root)
	if scratch == "" {
		return
	}
	opening := workdirOpening{store: resolvedRoot(root), scratch: resolvedRoot(scratch)}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, o := range w.workdirOpenRoots {
		if o == opening {
			return
		}
	}
	w.workdirOpenRoots = append(append([]workdirOpening(nil), w.workdirOpenRoots...), opening)
}

// ProtectStateRootForWrites closes root - the harness's own state directory
// as a whole (H5.1e) - to every write: Write and Edit refuse it
// (ResolveForCreate), and the approval gate refuses a Bash write there
// (ProtectedStatePath). Reading is unchanged: the stores in it that must not
// be read are protected whole on their own (ProtectRoot and friends). The
// one opening is this Workdir's own root when it lies strictly inside
// scratch (a chat's scratch folder, the way ProtectRootExceptWorkdirIn opens
// the chat records): that folder works as any folder. Empty root is a no-op;
// empty scratch opens nothing. Gateway-side configuration, never model input.
func (w *Workdir) ProtectStateRootForWrites(root, scratch string) {
	if root == "" {
		return
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	opening := workdirOpening{store: resolvedRoot(root)}
	if scratch != "" {
		if abs, err := filepath.Abs(scratch); err == nil {
			scratch = abs
		}
		opening.scratch = resolvedRoot(scratch)
	}
	rememberRootIdentity(opening.store)
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, o := range w.stateWriteRoots {
		if o == opening {
			return
		}
	}
	w.stateWriteRoots = append(append([]workdirOpening(nil), w.stateWriteRoots...), opening)
}

// stateWritePath reports whether any of paths lies in a state root closed to
// writes (ProtectStateRootForWrites), by name or identity, and is not in the
// Workdir's own root opened by it.
func (w *Workdir) stateWritePath(paths ...string) bool {
	w.mu.RLock()
	roots := w.stateWriteRoots
	w.mu.RUnlock()
	if len(roots) == 0 {
		return false
	}
	ids := fsIdentity{}
	for _, path := range paths {
		for _, o := range roots {
			if !ids.within(o.store, path) {
				continue
			}
			if o.scratch != "" && workdirOpensStore(ids, o, w.root) && (pathWithinRoot(w.root, path) || ids.withinCurrentIdentity(w.root, path)) {
				continue
			}
			return true
		}
	}
	return false
}

// workdirOpening is one ProtectRootExceptWorkdirIn: the protected store and
// the directory in it whose folders may be a Workdir's own root.
type workdirOpening struct {
	store, scratch string
}

// resolvedRoot is root with symlinks resolved when it exists, cleaned:
// protectedPath compares against both the path as given and its resolved
// form.
func resolvedRoot(root string) string {
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	return filepath.Clean(root)
}

func appendRoot(roots []string, root string) []string {
	for _, r := range roots {
		if r == root {
			return roots
		}
	}
	return append(roots, root)
}

// Checkpoint returns the session's recorder (nil when checkpoints are off).
func (w *Workdir) Checkpoint() *checkpoint.Recorder {
	if w == nil {
		return nil
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.checkpoint
}
