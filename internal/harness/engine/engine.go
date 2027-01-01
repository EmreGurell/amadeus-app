// Package engine assembles a harness Loop for one request.
//
// Everything the loop needs - which model backend, which credential, which
// workdir, which memory - is derived here from the agent and account tables,
// so the HTTP handler and the CLI (Amadeus#20 Adım 12) drive the same
// assembly instead of each growing its own idea of how a session is built.
//
// Scope note: this resolves ONE account and runs against it. The router's
// failover across accounts (internal/router.RouteStream) is not wired into the
// native engine yet - a rate-limited native account fails its run rather than
// moving to the next candidate. That is Amadeus#20's own sequencing (the
// harness inherits RouteStream's contract in a later slice), not an oversight,
// and it is stated here so nobody reads silence as coverage.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/checkpoint"
	"amadeus/internal/harness/history"
	"amadeus/internal/harness/instructions"
	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/modelcaps"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/provider/registry"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/memory/vaultread"
	"amadeus/internal/modelcatalog"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
	"amadeus/internal/skills"
	"amadeus/internal/taskmodels"
)

const (
	dashboardChatSearchTimeout = 3 * time.Second
	dashboardChatSearchMaxBody = 1 << 20
	dashboardChatSearchMaxHits = 50
	dashboardChatSearchDefault = 20
)

// ErrDashboardChatSearchUnavailable is the model-safe backend failure message.
var ErrDashboardChatSearchUnavailable = errors.New("Sohbet geçmişi aranamadı; dashboard backend'e ulaşılamıyor.")

// DashboardChatRecaller searches the dashboard backend's existing chat search.
type DashboardChatRecaller struct {
	baseURL     string
	bearerToken string
	client      *http.Client
}

// NewDashboardChatRecaller returns a bounded HTTP client for dashboard chat search.
func NewDashboardChatRecaller(baseURL, bearerToken string) *DashboardChatRecaller {
	return &DashboardChatRecaller{
		baseURL: strings.TrimSpace(baseURL), bearerToken: bearerToken, client: http.DefaultClient,
	}
}

type dashboardChatSearchResult struct {
	ID int64 `json:"id"`
	// AgentID is nil for an explicit null; AgentIDSet is false when the row
	// has no agent_id field at all (unknown owner, see RecallSessions).
	AgentID       *string    `json:"-"`
	AgentIDSet    bool       `json:"-"`
	CreatedAt     *time.Time `json:"created_at"`
	LastMessageAt *time.Time `json:"last_message_at"`
	Match         struct {
		Seq     *int    `json:"seq"`
		Snippet string  `json:"snippet"`
		Role    *string `json:"role"`
	} `json:"match"`
}

// UnmarshalJSON tells a missing agent_id field apart from an explicit null.
func (r *dashboardChatSearchResult) UnmarshalJSON(data []byte) error {
	type plain dashboardChatSearchResult
	var aux struct {
		plain
		AgentID json.RawMessage `json:"agent_id"`
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	*r = dashboardChatSearchResult(aux.plain)
	if aux.AgentID == nil {
		return nil
	}
	r.AgentIDSet = true
	return json.Unmarshal(aux.AgentID, &r.AgentID)
}

// RecallSessions maps dashboard search rows to the harness's common recall
// result, keeping only chat sessions whose owner is on q.Owners.
//
// Scope self asks the backend to filter by agent_id (q.Owners' one owner);
// scope all (H4.1d) sends scope=all, which the backend answers from its own
// agents table (agent-less chats plus agents that have a record and are not
// memory_isolated), and exclude_agent_ids with the agents the gateway knows
// to be isolated. Either way the limit there applies after the scope. Both
// also send exclude_cli_session_id, the calling chat.
//
// A backend older than a parameter ignores it: older than agent_id, every
// agent's rows; older than scope=all, every row (no agent_id is sent). The
// scope is therefore applied again here, by the owner list, over the widest
// page, before the caller's limit. Against such a backend matches of agents
// outside the scope can still push in-scope ones off that page, and the
// calling chat is not left out (the rows carry no cli_session_id to filter
// on). A session with no agent belongs to the empty identity only; a brand
// chat ("brand:claude") is that identity (tools.RecallOwner, applied by the
// caller to q.Owners).
func (r *DashboardChatRecaller) RecallSessions(ctx context.Context, q tools.RecallQuery) ([]tools.RecallHit, error) {
	if r == nil || r.baseURL == "" || strings.TrimSpace(q.Text) == "" {
		return nil, ErrDashboardChatSearchUnavailable
	}
	if !q.All && len(q.Owners) != 1 {
		// Self is exactly one owner; anything else is a caller bug, and a
		// search without agent_id would ask for every agent's chats.
		return nil, ErrDashboardChatSearchUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	limit := normalizeDashboardChatSearchLimit(q.Limit)
	ctx, cancel := context.WithTimeout(ctx, dashboardChatSearchTimeout)
	defer cancel()
	rows, err := r.search(ctx, q)
	if err != nil {
		return nil, ErrDashboardChatSearchUnavailable
	}
	if len(rows) > dashboardChatSearchMaxHits {
		rows = rows[:dashboardChatSearchMaxHits]
	}
	allowed := make(map[string]bool, len(q.Owners))
	for _, owner := range q.Owners {
		allowed[owner] = true
	}
	owned := rows[:0]
	for _, row := range rows {
		if q.All && !row.AgentIDSet {
			// No agent_id field: the owner is unknown (a backend that does
			// not send it), so the row cannot be told apart from an isolated
			// or unregistered agent's. Scope self keeps today's reading
			// (missing = no agent).
			continue
		}
		owner := ""
		if row.AgentID != nil {
			owner = *row.AgentID
		}
		if allowed[owner] {
			owned = append(owned, row)
		}
	}
	return dashboardChatSearchHits(owned, limit)
}

func normalizeDashboardChatSearchLimit(limit int) int {
	if limit <= 0 {
		return dashboardChatSearchDefault
	}
	if limit > dashboardChatSearchMaxHits {
		return dashboardChatSearchMaxHits
	}
	return limit
}

func (r *DashboardChatRecaller) search(ctx context.Context, q tools.RecallQuery) ([]dashboardChatSearchResult, error) {
	request, err := r.newSearchRequest(ctx, q)
	if err != nil {
		return nil, err
	}
	client := r.client
	if client == nil {
		client = http.DefaultClient
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, ErrDashboardChatSearchUnavailable
	}
	return decodeDashboardChatSearch(response.Body)
}

// newSearchRequest always asks for the widest page: the owner filter runs
// again here, after it.
func (r *DashboardChatRecaller) newSearchRequest(ctx context.Context, q tools.RecallQuery) (*http.Request, error) {
	endpoint, err := url.Parse(strings.TrimRight(r.baseURL, "/") + "/chat/sessions/search")
	if err != nil {
		return nil, ErrDashboardChatSearchUnavailable
	}
	params := endpoint.Query()
	params.Set("q", q.Text)
	params.Set("limit", strconv.Itoa(dashboardChatSearchMaxHits))
	if q.All {
		params.Set("scope", tools.RecallScopeAll)
		if len(q.ExcludeOwners) > 0 {
			params.Set("exclude_agent_ids", strings.Join(q.ExcludeOwners, ","))
		}
	} else {
		// Always sent, even empty: an empty agent_id asks for the chats with
		// no agent, while a missing one would mean every agent's.
		params.Set("agent_id", q.Owners[0])
	}
	if q.ExcludeChat != "" {
		params.Set("exclude_cli_session_id", q.ExcludeChat)
	}
	endpoint.RawQuery = params.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, ErrDashboardChatSearchUnavailable
	}
	if r.bearerToken != "" {
		request.Header.Set("Authorization", "Bearer "+r.bearerToken)
	}
	return request, nil
}

func decodeDashboardChatSearch(body io.Reader) ([]dashboardChatSearchResult, error) {
	var rows []dashboardChatSearchResult
	if err := json.NewDecoder(io.LimitReader(body, dashboardChatSearchMaxBody)).Decode(&rows); err != nil || rows == nil {
		return nil, ErrDashboardChatSearchUnavailable
	}
	return rows, nil
}

func dashboardChatSearchHits(rows []dashboardChatSearchResult, limit int) ([]tools.RecallHit, error) {
	if len(rows) > limit {
		rows = rows[:limit]
	}
	hits := make([]tools.RecallHit, 0, len(rows))
	for _, row := range rows {
		if row.ID <= 0 || strings.TrimSpace(row.Match.Snippet) == "" {
			return nil, ErrDashboardChatSearchUnavailable
		}
		hit := tools.RecallHit{
			SessionID: strconv.FormatInt(row.ID, 10),
			Content:   row.Match.Snippet,
			Snippet:   row.Match.Snippet,
		}
		if row.AgentID != nil {
			// A dashboard chat has one agent: the session's owner.
			hit.AgentID = *row.AgentID
			hit.Owner = *row.AgentID
		}
		if row.Match.Seq != nil {
			hit.Seq = *row.Match.Seq
		}
		if row.Match.Role != nil {
			hit.Role = *row.Match.Role
		}
		if row.LastMessageAt != nil {
			hit.CreatedAt = *row.LastMessageAt
		} else if row.CreatedAt != nil {
			hit.CreatedAt = *row.CreatedAt
		}
		hits = append(hits, hit)
	}
	return hits, nil
}

// Deps are the collaborators wired once at startup and shared by every
// session. Only Accounts is strictly required; the rest degrade one capability
// each, the same additive contract harness.Loop's own options have.
type Deps struct {
	AllowedWorkdirRoots []string
	pathSessions        *approval.PathSessions
	Accounts            *accounts.Table
	Agents              *agents.Table
	Skills              *skills.Table
	// UserProfile is read on every Build so settings changes take effect on
	// the next native session without restarting the gateway.
	UserProfile *agents.UserProfileStore
	// ProjectSources is the shared dashboard client used by project source tools.
	ProjectSources tools.ProjectSourcesClient
	Receipts       *receipt.Writer
	// ReceiptLink, when set, gives the sub-agent room link of a session's
	// turn (H6.1e) for receipt lines a tool writes itself. The gateway sets
	// it; the ids are its own.
	ReceiptLink func(sessionID, turnID string) receipt.Link
	Memory      *memory.Store
	VaultReader *vaultread.Reader
	// Notes, when set, lets the main chat search, read and write the person's
	// notes (H4.4c); VaultReader is where they are read.
	Notes   tools.NotesHost
	History *history.Store
	// RequestLog, when set, records every request the native loop sends to
	// a provider so it can be rebuilt exactly (H2.1a). Nil records nothing.
	// The bridge engine is not covered: there the CLI builds the request.
	RequestLog harness.RequestRecorder
	Recaller   tools.AgentRecaller
	// AppControl, when set, offers the bridge session the D11 app-control
	// tools (reads plus approval-gated writes). Nil leaves only the local
	// session-identity tool.
	AppControl tools.AppControlBackend
	Pending    *pending.Store
	// Asker is who gets asked when a tool call needs permission. An interface
	// rather than the HTTP broker concretely, because the same assembly serves
	// two very different questioners: the gateway's approval.Broker, which
	// raises a card in the dashboard, and the CLI's terminal prompt. Nil means
	// nobody can be asked, and the gate then refuses - silence is never
	// consent.
	Asker     approval.Asker
	Allowlist *approval.Allowlist
	// Rules are the permission rules every gate this Deps builds applies
	// (H5.1c): the built-in table and the rules.json next to allowlist.json.
	// Nil applies the built-in table alone.
	Rules *approval.RuleSet
	// Hooks are the user's own commands (H8.1a, hooks.json next to rules.json):
	// every gate this Deps builds asks them before a call, every registry runs
	// them after one (H8.1b). Nil: none.
	Hooks HookSource
	// SecretsDir is where accounts.Account.SecretRef names a file. Secrets
	// are read here, at build time, and handed straight to the provider -
	// never stored on the Account itself.
	SecretsDir string
	// ConfigBaseDir is this machine's account config root. A codex
	// subscription reads its token from that account's own CODEX_HOME, and
	// which directory that is depends on the machine, not on the roster row -
	// see accounts.ResolveConfigDir.
	ConfigBaseDir string
	// AuditPath collects every approval decision as JSONL.
	AuditPath string
	// KnowledgeGraph, when configured, is exposed as one read-only query tool
	// bound to each session's already-validated workdir.
	KnowledgeGraph tools.GraphQuerier
	// SystemPrompt is the base prompt every session starts from. The agent's
	// persona, task and assigned prompt skills are appended to it.
	SystemPrompt string
	// Room, when configured, exposes the room tools
	// (InviteAgent/SendMessage/LeaveRoom/CloseRoom/RoomStatus) to every session that
	// has a real AgentID. RoomDispatcher is how a room tool schedules another
	// agent's next turn without running it inline - internal/httpapi's
	// implementation enqueues onto the same H2 sessionlog store any other
	// harness turn already uses, so a mentioned agent's turn survives the
	// mentioning agent's own connection closing.
	Room           *room.Store
	RoomEvents     *sessionlog.Store
	RoomDispatcher tools.RoomDispatcher
	// LaneYield frees the worker lane of a session's queued turn while it waits
	// for sub-agents (nil: no worker pool).
	LaneYield func(sessionID string) (resume func())
	// SettleResult settles the result a sub-agent session still owes (reminder
	// or failure); WaitAgent calls it for an idle agent with a pending result.
	SettleResult func(ctx context.Context, sessionID string)
	// AgentControl is how InterruptAgent and CloseAgent stop a sub-agent's turns
	// (nil: those tools say stopping is not available).
	AgentControl tools.AgentControl
	// RoomMaxTurns/RoomMaxCostUSD cap a room InviteAgent creates (Amadeus#21
	// R4) - the gateway's -room-max-turns/-room-max-cost-usd flags. <= 0
	// (the zero value, unset) falls back to room.DefaultMaxTurns/
	// DefaultMaxCostUSD in BuildBridge, so a caller that never configures
	// these (a test fixture, cmd/amadeus's own bridge) still gets a real
	// cap instead of CreateRoom's own zero-rejection failing every invite.
	RoomMaxTurns int
	// Explore (H6.3a, the gateway's -explore) gives the main chat the Explore
	// tool and lets the gateway run its search workers. Nil: every session's
	// tool list, schemas and prompts are exactly as before. Needs Room.
	Explore *ExploreDeps
	// Workflow (H7.4a, the gateway's -workflow) gives the main chat the
	// Workflow tool. Nil: no session's tool list changes by a byte.
	Workflow *WorkflowDeps
	// LSP (H8.4a, the gateway's -lsp) gives the main chat the LSP tool. Nil:
	// no session's tool list changes by a byte.
	LSP *LSPDeps
	// Browser (H9.1a, the gateway's -browser) gives the main chat the Browser
	// tool. Nil: off, every tool list as before.
	Browser *BrowserDeps
	// Computer (H9.1g, the gateway's -computer) gives the main chats of the bots
	// the person chose the Computer tools. Nil: off, every tool list as before.
	Computer *ComputerDeps
	// WorkerWorktrees switches InviteAgent's isolation parameter on (the gateway's
	// -worker-worktrees, H6.2a). Nil: every room tool is exactly as before.
	WorkerWorktrees *tools.WorkerWorktrees
	// SharedTasks (H6.2c, the gateway's -shared-tasks) puts the chat's task board
	// in two more places: the main chat (native and bridge) gets TaskCreate,
	// TaskGet, TaskList and TaskUpdate next to TodoWrite and InviteAgent takes
	// task_ids; a worker of a chat's sub-agent room (native and bridge) gets
	// TaskGet, TaskList and TaskUpdate, which only report on tasks handed to it.
	// Nil: every session's tool list is exactly as before. Needs Room.
	SharedTasks *tools.SharedTasks
	// WorkerWorktreeDir is the directory worker worktrees live in, set whether or
	// not isolation is on: the cleanup (H6.2b) works on the rows an earlier run
	// left, and never removes a worktree outside this directory.
	WorkerWorktreeDir string
	RoomMaxCostUSD    float64
	// MediationCanaryAgentIDs keeps the legacy external MCP canary rollout
	// for ask-mode agents. Explicit automation modes use mediation even
	// without a canary entry, so their assigned tools share the same Gate.
	// Not consulted here in engine - BuildBridge/Build never
	// prepare mediation themselves (no network in this package).
	MediationCanaryAgentIDs map[string]bool
	// Spill, when set, is where a session's Bash writes output that does not
	// fit the model's budget (H2.3a): <root>/<session>/, added to that
	// session's Workdir as a read-only root so Read/Grep page through it -
	// in the native loop and through the bridge alike. Nil keeps head + tail
	// truncation only, with no file. Opened (and swept) by the gateway and
	// `amadeus chat` under the harness state dir.
	Spill *tools.SpillRoot
	// Jobs, when set, runs Bash's background jobs (H2.4): run_in_background,
	// a foreground command moved to the background at its timeout instead of
	// being killed, and the Monitor/TaskStop tools - in every registry that
	// has Bash, in the native loop and through the bridge alike. One manager
	// per process, shared across turns (Deps is copied per turn; the pointer
	// is what keeps a job started in one turn visible in the next), jobs
	// filed under the session id. Nil keeps pre-H2.4 behavior: no
	// run_in_background, a timeout kills, no Monitor/TaskStop. The owner
	// (gateway, `amadeus chat`) calls Jobs.Close on the way out.
	Jobs *tools.JobManager
	// Files, when set, turns on read-before-edit (H2.5a): Edit and Write
	// refuse an existing file the session has not read (not_read) or that
	// changed since it did (stale_file), in every registry that has them, in
	// the native loop and through the bridge alike. One manager per process,
	// shared across turns (Deps is copied per turn; the pointer is what keeps
	// a Read of turn 1 valid in turn 2 although the registry is rebuilt each
	// turn), entries filed under the session id. Nil keeps pre-H2.5a
	// behavior: Edit and Write change any file. Not closed: it holds memory
	// only, bounded by tools.FileStateMax*.
	Files *tools.FileStateManager
	// ContextUsage, when set, carries each native session's last context
	// measurement from one turn's Loop to the next (H2.7a): the loop is
	// rebuilt every turn, and without it a turn starts from a byte estimate
	// of the whole conversation. One per process, shared across turns like
	// Files, filed under the session id. Nil gives every Loop a private one.
	ContextUsage *harness.ContextLedger
	// Checkpoints, when set, keeps what Write and Edit overwrite (H2.5b):
	// just before a file is first written in a turn its old state goes to
	// <root>/<session>/<turn>/, so the turn's file changes can be undone in
	// one step (checkpoint.Store.Restore; gateway
	// /v1/harness/sessions/{id}/checkpoints, `amadeus chat` /geri-al) - in
	// the native loop and through the bridge alike, since both write through
	// the same tools. A turn is Request.TurnID, or one generated per Build;
	// a caller that runs many turns on one Build (`amadeus chat`) starts each
	// with Built.Checkpoint.BeginTurn. A session without an id keeps no
	// records. The root is also protected from every file tool. Nil keeps
	// pre-H2.5b behavior. Opened (and swept) by the gateway and `amadeus
	// chat` under the harness state dir.
	Checkpoints *checkpoint.Store
	// MediationAuditPath is where the external MCP begin/end audit trail
	// (internal/mcpapproval.FileRecorder) is written. A canary or an
	// automation-mode agent with this unset is a configuration error -
	// internal/httpapi's startHarnessBridge refuses to start that turn's
	// bridge at all rather than let every mediated call fail its own
	// begin-audit write one at a time.
	MediationAuditPath string
	// MCPResources (H8.3, the gateway's -mcp-resources flag, off by default)
	// gives a turn with an assigned MCP connector ListMcpResourcesTool and
	// ReadMcpResourceTool: the Claude / Codex bridge turns that have a
	// Mediation and the native main chat. Off, the tool list, the CLI argument
	// line and the request body are what they were.
	MCPResources bool
	// Media, when set, keeps the images native tool results show the model
	// (H2.9a-2): content-addressed blobs the conversation refers to, read
	// back by the adapter on every request. Nil: an image result reaches
	// the model as its text summary with a note. Opened (and swept) by the
	// gateway and `amadeus chat` under the harness state dir.
	Media harness.MediaStore
	// AttachmentsRoot is the chat attachment store's directory (the
	// gateway's -attachments-dir, H3.6a): protected from every file tool
	// like the media store, so a workdir that holds it does not let one
	// session read another chat's files or their metadata. The one opening
	// is a turn's own Request.ReadOnlyRoots inside it (the bridge hands a
	// turn the directories of its own attachments): those stay readable,
	// the rest of the store does not. Empty: not protected.
	AttachmentsRoot string
	// AttachmentReadViewsRoot is where the gateway's native main chat keeps
	// the read-only copies of attachments too large to embed (H3.6e): one
	// directory per attachment holding only its content. Protected the same
	// way as AttachmentsRoot: a turn reads only the copies its chat was given
	// (Request.ReadOnlyRoots, directories directly inside it). Empty: none.
	AttachmentReadViewsRoot string
	// ChatRecordsRoot is the gateway's chat records' directory (the main
	// chats' records, which name a native chat's read attachments, and the
	// native conversations): protected from every file tool, so a workdir
	// that holds the state dir does not let a session rewrite a chat's
	// record or history. ChatScratchRoot, inside it, holds the scratch
	// folders the gateway makes as chats' workdirs: the protection holds on
	// every turn, and its one opening is the turn's own workdir when that
	// lies in ChatScratchRoot (tools.Workdir.ProtectRootExceptWorkdirIn): the
	// records, the native conversations and other chats' scratch folders
	// stay closed to it, whatever its approval mode. Empty: not protected.
	ChatRecordsRoot string
	ChatScratchRoot string
	// HarnessStateRoot is the harness's own state directory as a whole (the
	// gateway's -harness-dir, `amadeus chat`'s -state-dir: pending/, memory/,
	// allowlist.json, approvals.jsonl, the stores above…). No tool writes
	// into it (H5.1e): Write and Edit refuse it themselves, the gate refuses
	// a Bash write there without a card in every mode (row harness-state).
	// Reading is unchanged. The one opening is the turn's own workdir when
	// that lies in ChatScratchRoot (a chat's scratch folder,
	// tools.Workdir.ProtectStateRootForWrites). Empty: not protected.
	HarnessStateRoot string
	// ImageInput overrides how Build decides whether a model takes image
	// input (modelCaps); nil, or unknown from it, uses the adapter's live
	// source and the embedded table. Tests set it.
	ImageInput func(account accounts.Account, adapter, model string) harness.ImageInputSupport
	// ModelCatalog, when set, is asked what the provider's own model list
	// says about a model's image input (modelcatalog.Catalog.ImageInput:
	// Codex's input_modalities), over the name table, for an adapter whose
	// registry entry uses it. Consulted only when a turn meets an image. Nil:
	// the name table alone.
	ModelCatalog modelcatalog.ImageInputCatalog
	// TaskModels, when set, is the side-job model setting (H3.2a): a
	// compaction model there writes every Build's compaction summaries, with
	// the session's model as the fallback (compactionSummarizer). Read on
	// every Build, like UserProfile. Nil: the session's model summarizes.
	TaskModels *taskmodels.Store
	// OllamaNumCtx is the user's num_ctx for native Ollama requests (K1, the
	// gateway's -ollama-num-ctx); 0 automatic (ollama.EffectiveNumCtx). The
	// compaction model's stated window is used for that model instead
	// (providerConfig).
	OllamaNumCtx int
	// FullToolTexts turns the short tool descriptions of a model with a small
	// context window off (H3.3, the gateway's -short-tools=false).
	FullToolTexts bool
}

// Request is one session's worth of choices.
type Request struct {
	// ApprovalMode overrides the agent policy for this direct chat turn only.
	ApprovalMode agents.ApprovalMode
	// InheritedApprovalMode is the mode a room participant takes from the
	// conversation that owns its room. Only full_auto is ever inherited (the
	// gate keeps every full_auto limit); the gateway sets it from the owner's
	// live mode, never an agent. See docs/agent/room-approval-inheritance.md.
	InheritedApprovalMode agents.ApprovalMode
	SessionID             string
	TurnID                string
	// ChatCLISessionID is the chat's id as the dashboard backend stores it
	// (chat_sessions.cli_session_id, the provider session id) when the
	// session is a dashboard chat; "" otherwise. Recall leaves that chat out
	// of the backend's results (H4.1d): its own turns are not "the past".
	ChatCLISessionID string
	// CheckpointScope marks the session's checkpoint records (H2.5b):
	// checkpoint.ScopeSession when one Build serves a whole raw /v1/mcp
	// session whose client never says where a turn ends; "" is one turn.
	CheckpointScope string
	// TurnBoundaryUnknown marks a session whose gate outlives turns that
	// nobody reports the end of (a raw /v1/mcp session, K4 fix 2): its gate
	// remembers no approved environment file read (approval.WithoutTurnReads),
	// so each read asks. False: the gate is one turn's, or its caller calls
	// Gate.ForgetTurnReads as each turn starts.
	TurnBoundaryUnknown bool
	// CheckpointOwner, when set, is the paired device ("" the gateway owner)
	// the session's checkpoint records belong to; a restore by another
	// device is refused. Nil: unknown, only the general auth applies.
	CheckpointOwner *string
	AgentID         string
	// ProjectName and ProjectInstructions are resolved by the gateway from
	// the dashboard before a project-scoped turn starts.
	ProjectName         string
	ProjectInstructions string
	ProjectSourceIndex  string
	// ChatProjectID enables project-scoped read-only tools; zero means no project.
	// It also picks the memory block's project layer (H4.1a).
	ChatProjectID int
	// MemoryIsolated leaves the shared memory layer (MEMORY.md and USER.md)
	// out of the session's memory view (H4.1a): the block, the Memory tool
	// and the gate. Build and BuildBridge set it from the agent record's
	// memory.isolated (withAgentMemoryPolicy, H4.1c); no caller needs to. A
	// caller may set it too, but only ever adds isolation: the record cannot
	// take it back.
	MemoryIsolated bool
	// MemoryReadOnly leaves every layer of the view readable and none
	// writable: the Memory tool offers read alone and the gate asks nothing
	// about it. Set the same way from the agent's memory.write_policy none
	// (H4.1c); a caller may only add it.
	MemoryReadOnly bool
	// MemorySharedOnly limits the memory view to the shared layer, whatever
	// AgentID and ChatProjectID say (H4.1b): the sessionless raw MCP endpoint
	// (/v1/mcp, `amadeus mcp-serve`), whose agent id is the client's own
	// claim, must not write an agent's or a project's layer.
	MemorySharedOnly bool
	// MemoryPolicy is the agent record's memory policy as ResolveMemoryPolicy
	// read it: Build and BuildBridge apply it instead of reading the record
	// again. A bridge chat resolves it at its turn's start, pins its memory
	// block for that view, and hands it to BuildBridge (H4.1e fix1): an agent
	// changed in between moves neither the tool nor the gate away from the
	// pinned block; the next turn sees it as a view change. Only this package
	// makes one (H4.1e fix2): the zero value, all a caller can write, is "not
	// resolved", and the record is read.
	MemoryPolicy MemoryPolicy
	// MemoryWritten, when set, is told of every Memory write the session's
	// tool makes, with the digests the store took under its lock
	// (memory.Change). A bridge chat keeps its pinned block's known digests
	// outside the conversation (memory.CLIPin, H4.1e) and records its own
	// writes with it, so they do not come back as another session's change.
	// Runs on the tool call's goroutine; must not block.
	MemoryWritten func(memory.Change)
	// AccountID pins the serving account. Empty falls back to the agent's own
	// pin, then to the first active account of the agent's brand.
	AccountID string
	// ExploreWorker says the turn is an Explore search worker's. Only the
	// gateway sets it, from the durable mark it wrote on the queued command
	// (never from a caller's body); the engine reads nothing else to tell a worker
	// from a real agent, so the answer cannot change while the turn is built.
	ExploreWorker bool
	// ExploreWeb says the search worker is an internet search's (where=web,
	// H3.5a): the gateway's mark again, from the queued command's origin. It
	// means nothing without ExploreWorker (see Deps.ExploreWebWorker).
	ExploreWeb bool
	// WorkDir is the root every file tool is confined to. Required: a harness
	// session with no root would let the model write anywhere on the machine.
	WorkDir string
	// MainChat says the session is the gateway's main chat, by the one who
	// knows: only its native and bridge turns set it. A room the session opens
	// keeps it (room.OriginChat), so that a session which only bears a chat's
	// id - the raw /v1/mcp endpoint takes the client's - opens none (H7.3e-1a
	// fix 1).
	MainChat bool
	// ReadOnlyRoots are additional directories available to Read, glob,
	// and grep. These roots cannot be upgraded by runtime access requests.
	ReadOnlyRoots []string
	// Model overrides the account's configured model for this session.
	Model string
	// Effort is the reasoning effort the session's requests carry (H3.6d):
	// only the gateway's native main chat sets it, from the chat's own
	// choice; "" sends none, every other caller's case. Build refuses one the
	// model is not known to take (CheckEffort).
	Effort string
	// PreApproved grants signatures up front, so a night task can run without
	// stopping. Same signature vocabulary the prompt shows and the allowlist
	// stores.
	PreApproved []string
	// MaxTurns overrides the loop's default cap.
	MaxTurns int
	// ExternalClassifier, when set, is wired into the session's Gate
	// (approval.WithExternalClassifier) - OA-02's mediation layer for
	// external MCP tool calls. Nil for every native/public/terminal caller
	// (design doc 4.1's consumer table); only internal/httpapi's
	// startHarnessBridge ever sets this, and only after already running
	// internal/mcpbridge.Prepare - BuildBridge itself does no network and
	// stays exactly as network-free as it was before this field existed.
	ExternalClassifier approval.ExternalClassifier
	// FilesystemAccess, when set, picks which tool registry variant
	// BuildBridge constructs (OA-03) - "" (agents.FilesystemAccessAuto) keeps
	// today's full registry, the same behavior every existing agent already
	// has. Same pattern as ExternalClassifier: BuildBridge itself still
	// resolves no agent, so a caller that has already resolved the full
	// agents.Agent (Build, after its own Resolve; internal/httpapi's
	// startHarnessBridge and prepareHarnessTurn, which resolve it for OA-02
	// mediation or validation anyway) is the one that sets this.
	FilesystemAccess agents.FilesystemAccess
	// PlanMode (a chat in Claude's plan mode) adds to a read-only registry: no
	// room tools (inviting an agent or posting to a room starts turns elsewhere
	// that do not carry the read-only limit) and no memory tool (it writes).
	PlanMode bool
	// SkipInstructionFiles turns off reading the working directory's
	// AGENTS.md / CLAUDE.md into the native system prompt (benchmarks,
	// debugging). Build only: BuildBridge never reads them, the CLI does.
	SkipInstructionFiles bool
	// ImageInput, when set, says whether this session's model takes image
	// input, over every other source (modelCaps). No user-facing setting
	// feeds it yet; nil decides from the model.
	ImageInput *bool
	// ModelCaps is what the caller says about this session's model, over
	// every other source; ImageInput above wins over its ImageInput. Unknown
	// fields are decided from the model. The session reads ContextWindow and
	// ImageInput today. No user-facing setting feeds it yet (H3.1).
	ModelCaps modelcaps.Caps
	// Questioner, when set, gives the session the AskUserQuestion tool and is
	// who answers it (H2.9b). Only a caller with a person on the other side
	// sets it: the gateway's Claude and native main chat turns (H3.1f-2) and
	// `amadeus chat`. Every other session (room participants and deliveries,
	// queued and routine turns, sub-agents, the raw /v1/mcp endpoint) leaves
	// it nil and keeps its tool list byte for byte.
	Questioner tools.Questioner
	// AccountFailover, when set, lets the session's Run move to another
	// account at a request boundary (harness.WithAccountFailover, H3.2c).
	// Only the gateway's native main chat sets it; every other caller leaves
	// it nil and its Loop is what it was.
	AccountFailover harness.AccountFailover
	// PlanApprover, when set, runs the session in native plan mode (H3.6g):
	// the ExitPlanMode tool is registered with it as the one who answers the
	// plan, and the Loop gets a plan lock (harness.WithPlanLock) that refuses
	// every call of a tool that is not read-only until the plan is approved.
	// The tool list is otherwise the session's ordinary one, so an approved
	// plan is carried out in the same turn. Build only, and only the
	// gateway's native main chat sets it, on a plan-mode turn; every other
	// session (and every turn of that chat out of plan mode) leaves it nil
	// and keeps its tool list byte for byte. Unrelated to PlanMode, the
	// Claude bridge's registry restriction, which native plan mode does not
	// use.
	PlanApprover tools.PlanApprover
	// PlanSwitch says the session is a chat with a plan switch (H5.1d: the
	// gateway's native main chat, on every turn): ExitPlanMode is registered
	// whether or not this turn is in plan mode - out of plan mode as
	// tools.NewExitPlanModeOutsidePlan, which refuses - so flipping the switch
	// sends the model the same tool definitions (N4, the prompt cache prefix).
	// Build only. Every other session leaves it false and keeps its tool list
	// byte for byte.
	PlanSwitch bool
	// PlanOff (H5.1f), with PlanApprover: the turn starts out of plan mode -
	// its lock open (tools.NewPlanLockOff), ExitPlanMode refusing as out of
	// plan mode - until the model enters it with EnterPlanMode. Only the
	// gateway's native main chat sets it, on a turn a person reads.
	PlanOff bool
	// PlanEntered (H5.1f), with PlanSwitch and PlanApprover: the model may
	// enter plan mode itself (EnterPlanMode), and this is told of each entry.
	// Nil: EnterPlanMode refuses (nobody would see the plan card). With
	// PlanSwitch the tool is registered either way, just before ExitPlanMode,
	// with the same schema bytes (N4).
	PlanEntered tools.PlanEntered
	// Goals (H7.1a), when set, registers the four goal tools (CreateGoal,
	// GetGoal, UpdateGoal, SetGoalBudget) on this host, right before the plan
	// tools, on every turn whatever the goal's state, with the same
	// definitions (N4); the gate lets their calls through (WithGoalTool), and
	// a compaction's summary carries the goal (harness.WithCompactNote). Build
	// binds a copy of it to the session's gate: Confirm when Goals.Person (the
	// card), Audit always. Only the gateway's main chat sets it: its native
	// turns (Build) and, H7.1d-1, its bridge turns (BuildBridge: the tools
	// last); every other session (queued, task, room and sub-agent turns,
	// /v1/harness, the raw /v1/mcp endpoint, amadeus chat) leaves it nil and
	// keeps its tool list and gate byte for byte.
	Goals *tools.GoalHost
	// Notices (H7.3a), when set, registers NotifyUser on this host: in Build
	// right before the goal tools, in BuildBridge right before the goal tools
	// too (they stay last), so every other tool keeps its place. Each Build and
	// BuildBridge builds the tool afresh: its count of notices is the turn's;
	// the host's Limiter (the gateway's) carries the gap and the hour across
	// turns. The gateway's main chat sets it, on every turn (the ones the
	// gateway sends itself included), the queued turns of its sub-agents
	// (H7.3e-1a) and of a group chat's participants (H7.3e-2a), and an
	// automation's run the backend allows it (H7.3e-3b: a native single run, a
	// loop's room), unless the gateway runs with -notify-user=false; every
	// other session (any other loop's, queued turns of no room, /v1/harness,
	// the raw /v1/mcp endpoint, amadeus chat) leaves it nil and keeps its tool
	// list byte for byte.
	Notices *tools.NoticeHost
	// HookNotice (H8.1b) puts the warning of a hook that could not run in the
	// chat, as a user_notice. It is not NotifyUser: no tool, no turn count, no
	// limiter, and -notify-user=false leaves it. Nil: the log alone.
	HookNotice func(context.Context, tools.Notice) error
	// ConnectorWarning, when set, is given the one line that names the external
	// MCP connectors a bridge turn starts without (their server could not be
	// opened), once, while the bridge starts. Nil: the log alone.
	ConnectorWarning func(line string)
	// Files (H7.3c-1), when set, registers SendFileToUser on a copy of this
	// host right before NotifyUser, in Build and BuildBridge alike, bound to
	// the session's Workdir and gate: the person's read rules always
	// (CheckRead), the card only when Files.Person (Confirm). Each Build and
	// BuildBridge builds the tool afresh, its count of files the turn's. Set
	// where Notices is, unless the gateway runs with -send-file=false;
	// every other session leaves it nil and keeps its tool list byte for byte.
	// An agent with no file tools (FilesystemAccessNone) does not get it.
	Files *tools.FileHost
	// Artifacts (H7.3d-1), when set, registers Artifact on a copy of this host
	// right before SendFileToUser, bound as Files is and under the same terms:
	// where Files is, unless the gateway runs with -artifact=false, and not
	// for an agent with no file tools.
	Artifacts *tools.ArtifactHost
	// Automations (H7.2a, H7.2b), when set, registers CronList, CronCreate and
	// CronDelete on a copy of this host bound to the session (its id, its
	// agent, the gate's card and audit): in Build and BuildBridge alike, right
	// before Artifact, so every other tool keeps its place (the goal tools stay
	// last on the bridge). Only the gateway's main chat sets it, on EVERY turn
	// of it, with -cron-tools (the same definitions each time, N4: where nobody
	// reads, Automations.Person is false and the writing tools refuse); every
	// other session (sub-agent, group room, task runner, scheduled runs, queued
	// turns, /v1/harness, the raw /v1/mcp endpoint, amadeus chat) leaves it nil
	// and keeps its tool list and gate byte for byte.
	Automations *tools.AutomationHost
	// Wakeup (H7.2c), when set, registers ScheduleWakeup on a copy of this
	// host bound to the session, right after the cron tools (Build and
	// BuildBridge alike; the goal tools stay last on the bridge). Only the
	// gateway's main chat sets it, on EVERY turn of it, with -chat-wakeup (the
	// same definition each time, N4: where nobody reads and the turn is no
	// wakeup's, Wakeup.Person is false and the tool refuses); every other
	// session leaves it nil and keeps its tool list and gate byte for byte.
	Wakeup *tools.WakeupHost
	// PluginRequest (H8.2-4), when set, registers RequestPluginInstall on a
	// copy of this host, right after ScheduleWakeup (Build and BuildBridge
	// alike). Only the gateway's main chat on Claude's bridge and the native
	// loop set it, on EVERY turn of it, with -plugin-request (off by default;
	// the same definition each time, N4: where nobody reads the turn,
	// PluginRequest.Person is false and the tool refuses without a card);
	// every other session (Codex, group room, sub-agent, task runner, queued
	// and scheduled turns, the raw /v1/mcp endpoint, amadeus chat) leaves it
	// nil and keeps its tool list and gate byte for byte.
	PluginRequest *tools.PluginRequestHost
	// UnsandboxCard (H5.2e): a person reads this turn and can answer the card in
	// front of one Bash command run outside the cage (Bash's unsandboxed
	// parameter). Only the gateway's main chat sets it, on turns a person reads
	// (not a compaction, not a turn the gateway sends itself); every other
	// session leaves it false and the request is refused without a card.
	UnsandboxCard bool
	// SubagentBrowser (H9.1f): a sub-agent of a main chat, whose cards reach the
	// person in that chat, has the browser too, with a page of its own. Only
	// the gateway's queued turns of such a sub-agent set it.
	SubagentBrowser bool
	// SubagentOf (H9.1j) is the main chat such a sub-agent works for: a bot the
	// person chose uses apps there as well, under that chat's stop. Set with
	// SubagentBrowser.
	SubagentOf string
	// AskExpiry (H7.3e-1a fix 1), when set, ends some tools' approval cards
	// (approval.AskExpiry). Only a sub-agent's turn sets it, for the three
	// tools above; every other session's cards wait for their answer.
	AskExpiry *approval.AskExpiry
	// NoCards (H7.3e-3b) are the tools an ask rule refuses here instead of
	// opening a card (approval.WithoutCards): an automation's run sets it, for
	// NotifyUser, and a group chat's turn for the three tools above.
	NoCards []string
	// noAsker refuses every call that would ask (a background workflow's gate,
	// H7.4d: its turn may be over).
	noAsker bool
	// Findings (H8.6) registers ReportFindings right before Artifact's place.
	// Only the gateway's main chat sets it, on every turn (native, Claude and
	// Codex bridge); every other session keeps its tool list byte for byte.
	Findings bool
	// Tasks (H2.9f), when set, gives the session the Task tools (TaskCreate,
	// TaskGet, TaskList, TaskUpdate) on this host instead of TodoWrite: the
	// four take TodoWrite's place in the list and TodoWrite is not offered, so
	// a session has one task-list family; a compaction's summary carries the
	// open tasks (harness.WithCompactNote, after the goal's). Build only, and
	// only the gateway's native main chat sets it, on every turn, when the
	// gateway runs with -task-tools; every other session (the bridge, queued,
	// task, room and sub-agent turns, /v1/harness, amadeus chat) leaves it nil
	// and keeps its tool list byte for byte.
	Tasks *tools.TaskHost
	// ExternalTools, when set, is the slot the session's external tools are
	// installed into after Build (H3.6h: the agent's external MCP servers in
	// the gateway's native main chat): Build binds it to the session's
	// registry and makes it the gate's external classifier. Build only; only
	// the native main chat sets it, and only for an agent with an assigned
	// MCP server. Every other session leaves it nil and keeps its tool list
	// and gate byte for byte. Not used together with ExternalClassifier.
	ExternalTools *ExternalTools
}

// Built is an assembled session plus what it was assembled from - the caller
// needs the resolved ids for receipts, events and attribution.
type Built struct {
	Loop *harness.Loop
	// Gate is the same instance the Loop uses. Exposed so a caller can show
	// what this session has already been permitted (`amadeus chat`'s
	// /izinler) without keeping a second copy of that state.
	Gate *approval.Gate
	// Registry is the tool set the Loop dispatches through, the same
	// instance. Exposed for the same reason as Gate: a caller (and a test)
	// can reach this session's tools without a second copy.
	Registry *tools.Registry
	Agent    agents.Agent
	Account  accounts.Account
	Model    string
	WorkDir  string
	// Provider names the adapter serving this session and what it can do,
	// for header lines and diagnostics. Nothing prints it yet.
	Provider harness.ProviderInfo
	// InstructionFiles names the project instruction files folded into the
	// system prompt (repo-relative, imports included); empty when none or
	// when SkipInstructionFiles was set. Diagnostics only.
	InstructionFiles []string
	// Checkpoint is the session's checkpoint recorder (H2.5b), nil when
	// checkpoints are off. A caller that reuses this Built for several turns
	// calls Checkpoint.BeginTurn before each.
	Checkpoint *checkpoint.Recorder
	// PlanLock is the session's plan lock (Request.PlanApprover), the same
	// instance the Loop and its ExitPlanMode and EnterPlanMode tools use; nil
	// without a PlanApprover, off (not locked) with PlanOff until the model
	// enters plan mode (H5.1f).
	PlanLock *tools.PlanLock
}

// Build assembles the loop for req.
func (d *Deps) Build(req Request) (Built, error) {
	if !agents.ValidApprovalMode(req.ApprovalMode) || !validInheritedApprovalMode(req.InheritedApprovalMode) {
		return Built{}, fmt.Errorf("engine: geçersiz onay modu")
	}
	if d == nil || d.Accounts == nil {
		return Built{}, fmt.Errorf("engine: hesap tablosu yapılandırılmamış")
	}
	if strings.TrimSpace(req.WorkDir) == "" {
		return Built{}, fmt.Errorf("engine: workdir zorunlu")
	}
	// Once per Build, before anything reads the view: the pin below and the
	// tool and gate buildBridge assembles see the same agent record.
	exploreW := d.exploreWorker(req)
	if exploreW {
		req = stripExploreRequest(req)
	}
	req = d.withAgentMemoryPolicy(req)

	agent, account, mode, err := d.Resolve(req)
	if err != nil {
		return Built{}, err
	}
	if _, ok := localBrandAgent(agent.ID); ok && !req.MainChat {
		// Only the person's own chat is with a model itself; a room, a task
		// or a raw harness call names an agent.
		return Built{}, fmt.Errorf("engine: %q yalnız ana sohbette kullanılabilir", agent.ID)
	}
	userProfile := agents.UserProfile{}
	if d.UserProfile != nil {
		userProfile, err = d.UserProfile.Load()
		if err != nil {
			return Built{}, fmt.Errorf("engine: read user profile: %w", err)
		}
	}
	userProfile.ProjectName = req.ProjectName
	userProfile.ProjectInstructions = req.ProjectInstructions
	userProfile.ProjectSourceIndex = req.ProjectSourceIndex
	req.FilesystemAccess = agent.FilesystemAccess
	// OA-03 Faz D: every native Build() caller gets the agent's own
	// persisted MaxTurns default for free, the same "derive from the
	// resolved agent" shape as FilesystemAccess above. BuildBridge's own
	// callers are untouched: a CLI-owned loop's turn cap is a CLI flag on a
	// completely separate path (chat_stream_bridge.go's
	// normalizeChatCLIArgs), never this field.
	req.MaxTurns = effectiveMaxTurns(req.MaxTurns, agent.MaxTurns)
	skillEntries := d.promptSkills(agent)

	// The engine choice is checked before anything is constructed. An agent
	// on the CLI engine reaching this endpoint is a routing mistake, and
	// silently running it natively would change which credential is spent and
	// which permission model applies.
	if mode != agents.EngineNative {
		return Built{}, fmt.Errorf(
			"engine: %s ajanı %q motorunda - native döngü için ajanın engine alanını native yapın veya API kimliği olan bir hesap seçin",
			agent.ID, mode)
	}

	model := firstNonEmpty(req.Model, account.NativeModel(agent.Brand, agent.Model))
	if err := d.checkEffort(context.Background(), req, account, model); err != nil {
		return Built{}, err
	}

	prov, err := d.buildProvider(account, req.Effort, req.SessionID)
	if err != nil {
		return Built{}, err
	}

	bridge, err := d.buildBridge(req)
	if err != nil {
		return Built{}, err
	}
	registry := bridge.Registry
	registerSkill(registry, skillEntries)
	// The Task tools (H2.9f) in TodoWrite's place, after every tool anchored
	// on TodoWrite (Skill above, AskUserQuestion and the project sources in
	// buildBridge) has taken its place, so the rest of the list keeps its
	// order. Here, not in buildBridge: the bridge keeps TodoWrite.
	if req.Tasks != nil {
		registry.Replace(tools.ToolTodoWrite, tools.NewTaskTools(req.Tasks)...)
	}
	if d.VaultReader != nil && !exploreW {
		registry.Register(tools.NewVaultSearchWithScopes(d.VaultReader, agent.Memory.ReadScopes))
		registry.Register(tools.NewVaultReadWithScopes(d.VaultReader, agent.Memory.ReadScopes))
		d.registerNotesWrite(registry, req)
	}
	// Native plan mode (H3.6g): one tool more, last, so the rest of the list
	// keeps its order; here, not in BuildBridge, because the bridge's plan
	// mode is the CLI's own ExitPlanMode. A chat with a plan switch has it on
	// every turn, refusing out of plan mode (PlanSwitch, H5.1d), and
	// EnterPlanMode just before it (H5.1f): live with a person
	// (PlanApprover and PlanEntered), refusing without one.
	// The goal tools (H7.1a), right before the plan tools: the plan tools stay
	// last of the native ones. A copy of the host, bound to this session's
	// gate: the card only where a person reads the turn.
	// NotifyUser (H7.3a) right before them, SendFileToUser (H7.3c-1) right
	// before it, Artifact (H7.3d-1) right before that.
	registerCronTools(bridge, req)
	registerWakeupTool(bridge, req)
	registerPluginRequestTool(bridge, req)
	d.registerBrowserAct(bridge, req)
	d.registerComputerAct(bridge, req)
	registerFindings(bridge, req)
	registerArtifact(bridge, req)
	registerSendFile(bridge, req)
	if req.Notices != nil {
		registry.Register(tools.NewNotifyUser(req.Notices))
	}
	var goals *tools.GoalHost
	if req.Goals != nil {
		goals = boundGoalHost(req.Goals, bridge.Gate, req.SessionID)
		for _, t := range tools.NewGoalTools(goals) {
			registry.Register(t)
		}
	}
	var planLock *tools.PlanLock
	switch {
	case req.PlanApprover != nil:
		planLock = &tools.PlanLock{}
		if req.PlanOff {
			planLock = tools.NewPlanLockOff()
		}
		if req.PlanSwitch {
			registry.Register(tools.NewEnterPlanMode(planLock, req.PlanEntered))
		}
		registry.Register(tools.NewExitPlanMode(req.PlanApprover, planLock))
	case req.PlanSwitch:
		registry.Register(tools.NewEnterPlanMode(nil, nil))
		registry.Register(tools.NewExitPlanModeOutsidePlan())
	}
	// External tools (H3.6h) are installed into this slot after Build, so
	// they come after every native tool, ExitPlanMode included.
	if req.ExternalTools != nil {
		wd := bridge.workdir
		req.ExternalTools.bind(registry, wd.Spill)
	}

	// The project's own instruction file (AGENTS.md, else CLAUDE.md) is read
	// here, once per Build, and becomes part of the fixed prompt prefix. It is
	// not re-read inside a run: Build runs per user turn, a run is one Loop.Run,
	// so an edit lands on the next turn and the prefix never moves mid-run. Not
	// agents.UserProfile.ProjectInstructions - that is the app's chat project.
	var instr instructions.Result
	if !req.SkipInstructionFiles {
		instr, err = instructions.Load(bridge.WorkDir)
		if err != nil {
			log.Printf("engine: proje talimat dosyası okunamadı: %v", err)
			instr = instructions.Result{}
		}
	}

	opts := []harness.Option{
		harness.WithGate(bridge.Gate),
		harness.WithSystemPrompt(systemPrompt(d.SystemPrompt, agent, tools.SkillCatalog(skillEntries), userProfile, instr.Text)),
		harness.WithModel(model),
	}
	if d.History != nil {
		opts = append(opts, harness.WithHistory(d.History))
	}
	if d.Memory != nil && !exploreW {
		// The block's layers (H4.1a): the agent's own the same id recall is
		// bound to, the chat project's, the shared one unless isolated. The
		// block is pinned to the session on its first turn, not per Build.
		// The same view the Memory tool and the gate got in BuildBridge.
		opts = append(opts, harness.WithMemory(d.Memory), harness.WithMemoryView(memoryView(req)))
	}
	if d.Receipts != nil {
		opts = append(opts, harness.WithReceipts(d.Receipts))
	}
	if d.Pending != nil {
		opts = append(opts, harness.WithPending(d.Pending))
	}
	if d.RequestLog != nil {
		opts = append(opts, harness.WithRequestRecorder(d.RequestLog))
	}
	if req.MaxTurns > 0 {
		opts = append(opts, harness.WithMaxTurns(req.MaxTurns))
	}
	if req.MainChat {
		opts = append(opts, harness.WithEmptyAnswerRetry())
	}
	if d.ContextUsage != nil {
		opts = append(opts, harness.WithContextLedger(d.ContextUsage))
	}
	adapter := harness.Describe(prov).Name
	if n := req.ModelCaps.ContextWindow; n > 0 {
		opts = append(opts, harness.WithContextWindow(n))
	} else if src := d.capabilitySource(account, adapter); src != nil && src.Provides()&modelcaps.FieldContextWindow != 0 {
		// A source that knows windows decides over the adapter's own answer
		// (the embedded table), and is asked only when a Run starts.
		opts = append(opts, harness.WithContextWindowFunc(func() int {
			return d.modelCaps(req, account, adapter, model, modelcaps.FieldContextWindow).ContextWindow
		}))
	}
	if !d.FullToolTexts {
		opts = append(opts, harness.WithShortTools(func(window int) bool { return shortTools(req.SessionID, model, window) }))
	}
	opts = append(opts, harness.WithCompactHooks(compactHooks(bridge.workdir)))
	if s, ok := d.compactionSummarizer(account, model, req.SessionID); ok {
		opts = append(opts, harness.WithSummarizer(s))
	}
	if d.Media != nil {
		opts = append(opts, harness.WithMediaStore(d.Media))
	}
	opts = append(opts, harness.WithImageInputSupport(func() harness.ImageInputSupport { return d.imageInput(req, account, adapter, model) }))
	if req.AccountFailover != nil {
		opts = append(opts, harness.WithAccountFailover(req.AccountFailover))
	}
	if planLock != nil {
		opts = append(opts, harness.WithPlanLock(planLock))
	}
	if goals != nil {
		opts = append(opts, harness.WithCompactNote(goals.CompactBlock))
	}
	if req.Tasks != nil {
		opts = append(opts, harness.WithCompactNote(req.Tasks.CompactBlock))
	} else if bridge.SharedTasks != nil {
		// The shared board's own: the chat's open tasks, or a worker's own.
		opts = append(opts, harness.WithCompactNote(bridge.SharedTasks.CompactBlock))
	}

	loop, err := harness.New(prov, registry, opts...)
	if err != nil {
		return Built{}, fmt.Errorf("engine: %w", err)
	}
	return Built{
		Loop: loop, Gate: bridge.Gate, Registry: registry, Agent: agent, Account: account, Model: model, WorkDir: bridge.WorkDir,
		Provider: harness.Describe(prov), InstructionFiles: instr.Names(), Checkpoint: bridge.Checkpoint,
		PlanLock: planLock,
	}, nil
}

// boundGoalHost is a copy of h bound to the session's gate: the card
// (Gate.Confirm) only where a person reads the turn (h.Person), the audit
// line always. Build and BuildBridge bind it the same way.
func boundGoalHost(h *tools.GoalHost, gate *approval.Gate, sessionID string) *tools.GoalHost {
	host := *h
	host.Confirm, host.Audit = nil, nil
	if gate != nil {
		if host.Person {
			host.Confirm = func(ctx context.Context, call tools.Call, summary string) (bool, string) {
				out := gate.Confirm(ctx, sessionID, call, summary)
				return out.Allowed, out.Result.Output
			}
		}
		host.Audit = func(call tools.Call, summary, reason string) { gate.Note(sessionID, call.Name, summary, reason) }
	}
	return &host
}

// registerSendFile adds SendFileToUser to b's registry where the request asks
// for it (Request.Files): a copy of its host bound to b's gate, as
// boundGoalHost does, reading through b's Workdir.
func registerSendFile(b Bridge, req Request) {
	if req.Files == nil || req.FilesystemAccess == agents.FilesystemAccessNone {
		return
	}
	// Field by field: the host holds a lock of its own.
	host := &tools.FileHost{
		SessionID: req.Files.SessionID, Limiter: req.Files.Limiter, Person: req.Files.Person,
		Snapshot: req.Files.Snapshot, Classify: req.Files.Classify, Store: req.Files.Store, Release: req.Files.Release,
		Publish: req.Files.Publish, Sent: req.Files.Sent, Delivered: req.Files.Delivered, Now: req.Files.Now,
	}
	host.CheckRead, host.Confirm = fileGateCalls(b.Gate, req.SessionID, approval.SendFileRule, host.Person)
	b.Registry.Register(tools.NewSendFileToUser(b.workdir, host))
}

// registerCronTools registers CronList, CronCreate and CronDelete
// (Request.Automations) on a copy of the host bound to the session: "created
// here" and CronDelete's ownership are judged by the session this registry was
// built for, a rule is written with that session and this request's agent, and
// the person's card and the audit are the gate's own; none of it comes from
// what the caller put in the host. Confirm is bound only where a person reads
// the turn. Scheduling reads and writes no file, so file access (even none) does
// not decide whether the tools are there.
func registerCronTools(b Bridge, req Request) {
	if req.Automations == nil || req.Automations.Backend == nil {
		return
	}
	host := *req.Automations
	host.SessionID, host.AgentID = req.SessionID, req.AgentID
	host.Confirm, host.Audit = nil, nil
	if gate := b.Gate; gate != nil {
		if host.Person {
			host.Confirm = func(ctx context.Context, call tools.Call, summary string) (bool, string) {
				out := gate.ConfirmAs(ctx, req.SessionID, approval.CronRule, approval.RiskWrite, call, summary)
				return out.Allowed, out.Result.Output
			}
		}
		host.Audit = func(call tools.Call, summary, reason string) { gate.Note(req.SessionID, call.Name, summary, reason) }
	}
	for _, t := range tools.NewCronTools(&host) {
		b.Registry.Register(t)
	}
}

// registerWakeupTool registers ScheduleWakeup (Request.Wakeup) on a copy of the
// host bound to the session: the chat it wakes is the one this registry was
// built for, and the person's card is the gate's, bound only where a person
// reads the turn; none of it comes from what the caller put in the host.
// Scheduling reads and writes no file, so file access does not decide it.
func registerWakeupTool(b Bridge, req Request) {
	if req.Wakeup == nil {
		return
	}
	host := *req.Wakeup
	host.SessionID = req.SessionID
	host.Confirm = nil
	if gate := b.Gate; gate != nil && host.Person {
		host.Confirm = func(ctx context.Context, call tools.Call, summary string) (bool, string) {
			out := gate.ConfirmAs(ctx, req.SessionID, approval.WakeupRule, approval.RiskWrite, call, summary)
			return out.Allowed, out.Result.Output
		}
	}
	b.Registry.Register(tools.NewScheduleWakeup(&host))
}

// registerPluginRequestTool registers RequestPluginInstall and
// ListAvailablePluginsToInstall (Request.PluginRequest) on a copy of the host. Plan mode keeps the tool (its definition does not
// move, N4) and refuses it: a plan turn installs nothing and opens no card.
// The card is the broker's, not the gate's, so no approval mode touches it.
func registerPluginRequestTool(b Bridge, req Request) {
	if req.PluginRequest == nil {
		return
	}
	host := *req.PluginRequest
	if req.PlanMode && host.Refusal == "" {
		host.Refusal = "plan modu açık; kurulum önerisini plan onaylandıktan sonra yap"
	}
	// H8.2-5b: the read-only listing, right before the request, on exactly the
	// same condition (also where nobody reads the turn and in plan mode).
	b.Registry.Register(tools.NewListAvailablePluginsToInstall(&host))
	b.Registry.Register(tools.NewRequestPluginInstall(&host))
}

// registerArtifact is registerSendFile for Artifact (Request.Artifacts).
func registerArtifact(b Bridge, req Request) {
	if req.Artifacts == nil || req.FilesystemAccess == agents.FilesystemAccessNone {
		return
	}
	host := &tools.ArtifactHost{
		SessionID: req.Artifacts.SessionID, Limiter: req.Artifacts.Limiter, Person: req.Artifacts.Person,
		Snapshot: req.Artifacts.Snapshot, Classify: req.Artifacts.Classify, Check: req.Artifacts.Check, Store: req.Artifacts.Store,
		Order: req.Artifacts.Order, Release: req.Artifacts.Release, Publish: req.Artifacts.Publish, Sent: req.Artifacts.Sent,
		Delivered: req.Artifacts.Delivered, Now: req.Artifacts.Now,
	}
	host.CheckRead, host.Confirm = fileGateCalls(b.Gate, req.SessionID, approval.ArtifactRule, host.Person)
	b.Registry.Register(tools.NewArtifact(b.workdir, host))
}

// fileGateCalls are what a tool handing files to the person asks of the
// session's gate: the person's read rules always, the once-only card (under
// rule) only where a person reads the turn. Nil without a gate.
func fileGateCalls(gate *approval.Gate, sessionID, rule string, person bool) (checkRead func(tools.Call, string, bool) tools.ReadVerdict, confirm func(context.Context, tools.Call, string) (bool, string)) {
	if gate == nil {
		return nil, nil
	}
	checkRead = func(call tools.Call, path string, look bool) tools.ReadVerdict {
		return gate.ReadRules(sessionID, call, path, look)
	}
	if person {
		confirm = func(ctx context.Context, call tools.Call, summary string) (bool, string) {
			out := gate.ConfirmAs(ctx, sessionID, rule, approval.RiskPathRead, call, summary)
			return out.Allowed, out.Result.Output
		}
	}
	return checkRead, confirm
}

// Bridge is the tool half of a session: the registry a caller reaches and the
// gate every call passes through, with no provider attached.
//
// The bridge engine needs exactly this and nothing more - the CLI on the other
// side owns the loop, picks the model and spends its own credential. What it
// borrows from Amadeus is the tool set and the permission gate, which is the
// whole reason a Pro subscription can drive Amadeus's tools at all.
type Bridge struct {
	Registry *tools.Registry
	Gate     *approval.Gate
	WorkDir  string
	// Checkpoint is the session's checkpoint recorder (see Built.Checkpoint).
	Checkpoint *checkpoint.Recorder
	// workdir is the session Workdir the registry was built on; Build hangs
	// the compaction hooks on it (its read record and spill target).
	workdir *tools.Workdir
	// SharedTasks is the host of the board tools the session was given on the
	// shared board (H6.2c), nil when it has none. Build hangs the compaction note
	// on it.
	SharedTasks *tools.TaskHost
}

// BuildBridge assembles the tool set and gate for a session.
//
// The registry uses the caller-resolved FilesystemAccess (OA-03), while
// buildGate optionally reads the agent's approval mode. Missing identities
// keep the default ask policy without adding a bridge-construction failure.
// No account or provider is needed; the workdir and session id bind tools
// and approvals to the same session as the CLI-owned loop. The agent's
// memory policy is read from its record here (withAgentMemoryPolicy), so
// every bridge caller gets it from the agent id alone.
//
// With Request.Goals (H7.1d-1: only the gateway's main chat bridge sets it)
// the four goal tools come last, after every other tool, in the native order
// and with the native definitions, on every turn whatever the goal's state;
// the gate built with them lets their calls through (WithGoalTool) and the
// tools open their own card through it. Here, not in buildBridge: Build
// registers them itself, after its own tools, right before the plan tools.
//
// With Request.Notices (H7.3a: the same bridge) NotifyUser comes right before
// the goal tools; with Request.Files (H7.3c-1) SendFileToUser right before it;
// with Request.Artifacts (H7.3d-1) Artifact right before that.
func (d *Deps) BuildBridge(req Request) (Bridge, error) {
	if d.exploreWorker(req) {
		req = stripExploreRequest(req)
	}
	req = d.withAgentMemoryPolicy(req)
	b, err := d.buildBridge(req)
	if err != nil {
		return b, err
	}
	// A bridged CLI runs with --tools "", and then its --plugin-dir skills
	// never reach the model (H8.2-1b): the bridge serves Skill itself.
	registerSkill(b.Registry, d.bridgeSkills(req))
	// The person's notes (H4.4c): the main chat's bridge has the native two and
	// the writing one; every other bridge has none, as before.
	if req.MainChat && d.Notes != nil && !isNilVaultReader(d.VaultReader) && !req.MemoryIsolated {
		scopes, _ := d.notesAgent(req)
		for _, t := range tools.NewChatNotes(d.VaultReader, scopes) {
			b.Registry.Register(t)
		}
		d.registerNotesWrite(b.Registry, req)
	}
	registerCronTools(b, req)
	registerWakeupTool(b, req)
	registerPluginRequestTool(b, req)
	d.registerBrowserAct(b, req)
	d.registerComputerAct(b, req)
	registerFindings(b, req)
	registerArtifact(b, req)
	registerSendFile(b, req)
	if req.Notices != nil {
		b.Registry.Register(tools.NewNotifyUser(req.Notices))
	}
	if req.Goals == nil {
		return b, nil
	}
	for _, t := range tools.NewGoalTools(boundGoalHost(req.Goals, b.Gate, req.SessionID)) {
		b.Registry.Register(t)
	}
	return b, nil
}

// notesAgent is the note folders and the name of req's agent; none and "" for a
// brand chat, which has no record.
func (d *Deps) notesAgent(req Request) (scopes []string, name string) {
	if d.Agents != nil && req.AgentID != "" {
		if agent, ok := d.Agents.Resolve(req.AgentID); ok {
			return agent.Memory.ReadScopes, agent.Name
		}
	}
	return nil, ""
}

// registerNotesWrite gives the main chat MemoryWrite (H4.4c), unless its agent
// may not write memory (memory.write_policy none, or isolated) or the chat is
// in the CLI's plan mode; the native plan lock refuses it by its tier.
func (d *Deps) registerNotesWrite(registry *tools.Registry, req Request) {
	if !req.MainChat || d.Notes == nil || req.MemoryReadOnly || req.MemoryIsolated || req.PlanMode {
		return
	}
	scopes, name := d.notesAgent(req)
	registry.Register(tools.NewNotesWrite(d.Notes, scopes, name))
}

// registerFindings gives the main chat ReportFindings (H8.6).
func registerFindings(b Bridge, req Request) {
	if req.Findings {
		b.Registry.Register(tools.NewReportFindings())
	}
}

// withAgentMemoryPolicy fills req's memory policy from its agent's record
// (H4.1c): memory.isolated sets MemoryIsolated, memory.write_policy none sets
// MemoryReadOnly. The one place a session's memory policy comes from: Build
// and BuildBridge call it on entry, every gateway path, the task runner and
// `amadeus chat` reach the engine through one of the two, and memoryView
// reads only the request.
//
// It only ever adds: a flag the caller set stays. No record to read - no
// agent table, no agent id, an id the table does not have (a deleted agent,
// a roster that has not loaded, a brand chat's reserved id, which the table
// never holds) - leaves req as it is, which is today's view: the engine
// cannot know such an agent was isolated. A disabled agent's record still
// counts.
//
// Once: the record read is kept on the result (MemoryPolicy), and a request
// that holds one for its own agent id has it applied, the record not read
// again. Applied the same way: it only adds.
func (d *Deps) withAgentMemoryPolicy(req Request) Request {
	policy := req.MemoryPolicy.p
	if policy == nil || policy.agentID != req.AgentID {
		policy = &memoryPolicy{agentID: req.AgentID}
		if d != nil && d.Agents != nil && req.AgentID != "" {
			if agent, ok := d.Agents.Resolve(req.AgentID); ok {
				policy.isolated = agent.Memory.Isolated
				policy.readOnly = agent.Memory.WritePolicy == agents.MemoryWritePolicyNone
			}
		}
		req.MemoryPolicy = MemoryPolicy{p: policy}
	}
	if policy.isolated {
		req.MemoryIsolated = true
	}
	if policy.readOnly {
		req.MemoryReadOnly = true
	}
	return req
}

// MemoryPolicy is an agent's memory policy as withAgentMemoryPolicy read it
// from the record, for the agent id it was read for. Opaque: only this
// package makes one (ResolveMemoryPolicy), so a caller cannot claim a policy
// was read; the zero value is "not resolved".
type MemoryPolicy struct{ p *memoryPolicy }

type memoryPolicy struct {
	agentID            string
	isolated, readOnly bool
}

// Resolved reports whether p holds a policy read from the record.
func (p MemoryPolicy) Resolved() bool { return p.p != nil }

// recallScopeAllAllowed says whether the session's Recall offers scope all
// (H4.1d). Not for an isolated agent's session (req.MemoryIsolated, from its
// record by withAgentMemoryPolicy): it neither shows its history to others
// nor reads theirs. Not for the sessionless raw MCP endpoint
// (req.MemorySharedOnly): its agent id is the client's own claim, and Recall
// there stays what it was. Fixed for the session's tool list; the bridge
// rebuilds it every CLI turn.
func recallScopeAllAllowed(req Request) bool {
	return !req.MemoryIsolated && !req.MemorySharedOnly
}

// recallRoster is tools.RecallRoster over the agent table, read on every
// scope-all search: the agents not memory-isolated, and the isolated ones.
// An agent with no record (deleted) is on neither list, so its sessions are
// not shown. No table: no agent is visible, only the chats with no agent.
func (d *Deps) recallRoster() (visible, isolated []string) {
	if d == nil || d.Agents == nil {
		return nil, nil
	}
	for _, a := range d.Agents.List() {
		if a.Memory.Isolated {
			isolated = append(isolated, a.ID)
		} else {
			visible = append(visible, a.ID)
		}
	}
	return visible, isolated
}

// buildBridge is BuildBridge for a request whose memory policy is already
// filled in (Build's, read once for the whole session).
func (d *Deps) buildBridge(req Request) (Bridge, error) {
	if !agents.ValidApprovalMode(req.ApprovalMode) || !validInheritedApprovalMode(req.InheritedApprovalMode) {
		return Bridge{}, fmt.Errorf("engine: geçersiz onay modu")
	}
	if strings.TrimSpace(req.WorkDir) == "" {
		return Bridge{}, fmt.Errorf("engine: workdir zorunlu")
	}
	wd, err := d.sessionWorkdir(req)
	if err != nil {
		return Bridge{}, fmt.Errorf("engine: %w", err)
	}

	// Built only when there is a real store behind it: handing a nil
	// *history.Store through the Recaller interface would produce a non-nil
	// interface value (Go's typed-nil gotcha) and register a recall tool that
	// fails on every call - a model given a broken tool spends turns finding
	// that out.
	var recaller tools.Recaller
	if d != nil {
		var source tools.AgentRecaller
		if !isNilRecaller(d.Recaller) {
			source = d.Recaller
		}
		// Guard the concrete store before wrapping it: a nil *history.Store
		// inside a Recaller interface would still register a broken tool.
		if source == nil && d.History != nil {
			source = tools.NewHistoryRecaller(d.History)
		}
		// Bound to the session: scope self searches only the sessions its
		// agent owns (T12); scope all (H4.1d) every visible agent's, with
		// the roster read from the agent table on each search.
		if source != nil {
			session := tools.RecallSession{AgentID: req.AgentID, SessionID: req.SessionID, ChatID: req.ChatCLISessionID}
			if recallScopeAllAllowed(req) {
				session.Roster = d.recallRoster
			}
			recaller = tools.RecallerFor(source, session)
		}
	}

	var mem *tools.SessionMemory
	externalClassifier := req.ExternalClassifier
	if externalClassifier == nil && req.ExternalTools != nil {
		// The native main chat's external MCP tools (H3.6h): the slot answers
		// for what it installs.
		externalClassifier = req.ExternalTools
	}
	if d != nil {
		// Bound to the session's view (H4.1b), as recall is to its agent:
		// the layers the tool may name are the ones the session's block is
		// made of.
		mem = tools.MemoryFor(d.Memory, memoryView(req))
		if mem != nil {
			mem.OnWrite = req.MemoryWritten
		}
		if !isNilVaultReader(d.VaultReader) {
			// Chained onto the classifier chosen so far (the external tool
			// slot included), never onto req.ExternalClassifier alone: the
			// native main chat leaves that nil, and the slot's mcp_policy
			// (deny among it) would be lost (H3.6h fix 1).
			externalClassifier = vaultReadOnlyClassifier{next: externalClassifier}
		}
	}

	// Room tools need a stable identity to bind to (Amadeus#21 R3) - a bridge
	// session with no agent_id (today, the MCP endpoint before it is extended
	// to accept one) simply does not get them, the same "missing dependency
	// degrades one capability" contract as mem/recaller above.
	var roomCfg *tools.RoomConfig
	if d != nil && d.Room != nil && req.AgentID != "" {
		maxTurns, maxCostUSD := d.RoomMaxTurns, d.RoomMaxCostUSD
		if maxTurns <= 0 {
			maxTurns = room.DefaultMaxTurns
		}
		if maxCostUSD <= 0 {
			maxCostUSD = room.DefaultMaxCostUSD
		}
		roomCfg = &tools.RoomConfig{
			Events: d.RoomEvents,
			Store:  d.Room, Dispatcher: d.RoomDispatcher, Agents: d.Agents, BrandAccounts: d.Accounts,
			ResponderSelector: tools.NewOllamaResponderSelector(d.Room, d.Accounts, d.Agents),
			AgentID:           req.AgentID, SessionID: req.SessionID, TurnID: req.TurnID,
			MaxTurns: maxTurns, MaxCostUSD: maxCostUSD,
			PreApproved: req.PreApproved, Origin: room.OriginSession,
		}
		if req.MainChat {
			roomCfg.Origin = room.OriginChat
		}
		roomCfg.WorkerWorktrees = d.WorkerWorktrees
		if req.MainChat {
			roomCfg.SharedTasks = d.SharedTasks
		}
		roomCfg.NoSpawn, roomCfg.ResultSchema = d.subagentRole(req.SessionID)
		roomCfg.SettleResult = d.SettleResult
		roomCfg.Control = d.AgentControl
		if d.LaneYield != nil {
			sessionID := req.SessionID
			roomCfg.LaneYield = func() func() { return d.LaneYield(sessionID) }
		}
	}
	if req.PlanMode {
		roomCfg = nil
		mem = nil // the memory tool can write MEMORY.md / USER.md
	}
	exploreW := d.exploreWorker(req)
	var gate *approval.Gate // made last, below, from gateReq
	var gateReq Request
	var registry *tools.Registry
	switch {
	case exploreW:
		registry = d.exploreWorkerRegistry(wd, req)
	case req.FilesystemAccess == agents.FilesystemAccessNone:
		registry = tools.NewNoFilesystemRegistry(wd, mem, recaller, roomCfg)
	case req.FilesystemAccess == agents.FilesystemAccessReadOnly:
		registry = tools.NewReadOnlyRegistry(wd, mem, recaller, roomCfg)
	default:
		// "" (Auto), workspace_rw and full all resolve to the same full
		// registry today - see the design doc's value-to-registry table
		// (OA-03 Faz C 5.3): full's "unconfined" mode and read_only's shell
		// sandbox don't exist yet in this build, so both fall back to the one
		// registry that already exists rather than pretending a distinction
		// this build can't enforce.
		registry = tools.NewFullRegistry(wd, mem, recaller, roomCfg)
	}
	if !exploreW {
		d.registerExplore(registry, wd, req)
		d.registerWorkflow(registry, wd, req, func() *approval.Gate { return gate },
			func(ctx context.Context) *approval.Gate { return d.backgroundGate(ctx, gateReq, wd, gate) })
		d.registerLSP(registry, wd, req)
		d.registerBrowser(registry, req)
		d.registerComputer(registry, req)
	}
	if d != nil && d.Browser != nil && d.Browser.Service != nil { // the sites the person closed (H9.1d-2), for every agent
		tools.WithSiteRules(registry, d.Browser.Service.SiteBlocked)
	}
	if !exploreW && d != nil && req.ChatProjectID > 0 && !isNilProjectSourcesClient(d.ProjectSources) {
		anchor := tools.ToolRecall
		if _, ok := registry.Get(anchor); !ok {
			anchor = tools.ToolTodoWrite
		}
		var vaultScopes []string
		if d.Agents != nil && req.AgentID != "" {
			if agent, ok := d.Agents.Resolve(req.AgentID); ok {
				vaultScopes = agent.Memory.ReadScopes
			}
		}
		registry.RegisterAfter(anchor, tools.NewProjectSourcesSearchWithVault(d.ProjectSources, req.ChatProjectID, d.VaultReader, vaultScopes))
		registry.RegisterAfter(tools.ToolProjectSourcesSearch, tools.NewProjectSourcesReadWithVault(d.ProjectSources, req.ChatProjectID, d.VaultReader, vaultScopes))
	}
	// The knowledge graph tool is a read-only query over the workdir's code,
	// not raw file content - fine for read_only, but a "none" agent gets zero
	// workdir-bound tools of any kind, so it is excluded there too.
	if !exploreW && d != nil && d.KnowledgeGraph != nil && req.FilesystemAccess != agents.FilesystemAccessNone {
		registry.Register(tools.NewGraphQuery(wd.Root(), d.KnowledgeGraph))
	}
	// A "none" agent gets no workdir-bound or app-driving tool of any kind.
	if !exploreW && strings.TrimSpace(req.SessionID) != "" && req.FilesystemAccess != agents.FilesystemAccessNone {
		cfg := tools.AppControlConfig{
			SessionID: req.SessionID, AgentID: req.AgentID, WorkDir: wd.Root(), ChatProjectID: req.ChatProjectID,
			AllowWrite: !req.PlanMode && req.FilesystemAccess != agents.FilesystemAccessReadOnly,
		}
		if d != nil {
			if !isNilAppControl(d.AppControl) {
				cfg.Backend = d.AppControl
			}
			cfg.Receipts = d.Receipts
			if d.ReceiptLink != nil {
				cfg.ReceiptLink = d.ReceiptLink(req.SessionID, req.TurnID)
			}
		}
		tools.RegisterAppControl(registry, cfg)
	}
	// Right after TodoWrite, which every registry variant has, so its place
	// is fixed; read-only, so plan mode keeps it too.
	if !exploreW && req.Questioner != nil {
		registry.RegisterAfter(tools.ToolTodoWrite, tools.NewAskUserQuestion(req.Questioner))
	}
	var sharedTasks *tools.TaskHost
	if !exploreW {
		sharedTasks = d.registerSharedTasks(registry, req)
	}
	wd.ConfigurePathAccess(nil)
	// A search worker never gets extra roots: a path outside its root is refused
	// on the spot instead of opening a card.
	if d != nil && !exploreW {
		wd.ConfigurePathAccess(d.AllowedWorkdirRoots)
		if err := d.narrowWorkerCage(wd, req.SessionID); err != nil {
			return Bridge{}, err
		}
	}
	gateReq = req
	gateReq.WorkDir = wd.Root()
	gateReq.ExternalClassifier = externalClassifier
	if exploreW {
		gate = d.buildExploreGate(gateReq, wd)
	} else {
		gate = d.buildGate(gateReq, wd)
	}
	bindUnsandbox(wd, gate, req)
	d.hookPost(registry, req, wd.Root())
	return Bridge{
		Registry:    registry,
		Gate:        gate,
		WorkDir:     wd.Root(),
		Checkpoint:  wd.Checkpoint(),
		workdir:     wd,
		SharedTasks: sharedTasks,
	}, nil
}

// narrowWorkerCage gives the session of an isolated worker the cage of its own
// worktree (H6.2e). The record decides, whether or not isolation is still on. A
// lookup that fails ends the build: the wide cage is not a fallback.
func (d *Deps) narrowWorkerCage(wd *tools.Workdir, sessionID string) error {
	if d.Room == nil || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	ws, found, err := d.Room.WorkspaceForSession(context.Background(), sessionID)
	if err != nil {
		return fmt.Errorf("engine: işçinin worktree kaydı okunamadı: %w", err)
	}
	if found {
		// The worktree, or the folder of it the inviting agent works in. The raw
		// MCP endpoint takes session and directory from its caller.
		if !dirWithin(wd.Root(), ws.WorktreeRoot) {
			return fmt.Errorf("engine: işçi oturumunun çalışma dizini kendi worktree'si değil")
		}
		wd.ConfigureWorkerWorktree(tools.WorkerWorktreeRoots{Root: ws.WorktreeRoot, CommonDir: ws.CommonDir, Branch: ws.Branch})
	}
	return nil
}

// dirWithin says that dir is root or lies under it, by the file system's own
// identity: on a case-insensitive volume two spellings name one directory.
func dirWithin(dir, root string) bool {
	want, err := os.Stat(root)
	if err != nil {
		return false
	}
	for cur := dir; ; cur = filepath.Dir(cur) {
		if info, err := os.Stat(cur); err == nil && os.SameFile(info, want) {
			return true
		}
		if filepath.Dir(cur) == cur {
			return false
		}
	}
}

// registerSharedTasks gives the session its board tools on the shared board
// (H6.2c) and returns their host, or nil when the session has none: the switch
// is off, there is no room store, or the session is neither the main chat nor a
// worker of a chat's sub-agent room. They sit right after TodoWrite, which stays.
// With -task-tools (Request.Tasks, the native main chat) Build puts the chat's
// tools in TodoWrite's place instead, as it always did, and nothing is added here.
func (d *Deps) registerSharedTasks(registry *tools.Registry, req Request) *tools.TaskHost {
	if d == nil || d.SharedTasks == nil || d.Room == nil || strings.TrimSpace(req.SessionID) == "" {
		return nil
	}
	changed := d.SharedTasks.Changed
	var host *tools.TaskHost
	var list []tools.Tool
	switch {
	case req.MainChat:
		if req.Tasks != nil {
			return nil
		}
		host = &tools.TaskHost{Store: d.Room, BoardID: req.SessionID, Shared: true}
		if changed != nil {
			boardID := req.SessionID
			host.Changed = func(ctx context.Context, c tools.TaskChange) { c.BoardID = boardID; changed(ctx, boardID, c) }
		}
		list = tools.NewTaskTools(host)
	case d.isSharedTaskWorker(req.SessionID):
		host = &tools.TaskHost{Worker: &tools.TaskWorker{SessionID: req.SessionID, Store: d.Room}}
		if changed != nil {
			// The board is the chat's that invited the worker; the tool says which.
			host.Changed = func(ctx context.Context, c tools.TaskChange) { changed(ctx, c.BoardID, c) }
		}
		list = tools.NewWorkerTaskTools(host)
	default:
		return nil
	}
	anchor := tools.ToolTodoWrite
	if _, ok := registry.Get(anchor); !ok {
		for _, t := range list {
			registry.Register(t)
		}
		return host
	}
	for _, t := range list {
		registry.RegisterAfter(anchor, t)
		anchor = t.Name()
	}
	return host
}

// isSharedTaskWorker says whether sessionID is a worker of a chat's sub-agent
// room: invited into a room the main chat opened (origin chat, kind subagent),
// not the room's owner, running in its own room session. Group rooms, the task
// runner's loop rooms and every session that is in no room are not. A lookup
// that fails says no (and the tools check the same rule again when they run).
func (d *Deps) isSharedTaskWorker(sessionID string) bool {
	ctx := context.Background()
	member, found, err := d.Room.ParticipantForSession(ctx, sessionID)
	if err != nil {
		log.Printf("engine: oda üyeliği okunamadı, görev panosu araçları verilmiyor (session %s): %v", sessionID, err)
		return false
	}
	if !found || member.SessionID != room.SessionIDFor(member.RoomID, member.AgentID) {
		return false
	}
	rm, err := d.Room.Get(ctx, member.RoomID)
	if err != nil {
		log.Printf("engine: oda okunamadı, görev panosu araçları verilmiyor (session %s): %v", sessionID, err)
		return false
	}
	return rm.Kind == room.KindSubagent && rm.Origin == room.OriginChat && rm.CreatedByAgentID != member.AgentID
}

// subagentRole says how a session stands in its sub-agent room (H6.1a).
// noSpawn: it was invited into someone else's sub-agent room, so it may not
// invite sub-agents itself (one level only). A group room's members, and the
// agent that owns its own room (a task-runner loop room is its target agent's),
// are not affected. schema: the normalized result schema it owes, set only for
// an agent invited with a result_schema. A lookup that fails closes the rule
// (noSpawn): a storage hiccup must not let a sub-agent open sub-agents, and
// the tools check the same rule again when they run.
func (d *Deps) subagentRole(sessionID string) (noSpawn bool, schema string) {
	if d == nil || d.Room == nil || sessionID == "" {
		return false, ""
	}
	ctx := context.Background()
	member, found, err := d.Room.ParticipantForSession(ctx, sessionID)
	if err != nil {
		log.Printf("engine: oda üyeliği okunamadı, InviteAgent ve WaitAgent verilmiyor (session %s): %v", sessionID, err)
		return true, ""
	}
	if !found {
		return false, ""
	}
	rm, err := d.Room.Get(ctx, member.RoomID)
	if err != nil {
		log.Printf("engine: oda okunamadı, InviteAgent ve WaitAgent verilmiyor (session %s): %v", sessionID, err)
		return true, ""
	}
	if rm.Kind == room.KindSubagent && rm.CreatedByAgentID != member.AgentID {
		noSpawn = true
	}
	if row, found, err := d.Room.ResultForSession(ctx, sessionID); err == nil && found {
		schema = row.Schema
	}
	return noSpawn, schema
}

// bindUnsandbox gives the session's Bash its way to ask the person about ONE
// command outside the cage (H5.2e): the gate's own card, only where a person
// reads the turn (Request.UnsandboxCard). Everywhere else (a scheduled run, a
// wake-up, a goal's continuation, a sub-agent, a room turn, the raw endpoints)
// Bash gets nothing and refuses the request without a card. Set on every build,
// so a workdir kept across turns never carries the last turn's answer.
func bindUnsandbox(wd *tools.Workdir, gate *approval.Gate, req Request) {
	if gate == nil || !req.UnsandboxCard {
		wd.ConfigureUnsandbox(nil)
		return
	}
	sessionID := req.SessionID
	wd.ConfigureUnsandbox(&tools.UnsandboxHost{Person: true, Confirm: func(ctx context.Context, call tools.Call, summary string) (bool, string) {
		out := gate.ConfirmUnsandboxed(ctx, sessionID, call, summary)
		return out.Allowed, out.Result.Output
	}})
}

// compactHooks connects the native loop's compaction (H2.7a) to the session's
// Workdir, which the loop does not know about:
//
//   - Compacted forgets the session's read record (H2.5a, open note N22), at
//     every stage including pruning alone: a pruned result may well have been
//     the Read an Edit was about to rely on. Costs the model one Read per file
//     it edits again; the alternative is an Edit from a memory that is gone.
//   - SaveTranscript writes the pre-compaction conversation into the
//     session's spill directory, which the same Workdir already exposes to
//     Read and Grep as a read-only root. No spill (no Bash, -no-history, a
//     spill directory that could not be used): no file, and the summary names
//     none.
func compactHooks(wd *tools.Workdir) harness.CompactHooks {
	return harness.CompactHooks{
		Compacted: func(string) { wd.Files().Forget() },
		SaveTranscript: func(_ string, text []byte) (string, error) {
			target := wd.Spill()
			if target.Dir == "" {
				return "", nil
			}
			return tools.WriteSpillFile(target, "compact-transcript", text)
		},
	}
}

// ForgetSessionFiles drops sessionID's read record (H2.5a). The gateway and
// `amadeus chat` call it when a bridge CLI reports it compacted its own
// conversation (a compact event): the CLI's model may no longer remember what
// it read through the bridge either. No-op without Files or an id.
func (d *Deps) ForgetSessionFiles(sessionID string) {
	if d == nil || d.Files == nil || sessionID == "" {
		return
	}
	d.Files.Forget(sessionID)
}

// sessionWorkdir builds the session's Workdir and, when spill is configured
// and the session gets Bash, attaches the session's spill directory: as a
// read-only root (Read/Grep reach it, nothing writes there, other sessions'
// directories stay outside) and as Bash's spill target.
//
// A spill directory that cannot be used - it overlaps the workdir or another
// read-only root (a workdir that contains the harness state dir), or it cannot
// be created - costs the file, never the session: Bash then truncates head +
// tail without naming a file.
//
// When Jobs is set and the session gets Bash, the Workdir also carries the
// session's job scope (H2.4), so Bash, Monitor and TaskStop of every turn of
// the session reach the same jobs.
func (d *Deps) sessionWorkdir(req Request) (*tools.Workdir, error) {
	wd, err := d.spillWorkdir(req)
	if err != nil {
		return nil, err
	}
	// A session without an id gets no background jobs: its next turn has no
	// id to find them by, so a job it started could never be followed or
	// stopped again and would run until the lifetime limit. It behaves like a
	// session without a manager (no run_in_background, a timeout kills, no
	// Monitor/TaskStop). Every gateway path sets an id (MCP and the harness
	// endpoints require one, chat streams generate one, `amadeus chat` too);
	// the task runner passes the backend's, which the backend always
	// generates but the runner does not check - that, and tests, are the only
	// way an empty id gets here.
	if d != nil && d.Jobs != nil && req.SessionID != "" && registryHasBash(req.FilesystemAccess) {
		wd.ConfigureJobs(tools.JobScope{Manager: d.Jobs, Session: req.SessionID})
	}
	// What failed inside the cage stays known across the session's turns (a new
	// Workdir is built every turn): only that may be asked for outside it.
	wd.ShareCageFailures(req.SessionID)
	if d != nil && d.Files != nil && req.FilesystemAccess != agents.FilesystemAccessNone {
		wd.ConfigureFiles(d.fileScope(req.SessionID))
	}
	// Checkpoints (H2.5b): the store is protected from every file tool the
	// session has; a recorder only where Write and Edit exist (the full
	// registry, the one with Bash) and the session has an id to find its
	// records by later.
	if d != nil && d.Checkpoints != nil && req.FilesystemAccess != agents.FilesystemAccessNone {
		var rec *checkpoint.Recorder
		if registryHasBash(req.FilesystemAccess) {
			rec = d.Checkpoints.Recorder(req.SessionID, req.TurnID)
			// The records name the session's root; a restore given allowed
			// roots refuses records made under another.
			rec.SetWorkRoot(wd.Root())
			if req.CheckpointScope != "" {
				rec.SetScope(req.CheckpointScope)
			}
			if req.CheckpointOwner != nil {
				rec.SetOwner(*req.CheckpointOwner)
			}
		}
		wd.ConfigureCheckpoint(d.Checkpoints.Dir(), rec)
	}
	// The media store (H2.9a-2) is protected the same way: a workdir that
	// holds the harness state dir must not let one session read, list or
	// overwrite the images another session showed its model.
	if root := d.mediaRoot(); root != "" && req.FilesystemAccess != agents.FilesystemAccessNone {
		wd.ProtectRoot(root)
	}
	// The attachment store too, but a turn's own read-only roots inside it
	// (its attachments' directories) stay readable.
	if d != nil && d.AttachmentsRoot != "" && req.FilesystemAccess != agents.FilesystemAccessNone {
		wd.ProtectRootExceptReadOnlyRoots(d.AttachmentsRoot)
	}
	if d != nil && d.AttachmentReadViewsRoot != "" && req.FilesystemAccess != agents.FilesystemAccessNone {
		wd.ProtectRootExceptReadOnlyRoots(d.AttachmentReadViewsRoot)
	}
	// The chat records' directory is protected on every turn; the one opening
	// is the turn's own workdir when that is a scratch folder in it.
	if d != nil && d.ChatRecordsRoot != "" && req.FilesystemAccess != agents.FilesystemAccessNone {
		wd.ProtectRootExceptWorkdirIn(d.ChatRecordsRoot, d.ChatScratchRoot)
	}
	// The language servers' managed directory (H8.4a): their programs and
	// manifest are run by the gateway, so no file tool reads or writes it and a
	// Bash write there is refused by the gate.
	if d != nil && d.LSP != nil && d.LSP.Dir != "" && req.FilesystemAccess != agents.FilesystemAccessNone {
		wd.ProtectRoot(d.LSP.Dir)
	}
	// The browser's managed directory (H9.1a), for the same reason.
	if d != nil && d.Browser != nil && d.Browser.Dir != "" && req.FilesystemAccess != agents.FilesystemAccessNone {
		wd.ProtectRoot(d.Browser.Dir)
	}
	// Which apps and bots the person allowed (H9.1g), for the same reason.
	if d != nil && d.Computer != nil && d.Computer.Dir != "" && req.FilesystemAccess != agents.FilesystemAccessNone {
		wd.ProtectRoot(d.Computer.Dir)
	}
	// The harness state directory as a whole: no write into it, on every
	// session whatever its filesystem access (H5.1e).
	if d != nil && d.HarnessStateRoot != "" {
		wd.ProtectStateRootForWrites(d.HarnessStateRoot, d.ChatScratchRoot)
	}
	return wd, nil
}

// fileScope is the session's read record. A session without an id has no key a
// later turn could find its record by, but the rule stays on (switching it off
// would let such a session overwrite unread files, the very thing it exists to
// prevent): the record is private to this Build - a manager of its own, freed
// with the Workdir - so a Read counts for the rest of that turn only. Unlike
// background jobs, nothing can leak from this: no process outlives it.
func (d *Deps) fileScope(sessionID string) tools.FileScope {
	if sessionID == "" {
		return tools.FileScope{Manager: tools.NewFileStateManagerWithLimits(1, 0), Session: ""}
	}
	return tools.FileScope{Manager: d.Files, Session: sessionID}
}

// mediaRoot is the media store's directory when the store has one
// (mediastore.Store.Dir), "" otherwise.
func (d *Deps) mediaRoot() string {
	if d == nil || d.Media == nil {
		return ""
	}
	if s, ok := d.Media.(interface{ Dir() string }); ok {
		return s.Dir()
	}
	return ""
}

// spillWorkdir is the session Workdir with its spill directory attached
// (see sessionWorkdir).
func (d *Deps) spillWorkdir(req Request) (*tools.Workdir, error) {
	if d == nil || d.Spill == nil || !registryHasBash(req.FilesystemAccess) {
		return tools.NewWorkdirWithReadOnlyRoots(req.WorkDir, req.ReadOnlyRoots)
	}
	target, err := d.Spill.Session(req.SessionID)
	if err != nil {
		log.Printf("engine: spill dizini kullanılamıyor, tam çıktı dosyaya yazılmayacak: %v", err)
		return tools.NewWorkdirWithReadOnlyRoots(req.WorkDir, req.ReadOnlyRoots)
	}
	roots := append(append([]string(nil), req.ReadOnlyRoots...), target.Dir)
	wd, err := tools.NewWorkdirWithReadOnlyRoots(req.WorkDir, roots)
	if err != nil {
		wd, plainErr := tools.NewWorkdirWithReadOnlyRoots(req.WorkDir, req.ReadOnlyRoots)
		if plainErr == nil {
			log.Printf("engine: spill dizini çalışma köküyle çakışıyor, tam çıktı dosyaya yazılmayacak: %v", err)
		}
		return wd, plainErr
	}
	wd.ConfigureSpill(target)
	return wd, nil
}

// registryHasBash mirrors BuildBridge's registry switch: only the full
// registry carries Bash, the one tool that spills today.
func registryHasBash(access agents.FilesystemAccess) bool {
	return access != agents.FilesystemAccessNone && access != agents.FilesystemAccessReadOnly
}

func isNilAppControl(b tools.AppControlBackend) bool {
	if b == nil {
		return true
	}
	v := reflect.ValueOf(b)
	return v.Kind() == reflect.Ptr && v.IsNil()
}

func isNilRecaller(recaller tools.AgentRecaller) bool {
	if recaller == nil {
		return true
	}
	value := reflect.ValueOf(recaller)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Ptr, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}

func isNilProjectSourcesClient(client tools.ProjectSourcesClient) bool {
	if client == nil {
		return true
	}
	value := reflect.ValueOf(client)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Ptr, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}

// VaultReader is a concrete pointer, so this comparison catches both an unset
// dependency and a typed nil without an interface-value ambiguity.
func isNilVaultReader(reader *vaultread.Reader) bool { return reader == nil }

type vaultReadOnlyClassifier struct{ next approval.ExternalClassifier }

func (c vaultReadOnlyClassifier) ClassifyExternal(call tools.Call) (approval.Request, bool) {
	if name := tools.CanonicalToolName(call.Name); name == tools.ToolMemorySearch || name == tools.ToolMemoryRead {
		return approval.Request{Tool: name, Risk: approval.RiskNone}, true
	}
	if c.next != nil {
		return c.next.ClassifyExternal(call)
	}
	return approval.Request{}, false
}

// Resolve picks the agent and account that will serve req and reports which
// engine they land on.
//
// Separate from Build because the two engines diverge completely after this
// point: the native one assembles a Loop here, while the bridge one hands the
// tool set to a CLI that owns its own loop. Both still have to agree on WHICH
// agent and account they are talking about, and that agreement lives here.
func (d *Deps) Resolve(req Request) (agents.Agent, accounts.Account, agents.EngineMode, error) {
	if d == nil || d.Accounts == nil {
		return agents.Agent{}, accounts.Account{}, "", fmt.Errorf("engine: hesap tablosu yapılandırılmamış")
	}
	if d.exploreWorker(req) {
		return d.resolveExplore(req)
	}
	if brand, ok := roomParticipantBrand(req.AgentID); ok {
		account, err := d.resolveBrandAccount(req, brand)
		if err != nil {
			return agents.Agent{}, accounts.Account{}, "", err
		}
		return agents.Agent{}, account, agents.EngineCLI, nil
	}
	agent, err := d.resolveAgent(req.AgentID)
	if err != nil {
		return agents.Agent{}, accounts.Account{}, "", err
	}
	account, err := d.resolveAccount(req, agent)
	if err != nil {
		return agents.Agent{}, accounts.Account{}, "", err
	}
	return agent, account, agent.EffectiveEngine(account.SupportsNativeEngine()), nil
}

func roomParticipantBrand(id string) (string, bool) {
	brand, found := strings.CutPrefix(id, "brand:")
	if !found || !accounts.BridgeCLIBrand(brand) {
		return "", false
	}
	return brand, true
}

// BrandAgentID is the reserved agent id of a chat with brand itself, no agent
// chosen.
func BrandAgentID(brand string) string { return brandAgentPrefix + brand }

const brandAgentPrefix = "brand:"

// localBrandAgent is who a chat with a local server's model itself is with
// (H3.6o): no name, no instructions, no layer of memory of its own, and the
// file access and approvals of a chat with a subscription brand. The id is
// one no agent record can have (agents.reservedAgentIDPrefix).
func localBrandAgent(id string) (agents.Agent, bool) {
	brand, found := strings.CutPrefix(id, brandAgentPrefix)
	if !found || !accounts.LocalServerBrand(brand) {
		return agents.Agent{}, false
	}
	return agents.Agent{ID: id, Brand: brand}, true
}

// BotlessAgent is who a main chat with no bot chosen uses connections as: the
// brand's reserved id with the connections given to such chats
// (skills.Skill.Botless), or false when there are none. Only for the person's
// own chat; a brand in a room is not one.
func (d *Deps) BotlessAgent(id string) (agents.Agent, bool) {
	brand, found := strings.CutPrefix(id, brandAgentPrefix)
	if !found || d == nil || d.Skills == nil {
		return agents.Agent{}, false
	}
	ids := d.Skills.BotlessConnections()
	return agents.Agent{ID: id, Brand: brand, SkillIDs: ids}, len(ids) > 0
}

func (d *Deps) resolveBrandAccount(req Request, brand string) (accounts.Account, error) {
	if strings.TrimSpace(req.AccountID) != "" {
		account, ok := d.Accounts.Resolve(req.AccountID)
		if !ok {
			return accounts.Account{}, fmt.Errorf("engine: bilinmeyen hesap %q", req.AccountID)
		}
		if !account.Active {
			return accounts.Account{}, fmt.Errorf("engine: %s hesabı pasif", req.AccountID)
		}
		if account.Brand != brand {
			return accounts.Account{}, fmt.Errorf("engine: %s marka katılımcısı %s hesabını kullanamaz", brand, account.Brand)
		}
		if !account.CanRunCLI() {
			return accounts.Account{}, fmt.Errorf("engine: %s için CLI hesabı yok", brand)
		}
		return account, nil
	}
	for _, account := range d.Accounts.ByBrand(brand) {
		if account.CanRunCLI() {
			return account, nil
		}
	}
	return accounts.Account{}, fmt.Errorf("engine: %s için CLI hesabı yok", brand)
}

func (d *Deps) resolveAgent(id string) (agents.Agent, error) {
	if strings.TrimSpace(id) == "" {
		return agents.Agent{}, fmt.Errorf("engine: agent_id zorunlu")
	}
	if agent, ok := localBrandAgent(id); ok {
		return agent, nil
	}
	if d.Agents == nil {
		return agents.Agent{}, fmt.Errorf("engine: ajan tablosu yapılandırılmamış")
	}
	agent, ok := d.Agents.Resolve(id)
	if !ok {
		return agents.Agent{}, fmt.Errorf("engine: bilinmeyen ajan %q", id)
	}
	if agent.Disabled {
		return agents.Agent{}, fmt.Errorf("%w: %q", router.ErrAgentDisabled, id)
	}
	return agent, nil
}

// resolveAccount picks the account that serves this session: an explicit
// choice, then the agent's own pin, then the first active account of the
// agent's brand.
func (d *Deps) resolveAccount(req Request, agent agents.Agent) (accounts.Account, error) {
	for _, id := range []string{req.AccountID, agent.AccountID} {
		if strings.TrimSpace(id) == "" {
			continue
		}
		account, ok := d.Accounts.Resolve(id)
		if !ok {
			return accounts.Account{}, fmt.Errorf("engine: bilinmeyen hesap %q", id)
		}
		if !account.Active {
			return accounts.Account{}, fmt.Errorf("engine: %s hesabı pasif", id)
		}
		if _, brandChat := localBrandAgent(agent.ID); brandChat && account.Brand != agent.Brand {
			return accounts.Account{}, fmt.Errorf("engine: %s hesabı %s markasının değil", id, agent.Brand)
		}
		return account, nil
	}

	for _, account := range d.Accounts.ByBrand(agent.Brand) {
		if account.Active {
			return account, nil
		}
	}
	return accounts.Account{}, fmt.Errorf("engine: %q markası için aktif hesap yok", agent.Brand)
}

// providers is every adapter this binary ships. The engine reaches adapters
// only through it: which adapter serves a brand, and how an account's
// credential becomes that adapter's, live in internal/harness/provider/registry.
var providers = registry.Builtin()

// buildProvider translates one account's brand and credential into a model
// backend.
// ProviderFor is the provider Build gives a session on account a with the
// reasoning effort effort: for a caller that moves a running session to
// another account of the same brand, endpoint and model (the gateway's native
// main chat failover, H3.2c). Nothing else of the session is rebuilt.
// session is the session's id, as Build's Request.SessionID: an Ollama
// server's num_ctx stays the session's (registry.Config.Session).
func (d *Deps) ProviderFor(a accounts.Account, effort, session string) (harness.Provider, error) {
	return d.buildProvider(a, effort, session)
}

// SideProviderFor is a provider on account a for one background call that
// belongs to no conversation (H4.2b), with the program's own reasoning effort
// effort. Only an account served by the OpenAI adapter: its sessions take no
// effort (registry.TakesEffort), this call does.
func (d *Deps) SideProviderFor(a accounts.Account, effort string) (harness.Provider, error) {
	name, ok := registry.AdapterForBrand(a.Brand)
	if !ok || name != registry.OpenAIAdapter {
		return nil, fmt.Errorf("engine: %q markası için yan çağrı sürücüsü yok", a.Brand)
	}
	cfg := d.providerConfig(a)
	cfg.SideEffort = effort
	return providers.Build(name, cfg)
}

// ResolveAgent is the agent Resolve would serve for id: known and enabled.
func (d *Deps) ResolveAgent(id string) (agents.Agent, error) {
	return d.resolveAgent(id)
}

// buildProvider is the provider for account a, serving session (""
// none: an Ollama server's num_ctx is then decided per request, not fixed
// for a conversation).
func (d *Deps) buildProvider(a accounts.Account, effort, session string) (harness.Provider, error) {
	name, ok := registry.AdapterForBrand(a.Brand)
	if !ok {
		return nil, fmt.Errorf("engine: %q markası için native adaptör yok", a.Brand)
	}
	cfg := d.providerConfig(a)
	cfg.Effort = effort
	cfg.Session = session
	return providers.Build(name, cfg)
}

// providerConfig is account a's adapter Config with the num_ctx settings
// (K1): the gateway's for every model, and the compaction model's stated
// window for that model when it is served by the same endpoint as a, so the
// session's requests and the summaries ask the server for one length.
func (d *Deps) providerConfig(a accounts.Account) registry.Config {
	cfg := registry.ConfigFor(a, d.SecretsDir, d.ConfigBaseDir)
	cfg.NumCtx = d.OllamaNumCtx
	if d.TaskModels == nil {
		return cfg
	}
	setting, ok := d.TaskModels.Compaction()
	if !ok || setting.ContextWindow <= 0 {
		return cfg
	}
	if setting.AccountID != a.ID {
		other, ok := d.Accounts.Resolve(setting.AccountID)
		if !ok || !registry.SameEndpoint(other, a) {
			return cfg
		}
	}
	cfg.ModelNumCtx = map[string]int{setting.Model: setting.ContextWindow}
	return cfg
}

// EffortError is a reasoning effort a session cannot take (CheckEffort): the
// caller's to fix, never a server fault. Its text quotes no level the caller
// sent, only the ones the model takes.
type EffortError struct{ msg string }

func (e EffortError) Error() string { return e.msg }

// CheckEffort reports whether req's reasoning effort may go to the model req
// resolves to (H3.6d), the way Build decides it, before anything is built;
// nil when req has none. A caller that must refuse before it changes
// anything (the gateway's native main chat) asks this first; Build asks
// again.
func (d *Deps) CheckEffort(ctx context.Context, req Request) error {
	if req.Effort == "" {
		return nil
	}
	if d == nil || d.Accounts == nil {
		return fmt.Errorf("engine: hesap tablosu yapılandırılmamış")
	}
	agent, account, _, err := d.Resolve(req)
	if err != nil {
		return err
	}
	return d.checkEffort(ctx, req, account, firstNonEmpty(req.Model, account.NativeModel(agent.Brand, agent.Model)))
}

// checkEffort: an effort is sent only when it has an effort's shape, the
// serving adapter has a place for it, and it is one of the levels the
// model's own list states (modelcaps.Reasoning.Offered). A model whose
// levels are unknown, or said to be "every level", takes none: nothing is
// guessed.
func (d *Deps) checkEffort(ctx context.Context, req Request, account accounts.Account, model string) error {
	if req.Effort == "" {
		return nil
	}
	if !modelcaps.EffortName(req.Effort) {
		return EffortError{msg: "Geçersiz efor değeri"}
	}
	adapter, ok := registry.AdapterForBrand(account.Brand)
	if !ok || !registry.TakesEffort(account) {
		return EffortError{msg: "Bu hesabın sağlayıcısı efor seçimini desteklemiyor"}
	}
	failed := false
	caps := d.modelCapsCtx(ctx, req, account, adapter, model, modelcaps.FieldReasoning, func() { failed = true })
	offered := caps.Reasoning.Offered()
	switch {
	case len(offered) == 0 && failed:
		return EffortError{msg: "Modelin efor düzeyleri okunamadı; efor seçmeden gönderin ya da sonra yeniden deneyin"}
	case len(offered) == 0:
		return EffortError{msg: "Bu model için efor düzeyleri bilinmiyor; efor seçmeden gönderin"}
	case !slices.Contains(offered, req.Effort):
		return EffortError{msg: "Bu model bu efor düzeyini almıyor; geçerli düzeyler: " + strings.Join(offered, ", ")}
	}
	return nil
}

// modelCaps decides the wanted facts about the session's model, in
// modelcaps.Resolver's order: what the request says, then Deps.ImageInput;
// then the live source the adapter's registry entry names (the Ollama server,
// the provider's own model list); then the embedded table. What none of them
// knows is unknown.
func (d *Deps) modelCaps(req Request, account accounts.Account, adapter, model string, want modelcaps.Field) modelcaps.Caps {
	return d.modelCapsCtx(context.Background(), req, account, adapter, model, want, nil)
}

// modelCapsCtx is modelCaps with the live source bounded by ctx, and
// sourceFailed (when set) told that the source could not answer.
func (d *Deps) modelCapsCtx(ctx context.Context, req Request, account accounts.Account, adapter, model string, want modelcaps.Field, sourceFailed func()) modelcaps.Caps {
	override := req.ModelCaps
	if req.ImageInput != nil {
		override.ImageInput = modelcaps.SupportOf(*req.ImageInput)
	}
	if want&modelcaps.FieldImageInput != 0 && override.ImageInput == modelcaps.Unknown && d.ImageInput != nil {
		override.ImageInput = d.ImageInput(account, adapter, model)
	}
	return modelcaps.Resolver{
		Override: override,
		Source:   d.capabilitySource(account, adapter),
		OnSourceError: func(err error) {
			log.Printf("engine: %v", err)
			if sourceFailed != nil {
				sourceFailed()
			}
		},
	}.Resolve(ctx, modelcaps.Query{Adapter: adapter, Model: model}, want)
}

// capabilitySource is the live source of the adapter's models; nil when it has
// none.
func (d *Deps) capabilitySource(account accounts.Account, adapter string) modelcaps.Source {
	return providers.CapabilitySource(adapter, registry.SourceConfig{Account: account, Catalog: d.ModelCatalog, SecretsDir: d.SecretsDir})
}

// imageInput decides whether the session's model takes image input
// (H2.9a-2). A model no layer knows, or a server that does not answer, is
// unknown and treated as not seeing: an image a model cannot take fails the
// request, while a missing one only costs the picture (the tool's text
// summary still arrives, with a note saying the model's image support is
// unknown).
func (d *Deps) imageInput(req Request, account accounts.Account, adapter, model string) harness.ImageInputSupport {
	return d.modelCaps(req, account, adapter, model, modelcaps.FieldImageInput).ImageInput
}

// validInheritedApprovalMode: ask and auto_risky are never inherited, so
// they are not representable here at all.
func validInheritedApprovalMode(mode agents.ApprovalMode) bool {
	return mode == "" || mode == agents.ApprovalModeFullAuto
}

// buildGate assembles the approval gate for one session.
//
// A missing asker means nobody can be asked, and the gate's own default then
// applies: it refuses everything that needs approval rather than waving it
// through. Silence is never consent, at every layer.
// memoryView is a session's memory view, the one place it is built: Build
// pins the block for it, BuildBridge binds the Memory tool and the gate to
// it, so the native loop and the bridge can never disagree on which layers a
// session has (H4.1b).
//
// The agent's policy (MemoryIsolated, MemoryReadOnly) holds on the shared-only
// view too: the raw MCP endpoint's isolated agent sees no layer at all (and
// gets no Memory tool), a write_policy none one reads the shared layer only.
func memoryView(req Request) memory.View {
	if req.MemorySharedOnly {
		return memory.View{Isolated: req.MemoryIsolated, ReadOnly: req.MemoryReadOnly}
	}
	return memory.View{AgentID: req.AgentID, ProjectID: req.ChatProjectID, Isolated: req.MemoryIsolated, ReadOnly: req.MemoryReadOnly}
}

// MemoryView is the memory view BuildBridge gives a session of req, the
// agent's record applied (ResolveMemoryPolicy) unless req already holds it:
// the layers a bridge chat pins to its CLI identity text (H4.1e) are then the
// ones its Memory tool and gate see.
func (d *Deps) MemoryView(req Request) memory.View {
	return memoryView(d.ResolveMemoryPolicy(req))
}

// ResolveMemoryPolicy is req with its agent's memory policy read from the
// record (withAgentMemoryPolicy) and kept on req.MemoryPolicy, so Build and
// BuildBridge apply that one. A caller that pins something for the
// session's memory view before the bridge is built (a bridge chat's turn,
// H4.1e fix1) resolves once and passes the result on.
func (d *Deps) ResolveMemoryPolicy(req Request) Request {
	return d.withAgentMemoryPolicy(req)
}

func (d *Deps) buildGate(req Request, wd *tools.Workdir) *approval.Gate {
	if d == nil {
		// A nil Deps can still assemble a bridge (tools need no tables), and
		// the gate it gets has no asker - which means it refuses everything
		// that needs permission. That is the correct behaviour, not a bug.
		opts := []approval.Option{approval.WithPathAccess(wd), approval.WithApprovalMode(req.ApprovalMode), approval.WithMemoryView(memoryView(req))}
		if req.InheritedApprovalMode == agents.ApprovalModeFullAuto && req.ApprovalMode != agents.ApprovalModeFullAuto {
			opts = append(opts, approval.WithInheritedFullAuto(req.ApprovalMode))
		}
		if req.PlanApprover != nil || req.PlanSwitch {
			opts = append(opts, approval.WithPlanTool())
		}
		if req.Goals != nil {
			opts = append(opts, approval.WithGoalTool())
		}
		if req.Automations != nil {
			opts = append(opts, approval.WithCronTool())
		}
		if req.Wakeup != nil {
			opts = append(opts, approval.WithWakeupTool())
		}
		if req.PluginRequest != nil {
			opts = append(opts, approval.WithPluginRequestTool())
		}
		if req.TurnBoundaryUnknown {
			opts = append(opts, approval.WithoutTurnReads())
		}
		return approval.NewGate(nil, opts...)
	}
	opts := []approval.Option{approval.WithPathAccess(wd)}
	if req.SessionID != "" {
		opts = append(opts, approval.WithPathSession(d.pathSessionStore(), req.AgentID+"\x1f"+req.SessionID+"\x1f"+wd.Root()))
	}
	opts = append(opts, approval.WithAgentID(req.AgentID))
	opts = append(opts, approval.WithWorkdir(req.WorkDir))
	// The Memory tool's view: a write naming no layer is signed for the
	// layer it falls back to (H4.1b).
	opts = append(opts, approval.WithMemoryView(memoryView(req)))
	// Raw brand sessions have no agent policy, even if a caller happens to
	// provide a similarly named identity elsewhere.
	own := req.ApprovalMode
	if own == "" && d.Agents != nil && !strings.HasPrefix(req.AgentID, "brand:") {
		if agent, ok := d.Agents.Resolve(req.AgentID); ok {
			own = agent.EffectiveApprovalMode()
		}
	}
	if own != "" {
		opts = append(opts, approval.WithApprovalMode(own))
	}
	// An owner's full_auto reaches a room participant on top of its own policy
	// (own is what a revocation falls back to). A participant already in
	// full_auto by itself is not relabelled: that audit trail stays its own.
	if req.InheritedApprovalMode == agents.ApprovalModeFullAuto && own != agents.ApprovalModeFullAuto {
		opts = append(opts, approval.WithInheritedFullAuto(own))
	}
	if d.Allowlist != nil {
		opts = append(opts, approval.WithAllowlist(d.Allowlist))
	}
	if d.Rules != nil {
		opts = append(opts, approval.WithRules(d.Rules))
	}
	if d.Hooks != nil {
		opts = append(opts, approval.WithHooks(d.Hooks), approval.WithHookWarn(hookWarn(req)))
	}
	if d.AuditPath != "" {
		opts = append(opts, approval.WithAudit(d.AuditPath))
	}
	if len(req.PreApproved) > 0 {
		opts = append(opts, approval.WithPreApproved(req.PreApproved))
	}
	if req.ExternalClassifier != nil {
		opts = append(opts, approval.WithExternalClassifier(req.ExternalClassifier))
	}
	// Native plan mode (H3.6g): the same condition Build registers the
	// ExitPlanMode tool on, so the Gate lets that call through without a card
	// exactly when the tool is there (a plan switch's turn out of plan mode
	// too, H5.1d). Every other session leaves it unknown.
	if req.PlanApprover != nil || req.PlanSwitch {
		opts = append(opts, approval.WithPlanTool())
	}
	// The goal tools (H7.1a): the same condition Build registers them on.
	if req.Goals != nil {
		opts = append(opts, approval.WithGoalTool())
	}
	// CronCreate and CronDelete (H7.2b): the same condition they are registered on.
	if req.Automations != nil {
		opts = append(opts, approval.WithCronTool())
	}
	// ScheduleWakeup (H7.2c): the same condition it is registered on.
	if req.Wakeup != nil {
		opts = append(opts, approval.WithWakeupTool())
	}
	// RequestPluginInstall (H8.2-4): the same condition it is registered on.
	if req.PluginRequest != nil {
		opts = append(opts, approval.WithPluginRequestTool())
	}
	// K4 fix 2: an approved .env read is held for the turn only where the
	// turn's end is known (TurnBoundaryUnknown is a raw /v1/mcp session).
	if req.TurnBoundaryUnknown {
		opts = append(opts, approval.WithoutTurnReads())
	}
	if req.AskExpiry != nil {
		opts = append(opts, approval.WithAskExpiry(*req.AskExpiry))
	}
	if len(req.NoCards) > 0 {
		opts = append(opts, approval.WithoutCards(req.NoCards...))
	}

	if req.noAsker {
		return approval.NewGate(noAsker, opts...)
	}
	return approval.NewGate(d.Asker, opts...)
}

// systemPrompt folds the agent's identity into the base prompt, so the native
// engine's agents read the same way the CLI/bridge engines do -
// agents.ComposeIdentity is shared with the CLI's RuntimeContext formatter
// (2026-09-11 identity fix).
//
// instructionFiles (the project instruction file block, "" when none) goes
// last, after every existing part, so the bytes and order of those are
// untouched; the memory block the loop adds later follows it.
//
// skillCatalog is the assigned prompt skills' catalog (tools.SkillCatalog):
// names and descriptions only, in the place the full bodies used to take
// (H2.9c). The Skill tool hands a body over when the model asks for it.
func systemPrompt(base string, a agents.Agent, skillCatalog string, profile agents.UserProfile, instructionFiles string) string {
	parts := make([]string, 0, 4)
	if s := strings.TrimSpace(base); s != "" {
		parts = append(parts, s)
	}
	if s := agents.ComposeIdentity(a, profile); s != "" {
		parts = append(parts, s)
	}
	if s := strings.TrimSpace(skillCatalog); s != "" {
		parts = append(parts, s)
	}
	if s := strings.TrimSpace(instructionFiles); s != "" {
		parts = append(parts, s)
	}
	return strings.Join(parts, "\n\n")
}

// registerSkill is progressive skill disclosure (H2.9c): the Skill tool exists
// only for an agent with at least one prompt skill, so every other agent's tool
// list keeps its bytes. Right after TodoWrite, which every registry variant
// has, so its place is fixed.
func registerSkill(registry *tools.Registry, entries []tools.SkillEntry) {
	if len(entries) > 0 {
		registry.RegisterAfter(tools.ToolTodoWrite, tools.NewSkill(entries))
	}
}

// bridgeSkills are the prompt skills a bridge turn of req serves: its agent's,
// none for a search worker.
func (d *Deps) bridgeSkills(req Request) []tools.SkillEntry {
	if d == nil || d.Agents == nil || req.AgentID == "" || d.exploreWorker(req) {
		return nil
	}
	agent, ok := d.Agents.Resolve(req.AgentID)
	if !ok {
		return nil
	}
	return d.promptSkills(agent)
}

// BridgeSkillCatalog is the catalog of the Skill tool BuildBridge gives req,
// "" without one. The bridge has no system prompt of its own: the caller adds
// it to the CLI's identity text.
func (d *Deps) BridgeSkillCatalog(req Request) string {
	return tools.SkillCatalog(d.bridgeSkills(req))
}

// promptSkills resolves the agent's assigned prompt skills into the entries
// the catalog lists and the Skill tool loads; both order and name them
// (tools.OrderSkillEntries), so the order agent.SkillIDs arrives in does not
// matter. A skill with no text is left out, as it always was: a catalog
// entry whose body is empty would invite a pointless load. (A GitHub skill
// kept as a whole clone has no Content here; only a CLI turn without the
// bridge gets it, through --plugin-dir.) So is a deactivated
// one: the backend drops it from skill_ids, but a gateway cache synced
// before that would still offer it; a record without the field (older
// syncs) counts as active. Only this agent's skills: another agent's cannot
// be loaded by name.
func (d *Deps) promptSkills(agent agents.Agent) []tools.SkillEntry {
	if d == nil || d.Skills == nil {
		return nil
	}
	var entries []tools.SkillEntry
	for _, id := range agent.SkillIDs {
		skill, ok := d.Skills.Resolve(id)
		if !ok || skill.Type != "prompt" || strings.TrimSpace(skill.Content) == "" {
			continue
		}
		if skill.Active != nil && !*skill.Active {
			continue
		}
		entries = append(entries, tools.SkillEntry{ID: skill.ID, Name: skill.Name, Description: skill.Description, Content: skill.Content})
	}
	return entries
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// effectiveMaxTurns applies a per-call override when present, otherwise the
// agent's own persisted default (OA-03 Faz D) - the same override-wins-
// over-persisted-default shape as internal/cliexec.resolveTimeout. Neither
// value set (both <= 0) is unchanged behavior: harness.New's own
// defaultMaxTurns applies, since Build only appends WithMaxTurns when its
// result is > 0.
func effectiveMaxTurns(requested, agentDefault int) int {
	if requested > 0 {
		return requested
	}
	return agentDefault
}

var pathSessionsMu sync.Mutex

func (d *Deps) pathSessionStore() *approval.PathSessions {
	pathSessionsMu.Lock()
	defer pathSessionsMu.Unlock()
	if d.pathSessions == nil {
		d.pathSessions = &approval.PathSessions{}
	}
	return d.pathSessions
}

// InitializePathSessions must precede per-turn copies of Deps so all turns
// retain the same session permissions while replacing their asking channel.
func (d *Deps) InitializePathSessions() {
	if d != nil {
		d.pathSessionStore()
	}
}

// ForgetSessionGrant revokes a carried filesystem permission by exact signature.
func (d *Deps) ForgetSessionGrant(signature string) {
	if d != nil {
		d.pathSessionStore().ForgetSessionGrant(signature)
	}
}
