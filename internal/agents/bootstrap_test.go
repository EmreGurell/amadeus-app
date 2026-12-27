package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func discardLogf(string, ...any) {}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func testDashboardServer(t *testing.T, agentsJSON string, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agents" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(agentsJSON))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFetchFromDashboardSuccess(t *testing.T) {
	srv := testDashboardServer(t, `[
		{"id":"hera","name":"Hera","persona":"playful","task":"coder","brand":"claude","extra_args":["--model","sonnet"],"gateway_synced":true,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}
	]`, http.StatusOK)

	table, err := FetchFromDashboard(context.Background(), srv.URL, "")
	if err != nil {
		t.Fatalf("FetchFromDashboard: %v", err)
	}
	if table.Len() != 1 {
		t.Fatalf("Len() = %d, want 1", table.Len())
	}
	hera, ok := table.Resolve("hera")
	if !ok {
		t.Fatal("Resolve(hera): not found")
	}
	if hera.Brand != "claude" || len(hera.ExtraArgs) != 2 {
		t.Fatalf("hera = %+v, want brand=claude 2 extra_args", hera)
	}
}

func TestFetchFromDashboardSkipsReservedAgentIDs(t *testing.T) {
	previousOutput := log.Writer()
	var output bytes.Buffer
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previousOutput) })
	previousClient := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/agents" {
			t.Fatalf("unexpected path: %s", req.URL.Path)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body: io.NopCloser(strings.NewReader(`[
		{"id":"brand:codex","name":"Collision","brand":"codex"},
		{"id":"~brand-codex","name":"Tilde collision","brand":"codex"},
		{"id":"cod~er","name":"Embedded tilde collision","brand":"codex"},
		{"id":"coder","name":"Coder","brand":"claude"}
	]`)),
			Header: make(http.Header),
		}, nil
	})}
	t.Cleanup(func() { http.DefaultClient = previousClient })

	table, err := FetchFromDashboard(context.Background(), "http://dashboard.test", "")
	if err != nil {
		t.Fatalf("FetchFromDashboard mixed valid/reserved entries: %v", err)
	}
	if table.Len() != 1 {
		t.Fatalf("FetchFromDashboard kept %d agents, want only the valid entry", table.Len())
	}
	if _, found := table.Resolve("coder"); !found {
		t.Fatal("FetchFromDashboard dropped the valid agent alongside the reserved entry")
	}
	if !strings.Contains(output.String(), "skipping invalid dashboard entry") {
		t.Fatalf("FetchFromDashboard warning = %q, want reserved entry warning", output.String())
	}
	for _, id := range []string{"brand:codex", "~brand-codex", "cod~er"} {
		if !strings.Contains(output.String(), id) {
			t.Errorf("FetchFromDashboard warning = %q, want reserved ID %q", output.String(), id)
		}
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

func TestFetchFromDashboardDecodesSkillIDs(t *testing.T) {
	srv := testDashboardServer(t, `[
		{"id":"hera","name":"Hera","brand":"claude","skill_ids":["prompt-skill","mcp-skill"]}
	]`, http.StatusOK)

	table, err := FetchFromDashboard(context.Background(), srv.URL, "")
	if err != nil {
		t.Fatalf("FetchFromDashboard: %v", err)
	}
	hera, ok := table.Resolve("hera")
	if !ok {
		t.Fatal("Resolve(hera): not found")
	}
	if len(hera.SkillIDs) != 2 || hera.SkillIDs[0] != "prompt-skill" || hera.SkillIDs[1] != "mcp-skill" {
		t.Fatalf("hera.SkillIDs = %v, want [prompt-skill mcp-skill]", hera.SkillIDs)
	}
}

// fullDashboardAgentJSON is one dashboard-backend AgentView row (see
// apps/dashboard/backend/src/agents/agents.service.ts's toView) with every
// field set to a non-zero value - the fixture OA-04's two tests below share,
// so a field silently dropped from either the decode or the mapping shows up
// as a real mismatch rather than two zero values agreeing by accident.
const fullDashboardAgentJSON = `{
	"id":"devops","name":"DevOps","persona":"kararlı","task":"altyapı",
	"brand":"claude","account_id":"claude-1","extra_args":["--model","opus"],
	"allow_local_fallback":true,"engine":"native",
	"skill_ids":["prompt-skill"],"agent_type":"specialist",
	"filesystem_access":"read_only","workspace_mode":"isolated_worktree",
	"delegation_enabled":true,"delegation_allowed_agents":["coder"],
	"memory_read_scopes":["project"],"memory_write_policy":"propose",
	"secret_ids":["github-token"],"disabled":true,"model":"opus-4",
	"delegation_max_depth":2,"timeout_seconds":45,"max_turns":12,
	"gateway_synced":true,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"
}`

// wantFullDashboardAgent is fullDashboardAgentJSON's expected decode - built
// once so both tests below assert against literally the same value.
func wantFullDashboardAgent() Agent {
	return Agent{
		ID: "devops", Name: "DevOps", Persona: "kararlı", Task: "altyapı",
		Brand: "claude", AccountID: "claude-1", ExtraArgs: []string{"--model", "opus"},
		AllowLocalFallback: true, Engine: EngineNative,
		SkillIDs: []string{"prompt-skill"}, Type: AgentTypeSpecialist,
		FilesystemAccess: FilesystemAccessReadOnly, WorkspaceMode: WorkspaceModeIsolatedWorktree,
		Delegation: Delegation{Enabled: true, AllowedAgents: []string{"coder"}, MaxDepth: 2},
		Memory:     Memory{ReadScopes: []string{"project"}, WritePolicy: MemoryWritePolicyPropose},
		SecretIDs:  []string{"github-token"}, Disabled: true, Model: "opus-4",
		TimeoutSeconds: 45, MaxTurns: 12,
	}
}

// TestFetchFromDashboardDecodesEveryField is OA-04's core regression test:
// before this fix, dashboardAgentView decoded only 7 of Agent's ~20 fields,
// so a restart silently reset engine/disabled/filesystem_access/account_id/
// timeout_seconds/max_turns and everything else to zero - a live security
// and behavior change nobody asked for. Asserts the full struct, not a few
// spot fields, so a newly-dropped field fails loudly here too.
func TestFetchFromDashboardDecodesEveryField(t *testing.T) {
	srv := testDashboardServer(t, "["+fullDashboardAgentJSON+"]", http.StatusOK)

	table, err := FetchFromDashboard(context.Background(), srv.URL, "")
	if err != nil {
		t.Fatalf("FetchFromDashboard: %v", err)
	}
	got, ok := table.Resolve("devops")
	if !ok {
		t.Fatal("Resolve(devops): not found")
	}
	if want := wantFullDashboardAgent(); !reflect.DeepEqual(got, want) {
		t.Fatalf("decoded agent =\n%+v\nwant\n%+v", got, want)
	}
}

// TestFetchFromDashboardCacheRoundTripPreservesEveryField covers OA-04
// kabul #2 directly: fetch -> Table -> SaveCache -> Load must be a lossless
// round trip for every field, not just the few TestSaveCacheRoundTrip
// already checked with a minimal fixture.
func TestFetchFromDashboardCacheRoundTripPreservesEveryField(t *testing.T) {
	srv := testDashboardServer(t, "["+fullDashboardAgentJSON+"]", http.StatusOK)
	table, err := FetchFromDashboard(context.Background(), srv.URL, "")
	if err != nil {
		t.Fatalf("FetchFromDashboard: %v", err)
	}

	cachePath := filepath.Join(t.TempDir(), "agents.cache.yaml")
	if err := SaveCache(table, cachePath); err != nil {
		t.Fatalf("SaveCache: %v", err)
	}
	reloaded, err := Load(cachePath)
	if err != nil {
		t.Fatalf("Load(cache): %v", err)
	}

	got, ok := reloaded.Resolve("devops")
	if !ok {
		t.Fatal("Resolve(devops) after cache round-trip: not found")
	}
	if want := wantFullDashboardAgent(); !reflect.DeepEqual(got, want) {
		t.Fatalf("agent after fetch->cache->reload =\n%+v\nwant\n%+v", got, want)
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
	path := filepath.Join(dir, "agents.cache.yaml")

	original := New()
	if err := original.Add(Agent{ID: "hera", Name: "Hera", Persona: "playful", Task: "coder", Brand: "claude", ExtraArgs: []string{"--model", "sonnet"}}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	if err := SaveCache(original, path); err != nil {
		t.Fatalf("SaveCache: %v", err)
	}

	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load(cache): %v", err)
	}
	hera, ok := loaded.Resolve("hera")
	if !ok {
		t.Fatal("Resolve(hera) after cache round-trip: not found")
	}
	if hera.Name != "Hera" || hera.Brand != "claude" {
		t.Fatalf("hera after round-trip = %+v, want Name=Hera Brand=claude", hera)
	}

	// Atomic write: no leftover .tmp file.
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("SaveCache left a .tmp file behind: err=%v", err)
	}
}

func TestSaveCacheOverwritesExisting(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "agents.cache.yaml")

	first := New()
	_ = first.Add(Agent{ID: "hera", Name: "Hera", Brand: "claude"})
	if err := SaveCache(first, path); err != nil {
		t.Fatalf("SaveCache (first): %v", err)
	}

	second := New()
	_ = second.Add(Agent{ID: "sage", Name: "Sage", Brand: "claude"})
	if err := SaveCache(second, path); err != nil {
		t.Fatalf("SaveCache (second): %v", err)
	}

	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, ok := loaded.Resolve("hera"); ok {
		t.Fatal("Resolve(hera): found, want the second SaveCache to have replaced the first roster entirely")
	}
	if _, ok := loaded.Resolve("sage"); !ok {
		t.Fatal("Resolve(sage): not found after overwrite")
	}
}

func TestBootstrapPrefersSource(t *testing.T) {
	srv := testDashboardServer(t, `[{"id":"hera","name":"Hera","persona":"p","task":"t","brand":"claude"}]`, http.StatusOK)
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "agents.cache.yaml")
	fallbackPath := filepath.Join(dir, "agents.yaml")
	writeTemp := func(path, content string) {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	writeTemp(fallbackPath, "agents:\n  - id: crook\n    name: Crook\n    brand: codex\n")

	table := Bootstrap(context.Background(), srv.URL, "", cachePath, fallbackPath, discardLogf)

	if _, ok := table.Resolve("hera"); !ok {
		t.Fatal("Bootstrap: expected hera (from source) to win over the fallback file")
	}
	if _, ok := table.Resolve("crook"); ok {
		t.Fatal("Bootstrap: fallback file's crook should not appear when source succeeds")
	}

	// A successful source fetch must refresh the cache.
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("Bootstrap did not write the cache: %v", err)
	}
}

func TestBootstrapFallsBackToCacheWhenSourceFails(t *testing.T) {
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "agents.cache.yaml")
	fallbackPath := filepath.Join(dir, "agents.yaml")

	seeded := New()
	_ = seeded.Add(Agent{ID: "hades", Name: "Hades", Brand: "claude"})
	if err := SaveCache(seeded, cachePath); err != nil {
		t.Fatalf("seed cache: %v", err)
	}

	table := Bootstrap(context.Background(), "http://127.0.0.1:1", "", cachePath, fallbackPath, discardLogf)

	if _, ok := table.Resolve("hades"); !ok {
		t.Fatal("Bootstrap: expected to fall back to the cache when source is unreachable")
	}
}

func TestBootstrapLogsUnauthorizedSourceAndFallsBackToCache(t *testing.T) {
	srv := testDashboardServer(t, `{"error":"unauthorized"}`, http.StatusUnauthorized)
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "agents.cache.yaml")
	cached := New()
	_ = cached.Add(Agent{ID: "cached", Name: "Cached", Brand: "claude"})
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
	fallbackPath := filepath.Join(dir, "agents.yaml")
	if err := os.WriteFile(fallbackPath, []byte("agents:\n  - id: crook\n    name: Crook\n    brand: codex\n"), 0o600); err != nil {
		t.Fatalf("write fallback: %v", err)
	}

	table := Bootstrap(context.Background(), "http://127.0.0.1:1", "", cachePath, fallbackPath, discardLogf)

	if _, ok := table.Resolve("crook"); !ok {
		t.Fatal("Bootstrap: expected to fall back to the legacy agents.yaml when source and cache both fail")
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
	fallbackPath := filepath.Join(dir, "agents.yaml")
	if err := os.WriteFile(fallbackPath, []byte("agents:\n  - id: crook\n    name: Crook\n    brand: codex\n"), 0o600); err != nil {
		t.Fatalf("write fallback: %v", err)
	}

	table := Bootstrap(context.Background(), "", "", cachePath, fallbackPath, discardLogf)

	if _, ok := table.Resolve("crook"); !ok {
		t.Fatal("Bootstrap: expected the legacy agents.yaml to be used when -agents-source is empty")
	}
}

func TestM10105DashboardDelegationMarkerSurvivesMapping(t *testing.T) {
	var view dashboardAgentView
	if err := json.Unmarshal([]byte(`{"id":"off","delegation_configured":true,"delegation_enabled":false,"delegation_allowed_agents":[]}`), &view); err != nil {
		t.Fatal(err)
	}
	policy := view.toAgent().Delegation
	if !policy.Configured || policy.Enabled {
		t.Fatalf("explicit policy lost: %+v", policy)
	}
	if (dashboardAgentView{}).toAgent().Delegation.Configured {
		t.Fatal("legacy policy became configured")
	}
}
