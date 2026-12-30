package tools

import (
	"path/filepath"
	"strings"
)

// ClosedInWideRoot reports whether real, which root holds, is closed because
// root is only there to widen where sessions may be opened: a root that holds
// another one of roots ("~" in "~/Documents,~"). Its ordinary folders are open;
// the root itself, its hidden folders (settings, keys, agent CLIs) and the
// system's own (Library, AppData) are not. A root alone is a boundary the person
// set as it is and closes nothing here. Paths are resolved ones.
func ClosedInWideRoot(roots []string, root, real string) bool {
	wide := false
	for _, r := range resolvedRoots(roots) {
		if !pathsEqual(r, root) && pathWithinRoot(root, r) {
			wide = true
			break
		}
	}
	if !wide {
		return false
	}
	if !pathWithinRoot(root, real) || pathsEqual(root, real) {
		return true
	}
	// By part, not filepath.Rel: the root may be written in another case.
	parts := func(p string) []string {
		return strings.FieldsFunc(filepath.Clean(p), func(r rune) bool { return r == filepath.Separator })
	}
	top := strings.ToLower(parts(real)[len(parts(root))])
	return strings.HasPrefix(top, ".") || top == "library" || top == "appdata"
}
