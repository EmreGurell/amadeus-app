// Package vaultread reads and searches markdown notes (with YAML frontmatter)
// out of a vaultsync clone. excludedPaths is the second of two defense
// layers against kasa (sensitive) content reaching the gateway - the first
// is the vault repo's own .gitignore, which keeps kasa folders out of the
// synced clone entirely. See SCOPE.md / Amadeus#2.
package vaultread

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/text/unicode/norm"
	"gopkg.in/yaml.v3"
)

// ErrExcluded is returned by Get when relPath falls under an excluded path -
// distinct from "not found" so callers never confuse the two.
var ErrExcluded = errors.New("vaultread: path is excluded")

// ErrInvalidPath marks malformed or non-note relative paths.
var ErrInvalidPath = errors.New("vaultread: invalid relative path")

// ErrOutsideRoot marks a path or symlink that leaves its permitted vault root.
var ErrOutsideRoot = errors.New("vaultread: path leaves vault root")

// Note is one markdown file's frontmatter + body.
type Note struct {
	Path        string         // relative to the vault clone root
	Frontmatter map[string]any // nil if the file had no frontmatter block
	Body        string
}

// Reader reads notes from a vaultsync clone at ClonePath.
type Reader struct {
	ClonePath     string
	ExcludedPaths []string
}

// New returns a Reader. excludedPaths entries are path prefixes (e.g.
// "Finances/") checked against each note's path relative to ClonePath.
func New(clonePath string, excludedPaths []string) *Reader {
	return &Reader{ClonePath: clonePath, ExcludedPaths: excludedPaths}
}

// SameName folds what one file name may be written as: a disk that ignores case
// and Unicode form (macOS) opens "private/" and "Private/" as one folder.
func SameName(value string) string { return strings.ToLower(norm.NFD.String(value)) }

// Excludes says whether relPath is under an excluded prefix.
func (r *Reader) Excludes(relPath string) bool { return r.isExcluded(relPath) }

func (r *Reader) isExcluded(relPath string) bool {
	relPath = SameName(path.Clean(filepath.ToSlash(relPath)))
	if relPath == "." {
		return false
	}
	for _, prefix := range r.ExcludedPaths {
		prefix = SameName(path.Clean(filepath.ToSlash(strings.TrimSpace(prefix))))
		if prefix == "." || prefix == "" {
			continue
		}
		if relPath == prefix || strings.HasPrefix(relPath, prefix+"/") {
			return true
		}
	}
	return false
}

// Get reads one note by its path relative to the vault clone root.
func (r *Reader) Get(relPath string) (*Note, error) {
	aliasPath, fullPath, canonicalPath, err := r.resolveExisting(relPath, false)
	if err != nil {
		return nil, err
	}
	if r.isExcluded(aliasPath) || r.isExcluded(canonicalPath) {
		return nil, ErrExcluded
	}
	if hiddenPath(aliasPath) || hiddenPath(canonicalPath) {
		return nil, ErrExcluded
	}
	data, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, fmt.Errorf("vaultread: read %s: %w", relPath, err)
	}
	return parseNote(aliasPath, data), nil
}

// Search walks every non-excluded .md file under ClonePath and returns those
// whose path, frontmatter, or body contains query (case-insensitive). V1 is a
// plain substring search - no semantic ranking.
func (r *Reader) Search(query string) ([]Note, error) {
	query = strings.ToLower(query)
	var results []Note

	err := filepath.WalkDir(r.ClonePath, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(r.ClonePath, path)
		if relErr != nil {
			return relErr
		}
		if d.IsDir() {
			if d.Name() == ".git" || r.isExcluded(rel+"/") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".md") || r.isExcluded(rel) {
			return nil
		}

		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		note := parseNote(rel, data)
		if matches(note, query) {
			results = append(results, *note)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("vaultread: search: %w", err)
	}
	return results, nil
}

func matches(n *Note, lowerQuery string) bool {
	if strings.Contains(strings.ToLower(n.Path), lowerQuery) {
		return true
	}
	if strings.Contains(strings.ToLower(n.Body), lowerQuery) {
		return true
	}
	for k, v := range n.Frontmatter {
		if strings.Contains(strings.ToLower(k), lowerQuery) {
			return true
		}
		if strings.Contains(strings.ToLower(fmt.Sprint(v)), lowerQuery) {
			return true
		}
	}
	return false
}

const frontmatterDelim = "---"

// parseNote splits a leading "---\n...\n---" YAML block from the rest of the
// file. A missing or malformed frontmatter block just yields nil
// Frontmatter - the whole file becomes Body instead of erroring, since not
// every markdown file in a vault is guaranteed to have one.
func parseNote(relPath string, data []byte) *Note {
	content := string(data)
	lines := strings.Split(content, "\n")

	if len(lines) == 0 || strings.TrimSpace(lines[0]) != frontmatterDelim {
		return &Note{Path: relPath, Body: content}
	}

	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == frontmatterDelim {
			end = i
			break
		}
	}
	if end == -1 {
		return &Note{Path: relPath, Body: content}
	}

	fmBlock := strings.Join(lines[1:end], "\n")
	body := strings.Join(lines[end+1:], "\n")

	var fm map[string]any
	if err := yaml.Unmarshal([]byte(fmBlock), &fm); err != nil {
		return &Note{Path: relPath, Body: content}
	}

	return &Note{Path: relPath, Frontmatter: fm, Body: strings.TrimPrefix(body, "\n")}
}
