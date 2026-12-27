package agents

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestProjectInstructionsClientUsesProjectSourceEndpoints(t *testing.T) {
	var paths []string
	client := NewProjectInstructionsClient("https://dashboard.invalid/", "source-test-token")
	client.client = &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		paths = append(paths, req.URL.Path)
		if got := req.Header.Get("Authorization"); got != "Bearer source-test-token" {
			t.Errorf("Authorization = %q", got)
		}
		var body string
		switch req.URL.Path {
		case "/chat-projects/72":
			body = `{"id":72,"name":"Source project","instructions":"Use rules."}`
		case "/chat-projects/72/sources":
			body = `[{"id":9,"title":"Guide","kind":"text","status":"ready","summary":"Overview"}]`
		case "/chat-projects/72/sources/search":
			if got := req.URL.Query().Get("q"); got != "root forms" {
				t.Errorf("search q = %q", got)
			}
			if got := req.URL.Query().Get("limit"); got != "4" {
				t.Errorf("search limit = %q", got)
			}
			body = `[{"source_id":9,"title":"Guide","seq":2,"snippet":"matched text","score":-1}]`
		case "/chat-projects/72/sources/9/read":
			if got := req.URL.Query().Get("offset"); got != "12" {
				t.Errorf("read offset = %q", got)
			}
			if got := req.URL.Query().Get("limit"); got != "20" {
				t.Errorf("read limit = %q", got)
			}
			body = `{"source_id":9,"title":"Guide","offset":12,"text":"read page","total_chars":40,"truncated":true}`
		default:
			t.Errorf("unexpected project source path: %s", req.URL.Path)
			body = `{}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}

	project, err := client.Load(context.Background(), 72)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if project.Name != "Source project" || project.Instructions != "Use rules." || !strings.Contains(project.SourceIndex, "[9] Guide (text): Overview") {
		t.Fatalf("loaded project = %#v", project)
	}
	hits, err := client.Search(context.Background(), 72, "root forms", 4)
	if err != nil || len(hits) != 1 || hits[0].Seq != 2 {
		t.Fatalf("Search = %#v, %v", hits, err)
	}
	page, err := client.Read(context.Background(), 72, 9, 12, 20)
	if err != nil || page.Offset != 12 || !page.Truncated {
		t.Fatalf("Read = %#v, %v", page, err)
	}
	wantPaths := []string{"/chat-projects/72", "/chat-projects/72/sources", "/chat-projects/72/sources/search", "/chat-projects/72/sources/9/read"}
	if strings.Join(paths, ",") != strings.Join(wantPaths, ",") {
		t.Fatalf("request paths = %v, want %v", paths, wantPaths)
	}
}

func TestProjectInstructionsLoadKeepsSourceListingFailureNonfatal(t *testing.T) {
	client := NewProjectInstructionsClient("https://dashboard.invalid", "")
	client.client = &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		status, body := http.StatusOK, `{"id":73,"name":"Keep going","instructions":"Rules."}`
		if req.URL.Path == "/chat-projects/73/sources" {
			status, body = http.StatusServiceUnavailable, `{}`
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	project, err := client.Load(context.Background(), 73)
	if err != nil {
		t.Fatalf("Load after source-list failure: %v", err)
	}
	if project.Name != "Keep going" || project.SourceIndex != "" {
		t.Fatalf("project after source-list failure = %#v", project)
	}
}

func TestProjectSourcesClientReturnsNotFoundAndContextErrors(t *testing.T) {
	client := NewProjectInstructionsClient("https://dashboard.invalid", "")
	client.client = &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/chat-projects/74/sources/4/read" {
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header)}, nil
		}
		<-req.Context().Done()
		return nil, req.Context().Err()
	})}
	if _, err := client.Read(context.Background(), 74, 4, 0, 10); !errors.Is(err, ErrProjectSourceNotFound) {
		t.Fatalf("Read missing source error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.Search(ctx, 74, "query", 5); !errors.Is(err, context.Canceled) {
		t.Fatalf("Search canceled error = %v", err)
	}
}
