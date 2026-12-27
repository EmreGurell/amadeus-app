package taskrunner

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The real backend's JSON parser refuses the body "null" with 400, so a read
// that carries no value must go out with no body at all.
func TestReadsCarryNoBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if len(body) > 0 || r.Header.Get("Content-Type") != "" {
			http.Error(w, `Unexpected token 'n', "null" is not valid JSON`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"repo_path":"/repo","github_url":"","worktree_path":"/tree"}`)
	}))
	defer server.Close()
	client := backendClient{baseURL: server.URL, http: server.Client()}

	project, err := client.getProject(context.Background(), 5)
	if err != nil {
		t.Fatalf("getProject: %v", err)
	}
	if project.RepoPath != "/repo" {
		t.Fatalf("getProject repo path = %q", project.RepoPath)
	}
	task, err := client.getTask(context.Background(), 7)
	if err != nil {
		t.Fatalf("getTask: %v", err)
	}
	if task.WorktreePath != "/tree" {
		t.Fatalf("getTask worktree path = %q", task.WorktreePath)
	}
}

// A write still sends its value as JSON.
func TestWritesCarryJSON(t *testing.T) {
	var got, contentType string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got, contentType = string(body), r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client := backendClient{baseURL: server.URL, http: server.Client()}

	if _, err := client.doJSON(context.Background(), http.MethodPatch, "/tasks/1", map[string]string{"status": "done"}, nil); err != nil {
		t.Fatalf("patch: %v", err)
	}
	if got != `{"status":"done"}` || contentType != "application/json" {
		t.Fatalf("patch sent %q with content type %q", got, contentType)
	}
}
