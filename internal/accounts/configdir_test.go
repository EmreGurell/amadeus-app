package accounts

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The derived directory is the answer whenever it exists, even when the
// record carries a path of its own - that record's path belongs to whichever
// machine ran the login, not necessarily this one.
func TestResolveConfigDirPrefersDerived(t *testing.T) {
	base := t.TempDir()
	derived := filepath.Join(base, "claude-1")
	if err := os.MkdirAll(derived, 0o700); err != nil {
		t.Fatal(err)
	}
	otherMachine := t.TempDir()

	got, err := ResolveConfigDir(base, Account{ID: "claude-1", ConfigPath: otherMachine})
	if err != nil {
		t.Fatalf("ResolveConfigDir: %v", err)
	}
	if got.Path != derived {
		t.Errorf("Path = %q, want %q", got.Path, derived)
	}
	if got.Legacy || got.Warning != "" {
		t.Errorf("Legacy/Warning = %v/%q, want false/empty", got.Legacy, got.Warning)
	}
}

// An install that predates the derived layout still has its credentials
// where the record says - so it keeps working, but says so out loud.
func TestResolveConfigDirFallsBackToLegacyWithWarning(t *testing.T) {
	base := t.TempDir() // no <base>/claude-1 in it
	legacy := t.TempDir()

	got, err := ResolveConfigDir(base, Account{ID: "claude-1", ConfigPath: legacy})
	if err != nil {
		t.Fatalf("ResolveConfigDir: %v", err)
	}
	if got.Path != legacy {
		t.Errorf("Path = %q, want %q", got.Path, legacy)
	}
	if !got.Legacy {
		t.Error("Legacy = false, want true")
	}
	if !strings.Contains(got.Warning, "claude-1") || !strings.Contains(got.Warning, legacy) {
		t.Errorf("Warning = %q, want it to name the account and the path", got.Warning)
	}
}

// A recorded path that isn't a usable directory on THIS machine is exactly
// the production bug: it must not be handed to a CLI.
func TestResolveConfigDirRejectsUnusableLegacyPath(t *testing.T) {
	base := t.TempDir()
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	for name, path := range map[string]string{
		"missing":     filepath.Join(t.TempDir(), "another-machine", "claude-1"),
		"not-a-dir":   file,
		"empty-value": "",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ResolveConfigDir(base, Account{ID: "claude-1", ConfigPath: path})
			if !errors.Is(err, ErrNoConfigDir) {
				t.Fatalf("err = %v, want ErrNoConfigDir", err)
			}
			if !strings.Contains(err.Error(), "claude-1") {
				t.Errorf("err = %v, want the account id named", err)
			}
		})
	}
}

// Two accounts never share a directory - the whole point of per-account
// isolation.
func TestResolveConfigDirIsolatesAccounts(t *testing.T) {
	base := t.TempDir()
	for _, id := range []string{"claude-1", "claude-2"} {
		if err := os.MkdirAll(filepath.Join(base, id), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	one, err := ResolveConfigDir(base, Account{ID: "claude-1"})
	if err != nil {
		t.Fatal(err)
	}
	two, err := ResolveConfigDir(base, Account{ID: "claude-2"})
	if err != nil {
		t.Fatal(err)
	}
	if one.Path == two.Path {
		t.Fatalf("both accounts resolved to %q", one.Path)
	}
}

// An id is a path component, never a path: a roster row must not be able to
// aim a config dir (or the login flow's MkdirAll) outside the base dir.
func TestConfigDirIDTraversalRejected(t *testing.T) {
	base := t.TempDir()
	bad := []string{"../escape", "..", ".", "a/b", `a\b`, "", "   ", "sub/../../etc"}

	for _, id := range bad {
		if err := ValidateAccountID(id); err == nil {
			t.Errorf("ValidateAccountID(%q) = nil, want error", id)
		}
		if _, err := DeriveConfigDir(base, id); err == nil {
			t.Errorf("DeriveConfigDir(%q) = nil error, want error", id)
		}
		// Even with a perfectly usable legacy path on the record, a rejected
		// id never falls through to it.
		if _, err := ResolveConfigDir(base, Account{ID: id, ConfigPath: base}); err == nil {
			t.Errorf("ResolveConfigDir(%q) = nil error, want error", id)
		}
	}
}

// Every resolved path is absolute. A relative one would follow whichever
// process read it - and the CLI subprocess, which runs in the request's
// workdir, is not the process that resolved it.
func TestConfigDirsAreAbsolute(t *testing.T) {
	gatewayHome := t.TempDir()
	t.Chdir(gatewayHome)

	derived, err := DeriveConfigDir("accounts", "claude-1")
	if err != nil {
		t.Fatalf("DeriveConfigDir: %v", err)
	}
	if want := filepath.Join(gatewayHome, "accounts", "claude-1"); derived != want {
		t.Errorf("derived = %q, want %q", derived, want)
	}

	if err := os.MkdirAll(filepath.Join(gatewayHome, "accounts", "claude-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveConfigDir("accounts", Account{ID: "claude-1"})
	if err != nil {
		t.Fatalf("ResolveConfigDir: %v", err)
	}
	if !filepath.IsAbs(got.Path) || got.Path != derived {
		t.Errorf("resolved = %q, want the absolute %q", got.Path, derived)
	}
}

// A relative config_path in the roster is anchored the same way.
func TestLegacyConfigDirIsAbsolute(t *testing.T) {
	gatewayHome := t.TempDir()
	t.Chdir(gatewayHome)
	if err := os.MkdirAll(filepath.Join(gatewayHome, "legacy-cfg"), 0o700); err != nil {
		t.Fatal(err)
	}

	got, err := ResolveConfigDir("accounts", Account{ID: "claude-1", ConfigPath: "legacy-cfg"})
	if err != nil {
		t.Fatalf("ResolveConfigDir: %v", err)
	}
	if !got.Legacy {
		t.Fatal("Legacy = false, want true")
	}
	if want := filepath.Join(gatewayHome, "legacy-cfg"); got.Path != want {
		t.Errorf("Path = %q, want %q", got.Path, want)
	}
	if !strings.Contains(got.Warning, got.Path) {
		t.Errorf("Warning = %q, want it to name the absolute path in use", got.Warning)
	}
}

// The login flow needs the path before the directory exists, and refuses to
// guess a base dir it was never given.
func TestDeriveConfigDirDoesNotRequireExistence(t *testing.T) {
	got, err := DeriveConfigDir("/base", "codex-1")
	if err != nil {
		t.Fatalf("DeriveConfigDir: %v", err)
	}
	if want := filepath.Join("/base", "codex-1"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	if _, err := DeriveConfigDir("", "codex-1"); err == nil {
		t.Error("empty base dir accepted, want error")
	}
}
