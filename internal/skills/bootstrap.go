package skills

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

var errDashboardUnauthorized = errors.New("dashboard source unauthorized")

// FetchFromDashboard fetches the skill roster from the dashboard-backend's
// GET /skills endpoint (baseURL, e.g. "http://localhost:3100") and returns
// it as a Table - same source-of-truth relationship Amadeus#9 established
// for agents (internal/agents.FetchFromDashboard). The dashboard-backend
// already resolves connection secrets to real values before this response
// is built (SkillsService.skillPushBody / resolveConnection, adım 3), so
// the decoded Skill.Connection here is ready to materialize. The bearer token
// is optional; an empty value leaves Authorization absent.
func FetchFromDashboard(ctx context.Context, baseURL, bearerToken string) (*Table, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	url := strings.TrimRight(baseURL, "/") + "/skills"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("skills: build request for %s: %w", url, err)
	}
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("skills: fetch %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("skills: fetch %s: %w (status %d)", url, errDashboardUnauthorized, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("skills: fetch %s: status %d", url, resp.StatusCode)
	}

	var raw []Skill
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, fmt.Errorf("skills: decode response from %s: %w", url, err)
	}

	t := New()
	for _, s := range raw {
		if err := t.Add(s); err != nil {
			return nil, fmt.Errorf("skills: invalid entry from %s: %w", url, err)
		}
	}
	return t, nil
}

// SaveCache writes t to path as YAML - a crash-safe cache the gateway can
// boot from if FetchFromDashboard fails at startup (same pattern as
// internal/agents.SaveCache). Atomic: temp file + rename.
func SaveCache(t *Table, path string) error {
	data, err := yaml.Marshal(struct {
		Skills []Skill `yaml:"skills"`
	}{Skills: t.List()})
	if err != nil {
		return fmt.Errorf("skills: marshal cache: %w", err)
	}
	// An older gateway wrote through a fixed "<path>.tmp", possibly
	// world-readable and possibly still holding a secret; it is never
	// written to again, only removed.
	if err := os.Remove(path + ".tmp"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("skills: remove leftover cache tmp: %w", err)
	}
	// Owner-only from the first byte: the cache carries resolved MCP env
	// values and bearer tokens.
	if err := writePrivateFile(path, "."+filepath.Base(path)+".*.tmp", data); err != nil {
		return fmt.Errorf("skills: write cache %s: %w", path, err)
	}
	return nil
}

// chmodCache narrows a cache file's mode; a variable so a test can make it
// fail (an owner mismatch or a read-only mount are not portable to set up).
var chmodCache = os.Chmod

// secureCacheForRead makes sure the cache at path is owner-only before it
// is read: a wider mode (an older gateway wrote it 0644) is narrowed to
// 0600 first. A missing file is left to LoadCache. An error means the
// cache must not be loaded.
func secureCacheForRead(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	// Windows keeps no such modes; the file lies in the user's own folder.
	if runtime.GOOS == "windows" || info.Mode().Perm()&^0o600 == 0 {
		return nil
	}
	if err := chmodCache(path, 0o600); err != nil {
		return err
	}
	info, err = os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&^0o600 != 0 {
		return errors.New("mode still wider than 0600")
	}
	return nil
}

// LoadCache reads a Table back from a SaveCache-written YAML file.
func LoadCache(path string) (*Table, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("skills: read %s: %w", path, err)
	}
	var raw struct {
		Skills []Skill `yaml:"skills"`
	}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("skills: parse %s: %w", path, err)
	}
	t := New()
	for i, s := range raw.Skills {
		if err := t.Add(s); err != nil {
			return nil, fmt.Errorf("skills: cache entry %d: %w", i, err)
		}
	}
	return t, nil
}

// Bootstrap resolves the initial skill roster at gateway startup, same
// precedence as internal/agents.Bootstrap minus the legacy static-file
// fallback (skills have no hand-authored "skills.yaml" equivalent - they
// only ever come from the dashboard or its cache):
//
//  1. sourceURL set and FetchFromDashboard succeeds -> use it, refresh
//     cachePath, done.
//  2. cachePath exists and loads -> use it (dashboard source unavailable).
//  3. Nothing available -> an empty Table.
func Bootstrap(ctx context.Context, sourceURL, bearerToken, cachePath string, logf func(format string, args ...any)) *Table {
	var sourceErr error
	if sourceURL != "" {
		if t, err := FetchFromDashboard(ctx, sourceURL, bearerToken); err != nil {
			sourceErr = err
			if errors.Is(err, errDashboardUnauthorized) {
				logf("skills: source configured but unauthorized (%s): %v", sourceURL, err)
			} else {
				logf("skills: bootstrap from %s failed: %v", sourceURL, err)
			}
		} else {
			if err := SaveCache(t, cachePath); err != nil {
				logf("skills: cache write to %s failed: %v", cachePath, err)
			}
			logf("skills: %d skills loaded from %s", t.Len(), sourceURL)
			return t
		}
	}

	// A cache an older gateway wrote world-readable is narrowed before it is
	// read. One that cannot be narrowed is not loaded at all: the start
	// goes on as if there were no cache (an empty roster below). The log
	// names neither the path nor the error, which can carry it.
	if err := secureCacheForRead(cachePath); err != nil {
		logf("skills: cache file permissions could not be narrowed to owner-only - cache not loaded")
	} else if t, err := LoadCache(cachePath); err == nil {
		reason := "dashboard source unavailable"
		if errors.Is(sourceErr, errDashboardUnauthorized) {
			reason = "dashboard source unauthorized"
		}
		logf("skills: %d skills loaded from cache %s (%s)", t.Len(), cachePath, reason)
		return t
	}

	if errors.Is(sourceErr, errDashboardUnauthorized) {
		logf("skills: source configured but unauthorized and no cache available - starting with an empty roster")
	} else if sourceURL != "" {
		logf("skills: source configured but unavailable and no cache available - starting with an empty roster")
	} else {
		logf("skills: no source available - starting with an empty roster")
	}
	return New()
}
