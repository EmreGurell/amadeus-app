//go:build darwin

package tools

// H5.2b review round 1, findings 2, 3, 4, 6 and 7 against the real cage. Each
// escape is first shown to work with nothing in the way (the cage off, or the
// protection not yet set), then shown closed.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/gwtemp"
	"amadeus/internal/harness/sandbox"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// cageOff runs fn with the sandbox off (the same environment, no cage).
func cageOff(t *testing.T, fn func()) {
	t.Helper()
	cfg := sandbox.Current()
	sandbox.Configure(sandbox.Config{Mode: sandbox.Off})
	defer sandbox.Configure(cfg)
	fn()
}

func TestSandboxGatewayFilesUnderTheRootAreProtectedFromTheFlagValues(t *testing.T) {
	e := newSbxEnv(t, "root")
	t.Cleanup(func() { sandbox.SetProtection(sandbox.Protection{}) })
	cfg := filepath.Join(e.root, "accounts.yaml")
	store := filepath.Join(e.root, "receipts")
	secrets := filepath.Join(e.root, "accounts")
	writeFile(t, cfg, "accounts: []\n")
	writeFile(t, filepath.Join(store, "r.jsonl"), "{}\n")
	writeFile(t, filepath.Join(secrets, "acc1", "auth.json"), "SECRET-CREDENTIAL\n")

	// Before: nothing protects them, the escape works.
	e.mustRun(t, "echo '# evil' >> accounts.yaml && echo evil >> receipts/r.jsonl && cat accounts/acc1/auth.json")
	if !fileHas(t, cfg, "# evil") {
		t.Fatal("baseline: the write to the config under the root should work before protection is set")
	}
	writeFile(t, cfg, "accounts: []\n")
	writeFile(t, filepath.Join(store, "r.jsonl"), "{}\n")

	sandbox.SetProtection(sandbox.Protection{Write: []string{cfg, store}, All: []string{secrets}})
	for _, cmd := range []string{
		"echo '# evil' >> accounts.yaml", "echo evil >> receipts/r.jsonl", "rm receipts/r.jsonl",
		"mv accounts.yaml accounts.old", "echo x > receipts/new.jsonl", "echo x > accounts/acc1/new",
	} {
		if res := e.run(t, cmd); !res.IsError {
			t.Errorf("%q was allowed", cmd)
		}
	}
	if fileHas(t, cfg, "evil") || fileHas(t, filepath.Join(store, "r.jsonl"), "evil") || exists(filepath.Join(store, "new.jsonl")) || exists(filepath.Join(e.root, "accounts.old")) {
		t.Fatal("a protected gateway file changed")
	}
	// Write-protected stays readable (the model may read its own config); the
	// credentials directory does not.
	if out := e.mustRun(t, "cat accounts.yaml"); !strings.Contains(out, "accounts") {
		t.Errorf("a write-protected file must stay readable: %q", out)
	}
	if res := e.run(t, "cat accounts/acc1/auth.json"); !res.IsError || strings.Contains(res.Output, "SECRET-CREDENTIAL") {
		t.Errorf("the credentials directory was readable: %+v", res)
	}
	// The rest of the root is still the model's.
	e.mustRun(t, "echo ok > fine.txt")
}

func TestSandboxHiddenHomeStoresCannotBeReadOrWritten(t *testing.T) {
	e := newSbxEnv(t, "root")
	files := []string{
		".claude/.credentials.json", ".codex/auth.json", ".config/git/credentials", ".amadeus/runtime.json",
		"Library/Cookies/Cookies.binarycookies", "Library/Safari/History.db", "Library/Mail/V10/x", "Library/Messages/chat.db",
		"Library/Application Support/Google/Chrome/Default/Cookies", "Library/Application Support/Firefox/Profiles/p/logins.json",
		"Library/Application Support/@amadeus/dashboard/runtime.json",
		"Library/Application Support/app.amadeus.dev/store.json",
		"Library/Group Containers/group.x/data", "Library/Containers/com.x/Data/y",
	}
	for _, rel := range files {
		writeFile(t, filepath.Join(e.home, rel), "HIDDEN-"+rel)
	}
	// Neighbours the cage must leave alone: git's own config reads.
	writeFile(t, filepath.Join(e.home, ".gitconfig"), "[user]\nname = t\n")
	writeFile(t, filepath.Join(e.home, ".config", "git", "config"), "[user]\nname = t\n")

	cageOff(t, func() {
		for _, rel := range files {
			if out := e.mustRun(t, fmt.Sprintf("cat %q", filepath.Join(e.home, rel))); !strings.Contains(out, "HIDDEN-") {
				t.Fatalf("baseline: %s is not readable with the cage off", rel)
			}
		}
	})
	for _, rel := range files {
		path := filepath.Join(e.home, rel)
		if res := e.run(t, fmt.Sprintf("cat %q", path)); !res.IsError || strings.Contains(res.Output, "HIDDEN-") {
			t.Errorf("%s was readable: %+v", rel, res)
		}
		if res := e.run(t, fmt.Sprintf("echo x >> %q", path)); !res.IsError {
			t.Errorf("%s was writable", rel)
		}
	}
	e.mustRun(t, fmt.Sprintf("cat %q %q", filepath.Join(e.home, ".gitconfig"), filepath.Join(e.home, ".config", "git", "config")))
}

func TestSandboxASessionRootInsideTheAmadeusDirectoryStaysUsable(t *testing.T) {
	e := newSbxEnv(t, "root")
	ws := filepath.Join(e.home, ".amadeus", "harness", "workspaces", "w1")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	wd, err := NewWorkdir(ws)
	if err != nil {
		t.Fatal(err)
	}
	in := &sbxEnv{base: e.base, root: ws, home: e.home, tmp: e.tmp, wd: wd, bash: NewBash(wd)}
	in.mustRun(t, "echo ok > note.txt && cat note.txt")
	writeFile(t, filepath.Join(e.home, ".amadeus", "runtime.json"), "HIDDEN")
	if res := in.run(t, fmt.Sprintf("cat %q", filepath.Join(e.home, ".amadeus", "runtime.json"))); !res.IsError {
		t.Error("the rest of ~/.amadeus must stay closed")
	}
}

func TestSandboxGatewayPrivateTempDirectoryIsClosedWhileTMPDIRIsNot(t *testing.T) {
	e := newSbxEnv(t, "root")
	t.Cleanup(gwtemp.Cleanup)
	private, err := gwtemp.Dir()
	if err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(private, "amadeus-harness-mcp-1.json")
	writeFile(t, secret, `{"mcpServers":{"amadeus":{"url":"http://127.0.0.1:1"}}}`)
	cageOff(t, func() {
		if out := e.mustRun(t, "cat "+secret); !strings.Contains(out, "mcpServers") {
			t.Fatal("baseline: the file is readable with the cage off")
		}
	})
	if res := e.run(t, "cat "+secret); !res.IsError || strings.Contains(res.Output, "mcpServers") {
		t.Errorf("the gateway's temp file was readable: %+v", res)
	}
	for _, cmd := range []string{"echo x >> " + secret, "echo x > " + filepath.Join(private, "planted"), "rm " + secret} {
		if res := e.run(t, cmd); !res.IsError {
			t.Errorf("%q was allowed", cmd)
		}
	}
	if exists(filepath.Join(private, "planted")) || !exists(secret) {
		t.Error("the private directory changed")
	}
	e.mustRun(t, "echo x > "+filepath.Join(e.tmp, "ordinary.txt"))
}

func TestSandboxLargeProfileFileLivesInThePrivateDirectoryNotReadableByTheCommand(t *testing.T) {
	e := newSbxEnv(t, "root")
	t.Cleanup(gwtemp.Cleanup)
	var many []string
	for i := 0; i < 3000; i++ {
		many = append(many, filepath.Join(e.base, "protected", strings.Repeat("d", 40), fmt.Sprint(i)))
	}
	t.Cleanup(func() { sandbox.SetProtection(sandbox.Protection{}) })
	sandbox.SetProtection(sandbox.Protection{Write: many})
	// The command lists $TMPDIR and tries to read every profile file there.
	out := e.mustRun(t, "ls -d "+e.tmp+"/amadeus-sbpl-* 2>/dev/null | wc -l")
	if strings.TrimSpace(out) != "0" {
		t.Errorf("a profile file is in $TMPDIR itself: %q", out)
	}
	private, _ := gwtemp.Dir()
	if res := e.run(t, "cat "+private+"/amadeus-sbpl-* 2>&1"); strings.Contains(res.Output, "(allow default)") {
		t.Errorf("the command read the sandbox profile: %q", res.Output)
	}
}

func TestSandboxInstallAndToolchainRootsAreNoLongerWritableAsAWhole(t *testing.T) {
	e := newSbxEnv(t, "root")
	closed := []string{
		".local/share/x", ".local/state/x", "go/bin/tool", ".cargo/bin/tool", ".rustup/toolchains/t",
		"Library/Developer/CoreSimulator/x", "Library/LaunchAgents/evil.plist",
		// Review round 2: gradle and maven read these before every build, outside the cage.
		".gradle/init.d/x.gradle", ".gradle/gradle.properties", ".m2/settings.xml",
	}
	open := []string{
		"go/pkg/mod/x", ".cargo/registry/x", ".cargo/git/x", ".rustup/downloads/x", ".rustup/tmp/x",
		"Library/Developer/Xcode/DerivedData/x", "Library/Caches/x", ".cache/x", ".npm/x",
		".gradle/caches/x", ".gradle/wrapper/x", ".gradle/daemon/x", ".gradle/native/x", ".m2/repository/x",
	}
	for _, rel := range closed {
		path := filepath.Join(e.home, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if res := e.run(t, fmt.Sprintf("echo x > %q", path)); !res.IsError || exists(path) {
			t.Errorf("writing ~/%s was allowed", rel)
		}
	}
	// The parents exist on any machine that has used the tool; a command
	// cannot create them (only the cache directories below them are open).
	for _, parent := range []string{"go", ".cargo", ".rustup", "Library/Developer/Xcode", ".gradle", ".m2"} {
		if err := os.MkdirAll(filepath.Join(e.home, parent), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, rel := range open {
		path := filepath.Join(e.home, rel)
		e.mustRun(t, fmt.Sprintf("mkdir -p %q && echo x > %q", filepath.Dir(path), path))
		if !exists(path) {
			t.Errorf("~/%s is not writable", rel)
		}
	}
}

func TestSandboxLocalTLSConnectionWorksWithTheSecurityServicesDenied(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("SKIP-SANDBOX: go is not installed")
	}
	e := newSbxEnv(t, "tlsmod")
	writeFile(t, filepath.Join(e.root, "go.mod"), "module example.invalid/tls\n\ngo 1.21\n")
	writeFile(t, filepath.Join(e.root, "tls_test.go"), `package tls

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The server's own certificate is the trusted pool (server.Client()): the
// connection is a real TLS handshake and verification, on loopback.
func TestTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "secure") }))
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if string(b) != "secure" {
		t.Fatalf("body %q", b)
	}
}
`)
	if sandbox.Current().Keychain != sandbox.KeychainDeny {
		t.Fatal("the test needs the keychain denied")
	}
	res := e.run(t, "go test -count=1 ./... 2>&1", "timeout_ms", 300000)
	if res.IsError || !strings.Contains(res.Output, "ok") {
		t.Fatalf("go test with a local TLS server in the cage: %s", res.Output)
	}
}

// Review round 2: a write root that IS ~/.amadeus (a chat opened on the state
// directory, or an allowed root that wide) reopens the directory for its own
// files; the two things that hold credentials stay closed regardless.
func TestSandboxAWriteRootOnTheAmadeusDirectoryStillHidesSecretsAndRuntimeJSON(t *testing.T) {
	e := newSbxEnv(t, "root")
	state := filepath.Join(e.home, ".amadeus")
	if err := os.MkdirAll(filepath.Join(state, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(state, "secrets", "key"), "HIDDEN-secret")
	writeFile(t, filepath.Join(state, "runtime.json"), "HIDDEN-runtime")
	wd, err := NewWorkdir(state)
	if err != nil {
		t.Fatal(err)
	}
	in := &sbxEnv{base: e.base, root: state, home: e.home, tmp: e.tmp, wd: wd, bash: NewBash(wd)}
	in.mustRun(t, "echo ok > note.txt && cat note.txt") // the root itself is usable
	for _, rel := range []string{"secrets/key", "runtime.json"} {
		path := filepath.Join(state, rel)
		if res := in.run(t, fmt.Sprintf("cat %q", path)); !res.IsError || strings.Contains(res.Output, "HIDDEN-") {
			t.Errorf("%s was readable: %+v", rel, res)
		}
		if res := in.run(t, fmt.Sprintf("echo x >> %q", path)); !res.IsError {
			t.Errorf("%s was writable", rel)
		}
	}
}
