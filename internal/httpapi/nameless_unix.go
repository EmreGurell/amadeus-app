//go:build !windows

package httpapi

import "os"

// namelessFile is an open file in dir that nothing can find by a name.
func namelessFile(dir string) (*os.File, error) {
	file, err := os.CreateTemp(dir, sentSnapshotPrefix+"*")
	if err != nil {
		return nil, err
	}
	if err := os.Remove(file.Name()); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}
