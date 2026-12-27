package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/modelcatalog"
)

func TestModelsSelectsFirstActiveOrRequestedAccount(t *testing.T) {
	table := accounts.New()
	configBase := t.TempDir()
	firstConfigDir := filepath.Join(configBase, "codex-one")
	secondConfigDir := filepath.Join(configBase, "codex-two")
	for _, path := range []string{firstConfigDir, secondConfigDir} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatalf("create account config dir %s: %v", path, err)
		}
	}
	addModelTestAccount(t, table, accounts.Account{ID: "codex-one", Brand: "codex", Command: "codex", Active: true})
	addModelTestAccount(t, table, accounts.Account{ID: "codex-two", Brand: "codex", Command: "codex", Active: true})
	var homes []string
	catalog := modelcatalog.New(modelcatalog.Dependencies{
		ConfigBaseDir: configBase,
		LookPath:      func(string) (string, error) { return "/fake/codex", nil },
		Exec: func(_ context.Context, _ string, _ []string, env []string) ([]byte, error) {
			homes = append(homes, envValue(env, "CODEX_HOME="))
			return []byte(`{"models":[{"slug":"gpt-6-luna","display_name":"GPT-6-Luna","visibility":"list","supported_reasoning_levels":[{"effort":"low"}],"default_reasoning_level":"low","service_tiers":[{"id":"priority","name":"Fast","description":"1.5x speed, increased usage"}]}]}`), nil
		},
	})
	handler := modelTestHandler(t, table, catalog)
	first := doRequest(t, handler, http.MethodGet, "/v1/models?brand=codex", "", nil)
	second := doRequest(t, handler, http.MethodGet, "/v1/models?brand=codex&account_id=codex-two", "", nil)
	assertModelsResponse(t, first, "codex-one")
	assertModelsResponse(t, second, "codex-two")
	if !equalStrings(homes, []string{firstConfigDir, secondConfigDir}) {
		t.Fatalf("selected CODEX_HOME values = %v", homes)
	}
}

func TestModelsRejectsAccountFromAnotherBrand(t *testing.T) {
	table := accounts.New()
	addModelTestAccount(t, table, accounts.Account{ID: "claude-one", Brand: "claude", Command: "claude", Active: true})
	catalog := modelcatalog.New(modelcatalog.Dependencies{})
	rec := doRequest(t, modelTestHandler(t, table, catalog), http.MethodGet,
		"/v1/models?brand=codex&account_id=claude-one", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
}

func TestModelsMapsMissingClaudeTokenToConflictWithoutLeakingError(t *testing.T) {
	table := accounts.New()
	addModelTestAccount(t, table, accounts.Account{ID: "claude-one", Brand: "claude", Command: "claude", Active: true})
	catalog := modelcatalog.New(modelcatalog.Dependencies{
		ResolveConfigDir: func(accounts.Account) (accounts.ConfigDir, error) {
			return accounts.ConfigDir{}, nil
		},
		ReadKeychain: func(context.Context, string) (string, error) {
			return "secret-from-keychain", errors.New("secret-from-keychain")
		},
	})
	rec := doRequest(t, modelTestHandler(t, table, catalog), http.MethodGet, "/v1/models?brand=claude", "", nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), claudeLoginRequiredMessage) {
		t.Fatalf("status/body = %d %q, want 409 login message", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "secret-from-keychain") {
		t.Fatalf("token leaked in response: %s", rec.Body.String())
	}
}

func TestModelsMapsMissingAccountConfigDirToConflict(t *testing.T) {
	table := accounts.New()
	addModelTestAccount(t, table, accounts.Account{ID: "codex-one", Brand: "codex", Command: "codex", Active: true})
	codexCalls := 0
	catalog := modelcatalog.New(modelcatalog.Dependencies{
		ResolveConfigDir: func(accounts.Account) (accounts.ConfigDir, error) {
			return accounts.ConfigDir{}, accounts.ErrNoConfigDir
		},
		LookPath: func(string) (string, error) { return "/fake/codex", nil },
		Exec: func(context.Context, string, []string, []string) ([]byte, error) {
			codexCalls++
			return []byte(`[]`), nil
		},
	})
	rec := doRequest(t, modelTestHandler(t, table, catalog), http.MethodGet, "/v1/models?brand=codex", "", nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "config dizini") {
		t.Fatalf("status/body = %d %q, want 409 with a config directory message", rec.Code, rec.Body.String())
	}
	if codexCalls != 0 {
		t.Fatalf("codex calls = %d, want no command execution", codexCalls)
	}
}

func modelTestHandler(t *testing.T, table *accounts.Table, catalog *modelcatalog.Catalog) http.Handler {
	t.Helper()
	return NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil,
		testRoomsDeps(t), testSkillsDeps(t), table, testAccountAuthDeps(t), nil, WithModelCatalog(catalog))
}

func addModelTestAccount(t *testing.T, table *accounts.Table, account accounts.Account) {
	t.Helper()
	if err := table.Add(account); err != nil {
		t.Fatalf("add account: %v", err)
	}
}

func envValue(env []string, prefix string) string {
	for _, item := range env {
		if strings.HasPrefix(item, prefix) {
			return strings.TrimPrefix(item, prefix)
		}
	}
	return ""
}

func assertModelsResponse(t *testing.T, rec *httptest.ResponseRecorder, accountID string) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload) != 2 {
		t.Fatalf("response keys = %v, want models and account_id", payload)
	}
	var got modelsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.AccountID != accountID || len(got.Models) != 1 || got.Models[0].Label != "GPT-6-Luna" ||
		got.Models[0].DefaultReasoningEffort != "low" || !equalStrings(got.Models[0].ReasoningEfforts, []string{"low"}) ||
		!got.Models[0].FastSupported || got.Models[0].FastDescription != "1.5x speed, increased usage" {
		t.Fatalf("response = %+v", got)
	}
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}
