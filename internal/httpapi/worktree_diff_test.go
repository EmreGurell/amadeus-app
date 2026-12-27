package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initDiffTestRepo(t *testing.T) (dir, initialSHA string) {
	t.Helper()
	dir = t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q", "-b", "main")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")
	run("commit", "-q", "-m", "initial")
	initialSHA = run("rev-parse", "HEAD")
	return dir, initialSHA
}

func doWorktreeDiffRequest(t *testing.T, allowedRoots []string, query url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/v1/worktree-diff?"+query.Encode(), nil)
	rec := httptest.NewRecorder()
	handleWorktreeDiff(rec, req, allowedRoots)
	return rec
}

func TestHandleWorktreeDiff_ReturnsChangedFilesAndDiff(t *testing.T) {
	dir, sha := initDiffTestRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := doWorktreeDiffRequest(t, []string{filepath.Dir(dir)}, url.Values{"path": {dir}, "from": {sha}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"path":"a.txt"`) {
		t.Fatalf("body missing changed file: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "-v1") || !strings.Contains(rec.Body.String(), "+v2") {
		t.Fatalf("body missing actual diff content: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"path":"b.txt"`) {
		t.Fatalf("unchanged file listed: %s", rec.Body.String())
	}
}

func TestHandleWorktreeDiff_HandlesRenamesWithoutMisaligningLaterFiles(t *testing.T) {
	dir, sha := initDiffTestRepo(t)
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	run("mv", "a.txt", "a-renamed.txt")
	if err := os.WriteFile(filepath.Join(dir, "c.txt"), []byte("new file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")

	rec := doWorktreeDiffRequest(t, []string{filepath.Dir(dir)}, url.Values{"path": {dir}, "from": {sha}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var decoded worktreeDiffResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode response: %v (%s)", err, rec.Body.String())
	}
	// A misaligned parse would swap/garble subsequent fields - the added
	// file "c.txt" (status "A") must still show up as its OWN, correct
	// record, not as a mangled continuation of the rename's fields.
	if len(decoded.Files) != 2 {
		t.Fatalf("files = %+v, want 2 records", decoded.Files)
	}
	if decoded.Files[0].Status != "R100" || decoded.Files[0].Path != "a.txt -> a-renamed.txt" {
		t.Fatalf("rename record = %+v", decoded.Files[0])
	}
	if decoded.Files[1] != (worktreeDiffFile{Status: "A", Path: "c.txt"}) {
		t.Fatalf("record after rename = %+v, want the added file intact", decoded.Files[1])
	}
}

func TestHandleWorktreeDiff_RejectsMissingParams(t *testing.T) {
	rec := doWorktreeDiffRequest(t, nil, url.Values{"path": {"/tmp/x"}})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for missing from", rec.Code)
	}
}

// Amadeus#27 6e-2: `from` must be shaped like a real SHA - a git revision
// argument starting with "-" is parsed as a FLAG, not a revision, so a
// value like "--upload-pack=x" must be rejected outright, not passed
// through to `git diff`.
func TestHandleWorktreeDiff_RejectsAFlagLikeFromValue(t *testing.T) {
	dir, _ := initDiffTestRepo(t)
	rec := doWorktreeDiffRequest(t, []string{filepath.Dir(dir)}, url.Values{
		"path": {dir}, "from": {"--upload-pack=touch /tmp/pwned"},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s, want 400 for a flag-like from value", rec.Code, rec.Body.String())
	}
}

func TestHandleWorktreeDiff_RejectsPathOutsideAllowedRoots(t *testing.T) {
	dir, sha := initDiffTestRepo(t)
	otherRoot := t.TempDir()

	rec := doWorktreeDiffRequest(t, []string{otherRoot}, url.Values{"path": {dir}, "from": {sha}})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s, want 400 for a path outside every allowed root", rec.Code, rec.Body.String())
	}
}

func TestHandleWorktreeDiff_RejectsPOST(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/worktree-diff", nil)
	rec := httptest.NewRecorder()
	handleWorktreeDiff(rec, req, nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestHandleWorktreeDiff_TruncatesAnOversizedDiffAndSaysSo(t *testing.T) {
	dir, sha := initDiffTestRepo(t)
	big := strings.Repeat("x", maxDiffBytes+1000) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := doWorktreeDiffRequest(t, []string{filepath.Dir(dir)}, url.Values{"path": {dir}, "from": {sha}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"diff_truncated":true`) {
		t.Fatalf("body does not admit truncation: %s", rec.Body.String()[:200])
	}
}

func TestParseNameStatus_PlainRecords(t *testing.T) {
	files, truncated := parseNameStatus("M\x00a.txt\x00A\x00b.txt\x00")
	if truncated {
		t.Fatal("truncated = true, want false")
	}
	if len(files) != 2 || files[0] != (worktreeDiffFile{Status: "M", Path: "a.txt"}) || files[1] != (worktreeDiffFile{Status: "A", Path: "b.txt"}) {
		t.Fatalf("files = %+v", files)
	}
}

func TestParseNameStatus_RenameDoesNotMisalignFollowingRecords(t *testing.T) {
	files, _ := parseNameStatus("R100\x00old.txt\x00new.txt\x00A\x00added.txt\x00")
	if len(files) != 2 {
		t.Fatalf("files = %+v, want 2 records", files)
	}
	if files[0].Status != "R100" || files[0].Path != "old.txt -> new.txt" {
		t.Fatalf("rename record = %+v", files[0])
	}
	if files[1] != (worktreeDiffFile{Status: "A", Path: "added.txt"}) {
		t.Fatalf("record after rename = %+v, want the added file intact", files[1])
	}
}
