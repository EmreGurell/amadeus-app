//go:build !windows

package httpapi

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/checkpoint"
	"amadeus/internal/harness/engine"
)

const secretContent = "GIZLI-ICERIK-9f3a"

func checkpointFixture(t *testing.T) *harnessFixture {
	t.Helper()
	f := newHarnessFixture(t, (&fakeOllama{}).start(t))
	store, err := checkpoint.Open(filepath.Join(t.TempDir(), "checkpoints"))
	if err != nil {
		t.Fatal(err)
	}
	f.deps.Engine.Checkpoints = store
	return f
}

func listCheckpoints(t *testing.T, f *harnessFixture, session string) checkpointListResponse {
	t.Helper()
	rec := f.do(t, http.MethodGet, "/v1/harness/sessions/"+url.PathEscape(session)+"/checkpoints", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body.String())
	}
	var out checkpointListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rec.Body.String(), secretContent) {
		t.Fatalf("list carries file content: %s", rec.Body.String())
	}
	return out
}

func restorePath(session, turn string) string {
	return "/v1/harness/sessions/" + url.PathEscape(session) + "/checkpoints/" + url.PathEscape(turn) + "/restore"
}

// A Write through /v1/mcp (the bridge Claude Code / Codex use) is listed and
// undone through the gateway; the answers name paths and counts, never
// content; a conflict is 409 and changes nothing until forced.
func TestHarnessCheckpointsListAndRestoreThroughTheBridge(t *testing.T) {
	f := checkpointFixture(t)
	existing := filepath.Join(f.workDir, "var.txt")
	if err := os.WriteFile(existing, []byte(secretContent+" eski\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if text, isErr := approvedCall(t, f, "kopru-1", 1, "Write", map[string]any{"path": "yeni.txt", "content": secretContent + " yeni\n"}); isErr {
		t.Fatalf("Write new = %q", text)
	}
	if text, isErr := approvedCall(t, f, "kopru-1", 2, "Write", map[string]any{"path": "var.txt", "content": secretContent + " üzerine\n"}); isErr {
		t.Fatalf("Write over = %q", text)
	}

	list := listCheckpoints(t, f, "kopru-1")
	if len(list.Checkpoints) != 1 || list.Checkpoints[0].FileCount != 2 || list.Checkpoints[0].Status != checkpoint.StatusActive {
		t.Fatalf("list = %+v", list)
	}
	turn := list.Checkpoints[0].TurnID
	t.Logf("GET checkpoints: %+v", list)

	// Changed behind the tool's back: 409, nothing touched.
	if err := os.WriteFile(existing, []byte("elle değişti\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := f.do(t, http.MethodPost, restorePath("kopru-1", turn), `{}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("conflict = %d %s", rec.Code, rec.Body.String())
	}
	t.Logf("409: %s", rec.Body.String())
	var conflict checkpointRestoreResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &conflict); err != nil {
		t.Fatal(err)
	}
	if conflict.Error == "" || conflict.Applied || len(conflict.Conflicts) != 1 || conflict.Conflicts[0].Path == "" {
		t.Fatalf("conflict body = %s", rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(f.workDir, "yeni.txt")); err != nil {
		t.Fatal("a refused restore deleted the new file")
	}

	rec = f.do(t, http.MethodPost, restorePath("kopru-1", turn), `{"force":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("forced = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), secretContent) {
		t.Fatalf("restore answer carries file content: %s", rec.Body.String())
	}
	t.Logf("200 force: %s", rec.Body.String())
	var rep checkpointRestoreResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if !rep.Applied || len(rep.Restored) != 1 || len(rep.Deleted) != 1 || rep.RestoreID == "" || rep.Note == "" {
		t.Fatalf("report = %s", rec.Body.String())
	}
	if got, _ := os.ReadFile(existing); string(got) != secretContent+" eski\n" {
		t.Fatalf("var.txt = %q", got)
	}
	if _, err := os.Stat(filepath.Join(f.workDir, "yeni.txt")); !os.IsNotExist(err) {
		t.Fatal("new file kept")
	}

	// Twice: 409. Unknown session / turn: 404.
	if rec := f.do(t, http.MethodPost, restorePath("kopru-1", turn), ``); rec.Code != http.StatusConflict {
		t.Fatalf("second restore = %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.do(t, http.MethodPost, restorePath("yok", turn), ``); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown session = %d", rec.Code)
	}
	if rec := f.do(t, http.MethodPost, restorePath("kopru-1", "yok"), ``); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown turn = %d", rec.Code)
	}
	if rec := f.do(t, http.MethodPost, restorePath("kopru-1", turn), `{"force":"evet"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad body = %d", rec.Code)
	}
	if rec := f.do(t, http.MethodPost, restorePath("kopru-1", turn), `{"zorla":true}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field = %d", rec.Code)
	}
	if rec := f.do(t, http.MethodGet, restorePath("kopru-1", turn), ``); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET restore = %d", rec.Code)
	}
	if rec := f.do(t, http.MethodPost, "/v1/harness/sessions/kopru-1/checkpoints", ``); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST list = %d", rec.Code)
	}
	// An unknown session lists nothing.
	if got := listCheckpoints(t, f, "hiç-yok"); len(got.Checkpoints) != 0 {
		t.Fatalf("unknown session list = %+v", got)
	}
	// The restore is listed and can be undone in turn.
	list = listCheckpoints(t, f, "kopru-1")
	if len(list.Checkpoints) != 2 || list.Checkpoints[0].Kind != checkpoint.KindRestore || list.Checkpoints[1].Status != checkpoint.StatusRestored {
		t.Fatalf("after restore = %+v", list)
	}
	if rec := f.do(t, http.MethodPost, restorePath("kopru-1", rep.RestoreID), `{"force":false}`); rec.Code != http.StatusOK {
		t.Fatalf("undo the undo = %d %s", rec.Code, rec.Body.String())
	}
	if got, _ := os.ReadFile(filepath.Join(f.workDir, "yeni.txt")); string(got) != secretContent+" yeni\n" {
		t.Fatalf("redo yeni.txt = %q", got)
	}
}

func TestHarnessCheckpointRestoreRefusedWhileATurnRuns(t *testing.T) {
	f := checkpointFixture(t)
	rec := f.deps.Engine.Checkpoints.Recorder("koşan", "t1")
	p := filepath.Join(f.workDir, "a.txt")
	done := rec.Before(p)
	_ = os.WriteFile(p, []byte("x"), 0o644)
	done([]byte("x"), true)

	if !f.deps.startSession("koşan") {
		t.Fatal("startSession")
	}
	if r := f.do(t, http.MethodPost, restorePath("koşan", "t1"), ``); r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "süren bir tur") {
		t.Fatalf("busy = %d %s", r.Code, r.Body.String())
	}
	f.deps.finishSession("koşan")
	if r := f.do(t, http.MethodPost, restorePath("koşan", "t1"), ``); r.Code != http.StatusOK {
		t.Fatalf("after the turn = %d %s", r.Code, r.Body.String())
	}
}

// Same bearer auth as every /v1/harness route; 503 without a store.
func TestHarnessCheckpointsAuthAndConfiguration(t *testing.T) {
	store, err := checkpoint.Open(filepath.Join(t.TempDir(), "checkpoints"))
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, nil, "dogru-token", nil, nil, nil, nil, nil, nil, NewHarnessDeps(&engine.Deps{Checkpoints: store}, nil, nil, nil))
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/v1/harness/sessions/s/checkpoints"},
		{http.MethodPost, restorePath("s", "t")},
	} {
		for _, header := range []map[string]string{nil, {"Authorization": "Bearer yanlis"}} {
			if rec := doRequest(t, h, c.method, c.path, "", header); rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s %s %v = %d, want 401", c.method, c.path, header, rec.Code)
			}
		}
	}
	ok := map[string]string{"Authorization": "Bearer dogru-token"}
	if rec := doRequest(t, h, http.MethodGet, "/v1/harness/sessions/s/checkpoints", "", ok); rec.Code != http.StatusOK {
		t.Fatalf("authorized list = %d %s", rec.Code, rec.Body.String())
	}

	off := NewHandler(nil, nil, "", nil, nil, nil, nil, nil, nil, NewHarnessDeps(&engine.Deps{}, nil, nil, nil))
	if rec := doRequest(t, off, http.MethodGet, "/v1/harness/sessions/s/checkpoints", "", nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("without a store = %d", rec.Code)
	}
	if rec := doRequest(t, off, http.MethodPost, restorePath("s", "t"), "", nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("restore without a store = %d", rec.Code)
	}
}
