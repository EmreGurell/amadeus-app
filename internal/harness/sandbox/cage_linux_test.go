package sandbox

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	RunHelper(os.Args)
	os.Exit(m.Run())
}

func caged(t *testing.T, p Policy, script string) (string, error) {
	t.Helper()
	argv, done, err := Wrap(p, "/bin/sh", script)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
	return string(out), err
}

func TestLinuxCage(t *testing.T) {
	if landlockABI() < minABI {
		t.Skip("no Landlock")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work, secret := filepath.Join(base, "work"), filepath.Join(base, "secret")
	for _, d := range []string{work, secret} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	key := filepath.Join(secret, "key")
	if err := os.WriteFile(key, []byte("GIZLI"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CAGE_TEST_SECRET", "GIZLI")
	p := Policy{WriteRoots: []string{work}, ProtectAll: []string{secret}, OwnRootsOnly: true}

	if out, err := caged(t, p, "cd "+work+" && echo a > a && mkdir d && mv a d/b && cat d/b && ls /usr >/dev/null"); err != nil || strings.TrimSpace(out) != "a" {
		t.Fatalf("ordinary work: %v %s", err, out)
	}
	for name, script := range map[string]string{
		"read":         "cat " + key,
		"through link": "ln -s " + key + " " + work + "/l; cat " + work + "/l",
		"write":        "echo x > " + key,
		"empty":        ": > " + key,
		"remove":       "rm -f " + key,
		"move":         "mv " + key + " " + work + "/k",
		"elsewhere":    "echo x > " + base + "/new",
		"environment":  fmt.Sprintf("tr '\\0' '\\n' < /proc/%d/environ | grep GIZLI", os.Getpid()),
	} {
		if out, err := caged(t, p, script); err == nil || strings.Contains(out, "GIZLI") {
			t.Errorf("%s got through: %s", name, out)
		}
	}
	if b, _ := os.ReadFile(key); string(b) != "GIZLI" {
		t.Fatalf("the key was changed: %q", b)
	}
}

func TestLinuxCageNetworkAndPrograms(t *testing.T) {
	if landlockABI() < 4 {
		t.Skip("no Landlock for the network")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	bash, _ = filepath.EvalSymlinks(bash)
	var ports []string
	for range 2 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = l.Close() }()
		ports = append(ports, strconv.Itoa(l.Addr().(*net.TCPAddr).Port))
	}
	port, _ := strconv.Atoi(ports[0])
	p := Policy{WriteRoots: []string{t.TempDir()}, DenyNetwork: true, ProxyPort: port, OwnRootsOnly: true, Sealed: true, Programs: []string{bash}}
	run := func(script string) error {
		argv, _, err := WrapArgv(p, bash, "-c", script)
		if err != nil {
			t.Fatal(err)
		}
		return exec.Command(argv[0], argv[1:]...).Run()
	}
	if err := run("exec 3<>/dev/tcp/127.0.0.1/" + ports[0]); err != nil {
		t.Errorf("the proxy is out of reach: %v", err)
	}
	if err := run("exec 3<>/dev/tcp/127.0.0.1/" + ports[1]); err == nil {
		t.Error("another port was reached")
	}
	if err := run("/usr/bin/env true"); err == nil {
		t.Error("another program was started")
	}
}
