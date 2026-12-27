package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"amadeus/internal/chatjournal"
)

// WithChatJournal enables the shadow transcript journal. Without it (the
// default) the journal routes do not exist and chat requests ignore
// conversation_id / client_message_id.
func WithChatJournal(c *ChatJournal) HandlerOption {
	return func(config *handlerConfig) { config.chatJournal = c }
}

// registerChatJournalRoutes adds the read endpoints; a nil journal adds nothing.
func registerChatJournalRoutes(mux *http.ServeMux, c *ChatJournal) {
	if c == nil {
		return
	}
	mux.HandleFunc("GET /v1/chat/conversations/{id}/items", func(w http.ResponseWriter, req *http.Request) { handleChatJournalItems(w, req, c) })
	mux.HandleFunc("GET /v1/chat/conversations/{id}/events", func(w http.ResponseWriter, req *http.Request) { handleChatJournalEvents(w, req, c) })
	mux.HandleFunc("POST /v1/chat/conversations/{id}/import", func(w http.ResponseWriter, req *http.Request) { handleChatJournalImport(w, req, c) })
	mux.HandleFunc("GET /v1/chat/conversations/{id}/turn", func(w http.ResponseWriter, req *http.Request) { handleChatJournalTurn(w, req, c) })
}

// handleChatJournalTurn answers one turn by its opening message's id
// (?client_message_id=): the desktop reads the turn a server's gateway sent
// itself to resume a chat (resume:<limit turn>) once the turn listing has let
// it go (VPS-2b). Bounded (chatjournal.MaxTurnRows / MaxTurnBytes, each item
// once). The owner's only: a paired device's request is refused here too, as
// the backend proxy does not pass the journal's routes to devices.
func handleChatJournalTurn(w http.ResponseWriter, req *http.Request, c *ChatJournal) {
	if values := req.Header.Values(deviceIDHeader); len(values) > 0 {
		if _, err := deviceOwner(req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid device id")
			return
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "owner only", "code": "owner_only"})
		return
	}
	id := req.PathValue("id")
	if !journalIDPattern.MatchString(id) {
		writeError(w, http.StatusBadRequest, "invalid conversation id")
		return
	}
	cmid := req.URL.Query().Get("client_message_id")
	if !journalIDPattern.MatchString(cmid) {
		writeError(w, http.StatusBadRequest, "invalid client_message_id")
		return
	}
	page, err := c.J.ReadTurn(req.Context(), id, cmid)
	if errors.Is(err, chatjournal.ErrTurnNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "turn not found", "code": "turn_not_found"})
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "journal read failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "session_id": id, "epoch": page.Epoch, "turn_id": page.TurnID, "rows": page.Rows,
		"complete": page.Complete, "truncated": page.Truncated,
	})
}

// NewChatJournalRoutes serves only the journal read routes, without the
// gateway's auth: for tools and tests that exercise the real wire format
// against a journal without building the whole handler.
func NewChatJournalRoutes(c *ChatJournal) http.Handler {
	mux := http.NewServeMux()
	registerChatJournalRoutes(mux, c)
	return mux
}

type journalCursorParams struct {
	id           string
	epoch, after int64
	limit        int
}

// parseJournalCursor reads {id}, epoch and the sequence parameter (named by
// afterKey: after_seq for items, after for events). epoch may be omitted only
// when the cursor is at the start.
func parseJournalCursor(w http.ResponseWriter, req *http.Request, afterKey string) (journalCursorParams, bool) {
	p := journalCursorParams{id: req.PathValue("id"), limit: 200}
	if !journalIDPattern.MatchString(p.id) {
		writeError(w, http.StatusBadRequest, "invalid conversation id")
		return p, false
	}
	q := req.URL.Query()
	num := func(key string, dst *int64) bool {
		raw := q.Get(key)
		if raw == "" {
			return true
		}
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, key+" must be a non-negative integer")
			return false
		}
		*dst = n
		return true
	}
	if !num("epoch", &p.epoch) || !num(afterKey, &p.after) {
		return p, false
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "limit must be a positive integer")
			return p, false
		}
		p.limit = min(n, 1000)
	}
	if p.after > 0 && p.epoch == 0 {
		writeError(w, http.StatusBadRequest, "epoch is required when "+afterKey+" is set")
		return p, false
	}
	return p, true
}

type journalCursor struct {
	Epoch int64 `json:"epoch"`
	Seq   int64 `json:"seq"`
}

// handleChatJournalItems answers one page of rows after the cursor, or a typed
// reset (never a partial page) when the cursor cannot be honoured.
func handleChatJournalItems(w http.ResponseWriter, req *http.Request, c *ChatJournal) {
	p, ok := parseJournalCursor(w, req, "after_seq")
	if !ok {
		return
	}
	// archive=1 with an explicit epoch reads a strictly older epoch (kept after a
	// legacy import); without it, only the current epoch is ever served.
	archive := req.URL.Query().Get("archive") == "1"
	if archive && p.epoch == 0 {
		writeError(w, http.StatusBadRequest, "epoch is required with archive")
		return
	}
	var page chatjournal.Page
	var err error
	if archive {
		page, err = c.J.ReadArchive(req.Context(), p.id, p.epoch, p.after, p.limit, 0)
	} else {
		page, err = c.J.Read(req.Context(), p.id, p.epoch, p.after, p.limit, 0)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "journal read failed")
		return
	}
	if page.Reset != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "session_id": p.id, "reset": page.Reset})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "session_id": p.id, "epoch": page.Epoch, "archive": archive, "rows": page.Rows,
		"next": journalCursor{Epoch: page.Epoch, Seq: page.NextSeq}, "has_more": page.More, "last_seq": page.LastSeq,
	})
}

// handleChatJournalEvents streams the same rows as NDJSON: history after the
// cursor first, then live rows as the writer commits them (no polling: the
// writer signals after each batch commit). A bad cursor ends the stream with a
// single {"kind":"reset"} line.
func handleChatJournalEvents(w http.ResponseWriter, req *http.Request, c *ChatJournal) {
	p, ok := parseJournalCursor(w, req, "after")
	if !ok {
		return
	}
	rc := http.NewResponseController(w)
	if _, ok := w.(http.Flusher); !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported by this response writer")
		return
	}
	// Subscribe before the first read so a commit between read and wait is not lost.
	notify, cancel := c.J.Subscribe(p.id)
	defer cancel()

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	if rc.Flush() != nil {
		return
	}
	enc := json.NewEncoder(w)
	epoch, after := p.epoch, p.after
	for {
		page, err := c.J.Read(req.Context(), p.id, epoch, after, p.limit, 0)
		if err != nil {
			return
		}
		if page.Reset != nil {
			_ = enc.Encode(map[string]any{"kind": "reset", "session_id": p.id, "reset": page.Reset})
			_ = rc.Flush()
			return
		}
		for i := range page.Rows {
			if enc.Encode(&page.Rows[i]) != nil {
				return
			}
		}
		if len(page.Rows) > 0 && rc.Flush() != nil {
			return
		}
		if page.Epoch != 0 {
			epoch = page.Epoch
		}
		after = page.NextSeq
		if page.More {
			continue
		}
		select {
		case _, open := <-notify:
			if !open {
				return
			}
		case <-req.Context().Done():
			return
		}
	}
}
