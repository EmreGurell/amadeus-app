package sourceembedding

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/modelcatalog"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

type fakeCatalog struct {
	models []modelcatalog.Model
	err    error
}

func (c fakeCatalog) List(context.Context, accounts.Account) ([]modelcatalog.Model, error) {
	return c.models, c.err
}

type fakeBackend struct {
	mu           sync.Mutex
	pending      []agents.PendingSourceEmbedding
	pendingCalls int
	writes       [][]agents.SourceEmbeddingItem
	vectors      map[string][]agents.SourceEmbeddingItem
	deleted      []string
	err          error
}

func (b *fakeBackend) PendingEmbeddings(_ context.Context, key string, limit int) ([]agents.PendingSourceEmbedding, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pendingCalls++
	if limit != batchLimit || key == "" {
		return nil, errors.New("invalid pending request")
	}
	return append([]agents.PendingSourceEmbedding(nil), b.pending[:min(limit, len(b.pending))]...), b.err
}
func (b *fakeBackend) SetEmbeddings(_ context.Context, key string, items []agents.SourceEmbeddingItem) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	b.writes = append(b.writes, items)
	if b.vectors == nil {
		b.vectors = make(map[string][]agents.SourceEmbeddingItem)
	}
	b.vectors[key] = append(b.vectors[key], items...)
	b.pending = b.pending[len(items):]
	return nil
}
func (b *fakeBackend) EmbeddingStats(context.Context, string) (*agents.SourceEmbeddingProgress, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return &agents.SourceEmbeddingProgress{Indexed: len(b.writes), Total: len(b.writes) + len(b.pending)}, b.err
}
func (b *fakeBackend) DeleteEmbeddings(_ context.Context, key string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	b.deleted = append(b.deleted, key)
	for stored := range b.vectors {
		if stored != key {
			delete(b.vectors, stored)
		}
	}
	return nil
}

func fixture(t *testing.T, transport transportFunc) (*Service, *fakeBackend, *agents.UserProfileStore) {
	t.Helper()
	pool := accounts.New()
	for _, account := range []accounts.Account{
		{ID: "local", Brand: "ollama", Command: "ollama", Active: true, BaseURL: "https://ollama.invalid/"},
		{ID: "inactive", Brand: "ollama", Command: "ollama"},
		{ID: "cloud", Brand: "claude", Command: "claude", Active: true},
	} {
		if err := pool.Add(account); err != nil {
			t.Fatal(err)
		}
	}
	store := agents.NewUserProfileStore(filepath.Join(t.TempDir(), "profile.json"))
	catalog := fakeCatalog{models: []modelcatalog.Model{{ID: "bge-m3", Capabilities: []string{"embedding"}}, {ID: "other", Capabilities: []string{"embedding"}}, {ID: "chat", Capabilities: []string{"completion"}}}}
	backend := &fakeBackend{pending: []agents.PendingSourceEmbedding{{ChunkID: 1, Text: "Document"}}}
	service := New(backend, &Selector{Accounts: pool, Catalog: catalog, Store: store}, NewOllamaClient(&http.Client{Transport: transport}))
	return service, backend, store
}

func enable(t *testing.T, s *Service, model string) {
	t.Helper()
	if err := s.Configure(context.Background(), agents.SourceEmbeddingModel{AccountID: "local", Model: model}); err != nil {
		t.Fatal(err)
	}
}

func TestEligibilityAndDisabledDefault(t *testing.T) {
	for _, model := range []string{"bge-m3", "nomic-text", "all-minilm:latest", "mxbai-large", "snowflake-arctic-embed:latest", "custom-embed"} {
		if !Eligible(modelcatalog.Model{ID: model}) {
			t.Fatal("name fallback rejected")
		}
	}
	for _, model := range []modelcatalog.Model{{ID: "bge-m3", Capabilities: []string{}}, {ID: "bge-m3", Capabilities: []string{"completion"}}, {ID: "chat"}, {ID: ""}} {
		if Eligible(model) {
			t.Fatal("non-embedding model accepted")
		}
	}
	s, backend, _ := fixture(t, func(*http.Request) (*http.Response, error) { t.Fatal("disabled called Ollama"); return nil, nil })
	selection, err := s.Selection(context.Background())
	if err != nil || selection.Configured != nil || selection.Effective.Source != "none" || selection.Progress != nil {
		t.Fatal("default must be disabled")
	}
	if _, err := s.poll(context.Background()); err != nil || backend.pendingCalls != 0 {
		t.Fatal("disabled polled backend")
	}
	for _, setting := range []agents.SourceEmbeddingModel{{AccountID: "missing", Model: "bge-m3"}, {AccountID: "inactive", Model: "bge-m3"}, {AccountID: "cloud", Model: "bge-m3"}, {AccountID: "local", Model: "chat"}, {AccountID: "local", Model: "missing"}, {AccountID: "local"}} {
		if err := s.Configure(context.Background(), setting); err == nil {
			t.Fatal("invalid setting saved")
		}
	}
	if len(backend.deleted) != 0 {
		t.Fatal("validation deleted vectors")
	}
}

func TestWorkerBatchTruncationAndImmediateDrain(t *testing.T) {
	var batches []int
	s, backend, _ := fixture(t, func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != "https://ollama.invalid/api/embed" || req.Method != http.MethodPost {
			t.Fatal("wrong embed endpoint")
		}
		var body struct {
			Model    string   `json:"model"`
			Input    []string `json:"input"`
			Truncate bool     `json:"truncate"`
		}
		if json.NewDecoder(req.Body).Decode(&body) != nil || body.Model != "bge-m3" || !body.Truncate {
			t.Fatal("bad embed request")
		}
		batches = append(batches, len(body.Input))
		vectors := make([][]float64, len(body.Input))
		for i, text := range body.Input {
			if len([]rune(text)) > MaxInputChars {
				t.Fatal("not truncated")
			}
			vectors[i] = []float64{3, 4}
		}
		encoded, _ := json.Marshal(map[string]any{"embeddings": vectors})
		return reply(200, string(encoded)), nil
	})
	backend.pending = make([]agents.PendingSourceEmbedding, 20)
	for i := range backend.pending {
		backend.pending[i] = agents.PendingSourceEmbedding{ChunkID: i + 1, Text: strings.Repeat("ü", 5000)}
	}
	enable(t, s, "bge-m3")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.waitNext = func(context.Context, time.Duration) bool { cancel(); return false }
	s.Run(ctx)
	if len(backend.writes) != 2 || len(backend.writes[0]) != 16 || len(backend.writes[1]) != 4 || len(batches) != 2 {
		t.Fatal("batch draining failed")
	}
}

func TestInvalidEmbeddingResponsesDoNotWrite(t *testing.T) {
	for _, body := range []string{`{"embeddings":[]}`, `{"embeddings":[[]]}`, `{"embeddings":[[0,0]]}`, `{"embeddings":[[1],[1,2]]}`, `{"embeddings":[[1],[1]]}`, `{"embeddings":[[NaN]]}`, `{}`} {
		t.Run(body, func(t *testing.T) {
			s, backend, _ := fixture(t, func(*http.Request) (*http.Response, error) { return reply(200, body), nil })
			enable(t, s, "bge-m3")
			if _, err := s.poll(context.Background()); !errors.Is(err, ErrInvalidEmbeddings) || len(backend.writes) != 0 {
				t.Fatal("invalid response wrote vectors")
			}
		})
	}
	for _, vectors := range [][][]float64{{{math.Inf(1)}}, {{math.NaN()}}, {{1}, {1, 2}}} {
		if validateEmbeddings(vectors, len(vectors)) == nil {
			t.Fatal("bad dimensions/numbers")
		}
	}
}

func TestOllamaBackoffAndSingleWarning(t *testing.T) {
	s, _, _ := fixture(t, func(*http.Request) (*http.Response, error) { return reply(503, `{"error":"private diagnostic"}`), nil })
	enable(t, s, "bge-m3")
	warnings := 0
	s.logf = func(format string, args ...any) {
		warnings++
		if strings.Contains(format, "private") || len(args) != 0 {
			t.Fatal("unsafe log")
		}
	}
	var delays []time.Duration
	s.waitNext = func(_ context.Context, delay time.Duration) bool {
		delays = append(delays, delay)
		return len(delays) < 7
	}
	s.Run(context.Background())
	want := []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, maxBackoff, maxBackoff}
	for i := range want {
		if delays[i] != want[i] {
			t.Fatal("wrong backoff")
		}
	}
	if warnings != 1 {
		t.Fatalf("warnings = %d", warnings)
	}
}

func TestUnsupportedModelStopsUntilSelectionChanges(t *testing.T) {
	calls := 0
	s, backend, store := fixture(t, func(*http.Request) (*http.Response, error) {
		calls++
		return reply(400, `{"error":"model does not support embeddings: private content"}`), nil
	})
	enable(t, s, "bge-m3")
	for range 3 {
		if _, err := s.poll(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	selection, _ := s.Selection(context.Background())
	if calls != 1 || selection.LastError != ErrEmbeddingUnsupported.Error() || selection.Progress == nil {
		t.Fatal("unsupported model not stopped or exposed diagnostics")
	}
	if setting, _ := store.LoadEmbeddingModel(); setting == nil || setting.Model != "bge-m3" {
		t.Fatal("unsupported altered setting")
	}
	enable(t, s, "other")
	if selection, _ = s.Selection(context.Background()); selection.LastError != "" {
		t.Fatal("model change retained error")
	}
	if _, err := s.poll(context.Background()); err != nil || calls != 2 {
		t.Fatal("model change did not resume")
	}
	if err := s.Configure(context.Background(), agents.SourceEmbeddingModel{}); err != nil {
		t.Fatal(err)
	}
	if backend.deleted[len(backend.deleted)-1] != "" {
		t.Fatal("disable must delete all vectors")
	}
}

func TestModelChangeCancelsRunningRoundBeforeDeleting(t *testing.T) {
	started := make(chan struct{})
	s, backend, _ := fixture(t, func(req *http.Request) (*http.Response, error) {
		close(started)
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	enable(t, s, "bge-m3")
	done := make(chan struct{})
	go func() { defer close(done); _, _ = s.poll(context.Background()) }()
	<-started
	enable(t, s, "other")
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("old round did not exit")
	}
	if len(backend.writes) != 0 || backend.deleted[len(backend.deleted)-1] != "ollama:local:other" {
		t.Fatal("stale vectors survived model change")
	}
	if selection, err := s.Selection(context.Background()); err != nil || selection.LastError != "" {
		t.Fatal("configuration cancellation recorded an error")
	}
}

func TestWorkerSerializesConcurrentPollsAndClosesOnCancel(t *testing.T) {
	var active, maximum atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	s, _, _ := fixture(t, func(req *http.Request) (*http.Response, error) {
		n := active.Add(1)
		defer active.Add(-1)
		maximum.Store(max(maximum.Load(), n))
		close(started)
		select {
		case <-release:
			return reply(200, `{"embeddings":[[1,0]]}`), nil
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	})
	enable(t, s, "bge-m3")
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = s.poll(context.Background()) }()
	}
	<-started
	close(release)
	wg.Wait()
	if maximum.Load() != 1 {
		t.Fatal("multiple embedding batches ran concurrently")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker did not close")
	}
}

func TestEmbeddingModelsUseCapabilitiesAndAccountScope(t *testing.T) {
	s, _, _ := fixture(t, nil)
	models, err := s.selector.Models(context.Background())
	if err != nil || len(models) != 2 || models[0].AccountID != "local" {
		t.Fatal("wrong embedding models")
	}
	s.selector.Catalog = fakeCatalog{err: errors.New("private diagnostic")}
	if _, err := s.selector.Models(context.Background()); !errors.Is(err, ErrCatalogUnavailable) {
		t.Fatal("unsafe catalog error")
	}
}
