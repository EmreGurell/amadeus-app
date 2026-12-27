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
	"amadeus/internal/sourceembedding"
)

type embeddingAPIBackend struct {
	deletes []string
	err     error
}

func (b *embeddingAPIBackend) PendingEmbeddings(context.Context, string, int) ([]agents.PendingSourceEmbedding, error) {
	return nil, b.err
}
func (b *embeddingAPIBackend) SetEmbeddings(context.Context, string, []agents.SourceEmbeddingItem) error {
	return b.err
}
func (b *embeddingAPIBackend) EmbeddingStats(context.Context, string) (*agents.SourceEmbeddingProgress, error) {
	return &agents.SourceEmbeddingProgress{Indexed: 2, Total: 3}, b.err
}
func (b *embeddingAPIBackend) DeleteEmbeddings(_ context.Context, key string) error {
	if b.err != nil {
		return b.err
	}
	b.deletes = append(b.deletes, key)
	return nil
}

func embeddingAPIHandler(t *testing.T) (http.Handler, *agents.UserProfileStore, *embeddingAPIBackend) {
	t.Helper()
	pool := accounts.New()
	for _, account := range []accounts.Account{
		{ID: "local", Brand: "ollama", Command: "ollama", Active: true},
		{ID: "inactive", Brand: "ollama", Command: "ollama"},
		{ID: "cloud", Brand: "claude", Command: "claude", Active: true},
	} {
		if err := pool.Add(account); err != nil {
			t.Fatal(err)
		}
	}
	client := &http.Client{Transport: summaryCatalogTransport(func(req *http.Request) (*http.Response, error) {
		body := `{"models":[{"name":"bge-m3"},{"name":"both"},{"name":"chat"},{"name":"bge-empty"},{"name":"nomic-fallback"}]}`
		if req.URL.Path == "/api/show" {
			var input struct {
				Model string `json:"model"`
			}
			if json.NewDecoder(req.Body).Decode(&input) != nil {
				t.Fatal("invalid show request")
			}
			switch input.Model {
			case "bge-m3":
				body = `{"capabilities":["embedding"]}`
			case "both":
				body = `{"capabilities":["embedding","completion"]}`
			case "chat":
				body = `{"capabilities":["completion"]}`
			case "bge-empty":
				body = `{"capabilities":[]}`
			case "nomic-fallback":
				body = `{}`
			default:
				t.Fatal("unexpected model")
			}
		} else if req.URL.Path != "/api/tags" {
			t.Fatal("unexpected Ollama endpoint")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	catalog := modelcatalog.New(modelcatalog.Dependencies{HTTPClient: client})
	store := agents.NewUserProfileStore(filepath.Join(t.TempDir(), "profile.json"))
	backend := &embeddingAPIBackend{}
	selector := &sourceembedding.Selector{Accounts: pool, Catalog: catalog, Store: store}
	service := sourceembedding.New(backend, selector, sourceembedding.NewOllamaClient(client))
	handler := NewHandler(nil, nil, "test", nil, nil, nil, nil, pool, nil, nil, WithUserProfileStore(store), WithSourceEmbeddingService(service))
	return handler, store, backend
}

func embeddingAPIRequest(handler http.Handler, method, path, body string, authed bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if authed {
		req.Header.Set("Authorization", "Bearer test")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func embeddingAPISelection(t *testing.T, rec *httptest.ResponseRecorder) sourceembedding.Selection {
	t.Helper()
	if rec.Code != 200 {
		t.Fatalf("HTTP status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var selection sourceembedding.Selection
	if json.Unmarshal(rec.Body.Bytes(), &selection) != nil {
		t.Fatal("invalid selection response")
	}
	return selection
}

func TestSourceEmbeddingModelGetPutProgressChangeAndDisable(t *testing.T) {
	handler, store, backend := embeddingAPIHandler(t)
	path := "/v1/sources/embedding-model"
	initial := embeddingAPISelection(t, embeddingAPIRequest(handler, "GET", path, "", true))
	if initial.Effective.Source != "none" || initial.Configured != nil || initial.Progress != nil {
		t.Fatal("default not disabled")
	}
	selected := embeddingAPISelection(t, embeddingAPIRequest(handler, "PUT", path, `{"account_id":"local","model":"bge-m3"}`, true))
	if selected.Effective.Source != "configured" || selected.Effective.ModelKey != "ollama:local:bge-m3" || selected.Progress.Indexed != 2 || selected.Progress.Total != 3 {
		t.Fatal("invalid configured response")
	}
	get := embeddingAPISelection(t, embeddingAPIRequest(handler, "GET", path, "", true))
	if get.Configured == nil || get.Configured.Model != "bge-m3" || get.Effective.ModelKey != selected.Effective.ModelKey {
		t.Fatal("setting not persisted")
	}
	embeddingAPISelection(t, embeddingAPIRequest(handler, "PUT", path, `{"account_id":"local","model":"both"}`, true))
	cleared := embeddingAPISelection(t, embeddingAPIRequest(handler, "PUT", path, `{"account_id":"","model":""}`, true))
	if cleared.Configured != nil || cleared.Effective.Source != "none" || cleared.Progress != nil {
		t.Fatal("disable failed")
	}
	if len(backend.deletes) != 3 || backend.deletes[0] != "ollama:local:bge-m3" || backend.deletes[1] != "ollama:local:both" || backend.deletes[2] != "" {
		t.Fatal("model change cleanup incorrect")
	}
	if model, _ := store.LoadEmbeddingModel(); model != nil {
		t.Fatal("disabled setting retained")
	}
}

func TestSourceEmbeddingModelRejectsInvalidAccountAndModelWithTurkish400(t *testing.T) {
	handler, _, backend := embeddingAPIHandler(t)
	for _, body := range []string{
		`{"account_id":"missing","model":"bge-m3"}`, `{"account_id":"inactive","model":"bge-m3"}`, `{"account_id":"cloud","model":"bge-m3"}`,
		`{"account_id":"local","model":"chat"}`, `{"account_id":"local","model":"bge-empty"}`, `{"account_id":"local","model":"missing"}`,
		`{"account_id":"local","model":""}`, `{"account_id":"","model":"bge-m3"}`, `{}`, `null`, `[]`,
		`{"account_id":1,"model":"bge-m3"}`, `{"account_id":"local","model":"bge-m3","extra":true}`, `{} {}`,
	} {
		rec := embeddingAPIRequest(handler, "PUT", "/v1/sources/embedding-model", body, true)
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), "Hesap") && !strings.Contains(rec.Body.String(), "Model") {
			t.Fatalf("invalid response = %d %s", rec.Code, rec.Body.String())
		}
	}
	if len(backend.deletes) != 0 {
		t.Fatal("invalid setting deleted vectors")
	}
}

func TestSourceEmbeddingModelsCapabilitiesAuthAndMethods(t *testing.T) {
	handler, _, _ := embeddingAPIHandler(t)
	path := "/v1/sources/embedding-models"
	rec := embeddingAPIRequest(handler, "GET", path, "", true)
	var models []sourceembedding.ModelChoice
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &models) != nil || len(models) != 3 {
		t.Fatal("wrong embedding model list")
	}
	for _, model := range models {
		if model.AccountID != "local" || model.AccountLabel != "local" || model.Model == "chat" || model.Model == "bge-empty" {
			t.Fatal("ineligible model listed")
		}
	}
	for _, path := range []string{path, "/v1/sources/embedding-model"} {
		if status := embeddingAPIRequest(handler, "GET", path, "", false).Code; status != 401 {
			t.Fatal("endpoint not authenticated")
		}
		if status := embeddingAPIRequest(handler, "POST", path, `{}`, true).Code; status != 405 {
			t.Fatal("bad method accepted")
		}
	}
}

func TestSourceEmbeddingModelBackendFailurePreservesSettingAndHidesDiagnostics(t *testing.T) {
	handler, store, backend := embeddingAPIHandler(t)
	backend.err = errors.New("private backend diagnostic")
	rec := embeddingAPIRequest(handler, "PUT", "/v1/sources/embedding-model", `{"account_id":"local","model":"bge-m3"}`, true)
	if rec.Code != 502 || strings.Contains(rec.Body.String(), "private") {
		t.Fatal("unsafe backend failure")
	}
	if setting, _ := store.LoadEmbeddingModel(); setting != nil {
		t.Fatal("failed cleanup saved setting")
	}
}

func TestSourceEmbeddingNoneWithoutConfiguration(t *testing.T) {
	handler := NewHandler(nil, nil, "", nil, nil, nil, nil, accounts.New(), nil, nil)
	selection := embeddingAPISelection(t, embeddingAPIRequest(handler, "GET", "/v1/sources/embedding-model", "", false))
	if selection.Effective.Source != "none" {
		t.Fatal("automatic embedding selection must not exist")
	}
}
