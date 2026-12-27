package modelcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
)

func TestParseCodexModelsFiltersHiddenAndKeepsCatalogOrder(t *testing.T) {
	data, err := os.ReadFile("testdata/codex_models.json")
	if err != nil {
		t.Fatal(err)
	}
	models, err := parseCodexModels(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].ID != "gpt-6-luna" || models[0].Label != "GPT-6-Luna" || models[1].ID != "gpt-6-codex" {
		t.Fatalf("models = %+v", models)
	}
	if !reflect.DeepEqual(models[0].ReasoningEfforts, []string{"low", "high"}) {
		t.Fatalf("reasoning efforts = %v", models[0].ReasoningEfforts)
	}
	if models[0].DefaultReasoningEffort != "low" {
		t.Fatalf("default reasoning effort = %q, want low", models[0].DefaultReasoningEffort)
	}
	if !models[0].FastSupported || models[0].FastDescription != "1.5x speed, increased usage" {
		t.Fatalf("fast support = %v (%q), want priority tier metadata", models[0].FastSupported, models[0].FastDescription)
	}
	if models[1].FastSupported {
		t.Fatal("model without priority tier unexpectedly supports fast mode")
	}
}

func TestParseCodexModelsAcceptsBareArray(t *testing.T) {
	data := []byte(`[{"slug":"gpt-6-luna","display_name":"GPT-6-Luna","visibility":"list"}]`)
	models, err := parseCodexModels(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].ID != "gpt-6-luna" {
		t.Fatalf("models = %+v", models)
	}
}

func TestParseCodexModelsReturnsBoundedParseError(t *testing.T) {
	largeOutput := strings.Repeat("unexpected output ", 4096)
	_, err := parseCodexModels([]byte(largeOutput))
	if err == nil || err.Error() != "codex model kataloğu ayrıştırılamadı" {
		t.Fatalf("error = %v, want a distinct catalog parse error", err)
	}
	if strings.Contains(err.Error(), largeOutput) {
		t.Fatal("parse error included raw command output")
	}
}

func TestParseClaudeModelsKeepsAPIOrder(t *testing.T) {
	data := []byte(`{"data":[{"id":"claude-opus-5-5","display_name":"Claude Opus 5.5"},{"id":"claude-fable-5-1","display_name":"Claude Fable 5.1"}]}`)
	models, err := parseClaudeModels(data)
	if err != nil {
		t.Fatal(err)
	}
	if got := []string{models[0].ID, models[1].ID}; !reflect.DeepEqual(got, []string{"claude-opus-5-5", "claude-fable-5-1"}) {
		t.Fatalf("model order = %v", got)
	}
	if !reflect.DeepEqual(models[0].ReasoningEfforts, []string{"low", "medium", "high", "xhigh", "max"}) {
		t.Fatalf("reasoning efforts = %v", models[0].ReasoningEfforts)
	}
	if models[0].DefaultReasoningEffort != "" {
		t.Fatalf("default reasoning effort = %q, want empty (CLI default)", models[0].DefaultReasoningEffort)
	}
	if !models[0].FastSupported {
		t.Fatal("Claude models should advertise fast support; the CLI reports account eligibility")
	}
	encoded, err := json.Marshal(models[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"default_reasoning_effort":""`) {
		t.Fatalf("model JSON omitted empty CLI default: %s", encoded)
	}
}

func TestListCachesSuccessfulResultsByAccountForTTL(t *testing.T) {
	now := time.Now()
	calls := 0
	catalog := New(Dependencies{
		ResolveConfigDir: func(accounts.Account) (accounts.ConfigDir, error) {
			return accounts.ConfigDir{}, nil
		},
		LookPath: func(string) (string, error) { return "/fake/codex", nil },
		Exec: func(context.Context, string, []string, []string) ([]byte, error) {
			calls++
			return []byte(`{"models":[{"slug":"gpt-6-luna","display_name":"GPT-6-Luna","visibility":"list"}]}`), nil
		},
		Now: func() time.Time { return now },
	})
	account := accounts.Account{ID: "codex-a", Brand: "codex", ConfigPath: "/accounts/codex-a"}
	for i := 0; i < 2; i++ {
		if _, err := catalog.List(context.Background(), account); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("command calls before expiry = %d, want 1", calls)
	}
	now = now.Add(CacheTTL)
	if _, err := catalog.List(context.Background(), account); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("command calls after expiry = %d, want 2", calls)
	}
}

func TestListDoesNotCacheErrors(t *testing.T) {
	calls := 0
	catalog := New(Dependencies{
		ResolveConfigDir: func(accounts.Account) (accounts.ConfigDir, error) {
			return accounts.ConfigDir{}, nil
		},
		LookPath: func(string) (string, error) { return "/fake/codex", nil },
		Exec: func(context.Context, string, []string, []string) ([]byte, error) {
			calls++
			return nil, errors.New("temporary failure")
		},
	})
	account := accounts.Account{ID: "codex-a", Brand: "codex"}
	for i := 0; i < 2; i++ {
		if _, err := catalog.List(context.Background(), account); err == nil {
			t.Fatal("expected command failure")
		}
	}
	if calls != 2 {
		t.Fatalf("command calls = %d, want 2", calls)
	}
}

func TestListCachesPerAccountID(t *testing.T) {
	calls := 0
	catalog := New(Dependencies{
		ResolveConfigDir: func(accounts.Account) (accounts.ConfigDir, error) {
			return accounts.ConfigDir{}, nil
		},
		LookPath: func(string) (string, error) { return "/fake/codex", nil },
		Exec: func(context.Context, string, []string, []string) ([]byte, error) {
			calls++
			return []byte(`[]`), nil
		},
	})
	for _, id := range []string{"codex-a", "codex-a", "codex-b"} {
		if _, err := catalog.List(context.Background(), accounts.Account{ID: id, Brand: "codex"}); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatalf("command calls for two accounts = %d, want 2", calls)
	}
}

func TestListCacheIncludesBrandWhenAccountBrandChanges(t *testing.T) {
	codexCalls := 0
	claudeCalls := 0
	catalog := New(Dependencies{
		ResolveConfigDir: func(account accounts.Account) (accounts.ConfigDir, error) {
			return accounts.ConfigDir{Path: "/machine/accounts/" + account.ID}, nil
		},
		LookPath: func(string) (string, error) { return "/fake/codex", nil },
		Exec: func(context.Context, string, []string, []string) ([]byte, error) {
			codexCalls++
			return []byte(`{"models":[{"slug":"gpt-codex","display_name":"GPT Codex","visibility":"list"}]}`), nil
		},
		HTTPClient: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			claudeCalls++
			return fakeResponse(request, http.StatusOK, `{"data":[{"id":"claude-sonnet","display_name":"Claude Sonnet"}]}`), nil
		})},
		ReadKeychain: func(context.Context, string) (string, error) { return "token", nil },
	})

	account := accounts.Account{ID: "shared-account", Brand: "codex"}
	for _, brand := range []string{"codex", "claude", "codex", "claude"} {
		account.Brand = brand
		models, err := catalog.List(context.Background(), account)
		if err != nil {
			t.Fatalf("List(%s): %v", brand, err)
		}
		wantID := "gpt-codex"
		if brand == "claude" {
			wantID = "claude-sonnet"
		}
		if len(models) != 1 || models[0].ID != wantID {
			t.Fatalf("List(%s) models = %+v, want model %q", brand, models, wantID)
		}
	}
	if codexCalls != 1 || claudeCalls != 1 {
		t.Fatalf("fetch calls = codex %d, claude %d; want one per brand", codexCalls, claudeCalls)
	}
}

func TestCodexEnvSetsAccountHomeWithoutForwardingOtherSecrets(t *testing.T) {
	t.Setenv("PATH", "/safe/bin")
	t.Setenv("CODEX_HOME", "/inherited/home")
	t.Setenv("AMADEUS_GATEWAY_TOKEN", "gateway-secret")
	env := strings.Join(codexEnv("/accounts/codex-a"), "\n")
	if !strings.Contains(env, "PATH=/safe/bin") || !strings.Contains(env, "CODEX_HOME=/accounts/codex-a") {
		t.Fatalf("required environment values missing: %s", env)
	}
	if strings.Contains(env, "CODEX_HOME=/inherited/home") || strings.Contains(env, "gateway-secret") {
		t.Fatalf("inherited secrets or config path leaked: %s", env)
	}
}

func TestCodexEnvInheritsEnvironmentWhenAccountHomeIsEmpty(t *testing.T) {
	t.Setenv("CODEX_HOME", "/inherited/home")
	if env := codexEnv(""); env != nil {
		t.Fatalf("environment without account config = %v, want nil to inherit the process environment", env)
	}
}

func TestListUsesResolvedConfigDirForCodexHomeAndClaudeKeychain(t *testing.T) {
	resolvedPaths := map[string]string{
		"codex-a":  "/machine/accounts/codex-a",
		"claude-a": "/machine/accounts/claude-a",
	}
	resolverCalls := make(map[string]int)
	var codexHome string
	var keychainService string
	catalog := New(Dependencies{
		ResolveConfigDir: func(account accounts.Account) (accounts.ConfigDir, error) {
			resolverCalls[account.ID]++
			return accounts.ConfigDir{Path: resolvedPaths[account.ID]}, nil
		},
		LookPath: func(string) (string, error) { return "/fake/codex", nil },
		Exec: func(_ context.Context, _ string, _ []string, env []string) ([]byte, error) {
			for _, entry := range env {
				if strings.HasPrefix(entry, "CODEX_HOME=") {
					codexHome = strings.TrimPrefix(entry, "CODEX_HOME=")
				}
			}
			return []byte(`[]`), nil
		},
		HTTPClient: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			return fakeResponse(request, http.StatusOK, `{"data":[]}`), nil
		})},
		ReadKeychain: func(_ context.Context, service string) (string, error) {
			keychainService = service
			return "token", nil
		},
	})

	for _, account := range []accounts.Account{
		{ID: "codex-a", Brand: "codex", ConfigPath: "/roster/codex-a"},
		{ID: "claude-a", Brand: "claude", ConfigPath: "/roster/claude-a"},
	} {
		if _, err := catalog.List(context.Background(), account); err != nil {
			t.Fatal(err)
		}
	}
	if codexHome != resolvedPaths["codex-a"] {
		t.Fatalf("CODEX_HOME = %q, want resolved path %q", codexHome, resolvedPaths["codex-a"])
	}
	if want := ClaudeKeychainService(resolvedPaths["claude-a"]); keychainService != want {
		t.Fatalf("Claude keychain service = %q, want %q", keychainService, want)
	}
	if resolverCalls["codex-a"] != 1 || resolverCalls["claude-a"] != 1 {
		t.Fatalf("resolver calls = %v, want one call per account", resolverCalls)
	}
}

func TestListKeepsInheritedEnvironmentAndUnhashedKeychainWithEmptyResolvedDir(t *testing.T) {
	t.Setenv("CODEX_HOME", "/inherited/home")
	var codexEnv []string
	var service string
	catalog := New(Dependencies{
		ResolveConfigDir: func(accounts.Account) (accounts.ConfigDir, error) {
			return accounts.ConfigDir{}, nil
		},
		LookPath: func(string) (string, error) { return "/fake/codex", nil },
		Exec: func(_ context.Context, _ string, _ []string, env []string) ([]byte, error) {
			codexEnv = env
			return []byte(`[]`), nil
		},
		HTTPClient: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			return fakeResponse(request, http.StatusOK, `{"data":[]}`), nil
		})},
		ReadKeychain: func(_ context.Context, key string) (string, error) {
			service = key
			return "token", nil
		},
	})
	for _, account := range []accounts.Account{
		{ID: "codex-a", Brand: "codex", ConfigPath: "/roster/codex-a"},
		{ID: "claude-a", Brand: "claude", ConfigPath: "/roster/claude-a"},
	} {
		if _, err := catalog.List(context.Background(), account); err != nil {
			t.Fatal(err)
		}
	}
	if codexEnv != nil {
		t.Fatalf("codex environment = %v, want nil to inherit CODEX_HOME=%q", codexEnv, os.Getenv("CODEX_HOME"))
	}
	if service != keychainService {
		t.Fatalf("Claude keychain service = %q, want unhashed %q", service, keychainService)
	}
}

func TestListReturnsConfigDirResolutionErrorWithoutUsingInheritedCredentials(t *testing.T) {
	t.Setenv("CODEX_HOME", "/inherited/home")
	wantErr := errors.New("config directory resolution failed")
	var codexCalls, keychainCalls int
	catalog := New(Dependencies{
		ResolveConfigDir: func(accounts.Account) (accounts.ConfigDir, error) {
			return accounts.ConfigDir{}, wantErr
		},
		LookPath: func(string) (string, error) { return "/fake/codex", nil },
		Exec: func(context.Context, string, []string, []string) ([]byte, error) {
			codexCalls++
			return []byte(`[]`), nil
		},
		HTTPClient: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			return fakeResponse(request, http.StatusOK, `{"data":[]}`), nil
		})},
		ReadKeychain: func(context.Context, string) (string, error) {
			keychainCalls++
			return "token", nil
		},
	})

	for _, account := range []accounts.Account{
		{ID: "codex-a", Brand: "codex"},
		{ID: "claude-a", Brand: "claude"},
	} {
		if _, err := catalog.List(context.Background(), account); err != wantErr {
			t.Errorf("List(%s) error = %v, want original resolver error %v", account.Brand, err, wantErr)
		}
	}
	if codexCalls != 0 || keychainCalls != 0 {
		t.Fatalf("credential consumers called: codex=%d keychain=%d, want neither", codexCalls, keychainCalls)
	}
}

func TestClaudeTimeoutCoversKeychainAndHTTPRequest(t *testing.T) {
	var keychainDeadline time.Time
	catalog := New(Dependencies{
		AnthropicURL: "https://anthropic.test",
		ResolveConfigDir: func(accounts.Account) (accounts.ConfigDir, error) {
			return accounts.ConfigDir{}, nil
		},
		HTTPClient: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			requestDeadline, ok := request.Context().Deadline()
			if !ok {
				t.Error("HTTP request has no timeout deadline")
			} else if !requestDeadline.Equal(keychainDeadline) {
				t.Errorf("HTTP deadline = %v, keychain deadline = %v", requestDeadline, keychainDeadline)
			}
			return fakeResponse(request, http.StatusOK, `{"data":[]}`), nil
		})},
		ReadKeychain: func(ctx context.Context, _ string) (string, error) {
			var ok bool
			keychainDeadline, ok = ctx.Deadline()
			if !ok {
				t.Error("keychain read has no timeout deadline")
			} else if remaining := time.Until(keychainDeadline); remaining <= 0 || remaining > claudeTimeout {
				t.Errorf("keychain timeout remaining = %v, want (0, %v]", remaining, claudeTimeout)
			}
			return "token", nil
		},
	})
	if _, err := catalog.List(context.Background(), accounts.Account{ID: "claude-a", Brand: "claude"}); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeErrorBodyAndTokenNeverAppearInError(t *testing.T) {
	token := "catalog-test-secret"
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://anthropic.test/v1/models" {
			t.Errorf("URL = %q", r.URL.String())
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			t.Errorf("authorization = %q", got)
		}
		if r.Header.Get("anthropic-version") != "2023-06-01" || r.Header.Get("anthropic-beta") != "oauth-2025-04-20" {
			t.Errorf("unexpected Anthropic headers: %v", r.Header)
		}
		return fakeResponse(r, http.StatusBadGateway, "provider echoed "+token), nil
	})}
	catalog := New(Dependencies{
		AnthropicURL: "https://anthropic.test",
		ResolveConfigDir: func(accounts.Account) (accounts.ConfigDir, error) {
			return accounts.ConfigDir{}, nil
		},
		HTTPClient:   client,
		ReadKeychain: func(context.Context, string) (string, error) { return token, nil },
	})
	_, err := catalog.List(context.Background(), accounts.Account{ID: "claude-a", Brand: "claude", ConfigPath: "/accounts/claude-a"})
	if err == nil || strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "provider echoed") {
		t.Fatalf("unsafe error = %v", err)
	}
}

func TestClaudeUnauthorizedRequiresLogin(t *testing.T) {
	catalog := New(Dependencies{
		AnthropicURL: "https://anthropic.test",
		ResolveConfigDir: func(accounts.Account) (accounts.ConfigDir, error) {
			return accounts.ConfigDir{}, nil
		},
		HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return fakeResponse(r, http.StatusUnauthorized, ""), nil
		})},
		ReadKeychain: func(context.Context, string) (string, error) { return "token", nil },
	})
	_, err := catalog.List(context.Background(), accounts.Account{ID: "claude-a", Brand: "claude"})
	if !errors.Is(err, ErrClaudeLoginRequired) {
		t.Fatalf("error = %v, want login required", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func fakeResponse(request *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status, Body: io.NopCloser(strings.NewReader(body)),
		Header: make(http.Header), Request: request,
	}
}

func TestInvalidateBrandDropsOnlyThatBrandsCache(t *testing.T) {
	codexCalls := 0
	catalog := New(Dependencies{
		ResolveConfigDir: func(accounts.Account) (accounts.ConfigDir, error) {
			return accounts.ConfigDir{}, nil
		},
		LookPath: func(string) (string, error) { return "/fake/codex", nil },
		Exec: func(context.Context, string, []string, []string) ([]byte, error) {
			codexCalls++
			return []byte(`{"models":[{"slug":"gpt-6-luna","display_name":"GPT-6-Luna","visibility":"list"}]}`), nil
		},
	})
	codexA := accounts.Account{ID: "codex-a", Brand: "codex"}
	codexB := accounts.Account{ID: "codex-b", Brand: "codex"}
	for _, account := range []accounts.Account{codexA, codexB} {
		if _, err := catalog.List(context.Background(), account); err != nil {
			t.Fatal(err)
		}
	}
	// A cached entry of another brand must survive.
	catalog.store(cacheKey{brand: "claude", accountID: "claude-a"}, []Model{{ID: "claude-x"}})
	catalog.InvalidateBrand("codex")
	if _, ok := catalog.cached(cacheKey{brand: "claude", accountID: "claude-a"}); !ok {
		t.Fatal("claude cache was dropped by a codex invalidation")
	}
	for _, account := range []accounts.Account{codexA, codexB} {
		if _, err := catalog.List(context.Background(), account); err != nil {
			t.Fatal(err)
		}
	}
	if codexCalls != 4 {
		t.Fatalf("codex command calls = %d, want 4 (both accounts refetched)", codexCalls)
	}
}
