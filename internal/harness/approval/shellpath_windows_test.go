//go:build windows

package approval

import (
	"path/filepath"
	"testing"
)

func TestRiskyKnowsTheShellsOwnPaths(t *testing.T) {
	// Without the short names (RUNNER~1): a ~ makes any word one to ask about.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	shell := "/" + string(root[0]) + filepath.ToSlash(root[2:])
	for command, want := range map[string]bool{
		"echo x > /c/Windows/x":              true,
		"cp a /etc/x":                        true,
		"echo x > /dev/null":                 false,
		"echo x > a/b":                       false,
		"echo x > ../../../../../../../../x": true,
		"echo x > " + shell + "/a":           false,
	} {
		if got := Risky(command, root); got != want {
			t.Errorf("%s: risky = %v, want %v", command, got, want)
		}
	}
}
