package registry

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/harness"
)

// H3.6d: only the OpenAI compatible adapter takes an effort, and only for a
// preset with a place for it; every other adapter refuses one before it reads
// a credential. TakesEffort says the same from the account alone.
func TestEffortIsTakenWhereThePresetHasAPlace(t *testing.T) {
	r := Builtin()
	for _, tc := range []struct {
		brand string
		want  bool
	}{
		{"openrouter", true}, {"deepseek", true}, {"moonshot", true}, {"openai-compat", true},
		{"lmstudio", false}, {"ollama", false}, {"claude", false}, {"codex", false},
	} {
		account := accounts.Account{ID: "a", Brand: tc.brand, BaseURL: "http://127.0.0.1:1/v1", Local: true}
		if got := TakesEffort(account); got != tc.want {
			t.Errorf("TakesEffort(%s) = %v", tc.brand, got)
		}
		name, _ := AdapterForBrand(tc.brand)
		cfg := ConfigFor(account, t.TempDir(), t.TempDir())
		cfg.Secret = func() (string, error) { return "sk", nil }
		cfg.Auth = accounts.AuthAPIKey
		cfg.Effort = "high"
		_, err := r.Build(name, cfg)
		if (err == nil) != tc.want {
			t.Errorf("%s with an effort: %v", tc.brand, err)
		}
		if err != nil && strings.Contains(err.Error(), "high") {
			t.Errorf("%s: refusal quotes the effort: %v", tc.brand, err)
		}
	}
	const odd = `x"y`
	cfg := ConfigFor(accounts.Account{ID: "a", Brand: "deepseek", Local: true}, "", "")
	cfg.Secret, cfg.Auth, cfg.Effort = func() (string, error) { return "sk", nil }, accounts.AuthAPIKey, odd
	if _, err := r.Build("openai-chat", cfg); err == nil || strings.Contains(err.Error(), odd) {
		t.Errorf("odd effort: %v", err)
	}
}

// H4.2b: a background call's own effort reaches the wire, while a session's
// is still refused (above).
func TestSideEffortReachesTheOpenAIRequest(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		data, _ := io.ReadAll(req.Body)
		body = string(data)
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n")
	}))
	defer srv.Close()
	cfg := ConfigFor(accounts.Account{ID: "a", Brand: "codex", BaseURL: srv.URL}, "", "")
	cfg.Secret, cfg.Auth, cfg.SideEffort = func() (string, error) { return "sk", nil }, accounts.AuthAPIKey, "low"
	prov, err := Builtin().Build(OpenAIAdapter, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := prov.Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, `"reasoning":{"effort":"low"}`) || strings.Contains(body, `"tools"`) {
		t.Errorf("body = %s", body)
	}
}
