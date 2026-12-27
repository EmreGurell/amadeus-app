package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
)

// ProjectIDs lists the chat projects that have a layer in the store, in
// order; anything else in the directory is left out.
func (s *Store) ProjectIDs() ([]int, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, "projects"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("memory: list projects: %w", err)
	}
	var ids []int
	for _, e := range entries {
		id, err := strconv.Atoi(e.Name())
		if err == nil && id > 0 && strconv.Itoa(id) == e.Name() && e.IsDir() {
			ids = append(ids, id)
		}
	}
	sort.Ints(ids)
	return ids, nil
}
