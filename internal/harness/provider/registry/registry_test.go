package registry

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/harness"
)

type nopProvider struct{}

func (nopProvider) Complete(context.Context, harness.ProviderRequest, func(harness.ProviderEvent)) (harness.ProviderResult, error) {
	return harness.ProviderResult{}, nil
}

func nopCtor(Config) (harness.Provider, error) { return nopProvider{}, nil }

func TestRegisterRejectsDuplicatesAndBlanks(t *testing.T) {
	r := New()
	if err := r.Register("x-chat", nopCtor); err != nil {
		t.Fatal(err)
	}
	if err := r.Register("x-chat", nopCtor); err == nil || !strings.Contains(err.Error(), "zaten kayıtlı") {
		t.Fatalf("duplicate: err = %v", err)
	}
	if err := r.Register(" ", nopCtor); err == nil {
		t.Fatal("blank name accepted")
	}
	if err := r.Register("y-chat", nil); err == nil {
		t.Fatal("nil constructor accepted")
	}
	if got := r.Names(); len(got) != 1 || got[0] != "x-chat" {
		t.Fatalf("Names = %v, a rejected registration must leave no trace", got)
	}
}

func TestBuildUnknownAdapter(t *testing.T) {
	_, err := Builtin().Build("gemini-generate", Config{})
	if err == nil || err.Error() != `registry: "gemini-generate" adında kayıtlı adaptör yok` {
		t.Fatalf("err = %v", err)
	}
}

func TestBuiltinRegistersEveryAdapterOnce(t *testing.T) {
	want := []string{"anthropic-messages", "ollama-chat", "openai-chat", "openai-responses"}
	if got := Builtin().Names(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("Names = %v, want %v", got, want)
	}
	// Each call is a fresh registry: registering into one cannot leak into
	// another caller's.
	a, b := Builtin(), Builtin()
	if err := a.Register("x-chat", nopCtor); err != nil {
		t.Fatal(err)
	}
	if b.Has("x-chat") {
		t.Fatal("Builtin registries share state")
	}
}

// The brand table is the only place a brand meets an adapter. Every entry
// has to land on a registered adapter, and that adapter has to describe
// itself under the same name it was registered with.
func TestEveryBrandMapsToARegisteredAdapter(t *testing.T) {
	want := map[string]string{
		"ollama": "ollama-chat",
		"codex":  "openai-responses", "openai": "openai-responses",
		"claude": "anthropic-messages", "anthropic": "anthropic-messages",
		"openrouter": "openai-chat", "deepseek": "openai-chat", "moonshot": "openai-chat",
		"lmstudio": "openai-chat", "openai-compat": "openai-chat",
	}
	got := BrandAdapters()
	if len(got) != len(want) {
		t.Fatalf("BrandAdapters = %v, want %v", got, want)
	}
	r := Builtin()
	secrets := t.TempDir()
	if err := os.WriteFile(filepath.Join(secrets, "k.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for brand, adapter := range want {
		if got[brand] != adapter {
			t.Errorf("%s -> %q, want %q", brand, got[brand], adapter)
		}
		if brand != strings.ToLower(brand) {
			t.Errorf("table key %q is not lower case; AdapterForBrand would never match it", brand)
		}
		if !r.Has(adapter) {
			t.Errorf("%s -> %q is not registered", brand, adapter)
			continue
		}
		acct := accounts.Account{ID: "a-" + brand, Brand: brand, Auth: accounts.AuthAPIKey, SecretRef: "k.txt", BaseURL: "http://127.0.0.1:1/v1"}
		p, err := r.Build(adapter, ConfigFor(acct, secrets, t.TempDir()))
		if err != nil {
			t.Errorf("Build(%s): %v", adapter, err)
			continue
		}
		if name := harness.Describe(p).Name; name != adapter {
			t.Errorf("Build(%s) describes itself as %q", adapter, name)
		}
	}
	// Mutating the copy does not touch the table.
	got["ollama"] = "x"
	if n, _ := AdapterForBrand("ollama"); n != "ollama-chat" {
		t.Fatal("BrandAdapters returned the table itself")
	}
}

func TestAdapterForBrandIsCaseInsensitive(t *testing.T) {
	for _, brand := range []string{"Claude", "ANTHROPIC", "Codex", "OpenAI", "Ollama"} {
		if _, ok := AdapterForBrand(brand); !ok {
			t.Errorf("AdapterForBrand(%q) not found", brand)
		}
	}
	for _, brand := range []string{"", "weird", "gemini", " claude"} {
		if n, ok := AdapterForBrand(brand); ok {
			t.Errorf("AdapterForBrand(%q) = %q, want none", brand, n)
		}
	}
}

// A constructor that needs no credential never asks for one, and one that
// does reports a missing resolver instead of panicking.
func TestCredentialResolutionIsLazy(t *testing.T) {
	cfg := Config{
		AccountID: "x",
		Secret:    func() (string, error) { t.Fatal("ollama read a secret"); return "", nil },
		CLIConfigDir: func() (accounts.ConfigDir, error) {
			t.Fatal("ollama resolved a config dir")
			return accounts.ConfigDir{}, nil
		},
	}
	if _, err := Builtin().Build("ollama-chat", cfg); err != nil {
		t.Fatal(err)
	}

	for _, adapter := range []string{"anthropic-messages", "openai-responses"} {
		_, err := Builtin().Build(adapter, Config{AccountID: "x", Auth: accounts.AuthAPIKey})
		if err == nil || !strings.Contains(err.Error(), "sır okuyucu yapılandırılmamış") {
			t.Errorf("%s with no secret resolver: err = %v", adapter, err)
		}
	}
	_, err := Builtin().Build("openai-responses", Config{AccountID: "x", Auth: accounts.AuthSubscriptionCLI})
	if err == nil || !strings.Contains(err.Error(), "config dizini çözücüsü yapılandırılmamış") {
		t.Errorf("subscription with no config-dir resolver: err = %v", err)
	}

	// A resolver's error is wrapped, not replaced.
	sentinel := errors.New("disk yok")
	_, err = Builtin().Build("anthropic-messages", Config{Secret: func() (string, error) { return "", sentinel }})
	if !errors.Is(err, sentinel) || !strings.HasPrefix(err.Error(), "engine: ") {
		t.Errorf("err = %v, want the resolver's error wrapped under engine:", err)
	}
}
