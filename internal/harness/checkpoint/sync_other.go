//go:build !darwin

package checkpoint

import "os"

// syncData is File.Sync where that is a plain fsync (see syncKind).
func syncData(f *os.File) error { return f.Sync() }
