package httpapi

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/memory/approval"
	"amadeus/internal/memory/vaultread"
)

func vaultSearchHandler(t *testing.T, files map[string]string, excluded []string) http.Handler {
	t.Helper()
	root := t.TempDir()
	for rel, body := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mem := &MemoryDeps{
		Queue:          approval.NewQueue(filepath.Join(t.TempDir(), "approvals.jsonl")),
		VaultClonePath: root,
		VaultReader:    vaultread.New(root, excluded),
	}
	return NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, testAgentsTable(t), testRoomsDeps(t),
		testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
}

func TestVaultSearchAnswersWithKeywordMatchingWhenNoEmbeddingIsWired(t *testing.T) {
	h := vaultSearchHandler(t, map[string]string{
		"Projects/Atlas.md": "# Atlas plan\n\nThe launch plan for atlas.",
		"Finances/tax.md":   "atlas tax return",
	}, []string{"Finances/"})
	rec := doRequest(t, h, http.MethodPost, "/v1/vault/search", `{"q":"atlas"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Mode    string `json:"mode"`
		Results []struct {
			Path    string  `json:"path"`
			Title   string  `json:"title"`
			Snippet string  `json:"snippet"`
			Score   float64 `json:"score"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Mode != "keyword" || len(body.Results) != 1 || body.Results[0].Path != "Projects/Atlas.md" || body.Results[0].Title != "Atlas plan" || body.Results[0].Snippet == "" {
		t.Fatalf("body = %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "Finances") {
		t.Fatalf("an excluded path came back: %s", rec.Body.String())
	}
	scoped := doRequest(t, h, http.MethodPost, "/v1/vault/search", `{"q":"atlas","scope":"Projects","limit":1}`, nil)
	if scoped.Code != http.StatusOK || !strings.Contains(scoped.Body.String(), "Projects/Atlas.md") {
		t.Fatalf("scoped: %d %s", scoped.Code, scoped.Body.String())
	}
}

func TestVaultSearchValidatesTheRequest(t *testing.T) {
	h := vaultSearchHandler(t, map[string]string{"A.md": "alpha"}, nil)
	for name, body := range map[string]string{
		"no query":       `{}`,
		"blank query":    `{"q":"   "}`,
		"long query":     `{"q":"` + strings.Repeat("a", 501) + `"}`,
		"zero limit":     `{"q":"a","limit":0}`,
		"huge limit":     `{"q":"a","limit":51}`,
		"scope outside":  `{"q":"a","scope":"../x"}`,
		"scope excluded": `{"q":"a","scope":".git"}`,
		"not json":       `nope`,
	} {
		if rec := doRequest(t, h, http.MethodPost, "/v1/vault/search", body, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, body=%s", name, rec.Code, rec.Body.String())
		}
	}
	if rec := doRequest(t, h, http.MethodGet, "/v1/vault/search", "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET search: %d", rec.Code)
	}
	if rec := doRequest(t, h, http.MethodPost, "/v1/vault/search", `{"q":"a","limit":50}`, nil); rec.Code != http.StatusOK {
		t.Errorf("the largest limit: %d", rec.Code)
	}
	big := `{"q":"` + strings.Repeat("a", vaultSearchMaxBodyBytes) + `"}`
	if rec := doRequest(t, h, http.MethodPost, "/v1/vault/search", big, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("an oversized body: %d", rec.Code)
	}
}

func TestVaultSearchIsUnavailableWithoutAVaultAndStatusSaysKeyword(t *testing.T) {
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", nil, testAgentsTable(t), testRoomsDeps(t),
		testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
	rec := doRequest(t, h, http.MethodPost, "/v1/vault/search", `{"q":"alpha"}`, nil)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "vault_search_unavailable") {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	status := doRequest(t, h, http.MethodGet, "/v1/vault/search/status", "", nil)
	if status.Code != http.StatusOK || !strings.Contains(status.Body.String(), `"mode":"keyword"`) || !strings.Contains(status.Body.String(), `"reason":"not_configured"`) {
		t.Fatalf("status = %d, body=%s", status.Code, status.Body.String())
	}
	if rec := doRequest(t, h, http.MethodPost, "/v1/vault/search/status", "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status: %d", rec.Code)
	}
}
