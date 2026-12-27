package taskrunner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"amadeus/internal/harness/tools"
)

type backendClient struct {
	baseURL       string
	token         string
	runnerID      string
	label         string
	kind          string
	environmentID string
	http          *http.Client
	// timeout bounds one backend call. Without it a hung claim, heartbeat or
	// result PATCH blocks its caller for as long as the network cares to
	// stall it - and a heartbeat that never returns is indistinguishable
	// from a heartbeat that keeps succeeding (QA-1).
	timeout time.Duration
}

// httpError is a non-2xx answer from the tasks backend. The status is what
// separates "this runner no longer owns the task" (409) from "the backend is
// briefly unreachable" - two situations that demand opposite reactions, and
// which a plain error string cannot tell apart.
type httpError struct {
	Status  int
	Method  string
	Path    string
	Message string
}

func (e *httpError) Error() string {
	return fmt.Sprintf("taskrunner: %s %s HTTP %d: %s", e.Method, e.Path, e.Status, e.Message)
}

// statusOf is the HTTP status behind err, or 0 when err never got a response
// (transport failure, timeout, cancelled context).
func statusOf(err error) int {
	var httpErr *httpError
	if errors.As(err, &httpErr) {
		return httpErr.Status
	}
	return 0
}

// isOwnershipConflict reports the backend's explicit "not your task any more".
// tasks.service.ts answers 409 both when another runner holds the row and when
// the task is no longer running; either way this runner has to stop.
func isOwnershipConflict(err error) bool {
	return statusOf(err) == http.StatusConflict
}

// isRetryable separates a failure that may clear on its own from one that
// will not. A request that never reached the backend, a 5xx, a 408 or a 429
// can be retried; any other 4xx is this runner's own fault or its own loss of
// standing, and repeating it just wastes the attempt.
func isRetryable(err error) bool {
	status := statusOf(err)
	switch {
	case status == 0:
		return true
	case status == http.StatusRequestTimeout, status == http.StatusTooManyRequests:
		return true
	default:
		return status >= 500
	}
}

type taskPatch struct {
	Status          string  `json:"status,omitempty"`
	AssignedAgentID string  `json:"assigned_agent_id,omitempty"`
	AccountID       string  `json:"account_id,omitempty"`
	Output          *string `json:"output,omitempty"`
	ErrorMessage    string  `json:"error_message,omitempty"`
	WorktreePath    string  `json:"worktree_path,omitempty"`
	// BranchName/StartCommitSHA are Amadeus#27 6e-1 - set once, alongside
	// WorktreePath, on a loop task's first successful dispatch. Empty on
	// every other patch (status transitions, heartbeats, continuations)
	// because omitempty then leaves the backend's already-recorded values
	// untouched rather than overwriting them with blanks.
	BranchName     string `json:"branch_name,omitempty"`
	StartCommitSHA string `json:"start_commit_sha,omitempty"`
	RunnerID       string `json:"runner_id"`
}

func (c *backendClient) claim(ctx context.Context) (*Task, error) {
	var task Task
	status, err := c.doJSON(ctx, http.MethodPost, "/tasks/claim", map[string]string{
		"runner_id": c.runnerID, "runner_label": c.label, "runner": c.kind, "environment_id": c.environmentID,
	}, &task)
	if err != nil || status == http.StatusNoContent {
		return nil, err
	}
	return &task, nil
}

func (c *backendClient) patch(ctx context.Context, taskID int64, patch taskPatch) error {
	patch.RunnerID = c.runnerID
	_, err := c.doJSON(ctx, http.MethodPatch, taskPath(taskID), patch, nil)
	return err
}

func (c *backendClient) heartbeat(ctx context.Context, taskID int64) error {
	_, err := c.doJSON(ctx, http.MethodPost, taskPath(taskID)+"/heartbeat", map[string]string{
		"runner_id": c.runnerID,
	}, nil)
	return err
}

// deliverNotice leaves a running automation's notice for its person (H7.3e-3).
// Taken once per id: the answer names it, and any other answer, whatever its
// status, is not the backend's word that the notice is there.
func (c *backendClient) deliverNotice(ctx context.Context, taskID int64, notice tools.Notice) error {
	body := struct {
		RunnerID string `json:"runner_id"`
		ID       string `json:"id"`
		Type     string `json:"type"`
		Title    string `json:"title,omitempty"`
		Message  string `json:"message"`
		At       string `json:"at"`
	}{c.runnerID, notice.ID, "notice", notice.Title, notice.Message, notice.At.UTC().Format(time.RFC3339Nano)}
	var taken struct {
		ID string `json:"id"`
	}
	if _, err := c.doJSONWithin(ctx, http.MethodPost, taskPath(taskID)+"/deliveries", body, &taken, noticeAnswerMaxBytes); err != nil {
		return err
	}
	if taken.ID != notice.ID {
		return errors.New("taskrunner: haber yanıtı beklenen kimliği taşımıyor")
	}
	return nil
}

// getTaskView is the subset of GET /tasks/:id this package reads - a loop
// task's continue_of_task_id resolves to the prior task's worktree_path
// (tasks.service.ts:239: "hiç worktree açmamış" is rejected before a task
// can name it as a continuation, so a non-empty value here is the backend's
// own guarantee, not something this client re-derives).
type getTaskView struct {
	WorktreePath string `json:"worktree_path"`
}

func (c *backendClient) getTask(ctx context.Context, taskID int64) (getTaskView, error) {
	var view getTaskView
	_, err := c.doJSON(ctx, http.MethodGet, taskPath(taskID), nil, &view)
	return view, err
}

// getProjectView is the subset of GET /projects/:id this package reads.
// GithubURL (Amadeus#27 6d-2) gates whether it is even worth asking for a
// clone credential when RepoPath does not exist locally - a local-only
// project (GithubURL == "") has nothing to clone, same as before 6d.
type getProjectView struct {
	RepoPath  string `json:"repo_path"`
	GithubURL string `json:"github_url"`
}

func (c *backendClient) getProject(ctx context.Context, projectID int64) (getProjectView, error) {
	var view getProjectView
	_, err := c.doJSON(ctx, http.MethodGet, projectPath(projectID), nil, &view)
	return view, err
}

// cloneCredentialView is POST /projects/:id/clone-credential's response
// (dashboard-backend's ProjectsService.cloneCredential / CloneCredential).
type cloneCredentialView struct {
	RepoURL       string `json:"repo_url"`
	OAuthToken    string `json:"oauth_token"`
	DefaultBranch string `json:"default_branch"`
}

// cloneCredential asks the backend to authenticate THIS call as environmentID
// (Amadeus#27 6d-2) - fails closed (backend's ProjectsService.cloneCredential)
// unless this runner's own bearer token/identity is actually entitled to act
// as that specific registered environment.
func (c *backendClient) cloneCredential(ctx context.Context, projectID int64, environmentID string) (cloneCredentialView, error) {
	var view cloneCredentialView
	_, err := c.doJSON(ctx, http.MethodPost, projectPath(projectID)+"/clone-credential", map[string]string{
		"environment_id": environmentID,
	}, &view)
	return view, err
}

func (c *backendClient) doJSON(ctx context.Context, method, path string, body, out any) (int, error) {
	return c.doJSONWithin(ctx, method, path, body, out, 0)
}

// doJSONWithin is doJSON for an answer of at most maxAnswer bytes, a longer one
// being an error; 0 is no bound.
func (c *backendClient) doJSONWithin(ctx context.Context, method, path string, body, out any, maxAnswer int64) (int, error) {
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	endpoint, err := url.JoinPath(c.baseURL, path)
	if err != nil {
		return 0, fmt.Errorf("taskrunner: backend URL: %w", err)
	}
	// A call with no value goes out with no body: the backend's JSON parser
	// answers the body "null" with 400.
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, fmt.Errorf("taskrunner: istek serileştirilemedi: %w", err)
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, payload)
	if err != nil {
		return 0, fmt.Errorf("taskrunner: istek oluşturulamadı: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("taskrunner: backend isteği: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
		return resp.StatusCode, &httpError{
			Status: resp.StatusCode, Method: method, Path: path,
			Message: strings.TrimSpace(string(message)),
		}
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return resp.StatusCode, nil
	}
	answer := io.Reader(resp.Body)
	if maxAnswer > 0 {
		// Read whole before it is decoded: the decoder stops at the value's end
		// and would not see what comes after.
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
		if err != nil {
			return resp.StatusCode, fmt.Errorf("taskrunner: %s yanıtı okunamadı: %w", path, err)
		}
		if int64(len(data)) > maxAnswer {
			return resp.StatusCode, fmt.Errorf("taskrunner: %s yanıtı %d baytı aşıyor", path, maxAnswer)
		}
		answer = bytes.NewReader(data)
	}
	if err := json.NewDecoder(answer).Decode(out); err != nil {
		return resp.StatusCode, fmt.Errorf("taskrunner: %s yanıtı çözümlenemedi: %w", path, err)
	}
	return resp.StatusCode, nil
}

func taskPath(id int64) string    { return "/tasks/" + strconv.FormatInt(id, 10) }
func projectPath(id int64) string { return "/projects/" + strconv.FormatInt(id, 10) }
