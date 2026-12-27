package tools

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLSPCagePolicyRefusesADirectoryThatHoldsClosedHomeDirectories(t *testing.T) {
	home := t.TempDir()
	old := userHomeDir
	userHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { userHomeDir = old })
	for _, dir := range []string{home, filepath.Join(home, ".amadeus"), "/", "relative/dir"} {
		if _, err := LSPCagePolicy(filepath.Join(home, "x"), dir, ""); err == nil {
			t.Errorf("%q accepted", dir)
		}
	}
	if _, err := LSPCagePolicy(filepath.Join(home, ".amadeus", "lsp", "cache", "go-1"), filepath.Join(home, ".amadeus", "lsp"), ""); err != nil {
		t.Errorf("the default directory refused: %v", err)
	}
	if _, err := LSPCagePolicy(filepath.Join(home, "tools", "cache", "go-1"), filepath.Join(home, "tools"), ""); err != nil {
		t.Errorf("an ordinary directory refused: %v", err)
	}
}

func TestLSPCageListsOnlyAProjectOutsideTheClosedPlaces(t *testing.T) {
	home, _ := filepath.EvalSymlinks(t.TempDir())
	old := userHomeDir
	userHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { userHomeDir = old })
	managed := filepath.Join(home, ".amadeus", "lsp")
	for _, d := range []string{"project", ".ssh/p"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(home, "project", "link")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	for root, want := range map[string]int{
		filepath.Join(home, "project"): 1, home: 0, filepath.Dir(home): 0, link: 0, filepath.Join(home, ".ssh", "p"): 0, "": 0,
	} {
		p, err := LSPCagePolicy(filepath.Join(managed, "cache", "go-1"), managed, root)
		if err != nil || len(p.ListDirs) != want {
			t.Errorf("%q: %v, %v", root, p.ListDirs, err)
		}
	}
}
