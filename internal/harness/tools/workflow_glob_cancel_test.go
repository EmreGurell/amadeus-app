package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A cancelled Glob stops walking instead of finishing the tree.
func TestGlobStopsWhenItsContextIsCancelled(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a.go", "b.go"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	wd, err := NewWorkdir(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	input, _ := json.Marshal(map[string]any{"pattern": "**/*.go"})
	res := NewGlob(wd).Execute(ctx, input)
	if !res.IsError || !strings.HasPrefix(res.Output, ClassTimeout+":") || strings.Contains(res.Output, "a.go") {
		t.Fatalf("iptal edilen arama sürdü: %s", res.Output)
	}
}
