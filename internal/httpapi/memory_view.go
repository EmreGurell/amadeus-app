package httpapi

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"

	"amadeus/internal/agents"
	"amadeus/internal/harness/memory"
)

// memoryViewFile is one memory file with something in it. ID and Name say
// whose: the agent's, or the chat project's id (its name is the backend's).
type memoryViewFile struct {
	Layer  memory.Layer `json:"layer"`
	ID     string       `json:"id,omitempty"`
	Name   string       `json:"name,omitempty"`
	File   memory.File  `json:"file"`
	Text   string       `json:"text"`
	Budget int          `json:"budget"`
}

// mountMemoryView serves GET /v1/harness/memory (H4.4d): what the bots
// remember, layer by layer, to read. Open to a paired device: the owner's own
// phone shows it.
//
// POST /v1/harness/memory/forget {layer, id, text} takes one line out of a
// layer's long-term memory (H4.3a) and answers with the same list: the
// owner's alone.
func mountMemoryView(mux *http.ServeMux, store *memory.Store, table *agents.Table) {
	mux.HandleFunc("GET /v1/harness/memory", func(w http.ResponseWriter, _ *http.Request) {
		files, err := memoryView(store, table)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Bellek okunamadı")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"files": files})
	})
	mux.HandleFunc("POST /v1/harness/memory/forget", func(w http.ResponseWriter, req *http.Request) {
		if !ownerOnly(w, req) {
			return
		}
		var body struct {
			Layer memory.Layer `json:"layer"`
			ID    string       `json:"id"`
			Text  string       `json:"text"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<20)).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "İstek okunamadı")
			return
		}
		err := store.Forget(memory.Scope{Layer: body.Layer, Key: body.ID}, body.Text)
		switch {
		case errors.Is(err, memory.ErrNoMatch):
			writeError(w, http.StatusNotFound, "Bu kayıt artık yok")
			return
		case errors.Is(err, memory.ErrInvalidScope):
			writeError(w, http.StatusBadRequest, "Böyle bir bellek yok")
			return
		case err != nil:
			log.Printf("memory forget: %v", err)
			writeError(w, http.StatusInternalServerError, "Kayıt silinemedi")
			return
		}
		files, err := memoryView(store, table)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Bellek okunamadı")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"files": files})
	})
}

// memoryView is every file with text, shared first. One that cannot be read is
// left out and logged; an error only when nothing could be read.
func memoryView(store *memory.Store, table *agents.Table) ([]memoryViewFile, error) {
	files := []memoryViewFile{}
	var failed error
	add := func(sc memory.Scope, name string) {
		for _, f := range slices.Concat(sc.Files(), []memory.File{memory.FileArchive}) {
			text, err := store.ReadScope(sc, f)
			if err != nil {
				log.Printf("memory view: %v", err)
				failed = err
				continue
			}
			if strings.TrimSpace(text) == "" {
				continue
			}
			budget, _ := memory.LayerBudget(sc.Layer, f)
			files = append(files, memoryViewFile{Layer: sc.Layer, ID: sc.Key, Name: name, File: f, Text: text, Budget: budget})
		}
	}
	add(memory.Shared(), "")
	projects, err := store.ProjectIDs()
	if err != nil {
		log.Printf("memory view: %v", err)
		failed = err
	}
	for _, id := range projects {
		if sc, ok := memory.ProjectScope(id); ok {
			add(sc, "")
		}
	}
	if table != nil {
		for _, agent := range table.List() {
			if sc, ok := memory.AgentScope(agent.ID); ok {
				add(sc, agent.Name)
			}
		}
	}
	if len(files) == 0 && failed != nil {
		return nil, failed
	}
	return files, nil
}
