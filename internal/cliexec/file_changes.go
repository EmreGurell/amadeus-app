package cliexec

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"amadeus/internal/harness/filechange"
)

type fileSnapshot struct {
	absPath string
	relPath string
	content string
	exists  bool
}

func readFileForDiff(path string) ([]byte, error) {
	return filechange.ReadBounded(path)
}

func snapshotFiles(workDir string, paths []string) map[string]fileSnapshot {
	root, err := filepath.Abs(workDir)
	if err != nil || strings.TrimSpace(workDir) == "" {
		return nil
	}
	root = filepath.Clean(root)
	snapshots := make(map[string]fileSnapshot, len(paths))
	for _, path := range paths {
		if strings.TrimSpace(path) == "" {
			continue
		}
		absPath := path
		if !filepath.IsAbs(absPath) {
			absPath = filepath.Join(root, absPath)
		}
		absPath = filepath.Clean(absPath)
		relPath, err := filepath.Rel(root, absPath)
		if err != nil || relPath == "." || relPath == ".." || strings.HasPrefix(relPath, ".."+string(filepath.Separator)) || filepath.IsAbs(relPath) {
			continue
		}
		snapshot := fileSnapshot{absPath: absPath, relPath: filepath.ToSlash(relPath)}
		if content, err := readFileForDiff(absPath); err == nil {
			snapshot.content = string(content)
			snapshot.exists = true
		} else if !os.IsNotExist(err) {
			continue
		}
		snapshots[absPath] = snapshot
	}
	return snapshots
}

func measureFileSnapshots(before map[string]fileSnapshot) []filechange.Change {
	if len(before) == 0 {
		return nil
	}
	changes := make([]filechange.Change, 0, len(before))
	for _, snapshot := range before {
		after, err := readFileForDiff(snapshot.absPath)
		if err != nil && !os.IsNotExist(err) {
			continue
		}
		afterContent := string(after)
		afterExists := err == nil
		if !snapshot.exists && !afterExists {
			continue
		}
		change, ok := filechange.Measure(snapshot.relPath, snapshot.content, afterContent)
		if ok && (change.Insertions > 0 || change.Deletions > 0) {
			changes = append(changes, change)
		}
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Path < changes[j].Path })
	return changes
}
