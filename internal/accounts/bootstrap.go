package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

var errDashboardUnauthorized = errors.New("dashboard source unauthorized")

// dashboardAccountView mirrors the JSON shape of the dashboard-backend's
// GET /accounts response (apps/dashboard/backend/src/accounts/accounts.service.ts's
// AccountView). Every field Table carries is decoded - auth, secret_ref
// and base_url included: before 6a-2 (Amadeus#27) this fetch ran once at
// startup and PUT /v1/accounts corrected the row afterwards, so the three
// missing fields only bit until the next push; with the centre pull
// re-applying this roster every 30s they would permanently downgrade every
// api-key/oauth-token account (Sonnet review, 2026-09-17). Unused fields
// (gateway_synced, created_at, updated_at) are decoded and discarded.
type dashboardAccountView struct {
	ID         string `json:"id"`
	Brand      string `json:"brand"`
	ConfigEnv  string `json:"config_env"`
	ConfigPath string `json:"config_path"`
	Command    string `json:"command"`
	Active     bool   `json:"active"`
	Auth       string `json:"auth"`
	SecretRef  string `json:"secret_ref"`
	BaseURL    string `json:"base_url"`
	Model      string `json:"model"`
	Local      bool   `json:"local"`
}

// FetchFromDashboard fetches the account roster from the dashboard-backend's
// GET /accounts endpoint (baseURL, e.g. "http://localhost:3100") and returns
// it as a Table. Part of Amadeus#16's bootstrap: the dashboard's DB is the
// source of truth, the gateway pulls from it at startup instead of reading
// accounts.yaml directly - mirrors agents.FetchFromDashboard exactly. The
// bearer token is optional; an empty value leaves Authorization absent.
func FetchFromDashboard(ctx context.Context, baseURL, bearerToken string) (*Table, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	url := strings.TrimRight(baseURL, "/") + "/accounts"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("accounts: build request for %s: %w", url, err)
	}
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("accounts: fetch %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("accounts: fetch %s: %w (status %d)", url, errDashboardUnauthorized, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("accounts: fetch %s: status %d", url, resp.StatusCode)
	}

	var raw []dashboardAccountView
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, fmt.Errorf("accounts: decode response from %s: %w", url, err)
	}

	t := New()
	for _, a := range raw {
		account := Account{
			ID: a.ID, Brand: a.Brand, ConfigEnv: a.ConfigEnv, ConfigPath: a.ConfigPath,
			Command: a.Command, Active: a.Active, Auth: AuthMode(a.Auth), SecretRef: a.SecretRef,
			BaseURL: a.BaseURL, Model: a.Model, Local: a.Local,
		}
		if err := t.Add(account); err != nil {
			return nil, fmt.Errorf("accounts: invalid entry from %s: %w", url, err)
		}
	}
	return t, nil
}

// SaveCache writes t to path in the same YAML shape Load reads (the
// accounts.yaml schema) - a crash-safe cache the gateway can boot from if
// FetchFromDashboard fails at startup (Amadeus#16). Atomic: writes to a temp
// file in the same directory, then renames over path, so a crash mid-write
// never leaves a truncated cache.
func SaveCache(t *Table, path string) error {
	data, err := yaml.Marshal(struct {
		Accounts []Account `yaml:"accounts"`
	}{Accounts: t.List()})
	if err != nil {
		return fmt.Errorf("accounts: marshal cache: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("accounts: write cache tmp %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("accounts: rename cache %s -> %s: %w", tmp, path, err)
	}
	return nil
}

// Bootstrap resolves the initial account roster at gateway startup
// (Amadeus#16), in this order - identical precedence to agents.Bootstrap:
//
//  1. sourceURL is set and FetchFromDashboard succeeds -> use it, refresh
//     cachePath, done.
//  2. cachePath exists and loads -> use it (dashboard source unavailable,
//     falling back to the last known-good roster instead of an empty one).
//  3. fallbackPath (legacy -accounts accounts.yaml) exists and loads -> use it.
//  4. Nothing available -> an empty Table. Never fatal: GET /v1/accounts just
//     reports an empty roster, same as the pre-Amadeus#16 behavior when
//     accounts.yaml was missing.
//
// logf receives one human-readable line per attempt (success or failure),
// in the same style as log.Printf - callers typically pass log.Printf
// itself.
func Bootstrap(ctx context.Context, sourceURL, bearerToken, cachePath, fallbackPath string, logf func(format string, args ...any)) *Table {
	var sourceErr error
	if sourceURL != "" {
		logf("accounts: -accounts-source set (%s) - %s is only used as a final fallback if source and cache both fail", sourceURL, fallbackPath)
		if t, err := FetchFromDashboard(ctx, sourceURL, bearerToken); err != nil {
			sourceErr = err
			if errors.Is(err, errDashboardUnauthorized) {
				logf("accounts: source configured but unauthorized (%s): %v", sourceURL, err)
			} else {
				logf("accounts: bootstrap from %s failed: %v", sourceURL, err)
			}
		} else {
			if err := SaveCache(t, cachePath); err != nil {
				logf("accounts: cache write to %s failed: %v", cachePath, err)
			}
			logf("accounts: %d accounts loaded from %s", t.Len(), sourceURL)
			return t
		}
	}

	if t, err := Load(cachePath); err == nil {
		reason := "dashboard source unavailable"
		if errors.Is(sourceErr, errDashboardUnauthorized) {
			reason = "dashboard source unauthorized"
		}
		logf("accounts: %d accounts loaded from cache %s (%s)", t.Len(), cachePath, reason)
		return t
	}

	if fallbackPath != "" {
		if t, err := Load(fallbackPath); err == nil {
			logf("accounts: %d accounts loaded from %s (legacy file mode)", t.Len(), fallbackPath)
			return t
		}
	}

	if errors.Is(sourceErr, errDashboardUnauthorized) {
		logf("accounts: source configured but unauthorized and no cache or fallback available - starting with an empty roster")
	} else if sourceURL != "" {
		logf("accounts: source configured but unavailable and no cache or fallback available - starting with an empty roster")
	} else {
		logf("accounts: no source available - starting with an empty roster")
	}
	return New()
}
