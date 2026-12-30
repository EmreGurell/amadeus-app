package httpapi

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"amadeus/internal/harness/tools"
	"amadeus/internal/winpath"
)

var (
	errWorkdirNotDirectory = errors.New("workdir does not exist or is not a directory")
	errWorkdirOutsideRoots = errors.New("workdir is outside allowed roots")
)

func validateWorkdir(workDir string, allowedRoots []string) (string, error) {
	invalidWorkdirErr := errWorkdirNotDirectory
	if len(allowedRoots) > 0 {
		invalidWorkdirErr = errWorkdirOutsideRoots
	}

	abs, err := filepath.Abs(expandHome(workDir))
	if err != nil {
		return "", invalidWorkdirErr
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", invalidWorkdirErr
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", invalidWorkdirErr
	}
	if len(allowedRoots) == 0 {
		return resolved, nil
	}

	allowedRoots = winpath.Roots(allowedRoots, resolved)
	for _, root := range allowedRoots {
		rootAbs, err := filepath.Abs(expandHome(root))
		if err != nil {
			continue
		}
		rootResolved, err := filepath.EvalSymlinks(rootAbs)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(rootResolved, resolved)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) &&
			!tools.ClosedInWideRoot(allowedRoots, rootResolved, resolved) {
			return resolved, nil
		}
	}

	return "", errWorkdirOutsideRoots
}

// WorkdirValidator is validateWorkdir with the allowed roots bound, for the
// parts of the gateway that approve a directory they made themselves (a worker's
// worktree, H6.2a).
func WorkdirValidator(allowedRoots []string) func(string) (string, error) {
	return func(workDir string) (string, error) {
		return validateWorkdir(workDir, allowedRoots)
	}
}
