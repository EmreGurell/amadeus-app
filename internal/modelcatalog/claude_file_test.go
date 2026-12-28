package modelcatalog

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestReadClaudeFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := readClaudeFile(dir); !errors.Is(err, ErrClaudeLoginRequired) {
		t.Fatalf("no file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"t-1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if token, err := readClaudeFile(dir); err != nil || token != "t-1" {
		t.Fatalf("%q %v", token, err)
	}
}
