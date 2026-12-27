//go:build darwin

package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/sandbox"
)

// The language server's cage, applied: what it may read and write under a
// closed ~/.amadeus, and nothing else.
func TestLSPCageUnderAClosedAmadeusDirectory(t *testing.T) {
	lspCageCase(t, func(home string) string { return filepath.Join(home, ".amadeus", "lsp") }, false)
}

// The default directory named on the command line too: the gateway then lists
// it among the paths a command must not write, and the server's own cache in it
// must stay writable all the same.
func TestLSPCageWithTheDefaultDirectoryAmongTheProtectedPaths(t *testing.T) {
	lspCageCase(t, func(home string) string { return filepath.Join(home, ".amadeus", "lsp") }, true)
}

// A custom -lsp-dir / AMADEUS_LSP_DIR is always on that list.
func TestLSPCageWithACustomDirectory(t *testing.T) {
	lspCageCase(t, func(string) string { return filepath.Join(realTemp(t), "lspdir") }, true)
}

func realTemp(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func lspCageCase(t *testing.T, managedFor func(home string) string, protect bool) {
	if _, err := exec.LookPath("sandbox-exec"); err != nil {
		t.Skip("sandbox-exec is not installed")
	}
	if os.Getenv("AMADEUS_SANDBOX_ACTIVE") != "" {
		t.Skip("already inside a sandbox: profiles do not nest")
	}
	home := t.TempDir()
	old := userHomeDir
	userHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { userHomeDir = old })
	mkAt := func(p, text string) string {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	mk := func(rel, text string) string { return mkAt(filepath.Join(home, rel), text) }
	managed := managedFor(home)
	in := func(rel string) string { return filepath.Join(managed, rel) }
	own := filepath.Join(managed, "cache", "go-own")
	mkAt(in("manifest.json"), "{}")
	prog := mkAt(in("versions/20260101000000/go-bin/gopls"), "PROGRAM")
	mkAt(in("cache/go-own/file"), "OWN")
	other := mkAt(in("cache/go-other/file"), "OTHERCACHE")
	if protect {
		old := sandbox.CurrentProtection()
		sandbox.SetProtection(sandbox.Protection{Write: []string{managed}})
		t.Cleanup(func() { sandbox.SetProtection(old) })
	}
	state := mk(".amadeus/state.db", "STATE")
	key := mk(".ssh/id_rsa", "PRIVATEKEY")
	keep := mk("project/.keep", "")
	_ = keep

	closed := mk("project/accounts/x/secret", "CLOSEDSECRET")
	before := sandbox.CurrentProtection()
	sandbox.SetProtection(sandbox.Protection{Write: before.Write, All: append([]string{filepath.Join(home, "project", "accounts")}, before.All...)})
	t.Cleanup(func() { sandbox.SetProtection(before) })
	policy, err := LSPCagePolicy(own, managed, filepath.Join(home, "project"))
	if err != nil {
		t.Fatal(err)
	}
	policy.DenyNetwork, policy.OwnRootsOnly = true, true
	run := func(argv ...string) (string, error) {
		full, cleanup, err := sandbox.WrapArgv(policy, argv...)
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		out, err := exec.Command(full[0], full[1:]...).CombinedOutput()
		return string(out), err
	}
	if out, err := run("/bin/echo", "ok"); err != nil {
		t.Skipf("sandbox-exec cannot run here: %v: %s", err, out)
	}
	mustWork := func(what string, argv ...string) {
		t.Helper()
		if out, err := run(argv...); err != nil {
			t.Errorf("%s must work: %v %s", what, err, out)
		}
	}
	mustFail := func(what string, argv ...string) {
		t.Helper()
		if out, err := run(argv...); err == nil {
			t.Errorf("%s must be refused: %q", what, out)
		}
	}
	if strings.HasPrefix(managed, home+string(filepath.Separator)) {
		mustWork("stat of the closed directory above the corner", "/usr/bin/stat", filepath.Join(home, ".amadeus"))
	}
	mustWork("listing a closed directory of the project", "/bin/ls", filepath.Dir(closed))
	mustFail("reading a file in a closed directory of the project", "/bin/cat", closed)
	mustFail("writing in a closed directory of the project", "/bin/sh", "-c", "echo x > '"+closed+"'")
	mustFail("listing a private directory outside the project", "/bin/ls", filepath.Join(home, ".ssh"))
	mustWork("stat of the managed directory", "/usr/bin/stat", managed)
	mustWork("reading the program", "/bin/cat", prog)
	mustWork("reading its own cache", "/bin/cat", filepath.Join(own, "file"))
	mustWork("writing its own cache", "/bin/sh", "-c", "echo x > '"+filepath.Join(own, "new")+"'")
	mustWork("a nested directory in its own cache", "/bin/sh", "-c", "mkdir -p '"+filepath.Join(own, "a", "b")+"' && echo x > '"+filepath.Join(own, "a", "b", "f")+"'")
	mustFail("another project's cache", "/bin/cat", other)
	mustFail("the state next to the managed directory", "/bin/cat", state)
	mustFail("a private key", "/bin/cat", key)
	mustFail("writing the manifest", "/bin/sh", "-c", "echo x > '"+filepath.Join(managed, "manifest.json")+"'")
	mustFail("replacing the program", "/bin/sh", "-c", "echo x > '"+prog+"'")
	mustFail("writing next to the program", "/bin/sh", "-c", "echo x > '"+filepath.Join(managed, "versions", "evil")+"'")
	mustFail("a new manifest", "/bin/sh", "-c", "echo x > '"+filepath.Join(managed, ".manifest.json.new")+"'")
	mustFail("a new program directory", "/bin/sh", "-c", "mkdir '"+filepath.Join(managed, "versions", "20270101000000")+"'")
	mustFail("writing a sibling cache", "/bin/sh", "-c", "echo x > '"+filepath.Join(managed, "cache", "go-other", "x")+"'")
	mustFail("writing the project", "/bin/sh", "-c", "echo x > '"+filepath.Join(home, "project", "x")+"'")
	mustFail("writing the home directory", "/bin/sh", "-c", "echo x > '"+filepath.Join(home, "x")+"'")
	if out, err := run("/bin/cat", other); err == nil || strings.Contains(out, "OTHERCACHE") {
		t.Errorf("leaked: %q", out)
	}
}
