package accounts

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func writeTemp(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp accounts.yaml: %v", err)
	}
	return path
}

func TestLoadValid(t *testing.T) {
	path := writeTemp(t, `
accounts:
  - id: claude-1
    brand: claude
    config_env: CLAUDE_CONFIG_DIR
    config_path: /tmp/claude-1
    command: claude
    active: true
  - id: claude-2
    brand: claude
    config_env: CLAUDE_CONFIG_DIR
    config_path: /tmp/claude-2
    command: claude
    active: true
  - id: codex-1
    brand: codex
    config_env: CODEX_HOME
    config_path: /tmp/codex-1
    command: codex
    active: true
  - id: claude-3-disabled
    brand: claude
    config_env: CLAUDE_CONFIG_DIR
    config_path: /tmp/claude-3
    command: claude
    active: false
`)

	table, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if got, want := table.Len(), 4; got != want {
		t.Fatalf("Len() = %d, want %d", got, want)
	}

	claudeAccounts := table.ByBrand("claude")
	if got, want := len(claudeAccounts), 2; got != want {
		t.Fatalf("ByBrand(claude) = %d active accounts, want %d (disabled one must be excluded)", got, want)
	}

	active := table.Active()
	if got, want := len(active), 3; got != want {
		t.Fatalf("Active() = %d, want %d", got, want)
	}
}

func TestResolveUnknown(t *testing.T) {
	path := writeTemp(t, `
accounts:
  - id: claude-1
    brand: claude
    command: claude
    active: true
`)
	table, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, ok := table.Resolve("does-not-exist"); ok {
		t.Fatal("Resolve(does-not-exist): expected not found, got a match")
	}
}

func TestCanRunCLIRequiresSubscriptionCLIAuthAndCommand(t *testing.T) {
	cases := []struct {
		name    string
		account Account
		want    bool
	}{
		{name: "active subscription CLI", account: Account{Active: true, Auth: AuthSubscriptionCLI, Command: "codex"}, want: true},
		{name: "legacy auth default", account: Account{Active: true, Command: "codex"}, want: true},
		{name: "API key with command", account: Account{Active: true, Auth: AuthAPIKey, Command: "codex"}},
		{name: "OAuth token with command", account: Account{Active: true, Auth: AuthOAuthToken, Command: "codex"}},
		{name: "missing command", account: Account{Active: true, Auth: AuthSubscriptionCLI}},
		{name: "inactive subscription CLI", account: Account{Auth: AuthSubscriptionCLI, Command: "codex"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.account.CanRunCLI(); got != tc.want {
				t.Fatalf("CanRunCLI() = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestLoadMissingFields(t *testing.T) {
	cases := map[string]string{
		"missing id": `
accounts:
  - brand: claude
    config_env: CLAUDE_CONFIG_DIR
    config_path: /tmp/x
    command: claude
`,
		"missing brand": `
accounts:
  - id: a
    config_env: CLAUDE_CONFIG_DIR
    config_path: /tmp/x
    command: claude
`,
		"missing command": `
accounts:
  - id: a
    brand: claude
    config_env: CLAUDE_CONFIG_DIR
    config_path: /tmp/x
`,
		"antigravity with a key": `
accounts:
  - id: a
    brand: antigravity
    auth: api-key
    secret_ref: key
`,
		"duplicate id": `
accounts:
  - id: dup
    brand: claude
    config_env: CLAUDE_CONFIG_DIR
    config_path: /tmp/x
    command: claude
  - id: dup
    brand: codex
    config_env: CODEX_HOME
    config_path: /tmp/y
    command: codex
`,
	}

	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			path := writeTemp(t, content)
			if _, err := Load(path); err == nil {
				t.Fatalf("Load(%s): expected error, got nil", name)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "does-not-exist.yaml")); err == nil {
		t.Fatal("Load: expected error for missing file, got nil")
	}
}

// TestLoadOptionalConfigFields covers Amadeus#14: a local-model account (no
// login to isolate) omits config_env/config_path entirely and carries
// model/local instead - Load must accept this without error.
func TestLoadOptionalConfigFields(t *testing.T) {
	path := writeTemp(t, `
accounts:
  - id: ollama-qwen3-8b
    brand: ollama
    command: ollama
    model: qwen3:8b
    local: true
    active: true
`)
	table, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got, want := table.Len(), 1; got != want {
		t.Fatalf("Len() = %d, want %d", got, want)
	}

	a, ok := table.Resolve("ollama-qwen3-8b")
	if !ok {
		t.Fatal("Resolve(ollama-qwen3-8b): not found")
	}
	if a.ConfigEnv != "" || a.ConfigPath != "" {
		t.Fatalf("ConfigEnv/ConfigPath = %q/%q, want both empty (omitted in yaml)", a.ConfigEnv, a.ConfigPath)
	}
	if a.Model != "qwen3:8b" {
		t.Fatalf("Model = %q, want qwen3:8b", a.Model)
	}
	if !a.Local {
		t.Fatal("Local = false, want true")
	}

	ollamaAccounts := table.ByBrand("ollama")
	if got, want := len(ollamaAccounts), 1; got != want {
		t.Fatalf("ByBrand(ollama) = %d, want %d", got, want)
	}
}

// TestAddNew, TestAddDuplicate, TestAddInvalid, TestUpdateExisting,
// TestUpdateForcesID, TestUpdateUnknown, TestRemoveExisting, TestRemoveUnknown,
// TestConcurrentAddResolve mirror internal/agents/agents_test.go's coverage of
// the same Table shape (Amadeus#16: accounts.Pool became a mutable Table,
// mirroring agents.Table exactly).

func TestAddNew(t *testing.T) {
	table := New()
	if err := table.Add(Account{ID: "claude-3", Brand: "claude", Command: "claude", Active: true}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	got, ok := table.Resolve("claude-3")
	if !ok {
		t.Fatal("Resolve(claude-3): not found after Add")
	}
	if got.Brand != "claude" {
		t.Fatalf("Brand = %q, want claude", got.Brand)
	}
	if table.Len() != 1 {
		t.Fatalf("Len() = %d, want 1", table.Len())
	}
}

func TestAddDuplicate(t *testing.T) {
	table := New()
	if err := table.Add(Account{ID: "claude-3", Brand: "claude", Command: "claude"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	err := table.Add(Account{ID: "claude-3", Brand: "codex", Command: "codex"})
	if !errors.Is(err, ErrDuplicateID) {
		t.Fatalf("Add duplicate: err = %v, want ErrDuplicateID", err)
	}
	if table.Len() != 1 {
		t.Fatalf("Len() after rejected duplicate = %d, want 1 (unchanged)", table.Len())
	}
}

func TestAddInvalid(t *testing.T) {
	table := New()
	if err := table.Add(Account{ID: "", Brand: "claude", Command: "claude"}); err == nil {
		t.Fatal("Add with empty id: expected error, got nil")
	}
	if err := table.Add(Account{ID: "claude-3", Brand: "", Command: "claude"}); err == nil {
		t.Fatal("Add with empty brand: expected error, got nil")
	}
	if err := table.Add(Account{ID: "claude-3", Brand: "claude", Command: ""}); err == nil {
		t.Fatal("Add with empty command: expected error, got nil")
	}
}

func TestUpdateExisting(t *testing.T) {
	table := New()
	if err := table.Add(Account{ID: "claude-3", Brand: "claude", Command: "claude", Active: true}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := table.Update("claude-3", Account{ID: "claude-3", Brand: "claude", Command: "claude", Active: false}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	got, _ := table.Resolve("claude-3")
	if got.Active {
		t.Fatal("Active = true after Update to false")
	}
}

func TestUpdateForcesID(t *testing.T) {
	table := New()
	if err := table.Add(Account{ID: "claude-3", Brand: "claude", Command: "claude"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	// A caller passing a mismatched a.ID must not be able to smuggle the
	// entry under a different key - Update always forces a.ID = id.
	if err := table.Update("claude-3", Account{ID: "hijacked", Brand: "claude", Command: "claude"}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if _, ok := table.Resolve("hijacked"); ok {
		t.Fatal("Resolve(hijacked): found, want Update to have kept the original id")
	}
	if _, ok := table.Resolve("claude-3"); !ok {
		t.Fatal("Resolve(claude-3): not found, Update should keep the original id")
	}
}

func TestUpdateUnknown(t *testing.T) {
	table := New()
	err := table.Update("does-not-exist", Account{Brand: "claude", Command: "claude"})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Update unknown id: err = %v, want ErrNotFound", err)
	}
}

func TestRemoveExisting(t *testing.T) {
	table := New()
	if err := table.Add(Account{ID: "claude-3", Brand: "claude", Command: "claude"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := table.Add(Account{ID: "codex-2", Brand: "codex", Command: "codex"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := table.Remove("claude-3"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, ok := table.Resolve("claude-3"); ok {
		t.Fatal("Resolve(claude-3): found after Remove")
	}
	if table.Len() != 1 {
		t.Fatalf("Len() after Remove = %d, want 1", table.Len())
	}
	if _, ok := table.Resolve("codex-2"); !ok {
		t.Fatal("Resolve(codex-2): not found - Remove(claude-3) should not affect other entries")
	}
}

func TestRemoveUnknown(t *testing.T) {
	table := New()
	err := table.Remove("does-not-exist")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Remove unknown id: err = %v, want ErrNotFound", err)
	}
}

func TestConcurrentAddResolve(t *testing.T) {
	table := New()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 100; i++ {
			_ = table.Add(Account{ID: fmt.Sprintf("account-%d", i), Brand: "claude", Command: "claude"})
		}
	}()
	for i := 0; i < 100; i++ {
		table.Resolve(fmt.Sprintf("account-%d", i))
		table.List()
	}
	<-done
	if table.Len() != 100 {
		t.Fatalf("Len() = %d, want 100", table.Len())
	}
}
