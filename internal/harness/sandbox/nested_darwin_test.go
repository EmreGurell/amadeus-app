//go:build darwin

package sandbox

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Seatbelt does not nest: a gateway started from a sandboxed process (an agent
// that launched it with nohup, CLAUDE.md warns about exactly that) cannot cage
// its Bash commands. The probe must notice, so strict refuses and auto warns.
func TestProbeInsideASandboxReportsUnavailable(t *testing.T) {
	if os.Getenv("SBX_NESTED_CHILD") == "1" {
		t.Cleanup(func() { Configure(Config{}) })
		Configure(Config{Mode: Strict})
		st, why := Status()
		if st != StateUnavailable || !strings.Contains(why, "inside a sandbox") {
			t.Fatalf("inside a sandbox: state %q, reason %q", st, why)
		}
		return
	}
	if _, err := os.Stat(execPath); err != nil {
		t.Skip("SKIP-SANDBOX: sandbox-exec is missing")
	}
	if ok, why := probeSystem(); !ok {
		t.Skipf("SKIP-SANDBOX: this test process cannot start a sandbox itself: %s", why)
	}
	// An outer profile with any deny rule is what makes a second sandbox_apply
	// fail (a bare allow-default one nests fine); this one denies a Mach
	// service nothing here needs.
	outer := `(version 1)(allow default)(deny mach-lookup (global-name "com.apple.SecurityServer"))`
	cmd := exec.Command(execPath, "-p", outer, os.Args[0],
		"-test.run=^TestProbeInsideASandboxReportsUnavailable$", "-test.v")
	cmd.Env = append(os.Environ(), "SBX_NESTED_CHILD=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestProbeInsideASandboxReportsUnavailable") {
		t.Fatalf("child run: %v\n%s", err, out)
	}
}

func TestProbeOutsideASandboxSucceeds(t *testing.T) {
	ok, why := probeSystem()
	if !ok {
		t.Skipf("SKIP-SANDBOX: %s", why)
	}
}
