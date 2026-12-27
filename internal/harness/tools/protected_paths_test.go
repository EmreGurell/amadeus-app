package tools

// H5.1e: the one table of protected paths. The file tools and the approval
// gate read the same rows; these tests pin the table's shape, the matching
// rules (boundaries, home, case) and the new secret rows in the file tools.
// Home is faked with t.Setenv("HOME", …); no real home directory is touched.

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestProtectedPathTableShape(t *testing.T) {
	rows := ProtectedPaths()
	seen := map[string]bool{}
	for _, r := range rows {
		if r.ID == "" || r.Reason == "" {
			t.Errorf("row %+v lacks an id or a reason", r)
		}
		if seen[r.ID] {
			t.Errorf("duplicate id %q", r.ID)
		}
		seen[r.ID] = true
		if r.Class != PathSecret && r.Class != PathProtected && r.Class != PathReadAsk {
			t.Errorf("row %q has class %q", r.ID, r.Class)
		}
		if r.WriteDenied && r.Class != PathProtected {
			t.Errorf("row %q: write refusal is a protected-class property", r.ID)
		}
	}
	for _, id := range []string{
		// secret, carried over unchanged
		"ssh", "aws", "gnupg", "secrets", "private-key", "project-secret", "amadeus-secrets", "library",
		// secret, new in H5.1e
		"kube", "docker-config", "gh-config", "gcloud-config", "netrc", "git-credentials", "pypirc",
		// protected
		"git", "shell-rc", "gitconfig", "agent-config", "mcp-json", "amadeus-permissions", "harness-state",
		// read_ask, K4
		"project-env",
	} {
		if !seen[id] {
			t.Errorf("table has no row %q", id)
		}
	}
	if r, ok := ProtectedPathByID("amadeus-permissions"); !ok || !r.WriteDenied {
		t.Fatalf("amadeus-permissions = %+v, want a write-refused row", r)
	}
	if r, ok := ProtectedPathByID("git"); !ok || r.WriteDenied || r.Class != PathProtected {
		t.Fatalf("git = %+v, want a protected row that asks", r)
	}
}

func fakeHome(t *testing.T) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	return home
}

func TestProtectedPathForMatchesRowsAndBoundaries(t *testing.T) {
	home := fakeHome(t)
	ctx := PathContext{Homes: []string{home}}
	cases := []struct {
		path string
		id   string // "" = not protected
	}{
		{home + "/.ssh/id_rsa", "ssh"},
		{home + "/.ssh", "ssh"},
		{"/tmp/x/.ssh/id_rsa", "ssh"}, // the component rule: every component, as today
		{home + "/.sshx/a", ""},
		{home + "/.ssh_backup/a", ""},
		{home + "/.awsome", ""},
		{home + "/.aws/credentials", "aws"},
		{home + "/.kube/config", "kube"},
		{home + "/.kube", "kube"},
		{home + "/.kubex/config", ""},
		{"/srv/.kube/config", ""}, // home rows are anchored at home
		{home + "/.docker/config.json", "docker-config"},
		{home + "/.docker/other.json", ""},
		{home + "/.config/gh/hosts.yml", "gh-config"},
		{home + "/.config/ghx", ""},
		{home + "/.config/gcloud/credentials.db", "gcloud-config"},
		{home + "/.netrc", "netrc"},
		{home + "/.git-credentials", "git-credentials"},
		{home + "/.pypirc", "pypirc"},
		{home + "/.amadeus/secrets/token", "amadeus-secrets"},
		{home + "/.amadeus/secretsx", ""},
		{home + "/Library/Keychains/x", ""}, // Library only guards access roots
		{"/w/repo/.git/hooks/pre-commit", "git"},
		{"/w/repo/.git", "git"},
		{"/w/repo/.gitignore", ""},
		{"/w/repo/.github/workflows/x.yml", ""},
		{home + "/.zshrc", "shell-rc"},
		{home + "/.bash_profile", "shell-rc"},
		{"/w/repo/.zshrc", ""}, // shell start-up files count in home only
		{home + "/.gitconfig", "gitconfig"},
		{"/w/repo/.claude/settings.json", "agent-config"},
		{home + "/.claude/settings.json", "agent-config"},
		{"/w/repo/.codex/config.toml", "agent-config"},
		{"/w/repo/.mcp.json", "mcp-json"},
		{"/w/repo/.mcp.json.bak", ""},
		{"/w/repo/a/id_ed25519", "private-key"},
		{"/w/repo/a/id_ed25519.pub", ""},
		{"/w/repo/.ssh/.git/config", "ssh"}, // secret rows come first
	}
	for _, tc := range cases {
		got, ok := ProtectedPathFor(tc.path, ctx)
		if tc.id == "" {
			if ok {
				t.Errorf("%s: matched %q, want nothing", tc.path, got.ID)
			}
			continue
		}
		if !ok || got.ID != tc.id {
			t.Errorf("%s: got %q (%v), want %q", tc.path, got.ID, ok, tc.id)
		}
	}
}

// The project secret names keep today's split: only outside every root the
// context names (a granted root), never inside the session root.
func TestProtectedPathForProjectSecretsOnlyOutsideTheRoot(t *testing.T) {
	home := fakeHome(t)
	root := filepath.Join(home, "proj")
	inside := PathContext{Homes: []string{home}, Roots: []string{root}}
	for _, p := range []string{root + "/sub/.npmrc", root + "/cert.pem", root + "/credentials.json"} {
		if got, ok := ProtectedPathFor(p, inside); ok {
			t.Errorf("%s inside the root matched %q", p, got.ID)
		}
	}
	// K4: inside the root an environment file is no secret, but reading it
	// asks (project-env, TestProtectedPathForEnvInsideTheRootIsReadAsk).
	if got, ok := ProtectedPathFor(root+"/.env", inside); !ok || got.ID != "project-env" {
		t.Errorf(".env inside the root: got %q (%v), want project-env", got.ID, ok)
	}
	for _, p := range []string{"/elsewhere/.env", "/elsewhere/.npmrc", home + "/other/.env.local"} {
		if got, ok := ProtectedPathFor(p, inside); !ok || got.ID != "project-secret" {
			t.Errorf("%s outside the root: got %q (%v), want project-secret", p, got.ID, ok)
		}
	}
	if _, ok := ProtectedPathFor("/elsewhere/.env.example", inside); ok {
		t.Error(".env.example is not a secret")
	}
}

func TestProtectedPathForCase(t *testing.T) {
	home := fakeHome(t)
	ctx := PathContext{Homes: []string{home}}
	// Component rows fold case on every platform, like SecretPath today.
	if got, ok := ProtectedPathFor(home+"/.SSH/id_rsa", ctx); !ok || got.ID != "ssh" {
		t.Errorf(".SSH: got %q (%v)", got.ID, ok)
	}
	if got, ok := ProtectedPathFor("/w/.GIT/config", ctx); !ok || got.ID != "git" {
		t.Errorf(".GIT: got %q (%v)", got.ID, ok)
	}
	// Home rows compare like every other path of the package: folded on
	// darwin and windows, exact elsewhere.
	got, ok := ProtectedPathFor(home+"/.KUBE/config", ctx)
	fold := runtime.GOOS == "darwin" || runtime.GOOS == "windows"
	if fold && (!ok || got.ID != "kube") {
		t.Errorf("darwin .KUBE: got %q (%v), want kube", got.ID, ok)
	}
	if !fold && ok {
		t.Errorf("%s .KUBE: matched %q, want an exact comparison", runtime.GOOS, got.ID)
	}
}

// Acceptance 5: the new secret rows are refused by the file tools, read and
// write, even with home as the workdir; ordinary home files stay readable.
func TestNewSecretRowsInTheFileTools(t *testing.T) {
	home := fakeHome(t)
	for _, f := range []string{".kube/config", ".docker/config.json", ".config/gh/hosts.yml", ".config/gcloud/x",
		".netrc", ".git-credentials", ".pypirc", ".amadeus/secrets/k", ".zshrc"} {
		p := filepath.Join(home, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	wd, err := NewWorkdir(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{".kube/config", ".docker/config.json", ".config/gh/hosts.yml", ".config/gcloud/x",
		".netrc", ".git-credentials", ".pypirc", ".amadeus/secrets/k"} {
		if _, err := wd.Resolve(f); !errors.Is(err, ErrSecretPath) {
			t.Errorf("Read %s: err = %v, want ErrSecretPath", f, err)
		}
		if _, err := wd.ResolveForCreate(f); !errors.Is(err, ErrSecretPath) {
			t.Errorf("Write %s: err = %v, want ErrSecretPath", f, err)
		}
		if _, err := wd.Resolve(filepath.Join(home, f)); !errors.Is(err, ErrSecretPath) {
			t.Errorf("Read absolute %s: err = %v, want ErrSecretPath", f, err)
		}
	}
	if _, err := wd.Resolve(".zshrc"); err != nil {
		t.Errorf("Read .zshrc: %v (reading a protected-class file is free)", err)
	}
	// The access-root guard is unchanged: these six (and home, and /) only.
	// Roots reach it resolved (validateAccessRoot).
	if home, err = filepath.EvalSymlinks(home); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".ssh", ".aws", ".gnupg", "Library", ".amadeus/secrets", ".secrets"} {
		if err := forbiddenAccessRoot(filepath.Join(home, name)); err == nil {
			t.Errorf("access root %s was not refused", name)
		}
	}
	if err := os.MkdirAll(filepath.Join(home, "code", "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := forbiddenAccessRoot(filepath.Join(home, "code", "repo")); err != nil {
		t.Errorf("an ordinary root was refused: %v", err)
	}
	if err := forbiddenAccessRoot(filepath.Join(home, ".config")); err != nil {
		t.Errorf("~/.config as a root: %v (new rows refuse the files, not the root)", err)
	}
}
