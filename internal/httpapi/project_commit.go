package httpapi

import (
	"amadeus/internal/envfilter"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
)

type projectCommitRequest struct {
	RepoPath string `json:"repo_path"`
	Message  string `json:"message"`
	Push     bool   `json:"push"`
}

type projectCommitResult struct {
	Committed bool                     `json:"committed"`
	CommitSHA string                   `json:"commit_sha,omitempty"`
	Pushed    bool                     `json:"pushed"`
	Status    projectGitStatusResponse `json:"status"`
}

var gitCredentialURLPattern = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^\s/@]*@`)

func handleProjectCommit(w http.ResponseWriter, req *http.Request, allowedWorkdirRoots []string) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	body, repoPath, err := projectCommitInput(req, allowedWorkdirRoots)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), projectCheckoutTimeout)
	defer cancel()
	status, err := projectGitStatus(ctx, repoPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := validateProjectCommitRequest(body, status); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	result, err := executeProjectCommit(ctx, repoPath, body, status)
	if err != nil {
		var pushFailure projectPushFailure
		if errors.As(err, &pushFailure) {
			writeJSON(w, http.StatusBadGateway, map[string]any{
				"committed": pushFailure.result.Committed, "commit_sha": pushFailure.result.CommitSHA,
				"pushed": false, "status": pushFailure.result.Status, "error": sanitizeGitError(pushFailure.cause),
			})
			return
		}
		if err == errNoProjectCommitsToPush {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusBadGateway, sanitizeGitError(err))
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func projectCommitInput(req *http.Request, allowedWorkdirRoots []string) (projectCommitRequest, string, error) {
	var body projectCommitRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		return body, "", projectCommitError("invalid JSON body: " + err.Error())
	}
	if body.RepoPath == "" {
		return body, "", projectCommitError("repo_path is required")
	}
	repoPath, err := validateWorkdir(expandHome(body.RepoPath), allowedWorkdirRoots)
	if err != nil {
		return body, "", err
	}
	return body, repoPath, nil
}

func executeProjectCommit(ctx context.Context, repoPath string, body projectCommitRequest,
	status projectGitStatusResponse) (projectCommitResult, error) {
	result := projectCommitResult{Status: status}
	if status.Dirty {
		if err := addAndCommitProjectChanges(ctx, repoPath, body.Message); err != nil {
			return projectCommitResult{}, err
		}
		result.Committed = true
		commitSHA, err := projectCommitSHA(ctx, repoPath)
		if err != nil {
			return projectCommitResult{}, err
		}
		result.CommitSHA = commitSHA
	}
	if body.Push {
		if !projectHasCommits(ctx, repoPath) {
			return result, errNoProjectCommitsToPush
		}
		if err := pushProjectBranch(ctx, repoPath); err != nil {
			result.Status = refreshedProjectGitStatus(ctx, repoPath, status)
			return result, projectPushFailure{result: result, cause: err}
		}
		result.Pushed = true
	}
	result.Status = refreshedProjectGitStatus(ctx, repoPath, status)
	return result, nil
}

type projectPushFailure struct {
	result projectCommitResult
	cause  error
}

func (failure projectPushFailure) Error() string { return failure.cause.Error() }
func (failure projectPushFailure) Unwrap() error { return failure.cause }

func validateProjectCommitRequest(body projectCommitRequest, status projectGitStatusResponse) error {
	if body.Push && status.Branch == "HEAD" {
		return errDetachedHeadPush
	}
	if strings.TrimSpace(body.Message) == "" {
		if !body.Push || status.Dirty {
			return errEmptyProjectCommitMessage
		}
		if status.AheadOfUpstream == 0 {
			if status.HasUpstream {
				return errNoProjectCommitsToPush
			}
		}
		return nil
	}
	if !status.Dirty {
		return errNoProjectChangesToCommit
	}
	return nil
}

var (
	errEmptyProjectCommitMessage = projectCommitError("message is required")
	errNoProjectCommitsToPush    = projectCommitError("there are no commits to push")
	errNoProjectChangesToCommit  = projectCommitError("there are no changes to commit")
	errDetachedHeadPush          = projectCommitError("detached HEAD: push için bir branch'e geç")
)

type projectCommitError string

func (err projectCommitError) Error() string { return string(err) }

func addAndCommitProjectChanges(ctx context.Context, repoPath, message string) error {
	if _, err := runProjectGit(ctx, repoPath, "add", "-A"); err != nil {
		return gitCommandError("git add", err)
	}
	if _, err := runProjectGit(ctx, repoPath, "commit", "-m", message); err != nil {
		return gitCommandError("git commit", err)
	}
	return nil
}

func projectCommitSHA(ctx context.Context, repoPath string) (string, error) {
	out, err := runProjectGit(ctx, repoPath, "rev-parse", "HEAD")
	if err != nil {
		return "", gitCommandError("git rev-parse", err)
	}
	return strings.TrimSpace(out), nil
}

func pushProjectBranch(ctx context.Context, repoPath string) error {
	_, upstreamErr := runProjectGit(ctx, repoPath, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}")
	args := []string{"push"}
	if upstreamErr != nil {
		args = append(args, "-u", "origin", "HEAD")
	}
	if _, err := runProjectGit(ctx, repoPath, args...); err != nil {
		return gitCommandError("git push", err)
	}
	return nil
}

func runProjectGit(ctx context.Context, repoPath string, args ...string) (string, error) {
	commandArgs := append([]string{"-C", repoPath}, args...)
	cmd := envfilter.CommandContext(ctx, "git", commandArgs...)
	cmd.Env = gitPromptDisabledEnvironment()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), projectGitFailure{output: string(out), cause: err}
	}
	return string(out), nil
}

func projectHasCommits(ctx context.Context, repoPath string) bool {
	_, err := runProjectGit(ctx, repoPath, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	return err == nil
}

func gitPromptDisabledEnvironment() []string {
	// HelperEnviron: the gateway's own credentials are no use to git (H5.2a).
	source := envfilter.HelperEnviron()
	env := make([]string, 0, len(source)+1)
	for _, value := range source {
		if !strings.HasPrefix(value, "GIT_TERMINAL_PROMPT=") {
			env = append(env, value)
		}
	}
	return append(env, "GIT_TERMINAL_PROMPT=0")
}

func gitCommandError(command string, err error) error {
	var failure projectGitFailure
	if errors.As(err, &failure) {
		return commandOutputError(command, failure.output)
	}
	return commandOutputError(command, err.Error())
}

type projectGitFailure struct {
	output string
	cause  error
}

func (failure projectGitFailure) Error() string { return failure.cause.Error() }
func (failure projectGitFailure) Unwrap() error { return failure.cause }

func commandOutputError(command, output string) error {
	return projectCommitError(command + ": " + strings.TrimSpace(output))
}

func sanitizeGitError(err error) string {
	message := gitCredentialURLPattern.ReplaceAllString(err.Error(), `${1}***@`)
	if len(message) > 2048 {
		message = message[len(message)-2048:]
	}
	return strings.TrimSpace(message)
}

func refreshedProjectGitStatus(ctx context.Context, repoPath string, fallback projectGitStatusResponse) projectGitStatusResponse {
	refreshCtx, cancel := context.WithTimeout(ctx, projectCheckoutTimeout)
	defer cancel()
	status, err := projectGitStatus(refreshCtx, repoPath)
	if err != nil {
		return fallback
	}
	return status
}
