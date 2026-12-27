package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/modelcatalog"
	"amadeus/internal/sourcesummary"
)

type summaryTestCatalog struct{ err error }

func (c *summaryTestCatalog) List(_ context.Context, account accounts.Account) ([]modelcatalog.Model, error) {
	if account.Brand == "ollama" {
		return []modelcatalog.Model{{ID: "bge-large"}, {ID: "qwen:8b"}}, c.err
	}
	return []modelcatalog.Model{{ID: "claude-haiku-4-5"}, {ID: "claude-sonnet-5-5"}}, c.err
}

func summaryModelTestHandler(t *testing.T) (http.Handler, *agents.UserProfileStore, *summaryTestCatalog) {
	t.Helper()
	pool := accounts.New()
	for _, account := range []accounts.Account{
		{ID: "local", Brand: "ollama", Command: "ollama", Local: true, Active: true},
		{ID: "cloud", Brand: "claude", Command: "claude", Active: true},
		{ID: "inactive", Brand: "claude", Command: "claude"},
		{ID: "codex", Brand: "codex", Command: "codex", Active: true},
	} {
		if err := pool.Add(account); err != nil {
			t.Fatal(err)
		}
	}
	store := agents.NewUserProfileStore(filepath.Join(t.TempDir(), "user-profile.json"))
	catalog := &summaryTestCatalog{}
	selector := &sourcesummary.Selector{Accounts: pool, Catalog: catalog, Store: store}
	handler := NewHandler(nil, nil, "summary-test-token", nil, nil, nil, nil, pool, nil, nil,
		WithUserProfileStore(store), WithSourceSummarySelector(selector))
	return handler, store, catalog
}

func summaryModelRequest(handler http.Handler, method, body, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/v1/sources/summary-model", strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestSummaryModelGetPutClearAndAuth(t *testing.T) {
	handler, store, _ := summaryModelTestHandler(t)
	if err := store.Save(agents.UserProfile{Nickname: "Example"}); err != nil {
		t.Fatal(err)
	}
	initial := summaryModelRequest(handler, http.MethodGet, "", "summary-test-token")
	assertSummarySelection(t, initial, "ollama", "local", "qwen:8b", false)
	put := summaryModelRequest(handler, http.MethodPut, `{"account_id":"cloud","model":"claude-sonnet-5-5"}`, "summary-test-token")
	assertSummarySelection(t, put, "configured", "cloud", "claude-sonnet-5-5", true)
	get := summaryModelRequest(handler, http.MethodGet, "", "summary-test-token")
	assertSummarySelection(t, get, "configured", "cloud", "claude-sonnet-5-5", true)
	if profile, err := store.Load(); err != nil || profile.Nickname != "Example" {
		t.Fatal("setting changed profile")
	}
	clear := summaryModelRequest(handler, http.MethodPut, `{"account_id":"","model":""}`, "summary-test-token")
	assertSummarySelection(t, clear, "ollama", "local", "qwen:8b", false)
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		if rec := summaryModelRequest(handler, method, `{}`, ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("auth status = %d", rec.Code)
		}
	}
	if rec := summaryModelRequest(handler, http.MethodPost, `{}`, "summary-test-token"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d", rec.Code)
	}
}

func TestSummaryModelRejectsInvalidSettingWithTurkish400(t *testing.T) {
	handler, _, _ := summaryModelTestHandler(t)
	for _, body := range []string{
		`{"account_id":"missing","model":"qwen:8b"}`, `{"account_id":"inactive","model":"claude-haiku-4-5"}`,
		`{"account_id":"local","model":"missing"}`, `{"account_id":"local","model":"bge-large"}`,
		`{"account_id":"codex","model":"test"}`, `{"account_id":"local","model":""}`,
		`{}`, `null`, `{"account_id":1,"model":"qwen:8b"}`, `{"account_id":"local","model":"qwen:8b","extra":true}`, `{} {}`,
	} {
		rec := summaryModelRequest(handler, http.MethodPut, body, "summary-test-token")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Hesap") && !strings.Contains(rec.Body.String(), "Model") && !strings.Contains(rec.Body.String(), "araçsız") {
			t.Fatalf("invalid setting status/body = %d/%s", rec.Code, rec.Body.String())
		}
	}
}

func TestSummaryModelHidesCatalogDiagnostics(t *testing.T) {
	handler, _, catalog := summaryModelTestHandler(t)
	catalog.err = errors.New("private model diagnostic")
	rec := summaryModelRequest(handler, http.MethodPut, `{"account_id":"local","model":"qwen:8b"}`, "summary-test-token")
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "Model kataloğuna ulaşılamıyor") || strings.Contains(rec.Body.String(), "private") {
		t.Fatalf("unsafe catalog response: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSummaryModelCatalogFailureReturnsConfiguredUnavailableAndAllowsAutomatic(t *testing.T) {
	handler, store, catalog := summaryModelTestHandler(t)
	setting := &agents.SourceSummaryModel{AccountID: "local", Model: "qwen:8b"}
	if err := store.SaveSummaryModel(setting); err != nil {
		t.Fatal(err)
	}
	catalog.err = errors.New("private catalog diagnostic")
	rec := summaryModelRequest(handler, http.MethodGet, "", "summary-test-token")
	var response struct {
		Configured *agents.SourceSummaryModel `json:"configured"`
		Effective  map[string]string          `json:"effective"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &response) != nil || response.Configured == nil || *response.Configured != *setting {
		t.Fatalf("unavailable GET = %d %s", rec.Code, rec.Body.String())
	}
	if len(response.Effective) != 2 || response.Effective["source"] != "unavailable" || response.Effective["error"] != "Model kataloğuna ulaşılamıyor" {
		t.Fatalf("unavailable effective = %+v", response.Effective)
	}
	failed := summaryModelRequest(handler, http.MethodPut, `{"account_id":"cloud","model":"claude-haiku-4-5"}`, "summary-test-token")
	if failed.Code != http.StatusBadGateway || !strings.Contains(failed.Body.String(), "Model kataloğuna ulaşılamıyor") {
		t.Fatalf("unvalidated PUT = %d %s", failed.Code, failed.Body.String())
	}
	if saved, err := store.LoadSummaryModel(); err != nil || saved == nil || *saved != *setting {
		t.Fatal("failed PUT changed configured summary")
	}
	clear := summaryModelRequest(handler, http.MethodPut, `{"account_id":"","model":""}`, "summary-test-token")
	if clear.Code != http.StatusOK {
		t.Fatalf("automatic PUT = %d %s", clear.Code, clear.Body.String())
	}
	if json.Unmarshal(clear.Body.Bytes(), &response) != nil || response.Configured != nil || response.Effective["source"] != "unavailable" {
		t.Fatalf("automatic response = %s", clear.Body.String())
	}
	if saved, err := store.LoadSummaryModel(); err != nil || saved != nil {
		t.Fatal("automatic did not clear setting")
	}
}

func TestSummaryModelNoneWithoutAccountsOrProfile(t *testing.T) {
	handler := NewHandler(nil, nil, "", nil, nil, nil, nil, accounts.New(), nil, nil)
	assertSummarySelection(t, summaryModelRequest(handler, http.MethodGet, "", ""), "none", "", "", false)
}

type summaryCatalogTransport func(*http.Request) (*http.Response, error)

func (f summaryCatalogTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestSummaryModelAndModelsShareLiveOllamaCatalog(t *testing.T) {
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "local", Brand: "ollama", Command: "ollama", Local: true, Active: true}); err != nil {
		t.Fatal(err)
	}
	catalog := modelcatalog.New(modelcatalog.Dependencies{HTTPClient: &http.Client{Transport: summaryCatalogTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPost && req.URL.Path == "/api/show" {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"capabilities":["completion"]}`))}, nil
		}
		if req.Method != http.MethodGet || req.URL.Path != "/api/tags" {
			t.Fatalf("catalog endpoint = %s %s", req.Method, req.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"models":[{"name":"qwen:8b"}]}`))}, nil
	})}})
	store := agents.NewUserProfileStore(filepath.Join(t.TempDir(), "user-profile.json"))
	handler := NewHandler(nil, nil, "", nil, nil, nil, nil, pool, nil, nil, WithUserProfileStore(store), WithModelCatalog(catalog))
	models := httptest.NewRecorder()
	handler.ServeHTTP(models, httptest.NewRequest(http.MethodGet, "/v1/models?brand=ollama", nil))
	if models.Code != http.StatusOK || !strings.Contains(models.Body.String(), `"id":"qwen:8b"`) {
		t.Fatalf("Ollama models = %d %s", models.Code, models.Body.String())
	}
	assertSummarySelection(t, summaryModelRequest(handler, http.MethodGet, "", ""), "ollama", "local", "qwen:8b", false)
	assertSummarySelection(t, summaryModelRequest(handler, http.MethodPut, `{"account_id":"local","model":"qwen:8b"}`, ""), "configured", "local", "qwen:8b", true)
}

func assertSummarySelection(t *testing.T, rec *httptest.ResponseRecorder, source, account, model string, configured bool) {
	t.Helper()
	var selection sourcesummary.Selection
	if err := json.Unmarshal(rec.Body.Bytes(), &selection); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("response = %d %s; %v", rec.Code, rec.Body.String(), err)
	}
	if selection.Effective.Source != source || selection.Effective.AccountID != account || selection.Effective.Model != model || (selection.Configured != nil) != configured {
		t.Fatalf("selection = %+v", selection)
	}
	var shape map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &shape); err != nil {
		t.Fatal(err)
	}
	var effective map[string]json.RawMessage
	if err := json.Unmarshal(shape["effective"], &effective); err != nil || len(shape) != 2 || len(effective) != 3 {
		t.Fatalf("unexpected response shape: %s", rec.Body.String())
	}
}

func TestSummaryModelExclusionIsScopedToAccountForAutomaticAndManualSelection(t *testing.T) {
	for _, brand := range []string{"ollama", "claude"} {
		t.Run(brand, func(t *testing.T) {
			pool := accounts.New()
			for _, id := range []string{"first", "second"} {
				if err := pool.Add(accounts.Account{ID: id, Brand: brand, Command: brand, Local: brand == "ollama", Active: true, BaseURL: "https://" + id + ".invalid"}); err != nil {
					t.Fatal(err)
				}
			}
			store := agents.NewUserProfileStore(filepath.Join(t.TempDir(), "user-profile.json"))
			selector := &sourcesummary.Selector{Accounts: pool, Catalog: &summaryTestCatalog{}, Store: store}
			model := "qwen:8b"
			if brand == "claude" {
				model = "claude-haiku-4-5"
			}
			selector.ExcludeModel(sourcesummary.Target{AccountID: "first", Brand: brand, Model: model})
			handler := NewHandler(nil, nil, "", nil, nil, nil, nil, pool, nil, nil, WithSourceSummarySelector(selector))
			assertSummarySelection(t, summaryModelRequest(handler, http.MethodGet, "", ""), brand, "second", model, false)
			for _, id := range []string{"first", "second", "first"} {
				rec := summaryModelRequest(handler, http.MethodPut, `{"account_id":"`+id+`","model":"`+model+`"}`, "")
				if id == "second" {
					assertSummarySelection(t, rec, "configured", id, model, true)
				} else if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "sohbet için uygun değil") {
					t.Fatalf("excluded account setting=%d %s", rec.Code, rec.Body.String())
				}
			}
			setting, err := store.LoadSummaryModel()
			if err != nil || setting == nil || setting.AccountID != "second" {
				t.Fatalf("rejected setting changed valid account: setting=%+v err=%v", setting, err)
			}
		})
	}
}

func TestSummaryModelRejectsEmbeddingCapabilitiesWithTurkish400(t *testing.T) {
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "local", Brand: "ollama", Command: "ollama", Local: true, Active: true}); err != nil {
		t.Fatal(err)
	}
	catalog := modelcatalog.New(modelcatalog.Dependencies{HTTPClient: &http.Client{Transport: summaryCatalogTransport(func(req *http.Request) (*http.Response, error) {
		body := `{"models":[{"name":"all-minilm:latest"},{"name":"vector-only"},{"name":"qwen:8b"}]}`
		if req.URL.Path == "/api/show" {
			var input struct {
				Model string `json:"model"`
			}
			if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
				t.Fatal(err)
			}
			body = `{"capabilities":["embedding"]}`
			if input.Model == "qwen:8b" {
				body = `{"capabilities":["completion"]}`
			}
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}})
	store := agents.NewUserProfileStore(filepath.Join(t.TempDir(), "user-profile.json"))
	selector := &sourcesummary.Selector{Accounts: pool, Catalog: catalog, Store: store}
	handler := NewHandler(nil, nil, "", nil, nil, nil, nil, pool, nil, nil, WithSourceSummarySelector(selector))
	for _, name := range []string{"all-minilm:latest", "vector-only"} {
		rec := summaryModelRequest(handler, http.MethodPut, `{"account_id":"local","model":"`+name+`"}`, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "sohbet için uygun değil") {
			t.Fatalf("embedding model accepted: %d %s", rec.Code, rec.Body.String())
		}
		if setting, err := store.LoadSummaryModel(); err != nil || setting != nil {
			t.Fatal("rejected embedding setting persisted")
		}
	}
	assertSummarySelection(t, summaryModelRequest(handler, http.MethodPut, `{"account_id":"local","model":"qwen:8b"}`, ""), "configured", "local", "qwen:8b", true)
}
