// Amadeus#27 6f: closes the last gap in "sunucuda çalış, bilgisayardan
// devam et" - a task's branch reaches GitHub via worktree_push.go (6e-3),
// but nothing brings it back onto a human's own local clone
// (project.repo_path) safely. Both endpoints here run on the GATEWAY,
// never proxied through dashboard-backend: this is inherently a check on
// WHICHEVER machine the human is sitting at right now, and backend's own
// gatewayUrl() only ever reaches its OWN co-located gateway (the VPS's, in
// centre mode) - never a workable route to "this PC's" local files. The
// desktop app (Tauri) calls these endpoints through its gateway proxy
// (apps/dashboard-v2/src-tauri/src/api.rs), which attaches the local
// gateway token when the destination is this Mac. The retired Electron
// frontend reached http://127.0.0.1:8080 directly and authenticated via
// registerBearerAuthorizations (gateway-auth.js, removed 2026-11-09).
package httpapi

import (
	"amadeus/internal/envfilter"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// projectCheckoutTimeout bounds `git fetch` (a real network operation) the
// same way worktreePushTimeout (worktree_push.go, 6e-3) does.
const projectCheckoutTimeout = 60 * time.Second
const projectGitRemoteRefreshTimeout = 15 * time.Second

// maxDirtyFiles bounds a `git status --porcelain` listing the same way
// worktree_diff.go's maxDiffFiles bounds a diff's file list - a huge,
// long-neglected working tree must not turn this into an unbounded
// response, and truncation is always reported explicitly, never silently.
const maxDirtyFiles = 500
const maxProjectBranches = 200
const maxProjectBranchRefs = maxProjectBranches + 1
const maxProjectRemoteBranchRefs = maxProjectBranchRefs + 1
const maxUntrackedFileBytes = 1 << 20

var maxUntrackedReadBytes int64 = 16 << 20

type projectGitStatusResponse struct {
	Branch              string               `json:"branch"`
	Dirty               bool                 `json:"dirty"`
	HasCommits          bool                 `json:"has_commits"`
	DirtyFiles          []string             `json:"dirty_files"`
	DirtyFilesTruncated bool                 `json:"dirty_files_truncated"`
	HasUpstream         bool                 `json:"has_upstream"`
	AheadOfUpstream     int                  `json:"ahead_of_upstream"`
	Insertions          int                  `json:"insertions"`
	Deletions           int                  `json:"deletions"`
	FileStats           []projectGitFileStat `json:"file_stats"`
	DirtyFileCount      int                  `json:"dirty_file_count"`
	FileStatsTruncated  bool                 `json:"file_stats_truncated"`
	Branches            []string             `json:"branches"`
	BranchesTruncated   bool                 `json:"branches_truncated"`
	LineCountsTruncated bool                 `json:"line_counts_truncated"`
	RemoteRefreshError  string               `json:"remote_refresh_error,omitempty"`
}

type projectGitFileStat struct {
	Path       string `json:"path"`
	Status     string `json:"status"`
	Insertions int    `json:"insertions"`
	Deletions  int    `json:"deletions"`
}

type projectDirtyFile struct {
	path       string
	status     string
	insertions int
}

type projectDirtyStatus struct {
	files               []string
	entries             []projectDirtyFile
	count               int
	untrackedInsertions int
	lineCountsTruncated bool
}

type untrackedLineCountBudget struct {
	remaining int64
	truncated bool
	exhausted bool
}

func (budget *untrackedLineCountBudget) count(repoPath, path string) int {
	if budget.exhausted {
		return 0
	}
	lines, bytesRead, truncated, exhausted := countUntrackedTextLines(repoPath, path, budget.remaining)
	budget.remaining -= bytesRead
	if truncated {
		budget.truncated = true
	}
	if exhausted {
		budget.exhausted = true
	}
	return lines
}

func handleProjectGitStatus(w http.ResponseWriter, req *http.Request, allowedWorkdirRoots []string) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	repoPath := req.URL.Query().Get("repo_path")
	if repoPath == "" {
		writeError(w, http.StatusBadRequest, "repo_path is required")
		return
	}
	resolved, err := validateWorkdir(expandHome(repoPath), allowedWorkdirRoots)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var remoteRefreshError string
	if req.URL.Query().Get("refresh_remote") == "1" {
		refreshCtx, cancel := context.WithTimeout(req.Context(), projectGitRemoteRefreshTimeout)
		cmd := envfilter.CommandContext(refreshCtx, "git", "-C", resolved, "fetch", "--prune", "origin")
		cmd.Env = projectGitNonInteractiveEnv()
		out, fetchErr := cmd.CombinedOutput()
		cancel()
		if fetchErr != nil {
			message := strings.TrimSpace(string(out))
			if message == "" {
				message = fetchErr.Error()
			}
			remoteRefreshError = sanitizeGitError(fmt.Errorf("git fetch --prune origin: %s", message))
		}
	}

	status, err := projectGitStatus(req.Context(), resolved)
	if err != nil {
		if code := gitUnavailable(req.Context(), resolved, err); code != "" {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error(), "code": code})
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	status.RemoteRefreshError = remoteRefreshError
	writeJSON(w, http.StatusOK, status)
}

// gitUnavailable names the two everyday reasons a folder has no git status,
// which are no failure: git is not installed, or the folder is no repository.
func gitUnavailable(ctx context.Context, dir string, err error) string {
	if errors.Is(err, exec.ErrNotFound) {
		return "git_missing"
	}
	cmd := envfilter.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--git-dir")
	cmd.Env = append(projectGitNonInteractiveEnv(), "LC_ALL=C")
	if out, err := cmd.CombinedOutput(); err != nil && strings.Contains(string(out), "not a git repository") {
		return "not_a_repository"
	}
	return ""
}

func projectGitNonInteractiveEnv() []string {
	systemEnv := envfilter.HelperEnviron()
	env := make([]string, 0, len(systemEnv)+1)
	for _, value := range systemEnv {
		if !strings.HasPrefix(value, "GIT_TERMINAL_PROMPT=") {
			env = append(env, value)
		}
	}
	return append(env, "GIT_TERMINAL_PROMPT=0")
}

// projectGitStatus is shared by handleProjectGitStatus and
// handleProjectCheckout (which re-checks it immediately before checkout -
// see that handler's own comment on why the client-reported status is
// never trusted for the actual safety decision).
func projectGitStatus(ctx context.Context, resolvedPath string) (projectGitStatusResponse, error) {
	status, err := projectGitWorkingTreeStatus(ctx, resolvedPath)
	if err != nil {
		return projectGitStatusResponse{}, err
	}
	if status.FileStats == nil {
		status.FileStats = []projectGitFileStat{}
	}
	status.Branches, status.BranchesTruncated, err = projectGitBranches(ctx, resolvedPath)
	if err != nil {
		return projectGitStatusResponse{}, err
	}
	if status.Branches == nil {
		status.Branches = []string{}
	}
	status.HasCommits = projectHasCommits(ctx, resolvedPath)
	status.HasUpstream, status.AheadOfUpstream = projectGitUpstream(ctx, resolvedPath)
	return status, nil
}

func projectGitWorkingTreeStatus(ctx context.Context, resolvedPath string) (projectGitStatusResponse, error) {
	branch, err := projectGitBranch(ctx, resolvedPath)
	if err != nil {
		return projectGitStatusResponse{}, err
	}
	dirtyStatus, err := projectDirtyStatusEntries(ctx, resolvedPath)
	if err != nil {
		return projectGitStatusResponse{}, err
	}
	numstats := projectGitNumstats(ctx, resolvedPath)
	fileStats := makeProjectGitFileStats(dirtyStatus.entries, numstats)
	insertions, deletions := totalProjectGitStats(numstats, dirtyStatus.untrackedInsertions)
	return projectGitStatusResponse{
		Branch: branch, Dirty: dirtyStatus.count > 0, DirtyFiles: dirtyStatus.files,
		DirtyFilesTruncated: dirtyStatus.count > maxDirtyFiles, Insertions: insertions,
		Deletions: deletions, FileStats: fileStats, DirtyFileCount: dirtyStatus.count,
		FileStatsTruncated: dirtyStatus.count > maxDirtyFiles, LineCountsTruncated: dirtyStatus.lineCountsTruncated,
	}, nil
}

func projectGitUpstream(ctx context.Context, repoPath string) (bool, int) {
	aheadOut, err := envfilter.CommandContext(ctx, "git", "-C", repoPath, "rev-list", "--count", "@{u}..HEAD").Output()
	if err != nil {
		// No upstream configured for the current branch - not an error
		// condition, just nothing to compare against.
		return false, 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(aheadOut)))
	if err != nil {
		return true, 0
	}
	return true, n
}

func projectGitBranch(ctx context.Context, repoPath string) (string, error) {
	branchOut, err := envfilter.CommandContext(ctx, "git", "-C", repoPath, "symbolic-ref", "--short", "HEAD").Output()
	if err == nil {
		return strings.TrimSpace(string(branchOut)), nil
	}
	branchOut, detachedErr := envfilter.CommandContext(ctx, "git", "-C", repoPath, "rev-parse", "--abbrev-ref", "HEAD").Output()
	if detachedErr == nil {
		return strings.TrimSpace(string(branchOut)), nil
	}
	return "", err
}

func projectDirtyStatusEntries(ctx context.Context, repoPath string) (projectDirtyStatus, error) {
	cmd := envfilter.CommandContext(ctx, "git", "-C", repoPath, "status", "--porcelain", "-z", "--untracked-files=all")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return projectDirtyStatus{}, err
	}
	if err := cmd.Start(); err != nil {
		return projectDirtyStatus{}, err
	}

	status := projectDirtyStatus{
		files:   make([]string, 0, maxDirtyFiles),
		entries: make([]projectDirtyFile, 0, maxDirtyFiles),
	}
	if err := readProjectDirtyStatusRecords(bufio.NewReader(stdout), repoPath, &status); err != nil {
		stopProjectGitStatus(cmd, stdout)
		return projectDirtyStatus{}, err
	}
	if err := cmd.Wait(); err != nil {
		return projectDirtyStatus{}, err
	}
	return status, nil
}

func readProjectDirtyStatusRecords(reader *bufio.Reader, repoPath string, status *projectDirtyStatus) error {
	lineCountBudget := untrackedLineCountBudget{remaining: maxUntrackedReadBytes}
	for {
		entry, err := readProjectGitStatusRecord(reader)
		if err == io.EOF {
			status.lineCountsTruncated = lineCountBudget.truncated
			return nil
		}
		if err != nil {
			return err
		}
		if err := appendProjectDirtyStatusRecord(reader, repoPath, entry, &lineCountBudget, status); err != nil {
			return err
		}
	}
}

func appendProjectDirtyStatusRecord(reader *bufio.Reader, repoPath string, entry []byte, budget *untrackedLineCountBudget, status *projectDirtyStatus) error {
	if len(entry) < 4 {
		return fmt.Errorf("malformed git status record")
	}
	statusBytes := entry[:2]
	statusText := strings.TrimSpace(string(statusBytes))
	path := string(entry[3:])
	sourcePath, err := projectGitRenameSourcePath(reader, statusBytes)
	if err != nil {
		return err
	}
	status.count++
	insertions := 0
	if statusText == "??" {
		insertions = budget.count(repoPath, path)
		status.untrackedInsertions += insertions
	}
	if status.count <= maxDirtyFiles {
		status.files = append(status.files, formatProjectDirtyFile(statusBytes, sourcePath, path))
		status.entries = append(status.entries, projectDirtyFile{path: path, status: statusText, insertions: insertions})
	}
	return nil
}

func projectGitRenameSourcePath(reader *bufio.Reader, status []byte) (string, error) {
	if !strings.ContainsAny(string(status), "RC") {
		return "", nil
	}
	source, err := readProjectGitStatusRecord(reader)
	if err != nil {
		return "", err
	}
	if len(source) == 0 {
		return "", fmt.Errorf("malformed git status rename record")
	}
	return string(source), nil
}

func stopProjectGitStatus(cmd *exec.Cmd, stdout io.ReadCloser) {
	_ = stdout.Close()
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	_ = cmd.Wait()
}

func readProjectGitStatusRecord(reader *bufio.Reader) ([]byte, error) {
	record, err := reader.ReadBytes(0)
	if err != nil {
		if err == io.EOF && len(record) == 0 {
			return nil, io.EOF
		}
		if err == io.EOF {
			return nil, io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return record[:len(record)-1], nil
}

func formatProjectDirtyFile(status []byte, sourcePath, path string) string {
	if sourcePath != "" {
		return string(status) + " " + sourcePath + " -> " + path
	}
	return string(status) + " " + path
}

func projectGitNumstats(ctx context.Context, repoPath string) map[string]projectGitFileStat {
	out, err := envfilter.CommandContext(ctx, "git", "-C", repoPath, "diff", "--numstat", "-z", "HEAD", "--").Output()
	if err != nil {
		emptyTreeOut, hashErr := envfilter.CommandContext(ctx, "git", "-C", repoPath, "hash-object", "-t", "tree", "/dev/null").Output()
		if hashErr != nil {
			return map[string]projectGitFileStat{}
		}
		emptyTree := strings.TrimSpace(string(emptyTreeOut))
		if emptyTree == "" {
			return map[string]projectGitFileStat{}
		}
		out, err = envfilter.CommandContext(ctx, "git", "-C", repoPath, "diff", "--numstat", "-z", emptyTree, "--").Output()
		if err != nil {
			return map[string]projectGitFileStat{}
		}
	}
	return parseProjectGitNumstats(string(out))
}

func parseProjectGitNumstats(output string) map[string]projectGitFileStat {
	stats := make(map[string]projectGitFileStat)
	parts := strings.Split(output, "\x00")
	for index := 0; index < len(parts); index++ {
		if parts[index] == "" {
			continue
		}
		fields := strings.SplitN(parts[index], "\t", 3)
		if len(fields) != 3 {
			continue
		}
		path := fields[2]
		if path == "" {
			if index+2 >= len(parts) {
				continue
			}
			path = parts[index+2]
			index += 2
		}
		if path == "" || fields[0] == "-" || fields[1] == "-" {
			continue
		}
		insertions, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		deletions, err := strconv.Atoi(fields[1])
		if err != nil {
			continue
		}
		stat := stats[path]
		stat.Path = path
		stat.Insertions += insertions
		stat.Deletions += deletions
		stats[path] = stat
	}
	return stats
}

func makeProjectGitFileStats(dirty []projectDirtyFile, numstats map[string]projectGitFileStat) []projectGitFileStat {
	stats := make([]projectGitFileStat, 0, len(dirty))
	for _, file := range dirty {
		stat := numstats[file.path]
		stat.Path = file.path
		stat.Status = file.status
		if file.status == "??" {
			stat.Insertions = file.insertions
		}
		stats = append(stats, stat)
	}
	return stats
}

func countUntrackedTextLines(repoPath, path string, readBudget int64) (int, int64, bool, bool) {
	fullPath := filepath.Join(repoPath, filepath.FromSlash(path))
	rel, err := filepath.Rel(repoPath, fullPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return 0, 0, false, false
	}
	info, err := os.Lstat(fullPath)
	if err != nil || !info.Mode().IsRegular() {
		return 0, 0, false, false
	}
	if info.Size() > maxUntrackedFileBytes {
		return 0, 0, true, false
	}
	if info.Size() > readBudget {
		return 0, 0, true, true
	}
	file, err := os.Open(fullPath)
	if err != nil {
		return 0, 0, false, false
	}
	content, readErr := io.ReadAll(io.LimitReader(file, info.Size()))
	closeErr := file.Close()
	bytesRead := int64(len(content))
	if readErr != nil || closeErr != nil || int64(len(content)) != info.Size() || bytes.Contains(content, []byte{0}) || !utf8.Valid(content) || len(content) == 0 {
		return 0, bytesRead, false, false
	}
	lines := bytes.Count(content, []byte{'\n'})
	if content[len(content)-1] != '\n' {
		lines++
	}
	return lines, bytesRead, false, false
}

func totalProjectGitStats(stats map[string]projectGitFileStat, untrackedInsertions int) (int, int) {
	insertions, deletions := untrackedInsertions, 0
	for _, stat := range stats {
		insertions += stat.Insertions
		deletions += stat.Deletions
	}
	return insertions, deletions
}

func projectGitBranches(ctx context.Context, repoPath string) ([]string, bool, error) {
	localRefs, err := projectGitBranchRefs(ctx, repoPath, "refs/heads", maxProjectBranchRefs)
	if err != nil {
		return nil, false, err
	}
	remoteRefs, err := projectGitBranchRefs(ctx, repoPath, "refs/remotes/origin", maxProjectRemoteBranchRefs)
	if err != nil {
		return nil, false, err
	}
	localBranches := projectGitBranchNames(localRefs, "refs/heads/")
	remoteBranches := projectGitBranchNames(remoteRefs, "refs/remotes/origin/")
	delete(remoteBranches, "HEAD")

	currentBranch, _ := projectGitBranch(ctx, repoPath)
	if currentBranch != "" && currentBranch != "HEAD" && projectGitBranchExists(ctx, repoPath, currentBranch) {
		localBranches[currentBranch] = struct{}{}
	}

	current := make([]string, 0, 1)
	remoteOnly := make([]string, 0, len(remoteBranches))
	localOnly := make([]string, 0, len(localBranches))
	if _, ok := localBranches[currentBranch]; ok {
		current = append(current, currentBranch)
	} else if _, ok := remoteBranches[currentBranch]; ok {
		current = append(current, currentBranch)
	}
	for branch := range remoteBranches {
		if _, isLocal := localBranches[branch]; !isLocal && branch != currentBranch {
			remoteOnly = append(remoteOnly, branch)
		}
	}
	for branch := range localBranches {
		if branch != currentBranch {
			localOnly = append(localOnly, branch)
		}
	}
	sort.Strings(remoteOnly)
	sort.Strings(localOnly)
	// Keep the current branch and remote-only choices visible when the response is capped.
	branches := append(current, remoteOnly...)
	branches = append(branches, localOnly...)
	acceptedBranches := branches[:0]
	for _, branch := range branches {
		if projectCheckoutBranchNameAllowed(branch) {
			acceptedBranches = append(acceptedBranches, branch)
		}
	}
	branches = acceptedBranches
	truncated := len(branches) > maxProjectBranches
	if truncated {
		branches = branches[:maxProjectBranches]
	}
	return branches, truncated, nil
}

func projectGitBranchRefs(ctx context.Context, repoPath, refPrefix string, limit int) ([]string, error) {
	out, err := envfilter.CommandContext(ctx, "git", "-C", repoPath, "for-each-ref",
		"--count="+strconv.Itoa(limit), "--format=%(refname)", refPrefix).Output()
	if err != nil {
		return nil, err
	}
	refs := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(refs) == 1 && refs[0] == "" {
		return nil, nil
	}
	return refs, nil
}

func projectGitBranchNames(refs []string, prefix string) map[string]struct{} {
	branches := make(map[string]struct{}, len(refs))
	for _, ref := range refs {
		if strings.HasPrefix(ref, prefix) {
			branch := strings.TrimPrefix(ref, prefix)
			if branch != "" {
				branches[branch] = struct{}{}
			}
		}
	}
	return branches
}

func projectCheckoutBranchNameAllowed(branch string) bool {
	return branchNamePattern.MatchString(branch) && !strings.HasPrefix(branch, "-")
}

func projectGitBranchExists(ctx context.Context, repoPath, branch string) bool {
	_, err := envfilter.CommandContext(ctx, "git", "-C", repoPath, "show-ref", "--verify", "--quiet", "refs/heads/"+branch).Output()
	return err == nil
}

func projectGitRemoteBranchExists(ctx context.Context, repoPath, branch string) (bool, error) {
	cmd := envfilter.CommandContext(ctx, "git", "-C", repoPath, "show-ref", "--verify", "--quiet", "refs/remotes/origin/"+branch)
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

type projectCheckoutRequest struct {
	RepoPath string `json:"repo_path"`
	Branch   string `json:"branch"`
}

func handleProjectCheckout(w http.ResponseWriter, req *http.Request, allowedWorkdirRoots []string) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	var body projectCheckoutRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if body.RepoPath == "" || body.Branch == "" {
		writeError(w, http.StatusBadRequest, "repo_path and branch are required")
		return
	}
	// Amadeus#27 6f: unlike worktree_push.go's branch (always embedded in a
	// fixed "HEAD:refs/heads/"+branch string, never a bare argv token),
	// this branch goes to `git checkout`/`git fetch` as a BARE positional
	// argument - the same branchNamePattern here is real flag-injection
	// defense, not just a naming-hygiene check.
	if !projectCheckoutBranchNameAllowed(body.Branch) {
		writeError(w, http.StatusBadRequest, "branch must be a plain git ref name")
		return
	}
	resolved, err := validateWorkdir(expandHome(body.RepoPath), allowedWorkdirRoots)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(req.Context(), projectCheckoutTimeout)
	defer cancel()

	// Re-checked right here, never trusting whatever status the client
	// already saw - the working tree may have changed between the status
	// call and this click (a real TOCTOU window, however small). Dirty
	// means checkout is refused outright, no exception.
	status, err := projectGitStatus(ctx, resolved)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if status.Dirty {
		writeJSON(w, http.StatusConflict, status)
		return
	}

	fetchOut, err := envfilter.CommandContext(ctx, "git", "-C", resolved, "fetch", "origin", body.Branch).CombinedOutput()
	if err != nil {
		remoteBranchExists, remoteErr := projectGitRemoteBranchExists(ctx, resolved, body.Branch)
		localBranch := envfilter.CommandContext(ctx, "git", "-C", resolved, "show-ref", "--verify", "--quiet", "refs/heads/"+body.Branch)
		if remoteErr != nil || remoteBranchExists || localBranch.Run() != nil {
			writeError(w, http.StatusBadGateway, "git fetch: "+string(fetchOut))
			return
		}
	}
	// Deliberately never "-B"/"--force": if body.Branch already exists
	// locally with history that diverged from origin, a plain checkout
	// switches HEAD to it but never resets/discards that history - a real
	// divergence surfaces to the human as an ordinary git conflict on
	// their next pull/push, exactly the "çatışma açık gösterilir, sessizce
	// ezilmez" the spec asks for, not something this endpoint resolves.
	checkoutOut, err := envfilter.CommandContext(ctx, "git", "-C", resolved, "checkout", body.Branch).CombinedOutput()
	if err != nil {
		writeError(w, http.StatusBadGateway, "git checkout: "+string(checkoutOut))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "checked_out", "branch": body.Branch})
}
