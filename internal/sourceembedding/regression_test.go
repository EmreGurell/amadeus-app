package sourceembedding

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

func secondEmbeddingAccount(t *testing.T, s *Service) {
	t.Helper()
	if err := s.selector.Accounts.Add(accounts.Account{ID: "second", Brand: "ollama", Command: "ollama", Active: true, BaseURL: "https://second.invalid"}); err != nil {
		t.Fatal(err)
	}
}

func TestSourceEmbeddingAccountChangeSeparatesKeysAndDeletesPreviousVectors(t *testing.T) {
	s, backend, _ := fixture(t, func(*http.Request) (*http.Response, error) {
		return reply(200, `{"embeddings":[[1,0]]}`), nil
	})
	secondEmbeddingAccount(t, s)
	enable(t, s, "bge-m3")
	if _, err := s.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	first, err := s.Selection(context.Background())
	if err != nil || len(backend.vectors[first.Effective.ModelKey]) != 1 {
		t.Fatal("first account was not indexed")
	}
	if err := s.Configure(context.Background(), agents.SourceEmbeddingModel{AccountID: "second", Model: "bge-m3"}); err != nil {
		t.Fatal(err)
	}
	second, err := s.Selection(context.Background())
	if err != nil || first.Effective.ModelKey != "ollama:local:bge-m3" || second.Effective.ModelKey != "ollama:second:bge-m3" {
		t.Errorf("account keys = %q / %q", first.Effective.ModelKey, second.Effective.ModelKey)
	}
	if len(backend.vectors) != 0 || backend.deleted[len(backend.deleted)-1] != second.Effective.ModelKey {
		t.Fatal("previous account vectors survived cleanup")
	}
}

func TestProjectSourceToolSendsQueryVectorWithNewAccountKey(t *testing.T) {
	s, _, _ := fixture(t, func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "second.invalid" {
			t.Fatal("query embedded with previous account")
		}
		return reply(200, `{"embeddings":[[1,0]]}`), nil
	})
	secondEmbeddingAccount(t, s)
	enable(t, s, "bge-m3")
	if err := s.Configure(context.Background(), agents.SourceEmbeddingModel{AccountID: "second", Model: "bge-m3"}); err != nil {
		t.Fatal(err)
	}
	previousClient := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = previousClient })
	requests := 0
	http.DefaultClient = &http.Client{Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		var body struct {
			ModelKey string    `json:"model_key"`
			Vector   []float64 `json:"vector"`
		}
		if req.Method != http.MethodPost || req.URL.Path != "/chat-projects/7/sources/search" || json.NewDecoder(req.Body).Decode(&body) != nil || body.ModelKey != "ollama:second:bge-m3" || len(body.Vector) != 2 {
			t.Fatal("tool did not send the current account key and query vector")
		}
		return reply(200, `{"results":[],"mode":"hybrid"}`), nil
	})}
	client := agents.NewProjectInstructionsClient("https://backend.invalid", "")
	client.SetSourceQueryEmbedder(s)
	result := tools.NewProjectSourcesSearch(client, 7).Execute(context.Background(), json.RawMessage(`{"query":"meeting"}`))
	if result.IsError || requests != 1 {
		t.Fatal("query tool failed")
	}
}

func TestSourceEmbeddingRoundDeadlineRecordsTurkishLastError(t *testing.T) {
	s, backend, _ := fixture(t, func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	enable(t, s, "bge-m3")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := s.poll(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("round error = %v", err)
	}
	selection, err := s.Selection(context.Background())
	if err != nil || selection.LastError != "Ollama zaman aşımına uğradı" || len(backend.writes) != 0 {
		t.Fatalf("deadline selection = %+v, %v", selection, err)
	}
}

func TestSourceEmbeddingTimeoutBackoffAndRecovery(t *testing.T) {
	calls := 0
	s, _, _ := fixture(t, func(*http.Request) (*http.Response, error) {
		calls++
		if calls <= 2 {
			return nil, context.DeadlineExceeded
		}
		return reply(200, `{"embeddings":[[1,0]]}`), nil
	})
	enable(t, s, "bge-m3")
	warnings := 0
	s.logf = func(string, ...any) { warnings++ }
	var delays []time.Duration
	s.waitNext = func(_ context.Context, delay time.Duration) bool {
		delays = append(delays, delay)
		selection, err := s.Selection(context.Background())
		want := "Ollama zaman aşımına uğradı"
		if len(delays) == 3 {
			want = ""
		}
		if err != nil || selection.LastError != want {
			t.Errorf("last_error = %q, want %q", selection.LastError, want)
		}
		return len(delays) < 3
	}
	s.Run(context.Background())
	if warnings != 1 || len(delays) != 3 || delays[0] != PollInterval || delays[1] != 2*PollInterval || delays[2] != PollInterval {
		t.Fatalf("timeout backoff = %v, warnings = %d", delays, warnings)
	}
}

func TestSourceEmbeddingCatalogFailureKeepsSelectionReadableAndCanDisable(t *testing.T) {
	s, backend, store := fixture(t, nil)
	enable(t, s, "bge-m3")
	s.selector.Catalog = fakeCatalog{err: errors.New("private catalog diagnostic")}
	selection, err := s.Selection(context.Background())
	if err != nil || selection.Configured == nil || selection.Effective.Source != "configured" {
		t.Fatal("catalog failure locked embedding settings")
	}
	if err := s.Configure(context.Background(), agents.SourceEmbeddingModel{AccountID: "local", Model: "other"}); !errors.Is(err, ErrCatalogUnavailable) || err.Error() != "Model kataloğuna ulaşılamıyor" {
		t.Fatalf("invalid catalog save error = %v", err)
	}
	if err := s.Configure(context.Background(), agents.SourceEmbeddingModel{}); err != nil {
		t.Fatal(err)
	}
	if saved, err := store.LoadEmbeddingModel(); err != nil || saved != nil || backend.deleted[len(backend.deleted)-1] != "" {
		t.Fatal("catalog failure prevented disabling embeddings")
	}
}
