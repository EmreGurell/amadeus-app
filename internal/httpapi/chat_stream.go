package httpapi

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"amadeus/internal/agents"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// expandHome resolves a leading "~" (or "~/...") to the current user's home
// directory. Every real project.repo_path in the dashboard's DB is stored
// with this shorthand (e.g. "~/Documents/amadeus"), but exec.Cmd never invokes a
// shell, so nothing downstream would otherwise expand it - both os.Stat's
// existence check below and the CLI subprocess's actual cwd need the real
// absolute path. Found live 2026-08-26: every "mevcut proje" workdir pick
// failed with "workdir does not exist" until this.
func expandHome(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	if path == "~" {
		return home
	}
	return filepath.Join(home, path[2:])
}

// chatStreamRequest keeps heartbeat and provider resume identities separate.
// Claude approval metadata pins the conversation target, account and workdir.
type chatStreamRequest struct {
	ApprovalMode   agents.ApprovalMode `json:"approval_mode"`
	AgentID        string              `json:"agent_id"`
	Brand          string              `json:"brand"`
	AccountID      string              `json:"account_id"`
	WaitForAccount bool                `json:"wait_for_account"`
	SessionID      string              `json:"session_id"`
	ChatProjectID  *int                `json:"chat_project_id"`
	Prompt         string              `json:"prompt"`
	// DisplayPrompt is optional: what the user actually typed when Prompt is a
	// rebuilt context (Ollama, fork first turn). The handler fills it from
	// Prompt when empty, before the turn prefix (skill block, sources note) is
	// added to the model's copy; every user-facing reader (the journal) uses it.
	DisplayPrompt string   `json:"display_prompt"`
	SkillIDs      []string `json:"skill_ids"`
	// SkillInstructions are the resolved per-message skills. They reach the
	// model inside the user message (chatModelPrompt), never the identity.
	SkillInstructions string `json:"-"`
	// Model, when set, overrides whatever --model an agent's static config
	// carries for this turn only (router.StreamRequest.Model's doc) - the
	// dashboard's composer's per-message model chip.
	Model        string `json:"model"`
	Effort       string `json:"effort"`
	Fast         bool   `json:"fast"`
	WorkDir      string `json:"workdir"`
	CLISessionID string `json:"cli_session_id"`
	// RoomDeliveredSeq is set on a turn that hands sub-agent room messages to
	// the chat: the gateway records the delivery with the turn, so it does not
	// depend on the client's separate ack arriving.
	RoomDeliveredSeq int `json:"room_delivered_seq"`
	// RoomUpdate marks the client's own automatic hand-over of sub-agent room
	// messages (the desktop's "room_update" item): it is not a message the
	// person wrote, so it does not start the wake chains' count over. An older
	// client does not send it and is counted as a person, as before.
	RoomUpdate          bool     `json:"room_update"`
	Attachments         []string `json:"attachments"`
	ProjectName         string   `json:"-"`
	ProjectInstructions string   `json:"-"`
	ProjectSourceIndex  string   `json:"-"`
	// PlanMode runs a Claude turn in Claude's plan mode, or a native main chat
	// turn in native plan mode (H3.6g): read-only tools until the plan the
	// model presents is approved, then the same turn carries it out. Chosen
	// per chat by the app and sent with every turn; a compaction ignores it.
	PlanMode bool `json:"plan_mode"`
	// ConversationID and ClientMessageID are optional and only read when the
	// shadow journal is enabled: the first names the journal session, the second
	// makes a retried send a replay instead of a second user_message.
	ConversationID  string `json:"conversation_id"`
	ClientMessageID string `json:"client_message_id"`
	// Action "compact" runs the turn as a context compaction of
	// CLISessionID instead of sending a prompt; empty is a normal turn.
	Action string `json:"action"`
	// Fork is optional, on a branch's first turn (H2.8c): the CLI session and
	// the point in it the new chat branches from, and the user's own message.
	// Prompt stays the rebuilt context, for the fallback. See chatTurn.fork.
	Fork *chatStreamFork `json:"fork"`
	// AutoResume is the sender's choice, at send time, that a usage limit
	// ending this turn should be resumed by the gateway when it resets
	// (VPS-1b, chat_resume.go). Read only on a gateway started with
	// -chat-auto-resume; anywhere else it is ignored. It never allows a chat
	// whose approval mode asks nothing to be resumed unattended.
	AutoResume bool `json:"auto_resume"`
	// autoResumed marks the gateway's own resume turn (never decoded from a
	// request): its journal user message carries chatResumeInputMarker.
	autoResumed bool
	// resumeMode is the approval mode the gateway's resume turn (and its
	// goal turn) keeps (chat_mode_sync.go); its gate is attached through it,
	// and the chat's recorded choice is never written by it.
	resumeMode *gatewayTurnMode
	// goalTurn marks the goal loop's own turn (H7.1b, never decoded from a
	// request): Prompt is its continue message, which no journal or client
	// shows as a user message; the turn opens with goalTurn.notice instead.
	goalTurn *chatGoalTurn
	// wakeup marks a ScheduleWakeup turn (H7.2c, never decoded from a
	// request): Prompt is its fixed message with the model's own note
	// escaped in it, DisplayPrompt the line a client shows.
	wakeup *chatWakeupTurn
	// hookTurn marks a turn a Stop hook asked for (H8.1d, never decoded from a
	// request): like a goal turn, no user message; hookTurn.notice opens it.
	hookTurn *chatHookTurn
}

// gatewayTurn reports a turn the gateway sent on its own, with nobody
// reading it: the usage-limit resume, a goal turn, a wakeup or a Stop hook's
// continuation. Its approval mode is the
// one it kept (resumeMode), it never writes the chat's choice, and it has no
// person to answer a plan card or approve a goal.
func (b chatStreamRequest) gatewayTurn() bool {
	return b.autoResumed || b.goalTurn != nil || b.wakeup != nil || b.hookTurn != nil
}

// receiptLink is what the turn's receipt lines say about it (H6.1e): the main
// chat's turn the gateway started because a sub-agent's result was ready is
// marked, every other turn is an ordinary line. Set by the gateway's own wake,
// never by the request.
func (b chatStreamRequest) receiptLink() receipt.Link {
	if b.wakeup != nil && b.wakeup.subagent {
		return receipt.Link{Origin: receipt.OriginSubagentWake}
	}
	return receipt.Link{}
}

// chatStreamFork is a branch request. Everything in it comes from the client:
// the session must be a gateway chat this turn may branch (chatTurn.
// resolveFork), and the anchor goes to the CLI's argv, so it must look like
// the uuid it is. A native main chat's anchor (H3.2b) is the registry id of
// one of its turns (nativeForkAnchorPattern); chatStreamDeps.turn drops such
// an anchor on every other target, so a CLI sees only a uuid, as before.
type chatStreamFork struct {
	CLISessionID string `json:"cli_session_id"`
	Anchor       string `json:"anchor"`
	Prompt       string `json:"prompt"`
	// Attachments are the ids of this message's own attachments: the branch
	// already holds earlier messages' files, which the rebuilt context sends
	// again. Each must also be in the request's Attachments, so they are
	// resolved and checked once, the usual way.
	Attachments []string `json:"attachments"`
}

var chatForkIDPattern = regexp.MustCompile(`^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$`)

// nativeForkAnchorPattern is the shape of a native main chat's fork anchor:
// a turn id as turnregistry.NewTurnID makes it ("turn-" and approval.NewID:
// 16 hex digits, or the clock's nanoseconds when the random source failed).
var nativeForkAnchorPattern = regexp.MustCompile(`^turn-ap-(?:[0-9a-f]{16}|[0-9]{1,20})$`)

// usable reports whether a branch request can be tried at all. One that
// cannot is dropped, not refused: the turn's prompt already carries the
// rebuilt context, so it runs as before H2.8c.
func (f *chatStreamFork) usable(b chatStreamRequest) bool {
	if f == nil || b.CLISessionID != "" || b.compact() || strings.TrimSpace(f.Prompt) == "" ||
		!chatForkIDPattern.MatchString(f.CLISessionID) ||
		(!chatForkIDPattern.MatchString(f.Anchor) && !nativeForkAnchorPattern.MatchString(f.Anchor)) {
		return false
	}
	sent := make(map[string]bool, len(b.Attachments))
	for _, id := range b.Attachments {
		sent[id] = true
	}
	for _, id := range f.Attachments {
		if !sent[id] {
			return false
		}
	}
	return true
}

// personMessage reports whether this request carries a message the person
// wrote: text or attachments, on a turn that is not a compaction and not one
// the gateway sent on its own.
func (b chatStreamRequest) personMessage() bool {
	if b.compact() || b.gatewayTurn() {
		return false
	}
	return strings.TrimSpace(b.Prompt) != "" || len(b.Attachments) > 0
}

const chatActionCompact = "compact"

// compact reports whether this request is a compaction turn.
func (b chatStreamRequest) compact() bool { return b.Action == chatActionCompact }

// handleChatStream streams a chat turn's normalized events (Amadeus#18) as
// NDJSON (one router.StreamEvent per line, flushed as it's produced) rather
// than one buffered JSON response - the streaming counterpart to
// handleRoute. auth/CORS are unchanged: this handler is registered on the
// same mux NewHandler already wraps with withAuth/withCORS.
//
// The turn itself is set up and started by chatTurnStarter (chat_turn_start.go),
// which needs no HTTP request; this handler only decodes the body, reads the
// caller from the request's headers and writes the events.
func handleChatStream(w http.ResponseWriter, req *http.Request, r *router.Router, deps chatStreamDeps) {
	serveChatStream(w, req, &chatTurnStarter{router: r, deps: deps})
}

// serveChatStream is handleChatStream on a starter already built (NewHandler
// builds one for the handler's whole life).
func serveChatStream(w http.ResponseWriter, req *http.Request, starter *chatTurnStarter) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}

	var body chatStreamRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		var typeError *json.UnmarshalTypeError
		if errors.As(err, &typeError) && typeError.Field == "approval_mode" {
			writeError(w, http.StatusBadRequest, "Geçersiz onay modu")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if failure := starter.prepare(req.Context(), &body); failure != nil {
		failure.write(w)
		return
	}

	_, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported by this response writer")
		return
	}

	// Request cancellation only detaches the subscriber. The registry owns execution.
	deviceID, deviceErr := deviceOwner(req)
	if deviceErr != nil {
		writeError(w, http.StatusBadRequest, deviceErr.Error())
		return
	}
	started, failure := starter.launch(req.Context(), body, chatTurnCaller{deviceID: deviceID, source: chatTurnFromClient})
	if failure != nil {
		failure.write(w)
		return
	}
	defer started.sub.Close()
	w.Header().Set("X-Amadeus-Turn-Id", started.turn.ID())
	streamTurnEvents(w, req, started.sub, 0)
}

// undeliveredImageRelease is what a turn does, when the registry retires it
// (24 hours after it ended, the 200-turn cap, an ack, the gateway shutting
// down), with a generated image no subscriber took: a client's turn releases
// it, as before (the client went away; nothing else refers to the file).
//
// A turn the gateway sent itself to resume a chat (VPS-2b) or to carry its
// goal on (H7.1b), journaled, keeps
// it: nobody was attached by design, and its journal row names the file, which
// a desktop reads back later to write the turn into the transcript (it can be
// days later, the gateway restarted meanwhile). Kept is the attachment store's
// rule for every generated image a client took: an attached file, outside the
// pending quota and its 24-hour expiry, removed only by an explicit delete.
// What it adds is bounded by the resumes themselves (one per usage
// limit, each a single turn). Without a journal that takes writes (off, or
// opened read-only for a newer schema) no row names the file and nothing could
// ever read it back, so it is released as today.
func undeliveredImageRelease(deps chatStreamDeps, body chatStreamRequest) func(router.StreamEvent) {
	if body.gatewayTurn() && deps.journal != nil && deps.journal.J != nil && !deps.journal.J.ReadOnly() &&
		journalIDPattern.MatchString(body.ConversationID) {
		return func(router.StreamEvent) {}
	}
	return func(ev router.StreamEvent) { releaseUndeliveredGeneratedImage(deps.attachments, ev) }
}

func releaseUndeliveredGeneratedImage(store *AttachmentStore, event router.StreamEvent) {
	if store == nil || event.Attachment == nil {
		return
	}
	if err := store.Release([]string{event.Attachment.ID}); err != nil {
		log.Printf("httpapi: undelivered generated image cleanup failed")
	}
}

func attachGeneratedImageEvent(event router.StreamEvent, store *AttachmentStore) router.StreamEvent {
	if event.Type != "image_generation" {
		return event
	}
	if event.Status == "completed" {
		if store == nil || event.ImagePath == "" {
			event.Status = "failed"
			event.Message = "Görsel oluşturulamadı."
		} else if attachment, err := store.ImportGeneratedImage(event.ImagePath); err != nil {
			event.Status = "failed"
			event.Message = "Görsel oluşturulamadı."
		} else {
			event.Attachment = &router.GeneratedImageAttachment{
				ID: attachment.ID, Name: attachment.Name, Kind: string(attachment.Kind),
				MIME: attachment.MIME, Size: attachment.Size,
				Width: attachment.Width, Height: attachment.Height,
			}
		}
		event.ImagePath = ""
		if event.Status == "completed" {
			event.Message = ""
		}
	}
	if event.Status == "failed" {
		event.Attachment = nil
		event.ImagePath = ""
		if event.Message == "" {
			event.Message = "Görsel oluşturulamadı."
		}
	} else if event.Status != "completed" {
		event.Attachment = nil
		event.ImagePath = ""
		event.Message = ""
	}
	return event
}

func validChatEffort(brand, effort string) bool {
	return router.IsAllowedEffort(brand, effort)
}

func writeChatStreamError(w http.ResponseWriter, err error) {
	status, retryAfter := chatStreamErrorStatus(err)
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	writeError(w, status, err.Error())
}

// chatStreamErrorStatus is the HTTP status a chat turn's setup error is
// answered with, and the Retry-After value that goes with it (empty: none).
func chatStreamErrorStatus(err error) (status int, retryAfter string) {
	status = http.StatusInternalServerError
	switch {
	case errors.Is(err, errNativeImagesBusy):
		status = http.StatusServiceUnavailable
		retryAfter = nativeImagesBusyRetryAfter
	case isAttachmentUpstreamError(err):
		status = http.StatusBadGateway
	case errors.Is(err, router.ErrStreamAttachmentTooLarge):
		status = http.StatusRequestEntityTooLarge
	case isAttachmentInputError(err):
		status = http.StatusBadRequest
	case errors.Is(err, errChatConflict), errors.Is(err, errNativeChatNotFound), errors.Is(err, errNativeChatAccountChanged), errors.Is(err, errNativeChatUnsaved):
		status = http.StatusConflict
	case errors.As(err, new(nativeBuildError)):
		status = http.StatusBadRequest
	case errors.Is(err, errPlanModeBrand), errors.Is(err, errCompactBrand), errors.Is(err, errEffortAgent):
		status = http.StatusBadRequest
	case errors.Is(err, agents.ErrProjectNotFound):
		status = http.StatusNotFound
	case errors.Is(err, agents.ErrProjectInstructionsUnavailable):
		status = http.StatusBadGateway
	case errors.Is(err, errWorkdirOutsideRoots), errors.Is(err, errWorkdirNotDirectory):
		status = http.StatusBadRequest
	case errors.Is(err, router.ErrNoAvailableAccount):
		status = http.StatusServiceUnavailable
	case errors.Is(err, router.ErrUnknownRole), errors.Is(err, router.ErrRoleTableNotConfigured), errors.Is(err, router.ErrUnknownAgent), errors.Is(err, router.ErrAgentTableNotConfigured), errors.Is(err, router.ErrAgentDisabled):
		status = http.StatusBadRequest
	case errors.Is(err, router.ErrInvalidAccount), errors.Is(err, router.ErrNativeOnly):
		status = http.StatusBadRequest
	case errors.Is(err, router.ErrUnsafeCodexArgs):
		status = http.StatusBadRequest
	}
	return status, retryAfter
}

func isAttachmentInputError(err error) bool {
	var inputErr attachmentInputError
	return errors.As(err, &inputErr)
}

func isAttachmentUpstreamError(err error) bool {
	var upstreamErr attachmentUpstreamError
	return errors.As(err, &upstreamErr)
}
