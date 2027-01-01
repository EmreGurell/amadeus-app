//go:build darwin

package sandbox

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// H8.4a: the cage really closes the network and the writes outside its own
// directory, run through WrapArgv the way the language servers are.
func TestServerCageClosesNetworkAndSharedWrites(t *testing.T) {
	if _, err := exec.LookPath("sandbox-exec"); err != nil {
		t.Skip("sandbox-exec is not installed")
	}
	if os.Getenv("AMADEUS_SANDBOX_ACTIVE") != "" {
		t.Skip("already inside a sandbox: profiles do not nest")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback here: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	own := t.TempDir()
	other := t.TempDir()
	home := t.TempDir()
	policy := Policy{WriteRoots: []string{own}, Home: []string{home}, DenyNetwork: true, OwnRootsOnly: true}
	run := func(argv ...string) (string, error) {
		full, cleanup, err := WrapArgv(policy, argv...)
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
	if out, err := run("/usr/bin/nc", "-z", "-w", "2", "127.0.0.1", portOf(ln)); err == nil {
		t.Errorf("the network is open: %q", out)
	}
	if out, err := run("/bin/sh", "-c", "echo x > "+filepath.Join(own, "f")); err != nil {
		t.Errorf("own directory not writable: %v %q", err, out)
	}
	for _, dir := range []string{other, "/tmp", os.TempDir(), filepath.Join(home, "Library", "Caches")} {
		target := filepath.Join(dir, "lsp-cage-probe")
		if out, err := run("/bin/sh", "-c", "echo x > '"+target+"'"); err == nil {
			_ = os.Remove(target)
			t.Errorf("%s is writable from the cage: %q", dir, out)
		}
	}
	if out, err := run("/bin/sh", "-c", "echo x > /dev/null"); err != nil {
		t.Errorf("/dev/null must stay writable: %v %q", err, out)
	}
	// Without the new fields the same probe reaches the network (the Bash cage).
	policy = Policy{WriteRoots: []string{own}}
	if out, err := run("/usr/bin/nc", "-z", "-w", "2", "127.0.0.1", portOf(ln)); err != nil {
		t.Errorf("the Bash cage must leave the network alone: %v %q", err, out)
	}
}

func portOf(ln net.Listener) string {
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return port
}

func TestWrapArgvKeepsArgumentsApartAndNeedsAnAbsoluteProgram(t *testing.T) {
	argv, cleanup, err := WrapArgv(Policy{DenyNetwork: true}, "/bin/echo", "a b; c", "$(x)")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	n := len(argv)
	if argv[0] != execPath || argv[1] != "-p" || argv[n-3] != "/bin/echo" || argv[n-2] != "a b; c" || argv[n-1] != "$(x)" {
		t.Fatalf("argv = %q", argv)
	}
	if _, _, err := WrapArgv(Policy{}, "echo"); err == nil {
		t.Fatal("a relative program must be refused")
	}
	if _, _, err := WrapArgv(Policy{}); err == nil {
		t.Fatal("an empty argv must be refused")
	}
}
