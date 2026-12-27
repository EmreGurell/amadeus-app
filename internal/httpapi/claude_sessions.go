package httpapi

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/claudesessions"
	"amadeus/internal/router"
)

// Continuing a chat started with Claude Code in the terminal (H8.5a), on a
// gateway started with -claude-import only: with the switch off nothing here
// is built, its routes are not registered and its capability is not offered.
//
//   - GET /v1/claude-sessions lists the terminal's chats (newest first, a page
//     at a time) from the files under ~/.claude/projects (or -claude-import-dir).
//   - POST /v1/claude-sessions/{id}/import copies one into the chosen Claude
//     account's config directory under a NEW uuid, in the folder the CLI looks
//     in for the chat's workdir, and answers with that uuid and the visible
//     history. The app then opens a normal chat whose first turn resumes the
//     uuid: no change to the turn path. The terminal's file is only read.
//
// Both are for the owner only. Logs carry counts, sizes and an error class,
// never a title, a prompt, a path or a session id.

// claudeImportCapability is GET /v1/meta's name for these routes.
const claudeImportCapability = "chat.claude_import"

// maxClaudeImportBody bounds the import request ({account_id, workdir}).
const maxClaudeImportBody = 8 << 10

const maxClaudeSessionQuery = 200

// WithClaudeImport turns on the routes above over the sessions lister l. Nil
// (the default) leaves them out.
func WithClaudeImport(l *claudesessions.Lister) HandlerOption {
	return func(config *handlerConfig) { config.claudeImport = l }
}

type claudeSessionsAPI struct {
	lister        *claudesessions.Lister
	accounts      *accounts.Table
	configBaseDir string
	roots         []string
	workspace     string
	logf          func(format string, args ...any)
	// For the chat account move (chat_account_move.go): the chats' records, the
	// router's candidate rule and the agents a chat may belong to.
	sessions *ChatStreamSessions
	router   *router.Router
	agents   *agents.Table
}

// claudeAllowedRoots are the roots a chat turn's workdir must lie in: the
// allowed roots and the gateway's own chat workspace (see ChatStreamSessions.Open);
// none when no roots are configured.
func claudeAllowedRoots(roots []string, sessions *ChatStreamSessions) []string {
	if len(roots) == 0 {
		return nil
	}
	allowed := append([]string{}, roots...)
	if sessions != nil && sessions.workspace != "" {
		allowed = append(allowed, sessions.workspace)
	}
	return allowed
}

func newClaudeSessionsAPI(config handlerConfig, accountTable *accounts.Table, accountAuth *AccountAuthDeps, r *router.Router, agentTable *agents.Table) *claudeSessionsAPI {
	base := accounts.DefaultConfigBaseDir
	if accountAuth != nil {
		base = accountAuth.ConfigBaseDir
	}
	return &claudeSessionsAPI{lister: config.claudeImport, accounts: accountTable, configBaseDir: base,
		roots: claudeAllowedRoots(config.allowedWorkdirRoots, config.chatSessions), logf: log.Printf,
		sessions: config.chatSessions, router: r, agents: agentTable}
}

func (a *claudeSessionsAPI) register(mux *http.ServeMux) {
	mux.HandleFunc("/v1/claude-sessions", a.serveList)
	mux.HandleFunc("/v1/claude-sessions/{id}/import", a.serveImport)
	// Moving a chat needs the chats' records; without the store the route is absent.
	if a.sessions != nil {
		mux.HandleFunc("/v1/chat/account-move", a.serveAccountMove)
	}
}

func claudeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"error": message, "code": code})
}

// ownerOnly refuses a request that carries a paired device's id, as the hook
// list does; true when the request may go on.
func ownerOnly(w http.ResponseWriter, req *http.Request) bool {
	if len(req.Header.Values(deviceIDHeader)) == 0 {
		return true
	}
	if _, err := deviceOwner(req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid device id")
		return false
	}
	claudeError(w, http.StatusForbidden, "owner_only", "owner only")
	return false
}

type claudeSessionView struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Workdir   string `json:"workdir"`
	WorkdirOK bool   `json:"workdir_ok"`
	UpdatedAt string `json:"updated_at"`
	SizeBytes int64  `json:"size_bytes"`
	TooLarge  bool   `json:"too_large"`
}

type claudeSessionsPage struct {
	Sessions   []claudeSessionView `json:"sessions"`
	NextCursor string              `json:"next_cursor"`
	Truncated  bool                `json:"truncated"`
}

func (a *claudeSessionsAPI) workdirOK(workdir string, memo map[string]bool) bool {
	if workdir == "" {
		return false
	}
	if ok, seen := memo[workdir]; seen {
		return ok
	}
	_, err := validateWorkdir(workdir, a.roots)
	memo[workdir] = err == nil
	return err == nil
}

func (a *claudeSessionsAPI) serveList(w http.ResponseWriter, req *http.Request) {
	if !ownerOnly(w, req) {
		return
	}
	if req.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	query := req.URL.Query()
	opts := claudesessions.ListOptions{Cursor: query.Get("cursor"), Query: query.Get("q")}
	if raw := query.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			claudeError(w, http.StatusBadRequest, "invalid_limit", "limit must be a positive number")
			return
		}
		opts.Limit = n
	}
	if len([]rune(opts.Query)) > maxClaudeSessionQuery {
		claudeError(w, http.StatusBadRequest, "invalid_query", "q is too long")
		return
	}
	res, err := a.lister.List(opts)
	if errors.Is(err, claudesessions.ErrBadCursor) {
		claudeError(w, http.StatusBadRequest, "invalid_cursor", "cursor is not valid")
		return
	}
	if err != nil {
		a.logf("claude-sessions: list failed (list_failed)")
		claudeError(w, http.StatusInternalServerError, "list_failed", "sessions could not be listed")
		return
	}
	memo := map[string]bool{}
	page := claudeSessionsPage{Sessions: make([]claudeSessionView, 0, len(res.Sessions)), NextCursor: res.NextCursor, Truncated: res.Truncated}
	for _, s := range res.Sessions {
		page.Sessions = append(page.Sessions, claudeSessionView{ID: s.ID, Title: s.Title, Workdir: s.Workdir,
			WorkdirOK: a.workdirOK(s.Workdir, memo), UpdatedAt: s.UpdatedAt.UTC().Format(time.RFC3339),
			SizeBytes: s.SizeBytes, TooLarge: s.TooLarge})
	}
	a.logf("claude-sessions: list n=%d truncated=%t", len(page.Sessions), page.Truncated)
	writeJSON(w, http.StatusOK, page)
}

type claudeImportBody struct {
	AccountID string `json:"account_id"`
	Workdir   string `json:"workdir"`
}

type claudeImportResponse struct {
	CLISessionID   string                `json:"cli_session_id"`
	Workdir        string                `json:"workdir"`
	Title          string                `json:"title"`
	Model          string                `json:"model"`
	Items          []claudesessions.Item `json:"items"`
	ItemsTruncated bool                  `json:"items_truncated"`
	SkippedLines   int                   `json:"skipped_lines"`
}

// claudeImportAccount is the account's config directory when it is an enabled
// Claude CLI account (a login of its own, not an API key or a local model).
func (a *claudeSessionsAPI) claudeImportAccount(id string) (string, string, string) {
	return a.claudeAccountDir(id, true)
}

// claudeAccountDir is claudeImportAccount; requireActive false also takes an
// account that was switched off since (the source of a move: its file is only read).
func (a *claudeSessionsAPI) claudeAccountDir(id string, requireActive bool) (string, string, string) {
	if a.accounts == nil || id == "" {
		return "", "account_invalid", "account_id is not a Claude account"
	}
	account, ok := a.accounts.Resolve(id)
	if !ok || account.Brand != "claude" || (requireActive && !account.Active) || account.Local || account.EffectiveAuth() != accounts.AuthSubscriptionCLI {
		return "", "account_invalid", "account_id is not an enabled Claude account"
	}
	dir, err := accounts.ResolveConfigDir(a.configBaseDir, account)
	if errors.Is(err, accounts.ErrNoConfigDir) {
		return "", "account_not_logged_in", "this account has no login on this machine"
	}
	if err != nil {
		return "", "account_invalid", "the account's config directory could not be resolved"
	}
	return dir.Path, "", ""
}

func (a *claudeSessionsAPI) serveImport(w http.ResponseWriter, req *http.Request) {
	if !ownerOnly(w, req) {
		return
	}
	if req.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	id := req.PathValue("id")
	if !claudesessions.ValidID(id) {
		claudeError(w, http.StatusBadRequest, "invalid_id", "session id is not valid")
		return
	}
	var body claudeImportBody
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, maxClaudeImportBody))
	if err := dec.Decode(&body); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			claudeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "request body is too large")
			return
		}
		claudeError(w, http.StatusBadRequest, "invalid_body", "request body is not valid JSON")
		return
	}
	entry, found, err := a.lister.Find(id)
	if err != nil {
		a.logf("claude-sessions: import failed (find_failed)")
		claudeError(w, http.StatusInternalServerError, "import_failed", "the session could not be looked up")
		return
	}
	if !found {
		claudeError(w, http.StatusNotFound, "not_found", "session not found")
		return
	}
	if entry.Size > claudesessions.MaxCopyBytes {
		a.logf("claude-sessions: import refused (session_too_large) size=%d", entry.Size)
		claudeError(w, http.StatusRequestEntityTooLarge, "session_too_large", "the session file is too large to continue here")
		return
	}
	configDir, code, message := a.claudeImportAccount(body.AccountID)
	if code != "" {
		a.logf("claude-sessions: import refused (%s)", code)
		claudeError(w, http.StatusUnprocessableEntity, code, message)
		return
	}
	workdir := body.Workdir
	if workdir == "" {
		workdir = a.lister.Workdir(entry)
	}
	if workdir == "" {
		claudeError(w, http.StatusUnprocessableEntity, "workdir_required", "the session names no folder; choose one")
		return
	}
	canonical, err := validateWorkdir(workdir, a.roots)
	if err != nil {
		code, message := "workdir_invalid", "the folder does not exist or is not a folder"
		// With roots set, validateWorkdir names every failure "outside the
		// roots"; a folder that is not there is told apart for the person.
		if info, serr := os.Stat(expandHome(workdir)); serr == nil && info.IsDir() && errors.Is(err, errWorkdirOutsideRoots) {
			code, message = "workdir_outside_roots", "the folder is outside the allowed roots"
		}
		a.logf("claude-sessions: import refused (%s)", code)
		claudeError(w, http.StatusUnprocessableEntity, code, message)
		return
	}
	imported, err := a.lister.Import(entry, configDir, canonical)
	if err != nil {
		status, code, message := classifyClaudeImportError(err)
		a.logf("claude-sessions: import failed (%s)", code)
		claudeError(w, status, code, message)
		return
	}
	h := imported.History
	if h.Items == nil {
		h.Items = []claudesessions.Item{}
	}
	a.logf("claude-sessions: import ok items=%d truncated=%t skipped=%d bytes=%d", len(h.Items), h.ItemsTruncated, h.SkippedLines, entry.Size)
	writeJSON(w, http.StatusOK, claudeImportResponse{CLISessionID: imported.ID, Workdir: canonical, Title: h.Title, Model: h.Model,
		Items: h.Items, ItemsTruncated: h.ItemsTruncated, SkippedLines: h.SkippedLines})
}

func classifyClaudeImportError(err error) (status int, code, message string) {
	switch {
	case errors.Is(err, claudesessions.ErrTooLarge):
		return http.StatusRequestEntityTooLarge, "session_too_large", "the session file is too large to continue here"
	case errors.Is(err, claudesessions.ErrWorkdirTooLong):
		return http.StatusUnprocessableEntity, "workdir_too_long", "the folder's path is too long for Claude Code's project folder name"
	case errors.Is(err, claudesessions.ErrWorkdirUnverified):
		return http.StatusUnprocessableEntity, "workdir_unsupported_chars", "the folder's path has a character that is not supported"
	case errors.Is(err, claudesessions.ErrUnsafeTarget):
		return http.StatusConflict, "target_unsafe", "the account's project folder is a link; it was not written"
	case errors.Is(err, claudesessions.ErrNothingToCopy):
		return http.StatusUnprocessableEntity, "session_empty", "the session file has no complete line yet"
	case errors.Is(err, claudesessions.ErrNotRegular):
		return http.StatusNotFound, "not_found", "session not found"
	}
	return http.StatusInternalServerError, "import_failed", "the session could not be copied"
}
