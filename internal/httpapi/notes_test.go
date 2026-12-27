package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amadeus/internal/memory/approval"
	"amadeus/internal/memory/notes"
	"amadeus/internal/memory/vaultread"
)

func notesHandler(t *testing.T, mem *MemoryDeps, root string) http.Handler {
	t.Helper()
	mem.VaultReader = vaultread.New(root, []string{"Kasa/"})
	mem.Notes = notes.New(mem.VaultReader, t.TempDir())
	return NewHandler(testRouter(t, &fakeExecutor{}), testVaultStore(t), "", mem, nil, testRoomsDeps(t), testSkillsDeps(t), testAccountsTable(t), testAccountAuthDeps(t), nil)
}

func call(t *testing.T, h http.Handler, method, path string, body any, want int) map[string]any {
	t.Helper()
	data := ""
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		data = string(raw)
	}
	rec := doRequest(t, h, method, path, data, nil)
	if rec.Code != want {
		t.Fatalf("%s %s: %d, want %d: %s", method, path, rec.Code, want, rec.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

type m = map[string]any

func TestNotesAreReadWrittenAndUndoneInTheLiveFolder(t *testing.T) {
	root := t.TempDir()
	mem := testMemDeps(t) // its clone is another folder, and no git repository
	h := notesHandler(t, mem, root)
	file := "/v1/notes/file"
	read := file + "?path=" + url.QueryEscape("Günlük/a.md")

	created := call(t, h, "POST", file, m{"path": "Günlük/a.md", "content": "bir"}, 200)["change"].(m)
	call(t, h, "POST", file, m{"path": "Günlük/a.md", "content": "iki"}, 409)
	digest := call(t, h, "GET", read, nil, 200)["digest"]
	call(t, h, "POST", "/v1/notes/append", m{"path": "Günlük/a.md", "content": "iki"}, 200)
	call(t, h, "PUT", file, m{"path": "Günlük/a.md", "content": "x", "digest": digest}, 409)
	note := call(t, h, "GET", read, nil, 200)
	if note["content"] != "bir\niki\n" {
		t.Fatalf("%v", note)
	}
	call(t, h, "POST", "/v1/notes/changes/"+created["id"].(string)+"/undo", nil, 409)
	gone := call(t, h, "DELETE", file, m{"path": "Günlük/a.md", "digest": note["digest"]}, 200)["change"].(m)
	call(t, h, "GET", read, nil, 404)
	call(t, h, "POST", "/v1/notes/changes/"+gone["id"].(string)+"/undo", nil, 200)
	if got := call(t, h, "GET", read, nil, 200)["content"]; got != "bir\niki\n" {
		t.Fatal(got)
	}
	call(t, h, "POST", "/v1/notes/changes/yok/undo", nil, 404)
	list := call(t, h, "GET", "/v1/notes/changes", nil, 200)["changes"].([]any)
	if len(list) != 3 || list[0].(m)["undone"] != true || list[0].(m)["by"] != "sen" {
		t.Fatalf("%v", list)
	}
	for _, p := range []string{"Kasa/a.md", "../a.md", ".git/a.md", "a.txt"} {
		call(t, h, "POST", file, m{"path": p, "content": "x"}, 400)
	}
	call(t, h, "POST", file, m{"path": "b.md", "content": "x", "by": "bot"}, 400)
	if entries, _ := os.ReadDir(mem.VaultClonePath); len(entries) != 0 {
		t.Fatal("the clone was written to")
	}
}

// Finding 1 of 2026-12-25: what is approved stands in the folder the agents
// read, git ready or not. Finding 3: a second note of the day beside the first.
func TestApprovedProposalsAreWrittenInTheLiveFolder(t *testing.T) {
	root := t.TempDir()
	mem := testMemDeps(t)
	h := notesHandler(t, mem, root)
	if err := writeTestNote(filepath.Join(root, "Pano.md"), "- [ ] iş\n- [ ] öteki\n"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []struct {
		kind approval.Kind
		text string
	}{{approval.KindVaultWrite, "birinci"}, {approval.KindVaultWrite, "ikinci"},
		{approval.KindVaultTaskComplete, `{"path":"Pano.md","original_line":"- [ ] iş","completed_line":"- [x] iş"}`}} {
		id, err := mem.Queue.Propose(p.kind, p.text)
		if err != nil {
			t.Fatal(err)
		}
		call(t, h, "POST", "/v1/memory/approve", m{"id": id}, 200)
	}
	base := strings.TrimSuffix(vaultWriteProposalPath(time.Now()), ".md")
	for name, want := range map[string]string{base + ".md": "birinci", base + " (2).md": "ikinci", "Pano.md": "- [x] iş\n- [ ] öteki\n"} {
		if got, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(got) != want {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
}

func writeTestNote(path, body string) error { return os.WriteFile(path, []byte(body), 0o644) }

// Finding 2: in the synced clone a push that fails is no failure of the
// approval, and an approval tried again after a failed commit writes once.
func TestApprovalInTheCloneOutlivesAFailedPush(t *testing.T) {
	mem := testMemDepsWithVault(t, map[string]string{"Pano.md": "- [ ] iş\n"})
	h := notesHandler(t, mem, mem.VaultClonePath)
	runGitVT(t, mem.VaultClonePath, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "yok.git"))
	propose := func(text string) string {
		id, err := mem.Queue.Propose(approval.KindVaultWrite, text)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	call(t, h, "POST", "/v1/memory/approve", m{"id": propose("not")}, 200)

	lock := filepath.Join(mem.VaultClonePath, ".git", "index.lock")
	if err := writeTestNote(lock, ""); err != nil {
		t.Fatal(err)
	}
	id := propose("başka not")
	call(t, h, "POST", "/v1/memory/approve", m{"id": id}, 500)
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	call(t, h, "POST", "/v1/memory/approve", m{"id": id}, 200)
	if entries, _ := os.ReadDir(filepath.Join(mem.VaultClonePath, "Dev Logs")); len(entries) != 2 {
		t.Fatalf("%v", entries)
	}
}

func TestNoteViewsAndTheFolderChoice(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, "Notlar")
	other := filepath.Join(home, "Yeni")
	for _, d := range []string{root, other} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mem := testMemDeps(t)
	mem.NotesHistory = t.TempDir()
	h := notesHandler(t, mem, root)
	call(t, h, "POST", "/v1/notes/file", m{"path": "a.md", "content": "[[b]] limon"}, 200)
	call(t, h, "POST", "/v1/notes/file", m{"path": "b.md", "content": "x"}, 200)
	if hits := call(t, h, "GET", "/v1/notes/search?q=limon", nil, 200)["hits"].([]any); len(hits) != 1 {
		t.Fatal(hits)
	}
	views := call(t, h, "GET", "/v1/notes/links?path=b.md", nil, 200)
	if len(views["links"].([]any)) != 0 || views["backlinks"].([]any)[0] != "a.md" {
		t.Fatal(views)
	}
	call(t, h, "GET", "/v1/notes/links?path=yok.md", nil, 404)
	if at := call(t, h, "GET", "/v1/notes/location", nil, 200); at["next"] != "" || at["found"] != true || at["synced"] != false {
		t.Fatal(at)
	}
	call(t, h, "PUT", "/v1/notes/location", m{"folder": home}, 400)
	if at := call(t, h, "PUT", "/v1/notes/location", m{"folder": other}, 200); !strings.HasSuffix(at["next"].(string), "/Yeni") {
		t.Fatal(at)
	}
	if at := call(t, h, "PUT", "/v1/notes/location", m{"folder": root}, 200); at["next"] != "" {
		t.Fatal(at)
	}
}

// A chat stopped before its note was written gets none.
func TestAStoppedWriteWritesNothing(t *testing.T) {
	root := t.TempDir()
	mem := testMemDeps(t)
	notesHandler(t, mem, root)
	ctx, stop := context.WithCancel(context.Background())
	stop()
	_, err := NotesHost{Mem: mem}.WriteNote(ctx, func(s *notes.Store) (notes.Change, error) { return s.Create("a.md", "x", "bot") })
	if left, _ := os.ReadDir(root); err == nil || len(left) != 0 {
		t.Fatal(err, left)
	}
}
