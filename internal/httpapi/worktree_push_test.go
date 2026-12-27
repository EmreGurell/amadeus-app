package httpapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// initPushTestRepo creates a "worktree" repo with a commit on a named
// branch, plus a separate bare repo to stand in for GitHub as the push
// destination (a plain file:// path - withPushToken never injects a token
// for a non-https URL, so no real network/credential is needed here).
func initPushTestRepo(t *testing.T, branch string) (worktreeDir, bareDir string) {
	t.Helper()
	worktreeDir = t.TempDir()
	bareDir = filepath.Join(t.TempDir(), "remote.git")
	run := func(dir string, args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v (dir=%s): %v (%s)", args, dir, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("", "init", "-q", "--bare", bareDir)
	run(worktreeDir, "init", "-q", "-b", branch)
	run(worktreeDir, "config", "user.email", "test@example.com")
	run(worktreeDir, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(worktreeDir, "a.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(worktreeDir, "add", "-A")
	run(worktreeDir, "commit", "-q", "-m", "initial")
	return worktreeDir, bareDir
}

func doWorktreePushRequest(t *testing.T, allowedRoots []string, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/worktree-push", strings.NewReader(body))
	rec := httptest.NewRecorder()
	handleWorktreePush(rec, req, allowedRoots)
	return rec
}

func TestHandleWorktreePush_PushesLocalBranchToRemote(t *testing.T) {
	worktreeDir, bareDir := initPushTestRepo(t, "room-abc123")

	rec := doWorktreePushRequest(t, []string{filepath.Dir(worktreeDir)}, `{
		"path": "`+worktreeDir+`", "branch": "room-abc123",
		"repo_url": "file://`+bareDir+`", "oauth_token": "unused-in-non-https-test"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	cmd := exec.Command("git", "branch", "--list", "room-abc123")
	cmd.Dir = bareDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git branch --list: %v (%s)", err, out)
	}
	if !strings.Contains(string(out), "room-abc123") {
		t.Fatalf("branch not pushed to remote, git branch --list output: %s", out)
	}
}

func TestHandleWorktreePush_RejectsMissingParams(t *testing.T) {
	rec := doWorktreePushRequest(t, nil, `{"path": "/tmp/x", "branch": "room-1"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for missing repo_url/oauth_token", rec.Code)
	}
}

func TestHandleWorktreePush_RejectsInvalidJSON(t *testing.T) {
	rec := doWorktreePushRequest(t, nil, `not json`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for invalid JSON body", rec.Code)
	}
}

// Amadeus#27 6e-3: a git revision/refspec argument starting with "-" is
// parsed as a FLAG, not a ref name - a branch value like
// "--upload-pack=touch /tmp/pwned" must be rejected outright, the same
// class of check worktree_diff.go's commitSHAPattern applies to `from`.
func TestHandleWorktreePush_RejectsAFlagLikeBranchValue(t *testing.T) {
	worktreeDir, bareDir := initPushTestRepo(t, "room-abc123")
	rec := doWorktreePushRequest(t, []string{filepath.Dir(worktreeDir)}, `{
		"path": "`+worktreeDir+`", "branch": "--upload-pack=touch /tmp/pwned",
		"repo_url": "file://`+bareDir+`", "oauth_token": "x"
	}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s, want 400 for a flag-like branch value", rec.Code, rec.Body.String())
	}
}

// Amadeus#27 6e-3 review finding: a repo_url like "--help" is parsed by git
// as a FLAG, not a destination - git prints its own help text and exits 0,
// which without this check would come back as a false "pushed" success.
func TestHandleWorktreePush_RejectsAFlagLikeRepoURLValue(t *testing.T) {
	worktreeDir, _ := initPushTestRepo(t, "room-abc123")
	rec := doWorktreePushRequest(t, []string{filepath.Dir(worktreeDir)}, `{
		"path": "`+worktreeDir+`", "branch": "room-abc123",
		"repo_url": "--help", "oauth_token": "x"
	}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s, want 400 for a flag-like repo_url value", rec.Code, rec.Body.String())
	}
}

func TestHandleWorktreePush_RejectsPathOutsideAllowedRoots(t *testing.T) {
	worktreeDir, bareDir := initPushTestRepo(t, "room-abc123")
	otherRoot := t.TempDir()

	rec := doWorktreePushRequest(t, []string{otherRoot}, `{
		"path": "`+worktreeDir+`", "branch": "room-abc123",
		"repo_url": "file://`+bareDir+`", "oauth_token": "x"
	}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s, want 400 for a path outside every allowed root", rec.Code, rec.Body.String())
	}
}

func TestHandleWorktreePush_RejectsGET(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/v1/worktree-push", nil)
	rec := httptest.NewRecorder()
	handleWorktreePush(rec, req, nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestHandleWorktreePush_SurfacesGitPushFailure(t *testing.T) {
	worktreeDir, bareDir := initPushTestRepo(t, "room-abc123")
	// A bare repo path that does not exist: git push fails, and the failure
	// must come back as a 502 (a downstream/remote problem), not a 500.
	missingBare := bareDir + "-does-not-exist"

	rec := doWorktreePushRequest(t, []string{filepath.Dir(worktreeDir)}, `{
		"path": "`+worktreeDir+`", "branch": "room-abc123",
		"repo_url": "file://`+missingBare+`", "oauth_token": "x"
	}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, body = %s, want 502 for a git push failure", rec.Code, rec.Body.String())
	}
}

func TestWithPushToken(t *testing.T) {
	if got := withPushToken("https://github.com/a/b.git", "tok"); got != "https://tok@github.com/a/b.git" {
		t.Fatalf("withPushToken(https) = %q", got)
	}
	if got := withPushToken("file:///tmp/x", "tok"); got != "file:///tmp/x" {
		t.Fatalf("withPushToken(non-https) = %q, want unchanged", got)
	}
}

func TestRedactPushToken(t *testing.T) {
	if got := redactPushToken("error: bad token tok123 rejected", "tok123"); got != "error: bad token *** rejected" {
		t.Fatalf("redactPushToken = %q", got)
	}
	if got := redactPushToken("no token here", ""); got != "no token here" {
		t.Fatalf("redactPushToken(empty token) = %q, want unchanged", got)
	}
}
