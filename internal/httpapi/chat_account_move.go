package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"amadeus/internal/agents"
	"amadeus/internal/claudesessions"
	"amadeus/internal/sessioncarry"
)

// Moving a limited Claude CLI chat to another Claude account, history and all
// (H8.5b), on a gateway started with -claude-import (the routes and the
// capability below are absent without it, or without the chats' store).
//
// A running CLI chat is bound to its account because the CLI's session file
// lives in that account's config directory. A turn never switches it by
// itself (TestBridgeFailoverResumedChatStaysOnItsAccount). This is the person's
// own choice, made on the usage limit card:
//
//   - GET /v1/chat/account-move?cli_session_id= answers the chat's account and
//     the accounts it could move to, by the router's own candidate rule.
//   - POST /v1/chat/account-move copies the chat's session file to the same
//     place in the target account's config directory (same id) and only then
//     binds the chat's record to the target. A failure leaves the chat where it
//     was; the source file is only read.
//
// Owner only. Logs carry a code and counts, never an id, a path or a title.

// accountMoveCapability is GET /v1/meta's name for the route.
const accountMoveCapability = "chat.account_move"

// maxAccountMoveBody bounds the move request.
const maxAccountMoveBody = 8 << 10

type accountMoveView struct {
	AccountID string   `json:"account_id"`
	Targets   []string `json:"targets"`
}

type accountMoveBody struct {
	CLISessionID  string `json:"cli_session_id"`
	AccountID     string `json:"account_id"`
	FromAccountID string `json:"from_account_id"`
}

// moveAgentRefusal is why a chat of this target may not move to account: its
// agent is gone, runs on the native engine, or is pinned to another account (a
// move would override the pin). Empty code: it may.
func (a *claudeSessionsAPI) moveAgentRefusal(target, account string) (string, string) {
	switch {
	case target == "brand:claude":
		return "", ""
	case !strings.HasPrefix(target, "agent:"):
		return "chat_unsupported", "this chat cannot be moved to another account"
	}
	var agent agents.Agent
	ok := false
	if a.agents != nil {
		agent, ok = a.agents.Resolve(strings.TrimPrefix(target, "agent:"))
	}
	if !ok || agent.Brand != "claude" || agent.Engine == agents.EngineNative {
		return "agent_unavailable", "the chat's agent is not available to move it"
	}
	if agent.AccountID != "" && agent.AccountID != account {
		return "agent_pinned", "the chat's agent is pinned to another account"
	}
	return "", ""
}

// moveTargets are the accounts a chat bound to from may move to: the router's
// candidates (active, not cooling down, resolvable here; the rule failover and
// the card's "has a fallback" use) that are also Claude CLI accounts with a
// login folder on this machine, without from, and that the chat's agent allows.
func (a *claudeSessionsAPI) moveTargets(target, from string) []string {
	out := []string{}
	if a.router == nil {
		return out
	}
	for _, acc := range a.router.UsableOthers("claude", from) {
		if _, code, _ := a.claudeImportAccount(acc.ID); code != "" {
			continue
		}
		if code, _ := a.moveAgentRefusal(target, acc.ID); code != "" {
			continue
		}
		out = append(out, acc.ID)
	}
	return out
}

func (a *claudeSessionsAPI) serveAccountMove(w http.ResponseWriter, req *http.Request) {
	if !ownerOnly(w, req) {
		return
	}
	switch req.Method {
	case http.MethodGet:
		a.serveAccountMoveTargets(w, req)
	case http.MethodPost:
		a.serveAccountMovePost(w, req)
	default:
		w.Header().Set("Allow", "GET, POST")
		writeError(w, http.StatusMethodNotAllowed, "only GET and POST are supported")
	}
}

func (a *claudeSessionsAPI) serveAccountMoveTargets(w http.ResponseWriter, req *http.Request) {
	query := req.URL.Query()
	id := query.Get("cli_session_id")
	if !claudesessions.ValidID(id) {
		claudeError(w, http.StatusBadRequest, "invalid_id", "cli_session_id is not valid")
		return
	}
	view := accountMoveView{Targets: []string{}}
	meta, active, found, err := a.sessions.resumeTarget("claude", id)
	if err != nil {
		a.logf("claude-sessions: move targets failed (lookup_failed)")
		claudeError(w, http.StatusInternalServerError, "move_failed", "the chat could not be looked up")
		return
	}
	if !found || active {
		writeJSON(w, http.StatusOK, view)
		return
	}
	from := meta.AccountID
	// A chat imported from the terminal whose first turn never ran has no
	// account in its record: the one the app knows it by is the source.
	if from == "" {
		if hint := query.Get("from_account_id"); hint != "" {
			if _, code, _ := a.claudeAccountDir(hint, false); code == "" {
				from = hint
			}
		}
	}
	view.AccountID = meta.AccountID
	view.Targets = a.moveTargets(meta.Target, from)
	writeJSON(w, http.StatusOK, view)
}

func (a *claudeSessionsAPI) serveAccountMovePost(w http.ResponseWriter, req *http.Request) {
	var body accountMoveBody
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, maxAccountMoveBody)).Decode(&body); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			claudeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "request body is too large")
			return
		}
		claudeError(w, http.StatusBadRequest, "invalid_body", "request body is not valid JSON")
		return
	}
	if !claudesessions.ValidID(body.CLISessionID) {
		claudeError(w, http.StatusBadRequest, "invalid_id", "cli_session_id is not valid")
		return
	}
	refuse := func(status int, code, message string) {
		a.logf("claude-sessions: move refused (%s)", code)
		claudeError(w, status, code, message)
	}
	rec, key, err := a.sessions.holdForMove(body.CLISessionID)
	switch {
	case errors.Is(err, errMoveNoRecord):
		refuse(http.StatusUnprocessableEntity, "workdir_required", "the chat is not known here, so its folder is not either")
		return
	case errors.Is(err, errChatConflict):
		refuse(http.StatusConflict, "chat_busy", "the chat is running; wait for it to finish")
		return
	case err != nil:
		a.logf("claude-sessions: move failed (hold_failed)")
		claudeError(w, http.StatusInternalServerError, "move_failed", "the chat could not be held for the move")
		return
	}
	// However the move ends, the chat is let go: no grant or rebind mark is
	// left behind, and its next turn runs as before.
	defer a.sessions.release(rec)
	meta := a.sessions.snapshot(rec)

	toDir, code, message := a.claudeImportAccount(body.AccountID)
	if code != "" {
		refuse(http.StatusUnprocessableEntity, code, message)
		return
	}
	// The record's own account is the source. Only a record that names none (a
	// chat imported from the terminal whose first turn never ran) takes the one
	// the request names, after the same account checks.
	from, requireActive := meta.AccountID, false
	if from == "" {
		from, requireActive = body.FromAccountID, true
	}
	fromDir, code, message := a.claudeAccountDir(from, requireActive)
	if code != "" {
		refuse(http.StatusUnprocessableEntity, code, message)
		return
	}
	if from == body.AccountID {
		a.logf("claude-sessions: move ok (same account)")
		writeJSON(w, http.StatusOK, map[string]string{"account_id": body.AccountID})
		return
	}
	if meta.WorkDir == "" {
		refuse(http.StatusUnprocessableEntity, "workdir_required", "the chat names no folder")
		return
	}
	if code, message := a.moveAgentRefusal(meta.Target, body.AccountID); code != "" {
		refuse(http.StatusConflict, code, message)
		return
	}
	usable := false
	for _, id := range a.moveTargets(meta.Target, from) {
		usable = usable || id == body.AccountID
	}
	if !usable {
		refuse(http.StatusConflict, "account_unavailable", "the account is not available right now")
		return
	}
	// The chat may still lie in the directory of an earlier login of its account.
	// Best effort: Move says when the file is not there.
	if _, err := sessioncarry.Ensure("claude", a.configBaseDir, fromDir, meta.ProviderID); err != nil {
		a.logf("claude-sessions: a chat of an earlier login could not be brought over")
	}
	if err := a.lister.Move(fromDir, toDir, meta.WorkDir, meta.ProviderID); err != nil {
		status, code, message := classifyClaudeMoveError(err)
		a.logf("claude-sessions: move failed (%s)", code)
		claudeError(w, status, code, message)
		return
	}
	if err := a.sessions.commitMove(rec, key, body.AccountID); err != nil {
		a.logf("claude-sessions: move failed (record_not_saved)")
		claudeError(w, http.StatusInternalServerError, "move_failed", "the chat's record could not be saved; it stays on its account")
		return
	}
	a.logf("claude-sessions: move ok")
	writeJSON(w, http.StatusOK, map[string]string{"account_id": body.AccountID})
}

// classifyClaudeMoveError names a failure of the file copy: the import's
// codes where they fit, and its own for a file that is not there or is a link.
func classifyClaudeMoveError(err error) (int, string, string) {
	switch {
	case errors.Is(err, claudesessions.ErrSourceMissing):
		return http.StatusNotFound, "session_file_missing", "the chat's file is not in its account's folder"
	case errors.Is(err, claudesessions.ErrNotRegular):
		return http.StatusUnprocessableEntity, "source_unsafe", "the chat's file is a link or not a regular file; it was not copied"
	case errors.Is(err, claudesessions.ErrTooLarge), errors.Is(err, claudesessions.ErrWorkdirTooLong),
		errors.Is(err, claudesessions.ErrWorkdirUnverified), errors.Is(err, claudesessions.ErrUnsafeTarget),
		errors.Is(err, claudesessions.ErrNothingToCopy):
		return classifyClaudeImportError(err)
	}
	return http.StatusInternalServerError, "move_failed", "the chat could not be copied"
}
