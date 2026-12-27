package httpapi

// H8.5a: continuing a Claude Code terminal chat. Fixtures are written here;
// no real session file or account directory is read.

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/claudesessions"
)

const (
	csID1 = "11111111-1111-4111-8111-111111111111"
	csID2 = "22222222-2222-4222-8222-222222222222"
)

type csFixture struct {
	t       *testing.T
	h       http.Handler
	root    string // the terminal's projects folder
	base    string // accounts config base dir
	work    string // an allowed folder
	table   *accounts.Table
	src     string
	srcData []byte
	logs    *bytes.Buffer
}

func csLine(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

func newCSFixture(t *testing.T, opts ...HandlerOption) *csFixture {
	t.Helper()
	f := &csFixture{t: t, root: t.TempDir(), work: t.TempDir(), logs: &bytes.Buffer{}}
	log.SetOutput(f.logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	auth := testAccountAuthDeps(t)
	f.base = auth.ConfigBaseDir
	f.table = accounts.New()
	for _, a := range []accounts.Account{
		{ID: "claude-1", Brand: "claude", Command: "claude", Active: true},
		{ID: "claude-off", Brand: "claude", Command: "claude", Active: false},
		{ID: "codex-1", Brand: "codex", Command: "codex", Active: true},
		{ID: "claude-key", Brand: "claude", Command: "claude", Active: true, Auth: accounts.AuthAPIKey, SecretRef: "k"},
		{ID: "claude-nologin", Brand: "claude", Command: "claude", Active: true},
	} {
		if err := f.table.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"claude-1", "claude-off", "codex-1", "claude-key"} {
		if err := os.MkdirAll(filepath.Join(f.base, id), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.src = filepath.Join(f.root, "-proj", csID1+".jsonl")
	f.srcData = append(csLine(t, map[string]any{"type": "user", "uuid": "u1", "parentUuid": nil, "cwd": f.work,
		"message": map[string]any{"role": "user", "content": "gizli başlık istemi"}}),
		csLine(t, map[string]any{"type": "assistant", "uuid": "a1", "parentUuid": "u1", "cwd": f.work,
			"message": map[string]any{"role": "assistant", "model": "claude-test-1", "content": []any{map[string]any{"type": "text", "text": "cevap metni"}}}})...)
	if err := os.MkdirAll(filepath.Dir(f.src), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.src, f.srcData, 0o600); err != nil {
		t.Fatal(err)
	}
	all := append([]HandlerOption{WithClaudeImport(claudesessions.New(f.root)), WithAllowedWorkdirRoots([]string{f.work})}, opts...)
	f.h = NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t), nil,
		testRoomsDeps(t), testSkillsDeps(t), f.table, auth, nil, all...)
	return f
}

func (f *csFixture) importReq(id, body string, headers map[string]string) (int, map[string]any) {
	f.t.Helper()
	rec := doRequest(f.t, f.h, http.MethodPost, "/v1/claude-sessions/"+id+"/import", body, headers)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func canonical(t *testing.T, p string) string {
	t.Helper()
	c, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestClaudeImportOffMeansNoRoutesAndNoCapability(t *testing.T) {
	h := cliUpdatesHandler(t, "")
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/v1/claude-sessions"},
		{http.MethodPost, "/v1/claude-sessions/" + csID1 + "/import"},
	} {
		if rec := doRequest(t, h, c.method, c.path, `{}`, nil); rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s: %d, want 404", c.method, c.path, rec.Code)
		}
	}
	if rec := doRequest(t, h, http.MethodGet, "/v1/meta", "", nil); strings.Contains(rec.Body.String(), claudeImportCapability) {
		t.Fatalf("capability offered while off: %s", rec.Body)
	}
	f := newCSFixture(t)
	if rec := doRequest(t, f.h, http.MethodGet, "/v1/meta", "", nil); !strings.Contains(rec.Body.String(), `"chat.claude_import"`) {
		t.Fatalf("capability missing while on: %s", rec.Body)
	}
}

func TestClaudeSessionsListIsOwnerOnly(t *testing.T) {
	f := newCSFixture(t)
	rec := doRequest(t, f.h, http.MethodGet, "/v1/claude-sessions", "", map[string]string{deviceIDHeader: "phone-1"})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "owner_only") {
		t.Fatalf("device: %d %s", rec.Code, rec.Body)
	}
	if rec := doRequest(t, f.h, http.MethodGet, "/v1/claude-sessions", "", map[string]string{deviceIDHeader: "bad id!"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed device id: %d", rec.Code)
	}
	if code, out := f.importReq(csID1, `{"account_id":"claude-1"}`, map[string]string{deviceIDHeader: "phone-1"}); code != http.StatusForbidden || out["code"] != "owner_only" {
		t.Fatalf("import by a device: %d %v", code, out)
	}
	if entries, _ := os.ReadDir(filepath.Join(f.base, "claude-1")); len(entries) != 0 {
		t.Fatal("a refused import wrote something")
	}
	guarded := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "tok", testMemDeps(t), nil,
		testRoomsDeps(t), testSkillsDeps(t), f.table, testAccountAuthDeps(t), nil, WithClaudeImport(claudesessions.New(f.root)))
	if rec := doRequest(t, guarded, http.MethodGet, "/v1/claude-sessions", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", rec.Code)
	}
}

func TestClaudeSessionsList(t *testing.T) {
	f := newCSFixture(t)
	outside := t.TempDir()
	write2 := filepath.Join(f.root, "-other", csID2+".jsonl")
	if err := os.MkdirAll(filepath.Dir(write2), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(write2, csLine(t, map[string]any{"type": "user", "uuid": "u1", "cwd": outside,
		"message": map[string]any{"role": "user", "content": "dışarıdaki klasör"}}), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(write2, old, old)

	rec := doRequest(t, f.h, http.MethodGet, "/v1/claude-sessions?limit=10", "", nil)
	var page struct {
		Sessions []struct {
			ID, Title, Workdir string
			WorkdirOK          bool   `json:"workdir_ok"`
			UpdatedAt          string `json:"updated_at"`
			SizeBytes          int64  `json:"size_bytes"`
			TooLarge           bool   `json:"too_large"`
		}
		NextCursor string `json:"next_cursor"`
		Truncated  bool
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(page.Sessions) != 2 || page.Sessions[0].ID != csID1 || page.Sessions[1].ID != csID2 {
		t.Fatalf("%+v", page.Sessions)
	}
	first, second := page.Sessions[0], page.Sessions[1]
	if first.Title != "gizli başlık istemi" || first.Workdir != f.work || !first.WorkdirOK || first.SizeBytes != int64(len(f.srcData)) || first.TooLarge {
		t.Fatalf("%+v", first)
	}
	if second.WorkdirOK {
		t.Fatalf("a folder outside the roots is not ok: %+v", second)
	}
	if _, err := time.Parse(time.RFC3339, first.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"limit=0", "limit=x", "cursor=garbage"} {
		if rec := doRequest(t, f.h, http.MethodGet, "/v1/claude-sessions?"+q, "", nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, rec.Code)
		}
	}
	if rec := doRequest(t, f.h, http.MethodGet, "/v1/claude-sessions?q=dışarıdaki", "", nil); !strings.Contains(rec.Body.String(), csID2) || strings.Contains(rec.Body.String(), csID1) {
		t.Fatalf("q: %s", rec.Body)
	}
	if rec := doRequest(t, f.h, http.MethodPost, "/v1/claude-sessions", "{}", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST list: %d", rec.Code)
	}
}

func TestClaudeSessionImportCopiesIntoTheAccount(t *testing.T) {
	f := newCSFixture(t)
	code, out := f.importReq(csID1, `{"account_id":"claude-1"}`, nil)
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	id, _ := out["cli_session_id"].(string)
	if !claudesessions.ValidID(id) || id == csID1 {
		t.Fatalf("cli_session_id %q", id)
	}
	work := canonical(t, f.work)
	if out["workdir"] != work || out["title"] != "gizli başlık istemi" || out["model"] != "claude-test-1" ||
		out["items_truncated"] != false || out["skipped_lines"] != float64(0) {
		t.Fatalf("%v", out)
	}
	items, _ := out["items"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["kind"] != "user" || items[1].(map[string]any)["text"] != "cevap metni" {
		t.Fatalf("items %v", out["items"])
	}
	enc, _ := claudesessions.EncodeWorkdir(work)
	dst := filepath.Join(f.base, "claude-1", "projects", enc, id+".jsonl")
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, f.srcData) {
		t.Fatalf("copy: %v", err)
	}
	if after, _ := os.ReadFile(f.src); !bytes.Equal(after, f.srcData) {
		t.Fatal("the terminal's file changed")
	}
}

func TestClaudeSessionImportUsesAGivenFolder(t *testing.T) {
	f := newCSFixture(t)
	other := filepath.Join(f.work, "alt")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"account_id": "claude-1", "workdir": other})
	code, out := f.importReq(csID1, string(body), nil)
	if code != 200 || out["workdir"] != canonical(t, other) {
		t.Fatalf("%d %v", code, out)
	}
}

func TestClaudeSessionImportRefusals(t *testing.T) {
	f := newCSFixture(t)
	outside := t.TempDir()
	cases := []struct {
		name, id, body string
		status         int
		code           string
	}{
		{"unknown session", csID2, `{"account_id":"claude-1"}`, 404, "not_found"},
		{"bad id", "NOT-AN-ID", `{"account_id":"claude-1"}`, 400, "invalid_id"},
		{"bad json", csID1, `{`, 400, "invalid_body"},
		{"body too large", csID1, `{"account_id":"` + strings.Repeat("a", maxClaudeImportBody) + `"}`, 413, "body_too_large"},
		{"no account", csID1, `{}`, 422, "account_invalid"},
		{"unknown account", csID1, `{"account_id":"yok"}`, 422, "account_invalid"},
		{"other brand", csID1, `{"account_id":"codex-1"}`, 422, "account_invalid"},
		{"disabled account", csID1, `{"account_id":"claude-off"}`, 422, "account_invalid"},
		{"api key account", csID1, `{"account_id":"claude-key"}`, 422, "account_invalid"},
		{"never logged in", csID1, `{"account_id":"claude-nologin"}`, 422, "account_not_logged_in"},
		{"folder outside the roots", csID1, `{"account_id":"claude-1","workdir":"` + outside + `"}`, 422, "workdir_outside_roots"},
		{"folder missing", csID1, `{"account_id":"claude-1","workdir":"` + filepath.Join(f.work, "yok") + `"}`, 422, "workdir_invalid"},
	}
	for _, c := range cases {
		code, out := f.importReq(c.id, c.body, nil)
		if code != c.status || out["code"] != c.code {
			t.Errorf("%s: %d %v, want %d %s", c.name, code, out, c.status, c.code)
		}
	}
	for _, id := range []string{"claude-1", "claude-off", "codex-1", "claude-key"} {
		if entries, _ := os.ReadDir(filepath.Join(f.base, id)); len(entries) != 0 {
			t.Errorf("%s: a refused import left %v", id, entries)
		}
	}
	if rec := doRequest(t, f.h, http.MethodGet, "/v1/claude-sessions/"+csID1+"/import", "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET import: %d", rec.Code)
	}
}

func TestClaudeSessionImportWithoutAFolderAsksForOne(t *testing.T) {
	f := newCSFixture(t)
	noCwd := filepath.Join(f.root, "-proj", csID2+".jsonl")
	if err := os.WriteFile(noCwd, csLine(t, map[string]any{"type": "user", "uuid": "u1",
		"message": map[string]any{"role": "user", "content": "klasörsüz"}}), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out := f.importReq(csID2, `{"account_id":"claude-1"}`, nil); code != 422 || out["code"] != "workdir_required" {
		t.Fatalf("%d %v", code, out)
	}
	body, _ := json.Marshal(map[string]string{"account_id": "claude-1", "workdir": f.work})
	if code, out := f.importReq(csID2, string(body), nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
}

func TestClaudeSessionImportTooLarge(t *testing.T) {
	f := newCSFixture(t)
	if err := os.Truncate(f.src, claudesessions.MaxCopyBytes+1); err != nil {
		t.Fatal(err)
	}
	if code, out := f.importReq(csID1, `{"account_id":"claude-1"}`, nil); code != 413 || out["code"] != "session_too_large" {
		t.Fatalf("%d %v", code, out)
	}
	if entries, _ := os.ReadDir(filepath.Join(f.base, "claude-1")); len(entries) != 0 {
		t.Fatal("a refused import wrote something")
	}
}

func TestClaudeSessionImportRefusesLinks(t *testing.T) {
	f := newCSFixture(t)
	// a linked source is not a session
	target := filepath.Join(t.TempDir(), "x.jsonl")
	if err := os.WriteFile(target, f.srcData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(f.root, "-proj", csID2+".jsonl")); err != nil {
		t.Fatal(err)
	}
	if code, out := f.importReq(csID2, `{"account_id":"claude-1"}`, nil); code != 404 {
		t.Fatalf("linked source: %d %v", code, out)
	}
	// a linked target folder is not written through
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(f.base, "claude-1", "projects")); err != nil {
		t.Fatal(err)
	}
	if code, out := f.importReq(csID1, `{"account_id":"claude-1"}`, nil); code != 409 || out["code"] != "target_unsafe" {
		t.Fatalf("linked target: %d %v", code, out)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("written through the link: %v", entries)
	}
}

func TestClaudeSessionsLogsHoldNoContent(t *testing.T) {
	f := newCSFixture(t)
	doRequest(t, f.h, http.MethodGet, "/v1/claude-sessions", "", nil)
	f.importReq(csID1, `{"account_id":"claude-1"}`, nil)
	f.importReq(csID1, `{"account_id":"claude-off"}`, nil)
	f.importReq(csID2, `{"account_id":"claude-1"}`, nil)
	logs := f.logs.String()
	if !strings.Contains(logs, "claude-sessions:") {
		t.Fatalf("expected log lines: %q", logs)
	}
	for _, secret := range []string{"gizli başlık", "cevap metni", f.work, canonical(t, f.work), f.root, f.base, csID1, csID2, "claude-1", "claude-off", "-proj"} {
		if strings.Contains(logs, secret) {
			t.Errorf("log has %q:\n%s", secret, logs)
		}
	}
}
