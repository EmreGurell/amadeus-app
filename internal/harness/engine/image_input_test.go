package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/provider/registry"
)

// H2.9a-2: where Build's "does this model take images" answer comes from.
func TestImageInputSources(t *testing.T) {
	var shows atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		shows.Add(1)
		if r.URL.Path != "/api/show" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Write([]byte(`{"capabilities":["completion","vision"]}`))
	}))
	defer srv.Close()
	ollama := accounts.Account{ID: "o", Brand: "ollama", BaseURL: srv.URL}
	yes, no := true, false
	d := &Deps{}
	const (
		Y = harness.ImageInputYes
		N = harness.ImageInputNo
		U = harness.ImageInputUnknown
	)

	for _, tc := range []struct {
		name    string
		req     Request
		account accounts.Account
		adapter string
		model   string
		want    harness.ImageInputSupport
	}{
		{"claude by family", Request{}, accounts.Account{Brand: "claude"}, "anthropic-messages", "claude-opus-5-5", Y},
		{"gpt-5 by family", Request{}, accounts.Account{Brand: "codex"}, "openai-responses", "gpt-5.5", Y},
		{"gpt-4.1 by family", Request{}, accounts.Account{Brand: "openai"}, "openai-responses", "gpt-4.1", Y},
		{"gpt-4o-mini by family", Request{}, accounts.Account{Brand: "openai"}, "openai-responses", "gpt-4o-mini", Y},
		{"unknown model is unknown", Request{}, accounts.Account{Brand: "codex"}, "openai-responses", "gpt-6-luna", U},
		{"ollama asks the server", Request{}, ollama, registry.OllamaAdapter, "llava-test", Y},
		{"override off beats the table", Request{ImageInput: &no}, accounts.Account{Brand: "claude"}, "anthropic-messages", "claude-opus-5-5", N},
		{"override on beats unknown", Request{ImageInput: &yes}, accounts.Account{Brand: "codex"}, "openai-responses", "gpt-6-luna", Y},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := d.imageInput(tc.req, tc.account, tc.adapter, tc.model); got != tc.want {
				t.Fatalf("imageInput = %v, want %v", got, tc.want)
			}
		})
	}
	if shows.Load() != 1 {
		t.Fatalf("/api/show asked %d times, want 1", shows.Load())
	}
	// An Ollama server that does not answer: unknown, so not seeing.
	down := accounts.Account{ID: "d", Brand: "ollama", BaseURL: "http://127.0.0.1:1"}
	if got := d.imageInput(Request{}, down, registry.OllamaAdapter, "llava-test"); got != U {
		t.Fatalf("unreachable Ollama = %v, want unknown", got)
	}
}

// fakeCatalog answers ImageInput from a map (nil: unknown).
type fakeCatalog map[string]*bool

func (f fakeCatalog) ImageInput(_ context.Context, _ accounts.Account, model string) *bool {
	return f[model]
}

// The provider's own model list overrides the name table both ways; a model
// it does not know falls back to the table.
func TestImageInputCatalogOverride(t *testing.T) {
	yes, no := true, false
	d := &Deps{ModelCatalog: fakeCatalog{"gpt-6-luna": &yes, "gpt-5.5": &no}}
	codex := accounts.Account{Brand: "codex"}
	for model, want := range map[string]harness.ImageInputSupport{
		"gpt-6-luna":  harness.ImageInputYes,
		"gpt-5.5":     harness.ImageInputNo,
		"gpt-5.4":     harness.ImageInputYes,
		"gpt-6-codex": harness.ImageInputUnknown,
	} {
		if got := d.imageInput(Request{}, codex, "openai-responses", model); got != want {
			t.Errorf("%s = %v, want %v", model, got, want)
		}
	}
}

// A turn that never meets an image never asks (no /api/show per Build).
func TestBuildDoesNotAskForImageInputUpFront(t *testing.T) {
	d := testDeps(t, []accounts.Account{ollamaAccount("ollama-1")}, []agents.Agent{nativeAgent("hera", "ollama")})
	var asked atomic.Int32
	d.ImageInput = func(accounts.Account, string, string) harness.ImageInputSupport {
		asked.Add(1)
		return harness.ImageInputYes
	}
	if _, err := d.Build(Request{SessionID: "s1", AgentID: "hera", WorkDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if asked.Load() != 0 {
		t.Fatalf("Build asked %d times", asked.Load())
	}
}
