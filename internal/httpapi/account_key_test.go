package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/accounts"
)

// An API key comes in once, through the write endpoints, and goes nowhere but
// the secrets directory (H3.1c).
func TestAccountAPIKeyIsWriteOnly(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	secrets := t.TempDir()
	other := filepath.Join(secrets, "skill-x-token.txt")
	if err := os.WriteFile(other, []byte("baska-sir"), 0o600); err != nil {
		t.Fatal(err)
	}
	table := accounts.New()
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), table, testAccountAuthDeps(t), nil, WithSecretsDir(secrets))
	var answers strings.Builder
	send := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		rec := doRequest(t, h, method, path, body, nil)
		answers.WriteString(rec.Body.String())
		if rec.Code != want {
			t.Fatalf("%s %s = %d %s", method, path, rec.Code, rec.Body.String())
		}
		return rec
	}
	keyOf := func(id string) string {
		t.Helper()
		a, ok := table.Resolve(id)
		if !ok {
			t.Fatalf("%s: no account", id)
		}
		key, err := a.LoadSecret(secrets)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}

	// The caller's secret_ref does not pick the file.
	rec := send(http.MethodPost, "/v1/accounts", `{"id":"or-1","brand":"openrouter","auth":"api-key","secret_ref":"skill-x-token.txt","api_key":"sk-gizli-bir","active":true}`, http.StatusCreated)
	var created accountResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.SecretRef != accounts.SecretRefFor("or-1") {
		t.Fatalf("%v %+v", err, created)
	}
	if data, _ := os.ReadFile(other); string(data) != "baska-sir" || keyOf("or-1") != "sk-gizli-bir" {
		t.Fatalf("other file %q, key %q", data, keyOf("or-1"))
	}

	// A taken id does not get its key replaced.
	send(http.MethodPost, "/v1/accounts", `{"id":"or-1","brand":"openrouter","auth":"api-key","api_key":"sk-gizli-calinti"}`, http.StatusConflict)
	// Refused before anything is written.
	send(http.MethodPost, "/v1/accounts", `{"id":"oc-1","brand":"openai-compat","auth":"api-key","api_key":"sk-gizli-url"}`, http.StatusBadRequest)
	send(http.MethodPost, "/v1/accounts", `{"id":"oc-1","brand":"openai-compat","auth":"api-key","api_key":"sk gizli","base_url":"https://llm.example/v1"}`, http.StatusBadRequest)
	send(http.MethodPost, "/v1/accounts", `{"id":"oc-1","brand":"openai-compat","local":true,"api_key":"sk-gizli-yerel","base_url":"https://llm.example/v1"}`, http.StatusBadRequest)
	send(http.MethodPut, "/v1/accounts/yok", `{"brand":"openrouter","auth":"api-key","api_key":"sk-gizli-yok"}`, http.StatusNotFound)
	if keyOf("or-1") != "sk-gizli-bir" {
		t.Fatalf("key %q", keyOf("or-1"))
	}
	if n := keyFiles(t, secrets); n != 1 {
		t.Fatalf("%d key files", n)
	}

	// An edit without a key keeps the one there is, and a new one replaces it.
	send(http.MethodPut, "/v1/accounts/or-1", `{"brand":"openrouter","auth":"api-key","secret_ref":"`+created.SecretRef+`","model":"m","active":true}`, http.StatusOK)
	if keyOf("or-1") != "sk-gizli-bir" {
		t.Fatalf("key %q", keyOf("or-1"))
	}
	send(http.MethodPut, "/v1/accounts/or-1", `{"brand":"openrouter","auth":"api-key","api_key":"sk-gizli-iki","active":true}`, http.StatusOK)
	if keyOf("or-1") != "sk-gizli-iki" {
		t.Fatalf("key %q", keyOf("or-1"))
	}
	// A key given for one address is not sent to another; the default spelled
	// out is the same address.
	kept := `"brand":"openrouter","auth":"api-key","secret_ref":"` + created.SecretRef + `","active":true`
	send(http.MethodPut, "/v1/accounts/or-1", `{`+kept+`,"base_url":"https://openrouter.ai/api/v1/chat/completions"}`, http.StatusOK)
	send(http.MethodPut, "/v1/accounts/or-1", `{`+kept+`,"base_url":"https://baska.example/v1"}`, http.StatusBadRequest)
	if a, _ := table.Resolve("or-1"); a.BaseURL != "https://openrouter.ai/api/v1" {
		t.Fatalf("base URL %q", a.BaseURL)
	}
	send(http.MethodPut, "/v1/accounts/or-1", `{`+kept+`,"base_url":"https://baska.example/v1","api_key":"sk-gizli-uc"}`, http.StatusOK)
	if keyOf("or-1") != "sk-gizli-uc" {
		t.Fatalf("key %q", keyOf("or-1"))
	}
	send(http.MethodGet, "/v1/accounts", "", http.StatusOK)
	send(http.MethodDelete, "/v1/accounts/or-1", "", http.StatusNoContent)
	if data, _ := os.ReadFile(other); string(data) != "baska-sir" || keyFiles(t, secrets) != 0 {
		t.Fatalf("after delete: other file %q, %d key files", data, keyFiles(t, secrets))
	}
	if strings.Contains(answers.String()+logs.String(), "gizli") {
		t.Fatalf("key in an answer or the log:\n%s\n%s", answers.String(), logs.String())
	}

	// A gateway that was given no directory refuses the key instead of losing it.
	h = NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), accounts.New(), testAccountAuthDeps(t), nil)
	send(http.MethodPost, "/v1/accounts", `{"id":"or-1","brand":"openrouter","auth":"api-key","api_key":"sk-gizli-bir"}`, http.StatusInternalServerError)
}

// keyFiles counts the files below dir's subdirectories: the kept keys.
func keyFiles(t *testing.T, dir string) (n int) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	return len(files)
}

// accountKeyFixture is a gateway with one secrets directory;
// no answer of it carries a key, a path or, refusing, a URL.
func accountKeyFixture(t *testing.T) (table *accounts.Table, secrets string, do func(method, path, body string) (int, string)) {
	t.Helper()
	table, secrets = accounts.New(), t.TempDir()
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), table, testAccountAuthDeps(t), nil, WithSecretsDir(secrets))
	return table, secrets, func(method, path, body string) (int, string) {
		t.Helper()
		rec := doRequest(t, h, method, path, body, nil)
		if text := rec.Body.String(); strings.Contains(text, "gizli") || strings.Contains(text, secrets) || rec.Code >= 400 && strings.Contains(text, "://") {
			t.Errorf("%s %s answers %s", method, path, text)
		}
		return rec.Code, rec.Body.String()
	}
}

// A kept key follows neither a brand nor an address the write names.
func TestAccountWriteDoesNotMoveTheKey(t *testing.T) {
	table, secrets, do := accountKeyFixture(t)
	if code, body := do(http.MethodPost, "/v1/accounts", `{"id":"or-1","brand":"openrouter","auth":"api-key","api_key":"sk-gizli","active":true}`); code != http.StatusCreated {
		t.Fatal(code, body)
	}
	before, _ := table.Resolve("or-1")
	kept := `"auth":"api-key","secret_ref":"` + before.SecretRef + `","active":true`
	for _, body := range []string{
		// Both on their own defaults: the same empty base_url, another server.
		`{"brand":"deepseek",` + kept + `}`,
		`{"brand":"deepseek",` + kept + `,"api_key":"sk-gizli-2"}`,
		`{"brand":"openai-compat",` + kept + `,"base_url":"https://openrouter.ai/api/v1"}`,
		`{"brand":"claude",` + kept + `}`,
		`{"brand":"openrouter",` + kept + `,"base_url":"https://baska.example/v1"}`,
		`{"brand":"openrouter","auth":"api-key","secret_ref":"skill-x-token.txt","active":true}`,
	} {
		code, text := do(http.MethodPut, "/v1/accounts/or-1", body)
		after, _ := table.Resolve("or-1")
		if key, err := after.LoadSecret(secrets); code != http.StatusBadRequest || after != before || err != nil || key != "sk-gizli" {
			t.Errorf("%s = %d %s; %+v %q %v", body, code, text, after, key, err)
		}
	}
	for _, url := range []string{"https://openrouter.ai/api/v1/", "https://openrouter.ai/api/v1/chat/completions", ""} {
		if code, text := do(http.MethodPut, "/v1/accounts/or-1", `{"brand":"openrouter",`+kept+`,"base_url":"`+url+`"}`); code != http.StatusOK {
			t.Errorf("%q = %d %s", url, code, text)
		}
	}
	// Without a key to keep the file name is not the caller's choice either.
	if code, _ := do(http.MethodPost, "/v1/accounts", `{"id":"oc","brand":"openai-compat","auth":"api-key","secret_ref":"skill-x-token.txt","base_url":"https://baska.example/v1"}`); code != http.StatusBadRequest {
		t.Error(code)
	}
}

func TestConcurrentAccountWritesKeepOneRequestsKeyAndURL(t *testing.T) {
	table, secrets, do := accountKeyFixture(t)
	if code, body := do(http.MethodPost, "/v1/accounts", `{"id":"oc","brand":"openai-compat","auth":"api-key","api_key":"sk-ilk","base_url":"https://ilk.example/v1"}`); code != http.StatusCreated {
		t.Fatal(code, body)
	}
	for range 10 {
		var wg sync.WaitGroup
		for n := range 8 {
			wg.Go(func() {
				body := fmt.Sprintf(`{"brand":"openai-compat","auth":"api-key","api_key":"sk-%d","base_url":"https://u%d.example/v1"}`, n, n)
				if code, text := do(http.MethodPut, "/v1/accounts/oc", body); code != http.StatusOK {
					t.Error(code, text)
				}
			})
		}
		wg.Wait()
		a, _ := table.Resolve("oc")
		if key, err := a.LoadSecret(secrets); err != nil || a.BaseURL != "https://u"+strings.TrimPrefix(key, "sk-")+".example/v1" {
			t.Fatalf("%s, %q, %v", a.BaseURL, key, err)
		}
	}
}

// A write the backend could not store is taken back by its name; the old key
// comes back without ever having left the gateway.
func TestAccountWriteIsTakenBack(t *testing.T) {
	table, secrets, do := accountKeyFixture(t)
	if code, body := do(http.MethodPost, "/v1/accounts", `{"id":"or-1","brand":"openrouter","auth":"api-key","api_key":"sk-gizli-bir","active":true,"change_id":"c1"}`); code != http.StatusCreated || strings.Contains(body, "c1") {
		t.Fatal(code, body)
	}
	before, _ := table.Resolve("or-1")
	if code, body := do(http.MethodPut, "/v1/accounts/or-1", `{"brand":"openrouter","auth":"api-key","api_key":"sk-gizli-iki","base_url":"https://baska.example/v1","change_id":"c2"}`); code != http.StatusOK {
		t.Fatal(code, body)
	}
	if code, _ := do(http.MethodPut, "/v1/accounts/or-1", `{"revert":"c1"}`); code != http.StatusNotFound {
		t.Fatal(code)
	}
	if code, body := do(http.MethodPut, "/v1/accounts/or-1", `{"revert":"c2"}`); code != http.StatusNoContent {
		t.Fatal(code, body)
	}
	after, _ := table.Resolve("or-1")
	if key, err := after.LoadSecret(secrets); after != before || err != nil || key != "sk-gizli-bir" {
		t.Fatalf("%+v %q %v", after, key, err)
	}

	if code, body := do(http.MethodPost, "/v1/accounts", `{"id":"or-2","brand":"openrouter","auth":"api-key","api_key":"sk-gizli-uc","change_id":"c3"}`); code != http.StatusCreated {
		t.Fatal(code, body)
	}
	if code, body := do(http.MethodPut, "/v1/accounts/or-2", `{"revert":"c3"}`); code != http.StatusNoContent {
		t.Fatal(code, body)
	}
	if _, ok := table.Resolve("or-2"); ok || keyFiles(t, secrets) != 1 {
		t.Fatalf("there %v, %d key files", ok, keyFiles(t, secrets))
	}
}

// Not after a roster: the account stays as that says.
func TestAccountWriteIsNotTakenBackAfterARoster(t *testing.T) {
	table, secrets, do := accountKeyFixture(t)
	for _, req := range [][2]string{
		{http.MethodPost, `{"id":"oc","brand":"openai-compat","auth":"api-key","api_key":"sk-gizli-bir","base_url":"https://ilk.example/v1","active":true}`},
		{http.MethodPut, `{"brand":"openai-compat","auth":"api-key","api_key":"sk-gizli-iki","base_url":"https://iki.example/v1","active":true,"change_id":"c1"}`},
	} {
		path := "/v1/accounts"
		if req[0] == http.MethodPut {
			path += "/oc"
		}
		if code, body := do(req[0], path, req[1]); code >= 300 {
			t.Fatal(code, body)
		}
	}
	roster, _ := table.Resolve("oc")
	roster.Model = "m"
	if err := table.ReplaceAll([]accounts.Account{roster}); err != nil {
		t.Fatal(err)
	}
	code, body := do(http.MethodPut, "/v1/accounts/oc", `{"revert":"c1"}`)
	if code != http.StatusNotFound || !strings.Contains(body, "geri alınamaz") {
		t.Fatal(code, body)
	}
	after, _ := table.Resolve("oc")
	if key, err := after.LoadSecret(secrets); after != roster || err != nil || key != "sk-gizli-iki" {
		t.Fatalf("%+v %q %v", after, key, err)
	}
}

// The fields the backend holds the answer to before it stores the account
// (accounts.service.ts, keptByGateway), as they are on the wire.
func TestAccountWriteAnswerHasWhatTheBackendChecks(t *testing.T) {
	_, _, do := accountKeyFixture(t)
	for _, tc := range []struct{ method, path, body, want string }{
		{http.MethodPost, "/v1/accounts", `{"id":"oc","brand":"openai-compat","command":"","auth":"api-key","local":false,"active":true,"api_key":"sk-gizli","base_url":"https://llm.example/v1/"}`,
			`{"id":"oc","brand":"openai-compat","command":"","active":true,"auth":"api-key","secret_ref":"` + accounts.SecretRefFor("oc") + `","base_url":"https://llm.example/v1"}`},
		{http.MethodPut, "/v1/accounts/oc", `{"brand":"openai-compat","command":"","auth":"api-key","local":false,"active":false,"secret_ref":"` + accounts.SecretRefFor("oc") + `","base_url":"https://llm.example/v1"}`,
			`{"id":"oc","brand":"openai-compat","command":"","active":false,"auth":"api-key","secret_ref":"` + accounts.SecretRefFor("oc") + `","base_url":"https://llm.example/v1"}`},
		{http.MethodPost, "/v1/accounts", `{"id":"lm","brand":"lmstudio","command":"","auth":"subscription-cli","local":true,"active":true,"secret_ref":null,"base_url":null}`,
			`{"id":"lm","brand":"lmstudio","command":"","active":true,"local":true,"auth":"subscription-cli"}`},
	} {
		if code, body := do(tc.method, tc.path, tc.body); code >= 300 || strings.TrimSpace(body) != tc.want {
			t.Errorf("%s %s = %d %s", tc.method, tc.path, code, body)
		}
	}
	if !regexp.MustCompile(`^gateway-key:[0-9a-f]{32}$`).MatchString(accounts.SecretRefFor("oc")) {
		t.Error(accounts.SecretRefFor("oc"))
	}
}

func TestAccountKeyFileInTheWay(t *testing.T) {
	table, secrets, do := accountKeyFixture(t)
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	add := `{"id":"or-1","brand":"openrouter","auth":"api-key","api_key":"sk-gizli"}`
	// The directory's name taken by a file of the user's.
	if err := os.WriteFile(filepath.Join(secrets, "gateway-keys"), []byte("elle"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, body := do(http.MethodPost, "/v1/accounts", add); code != http.StatusConflict {
		t.Fatal(code, body)
	}
	if _, ok := table.Resolve("or-1"); ok {
		t.Fatal("added without its key")
	}
	if data, _ := os.ReadFile(filepath.Join(secrets, "gateway-keys")); string(data) != "elle" {
		t.Fatalf("%q", data)
	}
	if strings.Contains(logs.String(), secrets) || strings.Contains(logs.String(), "gizli") {
		t.Fatal(logs.String())
	}
}

// The base URL rule is applied here and the answer is the stored form.
func TestAccountBaseURLIsStoredAsTheRoot(t *testing.T) {
	table := accounts.New()
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil, testRoomsDeps(t), testSkillsDeps(t), table, testAccountAuthDeps(t), nil)
	for i, tc := range []struct {
		url, want string
		code      int
	}{
		{"http://127.0.0.1:11434/v1", "http://127.0.0.1:11434/v1", http.StatusCreated},
		{"http://127.0.0.1:11434/v1/", "http://127.0.0.1:11434/v1", http.StatusCreated},
		{"http://127.0.0.1:11434/v1/chat/completions", "http://127.0.0.1:11434/v1", http.StatusCreated},
		{"", "base_url zorunlu", http.StatusBadRequest},
		{"/chat/completions", "base_url zorunlu", http.StatusBadRequest},
		{"127.0.0.1:11434/v1", "geçersiz", http.StatusBadRequest},
		{"ftp://127.0.0.1/v1", "geçersiz", http.StatusBadRequest},
	} {
		body, _ := json.Marshal(map[string]any{"id": "c" + string(rune('a'+i)), "brand": "openai-compat", "local": true, "base_url": tc.url, "active": true})
		rec := doRequest(t, h, http.MethodPost, "/v1/accounts", string(body), nil)
		if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%q = %d %s", tc.url, rec.Code, rec.Body.String())
		}
		if tc.code == http.StatusCreated && !strings.Contains(rec.Body.String(), `"base_url":"`+tc.want+`"`) {
			t.Errorf("%q stored as %s", tc.url, rec.Body.String())
		}
	}
	// Another brand's value is not touched.
	rec := doRequest(t, h, http.MethodPost, "/v1/accounts", `{"id":"o","brand":"ollama","command":"ollama","local":true,"base_url":"http://x/"}`, nil)
	if !strings.Contains(rec.Body.String(), `"base_url":"http://x/"`) {
		t.Errorf("ollama: %s", rec.Body.String())
	}
}
