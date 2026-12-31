package httpapi

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestAFolderWithoutGitIsNoFailure(t *testing.T) {
	dir := t.TempDir()
	ask := func() (int, string) {
		w := httptest.NewRecorder()
		handleProjectGitStatus(w, httptest.NewRequest(http.MethodGet, "/v1/project-git-status?repo_path="+url.QueryEscape(dir), nil), []string{dir})
		return w.Code, w.Body.String()
	}
	if code, body := ask(); code != http.StatusUnprocessableEntity || !strings.Contains(body, `"not_a_repository"`) {
		t.Fatalf("a plain folder: %d %s", code, body)
	}
	t.Setenv("PATH", t.TempDir())
	if code, body := ask(); code != http.StatusUnprocessableEntity || !strings.Contains(body, `"git_missing"`) {
		t.Fatalf("no git: %d %s", code, body)
	}
}
