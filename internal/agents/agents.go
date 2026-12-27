// Package agents maps a user-defined agent identity (name + persona + task
// description + brand) to the brand/extra CLI args it should run with. It is
// deliberately independent of internal/roles: a role is a fixed orchestration
// slot (ceo/coder/qa), while an agent is a free-form, user-specific identity
// - two agents can share the same task description at different model power
// (e.g. Hera vs Hades, both QA, different brand/model).
package agents

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// EngineMode selects how an agent's turns are actually executed (Amadeus#20).
//
// The three modes differ in where the tool loop runs, not in what the agent
// can do - all three use the same tool set, the same approval gate and the
// same receipts:
//
//   - EngineCLI: today's behavior. The wrapped CLI owns the loop and its own
//     tools; Amadeus routes, records and fails over around it.
//   - EngineNative: Amadeus owns the loop and calls the model's HTTP API
//     directly. Needs an account whose credential can be presented over HTTP
//     (accounts.Account.SupportsNativeEngine).
//   - EngineBridge: the CLI owns the loop but its tools come from Amadeus over
//     MCP. This is how a Claude Pro subscription still gets the approval gate
//     and tool-level receipts, since its credential cannot be used natively.
type EngineMode string

// ApprovalMode controls the shared native/MCP permission gate. Empty keeps
// older YAML and cache entries in the default ask mode.
type ApprovalMode string

const (
	ApprovalModeAsk       ApprovalMode = "ask"
	ApprovalModeAutoRisky ApprovalMode = "auto_risky"
	ApprovalModeFullAuto  ApprovalMode = "full_auto"
)

func ValidApprovalMode(mode ApprovalMode) bool {
	return mode == "" || mode == ApprovalModeAsk || mode == ApprovalModeAutoRisky || mode == ApprovalModeFullAuto
}

func (a Agent) EffectiveApprovalMode() ApprovalMode {
	if a.ApprovalMode == "" {
		return ApprovalModeAsk
	}
	return a.ApprovalMode
}

const (
	// EngineAuto is the zero value: derive the engine from the account that
	// ends up serving the request. Every agent written before Amadeus#20 is
	// this, and derivation preserves their behavior.
	EngineAuto EngineMode = ""
	// EngineCLI runs the wrapped CLI, unchanged.
	EngineCLI EngineMode = "cli"
	// EngineNative runs Amadeus's own loop against the provider's API.
	EngineNative EngineMode = "native"
	// EngineBridge runs the CLI with Amadeus's tools attached over MCP.
	EngineBridge EngineMode = "bridge"
)

// ValidEngine reports whether m is a mode this build understands. Used by the
// HTTP layer to reject a typo at write time rather than at run time, where it
// would surface as an agent that silently keeps using the old engine.
func ValidEngine(m EngineMode) bool {
	switch m {
	case EngineAuto, EngineCLI, EngineNative, EngineBridge:
		return true
	default:
		return false
	}
}

// AgentType classifies an agent's place in a multi-agent hierarchy (agent
// screen redesign, 2026-09-11 - a ChatGPT-drafted spec the owner reviewed and
// approved). Persisted preference only: nothing in this codebase branches on
// it yet. It exists so routing/scoring can read it once that exists, the same
// persistence-first shape as EngineMode had before Amadeus#20 gave it a
// runtime meaning.
type AgentType string

const (
	AgentTypeAuto         AgentType = ""
	AgentTypeOrchestrator AgentType = "orchestrator"
	AgentTypeSpecialist   AgentType = "specialist"
	AgentTypeWorker       AgentType = "worker"
	AgentTypeUtility      AgentType = "utility"
)

// ValidAgentType reports whether t is a type this build understands.
func ValidAgentType(t AgentType) bool {
	switch t {
	case AgentTypeAuto, AgentTypeOrchestrator, AgentTypeSpecialist, AgentTypeWorker, AgentTypeUtility:
		return true
	default:
		return false
	}
}

// FilesystemAccess is the declared scope of file access an agent's turns are
// meant to have.
//
// Enforced since OA-03 Faz C (2026-09-14): internal/harness/engine.BuildBridge
// picks the tool registry variant from this field - None/ReadOnly actually
// remove Write/Edit/bash (and, for None, every filesystem/web tool)
// from what the agent can call, not just what it is told to. Full is not yet
// distinct from WorkspaceRW (no real "unconfined" mode exists), and
// WorkspaceRW is what the pre-existing "--permission-mode acceptEdits" CLI
// flag (a checkbox before this field existed) now maps onto - both fall back
// to the full registry, the same behavior every pre-Faz-C agent already had.
type FilesystemAccess string

const (
	FilesystemAccessAuto        FilesystemAccess = ""
	FilesystemAccessNone        FilesystemAccess = "none"
	FilesystemAccessReadOnly    FilesystemAccess = "read_only"
	FilesystemAccessWorkspaceRW FilesystemAccess = "workspace_rw"
	FilesystemAccessFull        FilesystemAccess = "full"
)

// ValidFilesystemAccess reports whether f is a scope this build understands.
func ValidFilesystemAccess(f FilesystemAccess) bool {
	switch f {
	case FilesystemAccessAuto, FilesystemAccessNone, FilesystemAccessReadOnly, FilesystemAccessWorkspaceRW, FilesystemAccessFull:
		return true
	default:
		return false
	}
}

// WorkspaceMode is the declared isolation an agent's turns are meant to run
// under. Persisted preference only - no worktree is actually created from
// this field yet; that is internal/harness/engine's job, later.
type WorkspaceMode string

const (
	WorkspaceModeAuto             WorkspaceMode = ""
	WorkspaceModeNone             WorkspaceMode = "none"
	WorkspaceModeShared           WorkspaceMode = "shared"
	WorkspaceModeIsolatedWorktree WorkspaceMode = "isolated_worktree"
	WorkspaceModeTemporary        WorkspaceMode = "temporary"
	WorkspaceModeReadOnly         WorkspaceMode = "read_only"
)

// ValidWorkspaceMode reports whether m is a mode this build understands.
func ValidWorkspaceMode(m WorkspaceMode) bool {
	switch m {
	case WorkspaceModeAuto, WorkspaceModeNone, WorkspaceModeShared, WorkspaceModeIsolatedWorktree, WorkspaceModeTemporary, WorkspaceModeReadOnly:
		return true
	default:
		return false
	}
}

// MemoryWritePolicy is how an agent's own exchanges are meant to reach
// long-term memory. Provider-independent by design - it names no backend.
// "none" is enforced since H4.1c: the agent's sessions get a read-only Memory
// tool (internal/harness/engine). "propose" and "direct" (and the unset
// value) still write directly - nothing routes a write through "propose" yet
// (H4.2).
type MemoryWritePolicy string

const (
	MemoryWritePolicyAuto    MemoryWritePolicy = ""
	MemoryWritePolicyNone    MemoryWritePolicy = "none"
	MemoryWritePolicyPropose MemoryWritePolicy = "propose"
	MemoryWritePolicyDirect  MemoryWritePolicy = "direct"
)

// ValidMemoryWritePolicy reports whether p is a policy this build understands.
func ValidMemoryWritePolicy(p MemoryWritePolicy) bool {
	switch p {
	case MemoryWritePolicyAuto, MemoryWritePolicyNone, MemoryWritePolicyPropose, MemoryWritePolicyDirect:
		return true
	default:
		return false
	}
}

// Delegation controls whether this agent may hand work to another configured
// agent, and if so, which ones by id. Room invitations enforce saved policies;
// the legacy zero value remains permissive until a policy is saved.
type Delegation struct {
	// Configured preserves an explicitly saved false while legacy zero values stay permissive.
	Configured    bool     `yaml:"configured,omitempty"`
	Enabled       bool     `yaml:"enabled,omitempty"`
	AllowedAgents []string `yaml:"allowed_agents,omitempty"`
	// MaxDepth bounds how many hops a delegation chain may take (e.g. Amadeus
	// -> Coder -> Reviewer is depth 2). Persisted preference only - nothing
	// counts delegation depth yet, since delegation itself isn't wired
	// (Pass 2).
	MaxDepth int `yaml:"max_depth,omitempty"`
}

// Memory declares which memory scopes this agent may read and how its own
// exchanges are meant to be written back. Provider-independent by design
// (Mem0 was retired 2026-09-19, Amadeus#23 - Memory is the only memory
// policy field left on Agent).
type Memory struct {
	ReadScopes  []string          `yaml:"read_scopes,omitempty"`
	WritePolicy MemoryWritePolicy `yaml:"write_policy,omitempty"`
	// Isolated keeps the shared memory layer (MEMORY.md and USER.md) away
	// from the agent's sessions: not in the memory block, not in the Memory
	// tool (H4.1c). Its own agent layer and the chat project's layer stay.
	// Enforced by the session's memory view (internal/harness/engine), so it
	// is deliberately not part of the prompt's declared-policy line. omitempty:
	// an agent that is not isolated writes the cache as before, and an older
	// gateway reading a newer cache ignores the key.
	Isolated bool `yaml:"isolated,omitempty"`
}

// Agent is one configured identity's routing target plus display metadata.
type Agent struct {
	ID      string `yaml:"id"`
	Name    string `yaml:"name"`    // display name, e.g. "Hera"
	Persona string `yaml:"persona"` // free text - tone/personality
	Task    string `yaml:"task"`    // free text - what this agent is for
	Brand   string `yaml:"brand"`   // e.g. "claude", "codex" - matches accounts.Account.Brand
	// UserProfile is attached only to the invocation copy by the Router. It
	// must never become part of the persisted agent roster or API response.
	UserProfile *UserProfile `yaml:"-" json:"-"`
	// AccountID, if set, pins this agent to one specific accounts.Account.ID
	// as the router's first candidate - takes priority over Brand-based
	// selection (Amadeus#14). Lets an agent target one particular local
	// model even when other accounts share the same Brand (e.g. a second
	// Ollama model added later). Falls through to normal Brand-tier
	// candidates if the pinned account doesn't exist, isn't active, or is
	// in cooldown - never a hard failure on its own.
	AccountID string   `yaml:"account_id,omitempty"`
	ExtraArgs []string `yaml:"extra_args,omitempty"` // appended to the CLI invocation, e.g. ["--model", "opus"]
	// AllowLocalFallback permits this agent's requests to land on a
	// Local-marked account (accounts.Account.Local) in the router's generic
	// any-active-brand fallback tier, when this agent's own brand/account is
	// unavailable (Amadeus#14). Default false: local accounts are opt-in per
	// agent, not automatic - an agent whose own Brand IS a local brand
	// (direct target, not fallback) is unaffected by this gate.
	AllowLocalFallback bool `yaml:"allow_local_fallback,omitempty"`
	// SkillIDs are internal/skills.Skill ids assigned to this agent
	// (Amadeus#13, dashboard-backend's agent_skills table) - resolved into
	// brand-specific CLI args (--plugin-dir/--mcp-config for claude,
	// --profile for codex) by router.resolveBrandAndArgs, not stored as
	// ExtraArgs directly since the resolution depends on a skill's live
	// materialized path, not a static string.
	SkillIDs []string `yaml:"skill_ids,omitempty"`
	// Engine pins how this agent's turns run (Amadeus#20). Empty means derive
	// it from the serving account - see EffectiveEngine. An explicit value
	// always wins, so an agent can be moved onto the native engine (or held
	// back on the CLI) without touching its account.
	//
	// This field must round-trip through every write path. Dropping it on a
	// PUT would silently move an agent back to a different engine, which is
	// the same failure shape as the 2026-09-01 bug where a PUT erased
	// account_id and the permission flags.
	Engine       EngineMode   `yaml:"engine,omitempty"`
	ApprovalMode ApprovalMode `yaml:"approval_mode,omitempty" json:"approval_mode,omitempty"`
	// Type, FilesystemAccess, WorkspaceMode, Delegation, Memory and SecretIDs
	// (agent screen redesign, 2026-09-11) were all persisted-preference-only
	// when this slice was written - FilesystemAccess has since gained real
	// enforcement (OA-03 Faz C); see each type's own doc for the others'
	// current status. Recorded here so the round-trip contract from
	// Amadeus#20 (must survive every write path, or a PUT silently reverts an
	// agent's settings) applies to them from the start rather than being
	// retrofitted later - OA-04 (2026-09-14) found the dashboard-bootstrap
	// path had exactly this failure for nearly every field here.
	Type             AgentType        `yaml:"type,omitempty"`
	FilesystemAccess FilesystemAccess `yaml:"filesystem_access,omitempty"`
	WorkspaceMode    WorkspaceMode    `yaml:"workspace_mode,omitempty"`
	Delegation       Delegation       `yaml:"delegation,omitempty"`
	Memory           Memory           `yaml:"memory,omitempty"`
	// SecretIDs names the secrets (by identifier only, never by value) this
	// agent's turns may resolve. Nothing reads this yet
	// (internal/harness/tools/exec.go still does not scope subprocess env by
	// it) - it must never be interpolated into Persona/Task text once
	// something does.
	SecretIDs []string `yaml:"secret_ids,omitempty"`
	// Disabled takes an agent out of routing without deleting it - checked by
	// router.resolveBrandAndArgs (2026-09-11 agent-screen Pass 3). Stored as
	// "Disabled", not "Enabled": the zero value (false) must mean "active", so
	// every agent written before this field existed keeps working without a
	// migration/backfill. The dashboard UI shows it inverted, as an "Enabled"
	// checkbox.
	Disabled bool `yaml:"disabled,omitempty"`
	// Model, if set, becomes a `--model <value>` CLI argument for claude/codex
	// turns (resolveBrandAndArgs) - never for ollama, whose model is the
	// serving Account's own Model field, not the agent's (an ollama-brand
	// agent can route to different accounts, each with its own model, across
	// turns). A native turn takes it only on an OpenAI compatible account
	// (accounts.Account.NativeModel).
	Model string `yaml:"model,omitempty"`
	// TimeoutSeconds/MaxTurns are real per-agent defaults since OA-03 Faz D
	// (2026-09-14): cliexec.resolveTimeout uses TimeoutSeconds over the
	// executor's own DefaultTimeout when set, and engine.Build's
	// effectiveMaxTurns uses MaxTurns the same way when a call does not
	// override it. Both are still just a default a caller can override, not
	// a hard ceiling.
	TimeoutSeconds int `yaml:"timeout_seconds,omitempty"`
	MaxTurns       int `yaml:"max_turns,omitempty"`
}

// EffectiveEngine resolves which engine this agent's turn should use against
// the account that is actually serving it.
//
// Derivation is deliberately conservative: an agent with no explicit choice
// gets the native engine only when the account can genuinely drive it, and
// otherwise keeps today's CLI behavior. Bridge is never derived - it changes
// how tools reach the model, so it is opted into, not inferred. That keeps
// every existing agent behaving exactly as before until someone chooses
// otherwise.
func (a Agent) EffectiveEngine(accountSupportsNative bool) EngineMode {
	if a.Engine != EngineAuto {
		return a.Engine
	}
	if accountSupportsNative {
		return EngineNative
	}
	return EngineCLI
}

// ErrDuplicateID is returned by Add when an agent with the given id already
// exists - callers (POST /v1/agents) map this to HTTP 409.
var ErrDuplicateID = errors.New("agents: id already exists")

// ErrNotFound is returned by Update/Remove when no agent has the given id -
// callers (PUT/DELETE /v1/agents/:id) map this to HTTP 404.
var ErrNotFound = errors.New("agents: id not found")

// Table is the full set of configured agents. Safe for concurrent read and
// write (Amadeus#9: the dashboard adds/updates/removes agents live, without
// a gateway restart) - mirrors router.InstanceTable's mutex pattern. The
// zero value is not usable; construct with New or Load.
type Table struct {
	mu   sync.RWMutex
	byID map[string]Agent
	// order preserves insertion order for List, since map iteration order
	// is random and callers (GET /v1/agents, main.go's startup log) expect
	// a stable, predictable listing.
	order []string
}

const (
	reservedAgentIDPrefix    = "brand:"
	reservedAgentIDSeparator = '~'
)

// New builds an empty, mutable Table - used when no agents.yaml is
// configured but the HTTP write endpoints must still work (Amadeus#9).
func New() *Table {
	return &Table{byID: make(map[string]Agent)}
}

// Load reads and validates an agent table from path, returning a mutable
// Table ready for concurrent use (further Add/Update/Remove calls, e.g. via
// the HTTP API, are independent of what was loaded from disk).
func Load(path string) (*Table, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("agents: read %s: %w", path, err)
	}

	var raw struct {
		Agents []Agent `yaml:"agents"`
	}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("agents: parse %s: %w", path, err)
	}

	t := New()
	for i, a := range raw.Agents {
		if err := validate(a); err != nil {
			if isReservedAgentID(a.ID) {
				log.Printf("agents: skipping invalid entry %d: %v", i, err)
				continue
			}
			return nil, fmt.Errorf("agents: entry %d: %w", i, err)
		}
		if _, dup := t.byID[a.ID]; dup {
			return nil, fmt.Errorf("agents: duplicate id %q", a.ID)
		}
		t.byID[a.ID] = a
		t.order = append(t.order, a.ID)
	}
	return t, nil
}

func validate(a Agent) error {
	if a.ID == "" {
		return errors.New("id is required")
	}
	if isReservedAgentID(a.ID) {
		return fmt.Errorf("%s: brand: öneki ve %q karakteri ajan kimlikleri için ayrılmıştır", a.ID, reservedAgentIDSeparator)
	}
	if a.Name == "" {
		return fmt.Errorf("%s: name is required", a.ID)
	}
	if a.Brand == "" {
		return fmt.Errorf("%s: brand is required", a.ID)
	}
	if !ValidEngine(a.Engine) {
		return fmt.Errorf("%s: bilinmeyen engine %q (cli, native veya bridge)", a.ID, a.Engine)
	}
	if !ValidApprovalMode(a.ApprovalMode) {
		return fmt.Errorf("%s: approval_mode geçersiz (ask, auto_risky veya full_auto olmalı)", a.ID)
	}
	if !ValidAgentType(a.Type) {
		return fmt.Errorf("%s: bilinmeyen type %q (orchestrator, specialist, worker veya utility)", a.ID, a.Type)
	}
	if !ValidFilesystemAccess(a.FilesystemAccess) {
		return fmt.Errorf("%s: bilinmeyen filesystem_access %q (none, read_only, workspace_rw veya full)", a.ID, a.FilesystemAccess)
	}
	if !ValidWorkspaceMode(a.WorkspaceMode) {
		return fmt.Errorf("%s: bilinmeyen workspace_mode %q (shared, isolated_worktree, temporary veya read_only)", a.ID, a.WorkspaceMode)
	}
	if !ValidMemoryWritePolicy(a.Memory.WritePolicy) {
		return fmt.Errorf("%s: bilinmeyen memory.write_policy %q (none, propose veya direct)", a.ID, a.Memory.WritePolicy)
	}
	return nil
}

func isReservedAgentID(id string) bool {
	return strings.HasPrefix(id, reservedAgentIDPrefix) || strings.ContainsRune(id, reservedAgentIDSeparator)
}

// Resolve returns the agent with the given id, if configured.
func (t *Table) Resolve(id string) (Agent, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	a, ok := t.byID[id]
	return a, ok
}

// List returns all configured agents in insertion order. Safe for
// concurrent use; returns a copy, so callers can't mutate the Table's
// internal state through the returned slice.
func (t *Table) List() []Agent {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]Agent, 0, len(t.order))
	for _, id := range t.order {
		out = append(out, t.byID[id])
	}
	return out
}

// Len returns the number of configured agents.
func (t *Table) Len() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.order)
}

// Add registers a new agent. Returns ErrDuplicateID if an entry with this id
// already exists, or a validation error if a required field is missing.
func (t *Table) Add(a Agent) error {
	if err := validate(a); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, dup := t.byID[a.ID]; dup {
		return ErrDuplicateID
	}
	t.byID[a.ID] = a
	t.order = append(t.order, a.ID)
	return nil
}

// Update replaces the agent at id with a. a.ID is forced to id - the id
// itself is immutable through Update, only reachable via Remove+Add.
// Returns ErrNotFound if id isn't configured.
func (t *Table) Update(id string, a Agent) error {
	a.ID = id
	if err := validate(a); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.byID[id]; !ok {
		return ErrNotFound
	}
	t.byID[id] = a
	return nil
}

// Remove deletes the agent at id. Returns ErrNotFound if id isn't
// configured.
func (t *Table) Remove(id string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.byID[id]; !ok {
		return ErrNotFound
	}
	delete(t.byID, id)
	for i, oid := range t.order {
		if oid == id {
			t.order = append(t.order[:i], t.order[i+1:]...)
			break
		}
	}
	return nil
}

// RuntimeContext is the ONE place that turns an Agent's configuration into
// text the model actually sees - used by both EngineNative
// (internal/harness/engine's systemPrompt) and EngineCLI/EngineBridge
// (internal/cliexec's buildArgs), so identity framing never drifts between
// the three (2026-09-11 fix: EngineCLI/EngineBridge previously injected
// nothing at all, so the wrapped claude/codex CLI answered "who are you"
// with its own built-in identity instead of the agent's).
//
// Policy fields (Type/WorkspaceMode/FilesystemAccess/Delegation/Memory) are
// declared intent, not enforcement - Pass 2 (a separate, not-yet-built
// effort) is what actually restricts a tool call. This text only asks the
// model to respect them on a best-effort basis, and says so explicitly so
// the prompt is never mistaken for a security boundary later. SecretIDs is
// deliberately excluded: telling the model which secrets it "may access"
// with no tool that can actually resolve one yet would be a false promise.
func RuntimeContext(a Agent) string {
	profile := UserProfile{}
	if a.UserProfile != nil {
		profile = *a.UserProfile
	}
	return ComposeIdentity(a, profile)
}

func agentRuntimeContext(a Agent) string {
	if a.Name == "" && a.Persona == "" && a.Task == "" {
		return ""
	}
	var b strings.Builder
	if a.Name != "" {
		fmt.Fprintf(&b, "You are operating as %q within the Amadeus "+
			"multi-agent system. When asked who or what you are, answer "+
			"as %s - not as the underlying model, SDK, or CLI that "+
			"executes you. If asked specifically which model/provider is "+
			"running you, you may share that as separate information.\n\n",
			a.Name, a.Name)
	}
	if a.Persona != "" {
		b.WriteString(a.Persona + "\n\n")
	}
	if a.Task != "" {
		fmt.Fprintf(&b, "Responsibilities: %s\n\n", a.Task)
	}
	var declared []string
	if a.Type != "" {
		declared = append(declared, fmt.Sprintf("role type: %s", a.Type))
	}
	if a.WorkspaceMode != "" {
		declared = append(declared, fmt.Sprintf("workspace mode: %s", a.WorkspaceMode))
	}
	if a.FilesystemAccess != "" {
		declared = append(declared, fmt.Sprintf("filesystem access: %s", a.FilesystemAccess))
	}
	if a.Delegation.Enabled && len(a.Delegation.AllowedAgents) > 0 {
		declared = append(declared, fmt.Sprintf("may delegate to: %s", strings.Join(a.Delegation.AllowedAgents, ", ")))
	} else {
		declared = append(declared, "do not delegate to another agent unless explicitly told to")
	}
	if len(a.Memory.ReadScopes) > 0 {
		declared = append(declared, fmt.Sprintf("memory scopes: %s", strings.Join(a.Memory.ReadScopes, ", ")))
	}
	if a.Memory.WritePolicy != "" {
		declared = append(declared, fmt.Sprintf("memory write policy: %s", a.Memory.WritePolicy))
	}
	if len(declared) > 0 {
		fmt.Fprintf(&b, "Declared operating policy (%s).\n"+
			"These declarations describe intended policy, not a runtime-"+
			"enforced boundary - respect them on a best-effort basis and "+
			"do not intentionally act outside them.\n\n",
			strings.Join(declared, "; "))
	}
	// Amadeus#27 6i: same best-effort, stated-not-enforced pattern as the
	// declared-policy paragraph above - a task's final report is read by
	// someone deciding whether to trust and merge it (TaskReview.tsx), so
	// it must never blur "I wrote this" into "I confirmed this works".
	b.WriteString("When you report your final result, distinguish clearly " +
		"between what you WROTE (code/config changed, not yet run), what " +
		"you actually TESTED (ran yourself and observed working), and " +
		"what you could NOT VERIFY in this environment (a different OS, " +
		"a missing local tool or service, no way to exercise the real " +
		"target here). Never imply something was tested when it was only " +
		"written, and never imply something was verified when this " +
		"environment could not actually check it.\n\n")
	return strings.TrimSpace(b.String())
}

// ReplaceAll swaps the whole table for items in one locked step - the
// centre-pull path (Amadeus#27 6a-2): an environment that refetched the
// roster must not expose a half-applied mix of old and new rows to a
// concurrent Resolve/List, nor keep entries the centre has since removed.
// Every item is validated and ids must be unique BEFORE anything changes,
// so an invalid roster leaves the current one untouched. Order is items'
// order, the same contract Load/Add give List.
func (t *Table) ReplaceAll(items []Agent) error {
	byID := make(map[string]Agent, len(items))
	order := make([]string, 0, len(items))
	for _, it := range items {
		if err := validate(it); err != nil {
			return err
		}
		if _, dup := byID[it.ID]; dup {
			return fmt.Errorf("%w: %q", ErrDuplicateID, it.ID)
		}
		byID[it.ID] = it
		order = append(order, it.ID)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.byID = byID
	t.order = order
	return nil
}
