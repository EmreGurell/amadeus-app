package registry

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/harness"
	"amadeus/internal/harness/modelcaps"
	"amadeus/internal/harness/provider/openaicompat"
	"amadeus/internal/harness/provider/openaicompat/preset"
	"amadeus/internal/modelcatalog"
)

// fakeChat serves both endpoints and notes what each was asked with.
func fakeChat(t *testing.T) (*httptest.Server, map[string]string) {
	t.Helper()
	auth := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth[r.URL.Path] = r.Header.Get("Authorization")
		if strings.HasSuffix(r.URL.Path, "/models") {
			json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": "m", "context_length": 4096}}})
			return
		}
		w.Write([]byte(`data: {"choices":[{"delta":{"content":"tamam"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"))
	}))
	t.Cleanup(srv.Close)
	return srv, auth
}

func secretsWith(t *testing.T, key string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "k.txt"), []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Every preset brand reaches the one adapter, at the account's own base_url,
// with the account's key or (where allowed) with none.
func TestEveryPresetBuildsTheAdapter(t *testing.T) {
	r := Builtin()
	for _, p := range preset.All() {
		for _, brand := range []string{p.Name, strings.ToUpper(p.Name)} {
			srv, auth := fakeChat(t)
			name, ok := AdapterForBrand(brand)
			if !ok || name != openaicompat.AdapterName {
				t.Fatalf("%s -> %q, %v", brand, name, ok)
			}
			a := accounts.Account{ID: "a", Brand: brand, Auth: accounts.AuthAPIKey, SecretRef: "k.txt", BaseURL: srv.URL + "/v1/"}
			secrets := secretsWith(t, "anahtar-"+p.Name)
			prov, err := r.Build(name, ConfigFor(a, secrets, t.TempDir()))
			if err != nil {
				t.Fatal(err)
			}
			if harness.Describe(prov).Name != name {
				t.Errorf("describes itself as %q", harness.Describe(prov).Name)
			}
			if _, err := prov.Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil); err != nil {
				t.Fatal(err)
			}
			src := r.CapabilitySource(name, SourceConfig{Account: a, SecretsDir: secrets})
			caps, err := src.Capabilities(context.Background(), "m")
			if err != nil || caps.ContextWindow != 4096 || src.Provides()&modelcaps.FieldContextWindow == 0 {
				t.Fatalf("%s source = %+v, %v", brand, caps, err)
			}
			for _, path := range []string{"/v1/chat/completions", "/v1/models"} {
				if auth[path] != "Bearer anahtar-"+p.Name {
					t.Errorf("%s %s Authorization = %q", brand, path, auth[path])
				}
			}
		}
	}
}

func TestPresetKeyAndURLRules(t *testing.T) {
	r := Builtin()
	srv, auth := fakeChat(t)
	for _, p := range preset.All() {
		keyless := accounts.Account{ID: "a-" + p.Name, Brand: p.Name, Local: true, BaseURL: srv.URL}
		prov, err := r.Build(openaicompat.AdapterName, ConfigFor(keyless, t.TempDir(), t.TempDir()))
		if p.KeyRequired {
			if err == nil || !strings.Contains(err.Error(), "API anahtarı ister") {
				t.Errorf("%s without a key: %v", p.Name, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", p.Name, err)
		}
		delete(auth, "/chat/completions")
		if _, err := prov.Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil); err != nil || auth["/chat/completions"] != "" {
			t.Errorf("%s keyless: %v, sent %q", p.Name, err, auth["/chat/completions"])
		}
		// The keyless account has no secret to read for its model list either.
		src := r.CapabilitySource(openaicompat.AdapterName, SourceConfig{Account: keyless})
		if _, err := src.Capabilities(context.Background(), "m"); err != nil || auth["/models"] != "" {
			t.Errorf("%s keyless list: %v, sent %q", p.Name, err, auth["/models"])
		}
	}

	noURL := accounts.Account{ID: "c", Brand: "openai-compat", Local: true}
	if _, err := r.Build(openaicompat.AdapterName, ConfigFor(noURL, "", "")); err == nil || !strings.Contains(err.Error(), "base_url zorunlu") {
		t.Errorf("custom without a URL: %v", err)
	}
	if src := r.CapabilitySource(openaicompat.AdapterName, SourceConfig{Account: noURL}); src != nil {
		t.Errorf("source without a URL = %#v", src)
	}
	// The preset's own URL where the account has none.
	src := r.CapabilitySource(openaicompat.AdapterName, SourceConfig{Account: accounts.Account{ID: "o", Brand: "openrouter"}})
	if got := src.(modelcatalog.ChatModelsSource).List.BaseURL; got != "https://openrouter.ai/api/v1" {
		t.Errorf("openrouter list at %q", got)
	}
	// A missing secret is the same message the other adapters give.
	noKey := accounts.Account{ID: "k", Brand: "deepseek", Auth: accounts.AuthAPIKey}
	if _, err := r.Build(openaicompat.AdapterName, ConfigFor(noKey, t.TempDir(), "")); err == nil || err.Error() != "engine: accounts: k: secret_ref tanımlı değil" {
		t.Errorf("err = %v", err)
	}
	// Not reachable by a brand without a preset.
	if _, err := r.Build(openaicompat.AdapterName, Config{AccountID: "x"}); err == nil {
		t.Error("built without a preset")
	}
}
