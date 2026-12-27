package skills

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

func testDashboardServer(t *testing.T, skillsJSON string, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/skills" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(skillsJSON))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFetchFromDashboardSuccess(t *testing.T) {
	srv := testDashboardServer(t, `[
		{"id":"s1","name":"Skill One","description":"d","type":"prompt","source":"authored","content":"# x"}
	]`, http.StatusOK)

	table, err := FetchFromDashboard(context.Background(), srv.URL, "")
	if err != nil {
		t.Fatalf("FetchFromDashboard: %v", err)
	}
	if table.Len() != 1 {
		t.Fatalf("Len() = %d, want 1", table.Len())
	}
	s1, ok := table.Resolve("s1")
	if !ok {
		t.Fatal("Resolve(s1): not found")
	}
	if s1.Type != "prompt" || s1.Content != "# x" {
		t.Fatalf("s1 = %+v, want type=prompt content='# x'", s1)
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

func TestFetchFromDashboardMCPConnection(t *testing.T) {
	srv := testDashboardServer(t, `[
		{"id":"s2","name":"MCP","description":"d","type":"mcp","source":"authored","connection":{"transport":"stdio","command":"npx","args":["-y","x"]}}
	]`, http.StatusOK)

	table, err := FetchFromDashboard(context.Background(), srv.URL, "")
	if err != nil {
		t.Fatalf("FetchFromDashboard: %v", err)
	}
	s2, ok := table.Resolve("s2")
	if !ok {
		t.Fatal("Resolve(s2): not found")
	}
	if s2.Connection["command"] != "npx" {
		t.Fatalf("s2.Connection = %+v, want command=npx", s2.Connection)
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
	if _, err := FetchFromDashboard(context.Background(), "http://127.0.0.1:1", ""); err == nil {
		t.Fatal("FetchFromDashboard: expected error for unreachable host, got nil")
	}
}

func TestSaveCacheLoadCacheRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "skills.cache.yaml")

	original := New()
	if err := original.Add(Skill{
		ID: "s1", Name: "X", Description: "d", Type: "prompt", Source: "authored",
		Content: "# x", Tags: []string{"a", "b"},
	}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	if err := SaveCache(original, path); err != nil {
		t.Fatalf("SaveCache: %v", err)
	}

	loaded, err := LoadCache(path)
	if err != nil {
		t.Fatalf("LoadCache: %v", err)
	}
	s1, ok := loaded.Resolve("s1")
	if !ok {
		t.Fatal("Resolve(s1) after round-trip: not found")
	}
	if s1.Content != "# x" || len(s1.Tags) != 2 {
		t.Fatalf("s1 after round-trip = %+v", s1)
	}
}

func TestBootstrapPrefersSourceOverCache(t *testing.T) {
	srv := testDashboardServer(t, `[{"id":"fresh","name":"Fresh","description":"d","type":"prompt","source":"authored","content":"x"}]`, http.StatusOK)
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "skills.cache.yaml")

	stale := New()
	_ = stale.Add(Skill{ID: "stale", Name: "Stale", Type: "prompt"})
	_ = SaveCache(stale, cachePath)

	table := Bootstrap(context.Background(), srv.URL, "", cachePath, discardLogf)

	if _, ok := table.Resolve("fresh"); !ok {
		t.Fatal("Bootstrap: expected fresh entry from source")
	}
	if _, ok := table.Resolve("stale"); ok {
		t.Fatal("Bootstrap: stale cache entry should have been replaced by source")
	}
}

func TestBootstrapFallsBackToCacheWhenSourceUnreachable(t *testing.T) {
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "skills.cache.yaml")

	cached := New()
	_ = cached.Add(Skill{ID: "cached", Name: "Cached", Type: "prompt"})
	if err := SaveCache(cached, cachePath); err != nil {
		t.Fatalf("SaveCache: %v", err)
	}

	table := Bootstrap(context.Background(), "http://127.0.0.1:1", "", cachePath, discardLogf)

	if _, ok := table.Resolve("cached"); !ok {
		t.Fatal("Bootstrap: expected fallback to cache when source unreachable")
	}
}

func TestBootstrapLogsUnauthorizedSourceAndFallsBackToCache(t *testing.T) {
	srv := testDashboardServer(t, `{"error":"unauthorized"}`, http.StatusUnauthorized)
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "skills.cache.yaml")
	cached := New()
	_ = cached.Add(Skill{ID: "cached", Name: "Cached", Type: "prompt"})
	if err := SaveCache(cached, cachePath); err != nil {
		t.Fatalf("seed cache: %v", err)
	}
	var logs strings.Builder
	logf := func(format string, args ...any) { fmt.Fprintf(&logs, format+"\n", args...) }

	table := Bootstrap(context.Background(), srv.URL, "wrong-token", cachePath, logf)

	if _, ok := table.Resolve("cached"); !ok {
		t.Fatal("Bootstrap: expected cache fallback after unauthorized source")
	}
	if got := logs.String(); !strings.Contains(got, "source configured but unauthorized") ||
		!strings.Contains(got, "dashboard source unauthorized") {
		t.Fatalf("logs = %q, want unauthorized source and cache fallback messages", got)
	}
}

func TestBootstrapEmptyWhenNothingAvailable(t *testing.T) {
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "does-not-exist.yaml")

	table := Bootstrap(context.Background(), "", "", cachePath, discardLogf)

	if table.Len() != 0 {
		t.Fatalf("Bootstrap with nothing available: Len() = %d, want 0", table.Len())
	}
}

func TestBootstrapWritesCacheOnSourceSuccess(t *testing.T) {
	srv := testDashboardServer(t, `[{"id":"s1","name":"X","description":"d","type":"prompt","source":"authored","content":"x"}]`, http.StatusOK)
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "skills.cache.yaml")

	Bootstrap(context.Background(), srv.URL, "", cachePath, discardLogf)

	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("expected cache file written after successful bootstrap: %v", err)
	}
}
