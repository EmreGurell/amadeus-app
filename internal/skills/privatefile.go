package skills

import (
	"fmt"
	"os"
	"path/filepath"
)

// testHookBeforePrivateRename, nil in production, runs in writePrivateFile
// after the content is written and synced, before the rename - the moment a
// test checks that no file wider than 0600 holds the secret.
var testHookBeforePrivateRename func(tmpPath string)

// writePrivateFile installs data at path as an owner-only (0600) file for
// content that can carry a resolved secret (an MCP env value, a bearer
// token). The content goes into a NEW temp file in path's directory -
// os.CreateTemp makes it O_EXCL with mode 0600, and the mode is set again
// before the first byte is written, so no reused or leftover file with a
// wider mode ever holds it - then Sync and Rename. The rename replaces path
// with that file, mode included, so an older world-readable path is gone.
// pattern is os.CreateTemp's (a "*" for the random part).
func writePrivateFile(path, pattern string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), pattern)
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmp := f.Name()
	installed := false
	defer func() {
		if !installed {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return fmt.Errorf("secure temp file: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if testHookBeforePrivateRename != nil {
		testHookBeforePrivateRename(tmp)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename into place: %w", err)
	}
	installed = true
	return nil
}
