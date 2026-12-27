package accounts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func codexHomeFixture(t *testing.T) (string, Account, string) {
	t.Helper()
	t.Setenv("S13_PRIVATE_TEST_VALUE", "should-not-reach-cli")
	base := t.TempDir()
	home := filepath.Join(base, "account")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("cli_auth_credentials_store = \"file\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	command := filepath.Join(base, "codex")
	if err := os.WriteFile(command, []byte("#!/bin/sh\n[ -z \"$S13_PRIVATE_TEST_VALUE\" ] || exit 1\nprintf 'codex-cli 0.160.1\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return base, Account{ID: "account", Brand: "codex", ConfigEnv: "CODEX_HOME", Command: command}, home
}

func TestCodexAgentHomesShareAuthAndSeparateState(t *testing.T) {
	base, acc, accountHome := codexHomeFixture(t)
	one, isolated, err := CodexAgentHome(base, acc, "agent-one", "")
	if err != nil || !isolated {
		t.Fatalf("first home: %v %v", isolated, err)
	}
	two, isolated, err := CodexAgentHome(base, acc, "agent-two", "")
	if err != nil || !isolated || one.Path == two.Path || one.Path == accountHome {
		t.Fatalf("second home: %v %v", isolated, err)
	}
	if err := os.WriteFile(filepath.Join(one.Path, "auth.json"), []byte("rotated"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(two.Path, "auth.json"))
	if err != nil || string(got) != "rotated" {
		t.Fatal("shared auth not updated")
	}
	got, err = os.ReadFile(filepath.Join(accountHome, "auth.json"))
	if err != nil || string(got) != "rotated" {
		t.Fatal("account auth not updated")
	}
}

func TestCodexAgentHomeResumeFallbackAndExistingSession(t *testing.T) {
	base, acc, accountHome := codexHomeFixture(t)
	home, _, err := CodexAgentHome(base, acc, "agent", "")
	if err != nil {
		t.Fatal(err)
	}
	id := "01234567-89ab-cdef-0123-456789abcdef"
	legacy, isolated, err := CodexAgentHome(base, acc, "agent", id)
	if err != nil || isolated || legacy.Path != accountHome {
		t.Fatalf("legacy fallback: %v %v", isolated, err)
	}
	sessionDir := filepath.Join(home.Path, "sessions", "2026", "10", "31")
	if err := os.MkdirAll(sessionDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessionDir, "rollout-2026-"+id+".jsonl"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	resumed, isolated, err := CodexAgentHome(base, acc, "agent", id)
	if err != nil || !isolated || resumed.Path != home.Path {
		t.Fatalf("agent resume: %v %v", isolated, err)
	}
	invalid, isolated, err := CodexAgentHome(base, acc, "agent", "../../outside")
	if err != nil || isolated || invalid.Path != accountHome {
		t.Fatal("unsafe session did not fall back")
	}
}

func TestCodexAgentHomeDefaultFileAndUnsupportedVersion(t *testing.T) {
	base, acc, accountHome := codexHomeFixture(t)
	if err := os.Remove(filepath.Join(accountHome, "config.toml")); err != nil {
		t.Fatal(err)
	}
	_, isolated, err := CodexAgentHome(base, acc, "agent", "")
	if err != nil || !isolated {
		t.Fatalf("default file mode: %v %v", isolated, err)
	}
	if err := os.WriteFile(acc.Command, []byte("#!/bin/sh\nprintf 'codex-cli 0.161.0\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	fallback, isolated, err := CodexAgentHome(base, acc, "agent", "")
	if err != nil || isolated || fallback.Path != accountHome {
		t.Fatal("unknown version must fall back")
	}
}

func TestCodexAgentHomeFallbackAndConflicts(t *testing.T) {
	base, acc, accountHome := codexHomeFixture(t)
	if err := os.WriteFile(filepath.Join(accountHome, "config.toml"), []byte("cli_auth_credentials_store = \"keyring\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fallback, isolated, err := CodexAgentHome(base, acc, "agent", "")
	if err != nil || isolated || fallback.Path != accountHome {
		t.Fatal("keyring must fall back")
	}
	if err := os.WriteFile(filepath.Join(accountHome, "config.toml"), []byte("cli_auth_credentials_store = \"file\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	home, _, err := CodexAgentHome(base, acc, "agent", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(home.Path, "auth.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home.Path, "auth.json"), []byte("conflict"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CodexAgentHome(base, acc, "agent", ""); err == nil || !strings.Contains(err.Error(), "conflicting") {
		t.Fatal("conflicting auth was accepted")
	}
}
