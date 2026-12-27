package lsp

import (
	"io/fs"
	"path/filepath"
	"strings"
)

// maxWatchFiles bounds the Go file scan of one project.
const maxWatchFiles = 20000

type fileStat struct {
	mtime int64
	size  int64
}

// watchChange is one entry of workspace/didChangeWatchedFiles (type 1 created,
// 2 changed, 3 deleted).
type watchChange struct {
	URI  string `json:"uri"`
	Type int    `json:"type"`
}

func watchedName(name string) bool {
	switch name {
	case "go.mod", "go.sum", "go.work":
		return true
	}
	return strings.HasSuffix(name, ".go")
}

// scanGo lists the .go, go.mod, go.sum and go.work files under root with their
// modification time and size. Hidden directories, node_modules and vendor are
// skipped; the scan stops at maxWatchFiles (truncated).
func scanGo(root string) (files map[string]fileStat, truncated bool) {
	files = map[string]fileStat{}
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor") {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !watchedName(name) {
			return nil
		}
		if len(files) >= maxWatchFiles {
			truncated = true
			return fs.SkipAll
		}
		if info, err := d.Info(); err == nil {
			files[path] = fileStat{mtime: info.ModTime().UnixNano(), size: info.Size()}
		}
		return nil
	})
	return files, truncated
}

// diffScan is what changed from old to now.
func diffScan(old, now map[string]fileStat) []watchChange {
	var out []watchChange
	for p, st := range now {
		prev, ok := old[p]
		switch {
		case !ok:
			out = append(out, watchChange{URI: fileURI(p), Type: 1})
		case prev != st:
			out = append(out, watchChange{URI: fileURI(p), Type: 2})
		}
	}
	for p := range old {
		if _, ok := now[p]; !ok {
			out = append(out, watchChange{URI: fileURI(p), Type: 3})
		}
	}
	return out
}
