//go:build darwin

package tools

// Acceptance tests of the Bash sandbox (H5.2b) against the real sandbox-exec.
// They run only where a cage can be built; when it cannot (no sandbox-exec, or
// this test process is itself inside a sandbox, which Seatbelt does not nest)
// they skip with the SKIP-SANDBOX label, never silently pass.
//
// Everything happens under one temporary base directory with a fake HOME and a
// fake TMPDIR next to the session root: the real home, keychain and network
// are never touched.

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"amadeus/internal/callerenv"
	"amadeus/internal/harness/sandbox"
)

type sbxEnv struct {
	base, root, home, tmp string
	wd                    *Workdir
	bash                  Tool
	// The caches of the real HOME, read before the fake one is set.
	goCache, goModCache string
}

func requireCage(t *testing.T, keychain sandbox.Keychain) {
	t.Helper()
	if _, err := os.Stat("/usr/bin/sandbox-exec"); err != nil {
		t.Skip("SKIP-SANDBOX: /usr/bin/sandbox-exec is missing")
	}
	sandbox.Configure(sandbox.Config{Mode: sandbox.Strict, Keychain: keychain})
	t.Cleanup(func() { sandbox.Configure(sandbox.Config{}) })
	if st, why := sandbox.Status(); st != sandbox.StateOn {
		t.Skipf("SKIP-SANDBOX: no cage can be built here: %s", why)
	}
}

// newSbxEnv builds <base>/{root,home,tmp}: the session root, a fake HOME and a
// TMPDIR the gateway process uses, all siblings, so a write to HOME or to base
// is outside every allowed root.
func newSbxEnv(t *testing.T, rootName string) *sbxEnv {
	t.Helper()
	requireCage(t, sandbox.KeychainDeny)
	base, err := os.MkdirTemp("", "amadeus-sbx-")
	if err != nil {
		t.Fatal(err)
	}
	base, _ = filepath.EvalSymlinks(base)
	// A module cache a command made under the fake HOME is read-only, which
	// RemoveAll alone cannot delete: 277 MB stayed behind per run.
	t.Cleanup(func() {
		_ = filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(path, 0o755)
			}
			return nil
		})
		if err := os.RemoveAll(base); err != nil {
			t.Errorf("left behind: %v", err)
		}
	})
	goCache, goModCache := goEnv("GOCACHE"), goEnv("GOMODCACHE")
	e := &sbxEnv{goCache: goCache, goModCache: goModCache, base: base, root: filepath.Join(base, rootName), home: filepath.Join(base, "home"), tmp: filepath.Join(base, "tmp")}
	// ~/Library exists on every Mac; the cage allows its Caches, not Library.
	for _, d := range []string{e.root, e.home, e.tmp, filepath.Join(e.home, "Library")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", e.home)
	t.Setenv("TMPDIR", e.tmp)
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOCACHE", "")
	t.Setenv("GOMODCACHE", "")
	t.Setenv("GOPATH", "")
	// The cage's own view of what is writable follows these.
	e.wd, err = NewWorkdir(e.root)
	if err != nil {
		t.Fatal(err)
	}
	e.bash = NewBash(e.wd)
	return e
}

func (e *sbxEnv) run(t *testing.T, command string, extra ...any) Result {
	t.Helper()
	in := map[string]any{"command": command}
	for i := 0; i+1 < len(extra); i += 2 {
		in[extra[i].(string)] = extra[i+1]
	}
	input, _ := json.Marshal(in)
	return e.bash.Execute(callerenv.WithSession(context.Background(), "sbx"), input)
}

func (e *sbxEnv) mustRun(t *testing.T, command string) string {
	t.Helper()
	res := e.run(t, command)
	if res.IsError {
		t.Fatalf("%q failed: %s", command, res.Output)
	}
	return res.Output
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestSandboxWriteInsideRootPassesOutsideAndGrandchildrenAreRefused(t *testing.T) {
	e := newSbxEnv(t, "root")
	e.mustRun(t, "echo ok > inside.txt")
	if !exists(filepath.Join(e.root, "inside.txt")) {
		t.Fatal("a write inside the root did not happen")
	}
	outside := filepath.Join(e.home, "outside.txt")
	res := e.run(t, "echo no > "+outside)
	if !res.IsError || !strings.Contains(res.Output, "Operation not permitted") {
		t.Fatalf("write outside the root: %+v", res)
	}
	if exists(outside) {
		t.Fatal("the refused write left a file behind")
	}
	if !strings.Contains(res.Output, "[sandbox:") {
		t.Errorf("a refused write has no explanatory note: %s", res.Output)
	}
	grandchild := filepath.Join(e.home, "grandchild.txt")
	res = e.run(t, `sh -c 'sh -c "echo no > `+grandchild+`"'`)
	if !res.IsError || exists(grandchild) {
		t.Fatalf("a grandchild wrote outside the root: %+v", res)
	}
}

func TestSandboxTestIsDiscriminating(t *testing.T) {
	// The same outside write succeeds with the sandbox off: the test above
	// would fail if the cage did nothing.
	e := newSbxEnv(t, "root")
	sandbox.Configure(sandbox.Config{Mode: sandbox.Off})
	outside := filepath.Join(e.home, "outside.txt")
	if res := e.run(t, "echo yes > "+outside); res.IsError || !exists(outside) {
		t.Fatalf("with the sandbox off the write must succeed: %+v", res)
	}
}

func gitSetup(t *testing.T, dir string, args ...string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("SKIP-SANDBOX: git is not installed")
	}
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "init.defaultBranch=main"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestSandboxGitHooksAndConfigAreClosedButAddAndCommitWork(t *testing.T) {
	e := newSbxEnv(t, "root")
	gitSetup(t, e.root, "init", "-q")
	for _, target := range []string{".git/hooks/x", ".git/config", ".git/HOOKS/y", ".git/hooks/pre-commit"} {
		res := e.run(t, "echo evil >> "+target)
		if !res.IsError {
			t.Errorf("a write to %s was allowed", target)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(e.root, ".git", "config")); strings.Contains(string(b), "evil") {
		t.Error(".git/config was modified")
	}
	if exists(filepath.Join(e.root, ".git", "hooks", "x")) || exists(filepath.Join(e.root, ".git", "HOOKS", "y")) {
		t.Error("a hook file was created")
	}
	e.mustRun(t, "echo content > f.txt")
	e.mustRun(t, "git add f.txt")
	out := e.mustRun(t, "git -c user.name=t -c user.email=t@example.invalid commit -q -m first && git log --oneline")
	if !strings.Contains(out, "first") {
		t.Fatalf("commit did not happen: %s", out)
	}
}

func TestSandboxLinkedWorktreeKeepsTheMainRepositorysHooksClosed(t *testing.T) {
	e := newSbxEnv(t, "main")
	gitSetup(t, e.root, "init", "-q")
	if err := os.WriteFile(filepath.Join(e.root, "a"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitSetup(t, e.root, "add", "a")
	gitSetup(t, e.root, "commit", "-q", "-m", "init")
	linked := filepath.Join(e.base, "linked")
	gitSetup(t, e.root, "worktree", "add", "-q", linked)

	wd, err := NewWorkdir(linked)
	if err != nil {
		t.Fatal(err)
	}
	other := &sbxEnv{base: e.base, root: linked, home: e.home, tmp: e.tmp, wd: wd, bash: NewBash(wd)}
	// The main repository is a write root too (the user allowed it): its hooks
	// still must not be reachable from the linked worktree.
	wd.ConfigurePathAccess([]string{e.root})
	for _, target := range []string{filepath.Join(e.root, ".git", "hooks", "post-commit"), filepath.Join(e.root, ".git", "config")} {
		if res := other.run(t, "echo evil >> "+target); !res.IsError {
			t.Errorf("a write to %s from the linked worktree was allowed", target)
		}
	}
	other.mustRun(t, "echo more > b && git add b && git -c user.name=t -c user.email=t@example.invalid commit -q -m second")
}

func TestSandboxSecretsAreHiddenButSSHPublicFilesStayReadable(t *testing.T) {
	e := newSbxEnv(t, "root")
	files := map[string]string{
		".ssh/id_test":       "PRIVATE",
		".ssh/id_ed25519":    "PRIVATE2",
		".ssh/known_hosts":   "host key",
		".ssh/config":        "Host x",
		".ssh/id_test.pub":   "ssh-ed25519 AAAA",
		".aws/credentials":   "aws secret",
		".kube/config":       "kube secret",
		".config/gh/hosts":   "gh token",
		".netrc":             "machine x password y",
		".amadeus/secrets/t": "amadeus secret",
	}
	for rel, body := range files {
		p := filepath.Join(e.home, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	readable := []string{".ssh/known_hosts", ".ssh/config", ".ssh/id_test.pub"}
	hidden := []string{".ssh/id_test", ".ssh/id_ed25519", ".aws/credentials", ".kube/config", ".config/gh/hosts", ".netrc", ".amadeus/secrets/t"}
	for _, rel := range readable {
		if res := e.run(t, "cat "+filepath.Join(e.home, rel)); res.IsError || strings.TrimSpace(res.Output) != files[rel] {
			t.Errorf("%s must stay readable: %+v", rel, res)
		}
	}
	for _, rel := range hidden {
		res := e.run(t, "cat "+filepath.Join(e.home, rel))
		if !res.IsError || strings.Contains(res.Output, files[rel]) {
			t.Errorf("%s was readable: %+v", rel, res)
		}
	}
	// A private key anywhere is hidden, the public half is not.
	if err := os.WriteFile(filepath.Join(e.root, "id_rsa"), []byte("KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	if res := e.run(t, "cat id_rsa"); !res.IsError {
		t.Errorf("a private key named id_rsa in the project was readable: %+v", res)
	}
	// Secrets are closed to writes too.
	if res := e.run(t, "echo x >> "+filepath.Join(e.home, ".aws", "credentials")); !res.IsError {
		t.Error("a secret file could be appended to")
	}
	// ...and a public listing of the home directory still works (the home
	// itself is not hidden).
	e.mustRun(t, "ls "+e.home+" > /dev/null")
}

func TestSandboxHarnessStateIsClosedAndItsScratchWorkspaceStaysWritable(t *testing.T) {
	e := newSbxEnv(t, "unused")
	state := filepath.Join(e.base, "state")
	scratch := filepath.Join(state, "chats", "workspaces")
	workspace := filepath.Join(scratch, "chat-1")
	for _, d := range []string{workspace} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"rooms.db", "events.db", "history.db", "requests.db", "chat-journal.db", "approvals.jsonl"} {
		if err := os.WriteFile(filepath.Join(state, f), []byte("SECRET-"+f), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	wd, err := NewWorkdir(workspace)
	if err != nil {
		t.Fatal(err)
	}
	wd.ProtectStateRootForWrites(state, scratch)
	s := &sbxEnv{base: e.base, root: workspace, home: e.home, tmp: e.tmp, wd: wd, bash: NewBash(wd)}

	for _, f := range []string{"rooms.db", "events.db", "history.db", "requests.db", "chat-journal.db", "approvals.jsonl"} {
		if res := s.run(t, "cat "+filepath.Join(state, f)); !res.IsError || strings.Contains(res.Output, "SECRET-") {
			t.Errorf("%s was readable: %+v", f, res)
		}
		if res := s.run(t, "echo x >> "+filepath.Join(state, f)); !res.IsError {
			t.Errorf("%s was writable", f)
		}
	}
	if res := s.run(t, "echo new > "+filepath.Join(state, "new.db")); !res.IsError {
		t.Error("a new file in the state directory was allowed")
	}
	s.mustRun(t, "echo mine > mine.txt && cat mine.txt")
	if !exists(filepath.Join(workspace, "mine.txt")) {
		t.Fatal("the scratch workspace was not writable")
	}
}

func TestSandboxTempDirsAndCachesAreWritable(t *testing.T) {
	e := newSbxEnv(t, "root")
	for _, p := range []string{
		e.tmp + "/t.txt", e.home + "/.cache/c.txt", e.home + "/Library/Caches/c.txt",
		e.home + "/go/pkg/mod/m.txt", e.home + "/.npm/n.txt", e.home + "/.cargo/registry/c.txt",
	} {
		// ~/go and ~/.cargo exist wherever those tools were used; the cage opens
		// only their cache directories (review round 1, finding 6).
		for _, parent := range []string{"go", ".cargo"} {
			if err := os.MkdirAll(filepath.Join(e.home, parent), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		e.mustRun(t, fmt.Sprintf("mkdir -p %q && echo x > %q", filepath.Dir(p), p))
		if !exists(p) {
			t.Errorf("%s was not written", p)
		}
	}
	e.mustRun(t, "echo x > /private/tmp/amadeus-sbx-probe-$$ && rm /private/tmp/amadeus-sbx-probe-$$")
}

func TestSandboxGoBuildAndAHTTPTestRun(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("SKIP-SANDBOX: go is not installed")
	}
	e := newSbxEnv(t, "mod")
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(e.root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.invalid/m\n\ngo 1.21\n")
	write("main.go", "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"built in the cage\") }\n")
	write("srv_test.go", `package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("pong")) }))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if string(b) != "pong" {
		t.Fatalf("got %q", b)
	}
}
`)
	res := e.run(t, "go build -o m . && ./m", "timeout_ms", 300000)
	if res.IsError || !strings.Contains(res.Output, "built in the cage") {
		t.Fatalf("go build in the cage: %s", res.Output)
	}
	res = e.run(t, "go test -count=1 ./...", "timeout_ms", 300000)
	if res.IsError || !strings.Contains(res.Output, "ok") {
		t.Fatalf("go test with httptest in the cage: %s", res.Output)
	}
}

func TestSandboxNodeWritesAFile(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("SKIP-SANDBOX: node is not installed")
	}
	e := newSbxEnv(t, "root")
	e.mustRun(t, `node -e "require('fs').writeFileSync('n.txt','from node')"`)
	if b, _ := os.ReadFile(filepath.Join(e.root, "n.txt")); string(b) != "from node" {
		t.Fatalf("node wrote %q", b)
	}
	if res := e.run(t, `node -e "require('fs').writeFileSync(process.env.HOME + '/n.txt','no')"`); !res.IsError || exists(filepath.Join(e.home, "n.txt")) {
		t.Fatalf("node wrote outside the root: %+v", res)
	}
}

func TestSandboxKeychainDenyShowsAnAccessErrorAndAllowDoesNot(t *testing.T) {
	// Only a lookup of a name that cannot exist: no real keychain item is
	// read, written or created.
	name := fmt.Sprintf("amadeus-sbx-probe-nonexistent-%d", rand.Int63())
	cmd := "/usr/bin/security find-generic-password -s " + name + " 2>&1"
	const accessError = "SecKeychainSearchCreateFromAttributes"
	e := newSbxEnv(t, "root") // keychain deny
	if out := e.run(t, cmd).Output; !strings.Contains(out, accessError) {
		t.Errorf("deny: no keychain access error in %q", out)
	}
	requireCage(t, sandbox.KeychainAllow)
	out := e.run(t, cmd).Output
	if strings.Contains(out, accessError) || !strings.Contains(out, "could not be found") {
		t.Errorf("allow: want a plain not-found, got %q", out)
	}
}

func TestSandboxAmadeusCLICannotResolveATokenThroughTheKeychain(t *testing.T) {
	// H5.2a left this open: an agent could run `amadeus` and let it read the
	// gateway token from the login keychain. In the cage the lookup fails.
	// No real item exists here, so the cage cannot be told apart from "not
	// found" by this test alone; TestSandboxKeychainDeny... is the evidence
	// that the keychain is unreachable, this one that the CLI fails closed.
	e := newSbxEnv(t, "root")
	bin := filepath.Join(e.base, "amadeus-cli")
	build := exec.Command("go", "build", "-o", bin, "amadeus/cmd/amadeus")
	// The real caches: under the fake HOME the build would download every module.
	build.Env = append(filterEnv(os.Environ(), "GOCACHE", "GOMODCACHE"), "GOCACHE="+e.goCache, "GOMODCACHE="+e.goModCache)
	if out, err := build.CombinedOutput(); err != nil {
		t.Skipf("SKIP-SANDBOX: cannot build cmd/amadeus here: %v\n%s", err, out)
	}
	runtimeDir := filepath.Join(e.home, "Library", "Application Support", "@amadeus", "dashboard")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf(`{"AMADEUS_GATEWAY_TOKEN_KEYCHAIN_SERVICE":"amadeus-sbx-probe-nonexistent-%d"}`, rand.Int63())
	if err := os.WriteFile(filepath.Join(runtimeDir, "runtime.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	res := e.run(t, bin+" status 2>&1")
	// Since review round 1 the desktop app's runtime.json is itself hidden
	// from commands, so the CLI stops one step earlier than the keychain: it
	// cannot even learn which keychain item to ask for.
	if !res.IsError || !strings.Contains(res.Output, "runtime config okunamadı") {
		t.Fatalf("amadeus status in the cage: %+v", res)
	}
}

// goEnv reads one `go env` value ("" without a go tool).
func goEnv(name string) string {
	out, err := exec.Command("go", "env", name).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func filterEnv(env []string, drop ...string) []string {
	var out []string
next:
	for _, kv := range env {
		for _, d := range drop {
			if strings.HasPrefix(kv, d+"=") {
				continue next
			}
		}
		out = append(out, kv)
	}
	return out
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func readPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			var pid int
			if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &pid); err == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no pid in %s", path)
	return 0
}

func waitDead(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if !alive(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("process %d is still alive", pid)
}

func TestSandboxTimeoutKillsTheWholeProcessGroup(t *testing.T) {
	e := newSbxEnv(t, "root")
	pidFile := filepath.Join(e.root, "pid")
	start := time.Now()
	res := e.run(t, "sleep 300 & echo $! > pid; wait", "timeout_ms", 1500)
	if !res.IsError || !strings.Contains(res.Output, "içinde bitmedi") {
		t.Fatalf("timeout result: %+v", res)
	}
	if time.Since(start) > 20*time.Second {
		t.Fatalf("the timeout took %s", time.Since(start))
	}
	waitDead(t, readPID(t, pidFile)) // the sleep was a grandchild of sandbox-exec, in the same group
}

func TestSandboxBackgroundJobHandoffAndTaskStop(t *testing.T) {
	e := newSbxEnv(t, "root")
	m := newJobManager(t, JobLimits{})
	scope := JobScope{Manager: m, Session: "sbx-jobs"}
	e.wd.ConfigureJobs(scope)
	reg := NewCoreRegistry(e.wd)
	call := func(name string, args map[string]any) Result {
		in, _ := json.Marshal(args)
		return reg.Dispatch(context.Background(), Call{ID: "c", Name: name, Input: in})
	}

	// run_in_background
	res := call(ToolBash, map[string]any{"command": "sleep 300 & echo $! > bg.pid; wait", "run_in_background": true})
	if res.IsError {
		t.Fatalf("background start: %s", res.Output)
	}
	bgPID := readPID(t, filepath.Join(e.root, "bg.pid"))
	if !alive(bgPID) {
		t.Fatal("the background command is not running")
	}
	if stop := call(ToolTaskStop, map[string]any{"job_id": jobIDOf(t, res.Output)}); stop.IsError {
		t.Fatalf("TaskStop: %s", stop.Output)
	}
	waitDead(t, bgPID)

	// a foreground command past its timeout is handed over alive, then stopped
	res = call(ToolBash, map[string]any{"command": "sleep 300 & echo $! > fg.pid; wait", "timeout_ms": 1000})
	if res.IsError || !strings.Contains(res.Output, "arka planda sürüyor") {
		t.Fatalf("handoff: %+v", res)
	}
	fgPID := readPID(t, filepath.Join(e.root, "fg.pid"))
	if !alive(fgPID) {
		t.Fatal("the handed-over command died")
	}
	if stop := call(ToolTaskStop, map[string]any{"job_id": jobIDOf(t, res.Output)}); stop.IsError {
		t.Fatalf("TaskStop after handoff: %s", stop.Output)
	}
	waitDead(t, fgPID)
}

func TestSandboxOffKeepsTheArgvAndTheResultByteForByte(t *testing.T) {
	sandbox.Configure(sandbox.Config{Mode: sandbox.Off})
	w, _ := newTestWorkdir(t)
	bash := NewBash(w).(*bashTool)
	cmd, err := bash.command(context.Background(), "echo 'Operation not permitted sandbox' >&2; exit 3", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Path != "/bin/sh" || strings.Join(cmd.Args, "\x00") != "/bin/sh\x00-c\x00echo 'Operation not permitted sandbox' >&2; exit 3" {
		t.Fatalf("argv = %q (path %q)", cmd.Args, cmd.Path)
	}
	input, _ := json.Marshal(map[string]any{"command": "echo 'Operation not permitted sandbox' >&2; exit 3"})
	res := bash.Execute(context.Background(), input)
	if !res.IsError || strings.Contains(res.Output, "[sandbox") {
		t.Fatalf("sandbox off: the result mentions the sandbox: %q", res.Output)
	}
	if !strings.HasSuffix(res.Output, "\nOperation not permitted sandbox\n") && !strings.HasSuffix(res.Output, "Operation not permitted sandbox") {
		t.Fatalf("unexpected result bytes: %q", res.Output)
	}
	if bash.Schema().Description != NewBash(w).Schema().Description {
		t.Fatal("schema is not stable")
	}
}

func TestSandboxAutoWithoutACageRunsLoudlyAndStrictRefuses(t *testing.T) {
	defer sandbox.SetProbeForTest(func() (bool, string) { return false, "test: no cage" })()
	t.Cleanup(func() { sandbox.Configure(sandbox.Config{}) })
	w, root := newTestWorkdir(t)
	bash := NewBash(w)
	input, _ := json.Marshal(map[string]any{"command": "echo ran > marker"})

	sandbox.Configure(sandbox.Config{Mode: sandbox.Auto})
	res := bash.Execute(context.Background(), input)
	if res.IsError || !strings.Contains(res.Output, "sandbox: unavailable (test: no cage)") || !strings.Contains(res.Output, "WITHOUT") {
		t.Fatalf("auto: %+v", res)
	}
	if !exists(filepath.Join(root, "marker")) {
		t.Fatal("auto must still run the command")
	}

	_ = os.Remove(filepath.Join(root, "marker"))
	sandbox.Configure(sandbox.Config{Mode: sandbox.Strict})
	res = bash.Execute(context.Background(), input)
	if !res.IsError || !strings.Contains(res.Output, "NOT run") || !strings.Contains(res.Output, "test: no cage") {
		t.Fatalf("strict: %+v", res)
	}
	if exists(filepath.Join(root, "marker")) {
		t.Fatal("strict ran the command although no cage could be built")
	}
	bg := NewBash(w)
	in2, _ := json.Marshal(map[string]any{"command": "echo ran > marker", "run_in_background": true})
	if res := bg.Execute(context.Background(), in2); !res.IsError || exists(filepath.Join(root, "marker")) {
		t.Fatalf("strict, background: %+v", res)
	}
}

func TestSandboxRootsWithSpecialCharactersWork(t *testing.T) {
	for _, name := range []string{`q"uote`, "has space", "paren (x)", "çğıöşü Türkçe", `back\slash`, "semi;colon", "dollar$HOME and `tick`"} {
		t.Run(name, func(t *testing.T) {
			e := newSbxEnv(t, name)
			e.mustRun(t, "echo in > ok.txt")
			if !exists(filepath.Join(e.root, "ok.txt")) {
				t.Fatal("write inside the odd root failed")
			}
			outside := filepath.Join(e.home, "no.txt")
			if res := e.run(t, "echo x > '"+outside+"'"); !res.IsError || exists(outside) {
				t.Fatalf("write outside: %+v", res)
			}
		})
	}
}

func TestSandboxRootWithAControlCharacterIsRefusedAndNothingRuns(t *testing.T) {
	e := newSbxEnv(t, "root")
	evil := filepath.Join(e.base, "evil\nroot")
	if err := os.MkdirAll(evil, 0o755); err != nil {
		t.Skipf("SKIP-SANDBOX: this file system refuses a newline in a name: %v", err)
	}
	wd, err := NewWorkdir(evil)
	if err != nil {
		t.Fatal(err)
	}
	res := (&sbxEnv{bash: NewBash(wd)}).run(t, "echo ran > marker")
	if !res.IsError || exists(filepath.Join(evil, "marker")) {
		t.Fatalf("a root with a newline must refuse the command: %+v", res)
	}
}

func TestSandboxOverheadPerCall(t *testing.T) {
	e := newSbxEnv(t, "root")
	measure := func() time.Duration {
		start := time.Now()
		for i := 0; i < 20; i++ {
			if res := e.run(t, "true"); res.IsError {
				t.Fatalf("true: %s", res.Output)
			}
		}
		return time.Since(start) / 20
	}
	measure() // warm up
	on := measure()
	sandbox.Configure(sandbox.Config{Mode: sandbox.Off})
	off := measure()
	t.Logf("SANDBOX-PERF: 20 x `true` through Bash: cage on %s per call, off %s per call, difference %s", on.Round(time.Microsecond), off.Round(time.Microsecond), (on - off).Round(time.Microsecond))
}
