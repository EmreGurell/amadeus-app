// Package httpapi exposes the gateway's HTTP surface:
// POST /v1/route - see SCOPE.md "Teknik Detaylar" for the wire schema.
// GET/POST /v1/config/vault, GET /v1/memory/pending, POST /v1/memory/approve,
// POST /v1/memory/reject - see the Faz 3 spec (Amadeus#2) for the wire schema.
// POST /v1/vault/sync manually triggers the configured vault clone sync.
// GET /v1/agents - see the Faz 5 spec (Amadeus#6) for the wire schema.
// GET /v1/accounts - see the Faz 5 spec (Amadeus#11) for the wire schema.
// GET /v1/receipts/today, GET /v1/vault/sync-status - see the Faz 5 spec
// (Amadeus#12) for the wire schema.
package httpapi

import (
	"amadeus/internal/chatresume"
	"amadeus/internal/claudesessions"
	"amadeus/internal/computer"
	"amadeus/internal/systemresources"
	"amadeus/internal/turnregistry"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"amadeus/internal/accountauth"
	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/clipath"
	"amadeus/internal/envfilter"
	"amadeus/internal/environment"
	"amadeus/internal/harness/filechange"
	"amadeus/internal/harness/provider/openaicompat/preset"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpclient"
	"amadeus/internal/memory/approval"
	"amadeus/internal/memory/notes"
	"amadeus/internal/memory/vaultread"
	"amadeus/internal/memory/vaultsync"
	"amadeus/internal/memory/vaulttasks"
	"amadeus/internal/modelcatalog"
	"amadeus/internal/providers"
	"amadeus/internal/providerusage"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
	"amadeus/internal/skills"
	"amadeus/internal/sourceembedding"
	"amadeus/internal/sourcesummary"
	"amadeus/internal/taskrunner"
	"amadeus/internal/vaultconfig"
	"amadeus/internal/vaultsearch"
	"amadeus/internal/worktree"
)

// boardPath is the one kanban board Amadeus#10 reads/writes - a fixed path
// rather than a request parameter, since the write side (handleMemoryDecide)
// must independently trust it without the caller being able to point it at
// an arbitrary file.
const boardPath = "Boards/Engineering.md"

const (
	vaultSyncTimeout      = 60 * time.Second
	vaultRepoCheckTimeout = 20 * time.Second
)

var errVaultRepoPushAccessDenied = errors.New("vault repository is not writable with this token")

type vaultRepoHTTPClient interface {
	Do(*http.Request) (*http.Response, error)
}

func dailyNotePath(t time.Time) string {
	return "Daily/" + t.Format("2006-01-02") + ".md"
}

// routeRequest is the POST /v1/route request body. role/work_dir and
// agent_id/session_id are both optional - see Amadeus#3 (role resolves to a
// brand via the gateway's role table, work_dir sets the CLI subprocess's cwd)
// and Amadeus#6 (agent_id resolves to a brand via the gateway's agent table,
// independent of role and taking over when both are set; session_id, only
// meaningful alongside agent_id, is what GET /v1/agents reports as "running"
// for the duration of this call).
type routeRequest struct {
	Brand     string   `json:"brand"`
	Role      string   `json:"role"`
	AgentID   string   `json:"agent_id"`
	SessionID string   `json:"session_id"`
	Prompt    string   `json:"prompt"`
	Args      []string `json:"args"`
	WorkDir   string   `json:"work_dir"`
}

// routeResponse is the POST /v1/route response body.
type routeResponse struct {
	AccountID  string `json:"account_id"`
	Brand      string `json:"brand"`
	Output     string `json:"output"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
}

// vaultConfigRequest is the POST /v1/config/vault request body.
type vaultConfigRequest struct {
	RepoURL    string `json:"repo_url"`
	OAuthToken string `json:"oauth_token"`
}

// decideRequest is the POST /v1/memory/approve and /v1/memory/reject request body.
type decideRequest struct {
	ID string `json:"id"`
}

// agentResponse is one entry in the GET /v1/agents response body: a
// configured identity (from agents.yaml) plus any of its runs currently in
// flight (from the Router's in-memory instance table). Running is always a
// (possibly empty) array, never null.
type agentResponse struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Persona   string   `json:"persona"`
	Task      string   `json:"task"`
	Brand     string   `json:"brand"`
	AccountID string   `json:"account_id,omitempty"`
	ExtraArgs []string `json:"extra_args"`
	// AllowLocalFallback (Amadeus#20, 2026-09-01): now round-tripped through
	// the dashboard CRUD instead of agents.yaml-only - see the doc comment
	// on agentWriteRequest for why this MUST be echoed back exactly like
	// SkillIDs already was.
	AllowLocalFallback bool     `json:"allow_local_fallback"`
	SkillIDs           []string `json:"skill_ids"`
	// Engine (Amadeus#20) joins the same round-trip contract: empty means
	// "derive from the serving account", so it is echoed as-is rather than
	// resolved here - resolving would make the stored preference invisible
	// and un-editable.
	Engine       string `json:"engine,omitempty"`
	ApprovalMode string `json:"approval_mode"`
	// Type/FilesystemAccess/WorkspaceMode/Delegation*/Memory*/SecretIDs
	// (agent screen redesign, 2026-09-11) join the same round-trip contract
	// as everything above - see agents.Agent's own doc comments for what, if
	// anything, currently reads each one.
	Type                    string   `json:"agent_type,omitempty"`
	FilesystemAccess        string   `json:"filesystem_access,omitempty"`
	WorkspaceMode           string   `json:"workspace_mode,omitempty"`
	DelegationConfigured    bool     `json:"delegation_configured"`
	DelegationEnabled       bool     `json:"delegation_enabled"`
	DelegationAllowedAgents []string `json:"delegation_allowed_agents"`
	MemoryReadScopes        []string `json:"memory_read_scopes"`
	MemoryWritePolicy       string   `json:"memory_write_policy,omitempty"`
	// MemoryIsolated (H4.1c) is always present, false included: a reader
	// tells "not isolated" from "an older gateway" by its presence.
	MemoryIsolated bool     `json:"memory_isolated"`
	SecretIDs      []string `json:"secret_ids"`
	// Disabled/Model/DelegationMaxDepth/TimeoutSeconds/MaxTurns (agent screen
	// Pass 3, 2026-09-11) join the same round-trip contract.
	Disabled           bool           `json:"disabled"`
	Model              string         `json:"model,omitempty"`
	DelegationMaxDepth int            `json:"delegation_max_depth,omitempty"`
	TimeoutSeconds     int            `json:"timeout_seconds,omitempty"`
	MaxTurns           int            `json:"max_turns,omitempty"`
	Running            []instanceView `json:"running"`
}

// instanceView is one currently-running instance of an agent, as reported by
// router.InstanceTable.
type instanceView struct {
	SessionID string    `json:"session_id"`
	AccountID string    `json:"account_id"`
	Brand     string    `json:"brand"`
	StartedAt time.Time `json:"started_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// agentWriteRequest is the POST /v1/agents and PUT /v1/agents/{id} request
// body (Amadeus#9). For PUT, ID is ignored - the path's {id} is what's
// updated, matching agents.Table.Update's "id is immutable through Update"
// contract.
type agentWriteRequest struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Persona   string   `json:"persona"`
	Task      string   `json:"task"`
	Brand     string   `json:"brand"`
	AccountID string   `json:"account_id"`
	ExtraArgs []string `json:"extra_args"`
	// AllowLocalFallback (Amadeus#20, 2026-09-01): was agents.yaml-only
	// until now (internal/agents.Agent's own doc comments used to say "not
	// exposed via dashboard CRUD") - a REAL bug this fixes alongside adding
	// UI for it: handleAgentUpdate used to rebuild the whole agents.Agent
	// from just this struct's fields, so any update made through the API
	// (dashboard or otherwise) silently zeroed out an existing agent's
	// AccountID/AllowLocalFallback - e.g. editing Crook's name would have
	// wiped its Ollama account pin with no warning. Same "full round-trip,
	// not a server-side merge" pattern SkillIDs already uses below.
	AllowLocalFallback bool `json:"allow_local_fallback"`
	// SkillIDs (Amadeus#13): dashboard-backend's AgentsService pushes this
	// on every agent create/update AND on every SkillsService.assign/
	// unassign (re-sending the agent's full current skill_ids, not just a
	// delta - see agents.service.ts's syncAndPersist call sites).
	SkillIDs []string `json:"skill_ids"`
	// Engine (Amadeus#20): same contract as the pair above. A PUT that omits
	// it moves the agent back to derived behavior, which for a claude agent
	// pinned to bridge would silently take its tools away - so every write
	// path sends the agent's current value.
	Engine       string `json:"engine"`
	ApprovalMode string `json:"approval_mode"`
	// Type/FilesystemAccess/WorkspaceMode/Delegation*/Memory*/SecretIDs
	// (agent screen redesign, 2026-09-11): same full-round-trip contract as
	// SkillIDs/Engine above - dashboard-backend's AgentsService always sends
	// its current view of every one of these, never a partial patch.
	Type                    string   `json:"agent_type"`
	FilesystemAccess        string   `json:"filesystem_access"`
	WorkspaceMode           string   `json:"workspace_mode"`
	DelegationConfigured    bool     `json:"delegation_configured"`
	DelegationEnabled       bool     `json:"delegation_enabled"`
	DelegationAllowedAgents []string `json:"delegation_allowed_agents"`
	MemoryReadScopes        []string `json:"memory_read_scopes"`
	MemoryWritePolicy       string   `json:"memory_write_policy"`
	// MemoryIsolated (H4.1c): same full round-trip; a body without it (an
	// older backend) makes the agent not isolated. In the body it is true or
	// false, null included in what is refused (strictBool).
	MemoryIsolated     strictBool `json:"memory_isolated"`
	SecretIDs          []string   `json:"secret_ids"`
	Disabled           bool       `json:"disabled"`
	Model              string     `json:"model"`
	DelegationMaxDepth int        `json:"delegation_max_depth"`
	TimeoutSeconds     int        `json:"timeout_seconds"`
	MaxTurns           int        `json:"max_turns"`
}

// strictBool is a bool request field that, when present, must be true or
// false. encoding/json decodes null into a plain bool as false without an
// error, so on a full-replace PUT "memory_isolated": null would quietly turn
// isolation off (H4.1c fix 1). A missing field never reaches UnmarshalJSON
// and stays false; null and every other type are a decode error (400).
type strictBool bool

func (b *strictBool) UnmarshalJSON(data []byte) error {
	switch string(data) {
	case "true":
		*b = true
	case "false":
		*b = false
	default:
		return fmt.Errorf("must be true or false, got %s", data)
	}
	return nil
}

type errorResponse struct {
	Error string `json:"error"`
}

// accountStatusResponse is one entry in the GET /v1/accounts response body -
// the dashboard's "Hesap Havuzu" panel (Amadeus#11). CooldownUntil is null
// when the account isn't currently rate-limited.
type accountStatusResponse struct {
	ID            string     `json:"id"`
	Brand         string     `json:"brand"`
	Active        bool       `json:"active"`
	InCooldown    bool       `json:"in_cooldown"`
	CooldownUntil *time.Time `json:"cooldown_until"`
}

// accountUsageResponse is GET /v1/accounts/usage (Amadeus#27 1c) - one
// configured (or today-seen) account's observed receipt rollup plus live
// cooldown and cached provider quota. Unknown windows are never invented as zero.
type accountUsageResponse struct {
	ID            string     `json:"id"`
	Brand         string     `json:"brand"`
	Active        bool       `json:"active"`
	InCooldown    bool       `json:"in_cooldown"`
	CooldownUntil *time.Time `json:"cooldown_until"`
	CooldownKind  string     `json:"cooldown_kind,omitempty"`
	AttemptCount  int        `json:"attempt_count"`
	InputTokens   int        `json:"input_tokens"`
	OutputTokens  int        `json:"output_tokens"`
	CostUSD       *float64   `json:"cost_usd,omitempty"`
	CostComplete  bool       `json:"cost_complete"`
	LastAttemptAt *time.Time `json:"last_attempt_at,omitempty"`
	providerusage.Quota
}

type accountsUsageResponse struct {
	Date     string                 `json:"date"`
	Accounts []accountUsageResponse `json:"accounts"`
}

// accountResponse is the full account shape (POST/PUT /v1/accounts, Amadeus#16)
// - a superset of accountStatusResponse's status-only view above, which
// GET /v1/accounts keeps using unchanged (Amadeus#11's existing contract).
type accountResponse struct {
	ID         string `json:"id"`
	Brand      string `json:"brand"`
	ConfigEnv  string `json:"config_env,omitempty"`
	ConfigPath string `json:"config_path,omitempty"`
	Command    string `json:"command"`
	Active     bool   `json:"active"`
	Model      string `json:"model,omitempty"`
	Local      bool   `json:"local,omitempty"`
	// Amadeus#20 credential fields. SecretRef is a file NAME, never a secret -
	// the value itself is read from disk at use time and never travels through
	// this API.
	Auth      string `json:"auth,omitempty"`
	SecretRef string `json:"secret_ref,omitempty"`
	BaseURL   string `json:"base_url,omitempty"`
}

// accountWriteRequest is the POST /v1/accounts and PUT /v1/accounts/{id}
// request body (Amadeus#16). For PUT, ID is ignored - the path's {id} is
// what's updated, matching accounts.Table.Update's "id is immutable through
// Update" contract. This is a generic Table CRUD primitive - the business
// rule that cloud brands (claude/codex) must go through POST
// /v1/accounts/login first, never straight to this endpoint, is enforced by
// dashboard-backend (the only real caller), not here.
type accountWriteRequest struct {
	ID         string `json:"id"`
	Brand      string `json:"brand"`
	ConfigEnv  string `json:"config_env"`
	ConfigPath string `json:"config_path"`
	Command    string `json:"command"`
	Active     bool   `json:"active"`
	Model      string `json:"model"`
	Local      bool   `json:"local"`
	// Amadeus#20 credential fields. PUT replaces the whole record, so a caller
	// that omits these ERASES them - which is exactly the bug class found on
	// 2026-09-01 (a PUT silently dropping account_id and the permission
	// flags). dashboard-backend therefore builds its payload from the stored
	// row, not from the client's patch, and there is a regression test for it
	// on both sides.
	Auth      string `json:"auth"`
	SecretRef string `json:"secret_ref"`
	BaseURL   string `json:"base_url"`
	// APIKey is write only (H3.1c): the key itself, kept below the secrets
	// directory for the brand and base URL of this request, under a ref this
	// side picks (accounts.SecretRefFor) and answers as secret_ref. No response
	// carries it. Empty keeps whatever secret_ref names.
	APIKey string `json:"api_key"`
	// ChangeID is a name the caller gives this write; a PUT with it as Revert,
	// and nothing else, takes the write back within a minute, as long as no
	// account was written after it, by a roster either.
	ChangeID string `json:"change_id"`
	Revert   string `json:"revert"`
}

// AccountAuthDeps bundles what POST/GET /v1/accounts/login* need (Amadeus#16):
// the single in-flight login job tracker, and the base directory each new
// account's isolated config dir (CLAUDE_CONFIG_DIR/CODEX_HOME) is created
// under - ConfigBaseDir/<account_id>, gateway-derived so the caller never
// has to construct or guess the path itself.
type AccountAuthDeps struct {
	Jobs          *accountauth.JobTable
	ConfigBaseDir string
}

// accountLoginJobResponse mirrors accountauth.LoginJob's JSON shape for
// POST /v1/accounts/login and GET /v1/accounts/login/{session_id}.
type accountLoginJobResponse struct {
	SessionID string `json:"session_id"`
	AccountID string `json:"account_id"`
	Brand     string `json:"brand"`
	ConfigDir string `json:"config_dir"`
	Status    string `json:"status"`
	AuthURL   string `json:"auth_url,omitempty"`
	UserCode  string `json:"user_code,omitempty"`
	// NeedsCode: the CLI takes a code the sign-in page may show (POST .../code).
	NeedsCode    bool   `json:"needs_code,omitempty"`
	ErrorMessage string `json:"error_message,omitempty"`
	// InstallCommand: the CLI is not installed; the vendor's installer line.
	InstallCommand string `json:"install_command,omitempty"`
	// Outdated: it is installed, but too old. Installing: that is being done.
	Outdated   bool `json:"outdated,omitempty"`
	Installing bool `json:"installing,omitempty"`
}

func toAccountLoginJobResponse(j accountauth.LoginJob) accountLoginJobResponse {
	return accountLoginJobResponse{
		SessionID: j.SessionID, AccountID: j.AccountID, Brand: j.Brand, ConfigDir: j.ConfigDir,
		Status: string(j.Status), AuthURL: j.AuthURL, UserCode: j.UserCode, ErrorMessage: j.ErrorMessage,
		InstallCommand: j.InstallCommand, Outdated: j.Outdated, Installing: j.Installing, NeedsCode: j.NeedsCode,
	}
}

// vaultConfigStatusResponse is the GET /v1/config/vault response body
// (Amadeus#11) - whether a vault repo is currently configured. RepoURL is
// empty when Configured is false. OAuthToken never appears here.
type vaultConfigStatusResponse struct {
	Configured bool   `json:"configured"`
	RepoURL    string `json:"repo_url"`
}

// vaultSyncStatusResponse is the GET /v1/vault/sync-status response body
// (Amadeus#12) - the dashboard's "Bellek" panel's vault-sync row.
// LastSyncedAt is null when nothing is cloned yet (no vault configured, or
// the clone directory isn't a git repo).
type vaultSyncStatusResponse struct {
	LastSyncedAt  *time.Time `json:"last_synced_at"`
	LastCommitAt  *time.Time `json:"last_commit_at"`
	LastSuccessAt *time.Time `json:"last_success_at"`
	LastAttemptAt *time.Time `json:"last_attempt_at"`
	LastError     string     `json:"last_error"`
	InProgress    bool       `json:"in_progress"`
	RepoURL       string     `json:"repo_url"`
	Branch        string     `json:"branch"`
	ClonePath     string     `json:"clone_path"`
}

type vaultScopesResponse struct {
	Scopes []string `json:"scopes"`
}

type vaultBrowseResponse struct {
	Entries []vaultread.Entry `json:"entries"`
}

type vaultResolveResponse struct {
	Ref         string `json:"ref"`
	Type        string `json:"type"`
	Name        string `json:"name"`
	Notes       int    `json:"notes,omitempty"`
	NotesCapped bool   `json:"notes_capped,omitempty"`
}

// MemorySyncer is the subset of vaultsync.Syncer used by the memory API.
type MemorySyncer interface {
	SyncNow(context.Context) error
	Status() vaultsync.Status
	WithReadyClone(context.Context, func(string) error) error
}

// MemoryDeps bundles the approval queue, syncer, and vault clone path the
// /v1/memory/* endpoints need. VaultClonePath must match the ClonePath given
// to the running vaultsync.Syncer. VaultReader may be nil (no vault
// configured yet) - the /v1/vault/* endpoints (Amadeus#10) then report an
// empty list rather than erroring, same "not configured is not an error"
// convention as agentTable/orch elsewhere in this package.
type MemoryDeps struct {
	Queue          *approval.Queue
	VaultClonePath string
	VaultReader    *vaultread.Reader
	Syncer         MemorySyncer
	// Notes writes the notes (H4.4a). Its folder is VaultReader's: the clone,
	// or the live folder of -vault-read-dir, which git and the syncer do not
	// touch. Nil writes into the clone without an undo history (tests).
	Notes *notes.Store
	// NotesHistory is where the choice of the notes' folder is kept (H4.4b);
	// NotesClosed are directories that may not be chosen.
	NotesHistory string
	NotesClosed  []string
}

// vaultTaskCompletePayload is the JSON stored in a
// approval.KindVaultTaskComplete proposal's ProposedContent - built by
// handleVaultTaskComplete, consumed by handleMemoryDecide on approval.
type vaultTaskCompletePayload struct {
	Path          string `json:"path"`
	OriginalLine  string `json:"original_line"`
	CompletedLine string `json:"completed_line"`
}

// vaultTaskCompleteRequest is the POST /v1/vault/tasks/complete request body.
type vaultTaskCompleteRequest struct {
	Source string `json:"source"` // "kanban" | "daily"
	ID     string `json:"id"`
}

type vaultTaskCompleteResponse struct {
	ProposalID string `json:"proposal_id"`
	Status     string `json:"status"`
}

// roomCreateRequest is the POST /v1/rooms request body (Amadeus#21, replacing
// Amadeus#8's orchestrateRequest/internal/orchestrator entirely). Exactly one
// of WorkDir or RepoDir must be set: WorkDir reuses an existing, persistent
// worktree (continuing a paused task - see internal/worktree's doc comment);
// RepoDir has the gateway create a brand new one (fresh task). There is no
// ceo_agent_id/coder_agent_id/qa_agent_id - a room has no fixed roles.
// target_agent_id is simply whichever agent this task is for; if it wants
// help from others it calls InviteAgent itself.
//
// RoomID is an optional caller-chosen idempotency key (Amadeus#21 R5b,
// task-poller.js's own migration): unlike the old orchestrateRequest, a
// room's id is normally minted server-side, so a caller whose POST response
// is lost to a network error has no way to address whatever room might have
// been created anyway (QA-1's own "a lost response does not prove the job
// never started" guarantee - internal/worktree's doc comment, the old
// requestLoopCancel). Supplying RoomID restores that: the caller can DELETE
// it afterwards even without ever seeing this response.
type roomCreateRequest struct {
	TargetAgentID string `json:"target_agent_id"`
	// Task is required for subagent rooms. A group may be opened without it
	// while its initial participants are invited before the first post.
	Task    string `json:"task"`
	RepoDir string `json:"repo_dir"`
	WorkDir string `json:"work_dir"`
	Kind    string `json:"kind,omitempty"`
	RoomID  string `json:"room_id,omitempty"`
	// PreApproved seeds the target agent's first turn with grants up front
	// (OA-07, 2026-09-13 audit) - a night/unattended task submitted here
	// used to have nowhere for its own pre_approved list to go: this struct
	// never had the field, so it silently vanished before it ever reached
	// Dispatch, and the task paused on its very first bash/write call
	// despite having been pre-approved for exactly that. Passed through to
	// Dispatch unfiltered - this is the room's own first-turn grant list,
	// the task submitter's own direct choice, not a cross-agent carry
	// (contrast tools.carriableRoomGrants, which excludes bash: signatures
	// specifically for InviteAgent forwarding ONE agent's grants to a
	// DIFFERENT one).
	PreApproved []string        `json:"pre_approved,omitempty"`
	Attachments json.RawMessage `json:"attachments,omitempty"`
}

// roomParticipant is one entry in roomResponse.Participants.
type roomParticipant struct {
	AgentID       string     `json:"agent_id"`
	SessionID     string     `json:"session_id"`
	JoinedAt      time.Time  `json:"joined_at"`
	LeftAt        *time.Time `json:"left_at,omitempty"`
	Running       bool       `json:"running"`
	RunningTurnID string     `json:"running_turn_id,omitempty"`
	RunningSince  *time.Time `json:"running_since,omitempty"`
}

// roomResponse is POST/GET /v1/rooms{,/{id}}'s body - room.Room plus its
// participants. Unlike orchestrateResponse/Job, this is not a snapshot of
// separate in-memory bookkeeping: every field is read straight from
// room.Store, the room's own durable state, so there is nothing here that
// can drift from what a room tool call itself would see.
type roomResponse struct {
	ID              string            `json:"id"`
	Kind            string            `json:"kind"`
	Title           string            `json:"title,omitempty"`
	StartError      string            `json:"start_error,omitempty"`
	Status          string            `json:"status"`
	CloseReason     string            `json:"close_reason,omitempty"`
	WorkDir         string            `json:"work_dir"`
	MaxTurns        int               `json:"max_turns"`
	MaxCostUSD      float64           `json:"max_cost_usd"`
	TotalTurns      int               `json:"total_turns"`
	TotalCostUSD    float64           `json:"total_cost_usd"`
	CreatedAt       time.Time         `json:"created_at"`
	ClosedAt        *time.Time        `json:"closed_at,omitempty"`
	Participants    []roomParticipant `json:"participants"`
	LastMessageBy   string            `json:"last_message_by,omitempty"`
	LastMessage     string            `json:"last_message,omitempty"`
	LastMessageAt   *time.Time        `json:"last_message_at,omitempty"`
	UnknownMentions []string          `json:"unknown_mentions,omitempty"`
	DispatchFailed  []string          `json:"dispatch_failed,omitempty"`
}

// writeRoomResponse also reports the room's most recent message (R5b,
// task-poller.js's own migration off orchestrateResponse.LastOutput) - a
// room has no single "the" output the way one agent's job did, so the last
// thing anyone posted is the closest equivalent a poller can report back to
// a VPS task. lastMsg's found is false for a brand new room with no
// messages yet (target_agent_id's own first turn has not replied).
func roomToResponse(rm room.Room, participants []room.Participant, lastMsg room.Message, lastMsgFound bool) roomResponse {
	resp := roomResponse{
		ID: rm.ID, Status: rm.Status, CloseReason: rm.CloseReason, WorkDir: rm.WorkDir,
		Kind: rm.Kind, Title: rm.Title,
		MaxTurns: rm.MaxTurns, MaxCostUSD: rm.MaxCostUSD,
		TotalTurns: rm.TotalTurns, TotalCostUSD: rm.TotalCostUSD,
		CreatedAt: rm.CreatedAt, ClosedAt: rm.ClosedAt,
	}
	for _, p := range participants {
		resp.Participants = append(resp.Participants, roomParticipant{AgentID: p.AgentID, SessionID: p.SessionID, JoinedAt: p.JoinedAt, LeftAt: p.LeftAt})
	}
	if lastMsgFound {
		resp.LastMessageBy = lastMsg.AgentID
		resp.LastMessage = lastMsg.Content
		createdAt := lastMsg.CreatedAt
		resp.LastMessageAt = &createdAt
	}
	return resp
}

func writeRoomResponse(w http.ResponseWriter, status int, rm room.Room, participants []room.Participant, lastMsg room.Message, lastMsgFound bool) {
	writeJSON(w, status, roomToResponse(rm, participants, lastMsg, lastMsgFound))
}

// RoomsDeps bundles what POST/GET/DELETE /v1/rooms need beyond the shared
// Router (Amadeus#21, replacing Amadeus#8's OrchestrateDeps and
// internal/orchestrator entirely): the room store itself, the same
// dispatcher engine.Deps.RoomDispatcher uses to schedule a participant's
// next turn, the agent roster (to reject an unknown target_agent_id the same
// way InviteAgent does), the base directory new persistent worktrees are
// created under, and the resolved budget defaults (Amadeus#21 R4's
// -room-max-turns/-room-max-cost-usd - the caller resolves these the same
// way engine.BuildBridge does, so both paths agree).
//
// Unlike OrchestrateDeps, there is no in-memory job table: a room's status
// (open/hard_closed/budget_exceeded) lives in Store itself, so GET reads it
// directly and POST needs no background goroutine - creating a room and
// dispatching its first turn are both quick, synchronous writes. The actual
// (possibly hours-long) work happens through H2's existing durable queue,
// entirely decoupled from this HTTP request's lifetime - the same relationship
// POST /v1/harness/turns already has to RunWorker.
type RoomsDeps struct {
	Store             *room.Store
	Events            *sessionlog.Store
	Dispatcher        tools.RoomDispatcher
	Agents            *agents.Table
	Accounts          *accounts.Table
	ResponderSelector tools.RoomResponderSelector
	WorktreeBaseDir   string
	MaxTurns          int
	MaxCostUSD        float64
}

// ready reports whether rooms can actually be created/dispatched - nil-safe,
// the same "not configured yet" convention HarnessDeps.ready() uses. A room
// fundamentally needs H2's queue to dispatch into, so this is false whenever
// the gateway started with no harness (-harness-dir empty).
func (rd *RoomsDeps) ready() bool {
	return rd != nil && rd.Store != nil && rd.Dispatcher != nil
}

// SkillsDeps bundles what /v1/skills needs (Amadeus#13): the live skill
// table (synced from dashboard-backend, same relationship agentTable has -
// see internal/skills.Bootstrap) plus the base directory Materialize/
// Cleanup write a skill's real content under (e.g. "~/.amadeus/skills").
// May be nil - GET /v1/skills then returns an empty array and writes 500,
// same "not configured yet" convention as a nil agentTable.
type SkillsDeps struct {
	Table   *skills.Table
	BaseDir string
}

// NewHandler wires the gateway's HTTP surface: routing, vault repo config,
// the memory approval queue, the agent roster/heartbeat listing, and the
// room endpoints (Amadeus#21). agentTable may be nil (no agents.yaml
// configured) - GET /v1/agents then returns an empty array rather than
// erroring, since it's a read-only listing endpoint. rooms is required
// (unlike agentTable, POST/GET/DELETE /v1/rooms have no meaningful
// "disabled" state - every real caller needs a room.Store). The old
// /v1/orchestrate* routes still exist, answering 410 Gone unconditionally -
// see handleOrchestrateGone. bearerToken, when non-empty, is required on
// every request as "Authorization: Bearer <bearerToken>" - an empty
// bearerToken disables auth (local dev only; see cmd/gateway's flag
// description).
func NewHandler(r *router.Router, vaultCfg *vaultconfig.Store, bearerToken string, mem *MemoryDeps, agentTable *agents.Table, rooms *RoomsDeps, skillsDeps *SkillsDeps, accountTable *accounts.Table, accountAuth *AccountAuthDeps, harnessDeps *HarnessDeps, opts ...HandlerOption) http.Handler {
	config := handlerConfig{}
	for _, opt := range opts {
		opt(&config)
	}
	if config.turns == nil {
		config.turns = turnregistry.New()
	}
	chatInputs := newChatTurnInputs()
	if harnessDeps != nil && harnessDeps.Engine != nil {
		harnessDeps.Engine.AllowedWorkdirRoots = append([]string(nil), config.allowedWorkdirRoots...)
		harnessDeps.chats = config.chatSessions
		// The attachment store is out of every file tool's reach, but for a
		// turn's own attachments (H3.6a).
		if config.attachments != nil {
			harnessDeps.Engine.AttachmentsRoot = config.attachments.Dir()
			harnessDeps.attachments = config.attachments
			// The copies a native main chat's model reads its large
			// attachments from (H3.6e) live beside the chat records, out of
			// the attachment store (which may sit in a chat's folder) and out
			// of the records' directory (protected whole, below), and are
			// protected the way the store is. Without them a large text or a
			// PDF is refused on such a turn.
			// The views root shares no directory with another store
			// (readViewsRootConflict): one that is, lies in or holds the
			// attachment store, the media store, the checkpoints or the chat
			// records is not set up, the gateway goes on without views.
			if config.chatSessions != nil {
				views := filepath.Join(filepath.Dir(config.chatSessions.dir), nativeReadViewsDir)
				stores := []readViewsStore{{"ek deposu", config.attachments.Dir()}, {"sohbet kayıtları", config.chatSessions.dir}}
				if harnessDeps.Engine.Checkpoints != nil {
					stores = append(stores, readViewsStore{"checkpoint", harnessDeps.Engine.Checkpoints.Dir()})
				}
				if media, ok := harnessDeps.Engine.Media.(interface{ Dir() string }); ok {
					stores = append(stores, readViewsStore{"medya deposu", media.Dir()})
				}
				if name, clash := readViewsRootConflict(views, stores); clash {
					log.Printf("chat: büyük ek kopyaları kurulmadı: kopya kökü %s ile aynı dizinde ya da iç içe; büyük metin ve PDF ekleri reddedilecek", name)
				} else if err := config.attachments.useReadViews(views); err != nil {
					log.Printf("chat: büyük ek kopyaları için dizin kurulamadı: %v", err)
				} else {
					harnessDeps.Engine.AttachmentReadViewsRoot = config.attachments.readViewsDir()
				}
			}
		}
		// The chat records' directory (its records, which list a native
		// chat's read attachments, and the native conversations) is out of
		// every file tool's reach; the scratch folders in it are chats'
		// workdirs (engine.Deps.ChatRecordsRoot).
		if config.chatSessions != nil {
			harnessDeps.Engine.ChatRecordsRoot = config.chatSessions.dir
			harnessDeps.Engine.ChatScratchRoot = config.chatSessions.workspace
		}
	}
	if rooms != nil && rooms.Accounts == nil {
		rooms.Accounts = accountTable
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/system/resources", func(w http.ResponseWriter, req *http.Request) { handleSystemResources(w, req, config.resources) })
	mux.HandleFunc("/v1/system/resources/{pid}/stop", func(w http.ResponseWriter, req *http.Request) { handleSystemResourceStop(w, req, config.resources) })
	mux.HandleFunc("/v1/route", func(w http.ResponseWriter, req *http.Request) {
		handleRoute(w, req, r)
	})
	chatStarter := &chatTurnStarter{router: r, deps: chatStreamDeps{turns: config.turns, inputs: chatInputs, harness: harnessDeps, sessions: config.chatSessions, agents: agentTable,
		resolveSkill: chatSkillLookup(skillsDeps), attachments: config.attachments,
		roots: config.allowedWorkdirRoots, rooms: rooms, planDir: planDirOf(accountAuth), journal: config.chatJournal,
		cooldowns: routerCooldowns(r)}}
	// The gateway's own resume after a usage limit (VPS-1b): only with the
	// -chat-auto-resume switch on. Its hooks are set before the starter is
	// handed out and its clock starts after, so an intent due now fires on a
	// starter that is whole.
	var resume *chatResume
	if config.chatAutoResume != nil {
		resume = newChatResume(config.chatAutoResume, chatStarter, log.Printf)
		chatStarter.deps.turnStarted = resume.turnStarted
		chatStarter.deps.turnFinished = resume.turnFinished
	}
	// The goal loop (H7.1b): built with a harness whatever the -goal-continue
	// switch says (turns are counted toward goals either way); on, it also
	// carries the active goals on. Set before the starter is handed out.
	if harnessDeps != nil {
		loop := newChatGoalLoop(chatStarter, config.goalContinue, log.Printf)
		loop.bridgeOn = !config.goalBridgeOff
		chatStarter.deps.goalLoop = loop
		harnessDeps.goalLoop = loop
		stops := newChatStopHooks(chatStarter, log.Printf)
		chatStarter.deps.stopHooks = stops
		harnessDeps.stopHooks = stops
		chatInputs.stopHooks = stops
	}
	if config.chatStarterReady != nil {
		config.chatStarterReady(chatStarter)
	}
	if resume != nil {
		if err := resume.start(); err != nil {
			log.Printf("gateway: chat auto-resume could not start (%s); running without it", chatresume.ErrorClass(err))
			_ = config.chatAutoResume.Close()
			chatStarter.deps.turnStarted, chatStarter.deps.turnFinished = nil, nil
			resume = nil
		} else {
			resume.register(mux)
			config.chatResumeOn = true
		}
	}
	// ScheduleWakeup (H7.2c): only with the -chat-wakeup switch on, whatever
	// the limit resume's says. Its hooks are chained after the resume's (set
	// above, and undone above when that failed to start), and its clock
	// starts after the starter is whole, so a wakeup due now fires on it.
	var wake *chatWakeup
	if config.chatWakeup != nil {
		if harnessDeps == nil {
			log.Printf("gateway: chat wakeup needs the harness; running without it")
			_ = config.chatWakeup.Close()
		} else {
			wake = newChatWakeup(config.chatWakeup, chatStarter, config.chatWakeupLocal, config.chatWakeupZone, log.Printf)
			harnessDeps.wakeup = wake
			prevStarted, prevFinished := chatStarter.deps.turnStarted, chatStarter.deps.turnFinished
			chatStarter.deps.turnStarted = func(info chatTurnStartedInfo) {
				if prevStarted != nil {
					prevStarted(info)
				}
				wake.turnStarted(info)
			}
			chatStarter.deps.turnFinished = prevFinished
			chatStarter.deps.wakeupEnd = wake.turnEnded
			if err := wake.start(); err != nil {
				log.Printf("gateway: chat wakeup could not start (%s); running without it", chatresume.ErrorClass(err))
				_ = config.chatWakeup.Close()
				harnessDeps.wakeup = nil
				chatStarter.deps.turnStarted, chatStarter.deps.wakeupEnd = prevStarted, nil
				wake = nil
			} else {
				config.chatWakeupOn = true
			}
		}
	}
	// A sub-agent's result wakes the main chat (H6.1d): on whenever the harness
	// is, unless the gateway was started with AMADEUS_SUBAGENT_WAKE=0. Its hooks
	// chain after the ones above.
	var subWake *chatSubagentWake
	if config.subagentWake && harnessDeps != nil {
		subWake = newChatSubagentWake(chatStarter, log.Printf)
		harnessDeps.subagentWake = subWake
		if wake != nil {
			wake.shared.Store(subWake)
		}
		prevStarted, prevFinished := chatStarter.deps.turnStarted, chatStarter.deps.turnFinished
		chatStarter.deps.turnStarted = func(info chatTurnStartedInfo) {
			if prevStarted != nil {
				prevStarted(info)
			}
			subWake.turnStarted(info)
		}
		chatStarter.deps.turnFinished = func(o chatTurnOutcome) {
			if prevFinished != nil {
				prevFinished(o)
			}
			subWake.turnFinished(o)
		}
		subWake.start()
		config.chatWakeupOn = true
	}
	// The memory review (H4.2a): on unless the gateway was started with
	// -memory-review=false or AMADEUS_MEMORY_REVIEW=0 (main.go passes the
	// directory only when it is on). Its hooks chain after the ones above,
	// only memory work on the turn's path.
	if review := newChatMemoryReview(config.memoryReviewDir, r, accountTable, harnessDeps, config); review != nil {
		harnessDeps.memoryReview = review
		prevStarted, prevFinished := chatStarter.deps.turnStarted, chatStarter.deps.turnFinished
		chatStarter.deps.turnStarted = func(info chatTurnStartedInfo) {
			if prevStarted != nil {
				prevStarted(info)
			}
			review.turnStarted(info)
		}
		chatStarter.deps.turnFinished = func(o chatTurnOutcome) {
			if prevFinished != nil {
				prevFinished(o)
			}
			review.turnFinished(o)
		}
		review.svc.Start()
		config.memoryReviewOn = true
		mux.HandleFunc("/v1/harness/memory-review", func(w http.ResponseWriter, req *http.Request) {
			handleMemoryReview(w, req, review)
		})
		mux.HandleFunc("/v1/harness/memory-review/changes/{id}/undo", func(w http.ResponseWriter, req *http.Request) {
			handleMemoryReviewUndo(w, req, review)
		})
		mux.HandleFunc("/v1/harness/memory-review/suggestions/{id}/{answer}", func(w http.ResponseWriter, req *http.Request) {
			handleMemoryReviewSuggestion(w, req, review)
		})
	}
	if wake != nil || subWake != nil {
		mux.HandleFunc("/v1/chat/wakeup", func(w http.ResponseWriter, req *http.Request) {
			serveChatWakeup(w, req, config.chatSessions, wake, subWake)
		})
	}
	if live := browserLive(harnessDeps); live != nil {
		config.browserOn = true
		mux.HandleFunc("/v1/chat/browser", func(w http.ResponseWriter, req *http.Request) {
			serveChatBrowser(w, req, config.chatSessions, live)
		})
		mux.HandleFunc("/v1/browser/logins", func(w http.ResponseWriter, req *http.Request) {
			serveBrowserLogins(w, req, harnessDeps.Engine.Browser.Service)
		})
		mux.HandleFunc("/v1/browser/rules", func(w http.ResponseWriter, req *http.Request) {
			serveBrowserRules(w, req, harnessDeps.Engine.Browser.Service)
		})
	}
	if harnessDeps != nil && harnessDeps.Engine != nil && harnessDeps.Engine.Computer != nil {
		config.computerOn = true
		mux.HandleFunc("/v1/computer/rules", func(w http.ResponseWriter, req *http.Request) {
			serveComputerRules(w, req, harnessDeps.Engine.Computer.Service, computer.CheckDriver)
		})
		mux.HandleFunc("/v1/chat/computer", func(w http.ResponseWriter, req *http.Request) {
			serveChatComputer(w, req, config.chatSessions, harnessDeps.Engine.Computer.Service)
		})
		mux.HandleFunc("/v1/computer/apps", func(w http.ResponseWriter, req *http.Request) {
			serveComputerApps(w, req, harnessDeps.Engine.Computer.Service)
		})
	}
	mux.HandleFunc("/v1/chat/stream", func(w http.ResponseWriter, req *http.Request) {
		serveChatStream(w, req, chatStarter)
	})
	registerChatJournalRoutes(mux, config.chatJournal)
	mux.HandleFunc("/v1/chat/turns", func(w http.ResponseWriter, req *http.Request) {
		handleChatTurns(w, req, config.turns, harnessBroker(harnessDeps))
	})
	mux.HandleFunc("/v1/chat/turns/", func(w http.ResponseWriter, req *http.Request) { handleChatTurn(w, req, config.turns, chatInputs) })
	mux.HandleFunc("/v1/chat/attachment-capabilities", func(w http.ResponseWriter, req *http.Request) {
		handleChatAttachmentCapabilities(w, req, agentTable, accountTable, r, harnessEngine(harnessDeps))
	})
	mux.HandleFunc("/v1/attachments", func(w http.ResponseWriter, req *http.Request) {
		if config.attachments == nil {
			writeError(w, http.StatusServiceUnavailable, "attachment storage is not configured")
			return
		}
		config.attachments.handleCollection(w, req)
	})
	mux.HandleFunc("/v1/attachments/release", func(w http.ResponseWriter, req *http.Request) {
		if config.attachments == nil {
			writeError(w, http.StatusServiceUnavailable, "attachment storage is not configured")
			return
		}
		config.attachments.handleRelease(w, req)
	})
	mux.HandleFunc("/v1/attachments/{id}", func(w http.ResponseWriter, req *http.Request) {
		if config.attachments == nil {
			writeError(w, http.StatusServiceUnavailable, "attachment storage is not configured")
			return
		}
		config.attachments.handleItem(w, req)
	})
	mux.HandleFunc("/v1/chat/approval-mode", func(w http.ResponseWriter, req *http.Request) {
		handleChatApprovalMode(w, req, harnessDeps, config.chatSessions)
	})
	// H5.1f: a chat's plan mode past its turns, and the permission preset
	// (approval mode + plan mode) that takes the mode picker's place.
	mux.HandleFunc("/v1/chat/plan-mode", func(w http.ResponseWriter, req *http.Request) {
		handleChatPlanMode(w, req, harnessDeps, config.chatSessions)
	})
	// H7.1a: a chat's long-running goal - read, pause/resume/clear, budget.
	// No endpoint opens one: the model proposes, the person approves.
	mux.HandleFunc("/v1/chat/goal", func(w http.ResponseWriter, req *http.Request) {
		handleChatGoal(w, req, harnessDeps, config.chatSessions)
	})
	mux.HandleFunc("/v1/chat/goal/budget", func(w http.ResponseWriter, req *http.Request) {
		handleChatGoalBudget(w, req, harnessDeps)
	})
	// H2.9f: a chat's task list (the Task tools' board), read only.
	mux.HandleFunc("/v1/chat/tasks", func(w http.ResponseWriter, req *http.Request) {
		handleChatTasks(w, req, harnessDeps, config.chatSessions)
	})
	mux.HandleFunc("/v1/chat/permission-presets", handleChatPermissionPresets)
	mux.HandleFunc("/v1/chat/permission-preset", func(w http.ResponseWriter, req *http.Request) {
		handleChatPermissionPreset(w, req, harnessDeps, config.chatSessions)
	})
	mux.HandleFunc("/v1/chat/subagents", func(w http.ResponseWriter, req *http.Request) {
		handleChatSubagents(w, req, config.chatSessions, harnessDeps, rooms)
	})
	mux.HandleFunc("/v1/chat/subagents/ack", func(w http.ResponseWriter, req *http.Request) {
		handleChatSubagentsAck(w, req, config.chatSessions, rooms)
	})
	mux.HandleFunc("/v1/config/vault", func(w http.ResponseWriter, req *http.Request) {
		handleVaultConfigCollection(w, req, vaultCfg, mem, config.vaultRepoValidator)
	})
	mux.HandleFunc("/v1/profile", func(w http.ResponseWriter, req *http.Request) {
		handleUserProfile(w, req, config.userProfile)
	})
	mux.HandleFunc("/v1/accounts", func(w http.ResponseWriter, req *http.Request) {
		handleAccountsCollection(w, req, r, accountTable, config.secretsDir)
	})
	modelCatalog := config.modelCatalog
	if modelCatalog == nil {
		configBaseDir := accounts.DefaultConfigBaseDir
		if accountAuth != nil {
			configBaseDir = accountAuth.ConfigBaseDir
		}
		modelCatalog = modelcatalog.New(modelcatalog.Dependencies{
			ResolveConfigDir: func(account accounts.Account) (accounts.ConfigDir, error) {
				return accounts.ResolveConfigDir(configBaseDir, account)
			},
			SecretsDir: config.secretsDir,
		})
	}
	selector := config.sourceSummarySelector
	if selector == nil {
		selector = &sourcesummary.Selector{Accounts: accountTable, Catalog: modelCatalog}
		if config.userProfile != nil {
			selector.Store = config.userProfile
		}
	}
	mux.HandleFunc("/v1/sources/summary-model", func(w http.ResponseWriter, req *http.Request) {
		handleSourceSummaryModel(w, req, selector)
	})
	mux.HandleFunc("/v1/task-models/compaction", func(w http.ResponseWriter, req *http.Request) {
		handleCompactionModel(w, req, harnessEngine(harnessDeps))
	})
	embeddingService := config.sourceEmbeddingService
	if embeddingService == nil {
		embeddingSelector := &sourceembedding.Selector{Accounts: accountTable, Catalog: modelCatalog}
		if config.userProfile != nil {
			embeddingSelector.Store = config.userProfile
		}
		embeddingService = sourceembedding.New(nil, embeddingSelector, sourceembedding.NewOllamaClient(nil))
	}
	mux.HandleFunc("/v1/sources/embedding-model", func(w http.ResponseWriter, req *http.Request) {
		handleSourceEmbeddingModel(w, req, embeddingService)
	})
	mux.HandleFunc("/v1/sources/embedding-models", func(w http.ResponseWriter, req *http.Request) {
		handleSourceEmbeddingModels(w, req, embeddingService.Selector())
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, req *http.Request) {
		handleModels(w, req, accountTable, modelCatalog)
	})
	mux.HandleFunc("/v1/cli-updates", func(w http.ResponseWriter, req *http.Request) {
		handleCLIUpdates(w, req, config.cliUpdater)
	})
	if config.sandboxSettings != nil {
		mux.HandleFunc("/v1/harness/sandbox", func(w http.ResponseWriter, req *http.Request) {
			handleSandboxSetting(w, req, config.sandboxSettings)
		})
	}
	if config.hooksFile != "" {
		mux.HandleFunc("/v1/harness/hooks", func(w http.ResponseWriter, req *http.Request) {
			handleHooksList(w, req, config.hooksFile)
		})
	}
	if config.claudeImport != nil {
		newClaudeSessionsAPI(config, accountTable, accountAuth, r, agentTable).register(mux)
	}
	mux.HandleFunc("/v1/cli-updates/install", func(w http.ResponseWriter, req *http.Request) {
		handleCLIUpdatesInstall(w, req, config.cliUpdater)
	})
	mux.HandleFunc("/v1/cli-updates/check", func(w http.ResponseWriter, req *http.Request) {
		handleCLIUpdatesCheck(w, req, config.cliUpdater)
	})
	mux.HandleFunc("/v1/providers", func(w http.ResponseWriter, req *http.Request) {
		handleProviders(w, req)
	})
	usage := config.providerUsage
	if usage == nil {
		baseDir := accounts.DefaultConfigBaseDir
		if accountAuth != nil {
			baseDir = accountAuth.ConfigBaseDir
		}
		usage = providerusage.New(providerusage.Dependencies{ConfigBaseDir: baseDir})
	}
	mux.HandleFunc("/v1/accounts/usage", func(w http.ResponseWriter, req *http.Request) {
		handleAccountsUsage(w, req, r, accountTable, usage)
	})
	mux.HandleFunc("/v1/accounts/login", func(w http.ResponseWriter, req *http.Request) {
		handleAccountLoginStart(w, req, accountAuth)
	})
	mux.HandleFunc("/v1/accounts/login/{session_id}", func(w http.ResponseWriter, req *http.Request) {
		handleAccountLoginStatus(w, req, accountAuth)
	})
	mux.HandleFunc("/v1/accounts/login/{session_id}/code", func(w http.ResponseWriter, req *http.Request) {
		handleAccountLoginCode(w, req, accountAuth)
	})
	mux.HandleFunc("/v1/accounts/login/{session_id}/cancel", func(w http.ResponseWriter, req *http.Request) {
		handleAccountLoginCancel(w, req, accountAuth)
	})
	mux.HandleFunc("/v1/accounts/{id}", func(w http.ResponseWriter, req *http.Request) {
		handleAccountItem(w, req, accountTable, config.secretsDir)
	})
	mux.HandleFunc("/v1/receipts/today", func(w http.ResponseWriter, req *http.Request) {
		handleReceiptsToday(w, req, r)
	})
	mux.HandleFunc("/v1/receipts/today/attempts", func(w http.ResponseWriter, req *http.Request) {
		handleReceiptsTodayAttempts(w, req, r)
	})
	mux.HandleFunc("/v1/vault/sync-status", func(w http.ResponseWriter, req *http.Request) {
		handleVaultSyncStatus(w, req, mem)
	})
	mux.HandleFunc("/v1/vault/scopes", func(w http.ResponseWriter, req *http.Request) {
		handleVaultScopes(w, req, mem, harnessDeps)
	})
	vaultSearch := config.vaultSearch
	if vaultSearch == nil {
		// No embedding wired: the endpoint still answers, with keyword matching.
		vaultSearch = vaultsearch.New(nil, nil, "")
	}
	vaultSearch.SetReaderSource(func() *vaultread.Reader { return configuredVaultReader(mem, harnessDeps) })
	mux.HandleFunc("/v1/vault/search", func(w http.ResponseWriter, req *http.Request) {
		handleVaultSearch(w, req, vaultSearch)
	})
	mux.HandleFunc("/v1/vault/search/status", func(w http.ResponseWriter, req *http.Request) {
		handleVaultSearchStatus(w, req, vaultSearch)
	})
	mux.HandleFunc("/v1/vault/browse", func(w http.ResponseWriter, req *http.Request) {
		handleVaultBrowse(w, req, mem, harnessDeps)
	})
	mux.HandleFunc("/v1/vault/resolve", func(w http.ResponseWriter, req *http.Request) {
		handleVaultResolve(w, req, mem, harnessDeps)
	})
	mux.HandleFunc("/v1/vault/sync", func(w http.ResponseWriter, req *http.Request) {
		handleVaultSyncNow(w, req, vaultCfg, mem)
	})
	mountNotes(mux, mem)
	if harnessDeps != nil && harnessDeps.Engine != nil && harnessDeps.Engine.Memory != nil {
		mountMemoryView(mux, harnessDeps.Engine.Memory, agentTable)
	}
	mux.HandleFunc("/v1/memory/pending", func(w http.ResponseWriter, req *http.Request) {
		handleMemoryPending(w, req, mem)
	})
	mux.HandleFunc("/v1/memory/approve", func(w http.ResponseWriter, req *http.Request) {
		handleMemoryDecide(w, req, mem, true)
	})
	mux.HandleFunc("/v1/memory/reject", func(w http.ResponseWriter, req *http.Request) {
		handleMemoryDecide(w, req, mem, false)
	})
	mux.HandleFunc("/v1/agents", func(w http.ResponseWriter, req *http.Request) {
		handleAgentsCollection(w, req, agentTable, r)
	})
	mux.HandleFunc("/v1/agents/{id}", func(w http.ResponseWriter, req *http.Request) {
		handleAgentItem(w, req, agentTable)
	})
	mux.HandleFunc("/v1/task-verification-profiles", func(w http.ResponseWriter, req *http.Request) {
		handleTaskVerificationProfiles(w, req, config.verificationProfiles)
	})
	mux.HandleFunc("/v1/task-verification-worktrees/{task_id}", func(w http.ResponseWriter, req *http.Request) {
		handleTaskVerificationWorktreeCleanup(w, req, config.verificationWorktreeCleanup)
	})
	mux.HandleFunc("/v1/skills", func(w http.ResponseWriter, req *http.Request) {
		handleSkillsCollection(w, req, skillsDeps)
	})
	// Registered before "/v1/skills/{id}" for readability - a literal path
	// always wins over the wildcard in the same position in Go 1.22+'s
	// ServeMux regardless of registration order (same convention as
	// "github/detect" before ":id" in the dashboard-backend controller).
	// This does mean the id "test-connection" is reserved: PUT/DELETE
	// /v1/skills/test-connection can never reach handleSkillItem, only this
	// handler (POST-only) - see TestSkillTestConnectionLiteralRouteShadows
	// TheIDWildcard.
	mux.HandleFunc("/v1/skills/test-connection", func(w http.ResponseWriter, req *http.Request) {
		handleSkillTestConnection(w, req, skillsDeps)
	})
	mux.HandleFunc("/v1/skills/observe", handleSkillObserve)
	mux.HandleFunc("/v1/skills/{id}", func(w http.ResponseWriter, req *http.Request) {
		handleSkillItem(w, req, skillsDeps)
	})
	mux.HandleFunc("/v1/vault/kanban", func(w http.ResponseWriter, req *http.Request) {
		handleVaultKanban(w, req, mem)
	})
	mux.HandleFunc("/v1/vault/daily-tasks", func(w http.ResponseWriter, req *http.Request) {
		handleVaultDailyTasks(w, req, mem)
	})
	mux.HandleFunc("/v1/vault/tasks/complete", func(w http.ResponseWriter, req *http.Request) {
		handleVaultTaskComplete(w, req, mem)
	})
	// Amadeus#21: internal/orchestrator is gone, these two always answer 410 -
	// a caller still pointed at the old contract gets a clear "removed", not
	// a generic 404 that looks like a typo'd URL.
	mux.HandleFunc("/v1/orchestrate", handleOrchestrateGone)
	mux.HandleFunc("/v1/orchestrate/{session_id}", handleOrchestrateGone)
	mux.HandleFunc("/v1/rooms", func(w http.ResponseWriter, req *http.Request) {
		switch req.Method {
		case http.MethodPost:
			handleRoomCreate(w, req, rooms, config.allowedWorkdirRoots)
		case http.MethodGet:
			handleRoomList(w, req, rooms)
		default:
			writeError(w, http.StatusMethodNotAllowed, "only GET and POST are supported")
		}
	})
	mux.HandleFunc("/v1/rooms/{room_id}", func(w http.ResponseWriter, req *http.Request) {
		switch req.Method {
		case http.MethodGet:
			handleRoomStatus(w, req, rooms)
		case http.MethodDelete:
			handleRoomDelete(w, req, rooms, config.attachments, harnessDeps)
		default:
			writeError(w, http.StatusMethodNotAllowed, "only GET and DELETE are supported")
		}
	})
	mux.HandleFunc("/v1/rooms/{room_id}/close", func(w http.ResponseWriter, req *http.Request) {
		switch req.Method {
		case http.MethodPost:
			handleRoomClose(w, req, rooms, harnessDeps)
		default:
			writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		}
	})
	mux.HandleFunc("/v1/rooms/{room_id}/agents/{agent_id}/interrupt", func(w http.ResponseWriter, req *http.Request) {
		handleAgentInterrupt(w, req, rooms, harnessDeps)
	})
	mux.HandleFunc("/v1/rooms/{room_id}/messages", func(w http.ResponseWriter, req *http.Request) {
		switch req.Method {
		case http.MethodGet:
			handleRoomMessages(w, req, rooms)
		case http.MethodPost:
			handleRoomPostMessage(w, req, rooms)
		default:
			writeError(w, http.StatusMethodNotAllowed, "only GET and POST are supported")
		}
	})
	mux.HandleFunc("/v1/rooms/{room_id}/participants", func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
			return
		}
		handleRoomParticipantInvite(w, req, rooms)
	})
	mux.HandleFunc("/v1/harness/stream", func(w http.ResponseWriter, req *http.Request) {
		handleHarnessStream(w, req, harnessDeps, config.allowedWorkdirRoots)
	})
	mux.HandleFunc("/v1/harness/turns", func(w http.ResponseWriter, req *http.Request) {
		handleHarnessTurn(w, req, harnessDeps, config.allowedWorkdirRoots)
	})
	mux.HandleFunc("/v1/harness/turns/{turn_id}/interrupt", func(w http.ResponseWriter, req *http.Request) {
		handleHarnessInterrupt(w, req, harnessDeps)
	})
	mux.HandleFunc("/v1/harness/sessions/{session_id}/queue/{command_id}", func(w http.ResponseWriter, req *http.Request) {
		handleHarnessQueueCancel(w, req, harnessDeps)
	})
	mux.HandleFunc("/v1/harness/turns/{turn_id}/steer", func(w http.ResponseWriter, req *http.Request) {
		handleHarnessSteer(w, req, harnessDeps, config.allowedWorkdirRoots)
	})
	mux.HandleFunc("/v1/harness/sessions", func(w http.ResponseWriter, req *http.Request) {
		handleHarnessSessions(w, req, harnessDeps)
	})
	mux.HandleFunc("/v1/harness/sessions/{session_id}/fork", func(w http.ResponseWriter, req *http.Request) {
		handleHarnessFork(w, req, harnessDeps)
	})
	mux.HandleFunc("/v1/harness/sessions/{session_id}/checkpoints", func(w http.ResponseWriter, req *http.Request) {
		handleHarnessCheckpoints(w, req, harnessDeps)
	})
	mux.HandleFunc("/v1/harness/sessions/{session_id}/checkpoints/{turn_id}/restore", func(w http.ResponseWriter, req *http.Request) {
		handleHarnessCheckpointRestore(w, req, harnessDeps, config.chatSessions, config.allowedWorkdirRoots)
	})
	mux.HandleFunc("/v1/harness/events", func(w http.ResponseWriter, req *http.Request) {
		handleHarnessEvents(w, req, harnessDeps)
	})
	mux.HandleFunc("/v1/harness/approvals/{approval_id}", func(w http.ResponseWriter, req *http.Request) {
		handleHarnessApproval(w, req, harnessDeps)
	})
	mux.HandleFunc("/v1/harness/approvals/{approval_id}/answer", func(w http.ResponseWriter, req *http.Request) {
		handleHarnessQuestionAnswer(w, req, harnessDeps)
	})
	mux.HandleFunc("/v1/harness/allowlist", func(w http.ResponseWriter, req *http.Request) {
		handleHarnessAllowlist(w, req, harnessDeps, config.chatSessions)
	})
	mux.HandleFunc("/v1/mcp", func(w http.ResponseWriter, req *http.Request) {
		handleMCP(w, req, harnessDeps, config.allowedWorkdirRoots)
	})
	mux.HandleFunc("/v1/worktree-diff", func(w http.ResponseWriter, req *http.Request) {
		handleWorktreeDiff(w, req, config.allowedWorkdirRoots)
	})
	mux.HandleFunc("/v1/worktree-push", func(w http.ResponseWriter, req *http.Request) {
		handleWorktreePush(w, req, config.allowedWorkdirRoots)
	})
	mux.HandleFunc("/v1/project-git-status", func(w http.ResponseWriter, req *http.Request) {
		handleProjectGitStatus(w, req, config.allowedWorkdirRoots)
	})
	mux.HandleFunc("/v1/project-checkout", func(w http.ResponseWriter, req *http.Request) {
		handleProjectCheckout(w, req, config.allowedWorkdirRoots)
	})
	mux.HandleFunc("/v1/project-commit", func(w http.ResponseWriter, req *http.Request) {
		handleProjectCommit(w, req, config.allowedWorkdirRoots)
	})
	caps := gatewayCapabilities(config, mem, agentTable != nil, rooms, skillsDeps, harnessDeps)
	return withCORS(withMeta(withAuth(mux, bearerToken), caps, config.gatewayVersion, config.storageBlocked), config.allowedOrigins)
}

type handlerConfig struct {
	secretsDir                  string
	resources                   *systemresources.Service
	providerUsage               *providerusage.Service
	turns                       *turnregistry.Registry
	chatJournal                 *ChatJournal
	chatSessions                *ChatStreamSessions
	attachments                 *AttachmentStore
	userProfile                 *agents.UserProfileStore
	modelCatalog                *modelcatalog.Catalog
	cliUpdater                  CLIUpdater
	sandboxSettings             SandboxSettings
	hooksFile                   string
	sourceSummarySelector       *sourcesummary.Selector
	sourceEmbeddingService      *sourceembedding.Service
	vaultSearch                 *vaultsearch.Service
	gatewayVersion              string
	storageBlocked              func() bool
	allowedOrigins              []string
	allowedWorkdirRoots         []string
	verificationProfiles        []taskrunner.VerificationPolicy
	verificationWorktreeCleanup func(context.Context, int64) error
	vaultRepoValidator          func(context.Context, string, string) error
	// claudeImport is the -claude-import switch's sessions lister (H8.5a,
	// claude_sessions.go); nil, the default, is off: no routes, no capability.
	claudeImport *claudesessions.Lister
	// chatAutoResume is the -chat-auto-resume switch's store and clock
	// (internal/chatresume), opened and not started; nil, the default, is
	// off. NewHandler wires it to the chat turns and starts it (chat_resume.go).
	chatAutoResume *chatresume.Scheduler
	// chatResumeOn: the resume is wired and its clock runs (the routes and the
	// chat.resume capability).
	chatResumeOn bool
	// chatWakeup is the -chat-wakeup switch's store and clock, opened and not
	// started (chat_wakeup.go); nil, the default, is off. chatWakeupLocal:
	// the gateway runs on the person's Mac; chatWakeupZone is its zone (nil:
	// UTC, and the notices say so). chatWakeupOn: it is wired and runs.
	chatWakeup      *chatresume.Scheduler
	chatWakeupLocal bool
	chatWakeupZone  *time.Location
	chatWakeupOn    bool
	// browserOn: the chats have a browser the owner may watch (H9.1c).
	browserOn bool
	// computerOn: this Mac's apps may be opened to bots (H9.1g).
	computerOn bool
	// memoryReviewDir is the memory review's directory (H4.2a, empty: off);
	// memoryReviewOn: it is wired and running.
	memoryReviewDir string
	memoryReviewOn  bool
	// subagentWake: a sub-agent's result wakes its main chat (H6.1d); the
	// gateway turns it on unless AMADEUS_SUBAGENT_WAKE=0.
	subagentWake bool
	// chatStarterReady is given the handler's chat turn starter once it is
	// built (tests; VPS-1b's resume firing).
	chatStarterReady func(*chatTurnStarter)
	// goalContinue is the -goal-continue switch (H7.1b): the gateway carries
	// the chats' active goals on. Off unless set (the gateway's flag is on by
	// default).
	goalContinue bool
	// goalBridgeOff is the -goal-bridge-continue switch turned off (H7.1d-2):
	// a Claude bridge chat's goal is counted, never carried on. On unless set
	// (the gateway's flag is on by default too); -goal-continue off carries
	// nothing on either way.
	goalBridgeOff bool
}

// WithGoalContinue carries the -goal-continue switch (H7.1b).
func WithGoalContinue(on bool) HandlerOption {
	return func(config *handlerConfig) { config.goalContinue = on }
}

// WithGoalBridgeContinue carries the -goal-bridge-continue switch (H7.1d-2).
func WithGoalBridgeContinue(on bool) HandlerOption {
	return func(config *handlerConfig) { config.goalBridgeOff = !on }
}

// WithChatWakeup carries the -chat-wakeup switch: ScheduleWakeup's scheduler
// when it is on (opened, not started: NewHandler wires its callbacks and starts
// it), nil (the default) when it is off. local says a wakeup is lost while this
// gateway is closed (a Mac) and zone is the zone the person's times are shown
// in (nil: UTC).
func WithChatWakeup(s *chatresume.Scheduler, local bool, zone *time.Location) HandlerOption {
	return func(config *handlerConfig) {
		config.chatWakeup, config.chatWakeupLocal, config.chatWakeupZone = s, local, zone
	}
}

// WithSubagentWake carries the sub-agent result wake (H6.1d, chat_subagent_wake.go).
func WithSubagentWake(on bool) HandlerOption {
	return func(config *handlerConfig) { config.subagentWake = on }
}

// WithChatAutoResume carries the -chat-auto-resume switch: the resume intents'
// scheduler when it is on (opened, not started: NewHandler wires its fire
// callback and starts it), nil (the default) when it is off.
func WithChatAutoResume(s *chatresume.Scheduler) HandlerOption {
	return func(config *handlerConfig) { config.chatAutoResume = s }
}

func WithTurnRegistry(registry *turnregistry.Registry) HandlerOption {
	return func(config *handlerConfig) { config.turns = registry }
}

func WithTaskVerificationProfiles(policies []taskrunner.VerificationPolicy) HandlerOption {
	return func(config *handlerConfig) {
		config.verificationProfiles = append([]taskrunner.VerificationPolicy(nil), policies...)
	}
}

func WithTaskVerificationWorktreeCleanup(cleanup func(context.Context, int64) error) HandlerOption {
	return func(config *handlerConfig) {
		config.verificationWorktreeCleanup = cleanup
	}
}

func handleTaskVerificationProfiles(w http.ResponseWriter, req *http.Request, policies []taskrunner.VerificationPolicy) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	type profileView struct {
		ID           string   `json:"id"`
		AgentID      string   `json:"agent_id"`
		ChangedFiles []string `json:"changed_files"`
	}
	out := make([]profileView, 0, len(policies))
	for _, policy := range policies {
		out = append(out, profileView{ID: policy.ID, AgentID: policy.AgentID, ChangedFiles: append([]string(nil), policy.ChangedFiles...)})
	}
	writeJSON(w, http.StatusOK, out)
}

func handleTaskVerificationWorktreeCleanup(w http.ResponseWriter, req *http.Request, cleanup func(context.Context, int64) error) {
	if req.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "only DELETE is supported")
		return
	}
	if cleanup == nil {
		writeError(w, http.StatusServiceUnavailable, "verification worktree cleanup is not configured")
		return
	}
	taskID, err := strconv.ParseInt(req.PathValue("task_id"), 10, 64)
	if err != nil || taskID <= 0 {
		writeError(w, http.StatusBadRequest, "task_id must be a positive integer")
		return
	}
	if err = cleanup(req.Context(), taskID); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type HandlerOption func(*handlerConfig)

func WithAttachmentStore(store *AttachmentStore) HandlerOption {
	return func(config *handlerConfig) { config.attachments = store }
}

func WithUserProfileStore(store *agents.UserProfileStore) HandlerOption {
	return func(config *handlerConfig) { config.userProfile = store }
}

func WithProviderUsage(service *providerusage.Service) HandlerOption {
	return func(config *handlerConfig) { config.providerUsage = service }
}

// WithSecretsDir is where POST and PUT /v1/accounts keep an api_key; without
// it they refuse one.
func WithSecretsDir(dir string) HandlerOption {
	return func(config *handlerConfig) { config.secretsDir = dir }
}

func WithModelCatalog(catalog *modelcatalog.Catalog) HandlerOption {
	return func(config *handlerConfig) {
		config.modelCatalog = catalog
	}
}

func WithAllowedOrigins(origins []string) HandlerOption {
	return func(config *handlerConfig) {
		config.allowedOrigins = append([]string(nil), origins...)
	}
}

func WithAllowedWorkdirRoots(roots []string) HandlerOption {
	return func(config *handlerConfig) {
		config.allowedWorkdirRoots = append([]string(nil), roots...)
	}
}

// WithVaultRepoValidator replaces repository access checks so tests need no network.
func WithVaultRepoValidator(validator func(context.Context, string, string) error) HandlerOption {
	return func(config *handlerConfig) {
		config.vaultRepoValidator = validator
	}
}

// withCORS lets browser-context callers read the response - the Amadeus
// dashboard's renderer polls GET /v1/agents directly from the gateway
// (Amadeus#9's AgentStrip; config.ts's gatewayUrl comment), a different
// origin than the gateway itself, and a plain http.ServeMux sends no CORS
// headers by default. curl and server-to-server calls (dashboard-backend's
// gateway-client.ts) are never subject to CORS, only real browsers - this
// gap is invisible to unit tests (mocked fetch) and curl alike, only a real
// browser fetch surfaces it (caught manually testing Amadeus#9's Home page).
// Production uses an explicit allowlist so a page on an unrelated origin
// cannot read authenticated gateway responses. An empty list preserves the
// request-origin reflection used by loopback-only development. auth
// (withAuth) is unaffected - CORS only governs whether the browser lets JS
// read the response, not whether the request reaches the handler.
func withCORS(next http.Handler, allowedOrigins []string) http.Handler {
	const noBrowserOrigins = "none"
	corsDisabled := len(allowedOrigins) == 1 && allowedOrigins[0] == noBrowserOrigins
	allowed := make(map[string]struct{}, len(allowedOrigins))
	for _, origin := range allowedOrigins {
		allowed[origin] = struct{}{}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if origin := req.Header.Get("Origin"); origin != "" && !corsDisabled {
			w.Header().Set("Vary", "Origin")
			_, listed := allowed[origin]
			if len(allowed) == 0 || listed {
				w.Header().Set("Access-Control-Allow-Origin", origin)
			}
		}
		w.Header().Set("Access-Control-Expose-Headers", "X-Amadeus-Turn-Id")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Filename, Content-Disposition")
		if req.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, req)
	})
}

func withAuth(next http.Handler, bearerToken string) http.Handler {
	if bearerToken == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		const prefix = "Bearer "
		auth := req.Header.Get("Authorization")
		if len(auth) <= len(prefix) || auth[:len(prefix)] != prefix ||
			subtle.ConstantTimeCompare([]byte(auth[len(prefix):]), []byte(bearerToken)) != 1 {
			writeError(w, http.StatusUnauthorized, "missing or invalid bearer token")
			return
		}
		next.ServeHTTP(w, req)
	})
}

// Agent turns on POST /v1/route take no body args at all (fail closed, 3a
// on Amadeus#24). The router appends its own claude isolation flags last so
// a repeated --setting-sources cannot win, but any ADDITIVE loader
// (--mcp-config, --plugin-dir, --plugin-url, --chrome, whatever the next CLI
// release adds) would still hand the agent a resource Amadeus never
// assigned - and a deny-list of such flags goes stale with every CLI
// upgrade (codex review, fourth pass). An agent's flags come from its
// Amadeus definition (ExtraArgs) instead. No production caller sends args
// with agent_id (task-poller's two /v1/route bodies send none); chat has
// its own fail-closed allowlist (normalizeChatCLIArgs). Brand/role-only
// turns are untouched: there is no Amadeus agent definition to protect.
const errAgentTurnArgs = "args: not accepted for an agent turn - an agent's flags and resources come from its Amadeus definition (Amadeus#24, 3a)"

func handleRoute(w http.ResponseWriter, req *http.Request, r *router.Router) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}

	var body routeRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if body.Prompt == "" {
		writeError(w, http.StatusBadRequest, "prompt is required")
		return
	}
	if body.AgentID != "" && len(body.Args) > 0 {
		writeError(w, http.StatusBadRequest, errAgentTurnArgs)
		return
	}

	resp, err := r.Route(req.Context(), router.Request{
		Brand:     body.Brand,
		Role:      body.Role,
		AgentID:   body.AgentID,
		SessionID: body.SessionID,
		Prompt:    body.Prompt,
		Args:      body.Args,
		WorkDir:   body.WorkDir,
	})
	if err != nil {
		switch {
		case errors.Is(err, router.ErrNoAvailableAccount):
			writeError(w, http.StatusServiceUnavailable, err.Error())
		case errors.Is(err, router.ErrUnknownRole), errors.Is(err, router.ErrRoleTableNotConfigured),
			errors.Is(err, router.ErrUnknownAgent), errors.Is(err, router.ErrAgentTableNotConfigured),
			errors.Is(err, router.ErrAgentDisabled), errors.Is(err, router.ErrNativeOnly):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}

	writeJSON(w, http.StatusOK, routeResponse{
		AccountID:  resp.AccountID,
		Brand:      resp.Brand,
		Output:     resp.Output,
		ExitCode:   resp.ExitCode,
		DurationMs: resp.DurationMs,
	})
}

const maxUserProfileRequestBytes = 64 << 10

func handleUserProfile(w http.ResponseWriter, req *http.Request, store *agents.UserProfileStore) {
	if store == nil {
		writeError(w, http.StatusServiceUnavailable, "user profile storage is not configured")
		return
	}
	switch req.Method {
	case http.MethodGet:
		profile, err := store.Load()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not read user profile")
			return
		}
		writeJSON(w, http.StatusOK, profile)
	case http.MethodPut:
		data, err := io.ReadAll(io.LimitReader(req.Body, maxUserProfileRequestBytes+1))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid user profile JSON")
			return
		}
		if len(data) > maxUserProfileRequestBytes {
			writeError(w, http.StatusBadRequest, "user profile request is too large")
			return
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		var profile *agents.UserProfile
		if err := dec.Decode(&profile); err != nil || profile == nil {
			writeError(w, http.StatusBadRequest, "invalid user profile JSON")
			return
		}
		if err := dec.Decode(&struct{}{}); err != io.EOF {
			writeError(w, http.StatusBadRequest, "invalid user profile JSON")
			return
		}
		if err := profile.Validate(); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := store.Save(*profile); err != nil {
			writeError(w, http.StatusInternalServerError, "could not save user profile")
			return
		}
		writeJSON(w, http.StatusOK, profile)
	default:
		writeError(w, http.StatusMethodNotAllowed, "only GET and PUT are supported")
	}
}

// handleVaultConfigCollection dispatches GET (read status - Amadeus#11) and
// POST (save - Amadeus#2) on /v1/config/vault.
func handleVaultConfigCollection(w http.ResponseWriter, req *http.Request, store *vaultconfig.Store, mem *MemoryDeps, validator func(context.Context, string, string) error) {
	switch req.Method {
	case http.MethodGet:
		handleVaultConfigStatus(w, req, store)
	case http.MethodPost:
		handleVaultConfigSave(w, req, store, mem, validator)
	default:
		writeError(w, http.StatusMethodNotAllowed, "only GET and POST are supported")
	}
}

// handleVaultConfigStatus reports whether a vault repo is currently
// configured, for the dashboard's "Entegrasyonlar" panel (Amadeus#11).
// OAuthToken is never included in the response.
func handleVaultConfigStatus(w http.ResponseWriter, req *http.Request, store *vaultconfig.Store) {
	cfg, err := store.Load()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if cfg == nil {
		writeJSON(w, http.StatusOK, vaultConfigStatusResponse{Configured: false})
		return
	}
	writeJSON(w, http.StatusOK, vaultConfigStatusResponse{Configured: true, RepoURL: publicVaultRepoURL(cfg.RepoURL)})
}

func handleVaultConfigSave(w http.ResponseWriter, req *http.Request, store *vaultconfig.Store, mem *MemoryDeps, validator func(context.Context, string, string) error) {
	var body vaultConfigRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if body.RepoURL == "" {
		writeError(w, http.StatusBadRequest, "repo_url is required")
		return
	}
	if parsed, err := url.Parse(body.RepoURL); err == nil && parsed.User != nil {
		writeError(w, http.StatusBadRequest, "repo_url must not contain credentials")
		return
	}
	if body.OAuthToken == "" {
		writeError(w, http.StatusBadRequest, "oauth_token is required")
		return
	}
	if validator == nil {
		validator = validateVaultRepoAccess
	}
	if err := validator(req.Context(), body.RepoURL, body.OAuthToken); err != nil {
		message := "depoya bu token ile erişilemiyor"
		if errors.Is(err, errVaultRepoPushAccessDenied) {
			message = "token bu depoya yazamıyor"
		}
		writeError(w, http.StatusBadRequest, message)
		return
	}

	if err := store.Save(vaultconfig.Config{RepoURL: body.RepoURL, OAuthToken: body.OAuthToken}); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if mem != nil && mem.Syncer != nil {
		go syncVaultInBackground(mem.Syncer)
	}

	writeAccess := "verified"
	if _, _, isGitHub := githubRepositoryCoordinates(body.RepoURL); !isGitHub {
		writeAccess = "unverified"
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "saved", "write_access": writeAccess})
}

func validateVaultRepoAccess(parent context.Context, repoURL, token string) error {
	return validateVaultRepoAccessWith(parent, repoURL, token, runVaultRepoLSRemote, http.DefaultClient)
}

func validateVaultRepoAccessWith(parent context.Context, repoURL, token string, checkRepo func(context.Context, string, string) error, client vaultRepoHTTPClient) error {
	ctx, cancel := context.WithTimeout(parent, vaultRepoCheckTimeout)
	defer cancel()
	if err := checkRepo(ctx, repoURL, token); err != nil {
		return err
	}

	owner, repo, ok := githubRepositoryCoordinates(repoURL)
	if !ok {
		return nil
	}
	permissionCtx, cancelPermission := context.WithTimeout(parent, vaultRepoCheckTimeout)
	defer cancelPermission()
	endpoint := "https://api.github.com/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
	request, err := http.NewRequestWithContext(permissionCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return errors.New("vault GitHub permission check failed")
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/vnd.github+json")
	response, err := client.Do(request)
	if err != nil {
		return errors.New("vault GitHub permission check failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return errors.New("vault GitHub permission check failed")
	}
	var permissions struct {
		Permissions map[string]bool `json:"permissions"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&permissions); err != nil {
		return errors.New("vault GitHub permission check failed")
	}
	if !permissions.Permissions["push"] {
		return errVaultRepoPushAccessDenied
	}
	return nil
}

func runVaultRepoLSRemote(ctx context.Context, repoURL, token string) error {
	cmd := envfilter.CommandContext(ctx, "git", "ls-remote", vaultRepoURLWithToken(repoURL, token), "HEAD")
	cmd.Env = withoutGitTerminalPrompt(envfilter.HelperEnviron())
	if _, err := cmd.CombinedOutput(); err != nil {
		return errors.New("vault repository access check failed")
	}
	return nil
}

func githubRepositoryCoordinates(repoURL string) (string, string, bool) {
	parsed, err := url.Parse(repoURL)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || !strings.EqualFold(parsed.Hostname(), "github.com") {
		return "", "", false
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) != 2 || parts[0] == "" {
		return "", "", false
	}
	repo := strings.TrimSuffix(parts[1], ".git")
	if repo == "" {
		return "", "", false
	}
	return parts[0], repo, true
}

func vaultRepoURLWithToken(repoURL, token string) string {
	if token == "" || !strings.HasPrefix(repoURL, "https://") {
		return repoURL
	}
	return "https://" + token + "@" + strings.TrimPrefix(publicVaultRepoURL(repoURL), "https://")
}

func publicVaultRepoURL(repoURL string) string {
	parsed, err := url.Parse(repoURL)
	if err != nil || parsed.User == nil {
		return repoURL
	}
	parsed.User = nil
	return parsed.String()
}

func withoutGitTerminalPrompt(env []string) []string {
	filtered := make([]string, 0, len(env)+1)
	for _, value := range env {
		if !strings.HasPrefix(value, "GIT_TERMINAL_PROMPT=") {
			filtered = append(filtered, value)
		}
	}
	return append(filtered, "GIT_TERMINAL_PROMPT=0")
}

func syncVaultInBackground(syncer MemorySyncer) {
	ctx, cancel := context.WithTimeout(context.Background(), vaultSyncTimeout)
	defer cancel()
	if err := syncer.SyncNow(ctx); err != nil {
		log.Printf("vaultsync: %v", err)
	}
}

func handleVaultSyncNow(w http.ResponseWriter, req *http.Request, store *vaultconfig.Store, mem *MemoryDeps) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	if store == nil {
		writeError(w, http.StatusConflict, "vault not configured")
		return
	}
	cfg, err := store.Load()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if cfg == nil {
		writeError(w, http.StatusConflict, "vault not configured")
		return
	}
	if mem == nil || mem.Syncer == nil {
		writeError(w, http.StatusConflict, "vault sync not configured")
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), vaultSyncTimeout)
	defer cancel()
	if err := mem.Syncer.SyncNow(ctx); err != nil {
		if errors.Is(err, vaultsync.ErrSyncLockWaitCanceled) {
			writeError(w, http.StatusGatewayTimeout, "Vault senkronizasyonu zaten sürüyor; lütfen daha sonra tekrar deneyin.")
			return
		}
		message := err.Error()
		if cfg.OAuthToken != "" {
			message = strings.ReplaceAll(message, cfg.OAuthToken, "***")
			message = strings.ReplaceAll(message, vaultRepoURLWithToken(cfg.RepoURL, cfg.OAuthToken), cfg.RepoURL)
		}
		writeError(w, http.StatusBadGateway, message)
		return
	}
	writeJSON(w, http.StatusOK, map[string]vaultsync.Status{"status": mem.Syncer.Status()})
}

// handleAccountsCollection dispatches GET (status list, Amadeus#11's
// existing contract - unchanged) and POST (create, Amadeus#16) on
// /v1/accounts - the two operations that don't need an {id} in the path.
func handleAccountsCollection(w http.ResponseWriter, req *http.Request, r *router.Router, accountTable *accounts.Table, secretsDir string) {
	switch req.Method {
	case http.MethodGet:
		handleAccountsList(w, req, r)
	case http.MethodPost:
		handleAccountCreate(w, req, accountTable, secretsDir)
	default:
		writeError(w, http.StatusMethodNotAllowed, "only GET and POST are supported")
	}
}

// handleAccountsList serves the account pool's health (Amadeus#11) - every
// configured account (active or not), joined with its current cooldown
// state from the Router's in-memory rate-limit tracking.
func handleAccountsList(w http.ResponseWriter, req *http.Request, r *router.Router) {
	statuses := r.AccountStatuses()
	out := make([]accountStatusResponse, 0, len(statuses))
	for _, s := range statuses {
		resp := accountStatusResponse{ID: s.ID, Brand: s.Brand, Active: s.Active, InCooldown: s.InCooldown}
		if s.InCooldown {
			until := s.CooldownUntil
			resp.CooldownUntil = &until
		}
		out = append(out, resp)
	}
	writeJSON(w, http.StatusOK, out)
}

type providersResponse struct {
	Providers []providers.Provider `json:"providers"`
}

// handleProviders serves GET /v1/providers (Amadeus#27 1d): the compiled-in
// brand catalog. coming_soon rows are included so the dashboard can badge
// them; they are not executable.
func handleProviders(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	if err := providers.Err(); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, providersResponse{Providers: providers.List()})
}

const cooldownKindAmadeusEstimate = "amadeus_estimate"

// handleAccountsUsage serves GET /v1/accounts/usage (Amadeus#27 1c): every
// configured account (AccountStatuses order) joined with today's per-account
// receipt rollup, plus any account_id that appears in today's receipts but
// is no longer in the pool. Provider I/O runs in the background; this request
// reads snapshots only. ?refresh=true requests a throttled background refresh.
func handleAccountsUsage(w http.ResponseWriter, req *http.Request, r *router.Router, table *accounts.Table, usage *providerusage.Service) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}

	date, byAccount, err := r.Receipts().TodayByAccount()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	observed := make(map[string]receipt.AccountDay, len(byAccount))
	for _, row := range byAccount {
		observed[row.AccountID] = row
	}

	configured := make(map[string]accounts.Account)
	if table != nil {
		for _, a := range table.List() {
			configured[a.ID] = a
		}
	}
	force := req.URL.Query().Get("refresh") == "true"
	statuses := r.AccountStatuses()
	out := accountsUsageResponse{Date: date, Accounts: make([]accountUsageResponse, 0, len(statuses)+len(byAccount))}
	seen := make(map[string]bool, len(statuses))
	for _, s := range statuses {
		seen[s.ID] = true
		row := joinAccountUsage(s, observed[s.ID], true)
		if a, ok := configured[s.ID]; ok {
			row.Quota = usage.Snapshot(a, force)
		}
		out.Accounts = append(out.Accounts, row)
	}
	for _, row := range byAccount {
		if seen[row.AccountID] {
			continue
		}
		out.Accounts = append(out.Accounts, joinAccountUsage(router.AccountStatus{ID: row.AccountID, Brand: row.Brand}, row, false))
	}
	writeJSON(w, http.StatusOK, out)
}

func joinAccountUsage(s router.AccountStatus, day receipt.AccountDay, inPool bool) accountUsageResponse {
	resp := accountUsageResponse{
		ID:           s.ID,
		Brand:        s.Brand,
		Active:       s.Active,
		InCooldown:   s.InCooldown,
		CostComplete: true,
		Quota:        providerusage.Quota{Windows: []providerusage.Window{}, QuotaState: "unsupported"},
	}
	if !inPool {
		resp.Active = false
		resp.Brand = day.Brand
	}
	if s.InCooldown {
		until := s.CooldownUntil
		resp.CooldownUntil = &until
		resp.CooldownKind = cooldownKindAmadeusEstimate
	}
	if day.AccountID != "" {
		resp.AttemptCount = day.AttemptCount
		resp.InputTokens = day.InputTokens
		resp.OutputTokens = day.OutputTokens
		resp.CostUSD = day.CostUSD
		resp.CostComplete = day.CostComplete
		resp.LastAttemptAt = day.LastAttemptAt
		if resp.Brand == "" {
			resp.Brand = day.Brand
		}
	}
	return resp
}

// handleAccountCreate handles POST /v1/accounts (Amadeus#16): adds a new
// account to the live table - immediately usable by router.Route without a
// gateway restart. 409 on a duplicate id (accounts.ErrDuplicateID), 400 on a
// missing required field or invalid JSON. This is a generic CRUD primitive;
// the "cloud brands must go through POST /v1/accounts/login first" rule is
// enforced by dashboard-backend, the only real caller, not here.
func handleAccountCreate(w http.ResponseWriter, req *http.Request, accountTable *accounts.Table, secretsDir string) {
	if accountTable == nil {
		writeError(w, http.StatusInternalServerError, "account table not configured")
		return
	}

	var body accountWriteRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}

	a, err := accountTable.AddWithKey(body.account(body.ID), body.keyWrite(secretsDir))
	if err != nil {
		writeAccountWriteError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, accountResponse{
		ID: a.ID, Brand: a.Brand, ConfigEnv: a.ConfigEnv, ConfigPath: a.ConfigPath,
		Command: a.Command, Active: a.Active, Model: a.Model, Local: a.Local,
		Auth: string(a.Auth), SecretRef: a.SecretRef, BaseURL: a.BaseURL,
	})
}

// handleAccountItem dispatches PUT (update) and DELETE (remove) on
// /v1/accounts/{id} (Amadeus#16). Deleting an account only removes it from
// the live table/DB - the on-disk config dir (real CLI credentials) is never
// touched, kept for safety/manual cleanup (spec's explicit decision).
func handleAccountItem(w http.ResponseWriter, req *http.Request, accountTable *accounts.Table, secretsDir string) {
	id := req.PathValue("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "id is required")
		return
	}
	if accountTable == nil {
		writeError(w, http.StatusInternalServerError, "account table not configured")
		return
	}

	switch req.Method {
	case http.MethodPut:
		handleAccountUpdate(w, req, accountTable, secretsDir, id)
	case http.MethodDelete:
		handleAccountRemove(w, accountTable, secretsDir, id)
	default:
		writeError(w, http.StatusMethodNotAllowed, "only PUT and DELETE are supported")
	}
}

// handleAccountUpdate handles PUT /v1/accounts/{id} (Amadeus#16): replaces
// the account's fields in place. 404 (accounts.ErrNotFound) if id isn't
// configured, 400 on a missing required field or invalid JSON. The body's
// own "id" field, if set, is ignored - accounts.Table.Update always forces
// the path id.
func handleAccountUpdate(w http.ResponseWriter, req *http.Request, accountTable *accounts.Table, secretsDir, id string) {
	var body accountWriteRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}

	if body.Revert != "" {
		handleAccountRevert(w, accountTable, id, body.Revert)
		return
	}
	a, err := accountTable.UpdateWithKey(body.account(id), body.keyWrite(secretsDir))
	if err != nil {
		writeAccountWriteError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, accountResponse{
		ID: a.ID, Brand: a.Brand, ConfigEnv: a.ConfigEnv, ConfigPath: a.ConfigPath,
		Command: a.Command, Active: a.Active, Model: a.Model, Local: a.Local,
		Auth: string(a.Auth), SecretRef: a.SecretRef, BaseURL: a.BaseURL,
	})
}

// account is the table entry the request describes.
func (b accountWriteRequest) account(id string) accounts.Account {
	a := accounts.Account{
		ID: id, Brand: b.Brand, ConfigEnv: b.ConfigEnv, ConfigPath: b.ConfigPath,
		Command: b.Command, Active: b.Active, Model: b.Model, Local: b.Local,
		Auth: accounts.AuthMode(b.Auth), SecretRef: b.SecretRef, BaseURL: b.BaseURL,
	}
	if accounts.NativeOnlyBrand(a.Brand) {
		// The stored value is the root itself, so every reader sees one form.
		a.BaseURL = preset.CleanBaseURL(a.BaseURL)
	}
	return a
}

func (b accountWriteRequest) keyWrite(secretsDir string) accounts.KeyWrite {
	return accounts.KeyWrite{SecretsDir: secretsDir, Key: b.APIKey, ChangeID: b.ChangeID}
}

// writeAccountWriteError answers a refused write. No answer and no log line
// carries the key, the URL or a path.
func writeAccountWriteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, accounts.ErrKeyStore):
		log.Printf("httpapi: %v", err)
		writeError(w, http.StatusInternalServerError, "API anahtarı kaydedilemedi")
	case errors.Is(err, accounts.ErrDuplicateID), errors.Is(err, accounts.ErrForeignKeyFile):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, accounts.ErrNotFound), errors.Is(err, accounts.ErrNoChange):
		writeError(w, http.StatusNotFound, err.Error())
	default:
		writeError(w, http.StatusBadRequest, err.Error())
	}
}

// handleAccountRevert handles a PUT that takes back an earlier write (H3.1c):
// the backend could not store the account it had just written here. Only this
// side can do it, the key that was replaced never left it.
func handleAccountRevert(w http.ResponseWriter, accountTable *accounts.Table, id, changeID string) {
	if err := accountTable.Revert(id, changeID); err != nil {
		writeAccountWriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleAccountRemove handles DELETE /v1/accounts/{id} (Amadeus#16). 404
// (accounts.ErrNotFound) if id isn't configured. The key written for the
// account goes with it; a file it only refers to stays, like a config dir.
func handleAccountRemove(w http.ResponseWriter, accountTable *accounts.Table, secretsDir, id string) {
	if err := accountTable.RemoveWithKey(id, secretsDir); err != nil {
		if errors.Is(err, accounts.ErrNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		log.Printf("httpapi: %v", err)
		writeError(w, http.StatusInternalServerError, "hesap silinemedi: API anahtarı kaldırılamadı")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// accountLoginStartRequest is the POST /v1/accounts/login request body
// (Amadeus#16).
type accountLoginStartRequest struct {
	AccountID string `json:"account_id"`
	Brand     string `json:"brand"`
	// Install runs the vendor's installer of the brand's CLI first.
	Install bool `json:"install"`
}

// handleAccountLoginStart handles POST /v1/accounts/login: spawns a real
// `claude auth login`/`codex login --device-auth` subprocess (via
// accountauth.JobTable), isolated in a fresh, gateway-derived config dir
// (ConfigBaseDir/account_id - never reused, never one of the existing real
// accounts' dirs). Returns 202 with the job's initial state (URL/code fill
// in as the subprocess prints them - poll GET .../login/{session_id}), 409
// if another login is already in flight, 400 on a missing field.
func handleAccountLoginStart(w http.ResponseWriter, req *http.Request, deps *AccountAuthDeps) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	if deps == nil || deps.Jobs == nil {
		writeError(w, http.StatusInternalServerError, "account login not configured")
		return
	}

	var body accountLoginStartRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if body.AccountID == "" {
		writeError(w, http.StatusBadRequest, "account_id is required")
		return
	}
	if body.Brand == "" {
		writeError(w, http.StatusBadRequest, "brand is required")
		return
	}

	// Derived through the shared resolver, so the directory this login writes
	// into is the exact one every consumer later reads from (H1) - and so an
	// account_id can never be a path: Start's MkdirAll would otherwise create
	// a directory anywhere the gateway can write.
	configDir, err := accounts.DeriveConfigDir(deps.ConfigBaseDir, body.AccountID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	start := deps.Jobs.Start
	if body.Install {
		start = deps.Jobs.StartInstall
	}
	sessionID, err := start(body.AccountID, body.Brand, configDir)
	if err != nil {
		if errors.Is(err, accountauth.ErrLoginInProgress) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	job, _ := deps.Jobs.Get(sessionID)
	writeJSON(w, http.StatusAccepted, toAccountLoginJobResponse(job))
}

// handleAccountLoginStatus handles GET /v1/accounts/login/{session_id} -
// polls a login job started by handleAccountLoginStart. 404 if sessionID
// isn't (or is no longer) tracked.
func handleAccountLoginStatus(w http.ResponseWriter, req *http.Request, deps *AccountAuthDeps) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	if deps == nil || deps.Jobs == nil {
		writeError(w, http.StatusInternalServerError, "account login not configured")
		return
	}

	sessionID := req.PathValue("session_id")
	job, ok := deps.Jobs.Get(sessionID)
	if !ok {
		writeError(w, http.StatusNotFound, "login session not found")
		return
	}
	writeJSON(w, http.StatusOK, toAccountLoginJobResponse(job))
}

// handleAccountLoginCancel handles POST /v1/accounts/login/{session_id}/cancel
// - kills the in-flight login subprocess. 404 if sessionID isn't the
// currently tracked job.
func handleAccountLoginCancel(w http.ResponseWriter, req *http.Request, deps *AccountAuthDeps) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	if deps == nil || deps.Jobs == nil {
		writeError(w, http.StatusInternalServerError, "account login not configured")
		return
	}

	sessionID := req.PathValue("session_id")
	if err := deps.Jobs.Cancel(sessionID); err != nil {
		if errors.Is(err, accountauth.ErrNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	job, _ := deps.Jobs.Get(sessionID)
	writeJSON(w, http.StatusOK, toAccountLoginJobResponse(job))
}

// handleAccountLoginCode handles POST /v1/accounts/login/{session_id}/code: the
// code the sign-in page showed, for a browser on another machine than this one.
func handleAccountLoginCode(w http.ResponseWriter, req *http.Request, deps *AccountAuthDeps) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	if deps == nil || deps.Jobs == nil {
		writeError(w, http.StatusInternalServerError, "account login not configured")
		return
	}
	var body struct {
		Code string `json:"code"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, req.Body, 8<<10)).Decode(&body) != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	sessionID := req.PathValue("session_id")
	switch err := deps.Jobs.SendCode(sessionID, body.Code); {
	case errors.Is(err, accountauth.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
		return
	case errors.Is(err, accountauth.ErrNoCodeWanted):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	job, _ := deps.Jobs.Get(sessionID)
	writeJSON(w, http.StatusOK, toAccountLoginJobResponse(job))
}

// handleReceiptsToday serves a same-day cost/attempt rollup (Amadeus#12) -
// the dashboard's "Bugünkü maliyet" briefing cell. receipt.Summary's own
// JSON tags already match the wire shape, so it's returned directly.
func handleReceiptsToday(w http.ResponseWriter, req *http.Request, r *router.Router) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}

	summary, err := r.Receipts().TodaySummary()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

type receiptsTodayAttemptsResponse struct {
	Attempts  []receipt.Attempt `json:"attempts"`
	Truncated bool              `json:"truncated"`
}

func handleReceiptsTodayAttempts(w http.ResponseWriter, req *http.Request, r *router.Router) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}

	attempts, truncated, err := r.Receipts().TodayAttempts()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, receiptsTodayAttemptsResponse{Attempts: attempts, Truncated: truncated})
}

func handleVaultScopes(w http.ResponseWriter, req *http.Request, mem *MemoryDeps, harnessDeps *HarnessDeps) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	if reader := configuredVaultReader(mem, harnessDeps); reader != nil {
		if scopes, err := vaultTopLevelScopes(reader.ClonePath, reader.ExcludedPaths); err == nil {
			writeJSON(w, http.StatusOK, vaultScopesResponse{Scopes: scopes})
			return
		}
	}
	writeJSON(w, http.StatusOK, vaultScopesResponse{Scopes: []string{}})
}

func handleVaultBrowse(w http.ResponseWriter, req *http.Request, mem *MemoryDeps, harnessDeps *HarnessDeps) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	reader := configuredVaultReader(mem, harnessDeps)
	if !vaultReaderAvailable(reader) {
		writeError(w, http.StatusServiceUnavailable, "Vault yapılandırılmadı")
		return
	}
	entries, err := reader.Browse(req.URL.Query().Get("path"), req.URL.Query().Get("q"))
	if err != nil {
		writeVaultReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, vaultBrowseResponse{Entries: entries})
}

func handleVaultResolve(w http.ResponseWriter, req *http.Request, mem *MemoryDeps, harnessDeps *HarnessDeps) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	reader := configuredVaultReader(mem, harnessDeps)
	if !vaultReaderAvailable(reader) {
		writeError(w, http.StatusServiceUnavailable, "Vault yapılandırılmadı")
		return
	}
	entry, err := reader.Resolve(req.URL.Query().Get("ref"))
	if err != nil {
		writeVaultReadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, vaultResolveResponse{
		Ref: entry.Path, Type: entry.Type, Name: entry.Name,
		Notes: entry.Notes, NotesCapped: entry.NotesCapped,
	})
}

func vaultReaderAvailable(reader *vaultread.Reader) bool {
	if reader == nil || strings.TrimSpace(reader.ClonePath) == "" {
		return false
	}
	info, err := os.Stat(reader.ClonePath)
	return err == nil && info.IsDir()
}

func configuredVaultReader(mem *MemoryDeps, harnessDeps *HarnessDeps) *vaultread.Reader {
	if harnessDeps != nil && harnessDeps.Engine != nil && harnessDeps.Engine.VaultReader != nil {
		return harnessDeps.Engine.VaultReader
	}
	if mem == nil {
		return nil
	}
	if mem.VaultReader != nil {
		return mem.VaultReader
	}
	if strings.TrimSpace(mem.VaultClonePath) == "" {
		return nil
	}
	return vaultread.New(mem.VaultClonePath, nil)
}

func writeVaultReadError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, vaultread.ErrInvalidPath), errors.Is(err, vaultread.ErrExcluded), errors.Is(err, vaultread.ErrOutsideRoot):
		writeError(w, http.StatusBadRequest, "Vault yolu geçersiz veya erişime kapalı")
	case errors.Is(err, os.ErrNotExist):
		writeError(w, http.StatusNotFound, "Vault yolu bulunamadı")
	default:
		writeError(w, http.StatusInternalServerError, "Vault yolu okunamadı")
	}
}

func vaultTopLevelScopes(root string, excludedPaths []string) ([]string, error) {
	if strings.TrimSpace(root) == "" {
		return []string{}, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	excluded := vaultread.New(root, excludedPaths)
	scopes := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || strings.HasPrefix(name, ".") || name == "_trash" || excluded.Excludes(name) {
			continue
		}
		scopes = append(scopes, name)
	}
	sort.Strings(scopes)
	return scopes, nil
}

// handleVaultSyncStatus keeps the legacy commit-time field and adds active
// repo, branch, clone path, and the syncer's latest attempt state.
func handleVaultSyncStatus(w http.ResponseWriter, req *http.Request, mem *MemoryDeps) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}

	resp := vaultSyncStatusResponse{LastError: ""}
	if mem != nil && mem.VaultClonePath != "" {
		resp.ClonePath, _ = filepath.Abs(mem.VaultClonePath)
		if _, err := os.Stat(filepath.Join(mem.VaultClonePath, ".git")); err == nil {
			if activeRepo, err := os.ReadFile(mem.VaultClonePath + ".active-repo"); err == nil {
				resp.RepoURL = publicVaultRepoURL(strings.TrimSpace(string(activeRepo)))
			}
		}
		cmd := envfilter.CommandContext(req.Context(), "git", "-C", mem.VaultClonePath, "log", "-1", "--format=%cI")
		if out, err := cmd.Output(); err == nil {
			if ts, parseErr := time.Parse(time.RFC3339, strings.TrimSpace(string(out))); parseErr == nil {
				resp.LastSyncedAt = &ts
				resp.LastCommitAt = &ts
			}
		}
		branch := envfilter.CommandContext(req.Context(), "git", "-C", mem.VaultClonePath, "rev-parse", "--abbrev-ref", "HEAD")
		if out, err := branch.Output(); err == nil {
			resp.Branch = strings.TrimSpace(string(out))
		}
	}
	if mem != nil && mem.Syncer != nil {
		status := mem.Syncer.Status()
		resp.LastAttemptAt = status.LastAttemptAt
		resp.LastSuccessAt = status.LastSuccessAt
		resp.LastError = status.LastError
		resp.InProgress = status.InProgress
	}
	writeJSON(w, http.StatusOK, resp)
}

func handleMemoryPending(w http.ResponseWriter, req *http.Request, mem *MemoryDeps) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	proposals := mem.Queue.Pending()
	if proposals == nil {
		proposals = []approval.Proposal{}
	}
	response := make([]memoryPendingResponse, 0, len(proposals))
	for _, proposal := range proposals {
		targetPath, task := memoryProposalPreview(proposal)
		response = append(response, memoryPendingResponse{Proposal: proposal, TargetPath: targetPath, Task: task})
	}
	writeJSON(w, http.StatusOK, response)
}

type memoryPendingResponse struct {
	approval.Proposal
	TargetPath string            `json:"target_path,omitempty"`
	Task       *vaultTaskPreview `json:"task,omitempty"`
}

type vaultTaskPreview struct {
	OriginalLine  string `json:"original_line"`
	CompletedLine string `json:"completed_line"`
}

func memoryProposalPreview(proposal approval.Proposal) (string, *vaultTaskPreview) {
	switch proposal.Kind {
	case approval.KindVaultWrite:
		return vaultWriteProposalPath(proposal.CreatedAt), nil
	case approval.KindVaultTaskComplete:
		var payload vaultTaskCompletePayload
		if err := json.Unmarshal([]byte(proposal.ProposedContent), &payload); err != nil || payload.Path == "" {
			return "", nil
		}
		if payload.OriginalLine == "" || payload.CompletedLine == "" {
			return payload.Path, nil
		}
		return payload.Path, &vaultTaskPreview{OriginalLine: payload.OriginalLine, CompletedLine: payload.CompletedLine}
	default:
		return "", nil
	}
}

func vaultWriteProposalPath(createdAt time.Time) string {
	return fmt.Sprintf("Dev Logs/%s - Amadeus Nightly Bridge.md", createdAt.Format("2006-01-02"))
}

const vaultCloneNotReadyMessage = "vault yeni depoya geçiyor, senkron bitince tekrar deneyin"

type memoryApprovalWriteError struct {
	status  int
	message string
}

func (e *memoryApprovalWriteError) Error() string { return e.message }

// writeApprovedMemoryProposal writes what was approved and answers the note's
// path. A proposal already written (its approval failed after that) is written
// by now, not an error.
func writeApprovedMemoryProposal(store *notes.Store, proposal approval.Proposal) (string, error) {
	switch proposal.Kind {
	case approval.KindVaultWrite:
		return writeVaultWriteProposal(store, proposal)
	case approval.KindVaultTaskComplete:
		return writeVaultTaskCompleteProposal(store, proposal)
	}
	return "", nil
}

// noteWriterProposal is who the history names for an approved proposal.
const noteWriterProposal = "onaylı öneri"

func writeVaultWriteProposal(store *notes.Store, proposal approval.Proposal) (string, error) {
	base := vaultWriteProposalPath(proposal.CreatedAt)
	for n := 1; n <= 50; n++ {
		relPath := base
		if n > 1 {
			// Another note of the same day: never over the first.
			relPath = fmt.Sprintf("%s (%d).md", strings.TrimSuffix(base, ".md"), n)
		}
		_, err := store.Create(relPath, proposal.ProposedContent, noteWriterProposal)
		if errors.Is(err, notes.ErrExists) {
			if note, readErr := store.Read(relPath); readErr == nil && note.Content == proposal.ProposedContent {
				return relPath, nil
			}
			continue
		}
		if err != nil {
			return "", proposalWriteFailed(err)
		}
		return relPath, nil
	}
	return "", proposalWriteFailed(notes.ErrExists)
}

// withoutPath is a file error without the full path it names.
func withoutPath(err error) error {
	var file *os.PathError
	if errors.As(err, &file) {
		return file.Err
	}
	return err
}

func proposalWriteFailed(err error) error {
	return &memoryApprovalWriteError{
		status:  http.StatusInternalServerError,
		message: "vault write failed, proposal still pending - retry once fixed: " + withoutPath(err).Error(),
	}
}

func writeVaultTaskCompleteProposal(store *notes.Store, proposal approval.Proposal) (string, error) {
	var payload vaultTaskCompletePayload
	if err := json.Unmarshal([]byte(proposal.ProposedContent), &payload); err != nil {
		return "", &memoryApprovalWriteError{status: http.StatusInternalServerError, message: "malformed proposal content: " + err.Error()}
	}
	current, err := store.Read(payload.Path)
	if err != nil {
		return "", &memoryApprovalWriteError{status: http.StatusInternalServerError, message: "read " + payload.Path + ": " + withoutPath(err).Error()}
	}
	changed := &memoryApprovalWriteError{
		status:  http.StatusConflict,
		message: "original line no longer matches " + payload.Path + " - it changed since this was proposed, reject and try again",
	}
	if payload.OriginalLine == "" || !strings.Contains(current.Content, payload.OriginalLine) {
		if payload.CompletedLine != "" && strings.Contains(current.Content, payload.CompletedLine) {
			return payload.Path, nil
		}
		return "", changed
	}
	updated := strings.Replace(current.Content, payload.OriginalLine, payload.CompletedLine, 1)
	if _, err := store.Replace(payload.Path, updated, current.Digest, noteWriterProposal); errors.Is(err, notes.ErrStale) {
		return "", changed
	} else if err != nil {
		return "", proposalWriteFailed(err)
	}
	return payload.Path, nil
}

func handleMemoryDecide(w http.ResponseWriter, req *http.Request, mem *MemoryDeps, approve bool) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}

	var body decideRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if body.ID == "" {
		writeError(w, http.StatusBadRequest, "id is required")
		return
	}

	proposal, err := mem.Queue.Get(body.ID)
	if err != nil {
		if errors.Is(err, approval.ErrNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if proposal.Status != approval.StatusPending {
		writeError(w, http.StatusConflict, approval.ErrNotPending.Error())
		return
	}

	// All approved vault edits share the sync lock so the clone can't change
	// repository or token while the write and push are running.
	if approve && (proposal.Kind == approval.KindVaultWrite || proposal.Kind == approval.KindVaultTaskComplete) {
		err := writeNote(req.Context(), mem, func(store *notes.Store) (string, error) {
			return writeApprovedMemoryProposal(store, *proposal)
		})
		if err != nil {
			var writeErr *memoryApprovalWriteError
			switch {
			case errors.As(err, &writeErr):
				writeError(w, writeErr.status, writeErr.message)
			case errors.Is(err, vaultsync.ErrCloneNotReady), errors.Is(err, vaultsync.ErrSyncLockWaitCanceled):
				writeError(w, http.StatusConflict, vaultCloneNotReadyMessage)
			default:
				writeError(w, http.StatusInternalServerError, "vault approval failed, proposal still pending - retry once fixed: "+err.Error())
			}
			return
		}
	}

	decided, err := mem.Queue.Decide(body.ID, approve)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, decided)
}

// handleAgentsCollection dispatches GET (list) and POST (create) on
// /v1/agents - the two operations that don't need an {id} in the path.
func handleAgentsCollection(w http.ResponseWriter, req *http.Request, agentTable *agents.Table, r *router.Router) {
	switch req.Method {
	case http.MethodGet:
		handleAgentsList(w, req, agentTable, r)
	case http.MethodPost:
		handleAgentCreate(w, req, agentTable)
	default:
		writeError(w, http.StatusMethodNotAllowed, "only GET and POST are supported")
	}
}

// handleAgentsList serves the configured agent roster (agentTable, possibly
// nil - defensive only, main.go always wires a non-nil Table since
// Amadeus#9) joined with which of them currently have a run in flight
// (r.Instances()) - the heartbeat/liveness view Amadeus#6 scoped this slice
// to. An unconfigured agent table isn't an error here, it just means an
// empty roster.
func handleAgentsList(w http.ResponseWriter, req *http.Request, agentTable *agents.Table, r *router.Router) {
	runningByAgent := make(map[string][]instanceView)
	for _, inst := range r.Instances().List() {
		runningByAgent[inst.AgentID] = append(runningByAgent[inst.AgentID], instanceView{
			SessionID: inst.SessionID,
			AccountID: inst.AccountID,
			Brand:     inst.Brand,
			StartedAt: inst.StartedAt,
			UpdatedAt: inst.UpdatedAt,
		})
	}

	out := []agentResponse{}
	if agentTable != nil {
		for _, a := range agentTable.List() {
			running := runningByAgent[a.ID]
			if running == nil {
				running = []instanceView{}
			}
			out = append(out, toAgentResponse(a, running))
		}
	}

	writeJSON(w, http.StatusOK, out)
}

// toAgentResponse builds the shared response shape for GET (list)/POST/PUT
// /v1/agents - one place so create/update/list can never drift out of sync
// with each other's field list (bkz. agentWriteRequest'in AllowLocalFallback
// notu).
func toAgentResponse(a agents.Agent, running []instanceView) agentResponse {
	return agentResponse{
		ID:                      a.ID,
		Name:                    a.Name,
		Persona:                 a.Persona,
		Task:                    a.Task,
		Brand:                   a.Brand,
		AccountID:               a.AccountID,
		ExtraArgs:               a.ExtraArgs,
		AllowLocalFallback:      a.AllowLocalFallback,
		Engine:                  string(a.Engine),
		ApprovalMode:            string(a.EffectiveApprovalMode()),
		SkillIDs:                a.SkillIDs,
		Type:                    string(a.Type),
		FilesystemAccess:        string(a.FilesystemAccess),
		WorkspaceMode:           string(a.WorkspaceMode),
		DelegationConfigured:    a.Delegation.Configured,
		DelegationEnabled:       a.Delegation.Enabled,
		DelegationAllowedAgents: a.Delegation.AllowedAgents,
		MemoryReadScopes:        a.Memory.ReadScopes,
		MemoryWritePolicy:       string(a.Memory.WritePolicy),
		MemoryIsolated:          a.Memory.Isolated,
		SecretIDs:               a.SecretIDs,
		Disabled:                a.Disabled,
		Model:                   a.Model,
		DelegationMaxDepth:      a.Delegation.MaxDepth,
		TimeoutSeconds:          a.TimeoutSeconds,
		MaxTurns:                a.MaxTurns,
		Running:                 running,
	}
}

// decodeAgentWriteBody reads one JSON value into dst and requires the body to
// end there (trailing whitespace is fine). The agent write is a full replace,
// so data after the first value must not be silently dropped: a body like
// `{...} {"memory_isolated":false}` would otherwise be half-read.
func decodeAgentWriteBody(r io.Reader, dst *agentWriteRequest) error {
	dec := json.NewDecoder(r)
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the JSON value")
	}
	return nil
}

// handleAgentCreate handles POST /v1/agents (Amadeus#9): adds a new agent to
// the live table. 409 on a duplicate id (agents.ErrDuplicateID), 400 on a
// missing required field or invalid JSON.
func handleAgentCreate(w http.ResponseWriter, req *http.Request, agentTable *agents.Table) {
	if agentTable == nil {
		writeError(w, http.StatusInternalServerError, "agent table not configured")
		return
	}

	var body agentWriteRequest
	if err := decodeAgentWriteBody(req.Body, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}

	a := agents.Agent{
		ID: body.ID, Name: body.Name, Persona: body.Persona, Task: body.Task, Brand: body.Brand,
		AccountID: body.AccountID, ExtraArgs: body.ExtraArgs,
		AllowLocalFallback: body.AllowLocalFallback,
		Engine:             agents.EngineMode(body.Engine),
		ApprovalMode:       agents.ApprovalMode(body.ApprovalMode),
		SkillIDs:           body.SkillIDs,
		Type:               agents.AgentType(body.Type),
		FilesystemAccess:   agents.FilesystemAccess(body.FilesystemAccess),
		WorkspaceMode:      agents.WorkspaceMode(body.WorkspaceMode),
		Delegation: agents.Delegation{
			Configured:    body.DelegationConfigured,
			Enabled:       body.DelegationEnabled,
			AllowedAgents: body.DelegationAllowedAgents,
			MaxDepth:      body.DelegationMaxDepth,
		},
		Memory: agents.Memory{
			ReadScopes:  body.MemoryReadScopes,
			WritePolicy: agents.MemoryWritePolicy(body.MemoryWritePolicy),
			Isolated:    bool(body.MemoryIsolated),
		},
		SecretIDs:      body.SecretIDs,
		Disabled:       body.Disabled,
		Model:          body.Model,
		TimeoutSeconds: body.TimeoutSeconds,
		MaxTurns:       body.MaxTurns,
	}
	if err := agentTable.Add(a); err != nil {
		if errors.Is(err, agents.ErrDuplicateID) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, toAgentResponse(a, []instanceView{}))
}

// handleAgentItem dispatches PUT (update) and DELETE (remove) on
// /v1/agents/{id}.
func handleAgentItem(w http.ResponseWriter, req *http.Request, agentTable *agents.Table) {
	id := req.PathValue("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "id is required")
		return
	}
	if agentTable == nil {
		writeError(w, http.StatusInternalServerError, "agent table not configured")
		return
	}

	switch req.Method {
	case http.MethodPut:
		handleAgentUpdate(w, req, agentTable, id)
	case http.MethodDelete:
		handleAgentRemove(w, agentTable, id)
	default:
		writeError(w, http.StatusMethodNotAllowed, "only PUT and DELETE are supported")
	}
}

// handleAgentUpdate handles PUT /v1/agents/{id} (Amadeus#9): replaces the
// agent's fields in place. 404 (agents.ErrNotFound) if id isn't configured,
// 400 on a missing required field or invalid JSON. The body's own "id"
// field, if set, is ignored - agents.Table.Update always forces the path id.
func handleAgentUpdate(w http.ResponseWriter, req *http.Request, agentTable *agents.Table, id string) {
	var body agentWriteRequest
	if err := decodeAgentWriteBody(req.Body, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}

	a := agents.Agent{
		ID: id, Name: body.Name, Persona: body.Persona, Task: body.Task, Brand: body.Brand,
		AccountID: body.AccountID, ExtraArgs: body.ExtraArgs,
		AllowLocalFallback: body.AllowLocalFallback,
		Engine:             agents.EngineMode(body.Engine),
		ApprovalMode:       agents.ApprovalMode(body.ApprovalMode),
		SkillIDs:           body.SkillIDs,
		Type:               agents.AgentType(body.Type),
		FilesystemAccess:   agents.FilesystemAccess(body.FilesystemAccess),
		WorkspaceMode:      agents.WorkspaceMode(body.WorkspaceMode),
		Delegation: agents.Delegation{
			Configured:    body.DelegationConfigured,
			Enabled:       body.DelegationEnabled,
			AllowedAgents: body.DelegationAllowedAgents,
			MaxDepth:      body.DelegationMaxDepth,
		},
		Memory: agents.Memory{
			ReadScopes:  body.MemoryReadScopes,
			WritePolicy: agents.MemoryWritePolicy(body.MemoryWritePolicy),
			Isolated:    bool(body.MemoryIsolated),
		},
		SecretIDs:      body.SecretIDs,
		Disabled:       body.Disabled,
		Model:          body.Model,
		TimeoutSeconds: body.TimeoutSeconds,
		MaxTurns:       body.MaxTurns,
	}
	if err := agentTable.Update(id, a); err != nil {
		if errors.Is(err, agents.ErrNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, toAgentResponse(a, []instanceView{}))
}

// handleAgentRemove handles DELETE /v1/agents/{id} (Amadeus#9). 404
// (agents.ErrNotFound) if id isn't configured.
func handleAgentRemove(w http.ResponseWriter, agentTable *agents.Table, id string) {
	if err := agentTable.Remove(id); err != nil {
		if errors.Is(err, agents.ErrNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleSkillsCollection dispatches GET (list) and POST (create) on
// /v1/skills - mirrors handleAgentsCollection.
func handleSkillsCollection(w http.ResponseWriter, req *http.Request, deps *SkillsDeps) {
	switch req.Method {
	case http.MethodGet:
		handleSkillsList(w, deps)
	case http.MethodPost:
		handleSkillCreate(w, req, deps)
	default:
		writeError(w, http.StatusMethodNotAllowed, "only GET and POST are supported")
	}
}

func handleSkillsList(w http.ResponseWriter, deps *SkillsDeps) {
	out := []skills.Skill{}
	if deps != nil && deps.Table != nil {
		out = deps.Table.List()
	}
	writeJSON(w, http.StatusOK, out)
}

// handleSkillCreate handles POST /v1/skills (Amadeus#13): adds the skill to
// the live table, then materializes its real content to disk
// (skills.Materialize - internal/skills/materialize.go) so a later
// --plugin-dir/--mcp-config invocation has something real to point at. A
// materialize failure is a 500 (the sync push must reflect that the skill
// isn't actually usable yet, not silently report success) but does NOT roll
// back the Table.Add - dashboard-backend's gateway_synced stays false either
// way, and the next successful push (e.g. after a fixed repo URL) retries
// materialize with fresh content since Materialize always wipes+rebuilds.
func handleSkillCreate(w http.ResponseWriter, req *http.Request, deps *SkillsDeps) {
	if deps == nil || deps.Table == nil {
		writeError(w, http.StatusInternalServerError, "skill table not configured")
		return
	}

	var s skills.Skill
	if err := json.NewDecoder(req.Body).Decode(&s); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}

	if err := deps.Table.Add(s); err != nil {
		if errors.Is(err, skills.ErrDuplicateID) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := skills.Materialize(req.Context(), s, deps.BaseDir); err != nil {
		writeError(w, http.StatusInternalServerError, "materialize: "+err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, s)
}

// handleSkillItem dispatches PUT (update) and DELETE (remove) on
// /v1/skills/{id}.
// handleSkillTestConnection (M3 spec 3c "doğrula" step / 3a's per-skill
// "bağlı" signal) tries a connection the caller supplies, saved or not. An
// address-based one is opened for real (mcpclient.Probe), so a wrong key is
// not "connected"; a command is only looked up on PATH, since starting it could
// download and run a package. The periodic heartbeat stays shallow
// (environment.Reachable).
//
// A saved connection reaches the client with its key replaced by a
// placeholder ("$SECRET:..."). skill_id then names the saved one, whose real
// key is used, only for the address it was saved with. Without a match the
// address alone is checked: a handshake without the key would say "wrong key".
func handleSkillTestConnection(w http.ResponseWriter, req *http.Request, deps *SkillsDeps) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	var body struct {
		Connection map[string]any `json:"connection"`
		SkillID    string         `json:"skill_id"`
		// Start: the person is connecting it now, so a program is really run.
		Start bool `json:"start"`
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if body.Connection == nil {
		writeError(w, http.StatusBadRequest, "connection is required")
		return
	}
	connection, probe := testableConnection(body.Connection, body.SkillID, deps)
	if connection["transport"] == "stdio" {
		clipath.Refresh() // Node.js may have been installed since the gateway started
		if body.Start {
			result := mcpclient.Start(req.Context(), connection)
			writeJSON(w, http.StatusOK, map[string]any{"connected": result == mcpclient.ProbeOK, "reason": result})
			return
		}
	}
	if !probe {
		writeJSON(w, http.StatusOK, map[string]any{"connected": environment.LiveReachable(req.Context(), connection)})
		return
	}
	switch mcpclient.Probe(req.Context(), connection) {
	case mcpclient.ProbeOK:
		writeJSON(w, http.StatusOK, map[string]any{"connected": true})
	case mcpclient.ProbeDenied:
		writeJSON(w, http.StatusOK, map[string]any{"connected": false, "reason": "denied"})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"connected": false})
	}
}

// skillSecretPrefix marks a key the backend keeps to itself
// (skill-secrets.service.ts).
const skillSecretPrefix = "$SECRET:"

// testableConnection is the connection to try and whether a real handshake
// can be made with it (handleSkillTestConnection).
func testableConnection(connection map[string]any, skillID string, deps *SkillsDeps) (map[string]any, bool) {
	if transport, _ := connection["transport"].(string); transport != "http" {
		return connection, false
	}
	token, _ := connection["bearer_token_env"].(string)
	if !strings.HasPrefix(token, skillSecretPrefix) {
		return connection, true
	}
	if skillID == "" || deps == nil || deps.Table == nil {
		return connection, false
	}
	saved, ok := deps.Table.Resolve(skillID)
	if !ok || saved.Type != "mcp" || saved.Connection["transport"] != "http" || saved.Connection["url"] != connection["url"] {
		return connection, false
	}
	return saved.Connection, true
}

func handleSkillItem(w http.ResponseWriter, req *http.Request, deps *SkillsDeps) {
	id := req.PathValue("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "id is required")
		return
	}
	if deps == nil || deps.Table == nil {
		writeError(w, http.StatusInternalServerError, "skill table not configured")
		return
	}

	switch req.Method {
	case http.MethodPut:
		handleSkillUpdate(w, req, deps, id)
	case http.MethodDelete:
		handleSkillRemove(w, req, deps, id)
	default:
		writeError(w, http.StatusMethodNotAllowed, "only PUT and DELETE are supported")
	}
}

// handleSkillUpdate handles PUT /v1/skills/{id} - same materialize-on-write
// contract as handleSkillCreate (re-materialize with the new content,
// wiping any stale files from the previous version).
func handleSkillUpdate(w http.ResponseWriter, req *http.Request, deps *SkillsDeps, id string) {
	var s skills.Skill
	if err := json.NewDecoder(req.Body).Decode(&s); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	s.ID = id

	if err := deps.Table.Update(id, s); err != nil {
		if errors.Is(err, skills.ErrNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := skills.Materialize(req.Context(), s, deps.BaseDir); err != nil {
		writeError(w, http.StatusInternalServerError, "materialize: "+err.Error())
		return
	}

	writeJSON(w, http.StatusOK, s)
}

// handleSkillRemove handles DELETE /v1/skills/{id}. Cleanup (removing the
// materialized directory) is best-effort - a failure is logged, not
// returned as an error, matching internal/skills.Cleanup's "unconditional,
// caller decides how to react" doc comment; the Table entry is still
// removed either way so a dangling skill never routes into a stale
// --plugin-dir again.
func handleSkillRemove(w http.ResponseWriter, req *http.Request, deps *SkillsDeps, id string) {
	if err := deps.Table.Remove(id); err != nil {
		if errors.Is(err, skills.ErrNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := skills.Cleanup(id, deps.BaseDir); err != nil {
		log.Printf("skills: cleanup %s failed (Table entry still removed): %v", id, err)
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleVaultKanban serves open (unchecked) checkbox items from
// Boards/Engineering.md (Amadeus#10), optionally filtered to one project via
// ?project= (e.g. "[[Projects/Amadeus]]"). VaultReader==nil or the board
// file missing are both read as "nothing to show yet", not an error - same
// convention as GET /v1/agents with an unconfigured roster.
func handleVaultKanban(w http.ResponseWriter, req *http.Request, mem *MemoryDeps) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	if mem.VaultReader == nil {
		writeJSON(w, http.StatusOK, []vaulttasks.KanbanItem{})
		return
	}

	note, err := mem.VaultReader.Get(boardPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSON(w, http.StatusOK, []vaulttasks.KanbanItem{})
			return
		}
		writeError(w, http.StatusInternalServerError, "read board: "+err.Error())
		return
	}

	items := vaulttasks.ParseKanban(note.Body, req.URL.Query().Get("project"))
	if items == nil {
		items = []vaulttasks.KanbanItem{}
	}
	writeJSON(w, http.StatusOK, items)
}

// handleVaultDailyTasks serves today's open "## Sıradaki" checkbox items
// (Amadeus#10). A missing daily note, or one with no Sıradaki section, both
// report an empty list - not every day has one, that's normal.
func handleVaultDailyTasks(w http.ResponseWriter, req *http.Request, mem *MemoryDeps) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	if mem.VaultReader == nil {
		writeJSON(w, http.StatusOK, []vaulttasks.DailyTask{})
		return
	}

	note, err := mem.VaultReader.Get(dailyNotePath(time.Now()))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSON(w, http.StatusOK, []vaulttasks.DailyTask{})
			return
		}
		writeError(w, http.StatusInternalServerError, "read daily note: "+err.Error())
		return
	}

	tasks := vaulttasks.ParseDailyTasks(note.Body)
	if tasks == nil {
		tasks = []vaulttasks.DailyTask{}
	}
	writeJSON(w, http.StatusOK, tasks)
}

// handleVaultTaskComplete proposes marking one vault checkbox item done
// (Amadeus#10). Nothing is written here - it only re-locates the item by
// id (re-parsing the live note, so a stale id from a client's cached list
// fails cleanly instead of matching the wrong line) and queues a
// KindVaultTaskComplete proposal. The actual edit happens only on approval,
// in handleMemoryDecide.
func handleVaultTaskComplete(w http.ResponseWriter, req *http.Request, mem *MemoryDeps) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	if mem.VaultReader == nil {
		writeError(w, http.StatusInternalServerError, "vault not configured")
		return
	}

	var body vaultTaskCompleteRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if body.ID == "" {
		writeError(w, http.StatusBadRequest, "id is required")
		return
	}

	var path, rawLine string
	switch body.Source {
	case "kanban":
		note, err := mem.VaultReader.Get(boardPath)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "read board: "+err.Error())
			return
		}
		path = boardPath
		found := false
		for _, it := range vaulttasks.ParseKanban(note.Body, "[[Projects/Amadeus]]") {
			if it.ID == body.ID {
				rawLine, found = it.RawLine, true
				break
			}
		}
		if !found {
			writeError(w, http.StatusNotFound, "kanban item not found: "+body.ID)
			return
		}
	case "daily":
		path = dailyNotePath(time.Now())
		note, err := mem.VaultReader.Get(path)
		if err != nil {
			writeError(w, http.StatusNotFound, "daily note not found: "+err.Error())
			return
		}
		found := false
		for _, tsk := range vaulttasks.ParseDailyTasks(note.Body) {
			if tsk.ID == body.ID {
				rawLine, found = tsk.RawLine, true
				break
			}
		}
		if !found {
			writeError(w, http.StatusNotFound, "daily task not found: "+body.ID)
			return
		}
	default:
		writeError(w, http.StatusBadRequest, "source must be 'kanban' or 'daily'")
		return
	}

	completedLine := strings.Replace(rawLine, "- [ ]", "- [x]", 1)
	payload, err := json.Marshal(vaultTaskCompletePayload{Path: path, OriginalLine: rawLine, CompletedLine: completedLine})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	id, err := mem.Queue.Propose(approval.KindVaultTaskComplete, string(payload))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, vaultTaskCompleteResponse{ProposalID: id, Status: "pending"})
}

// handleOrchestrateGone answers every /v1/orchestrate* request with 410 -
// internal/orchestrator and Amadeus#8's fixed CEO/Coder/QA loop are gone
// (Amadeus#21), replaced by rooms. A caller still pointed at the old
// contract gets an unambiguous "removed, use something else" rather than a
// generic 404 that reads like a typo'd URL or a server that never had this
// route.
func handleOrchestrateGone(w http.ResponseWriter, req *http.Request) {
	writeError(w, http.StatusGone,
		"kaldırıldı (Amadeus#21) - POST /v1/rooms, GET /v1/rooms/{room_id} ve "+
			"POST /v1/rooms/{room_id}/close kullanın")
}

// handleRoomList serves GET /v1/rooms - every room, most recently created
// first (Amadeus#21 R6a). Before this a room's id was only discoverable by
// already knowing it (the response of the POST that created it, or being a
// participant); the dashboard sidebar needs to find rooms it was never told
// about directly, the same way GET /v1/agents lets it discover agents.
// rooms being nil/not-ready answers an empty array rather than an error -
// the same "not configured yet" convention handleAgentsCollection uses for
// a nil agentTable.
func handleRoomList(w http.ResponseWriter, req *http.Request, rooms *RoomsDeps) {
	if !rooms.ready() {
		writeJSON(w, http.StatusOK, []roomResponse{})
		return
	}
	rms, err := rooms.Store.ListRooms(req.Context(), 0)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]roomResponse, 0, len(rms))
	for _, rm := range rms {
		participants, err := rooms.Store.Participants(req.Context(), rm.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		lastMsg, lastMsgFound, err := rooms.Store.LastMessage(req.Context(), rm.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		response, err := roomResponseWithActivity(req.Context(), rooms, rm, participants, lastMsg, lastMsgFound)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, response)
	}
	writeJSON(w, http.StatusOK, out)
}

// handleRoomCreate validates a POST /v1/rooms body, resolves a worktree
// (reusing body.WorkDir when given - a paused task's continuation - or
// creating a fresh one under rooms.WorktreeBaseDir when body.RepoDir is given
// instead), then creates the room with target_agent_id as its first
// participant. A group can omit Task so callers can invite its initial
// members before posting; a supplied group task uses the shared mention
// dispatch path and also queues the manager. Subagent rooms still require and
// dispatch their task directly through H2's durable queue.
func handleRoomCreate(w http.ResponseWriter, req *http.Request, rooms *RoomsDeps, allowedWorkdirRoots []string) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	var body roomCreateRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if body.Attachments != nil {
		writeError(w, http.StatusBadRequest, "room/group chat attachments are not supported")
		return
	}
	if !rooms.ready() {
		writeError(w, http.StatusServiceUnavailable, "odalar yapılandırılmamış (harness devre dışı)")
		return
	}
	if body.TargetAgentID == "" {
		writeError(w, http.StatusBadRequest, "target_agent_id is required")
		return
	}
	if body.Kind == "" {
		body.Kind = room.KindSubagent
	}
	if body.Kind != room.KindGroup && body.Kind != room.KindSubagent {
		writeError(w, http.StatusBadRequest, "kind must be group or subagent")
		return
	}
	if body.Kind != room.KindGroup && strings.TrimSpace(body.Task) == "" {
		writeError(w, http.StatusBadRequest, "task is required")
		return
	}
	if body.WorkDir == "" && body.RepoDir == "" {
		writeError(w, http.StatusBadRequest, "one of work_dir (continue a paused task) or repo_dir (start a fresh one) is required")
		return
	}
	if rooms.Agents != nil {
		if target, ok := rooms.Agents.Resolve(body.TargetAgentID); !ok {
			writeError(w, http.StatusBadRequest, "unknown target_agent_id: "+body.TargetAgentID)
			return
		} else if body.Kind == room.KindGroup && target.Disabled {
			writeError(w, http.StatusBadRequest, "disabled target_agent_id: "+body.TargetAgentID)
			return
		}
	}

	roomID := body.RoomID
	if roomID == "" {
		roomID = room.NewID()
	}
	workDir := expandHome(body.WorkDir)
	if workDir == "" {
		path, err := worktree.Create(body.RepoDir, rooms.WorktreeBaseDir, "room-"+roomID, "HEAD")
		if err != nil {
			writeError(w, http.StatusInternalServerError, "worktree create failed: "+err.Error())
			return
		}
		workDir = path
	} else if !worktree.Exists(workDir) {
		writeError(w, http.StatusBadRequest, "work_dir does not exist: "+workDir)
		return
	}
	workDir, err := validateWorkdir(workDir, allowedWorkdirRoots)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	targetSession := room.SessionIDFor(roomID, body.TargetAgentID)
	if body.Kind == room.KindGroup {
		_, err = rooms.Store.CreateRoomWithKind(req.Context(), roomID, body.TargetAgentID, targetSession, workDir, rooms.MaxTurns, rooms.MaxCostUSD, room.KindGroup)
	} else {
		_, err = rooms.Store.CreateRoom(req.Context(), roomID, body.TargetAgentID, targetSession, workDir, rooms.MaxTurns, rooms.MaxCostUSD)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "room create failed: "+err.Error())
		return
	}
	prompt := body.Task
	preApproved := body.PreApproved
	var startFailure string
	var unknownMentions, dispatchFailed []string
	if body.Kind == room.KindGroup {
		if _, err := rooms.Store.SystemMessage(req.Context(), roomID, room.CallerUser, "group_created"); err != nil {
			writeError(w, http.StatusInternalServerError, "group created but its opening event could not be recorded: "+err.Error())
			return
		}
		preApproved = nil
		if strings.TrimSpace(body.Task) != "" {
			result, err := tools.PostToRoomAndDispatchWithAgents(req.Context(), rooms.Store, rooms.Dispatcher,
				rooms.ResponderSelector, rooms.Agents, roomID, room.CallerUser, workDir, body.Task, body.TargetAgentID)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "grup açılış iletisi kaydedilemedi: "+err.Error())
				return
			}
			unknownMentions, dispatchFailed = result.Unknown, result.DispatchFailed
			if dispatchErr, ok := result.DispatchErrors[body.TargetAgentID]; ok {
				startFailure = dispatchErr
				if _, recordErr := rooms.Store.SystemMessage(req.Context(), roomID, room.CallerUser, "group_start_failed:"+body.TargetAgentID); recordErr != nil {
					writeError(w, http.StatusInternalServerError, "grup oluşturuldu ama yönetici başlatılamadı ve durum kaydedilemedi: "+recordErr.Error())
					return
				}
			}
		}
	} else if err := rooms.Dispatcher.Dispatch(req.Context(), body.TargetAgentID, targetSession, workDir, prompt, preApproved); err != nil {
		// The room itself was created and is a real, queryable/closeable
		// record (GET/DELETE /v1/rooms/{room_id}) even though its first turn
		// failed to schedule - unlike the old orchestrate handler's
		// goroutine, there is no in-flight state to roll back here.
		writeError(w, http.StatusInternalServerError, "room created but its first turn could not be scheduled: "+err.Error())
		return
	}

	rm, err := rooms.Store.Get(req.Context(), roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	participants, err := rooms.Store.Participants(req.Context(), roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	lastMsg, lastMsgFound, err := rooms.Store.LastMessage(req.Context(), roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	response, err := roomResponseWithActivity(req.Context(), rooms, rm, participants, lastMsg, lastMsgFound)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	response.StartError = startFailure
	response.UnknownMentions = unknownMentions
	response.DispatchFailed = dispatchFailed
	writeJSON(w, http.StatusOK, response)
}

// handleRoomStatus serves a room's current state - read by the desktop app's
// group chat screen. It was introduced for the retired Electron task poller
// (task-poller.js), which polled it instead of blocking on the original POST,
// the same role GET /v1/orchestrate/{session_id} used to play; the gateway's
// task runner now reaches rooms in-process (taskrunner_rooms.go).
func handleRoomStatus(w http.ResponseWriter, req *http.Request, rooms *RoomsDeps) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	if !rooms.ready() {
		writeError(w, http.StatusServiceUnavailable, "odalar yapılandırılmamış (harness devre dışı)")
		return
	}
	roomID := req.PathValue("room_id")
	rm, err := rooms.Store.Get(req.Context(), roomID)
	if errors.Is(err, room.ErrRoomNotFound) {
		writeError(w, http.StatusNotFound, "no room tracked for room_id "+roomID)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	participants, err := rooms.Store.Participants(req.Context(), roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	lastMsg, lastMsgFound, err := rooms.Store.LastMessage(req.Context(), roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeRoomResponseWithActivity(w, req, rooms, http.StatusOK, rm, participants, lastMsg, lastMsgFound)
}

// handleRoomClose hard-closes a room on the user's behalf (room.CallerUser -
// the same authorization CloseRoom already gives a room's own creator agent,
// Amadeus#21 Acceptance Criteria #4). Unlike Amadeus#8's cancel, there is no
// "cancel_requested but not observed yet" state to report: CloseRoom's write
// is synchronous and either lands or returns an error, no polling needed.
func handleRoomClose(w http.ResponseWriter, req *http.Request, rooms *RoomsDeps, harness *HarnessDeps) {
	if !rooms.ready() {
		writeError(w, http.StatusServiceUnavailable, "odalar yapılandırılmamış (harness devre dışı)")
		return
	}
	roomID := req.PathValue("room_id")
	if err := rooms.Store.CloseRoom(req.Context(), roomID, room.CallerUser, ""); err != nil {
		if errors.Is(err, room.ErrRoomNotFound) {
			writeError(w, http.StatusNotFound, "no room tracked for room_id "+roomID)
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The room is closed: the merged, clean worktrees of its workers can go (the
	// ones that cannot yet are left to the hourly sweep).
	harness.cleanupRoomWorkspacesAsync(roomID)
	rm, err := rooms.Store.Get(req.Context(), roomID)
	if err != nil {
		if errors.Is(err, room.ErrRoomNotFound) {
			writeError(w, http.StatusNotFound, "no room tracked for room_id "+roomID)
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	participants, err := rooms.Store.Participants(req.Context(), roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	lastMsg, lastMsgFound, err := rooms.Store.LastMessage(req.Context(), roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeRoomResponseWithActivity(w, req, rooms, http.StatusOK, rm, participants, lastMsg, lastMsgFound)
}

const roomStillOpenText = "açık bir grup sohbeti silinemez, önce kapatın"

func handleRoomDelete(w http.ResponseWriter, req *http.Request, rooms *RoomsDeps, attachments *AttachmentStore, harness *HarnessDeps) {
	if !rooms.ready() {
		writeError(w, http.StatusServiceUnavailable, "odalar yapılandırılmamış (harness devre dışı)")
		return
	}
	roomID := req.PathValue("room_id")
	rm, err := rooms.Store.Get(req.Context(), roomID)
	if errors.Is(err, room.ErrRoomNotFound) {
		writeError(w, http.StatusNotFound, "no room tracked for room_id "+roomID)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if rm.Kind == room.KindGroup {
		agentName, running, err := runningGroupAgent(req.Context(), rooms, roomID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if running {
			writeError(w, http.StatusConflict, "Çalışan bot var: "+agentName)
			return
		}
	}
	participants, err := rooms.Store.Participants(req.Context(), roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if rm.Status == room.StatusOpen {
		// Before anything of the room is touched; DeleteRoom asks again.
		writeError(w, http.StatusConflict, roomStillOpenText)
		return
	}
	// From here on nothing is delivered from the room, whatever still runs in
	// it (subagent_room_delete.go).
	removal := harness.beginRoomRemoval(roomID)
	defer removal.end()
	if rm.Kind == room.KindSubagent {
		harness.stopRoomTurns(req.Context(), roomID, participants)
	}
	removal.settle()
	if err := rooms.Store.DeleteRoom(req.Context(), roomID); err != nil {
		if errors.Is(err, room.ErrRoomStillOpen) {
			writeError(w, http.StatusConflict, roomStillOpenText)
			return
		}
		if errors.Is(err, room.ErrRoomNotFound) {
			writeError(w, http.StatusNotFound, "no room tracked for room_id "+roomID)
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// What its sub-agents handed to the person goes with the room (H7.3e-1a);
	// the main chat's own does not. The room is gone either way: what could not
	// be removed goes by the store's own rules (attachments_sent.go).
	if attachments != nil {
		var sessions []string
		for _, p := range participants {
			if !room.IsChatBridgeSessionID(p.SessionID) {
				sessions = append(sessions, p.SessionID)
			}
		}
		if err := attachments.ReleaseSessions(sessions); err != nil {
			log.Printf("httpapi: %s odasının gönderilmiş dosyaları silinemedi: %v", roomID, err)
		}
	}
	if harness != nil && harness.Engine != nil && harness.Engine.Browser != nil && harness.Engine.Browser.Service != nil {
		for _, p := range participants {
			if !room.IsChatBridgeSessionID(p.SessionID) { // its browser page (H9.1f)
				harness.Engine.Browser.Service.Drop(p.SessionID)
			}
		}
	}
	if harness != nil && harness.Engine != nil && harness.Engine.Computer != nil && harness.Engine.Computer.Service != nil {
		for _, p := range participants {
			if !room.IsChatBridgeSessionID(p.SessionID) {
				harness.Engine.Computer.Service.Drop(p.SessionID)
			}
		}
	}
	removal.end()
	// Its workers' turns were stopped above (and committed by their own ends):
	// the merged, clean worktrees go; the rest wait for the sweep, which keeps
	// them with the room's records.
	harness.cleanupRoomWorkspacesAsync(roomID)
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func runningGroupAgent(ctx context.Context, rooms *RoomsDeps, roomID string) (string, bool, error) {
	if rooms.Events == nil {
		return "", false, errors.New("grup sohbeti çalışma durumu yapılandırılmamış")
	}
	participants, err := rooms.Store.Participants(ctx, roomID)
	if err != nil {
		return "", false, err
	}
	for _, participant := range participants {
		_, found, err := rooms.Events.ActiveCommand(ctx, participant.SessionID)
		if err != nil {
			return "", false, err
		}
		if !found {
			continue
		}
		name := participant.AgentID
		if rooms.Agents != nil {
			if agent, found := rooms.Agents.Resolve(participant.AgentID); found && strings.TrimSpace(agent.Name) != "" {
				name = agent.Name
			}
		}
		return name, true, nil
	}
	return "", false, nil
}

// roomMessageView is one entry in GET /v1/rooms/{room_id}/messages's
// "messages" array - room.Message over the wire.
type roomMessageView struct {
	Seq        int                 `json:"seq"`
	AgentID    string              `json:"agent_id"`
	Type       string              `json:"type"`
	Content    string              `json:"content"`
	Mentions   []string            `json:"mentions,omitempty"`
	TurnID     string              `json:"turn_id,omitempty"`
	Files      []filechange.Change `json:"files,omitempty"`
	FilesReady bool                `json:"files_ready"`
	CreatedAt  time.Time           `json:"created_at"`
	// Delivery is what an agent handed to the person, on a message of a delivery
	// type (room/deliveries.go): the stream event of the same name, source
	// included. Its files are the ones sent; Files above are changed ones.
	Delivery json.RawMessage `json:"delivery,omitempty"`
}

// handleRoomMessages serves a room's transcript (Amadeus#21 R6a) - the room
// equivalent of GET /v1/harness/events?session_id=...&after_seq=..., reusing
// the exact same after_seq/limit cursor convention (parseReplayCursor/
// parseReplayLimit, harness.go) so the dashboard's live-polling code can
// share its approach between a single session and a room. after_seq=0 (the
// default) returns the whole transcript from the start; a caller tracking
// its own last-seen seq passes that value to fetch only what's new.
func handleRoomMessages(w http.ResponseWriter, req *http.Request, rooms *RoomsDeps) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	if !rooms.ready() {
		writeError(w, http.StatusServiceUnavailable, "odalar yapılandırılmamış (harness devre dışı)")
		return
	}
	roomID := req.PathValue("room_id")
	query := req.URL.Query()
	afterSeq, err := parseReplayCursor(query.Get("after_seq"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	limit, err := parseReplayLimit(query.Get("limit"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	msgs, err := rooms.Store.Messages(req.Context(), roomID, int(afterSeq), limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out, err := roomMessagesWithFileChanges(req.Context(), rooms, roomID, msgs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": out})
}

// roomPostMessageRequest is POST /v1/rooms/{room_id}/messages' body
// (Amadeus#21 R6b) - the dashboard user's own message into an open room.
type roomPostMessageRequest struct {
	Message     string          `json:"message"`
	DispatchTo  []string        `json:"dispatch_to,omitempty"`
	Attachments json.RawMessage `json:"attachments,omitempty"`
	// ClientMessageID makes a retry of the same message harmless: every attempt of
	// one message carries the same id, and the gateway answers a repeat with the
	// first attempt's reply instead of posting and dispatching again.
	ClientMessageID string `json:"client_message_id,omitempty"`
}

// roomPostMessageResponse mirrors tools.PostToRoomResult over the wire -
// unknown_mentions/dispatch_failed let the dashboard show the exact same
// partial-failure detail SendMessage's own tool result already surfaces to
// an agent, rather than a bare 200 that hides it.
type roomPostMessageResponse struct {
	Seq             int      `json:"seq"`
	DeliveredToChat []string `json:"delivered_to_chat,omitempty"`
	UnknownMentions []string `json:"unknown_mentions,omitempty"`
	DispatchFailed  []string `json:"dispatch_failed,omitempty"`
	SystemSelected  []string `json:"system_selected,omitempty"`
	// NoMentions (OA-11, 2026-09-13 audit) is true when the message named no
	// @agent_id at all - the dashboard's real, observed incident: a user
	// posted a question with no mention, got a bare 200, and waited on a
	// reply nobody was ever dispatched to produce.
	NoMentions bool `json:"no_mentions,omitempty"`
	// Replayed is true when this reply is the stored answer to an earlier attempt
	// with the same client_message_id (nothing was posted this time).
	Replayed bool `json:"replayed,omitempty"`
}

// handleRoomPostMessage lets the dashboard's own user (room.CallerUser, not
// an agent) post into an open room (Amadeus#21 R6b) - the human-authored
// counterpart to the SendMessage tool an agent calls from inside its own
// turn. Both paths share tools.PostToRoomAndDispatch, so a user's @mention
// parses, auto-revives a departed participant, and dispatches the mentioned
// agent's next turn exactly the way an agent's own SendMessage call would.
// dispatch_to adds selected recipients for group creation without changing
// the message text.
func handleRoomPostMessage(w http.ResponseWriter, req *http.Request, rooms *RoomsDeps) {
	roomID := req.PathValue("room_id")
	var body roomPostMessageRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if body.Attachments != nil {
		writeError(w, http.StatusBadRequest, "room/group chat attachments are not supported")
		return
	}
	if !rooms.ready() {
		writeError(w, http.StatusServiceUnavailable, "odalar yapılandırılmamış (harness devre dışı)")
		return
	}
	if strings.TrimSpace(body.Message) == "" {
		writeError(w, http.StatusBadRequest, "message is required")
		return
	}

	rm, err := rooms.Store.Get(req.Context(), roomID)
	if errors.Is(err, room.ErrRoomNotFound) {
		writeError(w, http.StatusNotFound, "no room tracked for room_id "+roomID)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	clientMessageID := strings.TrimSpace(body.ClientMessageID)
	if len(clientMessageID) > maxClientMessageIDLength {
		writeError(w, http.StatusBadRequest, "client_message_id too long")
		return
	}
	replayKey := ""
	if clientMessageID != "" {
		replayKey = roomID + "\x00" + clientMessageID
		owner, replay, err := roomPostReplays.begin(req.Context(), replayKey, roomPostFingerprint(body.Message, body.DispatchTo))
		switch {
		case errors.Is(err, errClientMessageIDReused):
			writeError(w, http.StatusConflict, err.Error())
			return
		case err != nil:
			writeError(w, http.StatusServiceUnavailable, "aynı mesajın ilk gönderimi sürüyor, biraz sonra tekrar deneyin")
			return
		case !owner:
			again := *replay
			again.Replayed = true
			writeJSON(w, http.StatusOK, again)
			return
		}
	}

	result, err := tools.PostToRoomAndDispatchWithAgents(req.Context(), rooms.Store, rooms.Dispatcher, rooms.ResponderSelector, rooms.Agents, roomID, room.CallerUser, rm.WorkDir, body.Message, body.DispatchTo...)
	if err != nil {
		if replayKey != "" {
			roomPostReplays.finish(replayKey, nil)
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	response := roomPostMessageResponse{
		Seq: result.Seq, DeliveredToChat: result.DeliveredToChat,
		UnknownMentions: result.Unknown, DispatchFailed: result.DispatchFailed,
		SystemSelected: result.SystemSelected, NoMentions: result.NoMentions,
	}
	if replayKey != "" {
		roomPostReplays.finish(replayKey, &response)
	}
	writeJSON(w, http.StatusOK, response)
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, errorResponse{Error: message})
}

// planDirOf is where an account's Claude CLI keeps its plan files: the plans
// directory of the same config dir the CLI is started with.
func planDirOf(accountAuth *AccountAuthDeps) func(accounts.Account) string {
	base := accounts.DefaultConfigBaseDir
	if accountAuth != nil {
		base = accountAuth.ConfigBaseDir
	}
	return func(account accounts.Account) string {
		dir, err := accounts.ResolveConfigDir(base, account)
		if err != nil {
			return ""
		}
		return filepath.Join(dir.Path, "plans")
	}
}
