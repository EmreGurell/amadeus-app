package httpapi

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/modelcatalog"
)

// The model list of the OpenAI compatible brands (H3.1c): the provider's own
// GET /models, in the fields every brand's answer has.
func TestModelsOfOpenAICompatibleBrands(t *testing.T) {
	status, lists := http.StatusOK, 0
	var auth, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lists++
		auth = r.Header.Get("Authorization")
		if r.URL.Path != "/v1/models" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	defer srv.Close()
	secrets := t.TempDir()
	if err := os.WriteFile(filepath.Join(secrets, "k.txt"), []byte("sk-gizli-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog := modelcatalog.New(modelcatalog.Dependencies{SecretsDir: secrets})
	table := accounts.New()
	for _, brand := range []string{"openrouter", "deepseek", "moonshot"} {
		addModelTestAccount(t, table, accounts.Account{ID: brand + "-models", Brand: brand, Auth: accounts.AuthAPIKey, SecretRef: "k.txt", BaseURL: srv.URL + "/v1", Active: true})
	}
	addModelTestAccount(t, table, accounts.Account{ID: "lmstudio-models", Brand: "lmstudio", Local: true, BaseURL: srv.URL + "/v1/", Active: true})
	// The whole chat address, as a provider's page shows it.
	addModelTestAccount(t, table, accounts.Account{ID: "compat-models", Brand: "openai-compat", Local: true, BaseURL: srv.URL + "/v1/chat/completions", Active: true})
	handler := modelTestHandler(t, table, catalog)

	const openRouter = `{"data":[
		{"id":"openai/gpt-5","name":"OpenAI: GPT-5","context_length":400000,"architecture":{"input_modalities":["text","image"]},"supported_parameters":["tools","reasoning"],"reasoning":{"supported_efforts":["high","low"],"default_effort":"low"}},
		{"id":"deepseek/deepseek-v4","name":"DeepSeek V4","architecture":{"input_modalities":["text"]},"top_provider":{"context_length":65536}}]}`
	const plain = `{"object":"list","data":[{"id":"qwen3:8b","object":"model"}]}`
	// H3.6d: the stated efforts are offered; a model stating none has no field.
	const openRouterModels = `{"id":"openai/gpt-5","label":"OpenAI: GPT-5","reasoning_efforts":["high","low"],"default_reasoning_effort":"low","fast_supported":false,"image_input":true,"context_window":400000},` +
		`{"id":"deepseek/deepseek-v4","label":"DeepSeek V4","default_reasoning_effort":"","fast_supported":false,"image_input":false,"context_window":65536}`
	const plainModels = `{"id":"qwen3:8b","label":"qwen3:8b","default_reasoning_effort":"","fast_supported":false}`
	for _, tc := range []struct{ brand, account, list, models, auth string }{
		{"openrouter", "openrouter-models", openRouter, openRouterModels, "Bearer sk-gizli-1"},
		{"deepseek", "deepseek-models", plain, plainModels, "Bearer sk-gizli-1"},
		{"moonshot", "moonshot-models", plain, plainModels, "Bearer sk-gizli-1"},
		{"lmstudio", "lmstudio-models", plain, plainModels, ""},
		{"openai-compat", "compat-models", plain, plainModels, ""},
	} {
		body, lists = tc.list, 0
		want := fmt.Sprintf(`{"models":[%s],"account_id":"%s"}`, tc.models, tc.account)
		for _, query := range []string{"", "&account_id=" + tc.account} {
			rec := doRequest(t, handler, http.MethodGet, "/v1/models?brand="+tc.brand+query, "", nil)
			if got := strings.TrimSuffix(rec.Body.String(), "\n"); rec.Code != http.StatusOK || got != want {
				t.Fatalf("%s = %d\n got %s\nwant %s", tc.brand, rec.Code, got, want)
			}
		}
		if lists != 1 || auth != tc.auth {
			t.Errorf("%s: %d requests, Authorization %q", tc.brand, lists, auth)
		}
	}

	// An empty list is an answer, not an error.
	addModelTestAccount(t, table, accounts.Account{ID: "compat-empty", Brand: "openai-compat", Local: true, BaseURL: srv.URL + "/v1", Active: true})
	body = `{"data":[]}`
	if rec := doRequest(t, handler, http.MethodGet, "/v1/models?brand=openai-compat&account_id=compat-empty", "", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"models":[]`) {
		t.Errorf("empty list: %d %s", rec.Code, rec.Body.String())
	}

	body = `sk-gizli-1 bu yanıt gösterilmez`
	addModelTestAccount(t, table, accounts.Account{ID: "or-errors", Brand: "openrouter", Auth: accounts.AuthAPIKey, SecretRef: "k.txt", BaseURL: srv.URL + "/v1", Active: true})
	addModelTestAccount(t, table, accounts.Account{ID: "or-no-key-file", Brand: "openrouter", Auth: accounts.AuthAPIKey, SecretRef: "yok.txt", BaseURL: srv.URL + "/v1", Active: true})
	addModelTestAccount(t, table, accounts.Account{ID: "or-down", Brand: "openrouter", Auth: accounts.AuthAPIKey, SecretRef: "k.txt", BaseURL: "http://127.0.0.1:1/v1", Active: true})
	for _, tc := range []struct {
		account string
		status  int
		want    string
	}{
		{"or-errors", http.StatusUnauthorized, "API anahtarını kabul etmedi (HTTP 401)"},
		{"or-errors", http.StatusForbidden, "API anahtarını kabul etmedi (HTTP 403)"},
		{"or-errors", http.StatusNotFound, "model listesi vermiyor (HTTP 404)"},
		{"or-errors", http.StatusServiceUnavailable, "(HTTP 503)"},
		{"or-errors", http.StatusOK, "Model kataloğu alınamadı"},
		{"or-no-key-file", http.StatusOK, "API anahtarı okunamadı"},
		{"or-down", http.StatusOK, "Sağlayıcıya ulaşılamadı"},
	} {
		status = tc.status
		rec := doRequest(t, handler, http.MethodGet, "/v1/models?brand=openrouter&account_id="+tc.account, "", nil)
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%s %d: %d %s", tc.account, tc.status, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "gizli") || strings.Contains(rec.Body.String(), secrets) {
			t.Errorf("%s: leaked %s", tc.account, rec.Body.String())
		}
	}
	if rec := doRequest(t, handler, http.MethodGet, "/v1/models?brand=grok", "", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown brand: %d", rec.Code)
	}
}

// H3.6d: a model's efforts are listed for a preset whose requests carry one,
// only from the provider's own list and only in an effort's shape; an
// "every level" (null) list and LM Studio offer none.
func TestModelsOfOpenAICompatibleBrandsListEfforts(t *testing.T) {
	list := `{"data":[
		{"id":"ds","effort":{"supported_levels":["low","high","low"],"default_level":"high"}},
		{"id":"or-null","reasoning":{"supported_efforts":null,"default_effort":"medium"}},
		{"id":"odd","effort":{"supported_levels":["low","h\"igh","` + strings.Repeat("x", 33) + `",""],"default_level":"h\"igh"}},
		{"id":"none","supported_parameters":["tools"]}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, list) }))
	defer srv.Close()
	secrets := t.TempDir()
	if err := os.WriteFile(filepath.Join(secrets, "k.txt"), []byte("sk-gizli-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog := modelcatalog.New(modelcatalog.Dependencies{SecretsDir: secrets})
	table := accounts.New()
	const offered = `{"models":[{"id":"ds","label":"ds","reasoning_efforts":["low","high"],"default_reasoning_effort":"high","fast_supported":false},` +
		`{"id":"or-null","label":"or-null","default_reasoning_effort":"","fast_supported":false},` +
		`{"id":"odd","label":"odd","reasoning_efforts":["low"],"default_reasoning_effort":"","fast_supported":false},` +
		`{"id":"none","label":"none","default_reasoning_effort":"","fast_supported":false}],"account_id":"%s"}`
	const hidden = `{"models":[{"id":"ds","label":"ds","default_reasoning_effort":"","fast_supported":false},` +
		`{"id":"or-null","label":"or-null","default_reasoning_effort":"","fast_supported":false},` +
		`{"id":"odd","label":"odd","default_reasoning_effort":"","fast_supported":false},` +
		`{"id":"none","label":"none","default_reasoning_effort":"","fast_supported":false}],"account_id":"%s"}`
	for brand, want := range map[string]string{"deepseek": offered, "openai-compat": offered, "lmstudio": hidden} {
		id := brand + "-efforts"
		account := accounts.Account{ID: id, Brand: brand, Local: true, BaseURL: srv.URL + "/v1", Active: true}
		if brand == "deepseek" {
			account = accounts.Account{ID: id, Brand: brand, Auth: accounts.AuthAPIKey, SecretRef: "k.txt", BaseURL: srv.URL + "/v1", Active: true}
		}
		addModelTestAccount(t, table, account)
		handler := modelTestHandler(t, table, catalog)
		rec := doRequest(t, handler, http.MethodGet, "/v1/models?brand="+brand+"&account_id="+id, "", nil)
		if got := strings.TrimSuffix(rec.Body.String(), "\n"); rec.Code != http.StatusOK || got != fmt.Sprintf(want, id) {
			t.Errorf("%s = %d\n got %s\nwant %s", brand, rec.Code, got, fmt.Sprintf(want, id))
		}
	}
}
