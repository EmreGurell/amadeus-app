package sourcesummary

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/modelcatalog"
)

type fakeCatalog struct {
	models map[string][]modelcatalog.Model
	err    error
	calls  int
}

func (f *fakeCatalog) List(_ context.Context, account accounts.Account) ([]modelcatalog.Model, error) {
	f.calls++
	return f.models[account.ID], f.err
}

type fakeSettings struct{ configured *agents.SourceSummaryModel }

func (f *fakeSettings) LoadSummaryModel() (*agents.SourceSummaryModel, error) {
	return f.configured, nil
}
func (f *fakeSettings) SaveSummaryModel(setting *agents.SourceSummaryModel) error {
	f.configured = setting
	return nil
}

func testSelector(t *testing.T) (*Selector, *fakeCatalog, *fakeSettings) {
	t.Helper()
	pool := accounts.New()
	for _, account := range []accounts.Account{
		{ID: "local", Brand: "ollama", Command: "ollama", Active: true, Local: true},
		{ID: "cloud", Brand: "claude", Command: "claude", Active: true},
		{ID: "codex", Brand: "codex", Command: "codex", Active: true},
		{ID: "inactive", Brand: "claude", Command: "claude"},
	} {
		if err := pool.Add(account); err != nil {
			t.Fatal(err)
		}
	}
	catalog := &fakeCatalog{models: map[string][]modelcatalog.Model{
		"local": {{ID: "bge-large"}, {ID: "all-embed:latest"}, {ID: "nomic-text"}, {ID: "qwen:8b"}, {ID: "next-chat"}},
		"cloud": {{ID: "claude-sonnet-5-5"}, {ID: "claude-haiku-4-5"}, {ID: "claude-3-5-haiku"}, {ID: "claude-haiku-5-5"}},
		"codex": {{ID: "gpt-test"}},
	}}
	settings := &fakeSettings{}
	return &Selector{Accounts: pool, Catalog: catalog, Store: settings}, catalog, settings
}

func TestModelSelectionPriorityAndLiveChanges(t *testing.T) {
	selector, catalog, settings := testSelector(t)
	settings.configured = &agents.SourceSummaryModel{AccountID: "cloud", Model: "claude-sonnet-5-5"}
	assertSelection(t, selector, "configured", "cloud", "claude-sonnet-5-5")
	settings.configured = nil
	assertSelection(t, selector, "ollama", "local", "qwen:8b")
	catalog.models["local"] = []modelcatalog.Model{{ID: "BGE-large"}, {ID: "NOMIC-text"}, {ID: "my-EMBED"}}
	assertSelection(t, selector, "claude", "cloud", "claude-haiku-5-5")
	catalog.models["cloud"] = []modelcatalog.Model{{ID: "claude-haiku-4-5"}, {ID: "claude-3-haiku-20240307"}, {ID: "claude-3-5-haiku"}}
	assertSelection(t, selector, "claude", "cloud", "claude-3-haiku-20240307")
	cloud, _ := selector.Accounts.Resolve("cloud")
	cloud.Active = false
	if err := selector.Accounts.Update("cloud", cloud); err != nil {
		t.Fatal(err)
	}
	assertSelection(t, selector, "none", "", "")
}

func TestModelSettingValidationAndClearing(t *testing.T) {
	selector, catalog, settings := testSelector(t)
	ctx := context.Background()
	for _, tc := range []struct {
		setting agents.SourceSummaryModel
		want    error
	}{
		{agents.SourceSummaryModel{AccountID: "missing", Model: "chat"}, ErrInvalidAccount},
		{agents.SourceSummaryModel{AccountID: "inactive", Model: "chat"}, ErrInvalidAccount},
		{agents.SourceSummaryModel{AccountID: "local", Model: "missing"}, ErrInvalidModel},
		{agents.SourceSummaryModel{AccountID: "local", Model: "bge-large"}, ErrInvalidModel},
		{agents.SourceSummaryModel{AccountID: "codex", Model: "gpt-test"}, ErrUnsafeAccount},
		{agents.SourceSummaryModel{AccountID: "local"}, ErrIncompleteSetting},
	} {
		if err := selector.Configure(ctx, tc.setting); !errors.Is(err, tc.want) {
			t.Fatalf("Configure error = %v, want %v", err, tc.want)
		}
	}
	if err := selector.Configure(ctx, agents.SourceSummaryModel{AccountID: "local", Model: "qwen:8b"}); err != nil {
		t.Fatal(err)
	}
	if settings.configured == nil {
		t.Fatal("setting was not persisted")
	}
	if err := selector.Configure(ctx, agents.SourceSummaryModel{}); err != nil || settings.configured != nil {
		t.Fatalf("clear = %v, configured=%v", err, settings.configured)
	}
	catalog.err = errors.New("private catalog diagnostic")
	if err := selector.Configure(ctx, agents.SourceSummaryModel{AccountID: "local", Model: "qwen:8b"}); !errors.Is(err, ErrCatalogUnavailable) {
		t.Fatalf("catalog error = %v", err)
	}
}

func TestConfiguredMissingModelFallsBackButTransientCatalogFailureWaits(t *testing.T) {
	selector, catalog, settings := testSelector(t)
	settings.configured = &agents.SourceSummaryModel{AccountID: "cloud", Model: "gone-model"}
	assertSelection(t, selector, "ollama", "local", "qwen:8b")
	catalog.err = errors.New("unavailable")
	selection, err := selector.Resolve(context.Background())
	if err != nil || selection.Configured != settings.configured || selection.Effective.Source != "unavailable" {
		t.Fatalf("transient selection = %+v, %v", selection, err)
	}
	encoded, err := json.Marshal(selection.Effective)
	if err != nil || string(encoded) != `{"source":"unavailable","error":"Model kataloğuna ulaşılamıyor"}` {
		t.Fatalf("unavailable shape = %s, %v", encoded, err)
	}
	calls := catalog.calls
	if err := selector.Configure(context.Background(), agents.SourceSummaryModel{}); err != nil || settings.configured != nil || catalog.calls != calls {
		t.Fatal("clearing summary setting required a catalog")
	}
}

func assertSelection(t *testing.T, selector *Selector, source, account, model string) {
	t.Helper()
	selection, err := selector.Resolve(context.Background())
	if err != nil || selection.Effective.Source != source || selection.Effective.AccountID != account || selection.Effective.Model != model {
		t.Fatalf("selection = %+v, %v; want %s/%s/%s", selection, err, source, account, model)
	}
}

func TestSourceSummaryAutomaticCatalogFailureIsUnavailable(t *testing.T) {
	selector, catalog, _ := testSelector(t)
	catalog.err = errors.New("private catalog diagnostic")
	selection, err := selector.Resolve(context.Background())
	if err != nil || selection.Configured != nil || selection.Effective.Source != "unavailable" || selection.Effective.Error != "Model kataloğuna ulaşılamıyor" {
		t.Fatalf("automatic unavailable = %+v, %v", selection, err)
	}
}

func TestModelCapabilitiesOverrideNameHeuristicsForAutomaticAndConfiguredSelection(t *testing.T) {
	selector, catalog, settings := testSelector(t)
	var models []modelcatalog.Model
	if err := json.Unmarshal([]byte(`[
        {"id":"vector-only","capabilities":["embedding"]},
        {"id":"all-minilm:latest","capabilities":["embedding"]},
        {"id":"qwen:empty","capabilities":[]},
        {"id":"bge-custom-chat","capabilities":["completion","embedding"]},
        {"id":"qwen:8b","capabilities":["completion"]}
    ]`), &models); err != nil {
		t.Fatal(err)
	}
	catalog.models["local"] = models
	assertSelection(t, selector, "ollama", "local", "bge-custom-chat")
	for _, name := range []string{"vector-only", "all-minilm:latest", "qwen:empty"} {
		if err := selector.Configure(context.Background(), agents.SourceSummaryModel{AccountID: "local", Model: name}); !errors.Is(err, ErrInvalidModel) {
			t.Fatalf("embedding-only model %s accepted: %v", name, err)
		}
	}
	if settings.configured != nil {
		t.Fatal("rejected model saved")
	}
	if err := selector.Configure(context.Background(), agents.SourceSummaryModel{AccountID: "local", Model: "bge-custom-chat"}); err != nil {
		t.Fatal(err)
	}
	assertSelection(t, selector, "configured", "local", "bge-custom-chat")
}

type capabilityTransport func(*http.Request) (*http.Response, error)

func (f capabilityTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestModelShowFallbackFiltersEmbeddingNames(t *testing.T) {
	for _, response := range []struct {
		status int
		body   string
	}{{http.StatusServiceUnavailable, `{}`}, {http.StatusOK, `{"details":{}}`}} {
		selector, _, _ := testSelector(t)
		selector.Catalog = modelcatalog.New(modelcatalog.Dependencies{HTTPClient: &http.Client{Transport: capabilityTransport(func(req *http.Request) (*http.Response, error) {
			status, body := http.StatusOK, `{"models":[{"name":"all-minilm:latest"},{"name":"mxbai-large"},{"name":"snowflake-arctic-embed:latest"},{"name":"BGE-large"},{"name":"my-EMBED"},{"name":"NOMIC-text"},{"name":"qwen:8b"}]}`
			if req.URL.Path == "/api/show" {
				status, body = response.status, response.body
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}})
		assertSelection(t, selector, "ollama", "local", "qwen:8b")
		if err := selector.Configure(context.Background(), agents.SourceSummaryModel{AccountID: "local", Model: "all-minilm:latest"}); !errors.Is(err, ErrInvalidModel) {
			t.Fatal("legacy fallback accepted embedding model")
		}
	}
}

func TestModelCatalogDeadlineUsesAnsweredCapabilitiesAndFallbackNames(t *testing.T) {
	for _, capability := range []string{"embedding", "completion"} {
		t.Run(capability, func(t *testing.T) {
			selector, _, _ := testSelector(t)
			selector.Catalog = modelcatalog.New(modelcatalog.Dependencies{HTTPClient: &http.Client{Transport: capabilityTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/api/tags" {
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"models":[{"name":"vector-only"},{"name":"bge-known-chat"},{"name":"all-minilm:latest"},{"name":"qwen:8b"}]}`))}, nil
				}
				var input struct{ Model string }
				if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
					return nil, err
				}
				if input.Model == "vector-only" || input.Model == "bge-known-chat" {
					value := "embedding"
					if input.Model == "bge-known-chat" {
						value = capability
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"capabilities":["` + value + `"]}`))}, nil
				}
				<-req.Context().Done()
				return nil, req.Context().Err()
			})}})
			ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
			defer cancel()
			selection, err := selector.Resolve(ctx)
			want := "qwen:8b"
			if capability == "completion" {
				want = "bge-known-chat"
			}
			if err != nil || selection.Effective.Model != want {
				t.Fatalf("deadline selection=%+v err=%v, want %s", selection, err, want)
			}
		})
	}
}

func addSecondSummaryAccount(t *testing.T, selector *Selector, firstID string) string {
	t.Helper()
	first, _ := selector.Accounts.Resolve(firstID)
	first.BaseURL = "https://first.invalid"
	if err := selector.Accounts.Update(firstID, first); err != nil {
		t.Fatal(err)
	}
	second := first
	second.ID, second.BaseURL = "second", "https://second.invalid"
	if err := selector.Accounts.Add(second); err != nil {
		t.Fatal(err)
	}
	return second.ID
}

func TestUnsupportedModelIsExcludedOnlyForItsAccountForProcessLifetime(t *testing.T) {
	for _, brand := range []string{"ollama", "claude"} {
		t.Run(brand, func(t *testing.T) {
			selector, catalog, settings := testSelector(t)
			firstID, model := "local", "qwen:8b"
			if brand == "claude" {
				firstID, model = "cloud", "claude-haiku-5-5"
				catalog.models["local"] = nil
			}
			secondID := addSecondSummaryAccount(t, selector, firstID)
			catalog.models[firstID] = []modelcatalog.Model{{ID: model}}
			catalog.models[secondID] = []modelcatalog.Model{{ID: model}}
			selection, err := selector.Resolve(context.Background())
			if err != nil || selection.Effective.AccountID != firstID {
				t.Fatalf("first selection=%+v err=%v", selection, err)
			}
			selector.ExcludeModel(selection.Effective)
			for i := 0; i < 3; i++ {
				assertSelection(t, selector, brand, secondID, model)
				if err := selector.Configure(context.Background(), agents.SourceSummaryModel{AccountID: firstID, Model: model}); !errors.Is(err, ErrInvalidModel) {
					t.Errorf("excluded model accepted in its account: %v", err)
				}
			}
			if settings.configured != nil {
				t.Fatal("rejected setting persisted")
			}
			if err := selector.Configure(context.Background(), agents.SourceSummaryModel{AccountID: secondID, Model: model}); err != nil {
				t.Fatalf("other account's model rejected: %v", err)
			}
			assertSelection(t, selector, "configured", secondID, model)
		})
	}
}

// HaikuModel is the automatic choice's own rule for one account: the cheapest
// eligible Haiku of that account's catalog, never another account's.
func TestHaikuModelIsTheCheapestHaikuOfThatAccountOnly(t *testing.T) {
	selector, catalog, _ := testSelector(t)
	cloud, _ := selector.Accounts.Resolve("cloud")
	got, err := selector.HaikuModel(context.Background(), cloud)
	if err != nil || got != "claude-haiku-5-5" {
		t.Fatalf("HaikuModel = %q, %v", got, err)
	}
	catalog.models["cloud"] = []modelcatalog.Model{{ID: "claude-sonnet-5-5"}}
	if _, err := selector.HaikuModel(context.Background(), cloud); !errors.Is(err, ErrInvalidModel) {
		t.Errorf("no Haiku: %v", err)
	}
	catalog.err = errors.New("down")
	if _, err := selector.HaikuModel(context.Background(), cloud); !errors.Is(err, ErrCatalogUnavailable) {
		t.Errorf("catalog down: %v", err)
	}
	selector.ExcludeModel(Target{Brand: "claude", AccountID: "cloud", Model: "claude-haiku-5-5"})
	catalog.err = nil
	catalog.models["cloud"] = []modelcatalog.Model{{ID: "claude-haiku-5-5"}, {ID: "claude-haiku-4-5"}}
	if got, err := selector.HaikuModel(context.Background(), cloud); err != nil || got != "claude-haiku-4-5" {
		t.Errorf("an excluded model was chosen: %q, %v", got, err)
	}
}

func TestCodexSmallModelIsTheFirstLunaNeverALargeOne(t *testing.T) {
	selector, catalog, _ := testSelector(t)
	cloud, _ := selector.Accounts.Resolve("cloud")
	low := []string{"low"}
	for _, c := range []struct {
		models []modelcatalog.Model
		want   string
	}{
		{[]modelcatalog.Model{{ID: "gpt-6-sol", ReasoningEfforts: low}, {ID: "gpt-5.4-mini", ReasoningEfforts: low}, {ID: "gpt-6-luna", ReasoningEfforts: low}, {ID: "gpt-5.6-luna", ReasoningEfforts: low}}, "gpt-6-luna"},
		{[]modelcatalog.Model{{ID: "gpt-6-luna", ReasoningEfforts: []string{"high"}}, {ID: "gpt-5.4-mini", ReasoningEfforts: low}}, "gpt-5.4-mini"},
		{[]modelcatalog.Model{{ID: "gpt-6-sol", ReasoningEfforts: low}, {ID: "gemini-x", ReasoningEfforts: low}}, ""},
	} {
		catalog.models["cloud"] = c.models
		got, err := selector.CodexSmallModel(context.Background(), cloud)
		if got != c.want || (c.want == "" && !errors.Is(err, ErrInvalidModel)) {
			t.Errorf("%v: %q, %v", c.models, got, err)
		}
	}
}
