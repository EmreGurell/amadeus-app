package accounts

import (
	"strings"
	"testing"
)

func TestPresetBrandValidation(t *testing.T) {
	key := func(brand, url string) Account {
		return Account{ID: "a", Brand: brand, Auth: AuthAPIKey, SecretRef: "k.txt", BaseURL: url}
	}
	for _, tc := range []struct {
		name string
		a    Account
		want string // "" = accepted
	}{
		{"openrouter key", key("openrouter", ""), ""},
		{"deepseek key", key("deepseek", ""), ""},
		{"moonshot key, own URL", key("moonshot", "https://api.moonshot.cn/v1"), ""},
		{"case", key("OpenRouter", ""), ""},
		{"lmstudio keyless", Account{ID: "a", Brand: "lmstudio", Local: true}, ""},
		{"lmstudio keyless, spelled out", Account{ID: "a", Brand: "lmstudio", Local: true, Auth: AuthSubscriptionCLI}, ""},
		{"lmstudio token", key("lmstudio", ""), ""},
		{"custom key", key("openai-compat", "https://llm.example/v1"), ""},
		{"custom keyless", Account{ID: "a", Brand: "openai-compat", Local: true, BaseURL: "http://127.0.0.1:11434/v1"}, ""},

		{"custom without URL", key("openai-compat", ""), "base_url zorunlu"},
		{"custom keyless without URL", Account{ID: "a", Brand: "openai-compat", Local: true}, "base_url zorunlu"},
		{"key without secret_ref", Account{ID: "a", Brand: "openrouter", Auth: AuthAPIKey}, "secret_ref"},
		{"secret_ref path", Account{ID: "a", Brand: "openrouter", Auth: AuthAPIKey, SecretRef: "../k"}, "secret_ref"},
		{"subscription", Account{ID: "a", Brand: "openrouter", Auth: AuthSubscriptionCLI, Command: "openrouter"}, "API anahtarıyla"},
		{"no auth", Account{ID: "a", Brand: "deepseek", Command: "deepseek"}, "API anahtarıyla"},
		{"oauth", Account{ID: "a", Brand: "moonshot", Auth: AuthOAuthToken, SecretRef: "k.txt"}, "API anahtarıyla"},
		{"keyless where a key is needed", Account{ID: "a", Brand: "openrouter", Local: true}, "API anahtarıyla"},
		{"lmstudio subscription", Account{ID: "a", Brand: "lmstudio", Command: "lms"}, "local: true"},
		{"scheme", key("openai-compat", "ftp://x/v1"), "geçersiz"},
		{"no scheme", key("openai-compat", "localhost:1234/v1"), "geçersiz"},
		{"key in the URL", key("openai-compat", "https://llm.example/v1?api_key=gizli-deger"), "geçersiz"},
		{"user in the URL", key("openai-compat", "https://u:gizli-deger@llm.example/v1"), "geçersiz"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := New().Add(tc.a)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				if !tc.a.SupportsNativeEngine() || tc.a.CanRunCLI() || !NativeOnlyBrand(tc.a.Brand) {
					t.Fatalf("native %v, CLI %v", tc.a.SupportsNativeEngine(), tc.a.CanRunCLI())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "gizli-deger") {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	for _, brand := range []string{"claude", "codex", "ollama", "openai", "anthropic", "gemini", ""} {
		if NativeOnlyBrand(brand) {
			t.Errorf("NativeOnlyBrand(%q)", brand)
		}
	}
}
