package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/memory"
)

func TestMemoryViewShowsEveryLayerWithText(t *testing.T) {
	store, err := memory.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	agent, _ := memory.AgentScope("Bahçe Botu")
	project, _ := memory.ProjectScope(12)
	for sc, text := range map[memory.Scope]string{memory.Shared(): "- ortak", agent: "- ajan", project: "- proje"} {
		if err := store.WriteScope(sc, memory.FileMemory, text); err != nil {
			t.Fatal(err)
		}
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "MEMORY.md"), []byte("dışarısı"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(store.Dir(), "projects", "13")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(store.Dir(), "projects", "eski"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Files that cannot be read do not hide the others.
	if err := os.Mkdir(filepath.Join(store.Dir(), "USER.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	table := agents.New()
	for _, a := range []agents.Agent{{ID: "Bahçe Botu", Name: "Bahçe", Brand: "claude"}, {ID: "bos", Name: "Boş", Brand: "claude"}} {
		if err := table.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	mountMemoryView(mux, store, table)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/harness/memory", nil))
	var body struct{ Files []memoryViewFile }
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != 200 {
		t.Fatal(rec.Code, err)
	}
	want := []memoryViewFile{
		{Layer: "shared", File: "MEMORY", Text: "- ortak", Budget: memory.BudgetMemory},
		{Layer: "project", ID: "12", File: "MEMORY", Text: "- proje", Budget: memory.BudgetProjectMemory},
		{Layer: "agent", ID: "Bahçe Botu", Name: "Bahçe", File: "MEMORY", Text: "- ajan", Budget: memory.BudgetAgentMemory},
	}
	if len(body.Files) != len(want) {
		t.Fatalf("%+v", body.Files)
	}
	for i, f := range body.Files {
		if f != want[i] {
			t.Errorf("%+v, want %+v", f, want[i])
		}
	}
}

// A paired phone reads the notes and changes nothing (H4.4d).
func TestADeviceOnlyReadsNotes(t *testing.T) {
	root := t.TempDir()
	h := notesHandler(t, testMemDeps(t), root)
	if err := writeTestNote(filepath.Join(root, "a.md"), "metin"); err != nil {
		t.Fatal(err)
	}
	for address, want := range map[string]int{
		"GET /v1/notes/file?path=a.md": 200, "GET /v1/notes/search?q=metin": 200, "GET /v1/notes/links?path=a.md": 200,
		"GET /v1/notes/changes": 403, "GET /v1/notes/location": 403, "PUT /v1/notes/location": 403,
		"POST /v1/notes/file": 403, "PUT /v1/notes/file": 403, "DELETE /v1/notes/file": 403, "POST /v1/notes/append": 403,
		"POST /v1/notes/changes/x/undo": 403,
	} {
		var method, path string
		for i := range address {
			if address[i] == ' ' {
				method, path = address[:i], address[i+1:]
				break
			}
		}
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set(deviceIDHeader, "0123456789abcdef")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", address, rec.Code, want)
		}
	}
}
