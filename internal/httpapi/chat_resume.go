package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/chatresume"
	"amadeus/internal/router"
)

// The gateway's own automatic resume after a usage limit (VPS-1b), on a
// gateway started with -chat-auto-resume only: with the switch off nothing
// here is built, its routes are not registered, its capability is not
// offered and the turn hooks stay nil.
//
//   - When a client's turn of a chat with a record (bridge or native) ends on
//     a usage limit whose reset time the provider, the usage service or the
//     server stated, the turn's recipe is kept with an intent
//     (internal/chatresume): armed when the turn asked for it (auto_resume),
//     kept off (cancelled, not_requested) otherwise, so the person can still
//     turn it on and the gateway then has the recipe. An estimated reset time
//     is never written; why the limit was not kept is remembered in memory
//     (chatResume.notes) for the card's answer.
//   - Every new turn of the chat, whoever sent it, cancels its open intent.
//   - When an armed intent's time comes, the chat is checked again and the
//     turn is sent with the short continue message (never the user's message,
//     never an attachment), on the narrower of the recipe's approval mode and
//     the chat's current one. A chat whose mode asks nothing is sent only if
//     the owner allowed it for that chat (unattended); else it is blocked.
//   - The turn the gateway sent never makes a new intent when it ends on a
//     limit again: its intent is noted (resume_hit_limit).

// chatResumePrompt is the desktop's continue message (usage-limit-resume.ts
// CONTINUE_PROMPT), word for word.
const chatResumePrompt = "Kullanım limiti nedeniyle yarıda kaldı. Kaldığın yerden devam et; tamamlanmış adımları yeniden yapma."

// chatResumeInputMarker is the journal user message's marker of the gateway's
// resume, in the shape the desktop puts on its own (usage-limit.ts
// AUTO_RESUME_INPUT_KEY with "continue").
const chatResumeInputMarker = `{"auto_resume":"` + chatResumeInputKind + `"}`

// chatResumeInputKind is the marker's value; the turn listing names a resume
// turn with it too (turnregistry.Info.AutoResume).
const chatResumeInputKind = "continue"

// chatResumeSetupTimeout bounds the setup of a resume turn (the project
// instructions' read, a native turn's preparation); the turn runs on its own.
// Below chatresume.CloseWait, so a closing scheduler is not held past it.
const chatResumeSetupTimeout = 20 * time.Second

// chatResumeMaxNotes bounds the limits remembered as not kept.
const chatResumeMaxNotes = 256

// Reason codes this file writes on an intent, or answers with. Short, fixed
// codes: never an error's text, a path or an address.
const (
	resumeReasonRecipe          = "recipe_unreadable"
	resumeReasonChatNotFound    = "chat_not_found"
	resumeReasonChatBusy        = "chat_busy"
	resumeReasonTargetChanged   = "target_changed"
	resumeReasonFolderChanged   = "folder_changed"
	resumeReasonFolderMissing   = "folder_missing"
	resumeReasonHistoryUnsaved  = "history_unsaved"
	resumeReasonAccountChanged  = "account_changed"
	resumeReasonNoAccount       = "no_account"
	resumeReasonProjectNotFound = "project_not_found"
	resumeReasonProjectDown     = "project_unavailable"
	resumeReasonChatConflict    = "chat_conflict"
	resumeReasonInvalid         = "invalid_request"
	resumeReasonNotFound        = "not_found"
	resumeReasonUpstream        = "upstream_unavailable"
	resumeReasonUnavailable     = "unavailable"
	resumeReasonStartFailed     = "start_failed"
	resumeReasonUnattended      = "unattended_required"
	resumeReasonModeUnknown     = "approval_mode_unreadable"
	resumeReasonCancelled       = "cancelled"

	// Why a limit was not kept (notes; answered by PUT).
	resumeNoteUntrusted  = "reset_time_untrusted"
	resumeNoteTooSoon    = "reset_too_soon"
	resumeNoteTooFar     = "reset_too_far"
	resumeNoteNoSession  = "no_session"
	resumeNoteTooLarge   = "recipe_too_large"
	resumeNoteUnreadable = "record_unreadable"
	resumeNoteNotKept    = "not_recorded"
)

// chatResumeRecipe is what a resume turn is rebuilt from: the request's
// target and settings and the chat's session as the limit left it. Never the
// prompt, the display prompt, attachments, skills, a branch, an action, a
// room delivery, wait_for_account or a client message id: the resume sends
// the fixed continue message with none of them (the desktop's continue
// message carries no skill either).
type chatResumeRecipe struct {
	AgentID        string `json:"agent_id,omitempty"`
	Brand          string `json:"brand,omitempty"`
	AccountID      string `json:"account_id,omitempty"`
	CLISessionID   string `json:"cli_session_id"`
	WorkDir        string `json:"workdir,omitempty"`
	ChatProjectID  *int   `json:"chat_project_id,omitempty"`
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	Fast           bool   `json:"fast,omitempty"`
	PlanMode       bool   `json:"plan_mode,omitempty"`
	ApprovalMode   string `json:"approval_mode,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	SessionID      string `json:"session_id,omitempty"`
}

// chatResumeRecipeOf is the recipe of a limited turn. The session is the
// record's (its alias after a failover or rebind), never the id the request
// came with; a brand chat's account is the record's when it is bound to one.
func chatResumeRecipeOf(body chatStreamRequest, record chatMetadata) chatResumeRecipe {
	r := chatResumeRecipe{
		AgentID: body.AgentID, Brand: body.Brand, CLISessionID: record.ProviderID, WorkDir: body.WorkDir,
		ChatProjectID: body.ChatProjectID, Model: body.Model, Effort: body.Effort, Fast: body.Fast,
		PlanMode: body.PlanMode, ApprovalMode: string(body.ApprovalMode), SessionID: body.SessionID,
	}
	if journalIDPattern.MatchString(body.ConversationID) {
		r.ConversationID = body.ConversationID
	}
	if body.AgentID == "" {
		r.AccountID = body.AccountID
		if record.AccountID != "" {
			r.AccountID = record.AccountID
		}
	}
	return r
}

// request is the resume turn's body: the recipe, the continue message and
// nothing else the user sent.
func (r chatResumeRecipe) request() chatStreamRequest {
	return chatStreamRequest{
		AgentID: r.AgentID, Brand: r.Brand, AccountID: r.AccountID, CLISessionID: r.CLISessionID,
		WorkDir: r.WorkDir, ChatProjectID: r.ChatProjectID, Model: r.Model, Effort: r.Effort, Fast: r.Fast,
		PlanMode: r.PlanMode, ApprovalMode: agents.ApprovalMode(r.ApprovalMode), SessionID: r.SessionID,
		ConversationID: r.ConversationID, Prompt: chatResumePrompt, autoResumed: true,
	}
}

// chatResumeBodySeen, set by tests, is given every resume turn's body right
// before it is started.
var chatResumeBodySeen func(chatStreamRequest)

// chatResumeModeClaimed, set by tests, is told of a resume turn's mode kept
// (the chat's lock let go), before the turn is set up.
var chatResumeModeClaimed func(chatID string)

// chatResumeTurnStarted, set by tests, is told of a resume turn started,
// before fire reports it.
var chatResumeTurnStarted func(turnID string)

type chatResumeNote struct {
	chatID string
	reason string
}

// chatResume ties the intents' scheduler to the chat turns.
type chatResume struct {
	sched   *chatresume.Scheduler
	starter *chatTurnStarter
	logf    func(string, ...any)

	mu        sync.Mutex
	notes     map[string]chatResumeNote // by limit turn id
	noteOrder []string
}

func newChatResume(sched *chatresume.Scheduler, starter *chatTurnStarter, logf func(string, ...any)) *chatResume {
	return &chatResume{sched: sched, starter: starter, logf: logf, notes: make(map[string]chatResumeNote)}
}

// start wires the fire callback and starts the clock: intents left on disk by
// an earlier run fire from here on.
func (c *chatResume) start() error {
	if err := c.sched.SetFire(c.fire); err != nil {
		return err
	}
	return c.sched.Start()
}

// note remembers why a limit was not kept, in memory only (bounded): an
// estimated reset time never reaches the disk.
func (c *chatResume) note(limitTurnID, chatID, reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.notes[limitTurnID]; !ok {
		c.noteOrder = append(c.noteOrder, limitTurnID)
	}
	c.notes[limitTurnID] = chatResumeNote{chatID: chatID, reason: reason}
	for len(c.noteOrder) > chatResumeMaxNotes {
		delete(c.notes, c.noteOrder[0])
		c.noteOrder = c.noteOrder[1:]
	}
}

func (c *chatResume) noteOf(limitTurnID string) (chatResumeNote, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, ok := c.notes[limitTurnID]
	return n, ok
}

// turnStarted cancels the chat's open intent: a new turn of it started,
// whoever sent it. The gateway's own resume turn finds its intent firing and
// leaves it. On the turn's path: one short write at most.
func (c *chatResume) turnStarted(info chatTurnStartedInfo) {
	if info.ChatID == "" {
		return
	}
	_, err := c.sched.CancelForChat(info.ChatID, chatresume.ReasonNewTurn)
	switch {
	case err == nil, errors.Is(err, chatresume.ErrFiring), errors.Is(err, chatresume.ErrNotFound), errors.Is(err, chatresume.ErrClosed):
	default:
		c.logf("chat resume: an open intent could not be cancelled for a new turn (%s)", chatresume.ErrorClass(err))
	}
}

// turnFinished keeps a limited client turn's recipe (see the file's doc).
func (c *chatResume) turnFinished(o chatTurnOutcome) {
	if !o.UsageLimited() || o.ChatID == "" || !o.hasRecord {
		return
	}
	if o.Source == chatTurnFromGateway {
		// One try, no chain: the resume's own turn hit the limit again.
		if _, err := c.sched.NoteFiredTurn(o.ChatID, o.TurnID, chatresume.ReasonResumeLimited); err != nil &&
			!errors.Is(err, chatresume.ErrNotFound) && !errors.Is(err, chatresume.ErrClosed) {
			c.logf("chat resume: a resumed turn's second limit could not be noted (%s)", chatresume.ErrorClass(err))
		}
		return
	}
	limit := o.LastError
	if limit.RetryAt.IsZero() || !chatresume.TrustedSource(limit.RetrySource) {
		c.note(o.TurnID, o.ChatID, resumeNoteUntrusted)
		return
	}
	recipe := chatResumeRecipeOf(o.body, o.record)
	if recipe.CLISessionID == "" {
		// Nothing named the chat's session: a resume would open a new chat.
		c.note(o.TurnID, o.ChatID, resumeNoteNoSession)
		return
	}
	data, err := json.Marshal(recipe)
	if err != nil || len(data) > chatresume.MaxRecipeBytes {
		c.logf("chat resume: a limited turn's recipe is too large; nothing is kept")
		c.note(o.TurnID, o.ChatID, resumeNoteTooLarge)
		return
	}
	account := limit.Account
	if account == "" {
		account = o.record.AccountID
	}
	brand := o.brand
	if brand == "" {
		brand = limit.Brand
	}
	plan := chatresume.Plan{
		ChatID: o.ChatID, LimitTurnID: o.TurnID, ConversationID: recipe.ConversationID,
		RetryAt: limit.RetryAt, RetrySource: limit.RetrySource, Account: account, Brand: brand,
		Device: o.deviceID, Recipe: data, Off: !o.body.AutoResume,
	}
	if _, err := c.sched.Arm(plan); err != nil {
		reason := resumeNoteNotKept
		switch {
		case errors.Is(err, chatresume.ErrTooSoon):
			reason = resumeNoteTooSoon
		case errors.Is(err, chatresume.ErrTooFar):
			reason = resumeNoteTooFar
		case errors.Is(err, chatresume.ErrUnreadableRecord):
			reason = resumeNoteUnreadable
		case errors.Is(err, chatresume.ErrUntrustedSource):
			reason = resumeNoteUntrusted
		}
		c.note(o.TurnID, o.ChatID, reason)
		if !errors.Is(err, chatresume.ErrTooSoon) && !errors.Is(err, chatresume.ErrTooFar) && !errors.Is(err, chatresume.ErrUntrustedSource) {
			c.logf("chat resume: a limited turn's intent was not kept (%s)", chatresume.ErrorClass(err))
		}
	}
}

// fire sends a due intent's turn (chatresume.FireFunc): checked again first,
// then started detached; it does not wait for the turn.
func (c *chatResume) fire(ctx context.Context, in chatresume.Intent) chatresume.Outcome {
	var recipe chatResumeRecipe
	if err := json.Unmarshal(in.Recipe, &recipe); err != nil || recipe.CLISessionID == "" {
		return chatresume.Failed(resumeReasonRecipe)
	}
	if reason := c.precheck(in, recipe); reason != "" {
		return chatresume.Failed(reason)
	}
	// The chat's current choice is read again under its mode lock and the
	// narrower kept for the turn to its end: a change from here on narrows
	// it, and its gate is set from it again when attached (chat_mode_sync.go).
	kept, mode, err := claimGatewayTurnMode(ctx, c.starter.deps.harness, in.ChatID, c.ownMode(recipe), in.Unattended)
	switch {
	case errors.Is(err, errGatewayModeUnattended):
		return chatresume.Blocked(resumeReasonUnattended)
	case err != nil:
		return chatresume.Failed(resumeReasonModeUnknown)
	}
	// Released here on every way out (an error, a panic) until the turn's
	// runner takes it (gatewayTurnMode.handOff in chatTurnStarter.launch).
	defer kept.releaseUnlessHandedOff()
	if chatResumeModeClaimed != nil {
		chatResumeModeClaimed(in.ChatID)
	}
	body := recipe.request()
	body.ApprovalMode = mode
	body.resumeMode = kept
	body.ClientMessageID = in.ClientMessageID
	body.WaitForAccount = false
	if chatResumeBodySeen != nil {
		chatResumeBodySeen(body)
	}
	setupCtx, cancel := context.WithTimeout(ctx, chatResumeSetupTimeout)
	defer cancel()
	turnID, failure := c.starter.startDetached(setupCtx, body, chatTurnCaller{deviceID: in.Device, source: chatTurnFromGateway})
	if failure != nil {
		return chatresume.Failed(chatResumeFailureReason(failure))
	}
	if chatResumeTurnStarted != nil {
		chatResumeTurnStarted(turnID)
	}
	return chatresume.Fired(turnID)
}

// recordBrand is the brand a recipe's chat record is kept under: an agent's
// own, else the request's (claude when empty), as chatStreamDeps.turn and
// acquire resolve it.
func (c *chatResume) recordBrand(recipe chatResumeRecipe) string {
	brand := recipe.Brand
	if recipe.AgentID != "" && c.starter.deps.agents != nil {
		if a, ok := c.starter.deps.agents.Resolve(recipe.AgentID); ok {
			brand = a.Brand
		}
	}
	if brand == "" {
		brand = "claude"
	}
	return brand
}

// precheck is the chat as the resume would find it: its record, still this
// chat's, idle, on the same target and folder, its history saved. Empty: go
// on (the turn's own setup checks it all again).
func (c *chatResume) precheck(in chatresume.Intent, recipe chatResumeRecipe) string {
	deps := c.starter.deps
	meta, active, found, err := deps.sessions.resumeTarget(c.recordBrand(recipe), recipe.CLISessionID)
	switch {
	case err != nil, !found, meta.ID != in.ChatID:
		return resumeReasonChatNotFound
	case active:
		return resumeReasonChatBusy
	}
	if deps.turns != nil {
		for _, t := range deps.turns.List() {
			if t.State == "running" && t.SessionID == in.ChatID {
				return resumeReasonChatBusy
			}
		}
	}
	target := recipe.request()
	target.Brand = c.recordBrand(recipe)
	if meta.Target != chatTarget(target) {
		return resumeReasonTargetChanged
	}
	if recipe.WorkDir != "" {
		canonical, err := validateWorkdir(expandHome(recipe.WorkDir), nil)
		if err != nil {
			return resumeReasonFolderMissing
		}
		if canonical != meta.WorkDir {
			return resumeReasonFolderChanged
		}
	}
	if meta.HistoryUnsaved {
		return resumeReasonHistoryUnsaved
	}
	return ""
}

// runMode is the approval mode a resume turn runs on: the narrower of the
// recipe's (an empty one resolved to the agent's default, ask without an
// agent) and the chat's current choice (room.Store.SessionApprovalMode).
// Never wider than either; a current choice that cannot be read narrows it to
// ask.
func (c *chatResume) runMode(ctx context.Context, chatID string, recipe chatResumeRecipe) agents.ApprovalMode {
	own := c.ownMode(recipe)
	harness := c.starter.deps.harness
	if harness == nil || harness.Engine == nil || harness.Engine.Room == nil {
		return own
	}
	current, err := harness.Engine.Room.SessionApprovalMode(ctx, chatID)
	if err != nil {
		return agents.ApprovalModeAsk
	}
	return narrowerApprovalMode(own, agents.ApprovalMode(current))
}

// ownMode is a recipe's approval mode: its own, else the agent's default, else
// ask. Never empty.
func (c *chatResume) ownMode(recipe chatResumeRecipe) agents.ApprovalMode {
	own := agents.ApprovalMode(recipe.ApprovalMode)
	if own == "" || !agents.ValidApprovalMode(own) {
		own = agents.ApprovalModeAsk
		if recipe.AgentID != "" && c.starter.deps.agents != nil {
			if a, ok := c.starter.deps.agents.Resolve(recipe.AgentID); ok {
				own = a.EffectiveApprovalMode()
			}
		}
	}
	return own
}

// narrowerApprovalMode: ask < auto_risky < full_auto. An empty or unknown
// current choice leaves own as it is.
func narrowerApprovalMode(own, current agents.ApprovalMode) agents.ApprovalMode {
	rank := func(m agents.ApprovalMode) int {
		switch m {
		case agents.ApprovalModeAsk:
			return 0
		case agents.ApprovalModeAutoRisky:
			return 1
		case agents.ApprovalModeFullAuto:
			return 2
		}
		return -1
	}
	if rank(current) < 0 || rank(own) <= rank(current) {
		return own
	}
	return current
}

// chatResumeFailureReason is a short code for a turn that could not start:
// from the error's kind, else from the status the HTTP handler would answer.
func chatResumeFailureReason(failure *chatTurnStartError) string {
	err := failure.err
	switch {
	case errors.Is(err, errNativeChatBusy):
		return resumeReasonChatBusy
	case errors.Is(err, errNativeChatOtherAgent):
		return resumeReasonTargetChanged
	case errors.Is(err, errNativeChatOtherFolder):
		return resumeReasonFolderChanged
	case errors.Is(err, errNativeChatNotFound):
		return resumeReasonChatNotFound
	case errors.Is(err, errNativeChatUnsaved):
		return resumeReasonHistoryUnsaved
	case errors.Is(err, errNativeChatAccountChanged):
		return resumeReasonAccountChanged
	case errors.Is(err, router.ErrNoAvailableAccount):
		return resumeReasonNoAccount
	case errors.Is(err, agents.ErrProjectNotFound):
		return resumeReasonProjectNotFound
	case errors.Is(err, agents.ErrProjectInstructionsUnavailable):
		return resumeReasonProjectDown
	case errors.Is(err, errChatConflict):
		return resumeReasonChatConflict
	}
	switch failure.httpStatus() {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return resumeReasonInvalid
	case http.StatusNotFound:
		return resumeReasonNotFound
	case http.StatusConflict:
		return resumeReasonChatConflict
	case http.StatusBadGateway:
		return resumeReasonUpstream
	case http.StatusServiceUnavailable:
		return resumeReasonUnavailable
	}
	return resumeReasonStartFailed
}

// --- HTTP: GET /v1/chat/resumes, PUT and DELETE /v1/chat/resumes/{limit_turn_id}

// chatResumeView is an intent as the routes show it: never its recipe.
type chatResumeView struct {
	ChatID          string    `json:"chat_id"`
	ConversationID  string    `json:"conversation_id,omitempty"`
	LimitTurnID     string    `json:"limit_turn_id"`
	Status          string    `json:"status"`
	Reason          string    `json:"reason,omitempty"`
	FireAt          time.Time `json:"fire_at"`
	RetryAt         time.Time `json:"retry_at"`
	RetrySource     string    `json:"retry_source"`
	Brand           string    `json:"brand,omitempty"`
	Account         string    `json:"account,omitempty"`
	Unattended      bool      `json:"unattended"`
	AsksApproval    bool      `json:"asks_approval"`
	FiredTurnID     string    `json:"fired_turn_id,omitempty"`
	ClientMessageID string    `json:"client_message_id"`
	Revision        uint64    `json:"revision"`
	CreatedAt       time.Time `json:"created_at"`
	ChangedAt       time.Time `json:"changed_at"`
}

type chatResumeErrorBody struct {
	Error  string          `json:"error"`
	Code   string          `json:"code"`
	Resume *chatResumeView `json:"resume,omitempty"`
}

// chatResumeLimitTurnPattern is a registry turn id (turnregistry.NewTurnID).
var chatResumeLimitTurnPattern = regexp.MustCompile(`^turn-ap-(?:[0-9a-f]{16}|[0-9]{1,20})$`)

func (c *chatResume) view(ctx context.Context, in chatresume.Intent) chatResumeView {
	v := chatResumeView{
		ChatID: in.ChatID, ConversationID: in.ConversationID, LimitTurnID: in.LimitTurnID, Status: string(in.Status),
		Reason: in.Reason, FireAt: in.FireAt, RetryAt: in.RetryAt, RetrySource: in.RetrySource, Brand: in.Brand,
		Account: in.Account, Unattended: in.Unattended, FiredTurnID: in.FiredTurnID, ClientMessageID: in.ClientMessageID,
		Revision: in.Revision, CreatedAt: in.CreatedAt, ChangedAt: in.ChangedAt, AsksApproval: true,
	}
	var recipe chatResumeRecipe
	if err := json.Unmarshal(in.Recipe, &recipe); err == nil {
		v.AsksApproval = c.runMode(ctx, in.ChatID, recipe) == agents.ApprovalModeAsk
	}
	return v
}

func writeChatResumeError(w http.ResponseWriter, status int, code, message string, current *chatResumeView) {
	writeJSON(w, status, chatResumeErrorBody{Error: message, Code: code, Resume: current})
}

// handleList answers every intent, final ones included, by fire time. Open
// to a paired device as the turn listing is (/v1/chat/turns lists every
// chat's turns to it); nothing in it is a recipe, prompt or path.
func (c *chatResume) handleList(w http.ResponseWriter, req *http.Request) {
	intents, err := c.sched.List()
	if err != nil {
		writeChatResumeError(w, http.StatusServiceUnavailable, "resume_unavailable", "otomatik devam şu an kullanılamıyor", nil)
		return
	}
	out := make([]chatResumeView, 0, len(intents))
	for _, in := range intents {
		out = append(out, c.view(req.Context(), in))
	}
	writeJSON(w, http.StatusOK, out)
}

// find is the intent of a limit turn.
func (c *chatResume) find(limitTurnID string) (chatresume.Intent, bool, error) {
	intents, err := c.sched.List()
	if err != nil {
		return chatresume.Intent{}, false, err
	}
	for _, in := range intents {
		if in.LimitTurnID == limitTurnID {
			return in, true, nil
		}
	}
	return chatresume.Intent{}, false, nil
}

// limitTurnOf reads and checks the path's limit turn id; false: answered.
func (c *chatResume) limitTurnOf(w http.ResponseWriter, req *http.Request) (string, bool) {
	id := req.PathValue("limit_turn_id")
	if !chatResumeLimitTurnPattern.MatchString(id) {
		writeChatResumeError(w, http.StatusBadRequest, "invalid_limit_turn_id", "geçersiz tur kimliği", nil)
		return "", false
	}
	return id, true
}

// notFound answers a limit turn without an intent: why it was not kept, when
// that is remembered, else 404.
func (c *chatResume) notFound(w http.ResponseWriter, limitTurnID string) {
	if n, ok := c.noteOf(limitTurnID); ok {
		writeChatResumeError(w, http.StatusUnprocessableEntity, n.reason, chatResumeNoteMessage(n.reason), nil)
		return
	}
	writeChatResumeError(w, http.StatusNotFound, "resume_not_found", "bu limit için otomatik devam kaydı yok", nil)
}

func chatResumeNoteMessage(reason string) string {
	switch reason {
	case resumeNoteUntrusted:
		return "sıfırlanma saati kesin değil; otomatik devam kurulamaz"
	case resumeNoteTooSoon:
		return "sıfırlanma saati çok yakın ya da geçmiş"
	case resumeNoteTooFar:
		return "sıfırlanma saati çok uzak"
	case resumeNoteNoSession:
		return "sohbetin oturumu yok; otomatik devam kurulamaz"
	}
	return "bu limit için otomatik devam kaydı tutulamadı"
}

type chatResumeUpdate struct {
	Enabled    *bool   `json:"enabled"`
	Unattended *bool   `json:"unattended"`
	Revision   *uint64 `json:"revision"`
}

// chatResumeUpdateMaxBytes bounds a PUT body, all of it.
const chatResumeUpdateMaxBytes = 4 << 10

// readChatResumeUpdate reads a PUT body: all of it, at most
// chatResumeUpdateMaxBytes, one JSON object and nothing after it (400
// invalid_body). A device's body that names unattended, in any letter case
// and with any value (null and false too), is refused (403 owner_only); a
// key named twice, in any letter case, is refused for everyone (400): the
// decoder would take the last and match keys without regard to case.
func readChatResumeUpdate(w http.ResponseWriter, req *http.Request, device bool) (chatResumeUpdate, int, string) {
	var body chatResumeUpdate
	data, err := io.ReadAll(http.MaxBytesReader(w, req.Body, chatResumeUpdateMaxBytes))
	if err != nil {
		return body, http.StatusBadRequest, "invalid_body"
	}
	keys, ok := chatResumeTopKeys(data)
	if !ok {
		return body, http.StatusBadRequest, "invalid_body"
	}
	if device {
		for _, key := range keys {
			if strings.EqualFold(key, "unattended") {
				return body, http.StatusForbidden, "owner_only"
			}
		}
	}
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		folded := strings.ToLower(key)
		if seen[folded] {
			return body, http.StatusBadRequest, "invalid_body"
		}
		seen[folded] = true
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || body.Enabled == nil || body.Revision == nil {
		return body, http.StatusBadRequest, "invalid_body"
	}
	return body, 0, ""
}

// chatResumeTopKeys is the keys of data's one top-level JSON object, in order
// and as written; false when data is not exactly one object (anything but
// white space after it included).
func chatResumeTopKeys(data []byte) ([]string, bool) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	var keys []string
	for dec.More() {
		tok, err := dec.Token()
		key, isKey := tok.(string)
		if err != nil || !isKey {
			return nil, false
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, false
		}
		keys = append(keys, key)
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return keys, true
}

// handleUpdate is PUT /v1/chat/resumes/{limit_turn_id}: {enabled, unattended?,
// revision}. Only the owner may give or take the unattended permission; a
// request with a device id that names it is refused. The reset time is never
// the client's: turning an intent on uses what the gateway stored.
func (c *chatResume) handleUpdate(w http.ResponseWriter, req *http.Request) {
	limitTurnID, ok := c.limitTurnOf(w, req)
	if !ok {
		return
	}
	device, err := deviceOwner(req)
	if err != nil {
		writeChatResumeError(w, http.StatusBadRequest, "invalid_device", "invalid device id", nil)
		return
	}
	body, status, code := readChatResumeUpdate(w, req, device != "")
	if status != 0 {
		message := "gövde {enabled, revision} olmalı"
		if status == http.StatusForbidden {
			message = "onaysız devam iznini yalnız sahip verebilir"
		}
		writeChatResumeError(w, status, code, message, nil)
		return
	}
	in, found, err := c.find(limitTurnID)
	if err != nil {
		writeChatResumeError(w, http.StatusServiceUnavailable, "resume_unavailable", "otomatik devam şu an kullanılamıyor", nil)
		return
	}
	if !found {
		c.notFound(w, limitTurnID)
		return
	}
	if in.Revision != *body.Revision {
		c.answerSchedulerError(w, req, in, chatresume.ErrRevision)
		return
	}
	if !*body.Enabled {
		next, err := c.sched.Cancel(in.ChatID, in.Revision, resumeReasonCancelled)
		if errors.Is(err, chatresume.ErrFinal) && next.Status == chatresume.StatusCancelled {
			err = nil // already off
		}
		if err != nil {
			c.answerSchedulerError(w, req, next, err)
			return
		}
		writeJSON(w, http.StatusOK, c.view(req.Context(), next))
		return
	}
	next := in
	unattended := in.Unattended
	if body.Unattended != nil {
		unattended = *body.Unattended
	}
	switch {
	case in.Status == chatresume.StatusBlocked && unattended:
		// The owner's permission arms a blocked intent (SetUnattended).
	case in.Status == chatresume.StatusBlocked && !c.view(req.Context(), in).AsksApproval:
		writeChatResumeError(w, http.StatusConflict, resumeReasonUnattended,
			"sohbet onaysız modda; kimse yokken devam için sahibin ayrıca izin vermesi gerekir", ptrView(c.view(req.Context(), in)))
		return
	default:
		next, err = c.sched.Rearm(in.ChatID, in.Revision)
		if err != nil {
			c.answerSchedulerError(w, req, next, err)
			return
		}
	}
	if body.Unattended != nil && (next.Unattended != *body.Unattended || next.Status == chatresume.StatusBlocked) {
		next, err = c.sched.SetUnattended(next.ChatID, next.Revision, *body.Unattended)
		if err != nil {
			c.answerSchedulerError(w, req, next, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, c.view(req.Context(), next))
}

// handleDelete is DELETE /v1/chat/resumes/{limit_turn_id}: cancel, whatever
// revision; one already cancelled answers as it is (idempotent).
func (c *chatResume) handleDelete(w http.ResponseWriter, req *http.Request) {
	limitTurnID, ok := c.limitTurnOf(w, req)
	if !ok {
		return
	}
	if _, err := deviceOwner(req); err != nil {
		writeChatResumeError(w, http.StatusBadRequest, "invalid_device", "invalid device id", nil)
		return
	}
	for attempt := 0; ; attempt++ {
		in, found, err := c.find(limitTurnID)
		if err != nil {
			writeChatResumeError(w, http.StatusServiceUnavailable, "resume_unavailable", "otomatik devam şu an kullanılamıyor", nil)
			return
		}
		if !found {
			writeChatResumeError(w, http.StatusNotFound, "resume_not_found", "bu limit için otomatik devam kaydı yok", nil)
			return
		}
		if in.Status == chatresume.StatusCancelled {
			writeJSON(w, http.StatusOK, c.view(req.Context(), in))
			return
		}
		next, err := c.sched.Cancel(in.ChatID, in.Revision, resumeReasonCancelled)
		if errors.Is(err, chatresume.ErrRevision) && attempt < 3 {
			continue
		}
		if err != nil {
			c.answerSchedulerError(w, req, next, err)
			return
		}
		writeJSON(w, http.StatusOK, c.view(req.Context(), next))
		return
	}
}

func ptrView(v chatResumeView) *chatResumeView { return &v }

// answerSchedulerError maps a scheduler refusal to a status and code, with
// the intent as it is now when there is one.
func (c *chatResume) answerSchedulerError(w http.ResponseWriter, req *http.Request, current chatresume.Intent, err error) {
	var view *chatResumeView
	if current.ChatID != "" {
		view = ptrView(c.view(req.Context(), current))
	}
	switch {
	case errors.Is(err, chatresume.ErrRevision):
		writeChatResumeError(w, http.StatusConflict, "revision_mismatch", "kayıt siz okuduktan sonra değişti", view)
	case errors.Is(err, chatresume.ErrFiring):
		writeChatResumeError(w, http.StatusConflict, "resume_firing", "devam mesajı şu an gönderiliyor", view)
	case errors.Is(err, chatresume.ErrFinal), errors.Is(err, chatresume.ErrAlreadyUsed):
		writeChatResumeError(w, http.StatusConflict, "resume_final", "bu otomatik devam tamamlandı ya da kapandı", view)
	case errors.Is(err, chatresume.ErrObsolete):
		writeChatResumeError(w, http.StatusConflict, "resume_obsolete", "sohbette bu limitten sonra yeni bir tur başladı", view)
	case errors.Is(err, chatresume.ErrTooSoon):
		writeChatResumeError(w, http.StatusConflict, resumeNoteTooSoon, chatResumeNoteMessage(resumeNoteTooSoon), view)
	case errors.Is(err, chatresume.ErrTooFar):
		writeChatResumeError(w, http.StatusConflict, resumeNoteTooFar, chatResumeNoteMessage(resumeNoteTooFar), view)
	case errors.Is(err, chatresume.ErrNotFound):
		writeChatResumeError(w, http.StatusNotFound, "resume_not_found", "bu limit için otomatik devam kaydı yok", nil)
	default:
		c.logf("chat resume: an intent could not be changed (%s)", chatresume.ErrorClass(err))
		writeChatResumeError(w, http.StatusServiceUnavailable, "resume_unavailable", "otomatik devam şu an kullanılamıyor", view)
	}
}

// register mounts the routes. Called only when the switch is on and the
// clock runs.
func (c *chatResume) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/chat/resumes", c.handleList)
	mux.HandleFunc("PUT /v1/chat/resumes/{limit_turn_id}", c.handleUpdate)
	mux.HandleFunc("DELETE /v1/chat/resumes/{limit_turn_id}", c.handleDelete)
}

// chatResumeCapability is GET /v1/meta's name for these routes.
const chatResumeCapability = "chat.resume"
