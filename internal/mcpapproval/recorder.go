package mcpapproval

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// FileRecorder appends every AuditEvent as JSONL to one file - the same
// append-only convention approval.Gate's own audit and internal/receipt
// already use.
//
// Unlike Gate.record (which deliberately swallows write failures - losing
// one decision line must never block an already-approved call), a write
// failure here is returned to the caller: AuditedCall's contract is that a
// begin-audit failure blocks forwarding entirely (design doc 5.3), which
// only works if this type reports the failure instead of hiding it.
type FileRecorder struct {
	path string
}

// NewFileRecorder returns a FileRecorder writing to path. The file (and
// any missing parent directories) is created on the first Record call, not
// here - constructing one that is never used should not touch the
// filesystem.
func NewFileRecorder(path string) *FileRecorder {
	return &FileRecorder{path: path}
}

// Record appends one line. Returns an error on any I/O or marshal failure
// - never partially written, never silently dropped.
func (r *FileRecorder) Record(e AuditEvent) error {
	if r.path == "" {
		return fmt.Errorf("mcpapproval: FileRecorder has no path configured")
	}
	if err := os.MkdirAll(filepath.Dir(r.path), 0o755); err != nil {
		return fmt.Errorf("mcpapproval: create audit dir: %w", err)
	}
	f, err := os.OpenFile(r.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("mcpapproval: open audit file: %w", err)
	}
	defer f.Close()

	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("mcpapproval: marshal audit event: %w", err)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("mcpapproval: write audit event: %w", err)
	}
	return nil
}
