package accounts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExistingAccountsKeepWorking is the compatibility guarantee for Amadeus#20:
// accounts.yaml as it exists today, with no auth field anywhere, must load and
// behave exactly as before.
func TestExistingAccountsKeepWorking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.yaml")
	yaml := `accounts:
  - id: claude-1
    brand: claude
    config_env: CLAUDE_CONFIG_DIR
    config_path: /tmp/claude-1
    command: claude
    active: true
  - id: ollama-qwen3-8b
    brand: ollama
    command: ollama
    model: qwen3:8b
    local: true
    active: true
`
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}

	table, err := Load(path)
	if err != nil {
		t.Fatalf("existing accounts.yaml no longer loads: %v", err)
	}
	if table.Len() != 2 {
		t.Fatalf("Len = %d, want 2", table.Len())
	}

	acc, _ := table.Resolve("claude-1")
	if acc.EffectiveAuth() != AuthSubscriptionCLI {
		t.Fatalf("EffectiveAuth = %q, want %q for an account with no auth field",
			acc.EffectiveAuth(), AuthSubscriptionCLI)
	}
	if acc.SupportsNativeEngine() {
		t.Fatal("a subscription-cli account claims native support")
	}
}

func TestAPIKeyAccountNeedsNoCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.yaml")
	yaml := `accounts:
  - id: claude-api
    brand: claude
    auth: api-key
    secret_ref: anthropic-key.txt
    active: true
`
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}

	table, err := Load(path)
	if err != nil {
		// No CLI is involved for an API-key account, so requiring `command`
		// would make the whole native path unconfigurable.
		t.Fatalf("api-key account rejected: %v", err)
	}
	acc, _ := table.Resolve("claude-api")
	if !acc.SupportsNativeEngine() {
		t.Fatal("an api-key account should support the native engine")
	}
	if acc.Auth != AuthAPIKey || acc.SecretRef != "anthropic-key.txt" {
		t.Fatalf("account = %+v", acc)
	}
}

func TestOAuthTokenAccountSupportsNative(t *testing.T) {
	a := Account{ID: "claude-max", Brand: "claude", Auth: AuthOAuthToken, SecretRef: "claude-oauth.txt", Active: true}

	if err := validate(a); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if !a.SupportsNativeEngine() {
		t.Fatal("an oauth-token account should support the native engine")
	}
}

func TestAuthValidation(t *testing.T) {
	cases := []struct {
		name    string
		account Account
		wantErr string
	}{
		{
			"api-key without secret_ref",
			Account{ID: "x", Brand: "claude", Auth: AuthAPIKey},
			"secret_ref",
		},
		{
			"oauth-token without secret_ref",
			Account{ID: "x", Brand: "claude", Auth: AuthOAuthToken},
			"secret_ref",
		},
		{
			"unknown auth mode",
			Account{ID: "x", Brand: "claude", Auth: "magic", Command: "claude"},
			"bilinmeyen auth",
		},
		{
			"subscription-cli without command",
			Account{ID: "x", Brand: "claude", Auth: AuthSubscriptionCLI},
			"command is required",
		},
		{
			"secret_ref with a path separator",
			Account{ID: "x", Brand: "claude", Auth: AuthAPIKey, SecretRef: "../../etc/passwd"},
			"sadece dosya adı",
		},
		{
			"secret_ref with parent traversal",
			Account{ID: "x", Brand: "claude", Auth: AuthAPIKey, SecretRef: "..key"},
			"sadece dosya adı",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validate(tc.account)
			if err == nil {
				t.Fatalf("validate(%+v) = nil, want an error", tc.account)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want it to mention %q", err, tc.wantErr)
			}
		})
	}
}

func TestLoadSecretReadsAndTrims(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "anthropic-key.txt"), []byte("sk-ant-test-123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := Account{ID: "claude-api", Brand: "claude", Auth: AuthAPIKey, SecretRef: "anthropic-key.txt"}

	secret, err := a.LoadSecret(dir)
	if err != nil {
		t.Fatalf("LoadSecret: %v", err)
	}
	// A trailing newline from `echo key > file` is the common case and must
	// not end up in an Authorization header.
	if secret != "sk-ant-test-123" {
		t.Fatalf("secret = %q, want it trimmed", secret)
	}
}

// TestLoadSecretRejectsPathEscape: a config field must not become an
// arbitrary-file-read primitive.
func TestLoadSecretRejectsPathEscape(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "gizli.txt")
	if err := os.WriteFile(outside, []byte("sır"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, ref := range []string{"../gizli.txt", "/etc/passwd", "sub/key.txt"} {
		a := Account{ID: "x", Brand: "claude", Auth: AuthAPIKey, SecretRef: ref}
		secret, err := a.LoadSecret(dir)
		if err == nil {
			t.Fatalf("LoadSecret(%q) succeeded, returning %q", ref, secret)
		}
	}
}

func TestLoadSecretErrors(t *testing.T) {
	dir := t.TempDir()

	t.Run("missing file", func(t *testing.T) {
		a := Account{ID: "x", Brand: "claude", Auth: AuthAPIKey, SecretRef: "yok.txt"}
		if _, err := a.LoadSecret(dir); err == nil {
			t.Fatal("missing secret file = nil error")
		}
	})

	t.Run("empty file", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(dir, "bos.txt"), []byte("   \n"), 0o600); err != nil {
			t.Fatal(err)
		}
		a := Account{ID: "x", Brand: "claude", Auth: AuthAPIKey, SecretRef: "bos.txt"}
		// An empty file is a misconfiguration that would otherwise surface as
		// a confusing 401 from the provider.
		if _, err := a.LoadSecret(dir); err == nil {
			t.Fatal("empty secret file = nil error")
		}
	})

	t.Run("no secret_ref", func(t *testing.T) {
		a := Account{ID: "x", Brand: "claude"}
		if _, err := a.LoadSecret(dir); err == nil {
			t.Fatal("LoadSecret with no ref = nil error")
		}
	})
}

// TestSecretIsNotHeldInMemory documents why LoadSecret reads at use time: an
// Account that travels through logs, HTTP responses and panic traces must not
// carry a key.
func TestSecretIsNotHeldInMemory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "key.txt"), []byte("sk-ant-gizli"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := Account{ID: "x", Brand: "claude", Auth: AuthAPIKey, SecretRef: "key.txt"}
	if _, err := a.LoadSecret(dir); err != nil {
		t.Fatal(err)
	}

	rendered := strings.Join([]string{a.ID, a.Brand, string(a.Auth), a.SecretRef, a.BaseURL, a.Command}, " ")
	if strings.Contains(rendered, "sk-ant-gizli") {
		t.Fatal("the Account struct carries the secret value")
	}
}

func TestBaseURLRoundTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.yaml")
	yaml := `accounts:
  - id: proxy-claude
    brand: claude
    auth: api-key
    secret_ref: key.txt
    base_url: https://llm-proxy.internal/v1
    active: true
`
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}

	table, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	acc, _ := table.Resolve("proxy-claude")
	if acc.BaseURL != "https://llm-proxy.internal/v1" {
		t.Fatalf("BaseURL = %q", acc.BaseURL)
	}
}

// TestUpdatePreservesAuthFields is the regression test for the bug class found
// on 2026-09-01, where a PUT silently dropped fields it did not know about.
// The Table's Update replaces the whole record, so a caller that reads,
// modifies and writes back must not lose these.
func TestUpdatePreservesAuthFields(t *testing.T) {
	table := New()
	original := Account{
		ID: "claude-api", Brand: "claude", Auth: AuthAPIKey,
		SecretRef: "key.txt", BaseURL: "https://proxy/v1", Active: true,
	}
	if err := table.Add(original); err != nil {
		t.Fatal(err)
	}

	// The read-modify-write cycle a PUT handler performs.
	current, _ := table.Resolve("claude-api")
	current.Active = false
	if err := table.Update("claude-api", current); err != nil {
		t.Fatalf("Update: %v", err)
	}

	got, _ := table.Resolve("claude-api")
	if got.Auth != AuthAPIKey || got.SecretRef != "key.txt" || got.BaseURL != "https://proxy/v1" {
		t.Fatalf("account after update = %+v, want auth fields preserved", got)
	}
	if got.Active {
		t.Fatal("the intended change was not applied")
	}
}
