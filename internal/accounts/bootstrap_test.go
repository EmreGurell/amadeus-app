package accounts

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func discardLogf(string, ...any) {}

func testDashboardServer(t *testing.T, accountsJSON string, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/accounts" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(accountsJSON))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFetchFromDashboardSuccess(t *testing.T) {
	srv := testDashboardServer(t, `[
		{"id":"claude-1","brand":"claude","config_env":"CLAUDE_CONFIG_DIR","config_path":"/tmp/claude-1","command":"claude","active":true,"gateway_synced":true,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}
	]`, http.StatusOK)

	table, err := FetchFromDashboard(context.Background(), srv.URL, "")
	if err != nil {
		t.Fatalf("FetchFromDashboard: %v", err)
	}
	if table.Len() != 1 {
		t.Fatalf("Len() = %d, want 1", table.Len())
	}
	a, ok := table.Resolve("claude-1")
	if !ok {
		t.Fatal("Resolve(claude-1): not found")
	}
	if a.Brand != "claude" || a.ConfigPath != "/tmp/claude-1" || !a.Active {
		t.Fatalf("claude-1 = %+v, want brand=claude config_path=/tmp/claude-1 active=true", a)
	}
}

func TestFetchFromDashboardOptionalAuthorization(t *testing.T) {
	for _, tc := range []struct {
		name, token, want string
		wantPresent       bool
	}{
		{name: "token set", token: "dashboard-token", want: "Bearer dashboard-token", wantPresent: true},
		{name: "token empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			var present bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Header.Get("Authorization")
				_, present = r.Header["Authorization"]
				_, _ = w.Write([]byte(`[]`))
			}))
			t.Cleanup(srv.Close)

			if _, err := FetchFromDashboard(context.Background(), srv.URL, tc.token); err != nil {
				t.Fatalf("FetchFromDashboard: %v", err)
			}
			if got != tc.want {
				t.Fatalf("Authorization = %q, want %q", got, tc.want)
			}
			if present != tc.wantPresent {
				t.Fatalf("Authorization header present = %t, want %t", present, tc.wantPresent)
			}
		})
	}
}

func TestFetchFromDashboardDecodesLocalFields(t *testing.T) {
	srv := testDashboardServer(t, `[
		{"id":"ollama-qwen3-8b","brand":"ollama","command":"ollama","model":"qwen3:8b","local":true,"active":true}
	]`, http.StatusOK)

	table, err := FetchFromDashboard(context.Background(), srv.URL, "")
	if err != nil {
		t.Fatalf("FetchFromDashboard: %v", err)
	}
	a, ok := table.Resolve("ollama-qwen3-8b")
	if !ok {
		t.Fatal("Resolve(ollama-qwen3-8b): not found")
	}
	if a.Model != "qwen3:8b" || !a.Local {
		t.Fatalf("ollama-qwen3-8b = %+v, want model=qwen3:8b local=true", a)
	}
}

// TestFetchFromDashboardDecodesAuthFields: auth/secret_ref/base_url must
// survive the fetch, or the 6a-2 centre pull (Amadeus#27) would downgrade
// every api-key/oauth-token account to subscription-cli within one interval
// (Sonnet review, 2026-09-17).
func TestFetchFromDashboardDecodesAuthFields(t *testing.T) {
	srv := testDashboardServer(t, `[
		{"id":"claude-key","brand":"claude","command":"","active":true,"auth":"api-key","secret_ref":"claude-key.txt","base_url":"https://api.example.com","config_env":"","config_path":""}
	]`, http.StatusOK)

	table, err := FetchFromDashboard(context.Background(), srv.URL, "")
	if err != nil {
		t.Fatalf("FetchFromDashboard: %v", err)
	}
	a, ok := table.Resolve("claude-key")
	if !ok {
		t.Fatal("Resolve(claude-key): not found")
	}
	if a.Auth != AuthAPIKey || a.SecretRef != "claude-key.txt" || a.BaseURL != "https://api.example.com" {
		t.Fatalf("claude-key = %+v, want auth=api-key secret_ref=claude-key.txt base_url set", a)
	}
}

func TestFetchFromDashboardEmpty(t *testing.T) {
	srv := testDashboardServer(t, `[]`, http.StatusOK)

	table, err := FetchFromDashboard(context.Background(), srv.URL, "")
	if err != nil {
		t.Fatalf("FetchFromDashboard: %v", err)
	}
	if table.Len() != 0 {
		t.Fatalf("Len() = %d, want 0", table.Len())
	}
}

func TestFetchFromDashboardErrorStatus(t *testing.T) {
	srv := testDashboardServer(t, `{"error":"boom"}`, http.StatusInternalServerError)

	if _, err := FetchFromDashboard(context.Background(), srv.URL, ""); err == nil {
		t.Fatal("FetchFromDashboard: expected error for 500 status, got nil")
	}
}

func TestFetchFromDashboardUnreachable(t *testing.T) {
	// A port nothing listens on - connection refused.
	if _, err := FetchFromDashboard(context.Background(), "http://127.0.0.1:1", ""); err == nil {
		t.Fatal("FetchFromDashboard: expected error for unreachable host, got nil")
	}
}

func TestSaveCacheRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.cache.yaml")

	original := New()
	if err := original.Add(Account{ID: "claude-1", Brand: "claude", ConfigEnv: "CLAUDE_CONFIG_DIR", ConfigPath: "/tmp/claude-1", Command: "claude", Active: true}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	if err := SaveCache(original, path); err != nil {
		t.Fatalf("SaveCache: %v", err)
	}

	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load(cache): %v", err)
	}
	a, ok := loaded.Resolve("claude-1")
	if !ok {
		t.Fatal("Resolve(claude-1) after cache round-trip: not found")
	}
	if a.Brand != "claude" || !a.Active {
		t.Fatalf("claude-1 after round-trip = %+v, want Brand=claude Active=true", a)
	}

	// Atomic write: no leftover .tmp file.
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("SaveCache left a .tmp file behind: err=%v", err)
	}
}

func TestSaveCacheOverwritesExisting(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "accounts.cache.yaml")

	first := New()
	_ = first.Add(Account{ID: "claude-1", Brand: "claude", Command: "claude"})
	if err := SaveCache(first, path); err != nil {
		t.Fatalf("SaveCache (first): %v", err)
	}

	second := New()
	_ = second.Add(Account{ID: "codex-1", Brand: "codex", Command: "codex"})
	if err := SaveCache(second, path); err != nil {
		t.Fatalf("SaveCache (second): %v", err)
	}

	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, ok := loaded.Resolve("claude-1"); ok {
		t.Fatal("Resolve(claude-1): found, want the second SaveCache to have replaced the first roster entirely")
	}
	if _, ok := loaded.Resolve("codex-1"); !ok {
		t.Fatal("Resolve(codex-1): not found after overwrite")
	}
}

func TestBootstrapPrefersSource(t *testing.T) {
	srv := testDashboardServer(t, `[{"id":"claude-1","brand":"claude","command":"claude","active":true}]`, http.StatusOK)
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "accounts.cache.yaml")
	fallbackPath := filepath.Join(dir, "accounts.yaml")
	writeTempFile := func(path, content string) {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	writeTempFile(fallbackPath, "accounts:\n  - id: codex-1\n    brand: codex\n    command: codex\n")

	table := Bootstrap(context.Background(), srv.URL, "", cachePath, fallbackPath, discardLogf)

	if _, ok := table.Resolve("claude-1"); !ok {
		t.Fatal("Bootstrap: expected claude-1 (from source) to win over the fallback file")
	}
	if _, ok := table.Resolve("codex-1"); ok {
		t.Fatal("Bootstrap: fallback file's codex-1 should not appear when source succeeds")
	}

	// A successful source fetch must refresh the cache.
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("Bootstrap did not write the cache: %v", err)
	}
}

func TestBootstrapFallsBackToCacheWhenSourceFails(t *testing.T) {
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "accounts.cache.yaml")
	fallbackPath := filepath.Join(dir, "accounts.yaml")

	seeded := New()
	_ = seeded.Add(Account{ID: "claude-2", Brand: "claude", Command: "claude"})
	if err := SaveCache(seeded, cachePath); err != nil {
		t.Fatalf("seed cache: %v", err)
	}

	table := Bootstrap(context.Background(), "http://127.0.0.1:1", "", cachePath, fallbackPath, discardLogf)

	if _, ok := table.Resolve("claude-2"); !ok {
		t.Fatal("Bootstrap: expected to fall back to the cache when source is unreachable")
	}
}

func TestBootstrapLogsUnauthorizedSourceAndFallsBackToCache(t *testing.T) {
	srv := testDashboardServer(t, `{"error":"unauthorized"}`, http.StatusUnauthorized)
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "accounts.cache.yaml")
	cached := New()
	_ = cached.Add(Account{ID: "cached", Brand: "claude", Command: "claude"})
	if err := SaveCache(cached, cachePath); err != nil {
		t.Fatalf("seed cache: %v", err)
	}
	var logs strings.Builder
	logf := func(format string, args ...any) { fmt.Fprintf(&logs, format+"\n", args...) }

	table := Bootstrap(context.Background(), srv.URL, "wrong-token", cachePath, "", logf)

	if _, ok := table.Resolve("cached"); !ok {
		t.Fatal("Bootstrap: expected cache fallback after unauthorized source")
	}
	if got := logs.String(); !strings.Contains(got, "source configured but unauthorized") ||
		!strings.Contains(got, "dashboard source unauthorized") {
		t.Fatalf("logs = %q, want unauthorized source and cache fallback messages", got)
	}
}

func TestBootstrapFallsBackToLegacyFileWhenSourceAndCacheFail(t *testing.T) {
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "does-not-exist-cache.yaml")
	fallbackPath := filepath.Join(dir, "accounts.yaml")
	if err := os.WriteFile(fallbackPath, []byte("accounts:\n  - id: codex-1\n    brand: codex\n    command: codex\n"), 0o600); err != nil {
		t.Fatalf("write fallback: %v", err)
	}

	table := Bootstrap(context.Background(), "http://127.0.0.1:1", "", cachePath, fallbackPath, discardLogf)

	if _, ok := table.Resolve("codex-1"); !ok {
		t.Fatal("Bootstrap: expected to fall back to the legacy accounts.yaml when source and cache both fail")
	}
}

func TestBootstrapEmptyWhenNothingAvailable(t *testing.T) {
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "does-not-exist-cache.yaml")
	fallbackPath := filepath.Join(dir, "does-not-exist.yaml")

	table := Bootstrap(context.Background(), "", "", cachePath, fallbackPath, discardLogf)

	if table.Len() != 0 {
		t.Fatalf("Len() = %d, want 0 (nothing available)", table.Len())
	}
}

func TestBootstrapNoSourceUsesLegacyFile(t *testing.T) {
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "does-not-exist-cache.yaml")
	fallbackPath := filepath.Join(dir, "accounts.yaml")
	if err := os.WriteFile(fallbackPath, []byte("accounts:\n  - id: codex-1\n    brand: codex\n    command: codex\n"), 0o600); err != nil {
		t.Fatalf("write fallback: %v", err)
	}

	table := Bootstrap(context.Background(), "", "", cachePath, fallbackPath, discardLogf)

	if _, ok := table.Resolve("codex-1"); !ok {
		t.Fatal("Bootstrap: expected the legacy accounts.yaml to be used when -accounts-source is empty")
	}
}
