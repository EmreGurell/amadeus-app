package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/callerenv"
	"amadeus/internal/harness/sandbox"
)

// The Bash tool in the real Landlock cage: a chat's folder inside the gateway's
// closed state directory, as on a server.
func TestLinuxSandboxOfAChat(t *testing.T) {
	sandbox.Configure(sandbox.Config{Mode: sandbox.Strict})
	t.Cleanup(func() { sandbox.Configure(sandbox.Config{}) })
	if st, why := sandbox.Status(); st != sandbox.StateOn {
		t.Skipf("SKIP-SANDBOX: no cage can be built here: %s", why)
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, state := filepath.Join(base, "home"), filepath.Join(base, "state")
	scratch, accounts := filepath.Join(state, "workspaces"), filepath.Join(base, "accounts")
	mine := filepath.Join(scratch, "chat-1")
	secrets := []string{filepath.Join(state, "rooms.db"), filepath.Join(scratch, "chat-2", "x"), filepath.Join(accounts, "claude", "login"),
		filepath.Join(home, ".ssh", "id_ed25519"), filepath.Join(home, ".amadeus", "secrets", "t"), filepath.Join(home, ".netrc")}
	for _, p := range append(secrets, filepath.Join(mine, "own"), filepath.Join(home, ".cache", "x"), filepath.Join(home, ".gitconfig")) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("GIZLI"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	before := sandbox.CurrentProtection()
	sandbox.SetProtection(sandbox.Protection{Write: []string{accounts}, All: []string{accounts}})
	t.Cleanup(func() { sandbox.SetProtection(before) })
	wd, err := NewWorkdir(mine)
	if err != nil {
		t.Fatal(err)
	}
	wd.ProtectStateRootForWrites(state, scratch)
	bash := NewBash(wd)
	run := func(command string) Result {
		in, _ := json.Marshal(map[string]any{"command": command})
		return bash.Execute(callerenv.WithSession(context.Background(), "sbx"), in)
	}

	for _, c := range []string{
		"echo a > a && mkdir d && mv a d/ && cat d/a",
		"echo x > ~/.cache/y && echo x > /tmp/amadeus-cage-test && rm /tmp/amadeus-cage-test",
		"command -v git >/dev/null || exit 0; git init -q r && cd r && echo 1 > f && git add f && git -c user.name=t -c user.email=t@example.com commit -qm bir && git log --oneline",
	} {
		if r := run(c); r.IsError {
			t.Errorf("%s: %s", c, r.Output)
		}
	}
	for _, p := range secrets {
		if r := run("cat " + p); !r.IsError || strings.Contains(r.Output, "GIZLI") {
			t.Errorf("%s was readable: %s", p, r.Output)
		} else if !strings.Contains(r.Output, "[sandbox:") {
			t.Errorf("%s: no note: %s", p, r.Output)
		}
		if r := run("echo x >> " + p); !r.IsError {
			t.Errorf("%s was writable", p)
		}
	}
	if r := run("echo x > ~/.bashrc"); !r.IsError {
		t.Error("the home directory was writable")
	}
}
