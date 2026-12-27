package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"amadeus/internal/accounts"
	"amadeus/internal/modelcatalog"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The model list endpoint feeds the model picker and the effort list of CLI
// turns: its bytes do not depend on where the model facts are kept (H3.1a).
func TestModelsResponseBytesPerBrand(t *testing.T) {
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/api/tags":
			io.WriteString(w, `{"models":[{"name":"llava:7b"},{"name":"qwen3:8b"},{"name":"claude-local"},{"name":"broken"}]}`)
		case strings.Contains(string(body), "llava"):
			io.WriteString(w, `{"capabilities":["completion","vision"]}`)
		case strings.Contains(string(body), "broken"):
			w.WriteHeader(http.StatusInternalServerError)
		default:
			io.WriteString(w, `{"capabilities":["completion","tools"]}`)
		}
	}))
	defer ollama.Close()

	catalog := modelcatalog.New(modelcatalog.Dependencies{
		ResolveConfigDir: func(accounts.Account) (accounts.ConfigDir, error) { return accounts.ConfigDir{Path: "/x"}, nil },
		LookPath:         func(string) (string, error) { return "/fake/codex", nil },
		Exec: func(context.Context, string, []string, []string) ([]byte, error) {
			return []byte(`{"models":[
				{"slug":"gpt-6-luna","display_name":"GPT-6-Luna","visibility":"list","supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}],"default_reasoning_level":"low","input_modalities":["text","image"],"service_tiers":[{"id":"priority","description":"1.5x"}]},
				{"slug":"gpt-5.5","display_name":"GPT-5.5","visibility":"list","input_modalities":["text"]},
				{"slug":"gpt-5.4","display_name":"GPT-5.4","visibility":"list"},
				{"slug":"gpt-5.4-audio","display_name":"GPT-5.4-Audio","visibility":"list"},
				{"slug":"gpt-6-codex","display_name":"GPT-6-Codex","visibility":"list"},
				{"slug":"gizli","display_name":"G","visibility":"hide"}]}`), nil
		},
		ReadKeychain: func(context.Context, string) (string, error) { return "tok", nil },
		HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.HasPrefix(ollama.URL, "http://"+r.URL.Host) {
				return http.DefaultTransport.RoundTrip(r)
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: r, Body: io.NopCloser(strings.NewReader(
				`{"data":[{"id":"claude-opus-5-5","display_name":"Claude Opus 5.5"},{"id":"claude-3-haiku-20240307","display_name":"H"},{"id":"mystery-1","display_name":"M"}]}`))}, nil
		})},
	})
	table := accounts.New()
	addModelTestAccount(t, table, accounts.Account{ID: "claude-one", Brand: "claude", Command: "claude", Active: true})
	addModelTestAccount(t, table, accounts.Account{ID: "codex-one", Brand: "codex", Command: "codex", Active: true})
	addModelTestAccount(t, table, accounts.Account{ID: "ollama-one", Brand: "ollama", Command: "ollama", Local: true, Model: "qwen3:8b", BaseURL: ollama.URL, Active: true})
	handler := modelTestHandler(t, table, catalog)

	const efforts = `"reasoning_efforts":["low","medium","high","xhigh","max"],"default_reasoning_effort":"","fast_supported":true`
	for brand, want := range map[string]string{
		"claude": `{"models":[` +
			`{"id":"claude-opus-5-5","label":"Claude Opus 5.5",` + efforts + `,"image_input":true},` +
			`{"id":"claude-3-haiku-20240307","label":"H",` + efforts + `,"image_input":true},` +
			`{"id":"mystery-1","label":"M",` + efforts + `}],"account_id":"claude-one"}`,
		"codex": `{"models":[` +
			`{"id":"gpt-6-luna","label":"GPT-6-Luna","reasoning_efforts":["low","high"],"default_reasoning_effort":"low","fast_supported":true,"fast_description":"1.5x","image_input":true},` +
			`{"id":"gpt-5.5","label":"GPT-5.5","default_reasoning_effort":"","fast_supported":false,"image_input":false},` +
			`{"id":"gpt-5.4","label":"GPT-5.4","default_reasoning_effort":"","fast_supported":false,"image_input":true},` +
			`{"id":"gpt-5.4-audio","label":"GPT-5.4-Audio","default_reasoning_effort":"","fast_supported":false},` +
			`{"id":"gpt-6-codex","label":"GPT-6-Codex","default_reasoning_effort":"","fast_supported":false}],"account_id":"codex-one"}`,
		"ollama": `{"models":[` +
			`{"id":"llava:7b","label":"llava:7b","default_reasoning_effort":"","fast_supported":false,"image_input":true,"capabilities":["completion","vision"]},` +
			`{"id":"qwen3:8b","label":"qwen3:8b","default_reasoning_effort":"","fast_supported":false,"image_input":false,"capabilities":["completion","tools"]},` +
			`{"id":"claude-local","label":"claude-local","default_reasoning_effort":"","fast_supported":false,"image_input":false,"capabilities":["completion","tools"]},` +
			`{"id":"broken","label":"broken","default_reasoning_effort":"","fast_supported":false}],"account_id":"ollama-one"}`,
	} {
		// Twice: the second answer comes through the catalog's cache.
		for range 2 {
			rec := doRequest(t, handler, http.MethodGet, "/v1/models?brand="+brand, "", nil)
			if rec.Code != http.StatusOK || strings.TrimSuffix(rec.Body.String(), "\n") != want {
				t.Fatalf("%s = %d\n got %s\nwant %s", brand, rec.Code, rec.Body.String(), want)
			}
		}
	}
}
