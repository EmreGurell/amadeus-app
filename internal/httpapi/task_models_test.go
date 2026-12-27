package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/harness/engine"
	"amadeus/internal/taskmodels"
)

const taskModelToken = "task-model-token"

func taskModelHandler(t *testing.T, withStore bool) (http.Handler, *taskmodels.Store, *accounts.Table) {
	t.Helper()
	// The local Ollama server: its /api/show states the model's length, from
	// which the num_ctx (and so the window) of its requests follows (K1).
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/show" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"model_info":{"general.architecture":"qwen3","qwen3.context_length":40960}}`))
	}))
	t.Cleanup(ollamaSrv.Close)
	pool := accounts.New()
	for _, a := range []accounts.Account{
		{ID: "local", Brand: "ollama", Command: "ollama", Local: true, Active: true, Model: "qwen3:8b", BaseURL: ollamaSrv.URL},
		{ID: "cloud", Brand: "openrouter", Auth: accounts.AuthAPIKey, SecretRef: "or-key", Active: true},
		{ID: "claude-sub", Brand: "claude", Command: "claude", Active: true},
		{ID: "off", Brand: "openrouter", Auth: accounts.AuthAPIKey, SecretRef: "or-key"},
		{ID: "codex-sub", Brand: "codex", Command: "codex", Active: true},
	} {
		if err := pool.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	deps := &engine.Deps{Accounts: pool, SecretsDir: t.TempDir(), ConfigBaseDir: t.TempDir()}
	var store *taskmodels.Store
	if withStore {
		store = taskmodels.NewStore(filepath.Join(t.TempDir(), taskmodels.FileName))
		deps.TaskModels = store
	}
	handler := NewHandler(nil, nil, taskModelToken, nil, nil, nil, nil, pool, nil, &HarnessDeps{Engine: deps})
	return handler, store, pool
}

func taskModelRequest(t *testing.T, h http.Handler, method, body, token string) (int, compactionModelResponse, string) {
	t.Helper()
	req := httptest.NewRequest(method, "/v1/task-models/compaction", strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out compactionModelResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %s: %v", rec.Body.String(), err)
		}
	}
	return rec.Code, out, rec.Body.String()
}

func TestCompactionModelGetPutClear(t *testing.T) {
	h, store, _ := taskModelHandler(t, true)
	code, got, _ := taskModelRequest(t, h, http.MethodGet, "", taskModelToken)
	if code != http.StatusOK || !got.Available || got.Status != taskModelUnset || got.Configured != nil {
		t.Fatalf("initial = %d %+v", code, got)
	}
	ids := map[string]bool{}
	for _, a := range got.Accounts {
		ids[a.ID] = a.LeavesMachine
	}
	// Claude subscription and the disabled account are not offered; the
	// local one stays here, the others leave the machine.
	if len(ids) != 3 || ids["local"] || !ids["cloud"] || !ids["codex-sub"] {
		t.Fatalf("accounts = %+v", got.Accounts)
	}

	// Ollama with a stated window: ready, local.
	code, got, body := taskModelRequest(t, h, http.MethodPut, `{"account_id":"local","model":"qwen3:8b","context_window":32768}`, taskModelToken)
	if code != http.StatusOK || got.Status != taskModelReady || got.ContextWindow != 32768 || got.WindowSource != engine.WindowFromSetting ||
		got.LeavesMachine || got.Configured == nil || got.Configured.Model != "qwen3:8b" {
		t.Fatalf("put local = %d %+v %s", code, got, body)
	}
	if c, ok, err := store.Load(); err != nil || !ok || c.AccountID != "local" || c.ContextWindow != 32768 {
		t.Fatalf("stored = %+v %v %v", c, ok, err)
	}
	// Ollama without one (K1): the num_ctx its requests carry,
	// min(the model's length, 32768), from the model.
	_, got, _ = taskModelRequest(t, h, http.MethodPut, `{"account_id":"local","model":"qwen3:8b"}`, taskModelToken)
	if got.Status != taskModelReady || got.ContextWindow != 32768 || got.WindowSource != engine.WindowFromModel {
		t.Fatalf("put local without window = %+v", got)
	}
	// A cloud account: leaves the machine.
	_, got, _ = taskModelRequest(t, h, http.MethodPut, `{"account_id":"cloud","model":"openai/gpt-5","context_window":400000}`, taskModelToken)
	if got.Status != taskModelReady || !got.LeavesMachine {
		t.Fatalf("put cloud = %+v", got)
	}

	// Clear: an empty pair, then DELETE.
	if _, got, _ = taskModelRequest(t, h, http.MethodPut, `{"account_id":"","model":""}`, taskModelToken); got.Status != taskModelUnset || got.Configured != nil {
		t.Fatalf("clear = %+v", got)
	}
	taskModelRequest(t, h, http.MethodPut, `{"account_id":"cloud","model":"x","context_window":400000}`, taskModelToken)
	if _, got, _ = taskModelRequest(t, h, http.MethodDelete, "", taskModelToken); got.Status != taskModelUnset {
		t.Fatalf("delete = %+v", got)
	}
}

func TestCompactionModelValidation(t *testing.T) {
	h, store, _ := taskModelHandler(t, true)
	for _, tc := range []struct{ name, body, want string }{
		{"claude subscription", `{"account_id":"claude-sub","model":"claude-haiku-4-5"}`, "abonelik girişi yalnız kendi CLI"},
		{"unknown account", `{"account_id":"yok","model":"m"}`, "Bilinmeyen hesap"},
		{"disabled account", `{"account_id":"off","model":"m"}`, "devre dışı"},
		{"empty model", `{"account_id":"cloud","model":"  "}`, "Model boş olamaz"},
		{"empty account", `{"account_id":"","model":"m"}`, "Hesap boş olamaz"},
		{"window too small", `{"account_id":"cloud","model":"m","context_window":100}`, "bağlam penceresi"},
		{"window too large", `{"account_id":"cloud","model":"m","context_window":999999999}`, "bağlam penceresi"},
		{"missing model", `{"account_id":"cloud"}`, "birlikte belirtilmeli"},
		{"unknown field", `{"account_id":"cloud","model":"m","role":"x"}`, "birlikte belirtilmeli"},
		{"not json", `bozuk`, "birlikte belirtilmeli"},
		{"model too long", `{"account_id":"cloud","model":"` + strings.Repeat("m", taskmodels.MaxModelLength+1) + `"}`, "en çok 200 karakter"},
		{"model newline", `{"account_id":"cloud","model":"qwen3\n:8b"}`, "satır sonu içeremez"},
		{"model control", `{"account_id":"cloud","model":"qwen3\u001b[2J"}`, "denetim karakteri"},
		{"account too long", `{"account_id":"` + strings.Repeat("a", taskmodels.MaxAccountIDLength+1) + `","model":"m"}`, "en çok 200 karakter"},
		{"account newline", `{"account_id":"cloud\nx","model":"m"}`, "satır sonu içeremez"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, _, body := taskModelRequest(t, h, http.MethodPut, tc.body, taskModelToken)
			if code != http.StatusBadRequest || !strings.Contains(strings.ToLower(body), strings.ToLower(tc.want)) {
				t.Fatalf("= %d %s, want 400 with %q", code, body, tc.want)
			}
		})
	}
	if _, ok, _ := store.Load(); ok {
		t.Fatal("a refused PUT stored something")
	}
	if code, _, _ := taskModelRequest(t, h, http.MethodPost, `{}`, taskModelToken); code != http.StatusMethodNotAllowed {
		t.Fatalf("POST = %d", code)
	}
}

func TestCompactionModelAuth(t *testing.T) {
	h, _, _ := taskModelHandler(t, true)
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		for _, token := range []string{"", "wrong"} {
			if code, _, _ := taskModelRequest(t, h, method, `{"account_id":"cloud","model":"m"}`, token); code != http.StatusUnauthorized {
				t.Fatalf("%s with %q = %d", method, token, code)
			}
		}
	}
}

// What a turn would fall back on is said in GET: a deleted account, a broken
// file (which a new choice then replaces).
func TestCompactionModelStaleSetting(t *testing.T) {
	h, store, pool := taskModelHandler(t, true)
	if err := store.SetCompaction(taskmodels.Compaction{AccountID: "cloud", Model: "m", ContextWindow: 400000}); err != nil {
		t.Fatal(err)
	}
	if err := pool.Remove("cloud"); err != nil {
		t.Fatal(err)
	}
	if _, got, _ := taskModelRequest(t, h, http.MethodGet, "", taskModelToken); got.Status != taskModelUnusable || !strings.Contains(got.Problem, "artık yok") {
		t.Fatalf("deleted account = %+v", got)
	}
	if err := os.WriteFile(store.Path(), []byte("{bozuk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, got, _ := taskModelRequest(t, h, http.MethodGet, "", taskModelToken); got.Status != taskModelUnset || !strings.Contains(got.Problem, "okunamadı") {
		t.Fatalf("broken file = %+v", got)
	}
	if code, got, _ := taskModelRequest(t, h, http.MethodPut, `{"account_id":"local","model":"q","context_window":20000}`, taskModelToken); code != http.StatusOK || got.Status != taskModelReady {
		t.Fatalf("put over a broken file = %d %+v", code, got)
	}
}

// A gateway without a harness state directory keeps no setting: GET says so,
// a PUT is refused.
func TestCompactionModelWithoutStore(t *testing.T) {
	h, _, _ := taskModelHandler(t, false)
	if code, got, _ := taskModelRequest(t, h, http.MethodGet, "", taskModelToken); code != http.StatusOK || got.Available || got.Status != taskModelUnset {
		t.Fatalf("get = %d %+v", code, got)
	}
	if code, _, _ := taskModelRequest(t, h, http.MethodPut, `{"account_id":"local","model":"q"}`, taskModelToken); code != http.StatusServiceUnavailable {
		t.Fatalf("put = %d", code)
	}
}
