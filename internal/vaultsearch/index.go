package vaultsearch

import (
	"encoding/gob"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
)

const indexFile = "vault-index.gob"

type chunk struct {
	Text string
	Vec  []float32 // unit length, so a dot product is the cosine
}

type noteIndex struct {
	Hash   string
	Title  string
	Chunks []chunk
}

// index holds the vectors of one embedding model. Another model, another index.
type index struct {
	ModelKey string
	Dim      int
	Notes    map[string]*noteIndex
}

func newIndex(modelKey string) *index {
	return &index{ModelKey: modelKey, Notes: map[string]*noteIndex{}}
}

// loadIndex reads the saved index when it was built by modelKey; otherwise it
// starts empty and the old file is left for the next save to replace.
func loadIndex(dir, modelKey string) *index {
	if dir == "" {
		return newIndex(modelKey)
	}
	file, err := os.Open(filepath.Join(dir, indexFile))
	if err != nil {
		return newIndex(modelKey)
	}
	defer file.Close()
	var saved index
	if gob.NewDecoder(file).Decode(&saved) != nil || saved.ModelKey != modelKey || saved.Notes == nil {
		return newIndex(modelKey)
	}
	return &saved
}

// save writes the index through a temporary file so a crash leaves the old one.
func (x *index) save(dir string) error {
	if dir == "" {
		return nil // persistence is off: the index lives in memory only
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, ".vault-index-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return err
	}
	if err := gob.NewEncoder(temp).Encode(x); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(tempName, filepath.Join(dir, indexFile))
}

// removeIndexFile forgets the saved vectors (the model is gone or not local).
func removeIndexFile(dir string) {
	if dir == "" {
		return
	}
	if err := os.Remove(filepath.Join(dir, indexFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = err // a leftover file is only read again for the same model key
	}
}

func unit(vector []float64) ([]float32, bool) {
	var sum float64
	for _, value := range vector {
		sum += value * value
	}
	if sum == 0 || math.IsNaN(sum) || math.IsInf(sum, 0) {
		return nil, false
	}
	norm := math.Sqrt(sum)
	out := make([]float32, len(vector))
	for i, value := range vector {
		out[i] = float32(value / norm)
	}
	return out, true
}

func dot(a, b []float32) float32 {
	var sum float32
	for i := range a {
		sum += a[i] * b[i]
	}
	return sum
}

// unsafeIndexDir says why dir must not hold the index, or "" when it may. The
// saved index carries the text of notes, so it must never sit where a git
// commit or a vault sync could pick it up: inside the vault clone, or inside any
// git working tree (a gateway run from a repository checkout with a relative
// -vault-index path lands there).
func unsafeIndexDir(dir, vaultRoot string) string {
	resolved := resolveExisting(dir)
	if resolved == "" {
		return "the index directory path is invalid"
	}
	if root := resolveExisting(vaultRoot); root != "" && within(resolved, root) {
		return "the index directory is inside the vault clone"
	}
	for current := resolved; ; current = filepath.Dir(current) {
		if _, err := os.Lstat(filepath.Join(current, ".git")); err == nil {
			return "the index directory is inside a git working tree"
		}
		if parent := filepath.Dir(current); parent == current {
			return ""
		}
	}
}

// resolveExisting is the absolute path of p with symlinks resolved as far as p
// exists; the part that does not exist yet is appended unresolved.
func resolveExisting(p string) string {
	if strings.TrimSpace(p) == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return ""
	}
	existing, rest := abs, ""
	for {
		if resolved, err := filepath.EvalSymlinks(existing); err == nil {
			return filepath.Join(resolved, rest)
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return abs
		}
		rest = filepath.Join(filepath.Base(existing), rest)
		existing = parent
	}
}

func within(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
