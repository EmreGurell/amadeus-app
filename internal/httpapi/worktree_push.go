// Amadeus#27 6e-3: gets a task's finished worktree onto GitHub - the push
// half of "sonuç/diff inceleme -> GitHub üzerinden bilgisayara alma". Lives
// on the GATEWAY for the exact same reason worktree_diff.go (6e-2) does: a
// task's worktree is a real directory on whichever machine actually ran it,
// and only that machine's own gateway process has filesystem access to run
// `git push` against it. The dashboard-backend (TasksService.push, which
// also opens the GitHub PR once this call succeeds) proxies this the same
// way it already proxies the diff read.
package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"amadeus/internal/envfilter"
)

// worktreePushTimeout bounds the underlying `git push` - unlike a local
// `git diff` (worktree_diff.go), this is a real network operation against
// GitHub and must not hang a request indefinitely on a stalled connection.
const worktreePushTimeout = 60 * time.Second

// branchNamePattern is deliberately narrow: the only branch this endpoint
// ever needs to push is the one internal/worktree.Create itself generated
// ("room-<roomID>", Amadeus#8), never arbitrary user input. The refspec is
// always built as "HEAD:refs/heads/"+branch (see handleWorktreePush), so a
// leading "-" in branch alone could never make that argv token look like a
// flag to git - the pattern's job is keeping ref names to an unambiguous
// character set, not flag-injection defense (that risk sits entirely with
// RepoURL below, which IS passed as a bare argv token).
var branchNamePattern = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,244}$`)

// repoURLPattern requires RepoURL to look like an actual URL (some
// scheme://, e.g. "https://github.com/..." in production or "file://..."
// in tests) before it ever reaches exec.Command as a bare positional
// argument to `git push`. Without this, a value like "--help" or
// "--upload-pack=<program>" is parsed by git as a FLAG rather than a
// destination - "--help" in particular makes git print its own help text
// and exit 0, which without this check would have been reported back as a
// false "pushed" success (Amadeus#27 6e-3 review finding).
var repoURLPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://\S+$`)

type worktreePushRequest struct {
	Path       string `json:"path"`
	Branch     string `json:"branch"`
	RepoURL    string `json:"repo_url"`
	OAuthToken string `json:"oauth_token"`
}

func handleWorktreePush(w http.ResponseWriter, req *http.Request, allowedWorkdirRoots []string) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	var body worktreePushRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if body.Path == "" || body.Branch == "" || body.RepoURL == "" || body.OAuthToken == "" {
		writeError(w, http.StatusBadRequest, "path, branch, repo_url and oauth_token are required")
		return
	}
	if !branchNamePattern.MatchString(body.Branch) || strings.HasPrefix(body.Branch, "-") {
		writeError(w, http.StatusBadRequest, "branch must be a plain git ref name")
		return
	}
	if !repoURLPattern.MatchString(body.RepoURL) {
		writeError(w, http.StatusBadRequest, "repo_url must be a well-formed scheme:// URL")
		return
	}
	resolved, err := validateWorkdir(body.Path, allowedWorkdirRoots)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(req.Context(), worktreePushTimeout)
	defer cancel()

	authURL := withPushToken(body.RepoURL, body.OAuthToken)
	refspec := "HEAD:refs/heads/" + body.Branch
	cmd := envfilter.CommandContext(ctx, "git", "-C", resolved, "push", authURL, refspec)
	out, err := cmd.CombinedOutput()
	if err != nil {
		writeError(w, http.StatusBadGateway, "git push: "+redactPushToken(string(out), body.OAuthToken))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "pushed"})
}

// withPushToken mirrors internal/projectenv's own withToken (duplicated
// rather than imported - see that package's doc comment on why it stays
// dependency-free of anything outside its own single clone concern): only
// an https:// URL gets a token spliced in, anything else (ssh://, a local
// file:// path used in tests) is returned unchanged.
func withPushToken(repoURL, token string) string {
	if !strings.HasPrefix(repoURL, "https://") {
		return repoURL
	}
	return "https://" + token + "@" + strings.TrimPrefix(repoURL, "https://")
}

// redactPushToken strips the token from git's own output before it reaches
// an error message - the argv still carries it for the process list's
// duration, same accepted tradeoff internal/projectenv's clone already
// makes (see its own redact doc comment).
func redactPushToken(s, token string) string {
	if token == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "***")
}
