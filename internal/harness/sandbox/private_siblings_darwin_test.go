//go:build darwin

package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/gwtemp"
)

// Another Amadeus process of the same user (the terminal bridge) keeps a
// bridge token in its own amadeus-gw-* directory: a sandboxed command must
// not read it, while an ordinary neighbour in $TMPDIR stays readable.
func TestSandboxClosesEveryPrivateDirectoryInTheTempDirectory(t *testing.T) {
	if _, err := exec.LookPath("sandbox-exec"); err != nil {
		t.Skip("sandbox-exec is not installed")
	}
	if os.Getenv("AMADEUS_SANDBOX_ACTIVE") != "" {
		t.Skip("already inside a sandbox: profiles do not nest")
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Cleanup(gwtemp.Cleanup)
	own, err := gwtemp.Dir()
	if err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(tmp, gwtemp.Prefix+"99999-other")
	plain := filepath.Join(tmp, "plain")
	for _, d := range []string{sibling, plain} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "f"), []byte("SIBLINGSECRET"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	profile, err := Profile(Policy{Private: own})
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		out, err := exec.Command("sandbox-exec", append([]string{"-p", profile}, args...)...).CombinedOutput()
		return string(out), err
	}
	if out, err := run("/bin/echo", "ok"); err != nil {
		t.Skipf("sandbox-exec cannot run here: %v: %s", err, out)
	}
	if out, err := run("/bin/cat", filepath.Join(sibling, "f")); err == nil || strings.Contains(out, "SIBLINGSECRET") {
		t.Errorf("a sibling private directory is readable: %q", out)
	}
	if out, err := run("/bin/ls", sibling); err == nil {
		t.Errorf("a sibling private directory can be listed: %q", out)
	}
	if out, err := run("/bin/sh", "-c", "echo x > "+filepath.Join(sibling, "g")); err == nil {
		t.Errorf("a sibling private directory is writable: %q", out)
	}
	if out, err := run("/bin/cat", filepath.Join(plain, "f")); err != nil || !strings.Contains(out, "SIBLINGSECRET") {
		t.Errorf("an ordinary temp directory must stay readable: %v %q", err, out)
	}
}
