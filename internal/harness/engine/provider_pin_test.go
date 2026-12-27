package engine

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
)

// pinnedProvider is what buildProvider hands back, read without importing the
// adapter packages: the concrete type's name plus the unexported fields that
// carry the account's data (base URL and credential). Reading them by
// reflection keeps this test identical before and after the registry slice
// (H2.1b), which is the point: it was written and run against the old
// switch first, then left untouched while the switch moved.
type pinnedProvider struct {
	Type    string
	BaseURL string
	// Credential fields; empty where the adapter has none.
	Kind, Secret, AccessToken, AccountID string
}

func pinProvider(t *testing.T, p any) pinnedProvider {
	t.Helper()
	v := reflect.ValueOf(p)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		t.Fatalf("provider %T is not a non-nil pointer", p)
	}
	e := v.Elem()
	out := pinnedProvider{Type: fmt.Sprintf("%T", p), BaseURL: e.FieldByName("baseURL").String()}
	if cred := e.FieldByName("cred"); cred.IsValid() {
		if f := cred.FieldByName("Kind"); f.IsValid() {
			out.Kind = f.String()
		}
		if f := cred.FieldByName("Secret"); f.IsValid() {
			out.Secret = f.String()
		}
		if f := cred.FieldByName("AccessToken"); f.IsValid() {
			out.AccessToken = f.String()
		}
		if f := cred.FieldByName("AccountID"); f.IsValid() {
			out.AccountID = f.String()
		}
	}
	return out
}

// TestBuildProviderPinsTodaysBehavior fixes, for every brand and credential
// shape the native engine accepts today, which adapter comes back, with which
// base URL and credential, or which exact error. Paths inside error texts are
// replaced by <SECRETS> and <CONFIG> so the expectation is machine-free.
func TestBuildProviderPinsTodaysBehavior(t *testing.T) {
	const codexAuth = `{"auth_mode":"chatgpt","tokens":{"access_token":"tok-sub","account_id":"acct-9"}}`

	type tc struct {
		name    string
		account accounts.Account
		// secret, when set, is written to <SECRETS>/<account.SecretRef>.
		secret string
		// authJSON, when set, is written to <CONFIG>/<account.ID>/auth.json.
		authJSON string
		// noConfigBase leaves Deps.ConfigBaseDir empty.
		noConfigBase bool
		want         pinnedProvider
		wantErr      string
	}
	cases := []tc{
		{
			name:    "ollama yerel",
			account: accounts.Account{ID: "ol-1", Brand: "ollama", Local: true},
			want:    pinnedProvider{Type: "*ollama.Provider", BaseURL: "http://localhost:11434"},
		},
		{
			name:    "ollama base_url, sondaki / kırpılır",
			account: accounts.Account{ID: "ol-2", Brand: "ollama", Local: true, BaseURL: "http://gpu.lan:11434/"},
			want:    pinnedProvider{Type: "*ollama.Provider", BaseURL: "http://gpu.lan:11434"},
		},
		{
			name:    "OLLAMA büyük harf",
			account: accounts.Account{ID: "ol-3", Brand: "OLLAMA", Local: true},
			want:    pinnedProvider{Type: "*ollama.Provider", BaseURL: "http://localhost:11434"},
		},
		{
			name:    "ollama kimlik alanlarını yok sayar",
			account: accounts.Account{ID: "ol-4", Brand: "ollama", Auth: accounts.AuthAPIKey, SecretRef: "yok.txt"},
			want:    pinnedProvider{Type: "*ollama.Provider", BaseURL: "http://localhost:11434"},
		},
		{
			name:    "codex api-key",
			account: accounts.Account{ID: "cx-1", Brand: "codex", Auth: accounts.AuthAPIKey, SecretRef: "cx.txt"},
			secret:  "sk-openai\n",
			want:    pinnedProvider{Type: "*openai.Provider", BaseURL: "https://chatgpt.com/backend-api/codex", AccessToken: "sk-openai"},
		},
		{
			name:    "openai oauth-token + base_url",
			account: accounts.Account{ID: "oa-1", Brand: "openai", Auth: accounts.AuthOAuthToken, SecretRef: "oa.txt", BaseURL: "https://proxy.lan/v1/"},
			secret:  "tok-oauth",
			want:    pinnedProvider{Type: "*openai.Provider", BaseURL: "https://proxy.lan/v1", AccessToken: "tok-oauth"},
		},
		{
			name:    "Codex büyük harf",
			account: accounts.Account{ID: "cx-2", Brand: "Codex", Auth: accounts.AuthAPIKey, SecretRef: "cx.txt"},
			secret:  "sk-openai",
			want:    pinnedProvider{Type: "*openai.Provider", BaseURL: "https://chatgpt.com/backend-api/codex", AccessToken: "sk-openai"},
		},
		{
			name:    "codex api-key sır dosyası yok",
			account: accounts.Account{ID: "cx-3", Brand: "codex", Auth: accounts.AuthAPIKey, SecretRef: "yok.txt"},
			wantErr: "engine: accounts: cx-3: secret okunamadı (yok.txt): open <SECRETS>/yok.txt: no such file or directory",
		},
		{
			name:    "codex api-key secret_ref yok",
			account: accounts.Account{ID: "cx-4", Brand: "codex", Auth: accounts.AuthAPIKey},
			wantErr: "engine: accounts: cx-4: secret_ref tanımlı değil",
		},
		{
			name:     "codex abonelik auth.json'dan",
			account:  accounts.Account{ID: "cx-5", Brand: "codex", Local: true},
			authJSON: codexAuth,
			want:     pinnedProvider{Type: "*openai.Provider", BaseURL: "https://chatgpt.com/backend-api/codex", AccessToken: "tok-sub", AccountID: "acct-9"},
		},
		{
			name:    "codex abonelik config dizini yok",
			account: accounts.Account{ID: "cx-6", Brand: "codex"},
			wantErr: "engine: cx-6 hesabının codex config dizini çözümlenemedi - abonelik token'ı codex'in auth.json'ından okunuyor: " +
				"accounts: hesabın config dizini bu makinede yok: cx-6: türetilmiş dizin <CONFIG>/cx-6 yok, kayıtta config_path yok - bu hesapla bu makinede giriş yapılmamış olabilir",
		},
		{
			name:         "codex abonelik config tabanı yapılandırılmamış",
			account:      accounts.Account{ID: "cx-7", Brand: "codex"},
			noConfigBase: true,
			wantErr: "engine: cx-7 hesabının codex config dizini çözümlenemedi - abonelik token'ı codex'in auth.json'ından okunuyor: " +
				"accounts: config taban dizini yapılandırılmamış (-accounts-config-base-dir)",
		},
		{
			name:     "codex abonelik auth.json api-key modunda",
			account:  accounts.Account{ID: "cx-8", Brand: "codex"},
			authJSON: `{"auth_mode":"apikey","tokens":{"access_token":"x"}}`,
			wantErr:  `engine: openai: auth_mode "apikey" - bu adaptör ChatGPT aboneliği bekliyor`,
		},
		{
			name:    "claude api-key",
			account: accounts.Account{ID: "cl-1", Brand: "claude", Auth: accounts.AuthAPIKey, SecretRef: "cl.txt"},
			secret:  "sk-ant\n",
			want:    pinnedProvider{Type: "*anthropic.Provider", BaseURL: "https://api.anthropic.com", Kind: "api-key", Secret: "sk-ant"},
		},
		{
			name:    "anthropic oauth-token + base_url",
			account: accounts.Account{ID: "an-1", Brand: "anthropic", Auth: accounts.AuthOAuthToken, SecretRef: "an.txt", BaseURL: "https://gw.lan/"},
			secret:  "sk-ant-oat",
			want:    pinnedProvider{Type: "*anthropic.Provider", BaseURL: "https://gw.lan", Kind: "oauth-token", Secret: "sk-ant-oat"},
		},
		{
			name:    "Claude büyük harf",
			account: accounts.Account{ID: "cl-2", Brand: "Claude", Auth: accounts.AuthAPIKey, SecretRef: "cl.txt"},
			secret:  "sk-ant",
			want:    pinnedProvider{Type: "*anthropic.Provider", BaseURL: "https://api.anthropic.com", Kind: "api-key", Secret: "sk-ant"},
		},
		{
			// subscription-cli (auth boş) yerel hesap: oauth-token olmadığı için
			// x-api-key başlığıyla gider. Bugünkü davranış, değerlendirmesi değil.
			name:    "claude abonelik + local, sır var",
			account: accounts.Account{ID: "cl-3", Brand: "claude", Local: true, SecretRef: "cl.txt"},
			secret:  "sk-ant",
			want:    pinnedProvider{Type: "*anthropic.Provider", BaseURL: "https://api.anthropic.com", Kind: "api-key", Secret: "sk-ant"},
		},
		{
			name:    "claude secret_ref yok",
			account: accounts.Account{ID: "cl-4", Brand: "claude", Auth: accounts.AuthAPIKey},
			wantErr: "engine: accounts: cl-4: secret_ref tanımlı değil",
		},
		{
			name:    "claude sır dosyası yok",
			account: accounts.Account{ID: "cl-5", Brand: "claude", Auth: accounts.AuthOAuthToken, SecretRef: "yok.txt"},
			wantErr: "engine: accounts: cl-5: secret okunamadı (yok.txt): open <SECRETS>/yok.txt: no such file or directory",
		},
		{
			name:    "claude sır dosyası boş",
			account: accounts.Account{ID: "cl-6", Brand: "claude", Auth: accounts.AuthAPIKey, SecretRef: "bos.txt"},
			secret:  "  \n",
			wantErr: "engine: accounts: cl-6: secret dosyası boş (bos.txt)",
		},
		{
			name:    "bilinmeyen marka",
			account: accounts.Account{ID: "w-1", Brand: "weird", Auth: accounts.AuthAPIKey, SecretRef: "k.txt"},
			secret:  "x",
			wantErr: `engine: "weird" markası için native adaptör yok`,
		},
		{
			name:    "bilinmeyen marka, büyük/küçük harf korunur",
			account: accounts.Account{ID: "w-2", Brand: "Gemini"},
			wantErr: `engine: "Gemini" markası için native adaptör yok`,
		},
		{
			name:    "boş marka",
			account: accounts.Account{ID: "w-3"},
			wantErr: `engine: "" markası için native adaptör yok`,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			secrets, configBase := t.TempDir(), t.TempDir()
			d := &Deps{SecretsDir: secrets, ConfigBaseDir: configBase}
			if c.noConfigBase {
				d.ConfigBaseDir = ""
			}
			if c.secret != "" {
				if err := os.WriteFile(filepath.Join(secrets, c.account.SecretRef), []byte(c.secret), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.authJSON != "" {
				dir := filepath.Join(configBase, c.account.ID)
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(c.authJSON), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			p, err := d.buildProvider(c.account, "", "")
			if c.wantErr != "" {
				if err == nil {
					t.Fatalf("err = nil, provider %T; want %q", p, c.wantErr)
				}
				got := strings.ReplaceAll(err.Error(), secrets, "<SECRETS>")
				got = strings.ReplaceAll(got, configBase, "<CONFIG>")
				if got != c.wantErr {
					t.Fatalf("err metni değişti\n got: %s\nwant: %s", got, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("buildProvider: %v", err)
			}
			if got := pinProvider(t, p); got != c.want {
				t.Fatalf("provider değişti\n got: %+v\nwant: %+v", got, c.want)
			}
		})
	}
}

// Built carries the serving adapter's self-description.
func TestBuildReportsTheProviderInfo(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	built, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if built.Provider.Name != "ollama-chat" || !built.Provider.Capabilities.Tools || !built.Provider.Capabilities.Images {
		t.Fatalf("Provider = %+v", built.Provider)
	}
}

// The engine reaches adapters only through the registry (H2.1b). A direct
// import would bring back a second place that knows which adapters exist.
func TestEngineDoesNotImportAdapterPackages(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range parsed.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(path, "/internal/harness/provider/") && !strings.HasSuffix(path, "/provider/registry") {
				t.Errorf("%s imports %s; go through internal/harness/provider/registry", f, path)
			}
		}
	}
}
