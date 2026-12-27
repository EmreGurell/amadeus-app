package sourcesummary

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/router"
)

type revisionBackend struct {
	version       int
	content       string
	ready         bool
	unavailable   bool
	timestampOnly bool
	writes        []map[string]any
}

func (b *revisionBackend) RoundTrip(req *http.Request) (*http.Response, error) {
	status, body := http.StatusOK, `{}`
	if req.Method == http.MethodGet {
		pending := []map[string]any{}
		if !b.ready {
			source := map[string]any{"id": 1, "project_id": 7, "kind": "url", "content_head": b.content, "updated_at": "2026-10-12T00:00:00.000Z"}
			if !b.timestampOnly {
				source["content_version"] = b.version
			}
			pending = append(pending, source)
		}
		data, err := json.Marshal(pending)
		if err != nil {
			return nil, err
		}
		body = string(data)
	} else {
		var update map[string]any
		if err := json.NewDecoder(req.Body).Decode(&update); err != nil {
			return nil, err
		}
		b.writes = append(b.writes, update)
		switch {
		case b.unavailable:
			status = http.StatusServiceUnavailable
		case !b.timestampOnly && update["if_content_version"] != float64(b.version):
			status = http.StatusConflict
		case b.timestampOnly && update["if_updated_at"] != "2026-10-12T00:00:00.000Z":
			status = http.StatusConflict
		default:
			b.ready = true
		}
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func revisionService(t *testing.T, backend *revisionBackend, caller fakeCaller) *Service {
	t.Helper()
	original := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: backend}
	client := agents.NewProjectInstructionsClient("https://dashboard.invalid", "")
	http.DefaultClient = original
	selector, _, _ := testSelector(t)
	service := New(client, selector, caller)
	service.logf = func(string, ...any) {}
	return service
}

func TestSummaryRefreshDuringModelCallDiscardsConflictAndRetriesNewContent(t *testing.T) {
	backend := &revisionBackend{version: 1, content: "Old content"}
	calls := 0
	service := revisionService(t, backend, func(_ context.Context, req router.Request, _ string) (*router.Response, error) {
		calls++
		if calls == 1 {
			backend.version, backend.content = 2, "New content"
			return &router.Response{Output: "Old summary"}, nil
		}
		if !strings.Contains(req.Prompt, "New content") {
			t.Fatal("refreshed source reused old prompt")
		}
		return &router.Response{Output: "New summary"}, nil
	})
	if err := service.poll(context.Background()); err != nil {
		t.Fatalf("409 should discard without backoff: %v", err)
	}
	if len(service.attempts) != 0 || len(service.updates) != 0 || backend.ready {
		t.Fatal("conflict consumed attempt or retained stale result")
	}
	if err := service.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || !backend.ready || backend.writes[1]["summary"] != "New summary" || backend.writes[1]["if_content_version"] != float64(2) {
		t.Fatalf("new content was not summarized: calls=%d writes=%+v", calls, backend.writes)
	}
}

func TestSummaryWriteRetryPreservesOriginalConditionAfterRefresh(t *testing.T) {
	backend := &revisionBackend{version: 1, content: "Old content", unavailable: true}
	calls := 0
	service := revisionService(t, backend, func(_ context.Context, req router.Request, _ string) (*router.Response, error) {
		calls++
		if calls == 2 && !strings.Contains(req.Prompt, "New content") {
			t.Fatal("old prompt retried")
		}
		return &router.Response{Output: "Summary"}, nil
	})
	if err := service.poll(context.Background()); err == nil {
		t.Fatal("backend write failure hidden")
	}
	backend.unavailable, backend.version, backend.content = false, 2, "New content"
	if err := service.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || len(service.updates) != 0 || len(service.attempts) != 0 || backend.ready {
		t.Fatal("stale write retry was not discarded")
	}
	if len(backend.writes) != 2 || backend.writes[0]["if_content_version"] != float64(1) || backend.writes[1]["if_content_version"] != float64(1) {
		t.Fatalf("retry changed original condition: %+v", backend.writes)
	}
	if err := service.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || !backend.ready || backend.writes[2]["if_content_version"] != float64(2) {
		t.Fatal("next poll did not process fresh revision")
	}
}

func TestSummaryRefreshResetsAttemptsForNewContent(t *testing.T) {
	backend := &revisionBackend{version: 1, content: "Old content"}
	service := revisionService(t, backend, func(context.Context, router.Request, string) (*router.Response, error) {
		return &router.Response{Output: ""}, nil
	})
	for i := 0; i < 2; i++ {
		if err := service.poll(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	backend.version, backend.content = 2, "New content"
	if err := service.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if backend.ready || len(backend.writes) != 0 || service.attempts[sourceKey{projectID: 7, sourceID: 1}] != 1 {
		t.Fatal("old revision failures exhausted new content attempts")
	}
}

func TestSummaryTimestampOnlyBackendCarriesCondition(t *testing.T) {
	backend := &revisionBackend{version: 1, content: "Content", timestampOnly: true}
	service := revisionService(t, backend, func(context.Context, router.Request, string) (*router.Response, error) {
		return &router.Response{Output: "Summary"}, nil
	})
	if err := service.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !backend.ready || len(backend.writes) != 1 || backend.writes[0]["if_updated_at"] != "2026-10-12T00:00:00.000Z" {
		t.Fatal("timestamp guard missing")
	}
}
