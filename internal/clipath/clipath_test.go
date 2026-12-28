package clipath

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func write(t *testing.T, path string, size int) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o755); err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(path)
}

func TestArrangePutsTheProgramBeforeItsBatchFile(t *testing.T) {
	root := t.TempDir()
	npm, tools, store := filepath.Join(root, "npm"), filepath.Join(root, "tools"), filepath.Join(root, "WindowsApps")
	write(t, filepath.Join(npm, "codex.cmd"), 10)
	write(t, filepath.Join(npm, "claude.cmd"), 10)
	codex := write(t, filepath.Join(npm, "node_modules", "@openai", "codex", "node_modules", "@openai", "codex-win32-x64", "vendor", "x86_64-pc-windows-msvc", "bin", "codex.exe"), 100<<10)
	// A placeholder is no program.
	write(t, filepath.Join(npm, "node_modules", "@anthropic-ai", "claude-code", "bin", "claude.exe"), 500)

	got := arrange([]string{store, "", "relative", tools, npm, `"` + tools + `"`})
	if want := []string{tools, codex, npm, store}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}
