package registry

import (
	"context"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/harness/modelcaps"
	"amadeus/internal/harness/provider/anthropic"
	"amadeus/internal/harness/provider/ollama"
	"amadeus/internal/harness/provider/openai"
	"amadeus/internal/modelcatalog"
)

type nopCatalog struct{}

func (nopCatalog) ImageInput(context.Context, accounts.Account, string) *bool { return nil }

// The table's rows are scoped by the adapters' names, which it cannot import.
func TestModelTableAdapterNames(t *testing.T) {
	for row, adapter := range map[string]string{
		modelcaps.AnthropicMessages: anthropic.AdapterName,
		modelcaps.OpenAIResponses:   openai.AdapterName,
		modelcaps.OllamaChat:        ollama.AdapterName,
	} {
		if row != adapter {
			t.Errorf("modelcaps %q != adapter %q", row, adapter)
		}
	}
}

func TestCapabilitySourceFollowsTheEntry(t *testing.T) {
	r := Builtin()
	account := accounts.Account{ID: "a", BaseURL: "http://gpu.lan"}
	cfg := SourceConfig{Account: account, Catalog: nopCatalog{}}
	if got, ok := r.CapabilitySource(ollama.AdapterName, cfg).(modelcatalog.OllamaSource); !ok || got.BaseURL != account.BaseURL {
		t.Fatalf("ollama = %#v", r.CapabilitySource(ollama.AdapterName, cfg))
	}
	if got, ok := r.CapabilitySource(openai.AdapterName, cfg).(modelcatalog.CatalogSource); !ok || got.Account.ID != "a" {
		t.Errorf("openai = %#v", r.CapabilitySource(openai.AdapterName, cfg))
	}
	// No catalog: nothing to ask, not a source over a nil catalog.
	if got := r.CapabilitySource(openai.AdapterName, SourceConfig{Account: account}); got != nil {
		t.Errorf("openai without a catalog = %#v", got)
	}
	// The Claude model list states no image input of its own: the table
	// answers alone (H3.1d).
	if got := r.CapabilitySource(anthropic.AdapterName, cfg); got != nil {
		t.Errorf("anthropic = %#v, want none", got)
	}
	if got := r.CapabilitySource("gemini-generate", cfg); got != nil {
		t.Errorf("unregistered adapter = %#v", got)
	}
}

func TestRegisterSource(t *testing.T) {
	r := New()
	src := func(SourceConfig) modelcaps.Source { return modelcatalog.OllamaSource{} }
	if err := r.RegisterSource("x-chat", src); err == nil || !strings.Contains(err.Error(), "kayıtlı adaptör yok") {
		t.Fatalf("source for an unregistered adapter: %v", err)
	}
	if err := r.Register("x-chat", nopCtor); err != nil {
		t.Fatal(err)
	}
	if got := r.CapabilitySource("x-chat", SourceConfig{}); got != nil {
		t.Fatalf("adapter without a source = %#v", got)
	}
	if err := r.RegisterSource("x-chat", nil); err == nil {
		t.Fatal("nil source accepted")
	}
	if err := r.RegisterSource("x-chat", src); err != nil {
		t.Fatal(err)
	}
	if err := r.RegisterSource("x-chat", src); err == nil || !strings.Contains(err.Error(), "zaten kayıtlı") {
		t.Fatalf("duplicate: %v", err)
	}
	if r.CapabilitySource("x-chat", SourceConfig{}) == nil {
		t.Fatal("registered source not returned")
	}
}
