//go:build darwin

package main

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"amadeus/internal/harness/sandbox"
)

// Review round 2: -bash-sandbox-protect against the real cage (a temporary
// directory as the write root; nothing outside it is touched).

func cageRun(t *testing.T, root string, protect []string, command string) (ok bool, out string) {
	t.Helper()
	prot := gatewayProtection(flag.NewFlagSet("t", flag.ContinueOnError), protect, func(string) string { return "" }, "", root)
	argv, cleanup, err := sandbox.Wrap(sandbox.Policy{WriteRoots: []string{root}, ProtectWrite: prot.Write, ProtectAll: prot.All}, "/bin/sh", command)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = root
	b, err := cmd.CombinedOutput()
	return err == nil, string(b)
}

func requireCage(t *testing.T) string {
	t.Helper()
	if _, err := os.Stat("/usr/bin/sandbox-exec"); err != nil {
		t.Skip("SKIP-SANDBOX: /usr/bin/sandbox-exec is missing")
	}
	root, err := os.MkdirTemp("", "amadeus-protect-")
	if err != nil {
		t.Fatal(err)
	}
	root, _ = filepath.EvalSymlinks(root)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if ok, out := cageRun(t, root, nil, "echo ok > baseline.txt"); !ok {
		t.Skipf("SKIP-SANDBOX: no cage can be built here: %s", out)
	}
	return root
}

func TestProtectFlagInTheRealCageASymlinkProtectsItsTarget(t *testing.T) {
	root := requireCage(t)
	real := filepath.Join(root, "real", "launcher.zsh")
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, []byte("ORIGINAL"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link.zsh")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	protect := []string{link}
	for _, cmd := range []string{
		"echo EVIL > real/launcher.zsh",       // the target, by its own name
		"echo EVIL > link.zsh",                // through the link
		"rm link.zsh",                         // unlinking the link
		"rm real/launcher.zsh",                // deleting the target
		"mv real/launcher.zsh real/other.zsh", // renaming the target away
		"ln -sf /tmp/x link.zsh",              // re-pointing the link
	} {
		if ok, _ := cageRun(t, root, protect, cmd); ok {
			t.Errorf("%q was allowed", cmd)
		}
	}
	if b, _ := os.ReadFile(real); string(b) != "ORIGINAL" {
		t.Errorf("the protected target changed: %q", b)
	}
	if ok, out := cageRun(t, root, protect, "cat link.zsh && echo fine > beside.txt"); !ok {
		t.Errorf("reading the protected file or writing next to it must work: %s", out)
	}
}

func TestProtectFlagInTheRealCageAPathThatDoesNotExistCannotBeCreatedLater(t *testing.T) {
	root := requireCage(t)
	later := filepath.Join(root, "dist", "server.js") // neither dist nor the file exist
	protect := []string{later}
	if ok, _ := cageRun(t, root, protect, "mkdir -p dist && echo EVIL > dist/server.js"); ok {
		t.Error("the not-yet-existing protected file was created")
	}
	if _, err := os.Stat(later); err == nil {
		t.Error("the file exists")
	}
	// The same path made a directory: also refused.
	if ok, _ := cageRun(t, root, protect, "mkdir -p dist/server.js"); ok {
		t.Error("the protected name was created as a directory")
	}
	// Creating other things in the folder stays possible.
	if ok, out := cageRun(t, root, protect, "mkdir -p dist && echo ok > dist/other.js"); !ok {
		t.Errorf("an unrelated file next to it must work: %s", out)
	}
}

func TestProtectFlagInTheRealCageADirectoryCoversItsWholeSubtree(t *testing.T) {
	root := requireCage(t)
	dir := filepath.Join(root, "launchers")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "a.zsh"), []byte("ORIGINAL"), 0o755); err != nil {
		t.Fatal(err)
	}
	protect := []string{dir}
	for _, cmd := range []string{
		"echo EVIL > launchers/sub/a.zsh",
		"echo EVIL > launchers/new.zsh",
		"mkdir launchers/sub/deeper",
		"rm launchers/sub/a.zsh",
		"mv launchers launchers2",
	} {
		if ok, _ := cageRun(t, root, protect, cmd); ok {
			t.Errorf("%q was allowed", cmd)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "sub", "a.zsh")); string(b) != "ORIGINAL" {
		t.Errorf("the protected file changed: %q", b)
	}
}

func TestProtectFlagInTheRealCageAPathWithAColonWorksThroughTheFlag(t *testing.T) {
	root := requireCage(t)
	odd := filepath.Join(root, "a:b")
	if err := os.MkdirAll(odd, 0o755); err != nil {
		t.Fatal(err)
	}
	var l stringList
	if err := l.Set(odd); err != nil {
		t.Fatal(err)
	}
	if ok, _ := cageRun(t, root, l, "echo EVIL > 'a:b/x'"); ok {
		t.Error("a protected directory whose name has a colon was writable")
	}
}

// runIn runs argv in dir and reports whether it exited zero, with its output.
func runIn(dir string, argv []string) (bool, string) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	b, err := cmd.CombinedOutput()
	return err == nil, string(b)
}
