package cliexec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"amadeus/internal/harness/filechange"
)

func marshalFixture(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestClaudeStreamParserMeasuresWriteToolChangeWithinWorkDir(t *testing.T) {
	workDir := t.TempDir()
	path := filepath.Join(workDir, "notes.txt")
	if err := os.WriteFile(path, []byte("old line\nkeep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	parser := NewClaudeStreamParser(workDir)
	started := marshalFixture(t, map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_use", "id": "write-1", "name": "Write", "input": map[string]any{"file_path": path, "content": "new line\nkeep\n"}},
	}}})
	if events := parser.Parse(started); len(events) != 1 || events[0].Type != "tool_use" {
		t.Fatalf("tool use events = %+v", events)
	}
	if err := os.WriteFile(path, []byte("new line\nkeep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	completed := marshalFixture(t, map[string]any{"type": "user", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": "write-1", "content": "written", "is_error": false},
	}}})
	events := parser.Parse(completed)
	if len(events) != 1 || len(events[0].FileChanges) != 1 {
		t.Fatalf("tool result events = %+v", events)
	}
	change := events[0].FileChanges[0]
	if change.Path != "notes.txt" || change.Insertions != 1 || change.Deletions != 1 {
		t.Fatalf("change = %+v, want notes.txt +1 -1", change)
	}
}

func TestCodexStreamParserMeasuresFileChangeWithinWorkDir(t *testing.T) {
	workDir := t.TempDir()
	path := filepath.Join(workDir, "added.txt")
	parser := NewCodexStreamParser(workDir)
	started := marshalFixture(t, map[string]any{"type": "item.started", "item": map[string]any{
		"id": "file-1", "type": "file_change", "changes": []any{map[string]any{"path": path, "kind": "add"}},
	}})
	if events := parser.Parse(started); len(events) != 1 || events[0].Type != "tool_use" {
		t.Fatalf("tool use events = %+v", events)
	}
	if err := os.WriteFile(path, []byte("first\nsecond\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	completed := marshalFixture(t, map[string]any{"type": "item.completed", "item": map[string]any{
		"id": "file-1", "type": "file_change", "changes": []any{map[string]any{"path": path, "kind": "add"}},
	}})
	events := parser.Parse(completed)
	if len(events) != 1 || len(events[0].FileChanges) != 1 {
		t.Fatalf("tool result events = %+v", events)
	}
	change := events[0].FileChanges[0]
	if change.Path != "added.txt" || change.Insertions != 2 || change.Deletions != 0 {
		t.Fatalf("change = %+v, want added.txt +2 -0", change)
	}
}

func TestFileSnapshotIgnoresPathsOutsideWorkDir(t *testing.T) {
	workDir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if snapshots := snapshotFiles(workDir, []string{outside}); len(snapshots) != 0 {
		t.Fatalf("snapshots = %+v, expected outside path to be ignored", snapshots)
	}
}

func TestFileSnapshotSkipsFilesOverDiffSizeLimit(t *testing.T) {
	workDir := t.TempDir()
	path := filepath.Join(workDir, "large.txt")
	tooLarge := make([]byte, filechange.MaxDiffBytes+1)
	if err := os.WriteFile(path, tooLarge, 0o600); err != nil {
		t.Fatal(err)
	}
	if snapshots := snapshotFiles(workDir, []string{path}); len(snapshots) != 0 {
		t.Fatalf("snapshots = %+v, expected oversized file to be skipped", snapshots)
	}
}

func TestFileSnapshotDoesNotMeasureFileThatGrowsOverDiffSizeLimit(t *testing.T) {
	workDir := t.TempDir()
	path := filepath.Join(workDir, "growing.txt")
	if err := os.WriteFile(path, []byte("before\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshots := snapshotFiles(workDir, []string{path})
	tooLarge := make([]byte, filechange.MaxDiffBytes+1)
	if err := os.WriteFile(path, tooLarge, 0o600); err != nil {
		t.Fatal(err)
	}
	if changes := measureFileSnapshots(snapshots); len(changes) != 0 {
		t.Fatalf("changes = %+v, expected oversized after-file to be skipped", changes)
	}
}
