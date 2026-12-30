package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strings"

	"amadeus/internal/harness/checkpoint"
	"amadeus/internal/winpath"
)

// Checkpoints (H2.5b): a session's Write/Edit records and undo.
//
//	GET  /v1/harness/sessions/{session_id}/checkpoints
//	POST /v1/harness/sessions/{session_id}/checkpoints/{turn_id}/restore  {"force": bool}
//
// Behind the same bearer auth and error shape as every other /v1/harness
// route. Responses carry paths and counts only, never file content.
//
// Ownership. A restore writes files, so it follows device ownership where
// the gateway knows the owner: a record made by a raw /v1/mcp session
// belongs to the device that opened it (like the session, mcp.go), one made
// by a chat stream turn to the device that ran the turn. A paired device
// (X-Amadeus-Device-Id) neither lists nor restores another device's
// records (403 on restore); the gateway owner (no device id) may do both,
// as it may delete any unsent attachment. Records whose owner is unknown -
// native /v1/harness turns, the task runner - fall back to the general
// auth: any paired device may already run a turn in those sessions, so
// refusing only the undo would protect nothing. The owner is kept in the
// record itself, so the rule holds after a gateway restart.
//
// Roots. The restore touches nothing outside the workdir the gateway knows
// the session by (its live raw MCP session or chat record) or, when it knows
// none (a native session, after a restart), the allowed workdir roots
// (WithAllowedWorkdirRoots). Never inside the checkpoint root.

const maxCheckpointRestoreBody = 4 << 10

type checkpointListResponse struct {
	SessionID   string              `json:"session_id"`
	Checkpoints []checkpoint.Record `json:"checkpoints"`
}

type checkpointRestoreRequest struct {
	Force bool `json:"force"`
}

// checkpointRestoreResponse is the restore report plus, on a refusal, the
// error in the shape every route uses.
type checkpointRestoreResponse struct {
	checkpoint.Report
	Error string `json:"error,omitempty"`
}

func checkpointStore(deps *HarnessDeps) *checkpoint.Store {
	if deps == nil || deps.Engine == nil {
		return nil
	}
	return deps.Engine.Checkpoints
}

func handleHarnessCheckpoints(w http.ResponseWriter, req *http.Request, deps *HarnessDeps) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	store := checkpointStore(deps)
	if store == nil {
		writeError(w, http.StatusServiceUnavailable, "checkpoint yapılandırılmamış")
		return
	}
	sessionID := req.PathValue("session_id")
	if strings.TrimSpace(sessionID) == "" {
		writeError(w, http.StatusBadRequest, "session_id zorunlu")
		return
	}
	caller, err := deviceOwner(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	records, err := store.List(sessionID)
	if err != nil {
		log.Printf("httpapi: checkpoint listesi: %v", err)
		writeError(w, http.StatusInternalServerError, "checkpoint kayıtları okunamadı")
		return
	}
	visible := make([]checkpoint.Record, 0, len(records))
	for _, r := range records {
		if r.VisibleTo(caller) {
			visible = append(visible, r)
		}
	}
	writeJSON(w, http.StatusOK, checkpointListResponse{SessionID: sessionID, Checkpoints: visible})
}

func handleHarnessCheckpointRestore(w http.ResponseWriter, req *http.Request, deps *HarnessDeps, chats *ChatStreamSessions, allowedWorkdirRoots []string) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	store := checkpointStore(deps)
	if store == nil {
		writeError(w, http.StatusServiceUnavailable, "checkpoint yapılandırılmamış")
		return
	}
	sessionID, turnID := req.PathValue("session_id"), req.PathValue("turn_id")
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(turnID) == "" {
		writeError(w, http.StatusBadRequest, "session_id ve turn_id zorunlu")
		return
	}
	caller, err := deviceOwner(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var body checkpointRestoreRequest
	data, err := io.ReadAll(io.LimitReader(req.Body, maxCheckpointRestoreBody+1))
	if err != nil || len(data) > maxCheckpointRestoreBody {
		writeError(w, http.StatusBadRequest, "istek gövdesi okunamadı")
		return
	}
	if len(strings.TrimSpace(string(data))) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(data)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "geçersiz JSON: "+err.Error())
			return
		}
	}
	rep, err := store.Restore(sessionID, turnID, checkpoint.RestoreOptions{
		Force:        body.Force,
		Busy:         func() bool { return checkpointSessionBusy(deps, chats, sessionID) },
		AllowedRoots: checkpointRoots(deps, chats, sessionID, allowedWorkdirRoots),
		CheckOwner:   true,
		Caller:       caller,
	})
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, checkpointRestoreResponse{Report: rep})
	case errors.Is(err, checkpoint.ErrForbidden):
		writeError(w, http.StatusForbidden, "bu oturumun kayıtları başka bir cihaza ait")
	case errors.Is(err, checkpoint.ErrNotFound):
		writeError(w, http.StatusNotFound, "oturum ya da tur için checkpoint kaydı yok")
	case errors.Is(err, checkpoint.ErrConflict):
		writeJSON(w, http.StatusConflict, checkpointRestoreResponse{Report: rep,
			Error: "dosyalar tur sonrasında değişmiş ya da o anki halleri saklanamadı; hiçbir dosyaya dokunulmadı (force ile yine de geri alınır)"})
	case errors.Is(err, checkpoint.ErrAlreadyRestored):
		writeError(w, http.StatusConflict, "bu tur zaten geri alındı")
	case errors.Is(err, checkpoint.ErrBusy):
		writeError(w, http.StatusConflict, "oturumda süren bir tur var; bitince yeniden dene")
	default:
		log.Printf("httpapi: checkpoint geri alma: %v", err)
		writeError(w, http.StatusInternalServerError, "geri alma tamamlanamadı")
	}
}

// checkpointRoots are the roots a restore may write in: the workdir the
// gateway knows the session by (its live raw MCP session, its chat records),
// narrower than the configured roots and already checked against them when
// the session opened; else the configured allowed workdir roots. Nil when
// neither is known (only the checkpoint root is then refused).
func checkpointRoots(deps *HarnessDeps, chats *ChatStreamSessions, sessionID string, allowed []string) []string {
	var roots []string
	if deps != nil && deps.Bridges != nil {
		if wd := deps.Bridges.workDirOf(sessionID); wd != "" {
			roots = append(roots, wd)
		}
	}
	if chats != nil {
		roots = append(roots, chats.workDirsOf(sessionID)...)
	}
	if len(roots) > 0 {
		return roots
	}
	for _, r := range allowed {
		if r == winpath.EveryDrive {
			roots = append(roots, r)
			continue
		}
		if abs, err := filepath.Abs(expandHome(r)); err == nil {
			roots = append(roots, abs)
		}
	}
	return roots
}

// workDirOf is a raw /v1/mcp session's root, "" when unknown.
func (b *bridgeSessions) workDirOf(sessionID string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if s, ok := b.by[sessionID]; ok {
		return s.workDir
	}
	return ""
}

// workDirsOf are the workdirs of the chat records holding sessionID.
func (s *ChatStreamSessions) workDirsOf(sessionID string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, rec := range s.records {
		if rec.ID == sessionID && rec.WorkDir != "" {
			out = append(out, rec.WorkDir)
		}
	}
	return out
}

// checkpointSessionBusy reports whether a turn is running under sessionID
// anywhere this gateway can see: a native or durable harness turn (or an
// approval parked for the session), a /v1/mcp request in flight, a chat
// stream turn (claude/codex CLI over the bridge) holding its session.
//
// Task runner turns are seen by the store itself (checkpoint.Store.MarkActive,
// taskrunner.GatewayExecutor). Not seen: a CLI driving /v1/mcp between two of
// its requests (the bridge has no notion of a turn there), and a turn in
// another process (`amadeus chat` sharing the harness dir). Those can still
// race a restore file by file; the per-file locks keep each single write
// whole.
func checkpointSessionBusy(deps *HarnessDeps, chats *ChatStreamSessions, sessionID string) bool {
	if deps != nil {
		if deps.sessionBusy(sessionID) {
			return true
		}
		if deps.Bridges != nil && deps.Bridges.inFlight(sessionID) {
			return true
		}
	}
	return chats != nil && chats.sessionActive(sessionID)
}

// inFlight reports a /v1/mcp request under way for sessionID.
func (b *bridgeSessions) inFlight(sessionID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	s, ok := b.by[sessionID]
	return ok && s.inFlight > 0
}

// sessionActive reports a chat stream turn running under the chat's harness
// session id (chatSession.ID, the id its bridge records under).
func (s *ChatStreamSessions) sessionActive(sessionID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rec := range s.records {
		if rec.ID == sessionID && rec.active {
			return true
		}
	}
	return false
}
