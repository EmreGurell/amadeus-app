package httpapi

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/memory/approval"
	"amadeus/internal/memory/vaultread"
)

func runGitVT(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v (dir=%s): %v (%s)", args, dir, err, out)
	}
}

// testVaultClone builds a real bare "remote" + a real clone seeded with
// files, mirroring what vaultwriter_test.go does - both handleVault*
// (reads, via vaultread) and handleMemoryDecide's KindVaultTaskComplete
// branch (writes, via vaultwriter) need a real git repo, not a mock.
func testVaultClone(t *testing.T, files map[string]string) string {
	t.Helper()
	bareRepo := filepath.Join(t.TempDir(), "remote.git")
	runGitVT(t, t.TempDir(), "init", "-q", "--bare", "-b", "main", bareRepo)

	seed := t.TempDir()
	runGitVT(t, seed, "init", "-q", "-b", "main")
	runGitVT(t, seed, "config", "user.email", "test@example.com")
	runGitVT(t, seed, "config", "user.name", "Test")
	for relPath, content := range files {
		full := filepath.Join(seed, relPath)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", relPath, err)
		}
	}
	runGitVT(t, seed, "add", ".")
	runGitVT(t, seed, "commit", "-q", "-m", "seed")
	runGitVT(t, seed, "remote", "add", "origin", bareRepo)
	runGitVT(t, seed, "push", "-q", "origin", "main")

	clonePath := filepath.Join(t.TempDir(), "clone")
	runGitVT(t, t.TempDir(), "clone", "-q", bareRepo, clonePath)
	runGitVT(t, clonePath, "config", "user.email", "test@example.com")
	runGitVT(t, clonePath, "config", "user.name", "Test")
	return clonePath
}

func testMemDepsWithVault(t *testing.T, files map[string]string) *MemoryDeps {
	t.Helper()
	clonePath := testVaultClone(t, files)
	mem := &MemoryDeps{
		Queue:          approval.NewQueue(filepath.Join(t.TempDir(), "approvals.jsonl")),
		VaultClonePath: clonePath,
		VaultReader:    vaultread.New(clonePath, nil),
	}
	configureTestReadyVaultClone(t, mem)
	return mem
}

const testBoardMd = `---

kanban-plugin: board

---

## 📥 Backlog

- [ ] 🟡 **Diğer proje işi** · [[Örnek Servis]]
	Amadeus'la ilgisiz.

## 🔨 In Progress

- [ ] 🔴 **Tasks paneli** · [[Projects/Amadeus]]
	VPS kuyruğu + vault to-do.

%% kanban:settings
` + "```" + `
{"kanban-plugin":"board"}
` + "```" + `
%%
`

func TestHandleVaultKanban(t *testing.T) {
	mem := testMemDepsWithVault(t, map[string]string{"Boards/Engineering.md": testBoardMd})
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/vault/kanban?project="+url.QueryEscape("[[Projects/Amadeus]]"), "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Tasks paneli") {
		t.Fatalf("body = %s, want the Amadeus item", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "Diğer proje işi") {
		t.Fatalf("body = %s, other project's item leaked through the filter", rec.Body.String())
	}
}

func TestHandleVaultKanbanNoVaultReader(t *testing.T) {
	mem := testMemDeps(t) // VaultReader is nil
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/vault/kanban", "", nil)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("status=%d body=%s, want 200 []", rec.Code, rec.Body.String())
	}
}

func TestHandleVaultKanbanMethodNotAllowed(t *testing.T) {
	mem := testMemDepsWithVault(t, map[string]string{"Boards/Engineering.md": testBoardMd})
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/vault/kanban", "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestHandleVaultDailyTasks(t *testing.T) {
	today := time.Now().Format("2006-01-02")
	dailyBody := "## Sıradaki\n\n- [ ] gerçek bir günlük görev\n"
	mem := testMemDepsWithVault(t, map[string]string{"Daily/" + today + ".md": dailyBody})
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/vault/daily-tasks", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "gerçek bir günlük görev") {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestHandleVaultDailyTasksMissingNote(t *testing.T) {
	mem := testMemDepsWithVault(t, map[string]string{"seed.md": "seed"}) // no Daily/ note for today
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodGet, "/v1/vault/daily-tasks", "", nil)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("status=%d body=%s, want 200 [] (missing note is not an error)", rec.Code, rec.Body.String())
	}
}

func TestHandleVaultTaskCompleteCreatesProposalWithoutWriting(t *testing.T) {
	mem := testMemDepsWithVault(t, map[string]string{"Boards/Engineering.md": testBoardMd})
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	kanban := doRequest(t, h, http.MethodGet, "/v1/vault/kanban?project="+url.QueryEscape("[[Projects/Amadeus]]"), "", nil)
	var items []map[string]any
	if err := json.Unmarshal(kanban.Body.Bytes(), &items); err != nil || len(items) != 1 {
		t.Fatalf("kanban list = %s, err=%v", kanban.Body.String(), err)
	}
	id := items[0]["id"].(string)

	rec := doRequest(t, h, http.MethodPost, "/v1/vault/tasks/complete", `{"source":"kanban","id":"`+id+`"}`, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}

	// Nothing written yet - the file on disk must be untouched.
	raw, err := os.ReadFile(filepath.Join(mem.VaultClonePath, "Boards/Engineering.md"))
	if err != nil || string(raw) != testBoardMd {
		t.Fatalf("board file changed before approval! err=%v", err)
	}

	pending := mem.Queue.Pending()
	if len(pending) != 1 || string(pending[0].Kind) != "vault_task_complete" {
		t.Fatalf("pending = %+v, want one vault_task_complete proposal", pending)
	}
}

func TestHandleVaultTaskCompleteUnknownID(t *testing.T) {
	mem := testMemDepsWithVault(t, map[string]string{"Boards/Engineering.md": testBoardMd})
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	rec := doRequest(t, h, http.MethodPost, "/v1/vault/tasks/complete", `{"source":"kanban","id":"does-not-exist"}`, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestApproveVaultTaskCompleteChangesOnlyThatLine(t *testing.T) {
	mem := testMemDepsWithVault(t, map[string]string{"Boards/Engineering.md": testBoardMd})
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	kanban := doRequest(t, h, http.MethodGet, "/v1/vault/kanban?project="+url.QueryEscape("[[Projects/Amadeus]]"), "", nil)
	var items []map[string]any
	json.Unmarshal(kanban.Body.Bytes(), &items)
	id := items[0]["id"].(string)

	complete := doRequest(t, h, http.MethodPost, "/v1/vault/tasks/complete", `{"source":"kanban","id":"`+id+`"}`, nil)
	var completeResp map[string]string
	json.Unmarshal(complete.Body.Bytes(), &completeResp)
	proposalID := completeResp["proposal_id"]

	approve := doRequest(t, h, http.MethodPost, "/v1/memory/approve", `{"id":"`+proposalID+`"}`, nil)
	if approve.Code != http.StatusOK {
		t.Fatalf("approve status = %d, body=%s", approve.Code, approve.Body.String())
	}

	got, err := os.ReadFile(filepath.Join(mem.VaultClonePath, "Boards/Engineering.md"))
	if err != nil {
		t.Fatalf("read board: %v", err)
	}

	// The one line changed...
	if !strings.Contains(string(got), "- [x] 🔴 **Tasks paneli** · [[Projects/Amadeus]]") {
		t.Fatalf("board did not get the completed line:\n%s", got)
	}
	// ...and everything else is byte-for-byte identical to the original.
	wantUnchanged := strings.Replace(testBoardMd,
		"- [ ] 🔴 **Tasks paneli** · [[Projects/Amadeus]]",
		"- [x] 🔴 **Tasks paneli** · [[Projects/Amadeus]]", 1)
	if string(got) != wantUnchanged {
		t.Fatalf("more than the one line changed.\ngot:\n%s\nwant:\n%s", got, wantUnchanged)
	}

	// Other project's item, and the kanban:settings block, both untouched.
	if !strings.Contains(string(got), "Diğer proje işi") || !strings.Contains(string(got), "%% kanban:settings") {
		t.Fatal("unrelated content was lost")
	}
}

func TestApproveVaultTaskCompleteFailsWhenLineChangedUnderneath(t *testing.T) {
	mem := testMemDepsWithVault(t, map[string]string{"Boards/Engineering.md": testBoardMd})
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	kanban := doRequest(t, h, http.MethodGet, "/v1/vault/kanban?project="+url.QueryEscape("[[Projects/Amadeus]]"), "", nil)
	var items []map[string]any
	json.Unmarshal(kanban.Body.Bytes(), &items)
	id := items[0]["id"].(string)
	complete := doRequest(t, h, http.MethodPost, "/v1/vault/tasks/complete", `{"source":"kanban","id":"`+id+`"}`, nil)
	var completeResp map[string]string
	json.Unmarshal(complete.Body.Bytes(), &completeResp)
	proposalID := completeResp["proposal_id"]

	// Simulate the file changing underneath before the human approves.
	boardPathOnDisk := filepath.Join(mem.VaultClonePath, "Boards/Engineering.md")
	changed := strings.Replace(testBoardMd, "Tasks paneli", "Tasks paneli (yeniden adlandırıldı)", 1)
	if err := os.WriteFile(boardPathOnDisk, []byte(changed), 0o644); err != nil {
		t.Fatalf("simulate concurrent edit: %v", err)
	}

	approve := doRequest(t, h, http.MethodPost, "/v1/memory/approve", `{"id":"`+proposalID+`"}`, nil)
	if approve.Code != http.StatusConflict {
		t.Fatalf("approve status = %d, want 409", approve.Code)
	}

	// The concurrent edit must survive untouched - no partial/garbled write.
	got, _ := os.ReadFile(boardPathOnDisk)
	if string(got) != changed {
		t.Fatalf("file was modified despite the conflict:\n%s", got)
	}

	// The proposal must still be retryable (stayed pending), not stranded.
	p, err := mem.Queue.Get(proposalID)
	if err != nil || p.Status != approval.StatusPending {
		t.Fatalf("proposal = %+v, err=%v, want it to still be pending after a failed approve", p, err)
	}
}

func TestRejectVaultTaskCompleteWritesNothing(t *testing.T) {
	mem := testMemDepsWithVault(t, map[string]string{"Boards/Engineering.md": testBoardMd})
	h := NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, testAgentsTable(t), testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)

	kanban := doRequest(t, h, http.MethodGet, "/v1/vault/kanban?project="+url.QueryEscape("[[Projects/Amadeus]]"), "", nil)
	var items []map[string]any
	json.Unmarshal(kanban.Body.Bytes(), &items)
	id := items[0]["id"].(string)
	complete := doRequest(t, h, http.MethodPost, "/v1/vault/tasks/complete", `{"source":"kanban","id":"`+id+`"}`, nil)
	var completeResp map[string]string
	json.Unmarshal(complete.Body.Bytes(), &completeResp)

	reject := doRequest(t, h, http.MethodPost, "/v1/memory/reject", `{"id":"`+completeResp["proposal_id"]+`"}`, nil)
	if reject.Code != http.StatusOK {
		t.Fatalf("reject status = %d", reject.Code)
	}

	got, err := os.ReadFile(filepath.Join(mem.VaultClonePath, "Boards/Engineering.md"))
	if err != nil || string(got) != testBoardMd {
		t.Fatalf("file changed after a reject! err=%v", err)
	}
}
