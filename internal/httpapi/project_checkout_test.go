package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// initCheckoutTestRepo creates a local "clone" (checkoutDir) with a commit
// on `mainBranch`, plus a bare "origin" (bareDir) it is actually cloned
// from (so `git fetch origin <branch>` has a real remote to talk to) that
// separately carries `otherBranch` with one extra commit - standing in for
// a branch a server-run task pushed via worktree_push.go (6e-3).
func initCheckoutTestRepo(t *testing.T, mainBranch, otherBranch string) (checkoutDir, bareDir string) {
	t.Helper()
	seedDir := t.TempDir()
	bareDir = filepath.Join(t.TempDir(), "origin.git")
	checkoutDir = filepath.Join(t.TempDir(), "checkout")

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
	run("", "init", "-q", "-b", mainBranch, seedDir)
	run(seedDir, "config", "user.email", "test@example.com")
	run(seedDir, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(seedDir, "a.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(seedDir, "add", "-A")
	run(seedDir, "commit", "-q", "-m", "initial")
	run(seedDir, "remote", "add", "origin", bareDir)
	run(seedDir, "push", "-q", "origin", mainBranch)

	run(seedDir, "checkout", "-q", "-b", otherBranch)
	if err := os.WriteFile(filepath.Join(seedDir, "a.txt"), []byte("v2 from server task\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(seedDir, "commit", "-q", "-am", "server task change")
	run(seedDir, "push", "-q", "origin", otherBranch)

	run("", "clone", "-q", "-b", mainBranch, bareDir, checkoutDir)
	return checkoutDir, bareDir
}

func doProjectGitStatusRequest(t *testing.T, allowedRoots []string, repoPath string, refreshRemote ...bool) *httptest.ResponseRecorder {
	t.Helper()
	requestURL := "/v1/project-git-status?repo_path=" + url.QueryEscape(repoPath)
	if len(refreshRemote) > 0 && refreshRemote[0] {
		requestURL += "&refresh_remote=1"
	}
	req := httptest.NewRequest(http.MethodGet, requestURL, nil)
	rec := httptest.NewRecorder()
	handleProjectGitStatus(rec, req, allowedRoots)
	return rec
}

func doProjectCheckoutRequest(t *testing.T, allowedRoots []string, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/project-checkout", strings.NewReader(body))
	rec := httptest.NewRecorder()
	handleProjectCheckout(rec, req, allowedRoots)
	return rec
}

func TestHandleProjectGitStatus_CleanRepoReportsNotDirty(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")

	rec := doProjectGitStatusRequest(t, []string{filepath.Dir(checkoutDir)}, checkoutDir)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"dirty":false`) {
		t.Fatalf("body = %s, want dirty:false", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"has_commits":true`) {
		t.Fatalf("body = %s, want has_commits:true for a repository with a commit", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"branch":"main"`) {
		t.Fatalf("body = %s, want branch:main", rec.Body.String())
	}
	var status projectGitStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if len(status.Branches) == 0 || status.Branches[0] != "main" {
		t.Fatalf("branches = %v, want main as the first sorted branch", status.Branches)
	}
}

func TestHandleProjectGitStatus_ListsLocalAndOriginBranchesSortedAndUnique(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")

	rec := doProjectGitStatusRequest(t, []string{filepath.Dir(checkoutDir)}, checkoutDir)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var status projectGitStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	want := []string{"main", "room-server-1"}
	if len(status.Branches) != len(want) {
		t.Fatalf("branches = %v, want %v", status.Branches, want)
	}
	for index, branch := range want {
		if status.Branches[index] != branch {
			t.Fatalf("branches = %v, want sorted unique list %v", status.Branches, want)
		}
	}
}

func TestHandleProjectGitStatus_ListsOnlyCheckoutAcceptedBranches(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "feature/foo+bar")
	addInvalidBranch := exec.Command("git", "-C", checkoutDir, "update-ref", "refs/heads/-leading", "HEAD")
	if out, err := addInvalidBranch.CombinedOutput(); err != nil {
		t.Fatalf("git update-ref: %v (%s)", err, out)
	}

	rec := doProjectGitStatusRequest(t, []string{filepath.Dir(checkoutDir)}, checkoutDir)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var status projectGitStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if !containsProjectBranch(status.Branches, "main") {
		t.Fatalf("branches = %v, want valid main branch", status.Branches)
	}
	for _, invalid := range []string{"feature/foo+bar", "-leading"} {
		if containsProjectBranch(status.Branches, invalid) {
			t.Fatalf("branches = %v, must omit checkout-rejected branch %q", status.Branches, invalid)
		}
	}

	checkout := doProjectCheckoutRequest(t, []string{filepath.Dir(checkoutDir)}, `{
		"repo_path": "`+checkoutDir+`", "branch": "feature/foo+bar"
	}`)
	if checkout.Code != http.StatusBadRequest {
		t.Fatalf("checkout status = %d, body = %s, want 400 for a branch rejected by the checkout rules", checkout.Code, checkout.Body.String())
	}
}

func TestHandleProjectGitStatus_RefreshRemoteFindsBranchPushedAfterClone(t *testing.T) {
	checkoutDir, bareDir := initCheckoutTestRepo(t, "main", "room-server-1")
	publisherDir := filepath.Join(t.TempDir(), "publisher")
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	runGit("", "clone", "-q", "-b", "main", bareDir, publisherDir)
	runGit(publisherDir, "checkout", "-q", "-b", "pushed-after-clone")
	runGit(publisherDir, "push", "-q", "origin", "pushed-after-clone")

	staleRec := doProjectGitStatusRequest(t, []string{filepath.Dir(checkoutDir)}, checkoutDir)
	if strings.Contains(staleRec.Body.String(), "pushed-after-clone") {
		t.Fatalf("unrefreshed status unexpectedly contains the newly pushed branch: %s", staleRec.Body.String())
	}

	refreshedRec := doProjectGitStatusRequest(t, []string{filepath.Dir(checkoutDir)}, checkoutDir, true)
	if refreshedRec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", refreshedRec.Code, refreshedRec.Body.String())
	}
	var status projectGitStatusResponse
	if err := json.Unmarshal(refreshedRec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if !containsProjectBranch(status.Branches, "pushed-after-clone") {
		t.Fatalf("branches = %v, want pushed-after-clone after remote refresh", status.Branches)
	}
}

func TestHandleProjectGitStatus_RemoteRefreshFailureStillReturnsStatus(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")
	cmd := exec.Command("git", "-C", checkoutDir, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing-origin.git"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git remote set-url: %v (%s)", err, out)
	}

	rec := doProjectGitStatusRequest(t, []string{filepath.Dir(checkoutDir)}, checkoutDir, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s, want status despite fetch failure", rec.Code, rec.Body.String())
	}
	var status projectGitStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.RemoteRefreshError == "" {
		t.Fatalf("remote_refresh_error = %q, want fetch failure message", status.RemoteRefreshError)
	}
}

func TestHandleProjectGitStatus_UntrackedLineCountsRespectTotalReadBudget(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")
	previousBudget := maxUntrackedReadBytes
	maxUntrackedReadBytes = 4
	defer func() { maxUntrackedReadBytes = previousBudget }()
	for name, content := range map[string]string{"a-new.txt": "one\n", "b-new.txt": "two\n"} {
		if err := os.WriteFile(filepath.Join(checkoutDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	rec := doProjectGitStatusRequest(t, []string{filepath.Dir(checkoutDir)}, checkoutDir)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var status projectGitStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if !status.LineCountsTruncated {
		t.Fatal("line_counts_truncated = false, want true after the total read budget is consumed")
	}
	if status.Insertions != 1 {
		t.Fatalf("insertions = %d, want only the first file counted", status.Insertions)
	}
	if len(status.FileStats) != 2 || status.FileStats[0].Path != "a-new.txt" || status.FileStats[0].Insertions != 1 ||
		status.FileStats[1].Path != "b-new.txt" || status.FileStats[1].Insertions != 0 {
		t.Fatalf("file stats = %+v, want only a-new.txt counted within budget", status.FileStats)
	}
}

func TestHandleProjectGitStatus_ReportsLargeUntrackedTextLineCountTruncation(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")
	content := strings.Repeat("line\n", maxUntrackedFileBytes/len("line\n")+1)
	if err := os.WriteFile(filepath.Join(checkoutDir, "large.txt"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkoutDir, "z-small.txt"), []byte("small\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := doProjectGitStatusRequest(t, []string{filepath.Dir(checkoutDir)}, checkoutDir)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var status projectGitStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if !status.LineCountsTruncated {
		t.Fatal("line_counts_truncated = false, want true for an oversized untracked text file")
	}
	fileInsertions := make(map[string]int, len(status.FileStats))
	for _, file := range status.FileStats {
		fileInsertions[file.Path] = file.Insertions
	}
	if status.Insertions != 1 || fileInsertions["large.txt"] != 0 || fileInsertions["z-small.txt"] != 1 {
		t.Fatalf("status additions = %d, file stats = %+v, want oversized file skipped and following small file counted", status.Insertions, status.FileStats)
	}
}

func TestHandleProjectGitStatus_ReportsNumstatAndUntrackedText(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")
	trackedPath := filepath.Join(checkoutDir, "a.txt")
	if err := os.WriteFile(trackedPath, []byte("two\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	add := exec.Command("git", "-C", checkoutDir, "add", "a.txt")
	if out, err := add.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v (%s)", err, out)
	}
	if err := os.WriteFile(trackedPath, []byte("two\nthree\nlocal"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkoutDir, "new.txt"), []byte("one\ntwo"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := doProjectGitStatusRequest(t, []string{filepath.Dir(checkoutDir)}, checkoutDir)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var status projectGitStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.Insertions != 5 || status.Deletions != 1 {
		t.Fatalf("numstat = +%d -%d, want +5 -1", status.Insertions, status.Deletions)
	}
	if status.DirtyFileCount != 2 || len(status.FileStats) != 2 {
		t.Fatalf("dirty count/stats = %d/%d, want 2/2", status.DirtyFileCount, len(status.FileStats))
	}
	if status.FileStats[1].Path != "new.txt" || status.FileStats[1].Insertions != 2 {
		t.Fatalf("untracked stat = %+v, want new.txt with 2 insertions", status.FileStats[1])
	}
}

func TestHandleProjectGitStatus_ReportsNumstatForStagedRenameWithWorkingTreeEdit(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")
	runGit := func(args ...string) {
		t.Helper()
		commandArgs := append([]string{"-C", checkoutDir}, args...)
		cmd := exec.Command("git", commandArgs...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	original := "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\n"
	if err := os.WriteFile(filepath.Join(checkoutDir, "a.txt"), []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "a.txt")
	runGit("commit", "-q", "-m", "expand source")
	runGit("mv", "a.txt", "renamed.txt")
	if err := os.WriteFile(filepath.Join(checkoutDir, "renamed.txt"), []byte(strings.Replace(original, "five", "fifth", 1)), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := doProjectGitStatusRequest(t, []string{filepath.Dir(checkoutDir)}, checkoutDir)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var status projectGitStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.DirtyFileCount != 1 || len(status.DirtyFiles) != 1 || !strings.Contains(status.DirtyFiles[0], "a.txt -> renamed.txt") {
		t.Fatalf("dirty status = %d/%v, want one rename from a.txt to renamed.txt", status.DirtyFileCount, status.DirtyFiles)
	}
	for _, stat := range status.FileStats {
		if stat.Path == "renamed.txt" {
			if stat.Insertions == 0 || stat.Deletions == 0 {
				t.Fatalf("renamed file stats = %+v, want nonzero insertions and deletions", stat)
			}
			return
		}
	}
	t.Fatalf("file stats = %+v, want renamed.txt", status.FileStats)
}

func TestHandleProjectGitStatus_StreamsAndCapsDirtyFileLists(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")
	for index := 0; index <= maxDirtyFiles; index++ {
		name := fmt.Sprintf("dirty-%03d.txt", index)
		if err := os.WriteFile(filepath.Join(checkoutDir, name), []byte("new\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	rec := doProjectGitStatusRequest(t, []string{filepath.Dir(checkoutDir)}, checkoutDir)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var status projectGitStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if !status.Dirty || status.DirtyFileCount != maxDirtyFiles+1 {
		t.Fatalf("dirty/count = %t/%d, want true/%d", status.Dirty, status.DirtyFileCount, maxDirtyFiles+1)
	}
	if len(status.DirtyFiles) != maxDirtyFiles || len(status.FileStats) != maxDirtyFiles {
		t.Fatalf("listed/stats = %d/%d, want %d/%d", len(status.DirtyFiles), len(status.FileStats), maxDirtyFiles, maxDirtyFiles)
	}
	if !status.DirtyFilesTruncated || !status.FileStatsTruncated {
		t.Fatalf("truncated = %t/%t, want true/true", status.DirtyFilesTruncated, status.FileStatsTruncated)
	}
	if !strings.Contains(status.DirtyFiles[0], "dirty-000.txt") {
		t.Fatalf("first dirty file = %q, want dirty-000.txt", status.DirtyFiles[0])
	}
}

func TestHandleProjectGitStatus_BranchLimitKeepsCurrentAndRemoteOnlyBranches(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")
	head, err := exec.Command("git", "-C", checkoutDir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("git rev-parse HEAD: %v", err)
	}
	var updates strings.Builder
	for index := 0; index < 250; index++ {
		fmt.Fprintf(&updates, "create refs/heads/local-%03d %s\n", index, strings.TrimSpace(string(head)))
	}
	for index := 0; index < 50; index++ {
		fmt.Fprintf(&updates, "create refs/remotes/origin/remote-%03d %s\n", index, strings.TrimSpace(string(head)))
	}
	cmd := exec.Command("git", "-C", checkoutDir, "update-ref", "--stdin")
	cmd.Stdin = strings.NewReader(updates.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git update-ref: %v (%s)", err, out)
	}

	rec := doProjectGitStatusRequest(t, []string{filepath.Dir(checkoutDir)}, checkoutDir)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var status projectGitStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if len(status.Branches) != maxProjectBranches || !status.BranchesTruncated {
		t.Fatalf("branch count/truncated = %d/%t, want %d/true", len(status.Branches), status.BranchesTruncated, maxProjectBranches)
	}
	if status.Branches[0] != "main" {
		t.Fatalf("first branch = %q, want current branch main", status.Branches[0])
	}
	for index := 0; index < 50; index++ {
		branch := fmt.Sprintf("remote-%03d", index)
		if !containsProjectBranch(status.Branches, branch) {
			t.Fatalf("branches = %v, want remote-only branch %q retained", status.Branches, branch)
		}
	}
}

func TestHandleProjectGitStatus_UnbornBranchReturnsZeroDiff(t *testing.T) {
	repoPath := t.TempDir()
	cmd := exec.Command("git", "init", "-q", "-b", "main", repoPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, out)
	}
	rec := doProjectGitStatusRequest(t, []string{filepath.Dir(repoPath)}, repoPath)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var status projectGitStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.Insertions != 0 || status.Deletions != 0 {
		t.Fatalf("unborn diff = +%d -%d, want zero", status.Insertions, status.Deletions)
	}
	if status.Branch != "main" {
		t.Fatalf("unborn branch = %q, want main", status.Branch)
	}
	if status.HasCommits {
		t.Fatal("has_commits = true, want false for an unborn branch")
	}
	if !strings.Contains(rec.Body.String(), `"has_commits":false`) {
		t.Fatalf("body = %s, want has_commits:false for a repository without commits", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"branches":[]`) {
		t.Fatalf("body = %s, want branches:[] for a repository without commits", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"file_stats":[]`) {
		t.Fatalf("body = %s, want file_stats:[] for a repository without commits", rec.Body.String())
	}
}

func TestHandleProjectGitStatus_UnbornBranchNumstatUsesWorkingTree(t *testing.T) {
	repoPath := t.TempDir()
	cmd := exec.Command("git", "init", "-q", "-b", "main", repoPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, out)
	}
	filePath := filepath.Join(repoPath, "staged.txt")
	if err := os.WriteFile(filePath, []byte("first\nsecond\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	add := exec.Command("git", "-C", repoPath, "add", "staged.txt")
	if out, err := add.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v (%s)", err, out)
	}
	if err := os.WriteFile(filePath, []byte("first\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := doProjectGitStatusRequest(t, []string{filepath.Dir(repoPath)}, repoPath)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var status projectGitStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.Insertions != 1 || status.Deletions != 0 {
		t.Fatalf("unborn diff = +%d -%d, want +1 -0", status.Insertions, status.Deletions)
	}
}

func TestHandleProjectGitStatus_ReportsUntrackedFilesWhenGitConfigHidesThem(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")
	config := exec.Command("git", "-C", checkoutDir, "config", "status.showUntrackedFiles", "no")
	if out, err := config.CombinedOutput(); err != nil {
		t.Fatalf("git config: %v (%s)", err, out)
	}
	if err := os.WriteFile(filepath.Join(checkoutDir, "hidden.txt"), []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := doProjectGitStatusRequest(t, []string{filepath.Dir(checkoutDir)}, checkoutDir)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var status projectGitStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if !status.Dirty || len(status.DirtyFiles) != 1 || !strings.Contains(status.DirtyFiles[0], "hidden.txt") {
		t.Fatalf("dirty/files = %t/%v, want true and hidden.txt", status.Dirty, status.DirtyFiles)
	}

	checkout := doProjectCheckoutRequest(t, []string{filepath.Dir(checkoutDir)}, `{
		"repo_path": "`+checkoutDir+`", "branch": "room-server-1"
	}`)
	if checkout.Code != http.StatusConflict {
		t.Fatalf("checkout status = %d, body = %s, want 409 for hidden untracked file", checkout.Code, checkout.Body.String())
	}
}

func TestHandleProjectGitStatus_ReportsUncommittedChangesAsDirty(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")
	if err := os.WriteFile(filepath.Join(checkoutDir, "a.txt"), []byte("uncommitted local edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := doProjectGitStatusRequest(t, []string{filepath.Dir(checkoutDir)}, checkoutDir)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"dirty":true`) {
		t.Fatalf("body = %s, want dirty:true", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "a.txt") {
		t.Fatalf("body = %s, want a.txt listed as a dirty file", rec.Body.String())
	}
}

func TestHandleProjectGitStatus_RejectsMissingRepoPath(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/v1/project-git-status", nil)
	rec := httptest.NewRecorder()
	handleProjectGitStatus(rec, req, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestHandleProjectGitStatus_RejectsPathOutsideAllowedRoots(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")
	otherRoot := t.TempDir()

	rec := doProjectGitStatusRequest(t, []string{otherRoot}, checkoutDir)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s, want 400", rec.Code, rec.Body.String())
	}
}

func TestHandleProjectGitStatus_RejectsPOST(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/project-git-status", nil)
	rec := httptest.NewRecorder()
	handleProjectGitStatus(rec, req, nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestHandleProjectCheckout_FetchesAndChecksOutACleanRepo(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")
	statusRec := doProjectGitStatusRequest(t, []string{filepath.Dir(checkoutDir)}, checkoutDir)
	var status projectGitStatusResponse
	if err := json.Unmarshal(statusRec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if statusRec.Code != http.StatusOK || !containsProjectBranch(status.Branches, "room-server-1") {
		t.Fatalf("branch status = %d/%v, origin-only branch should be listed", statusRec.Code, status.Branches)
	}

	rec := doProjectCheckoutRequest(t, []string{filepath.Dir(checkoutDir)}, `{
		"repo_path": "`+checkoutDir+`", "branch": "room-server-1"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	out, err := exec.Command("git", "-C", checkoutDir, "rev-parse", "--abbrev-ref", "HEAD").CombinedOutput()
	if err != nil {
		t.Fatalf("git rev-parse: %v (%s)", err, out)
	}
	if strings.TrimSpace(string(out)) != "room-server-1" {
		t.Fatalf("HEAD branch = %q, want room-server-1", strings.TrimSpace(string(out)))
	}
	content, err := os.ReadFile(filepath.Join(checkoutDir, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "v2 from server task\n" {
		t.Fatalf("a.txt = %q, want the server task's content", content)
	}
}

func TestHandleProjectCheckout_ChecksOutLocalOnlyBranch(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")
	createBranch := exec.Command("git", "-C", checkoutDir, "branch", "local-only")
	if out, err := createBranch.CombinedOutput(); err != nil {
		t.Fatalf("git branch: %v (%s)", err, out)
	}
	setCheckoutOriginUnavailable(t, checkoutDir)

	statusRec := doProjectGitStatusRequest(t, []string{filepath.Dir(checkoutDir)}, checkoutDir)
	var status projectGitStatusResponse
	if err := json.Unmarshal(statusRec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if statusRec.Code != http.StatusOK || !containsProjectBranch(status.Branches, "local-only") {
		t.Fatalf("branch status = %d/%v, local-only branch should be listed", statusRec.Code, status.Branches)
	}

	rec := doProjectCheckoutRequest(t, []string{filepath.Dir(checkoutDir)}, `{
		"repo_path": "`+checkoutDir+`", "branch": "local-only"
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s, want local-only checkout success", rec.Code, rec.Body.String())
	}

	branch, err := exec.Command("git", "-C", checkoutDir, "rev-parse", "--abbrev-ref", "HEAD").CombinedOutput()
	if err != nil || strings.TrimSpace(string(branch)) != "local-only" {
		t.Fatalf("HEAD branch = %q, err = %v, want local-only", strings.TrimSpace(string(branch)), err)
	}
}

func TestHandleProjectCheckout_Returns502WhenKnownOriginBranchCannotBeFetched(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")
	setCheckoutOriginUnavailable(t, checkoutDir)

	rec := doProjectCheckoutRequest(t, []string{filepath.Dir(checkoutDir)}, `{
		"repo_path": "`+checkoutDir+`", "branch": "main"
	}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, body = %s, want 502 when a known origin branch cannot be fetched", rec.Code, rec.Body.String())
	}
}

func setCheckoutOriginUnavailable(t *testing.T, checkoutDir string) {
	t.Helper()
	missingOrigin := filepath.Join(t.TempDir(), "missing-origin.git")
	cmd := exec.Command("git", "-C", checkoutDir, "remote", "set-url", "origin", missingOrigin)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git remote set-url: %v (%s)", err, out)
	}
}

func containsProjectBranch(branches []string, target string) bool {
	for _, branch := range branches {
		if branch == target {
			return true
		}
	}
	return false
}

// Amadeus#27 6f: the whole point of this endpoint - a dirty working tree
// must NEVER be silently overwritten by a checkout, even if the target
// branch would otherwise apply cleanly.
func TestHandleProjectCheckout_RefusesWhenWorkingTreeIsDirty(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")
	if err := os.WriteFile(filepath.Join(checkoutDir, "uncommitted.txt"), []byte("do not lose me\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := doProjectCheckoutRequest(t, []string{filepath.Dir(checkoutDir)}, `{
		"repo_path": "`+checkoutDir+`", "branch": "room-server-1"
	}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, body = %s, want 409 for a dirty working tree", rec.Code, rec.Body.String())
	}

	out, err := exec.Command("git", "-C", checkoutDir, "rev-parse", "--abbrev-ref", "HEAD").CombinedOutput()
	if err != nil {
		t.Fatalf("git rev-parse: %v (%s)", err, out)
	}
	if strings.TrimSpace(string(out)) != "main" {
		t.Fatalf("HEAD branch = %q, checkout must not have happened", strings.TrimSpace(string(out)))
	}
	if _, err := os.Stat(filepath.Join(checkoutDir, "uncommitted.txt")); err != nil {
		t.Fatalf("uncommitted.txt was lost: %v", err)
	}
}

func TestHandleProjectCheckout_RejectsAFlagLikeBranchValue(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")

	rec := doProjectCheckoutRequest(t, []string{filepath.Dir(checkoutDir)}, `{
		"repo_path": "`+checkoutDir+`", "branch": "--upload-pack=touch /tmp/pwned"
	}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s, want 400 for a flag-like branch value", rec.Code, rec.Body.String())
	}
}

func TestHandleProjectCheckout_SurfacesAFetchFailureForANonexistentBranch(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")

	rec := doProjectCheckoutRequest(t, []string{filepath.Dir(checkoutDir)}, `{
		"repo_path": "`+checkoutDir+`", "branch": "never-pushed-branch"
	}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, body = %s, want 502 for a branch that was never pushed", rec.Code, rec.Body.String())
	}
}

func TestHandleProjectCheckout_RejectsMissingParams(t *testing.T) {
	rec := doProjectCheckoutRequest(t, nil, `{"repo_path": "/tmp/x"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for missing branch", rec.Code)
	}
}

func TestHandleProjectCheckout_RejectsPathOutsideAllowedRoots(t *testing.T) {
	checkoutDir, _ := initCheckoutTestRepo(t, "main", "room-server-1")
	otherRoot := t.TempDir()

	rec := doProjectCheckoutRequest(t, []string{otherRoot}, `{
		"repo_path": "`+checkoutDir+`", "branch": "room-server-1"
	}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s, want 400", rec.Code, rec.Body.String())
	}
}

func TestHandleProjectCheckout_RejectsGET(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/v1/project-checkout", nil)
	rec := httptest.NewRecorder()
	handleProjectCheckout(rec, req, nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}
