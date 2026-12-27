package sourcesummary

import (
	"amadeus/internal/accounts"
	"amadeus/internal/cliexec"
	"amadeus/internal/modelcatalog"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

type fakeBackend struct {
	pending   []agents.PendingSourceSummary
	listErr   error
	putErr    error
	listCalls int
	updates   []agents.SourceSummaryUpdate
	ids       []int
}

func (f *fakeBackend) PendingSummaries(_ context.Context, limit int) ([]agents.PendingSourceSummary, error) {
	f.listCalls++
	return append([]agents.PendingSourceSummary(nil), f.pending[:min(len(f.pending), limit)]...), f.listErr
}

func (f *fakeBackend) SetSourceSummary(_ context.Context, projectID, sourceID int, update agents.SourceSummaryUpdate) error {
	f.updates = append(f.updates, update)
	f.ids = append(f.ids, sourceID)
	if f.putErr != nil {
		return f.putErr
	}
	for i, source := range f.pending {
		if source.ProjectID == projectID && source.ID == sourceID {
			f.pending = append(f.pending[:i], f.pending[i+1:]...)
			break
		}
	}
	return nil
}

type fakeCaller func(context.Context, router.Request, string) (*router.Response, error)

func (f fakeCaller) RouteToolless(ctx context.Context, req router.Request, system string) (*router.Response, error) {
	return f(ctx, req, system)
}

func testService(t *testing.T, caller fakeCaller) (*Service, *fakeBackend, *fakeCatalog) {
	t.Helper()
	selector, catalog, _ := testSelector(t)
	backend := &fakeBackend{pending: []agents.PendingSourceSummary{{ID: 1, ProjectID: 7, Title: "Private title", Kind: "text", ContentHead: "Private content"}}}
	service := New(backend, selector, caller)
	service.logf = func(string, ...any) {}
	return service, backend, catalog
}

func TestEmptyPendingMakesNoCatalogOrModelCalls(t *testing.T) {
	service, backend, catalog := testService(t, func(context.Context, router.Request, string) (*router.Response, error) {
		t.Fatal("model called with no pending sources")
		return nil, nil
	})
	backend.pending = nil
	if err := service.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if catalog.calls != 0 || len(backend.updates) != 0 {
		t.Fatal("empty batch triggered work")
	}
}

func TestSourceSummaryCatalogFailureWaitsWithoutRoutingOrConsumingAttempts(t *testing.T) {
	service, backend, catalog := testService(t, func(context.Context, router.Request, string) (*router.Response, error) {
		t.Fatal("unavailable catalog routed a summary")
		return nil, nil
	})
	service.selector.Store.(*fakeSettings).configured = &agents.SourceSummaryModel{AccountID: "local", Model: "qwen:8b"}
	catalog.err = errors.New("private catalog diagnostic")
	for range 3 {
		if err := service.poll(context.Background()); !errors.Is(err, ErrCatalogUnavailable) {
			t.Fatalf("catalog round = %v", err)
		}
	}
	if len(service.attempts) != 0 || len(backend.updates) != 0 || len(backend.pending) != 1 {
		t.Fatal("catalog failure consumed summary attempts")
	}
}

func TestSuccessUpdatesSummaryWithoutLoggingSource(t *testing.T) {
	service, backend, _ := testService(t, func(_ context.Context, req router.Request, system string) (*router.Response, error) {
		if req.AccountID != "local" || req.Model != "qwen:8b" || req.Brand != "ollama" || system != SystemInstruction {
			t.Fatalf("unexpected model invocation: %+v", req)
		}
		if req.AgentID != "" || req.Role != "" || len(req.Args) != 0 || req.WaitForAccount {
			t.Fatal("summary inherited agent routing")
		}
		if req.Prompt != Prompt(agents.PendingSourceSummary{Title: "Private title", Kind: "text", ContentHead: "Private content"}) {
			t.Fatal("source prompt not passed")
		}
		return &router.Response{Output: `"Summary: ` + strings.Repeat("😀", 300) + `"`}, nil
	})
	var logs strings.Builder
	service.logf = func(format string, args ...any) { fmt.Fprintf(&logs, format, args...) }
	if err := service.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(backend.updates) != 1 || backend.updates[0].Summary != strings.Repeat("😀", 240) || backend.updates[0].Failed {
		t.Fatalf("updates = %+v", backend.updates)
	}
	if len(service.attempts) != 0 || len(backend.pending) != 0 {
		t.Fatal("success left retry state")
	}
	if strings.Contains(logs.String(), "Private") || !strings.Contains(logs.String(), "account=local model=qwen:8b duration=") {
		t.Fatalf("unsafe log: %q", logs.String())
	}
}

func TestThreeFailuresMarkFailedOnce(t *testing.T) {
	calls := 0
	service, backend, _ := testService(t, func(context.Context, router.Request, string) (*router.Response, error) {
		calls++
		return &router.Response{Output: ""}, nil
	})
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := service.poll(context.Background()); err != nil {
			t.Fatal(err)
		}
		if attempt < maxAttempts && len(backend.updates) != 0 {
			t.Fatal("source failed before third model failure")
		}
	}
	if err := service.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 3 || len(backend.updates) != 1 || !backend.updates[0].Failed || backend.updates[0].Summary != "" {
		t.Fatalf("calls=%d, updates=%+v", calls, backend.updates)
	}
}

func TestAccountLimitStopsBatchWithoutIncreasingAttempts(t *testing.T) {
	limited, calls := false, 0
	service, backend, _ := testService(t, func(context.Context, router.Request, string) (*router.Response, error) {
		calls++
		if limited {
			return nil, fmt.Errorf("limited: %w", router.ErrNoAvailableAccount)
		}
		return nil, errors.New("model failed")
	})
	if err := service.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	key := sourceKey{projectID: 7, sourceID: 1}
	if service.attempts[key] != 1 {
		t.Fatal("initial failure was not counted")
	}
	backend.pending = append(backend.pending, agents.PendingSourceSummary{ID: 2, ProjectID: 7, Kind: "text"})
	limited = true
	for i := 0; i < 4; i++ {
		if err := service.poll(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if service.attempts[key] != 1 || len(backend.updates) != 0 || len(backend.pending) != 2 || calls != 5 {
		t.Fatalf("limit changed pending/retry state: %+v, calls=%d", service.attempts, calls)
	}
	limited = false
	backend.pending = backend.pending[:1]
	for i := 0; i < 2; i++ {
		if err := service.poll(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(backend.updates) != 1 || !backend.updates[0].Failed {
		t.Fatal("retry did not resume after account recovered")
	}
}

func TestNoSuitableAccountWaitsWithOneLog(t *testing.T) {
	service, backend, catalog := testService(t, func(context.Context, router.Request, string) (*router.Response, error) {
		t.Fatal("model called without account")
		return nil, nil
	})
	catalog.models = nil
	logs := 0
	service.logf = func(string, ...any) { logs++ }
	for i := 0; i < 4; i++ {
		if err := service.poll(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if logs != 1 || len(service.attempts) != 0 || len(backend.pending) != 1 || len(backend.updates) != 0 {
		t.Fatal("unavailable model altered pending state or repeated log")
	}
}

func TestBackendWriteFailureRetriesOnlyWrite(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed=%v", failed), func(t *testing.T) {
			calls := 0
			service, backend, _ := testService(t, func(context.Context, router.Request, string) (*router.Response, error) {
				calls++
				if failed {
					return nil, errors.New("model failure")
				}
				return &router.Response{Output: "A summary."}, nil
			})
			backend.putErr = agents.ErrProjectSourcesUnavailable
			count := 1
			if failed {
				count = 3
			}
			for i := 0; i < count; i++ {
				_ = service.poll(context.Background())
			}
			if err := service.poll(context.Background()); !errors.Is(err, backend.putErr) {
				t.Fatalf("PUT error = %v", err)
			}
			backend.putErr = nil
			if err := service.poll(context.Background()); err != nil {
				t.Fatal(err)
			}
			if calls != count || len(backend.pending) != 0 || len(service.updates) != 0 {
				t.Fatal("backend failure retried the model or lost update")
			}
		})
	}
}

func TestQueuedResultCanBeSavedAfterModelDisappears(t *testing.T) {
	calls := 0
	service, backend, catalog := testService(t, func(context.Context, router.Request, string) (*router.Response, error) {
		calls++
		return &router.Response{Output: "A summary."}, nil
	})
	backend.putErr = agents.ErrProjectSourcesUnavailable
	if err := service.poll(context.Background()); !errors.Is(err, backend.putErr) {
		t.Fatalf("backend failure = %v", err)
	}
	backend.putErr, catalog.models = nil, nil
	if err := service.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || len(backend.pending) != 0 || len(service.updates) != 0 {
		t.Fatal("completed summary was blocked by missing model")
	}
}

func TestBackendBackoffAndResetWithoutTimers(t *testing.T) {
	for _, reset := range []bool{false, true} {
		t.Run(fmt.Sprintf("reset=%v", reset), func(t *testing.T) {
			service, backend, _ := testService(t, func(context.Context, router.Request, string) (*router.Response, error) {
				t.Fatal("unexpected model call")
				return nil, nil
			})
			backend.listErr = agents.ErrProjectSourcesUnavailable
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var delays []time.Duration
			logs := 0
			service.logf = func(string, ...any) { logs++ }
			service.wait = func(_ context.Context, delay time.Duration) bool {
				delays = append(delays, delay)
				if reset && len(delays) == 2 {
					backend.listErr, backend.pending = nil, nil
				}
				if reset && len(delays) == 3 {
					backend.listErr = agents.ErrProjectSourcesUnavailable
				}
				if len(delays) == 6 {
					cancel()
					return false
				}
				return true
			}
			service.Run(ctx)
			want := []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second, 240 * time.Second, 300 * time.Second, 300 * time.Second}
			wantLogs := 1
			if reset {
				want = []time.Duration{30 * time.Second, 60 * time.Second, 30 * time.Second, 30 * time.Second, 60 * time.Second, 120 * time.Second}
				wantLogs = 2
			}
			if fmt.Sprint(delays) != fmt.Sprint(want) || logs != wantLogs {
				t.Fatalf("delays=%v logs=%d, want %v/%d", delays, logs, want, wantLogs)
			}
		})
	}
}

func TestContextCancellationStopsWaitingAndModel(t *testing.T) {
	for _, inModel := range []bool{false, true} {
		t.Run(fmt.Sprintf("inModel=%v", inModel), func(t *testing.T) {
			started := make(chan struct{})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			service, backend, _ := testService(t, func(ctx context.Context, _ router.Request, _ string) (*router.Response, error) {
				close(started)
				<-ctx.Done()
				return nil, ctx.Err()
			})
			if !inModel {
				backend.pending = nil
				service.wait = func(ctx context.Context, delay time.Duration) bool { close(started); return wait(ctx, delay) }
			}
			done := make(chan struct{})
			go func() { defer close(done); service.Run(ctx) }()
			<-started
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("summary loop did not stop")
			}
			if len(service.attempts) != 0 || len(backend.updates) != 0 {
				t.Fatal("cancellation counted as source failure")
			}
		})
	}
}

func TestAtMostOneModelInvocationAndFiveSourcesPerBatch(t *testing.T) {
	var active, maximum, calls atomic.Int32
	first := make(chan struct{})
	release := make(chan struct{})
	service, backend, _ := testService(t, func(context.Context, router.Request, string) (*router.Response, error) {
		n := active.Add(1)
		for previous := maximum.Load(); n > previous; previous = maximum.Load() {
			if maximum.CompareAndSwap(previous, n) {
				break
			}
		}
		if calls.Add(1) == 1 {
			close(first)
			<-release
		}
		active.Add(-1)
		return &router.Response{Output: "A summary."}, nil
	})
	for i := 2; i <= 6; i++ {
		backend.pending = append(backend.pending, agents.PendingSourceSummary{ID: i, ProjectID: 7, Kind: "file"})
	}
	var group sync.WaitGroup
	group.Add(2)
	go func() {
		defer group.Done()
		if err := service.poll(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	<-first
	go func() {
		defer group.Done()
		if err := service.poll(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	close(release)
	group.Wait()
	if maximum.Load() != 1 || calls.Load() != 6 || len(backend.ids) != 6 {
		t.Fatalf("maximum=%d calls=%d updated=%v", maximum.Load(), calls.Load(), backend.ids)
	}
	for i, id := range backend.ids {
		if id != i+1 {
			t.Fatalf("updates not sequential: %v", backend.ids)
		}
	}
}

func TestSummaryUnsupportedChatModelDoesNotConsumeAttemptsAndIsExcludedForProcess(t *testing.T) {
	calls := map[string]int{}
	executor := &cliexec.Executor{OllamaHTTPClient: &http.Client{Transport: capabilityTransport(func(req *http.Request) (*http.Response, error) {
		var input struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
			t.Fatal(err)
		}
		calls[input.Model]++
		status, body := http.StatusOK, `{"message":{"content":"New summary"}}`
		if input.Model == "qwen:8b" {
			status, body = http.StatusBadRequest, `{"error":"model does not support chat"}`
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}}
	service, backend, _ := testService(t, func(ctx context.Context, req router.Request, system string) (*router.Response, error) {
		account := accounts.Account{ID: req.AccountID, Brand: "ollama", Local: true}
		result, err := executor.RunToolless(ctx, account, req.Prompt, system, req.Model, t.TempDir())
		if err != nil {
			return nil, err
		}
		return &router.Response{Output: result.Stdout}, nil
	})
	service.selector.Store.(*fakeSettings).configured = &agents.SourceSummaryModel{AccountID: "local", Model: "qwen:8b"}
	for i := 0; i < 3; i++ {
		if err := service.poll(context.Background()); err != nil {
			t.Fatal(err)
		}
		if i == 0 && (len(service.attempts) != 0 || len(backend.updates) != 0 || len(backend.pending) != 1) {
			t.Fatal("model capability failure consumed source attempts")
		}
		if i == 1 {
			backend.pending = []agents.PendingSourceSummary{{ID: 2, ProjectID: 7, Kind: "text", ContentHead: "Second content"}}
		}
	}
	if calls["qwen:8b"] != 1 || calls["next-chat"] != 2 {
		t.Fatalf("unsupported model was selected again: %v", calls)
	}
	if err := service.selector.Configure(context.Background(), agents.SourceSummaryModel{AccountID: "local", Model: "qwen:8b"}); !errors.Is(err, ErrInvalidModel) {
		t.Fatal("excluded model accepted manually")
	}
}

func twoServerSummarySelector(t *testing.T) *Selector {
	t.Helper()
	selector, catalog, _ := testSelector(t)
	catalog.models["cloud"] = nil
	first, _ := selector.Accounts.Resolve("local")
	first.BaseURL = "https://first.invalid"
	if err := selector.Accounts.Update(first.ID, first); err != nil {
		t.Fatal(err)
	}
	second := first
	second.ID, second.BaseURL = "second", "https://second.invalid"
	if err := selector.Accounts.Add(second); err != nil {
		t.Fatal(err)
	}
	catalog.models[first.ID] = []modelcatalog.Model{{ID: "qwen:8b"}}
	catalog.models[second.ID] = []modelcatalog.Model{{ID: "qwen:8b"}}
	return selector
}

func TestSummaryUnsupportedChatModelRemainsAvailableOnOtherServer(t *testing.T) {
	selector := twoServerSummarySelector(t)
	var hosts []string
	executor := &cliexec.Executor{OllamaHTTPClient: &http.Client{Transport: capabilityTransport(func(req *http.Request) (*http.Response, error) {
		hosts = append(hosts, req.URL.Host)
		if req.URL.Host == "first.invalid" {
			return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`{"error":"model does not support chat"}`))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"message":{"content":"New summary"}}`))}, nil
	})}}
	backend := &fakeBackend{pending: []agents.PendingSourceSummary{{ID: 1, ProjectID: 7, Kind: "text"}}}
	service := New(backend, selector, router.New(selector.Accounts, executor, receipt.NewWriter(t.TempDir())))
	service.logf = func(string, ...any) {}
	for i := 0; i < 3; i++ {
		if err := service.poll(context.Background()); err != nil {
			t.Fatal(err)
		}
		if i == 0 && (len(service.attempts) != 0 || len(backend.updates) != 0 || len(backend.pending) != 1) {
			t.Fatal("capability failure consumed source attempts")
		}
		if i == 1 {
			backend.pending = []agents.PendingSourceSummary{{ID: 2, ProjectID: 7, Kind: "text"}}
		}
	}
	if strings.Join(hosts, ",") != "first.invalid,second.invalid,second.invalid" || len(backend.updates) != 2 {
		t.Fatalf("account-specific exclusion lost: hosts=%v updates=%d", hosts, len(backend.updates))
	}
}
