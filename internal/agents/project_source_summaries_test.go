package agents

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSourceSummariesUseExistingBackendBearerAndJSON(t *testing.T) {
	client := NewProjectInstructionsClient("https://dashboard.invalid/", "summary-test-token")
	requests := 0
	client.client = &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		if req.Header.Get("Authorization") != "Bearer summary-test-token" {
			t.Error("summary request lost existing bearer")
		}
		body := `{"status":"ok"}`
		if req.Method == http.MethodGet {
			if req.URL.Path != "/project-source-summaries/pending" || req.URL.Query().Get("limit") != "5" {
				t.Fatalf("pending endpoint = %s", req.URL.String())
			}
			body = `[{"id":2,"project_id":9,"title":"Title","kind":"file","content_head":"Content"}]`
		} else {
			if req.Method != http.MethodPut || req.URL.Path != "/chat-projects/9/sources/2/summary" || req.Header.Get("Content-Type") != "application/json" {
				t.Error("invalid summary update endpoint or method")
			}
			var update map[string]any
			if err := json.NewDecoder(req.Body).Decode(&update); err != nil {
				t.Fatal(err)
			}
			if requests == 2 && (len(update) != 1 || update["summary"] != "Summary.") {
				t.Fatalf("summary JSON = %v", update)
			}
			if requests == 3 && (len(update) != 1 || update["failed"] != true) {
				t.Fatalf("failure JSON = %v", update)
			}
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	pending, err := client.PendingSummaries(context.Background(), 5)
	if err != nil || len(pending) != 1 || pending[0].Kind != "file" || pending[0].ContentHead != "Content" {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	for _, update := range []SourceSummaryUpdate{{Summary: "Summary."}, {Failed: true}} {
		if err := client.SetSourceSummary(context.Background(), 9, 2, update); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSourceSummariesRejectBackendFailuresAndPropagateCancellation(t *testing.T) {
	client := NewProjectInstructionsClient("https://dashboard.invalid", "")
	client.client = &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.Context().Err() != nil {
			return nil, req.Context().Err()
		}
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader("private diagnostic"))}, nil
	})}
	if _, err := client.PendingSummaries(context.Background(), 5); !errors.Is(err, ErrProjectSourcesUnavailable) {
		t.Fatalf("pending failure = %v", err)
	}
	if err := client.SetSourceSummary(context.Background(), 1, 2, SourceSummaryUpdate{Failed: true}); !errors.Is(err, ErrProjectSourcesUnavailable) {
		t.Fatalf("update failure = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.PendingSummaries(ctx, 5); !errors.Is(err, context.Canceled) {
		t.Fatalf("pending cancellation = %v", err)
	}
}

func TestSummaryModelPersistencePreservesProfileAndUsesExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "user-profile.json")
	store := NewUserProfileStore(path)
	first := UserProfile{Nickname: "Example", Instructions: "Brief replies"}
	if err := store.Save(first); err != nil {
		t.Fatal(err)
	}
	setting := &SourceSummaryModel{AccountID: "local", Model: "qwen:8b"}
	if err := store.SaveSummaryModel(setting); err != nil {
		t.Fatal(err)
	}
	if profile, err := store.Load(); err != nil || profile != first {
		t.Fatalf("profile changed: %+v, %v", profile, err)
	}
	second := UserProfile{Nickname: "Updated"}
	if err := store.Save(second); err != nil {
		t.Fatal(err)
	}
	loaded, err := NewUserProfileStore(path).LoadSummaryModel()
	if err != nil || loaded == nil || *loaded != *setting {
		t.Fatalf("persisted model = %+v, %v", loaded, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("settings file permissions: %v, %v", info, err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Fatalf("new settings layout created: %v, %v", entries, err)
	}
	if err := store.SaveSummaryModel(nil); err != nil {
		t.Fatal(err)
	}
	if loaded, err := store.LoadSummaryModel(); err != nil || loaded != nil {
		t.Fatalf("clear = %+v, %v", loaded, err)
	}
	if profile, err := store.Load(); err != nil || profile != second {
		t.Fatal("clear changed user profile")
	}
}

func TestProjectSourceIndexKeeps240CodePointsAnd100CharacterTitle(t *testing.T) {
	line := formatProjectSourceIndexLine(ProjectSource{ID: 1, Kind: "file", Title: strings.Repeat("名", 101), Summary: strings.Repeat("😀", 240)})
	parts := strings.SplitN(line, ": ", 2)
	if parts[1] != strings.Repeat("😀", 240) {
		t.Fatal("index did not preserve a 240-code-point summary")
	}
	if !strings.Contains(parts[0], strings.Repeat("名", 99)+"…") || projectSourceTitleLimit != 100 {
		t.Fatal("index title limit changed")
	}
}

func TestSourceSummaryConflictAndVersionJSON(t *testing.T) {
	client := NewProjectInstructionsClient("https://dashboard.invalid", "")
	client.client = &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`[{"id":1,"project_id":7,"content_version":3,"updated_at":"2026-10-12T00:00:00.000Z"}]`))}, nil
		}
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["if_content_version"] != float64(3) || body["if_updated_at"] != "2026-10-12T00:00:00.000Z" {
			t.Fatalf("version guards lost: %+v", body)
		}
		return &http.Response{StatusCode: http.StatusConflict, Body: io.NopCloser(strings.NewReader(`{"message":"private diagnostic"}`))}, nil
	})}
	pending, err := client.PendingSummaries(context.Background(), 5)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(pending[0])
	if err != nil {
		t.Fatal(err)
	}
	var source map[string]any
	if err := json.Unmarshal(encoded, &source); err != nil {
		t.Fatal(err)
	}
	if source["content_version"] != float64(3) || source["updated_at"] != "2026-10-12T00:00:00.000Z" {
		t.Fatalf("pending version lost: %+v", source)
	}
	var update SourceSummaryUpdate
	if err := json.Unmarshal([]byte(`{"summary":"Current","if_content_version":3,"if_updated_at":"2026-10-12T00:00:00.000Z"}`), &update); err != nil {
		t.Fatal(err)
	}
	err = client.SetSourceSummary(context.Background(), 7, 1, update)
	if err == nil || err.Error() != "Kaynak özet yazılırken değişti" || errors.Is(err, ErrProjectSourceVault) {
		t.Fatalf("summary conflict incorrectly classified: %v", err)
	}
}
