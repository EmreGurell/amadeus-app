//go:build !windows

package clipath

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRefreshFindsAManagedNode(t *testing.T) {
	home := t.TempDir()
	put := func(dir string) string {
		t.Helper()
		dir = filepath.Join(home, dir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "npx"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/nowhere")
	refresh()
	if got := os.Getenv("PATH"); got != "/nowhere" {
		t.Fatalf("no Node.js here, PATH became %q", got)
	}
	volta := put(".volta/bin")
	if got := managedNode(home); got != volta {
		t.Fatalf("got %q", got)
	}
	put(".nvm/versions/node/v9.11.2/bin")
	newest := put(".nvm/versions/node/v22.3.0/bin")
	put(".nvm/versions/node/v22.2.9/bin")
	refresh()
	refresh()
	if got := os.Getenv("PATH"); got != "/nowhere:"+newest {
		t.Fatalf("got %q", got)
	}
}
