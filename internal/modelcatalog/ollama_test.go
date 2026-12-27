package modelcatalog

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/accounts"
)

type ollamaCatalogTransport func(*http.Request) (*http.Response, error)

func (f ollamaCatalogTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestOllamaCatalogReadsLiveInventoryInDaemonOrder(t *testing.T) {
	calls := 0
	catalog := New(Dependencies{HTTPClient: &http.Client{Transport: ollamaCatalogTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/api/show" {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
		calls++
		if req.Method != http.MethodGet || req.URL.String() != "https://ollama.invalid/api/tags" {
			t.Fatalf("Ollama model endpoint = %s", req.URL.String())
		}
		body := `{"models":[{"name":"bge-large"},{"name":"qwen:8b"}]}`
		if calls == 2 {
			body = `{"models":[{"name":"new-chat"}]}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}})
	account := accounts.Account{ID: "local", Brand: "ollama", Local: true, BaseURL: "https://ollama.invalid/"}
	models, err := catalog.List(context.Background(), account)
	if err != nil || len(models) != 2 || models[0].ID != "bge-large" || models[1].ID != "qwen:8b" {
		t.Fatalf("models = %+v, %v", models, err)
	}
	models, err = catalog.List(context.Background(), account)
	if err != nil || len(models) != 1 || models[0].ID != "new-chat" || calls != 2 {
		t.Fatal("Ollama inventory did not change between polls")
	}
}

func TestOllamaCatalogHandlesEmptyInventoryAndBackendErrors(t *testing.T) {
	for _, body := range []string{`{"models":[]}`, `null`, `{"models":null}`, `invalid`} {
		catalog := New(Dependencies{HTTPClient: &http.Client{Transport: ollamaCatalogTransport(func(req *http.Request) (*http.Response, error) {
			if req.URL.String() != OllamaBaseURL+"/api/tags" {
				t.Fatal("missing default Ollama URL")
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}})
		models, err := catalog.List(context.Background(), accounts.Account{Brand: "ollama"})
		if body == `{"models":[]}` && (err != nil || len(models) != 0) || body != `{"models":[]}` && err == nil {
			t.Fatalf("inventory = %+v, %v for %q", models, err, body)
		}
	}
}

func TestOllamaCatalogLoadsCapabilitiesAndCachesPerDaemonModel(t *testing.T) {
	now := time.Unix(1000, 0)
	var mu sync.Mutex
	shows := map[string]int{}
	catalog := New(Dependencies{Now: func() time.Time { return now }, HTTPClient: &http.Client{Transport: ollamaCatalogTransport(func(req *http.Request) (*http.Response, error) {
		body := `{"models":[{"name":"all-minilm:latest"},{"name":"qwen:8b"}]}`
		if req.URL.Path == "/api/show" {
			if req.Method != http.MethodPost || req.Header.Get("Content-Type") != "application/json" {
				t.Fatal("invalid show request")
			}
			var input struct {
				Model string `json:"model"`
			}
			if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
				t.Fatal(err)
			}
			key := req.URL.Host + "/" + input.Model
			mu.Lock()
			shows[key]++
			mu.Unlock()
			body = `{"capabilities":["completion","tools"]}`
			if input.Model == "all-minilm:latest" {
				body = `{"capabilities":["embedding"]}`
			}
		} else if req.Method != http.MethodGet || req.URL.Path != "/api/tags" {
			t.Fatal("unexpected catalog endpoint")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}})
	account := accounts.Account{Brand: "ollama", BaseURL: "https://first.invalid"}
	for i := 0; i < 2; i++ {
		models, err := catalog.List(context.Background(), account)
		if err != nil || len(models) != 2 {
			t.Fatalf("models=%+v err=%v", models, err)
		}
		data, err := json.Marshal(models)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `"capabilities":["embedding"]`) || !strings.Contains(string(data), `"capabilities":["completion","tools"]`) {
			t.Fatalf("capabilities not loaded: %s", data)
		}
	}
	if shows["first.invalid/qwen:8b"] != 1 || shows["first.invalid/all-minilm:latest"] != 1 {
		t.Fatalf("show calls not cached: %v", shows)
	}
	now = now.Add(CacheTTL)
	if _, err := catalog.List(context.Background(), account); err != nil {
		t.Fatal(err)
	}
	if shows["first.invalid/qwen:8b"] != 2 {
		t.Fatal("capability cache did not expire")
	}
	account.BaseURL = "https://second.invalid"
	if _, err := catalog.List(context.Background(), account); err != nil {
		t.Fatal(err)
	}
	if shows["second.invalid/qwen:8b"] != 1 {
		t.Fatal("daemon capabilities shared incorrectly")
	}
}

func TestOllamaCatalogFallsBackWhenShowFailsOrCapabilitiesAreMissing(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		body         string
		networkError bool
	}{
		{"http-error", http.StatusServiceUnavailable, `{}`, false}, {"legacy", http.StatusOK, `{"details":{}}`, false},
		{"invalid", http.StatusOK, `invalid`, false}, {"network", 0, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var shows atomic.Int32
			catalog := New(Dependencies{HTTPClient: &http.Client{Transport: ollamaCatalogTransport(func(req *http.Request) (*http.Response, error) {
				status, body := http.StatusOK, `{"models":[{"name":"all-minilm:latest"},{"name":"qwen:8b"}]}`
				if req.URL.Path == "/api/show" {
					shows.Add(1)
					if tc.networkError {
						return nil, fmt.Errorf("unavailable")
					}
					status, body = tc.status, tc.body
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}})
			for i := 0; i < 2; i++ {
				models, err := catalog.List(context.Background(), accounts.Account{Brand: "ollama"})
				if err != nil || len(models) != 2 {
					t.Fatal("show failure lost live model inventory")
				}
				data, _ := json.Marshal(models)
				if strings.Contains(string(data), `"capabilities"`) {
					t.Fatal("missing capability should use name fallback")
				}
			}
			if shows.Load() != 2 {
				t.Fatalf("fallback result not cached per model: calls=%d", shows.Load())
			}
		})
	}
}

func TestOllamaCapabilityCachePreservesEmptyListsAndDoesNotShareReturnedSlices(t *testing.T) {
	var shows atomic.Int32
	catalog := New(Dependencies{HTTPClient: &http.Client{Transport: ollamaCatalogTransport(func(req *http.Request) (*http.Response, error) {
		body := `{"models":[{"name":"empty"},{"name":"chat"}]}`
		if req.URL.Path == "/api/show" {
			shows.Add(1)
			var input struct {
				Model string `json:"model"`
			}
			if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
				t.Fatal(err)
			}
			body = `{"capabilities":["completion"]}`
			if input.Model == "empty" {
				body = `{"capabilities":[]}`
			}
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}})
	account := accounts.Account{Brand: "ollama"}
	models, err := catalog.List(context.Background(), account)
	if err != nil {
		t.Fatal(err)
	}
	if models[0].Capabilities == nil || len(models[0].Capabilities) != 0 {
		t.Fatal("explicit empty capabilities treated as missing")
	}
	models[1].Capabilities[0] = "embedding"
	models, err = catalog.List(context.Background(), account)
	if err != nil || models[0].Capabilities == nil || models[1].Capabilities[0] != "completion" || shows.Load() != 2 {
		t.Fatalf("capability cache was mutated: models=%+v err=%v calls=%d", models, err, shows.Load())
	}
}

func ollamaTestResponse(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
}

func ollamaTestInventory(t *testing.T, names []string) string {
	t.Helper()
	models := make([]map[string]string, len(names))
	for i, name := range names {
		models[i] = map[string]string{"name": name}
	}
	body, err := json.Marshal(map[string]any{"models": models})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

type slowOllamaCatalogTransport struct {
	inventory              string
	active, maximum, shows atomic.Int32
	recovered              atomic.Bool
}

func (s *slowOllamaCatalogTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/api/tags" {
		select {
		case <-time.After(250 * time.Millisecond):
			return ollamaTestResponse(s.inventory), nil
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	}
	s.shows.Add(1)
	n := s.active.Add(1)
	for previous := s.maximum.Load(); n > previous; previous = s.maximum.Load() {
		if s.maximum.CompareAndSwap(previous, n) {
			break
		}
	}
	defer s.active.Add(-1)
	var input struct{ Model string }
	if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
		return nil, err
	}
	if input.Model == "vector-only" {
		return ollamaTestResponse(`{"capabilities":["embedding"]}`), nil
	}
	if input.Model == "bge-custom-chat" || s.recovered.Load() {
		return ollamaTestResponse(`{"capabilities":["completion"]}`), nil
	}
	<-req.Context().Done()
	return nil, req.Context().Err()
}

func assertOllamaCatalogBudgetModels(t *testing.T, names []string, models []Model, err error, elapsed time.Duration, concurrency int32) {
	t.Helper()
	if err != nil || len(models) != len(names) {
		t.Fatalf("models=%d err=%v", len(models), err)
	}
	if elapsed > 4500*time.Millisecond {
		t.Errorf("catalog exceeded total four-second budget: %s", elapsed)
	}
	if concurrency != 4 {
		t.Errorf("show concurrency=%d, want 4", concurrency)
	}
	for i, model := range models {
		if model.ID != names[i] {
			t.Fatalf("inventory order changed: index=%d model=%s", i, model.ID)
		}
		want := ""
		if i == 0 {
			want = "embedding"
		} else if i == 1 {
			want = "completion"
		}
		if want == "" && model.Capabilities != nil || want != "" && (len(model.Capabilities) != 1 || model.Capabilities[0] != want) {
			t.Errorf("capabilities for %s=%v, want %q", model.ID, model.Capabilities, want)
		}
	}
}

func assertOllamaEstimatedModelsRefresh(t *testing.T, catalog *Catalog, account accounts.Account, server *slowOllamaCatalogTransport, now *time.Time) int32 {
	t.Helper()
	before := server.shows.Load()
	if _, err := catalog.List(context.Background(), account); err != nil || server.shows.Load() != before {
		t.Fatalf("warm estimated cache retried immediately: %v", err)
	}
	*now = now.Add(30 * time.Second)
	server.recovered.Store(true)
	models, err := catalog.List(context.Background(), account)
	refreshed := server.shows.Load() - before
	if err != nil || refreshed != 18 {
		t.Fatalf("estimated models were not all retried after 30s: shows=%d err=%v", refreshed, err)
	}
	for _, model := range models[1:] {
		if len(model.Capabilities) != 1 || model.Capabilities[0] != "completion" {
			t.Errorf("recovered model %s still estimated: %v", model.ID, model.Capabilities)
		}
	}
	return refreshed
}

func TestOllamaCatalogTwentySlowModelsRespectTotalBudgetAndConcurrency(t *testing.T) {
	names := []string{"vector-only", "bge-custom-chat", "all-minilm:latest", "qwen:8b"}
	for i := len(names); i < 20; i++ {
		names = append(names, fmt.Sprintf("chat-%d", i))
	}
	server := &slowOllamaCatalogTransport{inventory: ollamaTestInventory(t, names)}
	now := time.Unix(1000, 0)
	catalog := New(Dependencies{Now: func() time.Time { return now }, HTTPClient: &http.Client{Transport: server}})
	account := accounts.Account{Brand: "ollama", BaseURL: "https://budget.invalid"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started := time.Now()
	models, err := catalog.List(ctx, account)
	elapsed := time.Since(started)
	assertOllamaCatalogBudgetModels(t, names, models, err, elapsed, server.maximum.Load())
	refreshed := assertOllamaEstimatedModelsRefresh(t, catalog, account, server, &now)
	t.Logf("20 models: catalog=%s maximum_concurrency=%d estimated_refreshes=%d", elapsed, server.maximum.Load(), refreshed)
}

func TestOllamaCatalogEstimatedCapabilitiesExpireSoonerThanConfirmed(t *testing.T) {
	for _, first := range []string{`{}`, `invalid`, `{"capabilities":null}`} {
		t.Run(first, func(t *testing.T) {
			now := time.Unix(1000, 0)
			var shows atomic.Int32
			catalog := New(Dependencies{Now: func() time.Time { return now }, HTTPClient: &http.Client{Transport: ollamaCatalogTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/api/tags" {
					return ollamaTestResponse(`{"models":[{"name":"qwen:8b"}]}`), nil
				}
				if shows.Add(1) == 1 {
					return ollamaTestResponse(first), nil
				}
				return ollamaTestResponse(`{"capabilities":["completion"]}`), nil
			})}})
			account := accounts.Account{Brand: "ollama"}
			for _, step := range []struct {
				advance time.Duration
				calls   int32
				known   bool
			}{{0, 1, false}, {29 * time.Second, 1, false}, {time.Second, 2, true}, {30 * time.Second, 2, true}, {CacheTTL - 30*time.Second, 3, true}} {
				now = now.Add(step.advance)
				models, err := catalog.List(context.Background(), account)
				if err != nil || len(models) != 1 || (models[0].Capabilities != nil) != step.known || shows.Load() != step.calls {
					t.Fatalf("cache after %s: models=%+v shows=%d err=%v", step.advance, models, shows.Load(), err)
				}
			}
		})
	}
}

func TestOllamaCatalogConcurrentListsShareFourShowSlots(t *testing.T) {
	names := make([]string, 20)
	for i := range names {
		names[i] = fmt.Sprintf("chat-%d", i)
	}
	inventory := ollamaTestInventory(t, names)
	var active, maximum atomic.Int32
	catalog := New(Dependencies{HTTPClient: &http.Client{Transport: ollamaCatalogTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/api/tags" {
			return ollamaTestResponse(inventory), nil
		}
		n := active.Add(1)
		for previous := maximum.Load(); n > previous; previous = maximum.Load() {
			if maximum.CompareAndSwap(previous, n) {
				break
			}
		}
		defer active.Add(-1)
		<-req.Context().Done()
		return nil, req.Context().Err()
	})}})
	var group sync.WaitGroup
	for _, host := range []string{"first.invalid", "second.invalid"} {
		group.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			models, err := catalog.List(ctx, accounts.Account{Brand: "ollama", BaseURL: "https://" + host})
			if err != nil || len(models) != 20 {
				t.Errorf("concurrent catalog: models=%d err=%v", len(models), err)
			}
		})
	}
	group.Wait()
	if maximum.Load() != 4 {
		t.Fatalf("shared catalog concurrency=%d, want 4", maximum.Load())
	}
}

func TestOllamaCatalogReturnsOnDeadlineWhenTransportIgnoresCancellation(t *testing.T) {
	for _, blocked := range []string{"/api/tags", "/api/show"} {
		t.Run(blocked, func(t *testing.T) {
			release := make(chan struct{})
			var releaseOnce sync.Once
			defer releaseOnce.Do(func() { close(release) })
			catalog := New(Dependencies{HTTPClient: &http.Client{Transport: ollamaCatalogTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == blocked {
					<-release
				}
				if req.URL.Path == "/api/tags" {
					return ollamaTestResponse(`{"models":[{"name":"qwen:8b"}]}`), nil
				}
				return ollamaTestResponse(`{"capabilities":["completion"]}`), nil
			})}})
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			done := make(chan struct{}, 1)
			go func() {
				models, err := catalog.List(ctx, accounts.Account{Brand: "ollama"})
				if blocked == "/api/show" && (err != nil || len(models) != 1 || models[0].Capabilities != nil) {
					t.Errorf("expired show should preserve fallback inventory: models=%+v err=%v", models, err)
				}
				if blocked == "/api/tags" && err == nil {
					t.Error("expired inventory should return an error")
				}
				done <- struct{}{}
			}()
			select {
			case <-done:
			case <-time.After(500 * time.Millisecond):
				t.Error("catalog waited for transport after context deadline")
				releaseOnce.Do(func() { close(release) })
				<-done
			}
		})
	}
}
