package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"amadeus/internal/cliupdate"
)

type fakeCLIUpdater struct {
	installed string
	status    []cliupdate.Status
	checked   int
}

func (f *fakeCLIUpdater) Status() []cliupdate.Status { return f.status }

func (f *fakeCLIUpdater) CheckNow(context.Context) []cliupdate.Status {
	f.checked++
	f.status = []cliupdate.Status{{
		Tool: "codex", Package: "@openai/codex", Managed: true, InstalledVersion: "0.177.1",
		State: cliupdate.StateUpToDate, UpdatedAt: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC), UpdatedFrom: "0.160.1",
	}}
	return f.status
}

func (f *fakeCLIUpdater) Install(_ context.Context, tool string) ([]cliupdate.Status, error) {
	if tool != "claude" {
		return nil, cliupdate.ErrNotOffered
	}
	f.installed = tool
	return f.status, nil
}

func TestCLIUpdatesInstall(t *testing.T) {
	updater := &fakeCLIUpdater{status: []cliupdate.Status{{Tool: "claude"}}}
	handler := cliUpdatesHandler(t, "", WithCLIUpdater(updater))
	for body, want := range map[string]int{`{"tool":"claude"}`: http.StatusOK, `{"tool":"rm"}`: http.StatusConflict, `x`: http.StatusBadRequest} {
		if rec := doRequest(t, handler, http.MethodPost, "/v1/cli-updates/install", body, nil); rec.Code != want {
			t.Errorf("%s: %d, want %d: %s", body, rec.Code, want, rec.Body.String())
		}
	}
	if updater.installed != "claude" {
		t.Errorf("installed %q", updater.installed)
	}
	if rec := doRequest(t, cliUpdatesHandler(t, ""), http.MethodPost, "/v1/cli-updates/install", `{}`, nil); rec.Code != http.StatusConflict {
		t.Errorf("without an updater: %d", rec.Code)
	}
}

func cliUpdatesHandler(t *testing.T, token string, opts ...HandlerOption) http.Handler {
	t.Helper()
	return NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), token, testMemDeps(t), nil,
		testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil, opts...)
}

func TestCLIUpdatesListsStatus(t *testing.T) {
	updater := &fakeCLIUpdater{status: []cliupdate.Status{{Tool: "codex", Package: "@openai/codex", State: cliupdate.StateWaiting, LatestVersion: "0.177.1"}}}
	handler := cliUpdatesHandler(t, "", WithCLIUpdater(updater))
	rec := doRequest(t, handler, http.MethodGet, "/v1/cli-updates", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Enabled bool `json:"enabled"`
		Tools   []struct {
			Tool          string `json:"tool"`
			State         string `json:"state"`
			LatestVersion string `json:"latest_version"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.Enabled || len(body.Tools) != 1 || body.Tools[0].Tool != "codex" || body.Tools[0].State != "waiting" || body.Tools[0].LatestVersion != "0.177.1" {
		t.Fatalf("body = %s", rec.Body.String())
	}
	if updater.checked != 0 {
		t.Fatal("GET must not trigger a check")
	}
}

func TestCLIUpdatesCheckRunsAndReturnsSameShape(t *testing.T) {
	updater := &fakeCLIUpdater{}
	handler := cliUpdatesHandler(t, "", WithCLIUpdater(updater))
	rec := doRequest(t, handler, http.MethodPost, "/v1/cli-updates/check", "", nil)
	if rec.Code != http.StatusOK || updater.checked != 1 {
		t.Fatalf("status = %d, checks = %d, body = %s", rec.Code, updater.checked, rec.Body.String())
	}
	var body struct {
		Enabled bool             `json:"enabled"`
		Tools   []map[string]any `json:"tools"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.Enabled || len(body.Tools) != 1 || body.Tools[0]["updated_from"] != "0.160.1" || body.Tools[0]["updated_at"] != "2026-12-12T10:00:00Z" {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestCLIUpdatesMethodChecks(t *testing.T) {
	handler := cliUpdatesHandler(t, "", WithCLIUpdater(&fakeCLIUpdater{}))
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/v1/cli-updates"},
		{http.MethodDelete, "/v1/cli-updates"},
		{http.MethodGet, "/v1/cli-updates/check"},
		{http.MethodPut, "/v1/cli-updates/check"},
	} {
		if rec := doRequest(t, handler, c.method, c.path, "", nil); rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s = %d, want 405", c.method, c.path, rec.Code)
		}
	}
}

func TestCLIUpdatesDisabledWithoutUpdater(t *testing.T) {
	handler := cliUpdatesHandler(t, "")
	rec := doRequest(t, handler, http.MethodGet, "/v1/cli-updates", "", nil)
	var body struct {
		Enabled bool  `json:"enabled"`
		Tools   []any `json:"tools"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK || body.Enabled || body.Tools == nil || len(body.Tools) != 0 {
		t.Fatalf("status = %d, body = %q, err = %v", rec.Code, rec.Body.String(), err)
	}
	if rec := doRequest(t, handler, http.MethodPost, "/v1/cli-updates/check", "", nil); rec.Code != http.StatusConflict {
		t.Fatalf("check without updater = %d, want 409", rec.Code)
	}
}

func TestCLIUpdatesNeedAuth(t *testing.T) {
	updater := &fakeCLIUpdater{}
	handler := cliUpdatesHandler(t, "secret-token", WithCLIUpdater(updater))
	if rec := doRequest(t, handler, http.MethodGet, "/v1/cli-updates", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET = %d, want 401", rec.Code)
	}
	if rec := doRequest(t, handler, http.MethodPost, "/v1/cli-updates/check", "", nil); rec.Code != http.StatusUnauthorized || updater.checked != 0 {
		t.Fatalf("unauthenticated POST = %d, checks = %d", rec.Code, updater.checked)
	}
	headers := map[string]string{"Authorization": "Bearer secret-token"}
	if rec := doRequest(t, handler, http.MethodGet, "/v1/cli-updates", "", headers); rec.Code != http.StatusOK {
		t.Fatalf("authenticated GET = %d", rec.Code)
	}
}
