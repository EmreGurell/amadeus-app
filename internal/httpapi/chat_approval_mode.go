package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"amadeus/internal/agents"
)

func handleChatApprovalMode(w http.ResponseWriter, req *http.Request, deps *HarnessDeps, sessions *ChatStreamSessions) {
	if req.Method == http.MethodGet {
		handleChatApprovalModeSession(w, req, sessions)
		return
	}
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "Yalnız GET ve POST destekleniyor")
		return
	}
	var body struct {
		SessionID string              `json:"session_id"`
		Mode      agents.ApprovalMode `json:"mode"`
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "Geçersiz onay modu isteği")
		return
	}
	if body.Mode == "" || !agents.ValidApprovalMode(body.Mode) {
		writeError(w, http.StatusBadRequest, "Geçersiz onay modu: ask, auto_risky veya full_auto olmalı")
		return
	}
	if body.SessionID == "" {
		writeError(w, http.StatusBadRequest, "session_id gerekli")
		return
	}
	applied, failed := writeChatApprovalMode(req.Context(), deps, body.SessionID, body.Mode)
	if failed != nil {
		failed(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"applied": applied})
}

// writeChatApprovalMode records mode as the chat's choice and sets its live
// gate to it: POST /v1/chat/approval-mode's write, shared with the
// permission preset (H5.1f). failed, when not nil, writes the answer the
// endpoint gives a write that did not take.
func writeChatApprovalMode(ctx context.Context, deps *HarnessDeps, sessionID string, mode agents.ApprovalMode) (applied bool, failed func(http.ResponseWriter)) {
	// Under the chat's mode lock (chat_mode_sync.go): a turn the gateway sends
	// on its own either reads this choice before it attaches its gate or has
	// its gate attached before this narrows the live one; one set up but not
	// attached yet is narrowed here.
	lock := chatModes.lock(sessionID, 0)
	defer chatModes.unlock(sessionID, lock, 1)
	lock.narrowLocked(mode)
	// Recorded even when no turn is live: the mode belongs to the conversation,
	// and room sub-agents dispatched later read it from here. A failed raise
	// stops here, before the live gate is widened; a failed withdrawal still
	// narrows the live gate below - the safe side - but is reported as not
	// applied: the user's choice was not stored as chosen.
	syncErr := syncSessionApprovalMode(ctx, deps, sessionID, mode)
	notStored := func(w http.ResponseWriter) {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": syncErr.Error(), "applied": false})
	}
	if syncErr != nil && mode == agents.ApprovalModeFullAuto {
		return false, notStored
	}
	if deps != nil && deps.Broker != nil {
		var err error
		applied, err = deps.Broker.SetChatMode(sessionID, mode)
		if err != nil {
			return false, func(w http.ResponseWriter) { writeError(w, http.StatusBadRequest, err.Error()) }
		}
	}
	// A withdrawal whose record could not be written but was deleted did take
	// effect: nothing is left to inherit, so it is not reported as a failure.
	if syncErr != nil && !withdrawalTookEffect(syncErr) {
		return false, notStored
	}
	return applied, nil
}

// chatSessionParam is the chat a GET names: session_id, the gateway's id, or
// cli_session_id, the provider's, resolved as GET /v1/chat/approval-mode
// resolves it. ok false has answered already.
func chatSessionParam(w http.ResponseWriter, req *http.Request, sessions *ChatStreamSessions) (string, bool) {
	q := req.URL.Query()
	id := q.Get("session_id")
	if id == "" && q.Get("cli_session_id") != "" {
		metadata, err := sessions.chatMetadataForCLI(q.Get("cli_session_id"))
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Sohbet oturum kimliği çözülemedi")
			return "", false
		}
		id = metadata.ID
	}
	if id == "" {
		writeError(w, http.StatusBadRequest, "session_id gerekli")
		return "", false
	}
	return id, true
}

// planModeBody is a chat's plan state as the plan-mode and preset endpoints
// answer it.
func planModeBody(ctx context.Context, deps *HarnessDeps, sessionID string, out map[string]any) (bool, error) {
	p, err := chatPlanMode(ctx, deps, sessionID)
	if err != nil {
		return false, err
	}
	if p.On {
		out["plan_source"] = p.Source
		if p.Reason != "" {
			out["plan_reason"] = p.Reason
		}
		if !p.UpdatedAt.IsZero() {
			out["plan_updated_at"] = p.UpdatedAt
		}
	}
	out["plan_mode"] = p.On
	return p.On, nil
}

// handleChatPlanMode is GET/POST /v1/chat/plan-mode (H5.1f): whether a chat
// stays in plan mode past its turns, and the person turning it on or off.
// Turning it off ends no turn and carries out no plan: a running turn keeps
// its lock until its plan is approved; the turns after it start unlocked.
func handleChatPlanMode(w http.ResponseWriter, req *http.Request, deps *HarnessDeps, sessions *ChatStreamSessions) {
	switch req.Method {
	case http.MethodGet:
		id, ok := chatSessionParam(w, req, sessions)
		if !ok {
			return
		}
		out := map[string]any{"session_id": id}
		if _, err := planModeBody(req.Context(), deps, id, out); err != nil {
			writeError(w, http.StatusInternalServerError, "Plan modu okunamadı")
			return
		}
		// The plan-mode answer's own names (source, reason) beside the
		// preset's (plan_source, ...).
		if v, ok := out["plan_source"]; ok {
			out["source"] = v
		}
		if v, ok := out["plan_reason"]; ok {
			out["reason"] = v
		}
		writeJSON(w, http.StatusOK, out)
	case http.MethodPost:
		var body struct {
			SessionID string `json:"session_id"`
			Enabled   *bool  `json:"enabled"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "Geçersiz plan modu isteği")
			return
		}
		if body.SessionID == "" {
			writeError(w, http.StatusBadRequest, "session_id gerekli")
			return
		}
		if body.Enabled == nil {
			writeError(w, http.StatusBadRequest, "enabled gerekli (true veya false)")
			return
		}
		if !validChatPlanSession(body.SessionID) {
			writeError(w, http.StatusBadRequest, "Plan modu yalnız sohbet oturumlarında var")
			return
		}
		if err := setChatPlanModeByUser(req.Context(), deps, body.SessionID, *body.Enabled); err != nil {
			// Turning it on took in the process (the mark) though not in the
			// record: partial. Turning it off did not take: the record still
			// says plan mode.
			out := map[string]any{"session_id": body.SessionID}
			if _, rerr := planModeBody(req.Context(), deps, body.SessionID, out); rerr != nil {
				out = map[string]any{"session_id": body.SessionID}
			}
			writePlanModeFailure(w, err, out, *body.Enabled)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"session_id": body.SessionID, "plan_mode": *body.Enabled})
	default:
		writeError(w, http.StatusMethodNotAllowed, "Yalnız GET ve POST destekleniyor")
	}
}

// setChatPlanModeByUser is the person's plan switch: on keeps the chat in
// plan mode (source user), off takes it out.
func setChatPlanModeByUser(ctx context.Context, deps *HarnessDeps, sessionID string, on bool) error {
	if on {
		return markChatPlanMode(ctx, deps, sessionID, chatPlanSourceUser, "")
	}
	return clearChatPlanMode(ctx, deps, sessionID)
}

// writePlanModeFailure answers a plan write whose durable record did not
// take: 503 without a session store, 500 for a failed write, with the error
// and the chat's real state as read back (out). partial: part of the request
// did take effect - plan mode on in the process, or a preset's approval mode
// - so the client shows the state in the body, not the one it asked for.
func writePlanModeFailure(w http.ResponseWriter, err error, out map[string]any, partial bool) {
	status, msg := http.StatusInternalServerError, "Plan modu kaydedilemedi: "+err.Error()
	if errors.Is(err, errChatPlanStore) {
		status, msg = http.StatusServiceUnavailable, "Plan modu saklanamıyor: "+err.Error()
	}
	out["error"] = msg
	if _, ok := out["applied"]; !ok {
		out["applied"] = false
	}
	if partial {
		out["partial"] = true
	}
	writeJSON(w, status, out)
}

// presetFailureBody is the chat's preset as read back for a failure answer;
// the bare session id when it cannot be read.
func presetFailureBody(ctx context.Context, deps *HarnessDeps, sessionID string) map[string]any {
	out, err := presetBody(ctx, deps, sessionID)
	if err != nil {
		return map[string]any{"session_id": sessionID}
	}
	return out
}

// handleChatPermissionPresets is GET /v1/chat/permission-presets (H5.1f):
// the one table, in its fixed order.
func handleChatPermissionPresets(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "Yalnız GET destekleniyor")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"presets": agents.PermissionPresets()})
}

// handleChatPermissionPreset is GET/POST /v1/chat/permission-preset (H5.1f):
// a chat's preset is its recorded approval mode paired with its plan mode,
// and writing one goes through those two writes (writeChatApprovalMode, the
// plan mark) - there is no third state. Plan closes the lock and keeps the
// mode; every other preset sets its mode first, and only once that took
// takes the chat out of plan mode, so a failed write never leaves it wider
// than before.
func handleChatPermissionPreset(w http.ResponseWriter, req *http.Request, deps *HarnessDeps, sessions *ChatStreamSessions) {
	switch req.Method {
	case http.MethodGet:
		id, ok := chatSessionParam(w, req, sessions)
		if !ok {
			return
		}
		out, err := presetBody(req.Context(), deps, id)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "İzin hazır ayarı okunamadı")
			return
		}
		writeJSON(w, http.StatusOK, out)
	case http.MethodPost:
		var body struct {
			SessionID string `json:"session_id"`
			Preset    string `json:"preset"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "Geçersiz izin hazır ayarı isteği")
			return
		}
		preset, known := agents.PermissionPresetByID(body.Preset)
		if !known {
			writeError(w, http.StatusBadRequest, "Geçersiz izin hazır ayarı: plan, ask, auto_risky veya full_auto olmalı")
			return
		}
		if body.SessionID == "" {
			writeError(w, http.StatusBadRequest, "session_id gerekli")
			return
		}
		if !validChatPlanSession(body.SessionID) {
			writeError(w, http.StatusBadRequest, "İzin hazır ayarı yalnız sohbet oturumlarında var")
			return
		}
		applied := false
		if preset.Plan {
			if err := setChatPlanModeByUser(req.Context(), deps, body.SessionID, true); err != nil {
				// On in the process, not in the record.
				writePlanModeFailure(w, err, presetFailureBody(req.Context(), deps, body.SessionID), true)
				return
			}
		} else {
			var failed func(http.ResponseWriter)
			if applied, failed = writeChatApprovalMode(req.Context(), deps, body.SessionID, preset.ApprovalMode); failed != nil {
				failed(w)
				return
			}
			if err := setChatPlanModeByUser(req.Context(), deps, body.SessionID, false); err != nil {
				// The mode took, the chat is still in plan mode: the body says
				// both (preset plan, the new approval_mode).
				out := presetFailureBody(req.Context(), deps, body.SessionID)
				out["applied"] = applied
				writePlanModeFailure(w, err, out, true)
				return
			}
		}
		out, err := presetBody(req.Context(), deps, body.SessionID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "İzin hazır ayarı okunamadı")
			return
		}
		out["applied"] = applied
		writeJSON(w, http.StatusOK, out)
	default:
		writeError(w, http.StatusMethodNotAllowed, "Yalnız GET ve POST destekleniyor")
	}
}

// presetBody is a chat's preset as read back from the two records: preset
// "" when no approval mode is recorded and it is not in plan mode (the
// agent's own default mode applies).
func presetBody(ctx context.Context, deps *HarnessDeps, sessionID string) (map[string]any, error) {
	mode, err := recordedChatMode(ctx, deps, sessionID)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"session_id": sessionID, "approval_mode": string(mode)}
	plan, err := planModeBody(ctx, deps, sessionID, out)
	if err != nil {
		return nil, err
	}
	out["preset"] = agents.PermissionPresetFor(mode, plan)
	return out, nil
}

// Resolve the provider alias when an existing chat has not received its first
// stream event yet. Backend row IDs and heartbeat IDs are never gate keys.
func handleChatApprovalModeSession(w http.ResponseWriter, req *http.Request, sessions *ChatStreamSessions) {
	metadata, err := sessions.chatMetadataForCLI(req.URL.Query().Get("cli_session_id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Sohbet oturum kimliği çözülemedi")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"session_id": metadata.ID})
}
