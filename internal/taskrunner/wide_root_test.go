package taskrunner

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTaskWorkdirWideRootKeepsHiddenFoldersClosed(t *testing.T) {
	home := t.TempDir()
	docs := filepath.Join(home, "Documents")
	for rel, open := range map[string]bool{"Documents": true, "Projects/a": true, ".codex": false, "Library": false, "": false} {
		for _, d := range []string{docs, filepath.Join(home, rel)} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := validateTaskWorkdir(filepath.Join(home, rel), []string{docs, home}); (err == nil) != open {
			t.Errorf("%q: %v, want open %v", rel, err, open)
		}
	}
}
