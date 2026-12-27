//go:build unix

package instructions

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func loadWithin(t *testing.T, dir string, d time.Duration) Result {
	t.Helper()
	done := make(chan Result, 1)
	go func() { done <- load(t, dir) }()
	select {
	case r := <-done:
		return r
	case <-time.After(d):
		t.Fatal("Load blocked (FIFO opened without O_NONBLOCK?)")
		return Result{}
	}
}

// The file passes the path checks as a regular file, then is swapped for a
// symlink to a file outside the repository right before it is opened.
func TestSwapToSymlinkBetweenCheckAndOpenIsNotFollowed(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	outside := filepath.Join(base, "dis.md")
	write(t, outside, "DIŞARIDAN-SIZAN-İÇERİK")
	path := filepath.Join(root, "AGENTS.md")
	write(t, path, "ilk")

	testHookBeforeOpen = func(p string) {
		if filepath.Base(p) != "AGENTS.md" {
			return
		}
		_ = os.Remove(p)
		_ = os.Symlink(outside, p)
	}
	t.Cleanup(func() { testHookBeforeOpen = nil })

	if res := load(t, root); strings.Contains(res.Text, "DIŞARIDAN") {
		t.Fatalf("followed a symlink swapped in after the checks:\n%s", res.Text)
	}
}

// Swapped for a FIFO: Open would block forever without O_NONBLOCK.
func TestSwapToFIFOBetweenCheckAndOpenDoesNotBlock(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	path := filepath.Join(root, "AGENTS.md")
	write(t, path, "ilk")

	testHookBeforeOpen = func(p string) {
		if filepath.Base(p) != "AGENTS.md" {
			return
		}
		_ = os.Remove(p)
		_ = syscall.Mkfifo(p, 0o644)
	}
	t.Cleanup(func() { testHookBeforeOpen = nil })

	if res := loadWithin(t, root, 3*time.Second); res.Text != "" {
		t.Fatalf("read from a FIFO: %q", res.Text)
	}
}

func TestFIFOAsAgentsMdFallsBackWithoutBlocking(t *testing.T) {
	base := sandbox(t)
	root := repo(t, base)
	if err := syscall.Mkfifo(filepath.Join(root, "AGENTS.md"), 0o644); err != nil {
		t.Skip(err)
	}
	write(t, filepath.Join(root, "CLAUDE.md"), "yedek")
	eq(t, paths(loadWithin(t, root, 3*time.Second)), []string{"CLAUDE.md"})
}
