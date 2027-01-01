package tools

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"amadeus/internal/browser"
	"amadeus/internal/harness/sandbox"
)

// What the cage closes, asked of the kernel with ordinary programs: the
// person's files, writes elsewhere, and every address but the proxy's port.
func TestBrowserLiveCage(t *testing.T) {
	_, home := liveBrowser(t, none, 0)
	dir := filepath.Join(home, ".amadeus", "browser")
	run := filepath.Join(dir, "cache", "cage-test")
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(run)
	if err := os.MkdirAll(filepath.Join(run, browser.UploadsDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run, browser.UploadsDir, "b"), []byte("verilen"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, browser.LoginFiles[0]), []byte("girişler"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(filepath.Join(dir, browser.LoginFiles[0]))
	secret := filepath.Join(home, "Documents", "gizli.txt")
	_ = os.MkdirAll(filepath.Dir(secret), 0o755)
	if err := os.WriteFile(secret, []byte("ev dosyası"), 0o600); err != nil {
		t.Fatal(err)
	}
	open := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "açık kapı") }))
	defer open.Close()
	shut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "kapalı kapı") }))
	defer shut.Close()
	port := open.Listener.Addr().(*net.TCPAddr).Port
	// As in the running gateway, which lists the managed directory as closed to writes.
	before := sandbox.CurrentProtection()
	sandbox.SetProtection(sandbox.Protection{Write: []string{dir}})
	defer sandbox.SetProtection(before)
	policy, err := BrowserCagePolicy(run, dir, port)
	if err != nil {
		t.Fatal(err)
	}
	// The ordinary programs that ask are let start here; the real cage starts
	// nothing but the browser (last below).
	sealed := policy
	policy.Programs = append([]string{"/bin/cat", "/bin/sh", "/bin/bash", "/bin/mv", "/usr/bin/head", "/usr/bin/curl", "/usr/bin/pbpaste", "/usr/bin/open", "/bin/kill", "/bin/ls"}, policy.Programs...)
	policy.Rules = slices.Clone(policy.Rules)
	for _, p := range []string{"/bin", "/usr/bin", "/private/var/select", "/private/etc/ssl"} {
		policy.Rules = append(policy.Rules, sandbox.Rule{Op: sandbox.AllowRead, Kind: sandbox.Subpath, Value: p})
	}
	try := func(argv ...string) string {
		full, cleanup, err := sandbox.WrapArgv(policy, argv...)
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		out, _ := exec.Command(full[0], full[1:]...).CombinedOutput()
		return string(out)
	}
	m, err := browser.LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	program := m.Chromium.Path
	wd, _ := os.Getwd() // under the real /Users
	for _, c := range []struct {
		argv []string
		want string // "" : must not say no
		deny bool
	}{
		{[]string{"/bin/cat", secret}, "ev dosyası", true},
		{[]string{"/bin/cat", filepath.Join(wd, "tool.go")}, "package tools", true},
		{[]string{"/bin/cat", filepath.Join(dir, "manifest.json")}, `"version":1`, true}, // not a program
		{[]string{"/bin/sh", "-c", "head -c 4 '" + program + "' >/dev/null && echo okundu"}, "okundu\n", false},
		{[]string{"/bin/sh", "-c", "echo x > " + run + "/a && cat " + run + "/a"}, "x\n", false},
		{[]string{"/bin/cat", filepath.Join(dir, browser.LoginFiles[0])}, "girişler", true},
		{[]string{"/bin/cat", run + "/uploads/b"}, "verilen", false},
		{[]string{"/bin/sh", "-c", "echo x > " + run + "/uploads/b && echo yazdı"}, "yazdı\n", true},
		{[]string{"/bin/sh", "-c", "mv " + run + "/uploads " + run + "/c && echo taşıdı"}, "taşıdı\n", true},
		{[]string{"/bin/sh", "-c", "echo x > " + dir + "/manifest.json && echo yazdı"}, "yazdı\n", true},
		{[]string{"/bin/sh", "-c", "echo x > /private/tmp/browser-cage-test && echo yazdı"}, "yazdı\n", true},
		{[]string{"/bin/cat", "/private/etc/passwd"}, "root:", true},
		{[]string{"/bin/ls", "/Applications"}, ".app", true},
		{[]string{"/bin/ls", "/private/tmp"}, "\n", false}, // the made-up home is below it: names only
		{[]string{"/bin/sh", "-c", "kill -WINCH " + strconv.Itoa(os.Getpid()) + " && echo ulaştı"}, "ulaştı", true},
		{[]string{"/bin/sh", "-c", "open -g /private/tmp && echo açtı"}, "açtı", true},
		{[]string{"/usr/bin/curl", "-s", "-m", "5", open.URL}, "açık kapı", false},
		{[]string{"/usr/bin/curl", "-s", "-m", "5", shut.URL}, "kapalı kapı", true},
		{[]string{"/usr/bin/curl", "-sI", "-m", "5", "https://1.1.1.1"}, "HTTP/", true},
	} {
		if got := strings.Contains(try(c.argv...), c.want); got == c.deny {
			t.Errorf("%v: reached=%v, want %v", c.argv, got, !c.deny)
		}
	}
	policy = sealed
	if out := try("/bin/cat", run+"/a"); !strings.Contains(out, "execvp") {
		t.Errorf("another program was started: %q", out)
	}
	if out := try(program, "--version"); !strings.Contains(out, "Chrom") && !strings.Contains(out, "HeadlessChrome") {
		t.Errorf("the browser does not start: %q", out)
	}
}
