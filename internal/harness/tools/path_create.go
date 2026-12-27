package tools

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// ResolvePathForCreate resolves the deepest existing ancestor of a possibly
// new path. Callers still have to check the returned path against their roots.
func ResolvePathForCreate(path string) (string, error) {
	var missing []string
	for {
		real, err := filepath.EvalSymlinks(path)
		if err == nil {
			return appendMissingPath(real, missing)
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		// A dangling symlink exists: climbing past it would erase its target.
		if _, statErr := os.Lstat(path); !os.IsNotExist(statErr) {
			return "", err
		}
		parent, leaf := unresolvedParent(path)
		if parent == path || leaf == "." || leaf == ".." {
			return "", err
		}
		missing = append(missing, leaf)
		path = parent
	}
}

func appendMissingPath(real string, missing []string) (string, error) {
	if len(missing) > 0 {
		info, err := os.Stat(real)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", errors.New("tools: path ancestor is not a directory")
		}
	}
	for index := len(missing) - 1; index >= 0; index-- {
		real = filepath.Join(real, missing[index])
	}
	return real, nil
}

func unresolvedParent(path string) (string, string) {
	// filepath.Dir cleans link/.. before resolving the link, changing where
	// the real shell would write. Preserve those components during the walk.
	path = strings.TrimRight(path, string(filepath.Separator))
	index := strings.LastIndexByte(path, byte(filepath.Separator))
	if index < 0 {
		return ".", path
	}
	parent := path[:index]
	if parent == "" {
		parent = string(filepath.Separator)
	}
	return parent, path[index+1:]
}
