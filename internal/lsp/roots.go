package lsp

import (
	"os"
	"path/filepath"
	"strings"
)

// FindRoot is the project root for a file: the nearest directory upwards with
// go.work or go.mod (Go), or tsconfig.json / jsconfig.json, else package.json
// (TypeScript and JavaScript). The walk never leaves the working directory
// (ceiling: the root that holds the file, extra roots included) and stops at a .git entry, so a worktree never reaches the main
// repository. With nothing found the root is the ceiling.
func FindRoot(lang Lang, file, ceiling string) string {
	file, ceiling = filepath.Clean(file), filepath.Clean(ceiling)
	dir := filepath.Dir(file)
	if !within(ceiling, dir) {
		// Not under the ceiling at all (the caller named no root for it): its own folder.
		return dir
	}
	var passes [][]string
	switch lang {
	case LangGo:
		passes = [][]string{{"go.work", "go.mod"}}
	default:
		passes = [][]string{{"tsconfig.json", "jsconfig.json"}, {"package.json"}}
	}
	for _, names := range passes {
		for d := dir; ; d = filepath.Dir(d) {
			for _, n := range names {
				if st, err := os.Stat(filepath.Join(d, n)); err == nil && st.Mode().IsRegular() {
					return d
				}
			}
			if d == ceiling || hasGit(d) || filepath.Dir(d) == d {
				break
			}
		}
	}
	return ceiling
}

func hasGit(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

// within reports whether path is root or lies under it.
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
