package router

import (
	"encoding/json"
	"time"

	"amadeus/internal/harness/filechange"
)

// ApprovalPart is one part of a chain's approval card (K2): the part's
// command text, its state ("allowed", "needs_approval", "once_only") and,
// for once_only, a short reason.
type ApprovalPart struct {
	Command string `json:"command"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
}

// StreamEvent is the gateway's own normalized chat event shape (Amadeus#18) -
// identical across claude/codex/ollama regardless of each CLI's raw wire
// format. Lives in router, not internal/cliexec, for the same reason Result
// and the Executor interface do: cliexec depends on router (it implements
// router.Executor), so router cannot import cliexec back - the shared
// contract types live on the router side, cliexec's *StreamParser types
// return them.
//
// Deliberately coarse-grained (whole text blocks, not sub-token deltas):
// claude's raw stream-json exposes token-level content_block_delta events
// only behind --include-partial-messages, but codex's --json JSONL has no
// equivalent sub-block granularity - normalizing at block-complete
// granularity keeps both brands' "streaming" feel consistent instead of
// claude feeling smoother than codex for no product reason.
type StreamEvent struct {
	Type string `json:"type"` // "session" | "text" | "tool_use" | "tool_result" | "thinking" | "error" | "done" | "approval_request" | "waiting_account" | "image_generation" | "compacting" | "compact" | "provider_retry" | "user_message" | "account_switch" | "notice" (a one-line notice of the turn, Message; H3.6h) | "plan_mode" (H5.1f) | "goal" (H7.1a) | "user_notice" (H7.3a)

	// text / thinking - thinking (Amadeus#19 Dilim 2) reuses Delta rather
	// than getting its own field: it's the same "whole content block, one
	// event" shape as text (see this type's own doc above), just tagged
	// differently so the frontend can render it collapsed/muted instead of
	// as a normal assistant bubble. user_message reuses it the same way.
	Delta string `json:"delta,omitempty"`

	// user_message (H2.8a): a user message written while the turn was
	// running joined the conversation inside the same turn - Delta is its
	// whole text, exactly as the model sees it, and InputID the id its source
	// gave it (the queued command's id in the gateway; may be empty). Text
	// streamed before it is a finished block: the message comes after it in
	// the conversation. Engine-neutral: the native loop emits it at a tool
	// boundary or at turn end; a bridge engine may emit it once its CLI took
	// such a message (H2.8b). Clients that do not know the type ignore it;
	// the durable session log records the same message as user.message.
	InputID string `json:"input_id,omitempty"`
	// UnprocessedInputs (done and terminal error of a main chat turn only,
	// N41): the ids of messages given to the running turn that the model
	// never started on - no user_message event came for them and none will.
	// The client sends them again as a turn of their own. Absent when empty.
	UnprocessedInputs []string `json:"unprocessed_inputs,omitempty"`

	// tool_use / tool_result share Tool (the tool name) - tool_result's raw
	// wire format only carries a tool_use_id, not the name, so each brand's
	// parser resolves it via a per-stream tool_use_id->name map it
	// maintains itself.
	Tool  string          `json:"tool,omitempty"`
	Input json.RawMessage `json:"input,omitempty"` // tool_use only
	// CallID is the provider's own stable id for one tool call, present on
	// BOTH its tool_use and its matching tool_result event: Claude's
	// tool_use block id (also its tool_result's tool_use_id), Codex's item
	// id (item.started and item.completed share one for the same call), and
	// the native loop's own harness.ToolCall.ID. OA-09 (2026-09-13 audit,
	// live evidence): correlating a tool_result back to its tool_use by type
	// alone - the only thing a consumer had before this field existed - is
	// wrong the moment two calls are in flight at once (a real live capture
	// cross-wired a Bash timeout's result onto a concurrent Penpot call's
	// item). Every result MUST carry the CallID of the call it answers, not
	// just "whichever call_use came most recently."
	CallID string `json:"call_id,omitempty"`
	// Target (tool_use / tool_result, native loop only, H2.9d) is the tool a
	// proxy call ran: Tool and Input stay the call as the model made it
	// (CallTool{name, arguments}), Target names the deferred external tool it
	// resolved to, so a client can label the row "connector / tool". Absent
	// for every direct call and for a proxy call that named no tool it could
	// run.
	Target *ToolTarget `json:"target,omitempty"`

	// image_generation
	Status     string                    `json:"status,omitempty"`
	Attachment *GeneratedImageAttachment `json:"attachment,omitempty"`
	ImagePath  string                    `json:"-"` // Private handoff from cliexec to the chat attachment store.

	// tool_result
	Output  string `json:"output,omitempty"`
	IsError bool   `json:"is_error,omitempty"`
	// Code (OA-12, 2026-09-13 audit) is tools.Result's own Code, carried
	// through so the UI can show the right next action - open the approval
	// card, retry the upstream connection, or a tool-specific detail -
	// instead of guessing from Output's free text. Empty wherever tools.
	// Result.Code is (most native tool failures; see that field's own doc
	// for exactly which boundaries set it and why the rest deliberately
	// don't).
	Code        string              `json:"code,omitempty"`
	FileChanges []filechange.Change `json:"file_changes,omitempty"`

	// error: terminal failures end the submission; warning items can precede
	// successful output or a different failure and must never suppress either.
	Message  string `json:"message,omitempty"`
	Terminal bool   `json:"terminal,omitempty"`

	// user_notice (H7.3a): the model's short notice to the person
	// (NotifyUser), the turn going on. NoticeID is the notice's own id, Title
	// its optional title and Message its text, both one line and masked; At
	// when it was sent. The journal keeps it as an item of its own and the turn
	// listing names the last one (last_notice: id and at only). A client that
	// does not know the type ignores it.
	NoticeID string     `json:"id,omitempty"`
	Title    string     `json:"title,omitempty"`
	At       *time.Time `json:"at,omitempty"`

	// user_file (H7.3c-1): files the model handed to the person
	// (SendFileToUser), the turn going on. The delivery's own id is NoticeID
	// (the wire's "id"), At when it was sent; Files are stored attachments a
	// client reads from GET /v1/attachments/{attachment_id}, Caption the
	// optional one-line note, masked. The journal keeps it as an item of its
	// own. A client that does not know the type ignores it.
	Files   []UserFile `json:"files,omitempty"`
	Caption string     `json:"caption,omitempty"`

	// user_artifact (H7.3d-1): a page the model shows the person (Artifact),
	// the turn going on: version Version of the artifact ArtifactID, stored as
	// the attachment AttachmentID, Size bytes of HTML. The publication's own id
	// is NoticeID (the wire's "id"), Title its title, masked, At when it was
	// published. The journal keeps it as an item of its own. A client that does
	// not know the type ignores it.
	ArtifactID   string `json:"artifact_id,omitempty"`
	Version      int    `json:"version,omitempty"`
	AttachmentID string `json:"attachment_id,omitempty"`
	Size         int64  `json:"size,omitempty"`

	// Source (H7.3e-1a) is who sent a user_notice, user_file or user_artifact
	// kept in a sub-agent's session log. The gateway fills it; the model has no
	// say in it. Absent on the main chat's own.
	Source *EventSource `json:"source,omitempty"`

	// approval_request (Amadeus#20) - the native engine asking a human before
	// it runs a tool. It reuses Tool and Input rather than inventing a second
	// vocabulary for the same call, and adds only what a decision needs.
	//
	// This is the one event type the existing transcript reducer does not
	// understand, and that is safe by construction: unknown types are already
	// ignored, so an un-updated client renders nothing and the loop simply
	// keeps waiting rather than breaking.
	ApprovalID string `json:"approval_id,omitempty"`
	Decision   string `json:"decision,omitempty"`
	// Mode is set on the approval_decided event of an approved plan: the mode
	// the turn goes on in ("default" or "acceptEdits"). It tells the client the
	// chat has left plan mode.
	Mode string `json:"mode,omitempty"`
	// plan_mode (H5.1f): the chat entered plan mode during the turn and stays
	// in it past the turn. PlanMode is always true on it today (leaving plan
	// mode is the approved plan's approval_decided with Mode, above);
	// PlanSource says who: "model" (EnterPlanMode); Message is the model's
	// reason, possibly empty. A client that does not know the type ignores it.
	PlanMode   *bool  `json:"plan_mode,omitempty"`
	PlanSource string `json:"plan_source,omitempty"`
	// goal (H7.1a): the chat's goal changed. Goal is the goal as GET
	// /v1/chat/goal shows it (tools.GoalView), null once cleared; GoalChange
	// says what happened (created, completed, blocked, paused, resumed,
	// cleared, budget); Message is the notice line the journal keeps. A
	// client that does not know the type ignores it.
	Goal       json.RawMessage `json:"goal,omitempty"`
	GoalChange string          `json:"goal_change,omitempty"`
	// tasks (H2.9f): the chat's task list changed (a Task tool of the native
	// main chat). Tasks is the whole board after the change, as GET
	// /v1/chat/tasks shows it (tools.TaskSummary: id, subject, status,
	// activeForm, owner, blockedBy); TaskChange says what happened (created,
	// started, completed, deleted, updated); Message is the notice line the
	// journal keeps. A client that does not know the type ignores it.
	Tasks      json.RawMessage `json:"tasks,omitempty"`
	TaskChange string          `json:"task_change,omitempty"`
	// SessionID identifies the gateway chat, distinct from heartbeat/provider IDs.
	SessionID string `json:"session_id,omitempty"`
	// Risk is "write", "exec" or "blocked" - what kind of thing is about to
	// happen, so the card can say it without parsing the command.
	Risk string `json:"risk,omitempty"`
	// Signatures are the permission keys a session/always decision grants.
	// Shown verbatim: the user is granting these, not the literal command, and
	// a decision they cannot see the scope of is not an informed one.
	Signatures []string `json:"signatures,omitempty"`
	// Summary is the human-readable line describing the call.
	Summary string `json:"summary,omitempty"`
	// OnceOnly is always present on this gateway's approval_request events,
	// whether true or false. An absent value identifies a legacy gateway that
	// may silently narrow session grants.
	OnceOnly *bool `json:"once_only,omitempty"`
	// Parts (K2) is set on the approval_request of a Bash chain with more
	// than one signature: each part's command and state ("allowed",
	// "needs_approval", "once_only" with a short Reason). Absent on a single
	// command. AlwaysUnavailableReason says why "always" is not offered on
	// such a card (a once-only part, an ask rule, a protected path).
	Parts                   []ApprovalPart `json:"parts,omitempty"`
	AlwaysUnavailableReason string         `json:"always_unavailable_reason,omitempty"`
	// Kind is "question" on the approval_request of a question the model asks
	// the person (AskUserQuestion, H2.9b): Input then holds the questions and
	// the card is answered at POST /v1/harness/approvals/{id}/answer, not with
	// a decision, and "plugin_install" on the card of a plugin the model
	// suggests (RequestPluginInstall, H8.2-4): Input then holds {source,
	// reason} or, for a list entry (H8.2-5b), {marketplace_id, plugin, marketplace,
	// marketplace_source, reason}, and the card is answered at the same endpoint with {"installed":
	// {"plugin_id"}} or {"dismissed": true}. Absent on every approval.
	Kind string `json:"kind,omitempty"`
	// Answers is set on the approval.decided of an answered question
	// (Decision "answered"): what the person chose, keyed by question text.
	Answers map[string]any `json:"answers,omitempty"`

	// session / done - CLISessionID is emitted at provider initialization so
	// interrupted first turns can still resume. InputTokens/OutputTokens mirror Result's fields (Amadeus#5
	// parity: RouteStream copies a StreamExecutor's returned Result straight
	// into the receipt, exactly like blocking Route does, so a "done" event
	// that omits them means the receipt silently records zero usage).
	CLISessionID string `json:"cli_session_id,omitempty"`
	// ForkAnchor (done only, H2.8c) is the point in the CLI conversation the
	// turn ended at, from which a later chat can branch: for Claude, the uuid
	// of the turn's last top-level assistant line (a result line's own uuid is
	// not one the CLI can branch at, seen live on 2.1.325); for Codex, the
	// turn's id from its rollout (task_complete.turn_id, what app-server's
	// thread/fork takes as lastTurnId). Empty when the turn cannot be branched
	// from: an error, an interrupted turn, a brand without it (Ollama, native).
	ForkAnchor string `json:"fork_anchor,omitempty"`
	// ForkMode (session only, H2.8c) answers a chat request that asked to
	// branch from another CLI session (chatStreamRequest.Fork): "session" when
	// the turn runs on a real branch of that session, "rebuilt" when it runs on
	// a new session fed the client's rebuilt context. Absent on every other
	// session event and from gateways before H2.8c.
	ForkMode     string   `json:"fork_mode,omitempty"`
	CostUSD      *float64 `json:"cost_usd,omitempty"`
	InputTokens  int      `json:"input_tokens,omitempty"`
	OutputTokens int      `json:"output_tokens,omitempty"`
	// CacheReadInputTokens/CacheCreationInputTokens (done only) are the
	// prompt-cache counters summed over the turn's model requests, beside -
	// not inside - InputTokens (H2.2a). The native loop sets both; the Claude
	// CLI's done sets CacheCreationInputTokens only (H7.1d-1, for a goal's
	// count), which no receipt, cost or context figure reads.
	CacheReadInputTokens     int    `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens int    `json:"cache_creation_input_tokens,omitempty"`
	FastModeState            string `json:"fast_mode_state,omitempty"`
	FastModeDisabledReason   string `json:"fast_mode_disabled_reason,omitempty"`
	// ContextTokens/ContextWindow (done only) report how full the model's
	// context window was on the turn's last model call: the input size of
	// that call and the model's window. Both are set together or not at all -
	// a parser that cannot name the window leaves both zero (omitted) rather
	// than let the client draw a wrong percentage. Not a usage total; cost and
	// receipts keep using InputTokens/OutputTokens.
	ContextTokens int `json:"context_tokens,omitempty"`
	ContextWindow int `json:"context_window,omitempty"`
	// ContextBreakdown (done only, optional) splits that fill into categories
	// as the provider itself counted them. Absent when it could not be read.
	ContextBreakdown *ContextBreakdown `json:"context_breakdown,omitempty"`

	// compacting: the provider started compacting the conversation's context
	// (Claude's system/status "compacting", Codex's contextCompaction item).
	// compact: the provider compacted the conversation's context (Claude's
	// system/compact_boundary). CompactTrigger is "manual" (a /compact turn)
	// or "auto"; PreTokens/PostTokens are the context size before and after.
	// Each is omitted when the provider did not report it - never estimated.
	CompactTrigger string `json:"compact_trigger,omitempty"`
	PreTokens      int    `json:"pre_tokens,omitempty"`
	PostTokens     int    `json:"post_tokens,omitempty"`
	// CompactModel and CompactFallback (compact only, native loop only,
	// H3.2a) are set only when a separate compaction model is configured:
	// CompactModel names it when it wrote the summary; CompactFallback is a
	// one-line reason when it was not used (the session's own model then
	// summarized, or the compaction made room without a summary).
	CompactModel    string `json:"compact_model,omitempty"`
	CompactFallback string `json:"compact_fallback,omitempty"`

	// waiting_account (Amadeus#27 1b): every candidate account for this
	// request is rate-limited right now - Route/RouteStream are blocking
	// inside awaitAccountRecovery instead of failing, and will retry on
	// their own once RetryAt (Amadeus's own cooldown guess, not a real
	// provider-reported reset time - see docs/specs/01b's "kapsam dışı"
	// note) passes. Fired at most once per distinct wait onset, never per
	// poll tick - see awaitAccountRecovery's own doc comment.
	Brand   string    `json:"brand,omitempty"`
	RetryAt time.Time `json:"retry_at,omitempty"`

	// provider_retry (native engine only): the previous model request failed
	// transiently and is about to be resent. Everything streamed since that
	// request began (text, thinking) belongs to a discarded attempt and will
	// not be part of the turn's result; the resend may stream it again.
	// Attempt is the 1-based number of the request about to be sent,
	// MaxAttempts the cap; RetryAt is when it goes out and Message a short
	// human line. Clients that do not know the type ignore it (desktop and
	// mobile filter unknown types), so its arrival never breaks a transcript.
	Attempt     int `json:"attempt,omitempty"`
	MaxAttempts int `json:"max_attempts,omitempty"`

	// account_switch (native main chat only, H3.2c): the turn's request
	// failed because its account cannot be used now, and is sent again,
	// unchanged, on another account of the same brand, endpoint and model.
	// FromAccount and ToAccount are the accounts' names (the id the user gave
	// the account), ErrorClass why (harness.Failover*: "rate_limited",
	// "quota_exhausted", "payment_required", "auth") and Message a short human
	// line. A provider_retry right before it takes back what the failed
	// request streamed, so a client that does not know this type stays right.
	FromAccount string `json:"from_account,omitempty"`
	ToAccount   string `json:"to_account,omitempty"`
	// ErrorClass is also set on the terminal error of a native main chat turn
	// that ended because no account could serve it (every compatible account
	// failed or is cooling down), with Account the last one tried and RetryAt
	// (when known) the earliest time one of them is expected back. Never the
	// provider's own text. Account is also set on the done of a native main
	// chat turn: the account that served it last.
	ErrorClass string `json:"error_class,omitempty"`
	Account    string `json:"account,omitempty"`

	// Usage limit (L1): the terminal error of a turn that ended because its
	// account hit a usage limit (rate, quota, session or weekly window) has
	// Code CodeUsageLimit, ErrorClass "rate_limited" or "quota_exhausted",
	// Brand and Account (the account's id) and, when known, RetryAt with
	// RetrySource (RetrySource*: how sure that time is), LimitWindow (the
	// usage service's window kind: "five_hour", "weekly", "weekly_model",
	// "primary", "secondary") and HasFallback (whether another account of the
	// brand is usable right now). One such error per turn; Message keeps the
	// text it had. Payment and auth failures never carry CodeUsageLimit.
	RetrySource string `json:"retry_source,omitempty"`
	LimitWindow string `json:"limit_window,omitempty"`
	HasFallback *bool  `json:"has_fallback,omitempty"`

	// CLIError and LimitSignal are a private handoff from cliexec's stream
	// parsers to the Result they build, never sent: CLIError marks an event
	// whose text is the CLI's own error report (not model or tool output),
	// LimitSignal one the CLI typed as a usage limit.
	CLIError    bool `json:"-"`
	LimitSignal bool `json:"-"`
}

// CodeUsageLimit is StreamEvent.Code on a usage limit's terminal error.
const CodeUsageLimit = "usage_limit"

// RetrySource values: where a usage limit's RetryAt came from.
const (
	// RetrySourceProvider: the provider or CLI said when the limit resets.
	RetrySourceProvider = "provider"
	// RetrySourceUsageWindow: the usage service's full window resets then.
	RetrySourceUsageWindow = "usage_window"
	// RetrySourceRetryAfter: the server's Retry-After header.
	RetrySourceRetryAfter = "retry_after"
	// RetrySourceEstimate: Amadeus's own cooldown guess.
	RetrySourceEstimate = "estimate"
)

// ForkMode values (StreamEvent.ForkMode).
const (
	ForkModeSession = "session"
	ForkModeRebuilt = "rebuilt"
)

// ContextBreakdown is done's optional split of the context fill. Every field
// may be missing; a category whose numbers were negative or inconsistent is
// left out instead of being sent. Category ids and kinds are the provider's
// own (Claude) or the gateway's fixed set (Codex); clients must tolerate ids
// and kinds they do not know.
type ContextBreakdown struct {
	Source               string              `json:"source"` // "claude" | "codex"
	Categories           []ContextCategory   `json:"categories,omitempty"`
	MCPServers           []ContextMCPServer  `json:"mcp_servers,omitempty"`
	MemoryFiles          []ContextMemoryFile `json:"memory_files,omitempty"`
	Messages             *ContextMessages    `json:"messages,omitempty"`
	AutocompactThreshold int                 `json:"autocompact_threshold,omitempty"`
}

// ContextCategory is one slice of the context. Kind is "used", "free",
// "buffer" or "deferred" (deferred tokens are not in the context yet).
type ContextCategory struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Tokens int    `json:"tokens"`
}

type ContextMCPServer struct {
	Server string `json:"server"`
	Tokens int    `json:"tokens"`
}

// ContextMemoryFile names a memory file by its base name only.
type ContextMemoryFile struct {
	Name   string `json:"name"`
	Tokens int    `json:"tokens"`
}

type ContextMessages struct {
	ToolCallTokens   int `json:"tool_call_tokens"`
	ToolResultTokens int `json:"tool_result_tokens"`
	AttachmentTokens int `json:"attachment_tokens"`
	AssistantTokens  int `json:"assistant_tokens"`
	UserTokens       int `json:"user_tokens"`
	OtherTokens      int `json:"other_tokens"`
}

// ToolTarget is the deferred tool a proxy call ran (StreamEvent.Target,
// H2.9d): its alias (the name the gate, the receipt and the audit carry),
// the connector's name and the server's own name for it, both as the card
// shows them. Connector and Name are empty for a tool that does not say.
type ToolTarget struct {
	Tool      string `json:"tool"`
	Connector string `json:"connector,omitempty"`
	Name      string `json:"name,omitempty"`
}

// EventSource names who a delivery event came from (StreamEvent.Source): Kind
// "agent", the agent's id ("brand:claude" for a brand participant) and the name
// people know it by.
type EventSource struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

// UserFile is one file of a user_file event: the attachment it was stored as,
// the name the person sees, its type and size.
type UserFile struct {
	AttachmentID string `json:"attachment_id"`
	Name         string `json:"name"`
	MIME         string `json:"mime"`
	Size         int64  `json:"size"`
}

// GeneratedImageAttachment is the public attachment reference carried by a
// completed image_generation event.
type GeneratedImageAttachment struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	MIME   string `json:"mime"`
	Size   int64  `json:"size"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}
