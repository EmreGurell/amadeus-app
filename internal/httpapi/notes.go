package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"amadeus/internal/memory/notes"
	"amadeus/internal/memory/vaultread"
	"amadeus/internal/memory/vaultsync"
	"amadeus/internal/memory/vaultwriter"
)

// The person's notes (H4.4a): one note read whole, written, removed, and every
// write undone. Listing and searching stay /v1/vault/browse and .../search.
// A paired device reads (file, search, links); the rest is the owner's, by the
// backend's list and here (requireOwner).
//
//	GET    /v1/notes/file?path=
//	POST   /v1/notes/file    {path, content}          a new note
//	PUT    /v1/notes/file    {path, content, digest}  another text
//	DELETE /v1/notes/file    {path, digest}
//	POST   /v1/notes/append  {path, content}
//	GET    /v1/notes/changes?limit=
//	POST   /v1/notes/changes/{id}/undo
//	GET    /v1/notes/search?q=                      by path and text
//	GET    /v1/notes/links?path=                    what it names, who names it
//	GET    /v1/notes/location                       {folder, next, synced}
//	PUT    /v1/notes/location {folder}              used from the next start on

// noteWriterPerson is who the history names for a write from the app.
const noteWriterPerson = "sen"

// NotesHistoryDir is where the notes' old texts are kept inside the harness
// directory; "" without one.
func NotesHistoryDir(harnessDir string) string {
	if harnessDir = strings.TrimSpace(harnessDir); harnessDir == "" {
		return ""
	}
	return filepath.Join(harnessDir, "notes-history")
}

// writeNote runs write on the notes' store. In the synced clone it does so
// between two syncs, and commits and sends the note it names: a commit that
// fails is an error, a push that fails is not (the next sync sends it). A live
// folder is no business of git's here.
func writeNote(ctx context.Context, mem *MemoryDeps, write func(*notes.Store) (string, error)) error {
	store := mem.Notes
	if store == nil {
		store = notes.New(vaultread.New(mem.VaultClonePath, nil), "")
	}
	if !sameDir(store.Root(), mem.VaultClonePath) {
		_, err := write(store)
		return err
	}
	if mem.Syncer == nil {
		return vaultsync.ErrCloneNotReady
	}
	return mem.Syncer.WithReadyClone(ctx, func(clonePath string) error {
		relPath, err := write(store)
		if err != nil || relPath == "" {
			return err
		}
		if err := vaultwriter.Commit(clonePath, relPath, "chore(vault): amadeus - "+relPath); err != nil {
			return err
		}
		if err := vaultwriter.Push(clonePath); err != nil {
			// git's own words may hold what the server answered; the sync, which
			// knows the token and masks it, reports the reason.
			log.Print("notes: gönderilemedi, sonraki senkron yeniden dener")
		}
		return nil
	})
}

// NotesHost is the chats' way to the notes (tools.NotesHost, H4.4c): the same
// store, history and git care as the notes page.
type NotesHost struct{ Mem *MemoryDeps }

// WriteNote implements tools.NotesHost.
func (h NotesHost) WriteNote(ctx context.Context, write func(*notes.Store) (notes.Change, error)) (notes.Change, error) {
	return changeNote(ctx, h.Mem, write)
}

// changeNote makes one change. Who asked may go away while it waits for a sync,
// and then nothing is written; a write that began is finished.
func changeNote(ctx context.Context, mem *MemoryDeps, do func(*notes.Store) (notes.Change, error)) (notes.Change, error) {
	var made notes.Change
	written := false
	err := writeNote(ctx, mem, func(s *notes.Store) (string, error) {
		err := ctx.Err()
		if err != nil {
			return "", err
		}
		made, err = do(s)
		written = err == nil
		return made.Path, err
	})
	if err != nil && written {
		// The note is on disk and in the history; git takes it at the next sync.
		log.Printf("notes: yazıldı, kaydı alınamadı: %v", err)
		err = nil
	}
	return made, err
}

func sameDir(a, b string) bool {
	x, errX := filepath.Abs(a)
	y, errY := filepath.Abs(b)
	if errX != nil || errY != nil {
		return a == b
	}
	if x == y {
		return true
	}
	i, errX := os.Stat(x)
	j, errY := os.Stat(y)
	return errX == nil && errY == nil && os.SameFile(i, j)
}

type noteRequest struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Digest  string `json:"digest"`
}

func mountNotes(mux *http.ServeMux, mem *MemoryDeps) {
	if mem == nil || mem.Notes == nil {
		return
	}
	mountNoteViews(mux, mem)
	mux.HandleFunc("GET /v1/notes/file", func(w http.ResponseWriter, req *http.Request) {
		note, err := mem.Notes.Read(req.URL.Query().Get("path"))
		if err != nil {
			writeNoteError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, note)
	})
	change := func(do func(*notes.Store, noteRequest) (notes.Change, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) {
			if !requireOwner(w, req) {
				return
			}
			var body noteRequest
			// JSON may write one character in six bytes.
			dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 6*notes.MaxBytes+(64<<10)))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&body); err != nil {
				writeError(w, http.StatusBadRequest, "İstek okunamadı")
				return
			}
			handleNoteChange(w, req, mem, func(s *notes.Store) (notes.Change, error) { return do(s, body) })
		}
	}
	mux.HandleFunc("POST /v1/notes/file", change(func(s *notes.Store, b noteRequest) (notes.Change, error) {
		return s.Create(b.Path, b.Content, noteWriterPerson)
	}))
	mux.HandleFunc("PUT /v1/notes/file", change(func(s *notes.Store, b noteRequest) (notes.Change, error) {
		return s.Replace(b.Path, b.Content, b.Digest, noteWriterPerson)
	}))
	mux.HandleFunc("DELETE /v1/notes/file", change(func(s *notes.Store, b noteRequest) (notes.Change, error) {
		return s.Delete(b.Path, b.Digest, noteWriterPerson)
	}))
	mux.HandleFunc("POST /v1/notes/append", change(func(s *notes.Store, b noteRequest) (notes.Change, error) {
		return s.Append(b.Path, b.Content, noteWriterPerson)
	}))
	mux.HandleFunc("GET /v1/notes/changes", func(w http.ResponseWriter, req *http.Request) {
		if !requireOwner(w, req) {
			return
		}
		limit, err := strconv.Atoi(req.URL.Query().Get("limit"))
		if err != nil || limit < 1 || limit > 200 {
			limit = 50
		}
		list, err := mem.Notes.Changes(limit)
		if err != nil {
			writeNoteError(w, err)
			return
		}
		if list == nil {
			list = []notes.Change{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"changes": list})
	})
	mux.HandleFunc("POST /v1/notes/changes/{id}/undo", func(w http.ResponseWriter, req *http.Request) {
		if !requireOwner(w, req) {
			return
		}
		handleNoteChange(w, req, mem, func(s *notes.Store) (notes.Change, error) { return s.Undo(req.PathValue("id")) })
	})
}

const noteSearchHits = 50

func mountNoteViews(mux *http.ServeMux, mem *MemoryDeps) {
	mux.HandleFunc("GET /v1/notes/search", func(w http.ResponseWriter, req *http.Request) {
		hits, err := mem.Notes.Search(req.URL.Query().Get("q"), noteSearchHits)
		if err != nil {
			writeNoteError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
	})
	mux.HandleFunc("GET /v1/notes/links", func(w http.ResponseWriter, req *http.Request) {
		links, backlinks, err := mem.Notes.Links(req.URL.Query().Get("path"))
		if err != nil {
			writeNoteError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"links": links, "backlinks": backlinks})
	})
	location := func(w http.ResponseWriter) {
		folder, _ := filepath.Abs(mem.Notes.Root())
		if real, err := filepath.EvalSymlinks(folder); err == nil {
			folder = real
		}
		next, err := notes.LoadLocation(mem.NotesHistory)
		if err != nil {
			log.Printf("%v", err)
		}
		if next != "" && sameDir(next, folder) {
			next = ""
		}
		info, err := os.Stat(folder)
		writeJSON(w, http.StatusOK, noteLocation{
			Folder: folder, Next: next, Found: err == nil && info.IsDir(),
			Synced: sameDir(folder, mem.VaultClonePath),
		})
	}
	mux.HandleFunc("GET /v1/notes/location", func(w http.ResponseWriter, req *http.Request) {
		if requireOwner(w, req) {
			location(w)
		}
	})
	mux.HandleFunc("PUT /v1/notes/location", func(w http.ResponseWriter, req *http.Request) {
		if !requireOwner(w, req) {
			return
		}
		var body struct {
			Folder string `json:"folder"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 16<<10)).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "İstek okunamadı")
			return
		}
		_, err := notes.SaveLocation(mem.NotesHistory, body.Folder, mem.NotesClosed)
		var bad notes.ErrFolder
		if errors.As(err, &bad) {
			writeError(w, http.StatusBadRequest, bad.Error())
			return
		}
		if err != nil {
			writeNoteError(w, err)
			return
		}
		location(w)
	})
}

// noteLocation is where the notes are: Folder now, Next after a restart when
// another one was chosen.
type noteLocation struct {
	Folder string `json:"folder"`
	Next   string `json:"next"`
	Found  bool   `json:"found"`
	Synced bool   `json:"synced"`
}

// handleNoteChange answers {change}.
func handleNoteChange(w http.ResponseWriter, req *http.Request, mem *MemoryDeps, do func(*notes.Store) (notes.Change, error)) {
	made, err := changeNote(req.Context(), mem, do)
	if err != nil {
		writeNoteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"change": made})
}

func writeNoteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, notes.ErrStale):
		writeError(w, http.StatusConflict, "Not bu arada değişti; yeniden açıp tekrar dene")
	case errors.Is(err, notes.ErrExists):
		writeError(w, http.StatusConflict, "Bu adda bir not var")
	case errors.Is(err, notes.ErrUndone):
		writeError(w, http.StatusConflict, "Bu değişiklik zaten geri alındı")
	case errors.Is(err, notes.ErrNoChange):
		writeError(w, http.StatusNotFound, "Değişiklik bulunamadı")
	case errors.Is(err, notes.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "Not 1 MB'tan büyük olamaz")
	case errors.Is(err, notes.ErrText):
		writeError(w, http.StatusBadRequest, "Not düz metin olmalı ve boş olmamalı")
	case errors.Is(err, vaultsync.ErrCloneNotReady), errors.Is(err, vaultsync.ErrSyncLockWaitCanceled):
		writeError(w, http.StatusConflict, vaultCloneNotReadyMessage)
	case errors.Is(err, vaultread.ErrInvalidPath), errors.Is(err, vaultread.ErrExcluded), errors.Is(err, vaultread.ErrOutsideRoot):
		writeError(w, http.StatusBadRequest, "Not yolu geçersiz ya da erişime kapalı")
	case errors.Is(err, os.ErrNotExist):
		writeError(w, http.StatusNotFound, "Not bulunamadı")
	default:
		log.Printf("notes: %v", err)
		writeError(w, http.StatusInternalServerError, "Not işlemi tamamlanamadı")
	}
}
