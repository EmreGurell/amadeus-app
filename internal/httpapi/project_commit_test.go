package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initProjectCommitRepo(t *testing.T) (string, string) {
	t.Helper()
	repoPath := filepath.Join(t.TempDir(), "repo")
	originPath := filepath.Join(t.TempDir(), "origin.git")
	if err := os.MkdirAll(repoPath, 0o755); err != nil {
		t.Fatal(err)
	}
	runProjectCommitTestGit(t, repoPath, "init", "-q", "-b", "main")
	runProjectCommitTestGit(t, repoPath, "config", "user.email", "test@example.com")
	runProjectCommitTestGit(t, repoPath, "config", "user.name", "Test")
	runProjectCommitTestGit(t, "", "init", "-q", "--bare", originPath)
	runProjectCommitTestGit(t, repoPath, "remote", "add", "origin", originPath)
	return repoPath, originPath
}

func runProjectCommitTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func doProjectCommitRequest(t *testing.T, allowedRoots []string, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/project-commit", strings.NewReader(body))
	rec := httptest.NewRecorder()
	handleProjectCommit(rec, req, allowedRoots)
	return rec
}

func TestHandleProjectCommit_CommitsAndPushesToLocalBareOrigin(t *testing.T) {
	repoPath, originPath := initProjectCommitRepo(t)
	if err := os.WriteFile(filepath.Join(repoPath, "new.txt"), []byte("new file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := doProjectCommitRequest(t, []string{filepath.Dir(repoPath)}, `{"repo_path":"`+repoPath+`","message":"add file","push":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var result projectCommitResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !result.Committed || !result.Pushed || len(result.CommitSHA) != 40 || result.Status.Dirty {
		t.Fatalf("commit result = %+v, want committed and pushed with a clean status", result)
	}
	remoteHead := runProjectCommitTestGit(t, "", "--git-dir", originPath, "rev-parse", "refs/heads/main")
	if remoteHead != result.CommitSHA {
		t.Fatalf("origin main = %s, want commit %s", remoteHead, result.CommitSHA)
	}
}

func TestHandleProjectCommit_PushesCleanBranchWithoutUpstream(t *testing.T) {
	repoPath, originPath := initProjectCommitRepo(t)
	if err := os.WriteFile(filepath.Join(repoPath, "initial.txt"), []byte("initial commit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runProjectCommitTestGit(t, repoPath, "add", "-A")
	runProjectCommitTestGit(t, repoPath, "commit", "-m", "initial")

	statusRec := doProjectGitStatusRequest(t, []string{filepath.Dir(repoPath)}, repoPath)
	var status projectGitStatusResponse
	if err := json.Unmarshal(statusRec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if statusRec.Code != http.StatusOK || status.Dirty || status.HasUpstream || status.Branch == "HEAD" {
		t.Fatalf("pre-push status = %d/%+v, want clean local branch without upstream", statusRec.Code, status)
	}

	rec := doProjectCommitRequest(t, []string{filepath.Dir(repoPath)}, `{"repo_path":"`+repoPath+`","message":"","push":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s, want upstream-less push success", rec.Code, rec.Body.String())
	}
	var result projectCommitResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Committed || !result.Pushed || !result.Status.HasUpstream || result.Status.Dirty {
		t.Fatalf("push result = %+v, want a clean pushed branch with upstream", result)
	}
	localHead := runProjectCommitTestGit(t, repoPath, "rev-parse", "HEAD")
	remoteHead := runProjectCommitTestGit(t, "", "--git-dir", originPath, "rev-parse", "refs/heads/main")
	if remoteHead != localHead {
		t.Fatalf("origin main = %s, want local HEAD %s", remoteHead, localHead)
	}
}

func TestHandleProjectCommit_RejectsPushOnlyWithoutCommit(t *testing.T) {
	repoPath, _ := initProjectCommitRepo(t)
	rec := doProjectCommitRequest(t, []string{filepath.Dir(repoPath)}, `{"repo_path":"`+repoPath+`","message":"","push":true}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), errNoProjectCommitsToPush.Error()) {
		t.Fatalf("status/body = %d/%s, want no-commits 400", rec.Code, rec.Body.String())
	}
}

func TestHandleProjectCommit_RejectsDetachedHeadPushBeforeCommitting(t *testing.T) {
	repoPath, _ := initProjectCommitRepo(t)
	if err := os.WriteFile(filepath.Join(repoPath, "initial.txt"), []byte("initial\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runProjectCommitTestGit(t, repoPath, "config", "user.email", "test@example.com")
	runProjectCommitTestGit(t, repoPath, "config", "user.name", "Test")
	runProjectCommitTestGit(t, repoPath, "add", "-A")
	runProjectCommitTestGit(t, repoPath, "commit", "-m", "initial")
	runProjectCommitTestGit(t, repoPath, "checkout", "--detach", "HEAD")
	previousHead := runProjectCommitTestGit(t, repoPath, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(repoPath, "new.txt"), []byte("uncommitted\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := doProjectCommitRequest(t, []string{filepath.Dir(repoPath)}, `{"repo_path":"`+repoPath+`","message":"add file","push":true}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), errDetachedHeadPush.Error()) {
		t.Fatalf("status/body = %d/%s, want detached HEAD push 400", rec.Code, rec.Body.String())
	}
	currentHead := runProjectCommitTestGit(t, repoPath, "rev-parse", "HEAD")
	if currentHead != previousHead {
		t.Fatalf("HEAD = %s after rejection, want unchanged commit %s", currentHead, previousHead)
	}
	status := doProjectGitStatusRequest(t, []string{filepath.Dir(repoPath)}, repoPath)
	if status.Code != http.StatusOK || !strings.Contains(status.Body.String(), `"dirty":true`) {
		t.Fatalf("working tree after rejection = %d/%s, want dirty:true", status.Code, status.Body.String())
	}
}

func TestHandleProjectCommit_RejectsEmptyCommitMessage(t *testing.T) {
	repoPath, _ := initProjectCommitRepo(t)
	if err := os.WriteFile(filepath.Join(repoPath, "new.txt"), []byte("new file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := doProjectCommitRequest(t, []string{filepath.Dir(repoPath)}, `{"repo_path":"`+repoPath+`","message":"  ","push":false}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "message is required") {
		t.Fatalf("status/body = %d/%s, want empty-message 400", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(repoPath, "new.txt")); err != nil {
		t.Fatalf("uncommitted file missing: %v", err)
	}
	status := doProjectGitStatusRequest(t, []string{filepath.Dir(repoPath)}, repoPath)
	if status.Code != http.StatusOK || !strings.Contains(status.Body.String(), `"dirty":true`) {
		t.Fatalf("working tree after rejection = %d/%s, want dirty:true", status.Code, status.Body.String())
	}
}

func TestHandleProjectCommit_ReportsCommittedWhenPushFails(t *testing.T) {
	repoPath, _ := initProjectCommitRepo(t)
	runProjectCommitTestGit(t, repoPath, "remote", "remove", "origin")
	if err := os.WriteFile(filepath.Join(repoPath, "new.txt"), []byte("new file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := doProjectCommitRequest(t, []string{filepath.Dir(repoPath)}, `{"repo_path":"`+repoPath+`","message":"add file","push":true}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, body = %s, want push failure 502", rec.Code, rec.Body.String())
	}
	var result struct {
		Committed bool                     `json:"committed"`
		CommitSHA string                   `json:"commit_sha"`
		Pushed    bool                     `json:"pushed"`
		Status    projectGitStatusResponse `json:"status"`
		Error     string                   `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !result.Committed || result.Pushed || len(result.CommitSHA) != 40 || result.Status.Dirty || result.Error == "" {
		t.Fatalf("partial result = %+v, want committed clean tree and push error", result)
	}
}

func TestSanitizeGitErrorRedactsURLCredentialsAndKeepsTail(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"fatal https://user:secret@example.test/repo: denied", "fatal https://***@example.test/repo: denied"},
		{"fatal https://TOKEN@example.test/repo: denied", "fatal https://***@example.test/repo: denied"},
		{"fatal ssh://user:pass@example.test/repo: denied", "fatal ssh://***@example.test/repo: denied"},
	}
	for _, test := range cases {
		message := sanitizeGitError(projectCommitError(test.input))
		if message != test.want {
			t.Errorf("sanitizeGitError(%q) = %q, want %q", test.input, message, test.want)
		}
	}
	long := sanitizeGitError(projectCommitError(strings.Repeat("x", 3000)))
	if len(long) != 2048 {
		t.Fatalf("sanitized length = %d, want 2048", len(long))
	}
}
