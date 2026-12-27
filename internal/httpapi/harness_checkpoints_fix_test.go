//go:build !windows

package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"amadeus/internal/harness/checkpoint"
	"amadeus/internal/taskrunner"
)

func checkpointFixtureWith(t *testing.T, ollama *fakeOllama, opts ...HandlerOption) *harnessFixture {
	t.Helper()
	f := newHarnessFixture(t, ollama.start(t), opts...)
	store, err := checkpoint.Open(filepath.Join(t.TempDir(), "checkpoints"))
	if err != nil {
		t.Fatal(err)
	}
	f.deps.Engine.Checkpoints = store
	return f
}

// approvedCallAs is approvedCall from a paired device.
func approvedCallAs(t *testing.T, f *harnessFixture, device, session string, id int, name string, args map[string]any) (string, bool) {
	t.Helper()
	done := make(chan []byte)
	go func() {
		done <- f.rpcAs(t, device, session, f.workDir, string(mcpToolCall(t, id, name, args))).Body.Bytes()
	}()
	p := waitForBrokerPending(t, f)
	if err := f.broker.Decide(p.ID, "once"); err != nil {
		t.Fatal(err)
	}
	return rpcText(t, <-done)
}

func (f *harnessFixture) doAs(t *testing.T, device, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if device != "" {
		r.Header.Set(deviceIDHeader, device)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

// The raw /v1/mcp path builds one bridge per session (internal/httpapi/
// mcp.go), so its record holds the whole session's writes, not one turn's;
// the listing says so.
func TestHarnessCheckpointsMarkRawMCPRecordsAsSessionWide(t *testing.T) {
	f := checkpointFixtureWith(t, &fakeOllama{})
	for i, name := range []string{"bir.txt", "iki.txt"} {
		if text, isErr := approvedCall(t, f, "ham-mcp", i+1, "Write", map[string]any{"path": name, "content": "x\n"}); isErr {
			t.Fatalf("Write = %q", text)
		}
	}
	rec := f.do(t, http.MethodGet, "/v1/harness/sessions/ham-mcp/checkpoints", "")
	var list checkpointListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Checkpoints) != 1 || list.Checkpoints[0].Scope != checkpoint.ScopeSession || list.Checkpoints[0].FileCount != 2 {
		t.Fatalf("list = %s", rec.Body.String())
	}
}

// A raw /v1/mcp session's records belong to the device that opened it: other
// devices neither see nor restore them; the gateway owner (no device id) may.
func TestHarnessCheckpointsFollowDeviceOwnership(t *testing.T) {
	f := checkpointFixtureWith(t, &fakeOllama{})
	if text, isErr := approvedCallAs(t, f, "telefon", "cihaz-1", 1, "Write", map[string]any{"path": "t.txt", "content": "t\n"}); isErr {
		t.Fatalf("Write = %q", text)
	}
	listPath := "/v1/harness/sessions/cihaz-1/checkpoints"
	var mine checkpointListResponse
	if rec := f.doAs(t, "telefon", http.MethodGet, listPath, ""); rec.Code != http.StatusOK {
		t.Fatalf("own list = %d", rec.Code)
	} else if err := json.Unmarshal(rec.Body.Bytes(), &mine); err != nil || len(mine.Checkpoints) != 1 {
		t.Fatalf("own list = %s", rec.Body.String())
	}
	turn := mine.Checkpoints[0].TurnID
	var other checkpointListResponse
	rec := f.doAs(t, "tablet", http.MethodGet, listPath, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &other); err != nil || rec.Code != http.StatusOK || len(other.Checkpoints) != 0 {
		t.Fatalf("another device's list = %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.doAs(t, "tablet", http.MethodPost, restorePath("cihaz-1", turn), ""); rec.Code != http.StatusForbidden {
		t.Fatalf("another device's restore = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(f.workDir, "t.txt")); err != nil {
		t.Fatal("a refused restore touched the file")
	}
	if rec := f.doAs(t, "telefon", http.MethodPost, restorePath("cihaz-1", turn), ""); rec.Code != http.StatusOK {
		t.Fatalf("own restore = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(f.workDir, "t.txt")); !os.IsNotExist(err) {
		t.Fatal("own restore did not delete the file")
	}
}

// The gateway gives a restore its allowed workdir roots: a manifest edited
// to point outside them is not written through, even forced.
func TestHarnessCheckpointRestoreStaysInsideAllowedRoots(t *testing.T) {
	f := checkpointFixtureWith(t, &fakeOllama{})
	f.handler = NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t),
		nil, testRoomsDeps(t), testSkillsDeps(t), nil, testAccountAuthDeps(t), f.deps,
		WithAllowedWorkdirRoots([]string{f.workDir}))
	if text, isErr := approvedCall(t, f, "kok-1", 1, "Write", map[string]any{"path": "a.txt", "content": "yeni\n"}); isErr {
		t.Fatalf("Write = %q", text)
	}
	outside, _ := filepath.EvalSymlinks(t.TempDir())
	victim := filepath.Join(outside, "kurban.txt")
	if err := os.WriteFile(victim, []byte("dokunma"), 0o644); err != nil {
		t.Fatal(err)
	}
	var manifests []string
	_ = filepath.Walk(f.deps.Engine.Checkpoints.Dir(), func(p string, info os.FileInfo, err error) error {
		if err == nil && info.Name() == "manifest.json" {
			manifests = append(manifests, p)
		}
		return nil
	})
	if len(manifests) != 1 {
		t.Fatalf("manifests = %v", manifests)
	}
	data, _ := os.ReadFile(manifests[0])
	var m map[string]any
	_ = json.Unmarshal(data, &m)
	m["files"].([]any)[0].(map[string]any)["path"] = victim
	turn := m["turn_id"].(string)
	data, _ = json.Marshal(m)
	if err := os.WriteFile(manifests[0], data, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(filepath.Dir(manifests[0]), "after.json"))

	rec := f.do(t, http.MethodPost, restorePath("kok-1", turn), `{"force":true}`)
	if got, _ := os.ReadFile(victim); string(got) != "dokunma" {
		t.Fatalf("restore went outside the allowed roots: %q", got)
	}
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "izinli köklerin dışında") {
		t.Fatalf("restore = %d %s", rec.Code, rec.Body.String())
	}
}

// A task runner turn (taskrunner.GatewayExecutor, native) blocks a restore of
// its session while it runs.
func TestHarnessCheckpointRestoreRefusedDuringATaskRunnerTurn(t *testing.T) {
	ollama := &fakeOllama{blockFirst: true, started: make(chan struct{}), release: make(chan struct{})}
	f := checkpointFixtureWith(t, ollama)
	t.Cleanup(ollama.unblock)
	rec := f.deps.Engine.Checkpoints.Recorder("gorev-1", "t0")
	wd, _ := filepath.EvalSymlinks(f.workDir)
	p := filepath.Join(wd, "g.txt")
	done := rec.Before(p)
	_ = os.WriteFile(p, []byte("g"), 0o644)
	done([]byte("g"), true)

	exec := &taskrunner.GatewayExecutor{Engine: f.deps.Engine, Broker: f.broker, Conversations: f.conversations, WorkDir: f.workDir}
	finished := make(chan error, 1)
	go func() {
		_, err := exec.Execute(context.Background(), taskrunner.Task{SessionID: "gorev-1", RequestedAgentID: "hera", Prompt: "selam"}, taskrunner.ApprovalHooks{})
		finished <- err
	}()
	<-ollama.started
	if r := f.do(t, http.MethodPost, restorePath("gorev-1", "t0"), ``); r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "süren bir tur") {
		t.Fatalf("restore during a task turn = %d %s", r.Code, r.Body.String())
	}
	ollama.unblock()
	if err := <-finished; err != nil {
		t.Fatalf("task: %v", err)
	}
	if r := f.do(t, http.MethodPost, restorePath("gorev-1", "t0"), ``); r.Code != http.StatusOK {
		t.Fatalf("after the task = %d %s", r.Code, r.Body.String())
	}
}

// A session the gateway knows no workdir for (a native one, or after a
// restart) falls back to the configured allowed roots.
func TestHarnessCheckpointRestoreFallsBackToConfiguredRoots(t *testing.T) {
	f := checkpointFixtureWith(t, &fakeOllama{})
	f.handler = NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", testMemDeps(t),
		nil, testRoomsDeps(t), testSkillsDeps(t), nil, testAccountAuthDeps(t), f.deps,
		WithAllowedWorkdirRoots([]string{f.workDir}))
	wd, _ := filepath.EvalSymlinks(f.workDir)
	outside, _ := filepath.EvalSymlinks(t.TempDir())
	inside, victim := filepath.Join(wd, "ic.txt"), filepath.Join(outside, "dis.txt")
	for _, p := range []string{inside, victim} {
		if err := os.WriteFile(p, []byte("eski"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rec := f.deps.Engine.Checkpoints.Recorder("yerel", "t1")
	for _, p := range []string{inside, victim} {
		done := rec.Before(p)
		_ = os.WriteFile(p, []byte("yeni"), 0o644)
		done([]byte("yeni"), true)
	}
	r := f.do(t, http.MethodPost, restorePath("yerel", "t1"), `{"force":true}`)
	if r.Code != http.StatusOK {
		t.Fatalf("restore = %d %s", r.Code, r.Body.String())
	}
	if got, _ := os.ReadFile(inside); string(got) != "eski" {
		t.Errorf("inside = %q, want restored", got)
	}
	if got, _ := os.ReadFile(victim); string(got) != "yeni" {
		t.Errorf("outside the allowed roots = %q, want untouched", got)
	}
}
