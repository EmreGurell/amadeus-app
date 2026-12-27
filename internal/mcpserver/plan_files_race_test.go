package mcpserver

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// A link swapped in while a plan file is being opened must never lead to
// another file, not even one inside the plans directory.
func TestPlanFileOpenNeverFollowsALinkSwappedInConcurrently(t *testing.T) {
	if !planFilesSupported {
		t.Skip("plan dosyaları bu platformda desteklenmiyor")
	}
	plans := filepath.Join(t.TempDir(), "plans")
	files, err := NewPlanFiles(plans)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(files.Close)
	if err := os.WriteFile(filepath.Join(plans, ".hidden.md"), []byte("HIDDEN"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(plans, "p.md")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = os.Remove(path)
			_ = os.Symlink(filepath.Join(plans, ".hidden.md"), path)
			_ = os.Remove(path)
			_ = os.WriteFile(path, []byte("PLAN"), 0o644)
		}
	}()
	defer func() { close(stop); wg.Wait() }()
	for i := 0; i < 20000; i++ {
		if files.Text("p.md") == "HIDDEN" {
			t.Fatalf("the hidden file was read through a swapped link (iteration %d)", i)
		}
	}
}

// The plans directory is pinned when the bridge starts: replacing it with a
// link to somewhere else afterwards does not move the boundary.
func TestPlanFilesStayOnTheDirectoryTheyStartedWith(t *testing.T) {
	if !planFilesSupported {
		t.Skip("plan dosyaları bu platformda desteklenmiyor")
	}
	base := t.TempDir()
	plans := filepath.Join(base, "plans")
	files, err := NewPlanFiles(plans)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(files.Close)
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "p.md"), []byte("PRIVATE"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(plans, filepath.Join(base, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, plans); err != nil {
		t.Fatal(err)
	}
	if got := files.Text("p.md"); got != "" {
		t.Fatalf("read %q from outside the pinned directory", got)
	}
	if res := files.writeFile("p.md", ptr("X")); res.IsError {
		t.Fatalf("write in the pinned directory failed: %s", res.Output)
	}
	if data, _ := os.ReadFile(filepath.Join(outside, "p.md")); string(data) != "PRIVATE" {
		t.Fatalf("outside file = %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(base, "moved", "p.md")); string(data) != "X" {
		t.Fatalf("pinned directory file = %q", data)
	}
}

func ptr(s string) *string { return &s }
