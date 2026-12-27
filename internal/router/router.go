// Package router picks an account for an incoming request, runs its CLI via
// an Executor, and fails over to another account when the current one is
// rate-limited. Ordering: same brand first (keeps model identity stable),
// then any other active brand - see SCOPE.md "Kararlar (V1)".
package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/receipt"
	"amadeus/internal/roles"
	"amadeus/internal/skills"
)

// ErrNoAvailableAccount is returned when every candidate account is either
// absent, in cooldown, or failed the request.
var ErrNoAvailableAccount = errors.New("router: no available account")

// noAccountError is ErrNoAvailableAccount with the reason the last candidate
// failed (a CLI that exited non-zero, an account that could not be prepared).
// Without it every such failure reads "no available account" and the actual
// cause, e.g. a missing CLI on the server, stays in the gateway's log.
func noAccountError(lastFailure string) error {
	if lastFailure == "" {
		return ErrNoAvailableAccount
	}
	return fmt.Errorf("%w: %s", ErrNoAvailableAccount, lastFailure)
}

// CodexUntrustedWorkdirStderrSignature is the known Codex CLI diagnostic for
// refusing to run outside a trusted Git repository. Codex wording can change
// between versions, so keep the narrow match in this single constant.
const CodexUntrustedWorkdirStderrSignature = "Not inside a trusted directory and --skip-git-repo-check was not specified."

// ErrCodexUntrustedWorkdir is a final request error, not an account failure.
var ErrCodexUntrustedWorkdir = errors.New("Codex bu klasörde çalışmıyor: çalışma klasörü bir git deposu değil. Klasörde `git init` çalıştırın ya da bir proje seçin.")

// ErrUnknownRole is returned when Request.Role isn't in the configured role
// table. A client input error (bad role name), not an infrastructure failure.
var ErrUnknownRole = errors.New("router: unknown role")

// ErrRoleTableNotConfigured is returned when Request.Role is set but the
// Router has no role table (WithRoles was never called). A caller/wiring
// error, not something the request itself can fix by retrying.
var ErrRoleTableNotConfigured = errors.New("router: role requested but no role table configured")

// ErrUnknownAgent is returned when Request.AgentID isn't in the configured
// agent table. A client input error (bad agent id), not an infrastructure
// failure.
var ErrUnknownAgent = errors.New("router: unknown agent")

// ErrAgentDisabled is returned when Request.AgentID resolves to a real,
// configured agent whose Disabled flag is set (agent-screen Pass 3,
// 2026-09-11: "Enabled" toggle) - distinct from ErrUnknownAgent so a caller
// can tell "no such agent" from "that agent exists but is turned off".
var ErrAgentDisabled = errors.New("router: agent disabled")

// ErrAgentTableNotConfigured is returned when Request.AgentID is set but the
// Router has no agent table (WithAgents was never called). A caller/wiring
// error, not something the request itself can fix by retrying.
var ErrAgentTableNotConfigured = errors.New("router: agent requested but no agent table configured")

// ErrNativeOnly: the request names a brand or account that has no CLI
// (accounts.NativeOnlyBrand). Never a silent fallback to another account: the
// caller asked for this one.
var ErrNativeOnly = errors.New("bu hedefin CLI'ı yok, yalnız native motorda çalışır")

// ErrInvalidAccount reports an explicit streaming account selection that is
// missing, inactive, or belongs to a different provider than the request.
var ErrInvalidAccount = errors.New("router: invalid account selection")

// Result is what an Executor run produced. InputTokens/OutputTokens/CostUSD
// are populated when the Executor can extract them from the CLI's structured
// output mode (Amadeus#5) - zero/nil when it can't (e.g. codex never reports
// cost, or the brand's structured-output parse failed and Stdout fell back
// to raw process output).
type Result struct {
	Stdout       string
	Stderr       string
	ExitCode     int
	InputTokens  int
	OutputTokens int
	CostUSD      *float64
	// ReportedFailure is set when the executor already sent the turn's
	// terminal error event itself (a failure that is not a nonzero exit, e.g.
	// a Codex compaction that never ran): the router records the receipt as an
	// error with this message and sends no second error event.
	ReportedFailure string
	// StructuredErrors says the executor parsed the CLI's structured stream
	// (Claude stream-json, Codex --json), so it knows which of the stream's
	// text is the CLI's own error report: CLIErrorText holds all of it,
	// TerminalCLIError the reports that ended the turn, and LimitSignal is set
	// when the CLI typed one as a usage limit. DefaultRateLimitDetector then
	// reads only those and Stderr, never Stdout (model text). Results without
	// it (blocking calls, Ollama) are read as before.
	StructuredErrors bool
	CLIErrorText     string
	TerminalCLIError string
	LimitSignal      bool
}

// Executor runs one CLI invocation for account. Implementations own how the
// account's config-dir env var is set and how prompt/args map to CLI flags.
// workDir, if non-empty, is the directory the CLI subprocess runs in (empty
// means the caller's own working directory - existing behavior, unchanged).
// agent, if non-nil, is the resolved identity behind req.AgentID (2026-09-11
// identity fix) - implementations use it to inject the agent's persona/policy
// into the model's context; nil (role-based or brand-only routing) means no
// identity to inject, matching pre-fix behavior exactly.
type Executor interface {
	Run(ctx context.Context, account accounts.Account, prompt string, args []string, workDir string, agent *agents.Agent) (Result, error)
}

// RateLimitDetector decides whether a Result represents a rate-limit failure
// (triggers failover) as opposed to some other error (does not).
//
// The exact detection rule is an open question (SCOPE.md) until Faz 1's
// experimental task - deliberately rate-limiting a real account and observing
// its exit code/stderr - has run. DefaultRateLimitDetector is a conservative
// placeholder: refine it once real output is in hand.
type RateLimitDetector func(Result) bool

// DefaultRateLimitDetector treats a non-zero exit whose CLI output mentions
// common rate-limit vocabulary as a rate limit. "session limit" was confirmed
// against a real claude CLI response on 2026-08-21 (exact text: "You've hit
// your session limit · resets 1am (Europe/Istanbul)", exit code 1, on stdout).
//
// A structured stream's result (Result.StructuredErrors) is read only where
// the CLI reports errors - its error lines and stderr - so a model reply or a
// tool output that mentions "429" or "quota" is not a limit (L1). Such a
// result is also a limit with exit code 0 when the turn ended on a CLI error
// that is one. Other results are read as before: stdout and stderr, non-zero
// exit only.
func DefaultRateLimitDetector(r Result) bool {
	if r.StructuredErrors {
		if r.ExitCode == 0 {
			return r.TerminalCLIError != "" && (r.LimitSignal || MentionsUsageLimit(r.TerminalCLIError))
		}
		return r.LimitSignal || MentionsUsageLimit(r.CLIErrorText) || MentionsUsageLimit(r.Stderr)
	}
	if r.ExitCode == 0 {
		return false
	}
	return MentionsUsageLimit(r.Stderr) || MentionsUsageLimit(r.Stdout)
}

// usageLimitNeedles is the detector's vocabulary. "usage limit" and "weekly
// limit" (L1) cover the CLI's other window messages.
var usageLimitNeedles = []string{"rate limit", "rate_limit", "429", "quota", "too many requests", "session limit", "usage limit", "weekly limit"}

// MentionsUsageLimit reports whether text uses the detector's limit
// vocabulary (case-insensitive).
func MentionsUsageLimit(text string) bool {
	text = strings.ToLower(text)
	for _, n := range usageLimitNeedles {
		if strings.Contains(text, n) {
			return true
		}
	}
	return false
}

func isCodexUntrustedWorkdir(brand string, result Result) bool {
	return brand == "codex" && result.ExitCode != 0 && strings.Contains(result.Stderr, CodexUntrustedWorkdirStderrSignature)
}

// Request is one routing request.
type Request struct {
	// Brand is "claude", "codex", ... or "" / "any" for brand-agnostic routing.
	// Ignored when Role is set - the role's own brand takes over.
	Brand string
	// Role, if set, resolves to a brand + extra CLI args via the Router's role
	// table (WithRoles). Requires a role table to be configured; an unknown
	// role or a Role set without WithRoles is an error, not a silent fallback.
	// Ignored when AgentID is also set - AgentID wins.
	Role string
	// AgentID, if set, resolves to a brand + extra CLI args via the Router's
	// agent table (WithAgents) - independent of Role's table (internal/roles
	// vs internal/agents are separate, parallel systems, see Amadeus#6).
	// Requires an agent table to be configured; an unknown agent id or an
	// AgentID set without WithAgents is an error, not a silent fallback. If
	// both Role and AgentID are set, AgentID takes over and Role is ignored.
	AgentID string
	// SessionID identifies one caller-tracked run of an agent - e.g. the
	// dashboard generates one per "conversation" so it can show that instance
	// as running in a heartbeat/liveness view. Only meaningful alongside
	// AgentID: ignored (no instance tracked) when AgentID is empty, since
	// there is no agent identity to attribute the instance to. Distinct from
	// Role/roles.yaml's orchestration slots, which aren't tracked as
	// instances at all.
	SessionID string
	Prompt    string
	Args      []string
	Model     string
	AccountID string
	Effort    string
	Fast      bool
	// ReceiptLink ties the receipt lines of this call to a sub-agent room
	// (H6.1e). Zero for every other caller: their lines stay as they were.
	ReceiptLink receipt.Link
	// WorkDir, if set, is the directory the CLI subprocess runs in - e.g. a
	// git worktree the "coder" role should write real files into. Empty
	// keeps the existing behavior (gateway's own working directory).
	WorkDir string
	// SkipMCPSkillIDs, when set, tells skillArgs to omit a type=mcp skill's
	// usual "--mcp-config <materialized file>" flag for exactly these skill
	// ids (a --plugin-dir prompt skill is never affected). This is OA-02's
	// phase 8 wiring: once internal/httpapi has decided a call's assigned
	// MCP skills are mediated through Amadeus's own bridge, the CLI must
	// not ALSO be handed each skill's old direct connection - having both
	// present is exactly the bypass the OA-02 effort exists to close.
	// Nil/empty for every caller except the OA-02 mediation-aware chat
	// path; Route's other callers (terminal, task runner) never set this.
	SkipMCPSkillIDs map[string]bool
	// WaitForAccount (Amadeus#27 1b) opts into awaitAccountRecovery instead
	// of Route failing immediately with ErrNoAvailableAccount when every
	// candidate is exhausted. Deliberately opt-in, not the default: Route
	// is also called synchronously from a real client connection
	// (POST /v1/route, handleRoute) with no detachment and no lease to
	// renew - blocking that for a potentially hours-long cooldown would
	// hang a real HTTP client, not a queued job. taskrunner's own
	// executeCLI (a background lease-renewed executor, tolerant of
	// arbitrarily long calls - see docs/specs/01b) sets this true; a raw
	// POST /v1/route caller gets today's immediate-failure behavior
	// unless it explicitly asks otherwise.
	WaitForAccount bool
}

// Response is the outcome of a route that reached a CLI. Reaching one is not
// the same as succeeding: a non-zero ExitCode is reported here, not as an
// error, so the caller still gets the CLI's own output. Every caller that
// decides "did this work" - the task runner above all (QA-2) - has to read
// ExitCode, not just err.
type Response struct {
	AccountID string
	Brand     string
	Output    string
	ExitCode  int
	// Diagnostic says WHY a non-zero exit failed: the same masked and capped
	// "exit code N: <stderr>" text the receipt records (see stderrdiag.go).
	// Empty when ExitCode is 0. It exists so a caller can report the failure
	// without ever touching raw stderr itself.
	Diagnostic   string
	DurationMs   int64
	InputTokens  int
	OutputTokens int
	CostUSD      *float64
}

// Option configures a Router.
type Option func(*Router)

// WithCooldown overrides the default 5-minute rate-limit cooldown.
func WithCooldown(d time.Duration) Option {
	return func(r *Router) { r.cooldown = d }
}

// WithAccountWaitPollInterval overrides the default 30-second cap on how
// long awaitAccountRecovery (1b) sleeps before re-checking whether an
// account has become available - see that function's own doc comment.
// Tests shrink this to keep an exhaustion-and-recovery test fast, the same
// way they already shrink WithCooldown.
func WithAccountWaitPollInterval(d time.Duration) Option {
	return func(r *Router) { r.accountWaitPollInterval = d }
}

// WithRateLimitDetector overrides DefaultRateLimitDetector.
func WithRateLimitDetector(d RateLimitDetector) Option {
	return func(r *Router) { r.isRateLimited = d }
}

// WithRoles configures the role->brand table Request.Role resolves against.
// Without it, any Request with a non-empty Role fails with an error - Role
// never silently falls back to Request.Brand.
func WithRoles(t *roles.Table) Option {
	return func(r *Router) { r.roles = t }
}

// WithAgents configures the agent->brand table Request.AgentID resolves
// against. Without it, any Request with a non-empty AgentID fails with an
// error - AgentID never silently falls back to Request.Role/Brand.
func WithAgents(t *agents.Table) Option {
	return func(r *Router) { r.agents = t }
}

// WithUserProfileStore adds the latest persisted user profile to each CLI
// invocation's runtime agent context. Empty profiles preserve the original
// nil-agent behavior.
func WithUserProfileStore(store *agents.UserProfileStore) Option {
	return func(r *Router) { r.userProfile = store }
}

// WithProjectInstructions configures the live dashboard source used to read
// project identity context for each chat stream turn.
func WithProjectInstructions(client *agents.ProjectInstructionsClient) Option {
	return func(r *Router) { r.projectInstructions = client }
}

// WithSkills configures the skill table an agent's SkillIDs resolve
// against, plus skillsBaseDir - the same directory internal/skills.
// Materialize was given (Amadeus#13, adım 4) when it wrote each skill's
// real content to disk. Without this option, agents with SkillIDs set
// simply get no skill-derived CLI args (skillArgs is a no-op) - an agent
// with no skills assigned behaves identically either way, so this is safe
// to omit for callers that don't use skills yet (main.go wiring is a later
// step).
func WithSkills(t *skills.Table, skillsBaseDir string) Option {
	return func(r *Router) {
		r.skills = t
		r.skillsBaseDir = skillsBaseDir
	}
}

// WithAccountsConfigBaseDir tells the Router where THIS machine keeps each
// account's CLI config dir, so codex skill/profile provisioning writes into
// the same <base>/<account_id> the executor runs the CLI with (H1). Without
// it, provisioning an account that has no legacy config_path fails loudly
// instead of writing a profile the CLI will never read - see
// internal/accounts.ResolveConfigDir.
func WithAccountsConfigBaseDir(dir string) Option {
	return func(r *Router) { r.accountsConfigBaseDir = dir }
}

// Router selects an account per Request, executes it, and fails over on
// rate limits. Every attempt (success or failure) is written to receipts.
type Router struct {
	pool                *accounts.Table
	exec                Executor
	receipts            *receipt.Writer
	isRateLimited       RateLimitDetector
	roles               *roles.Table
	agents              *agents.Table
	userProfile         *agents.UserProfileStore
	projectInstructions *agents.ProjectInstructionsClient
	skills              *skills.Table
	skillsBaseDir       string
	// accountsConfigBaseDir is this machine's account config root - see
	// WithAccountsConfigBaseDir.
	accountsConfigBaseDir string
	cooldown              time.Duration
	// accountWaitPollInterval caps awaitAccountRecovery's sleep between
	// re-checks (1b) - see WithAccountWaitPollInterval.
	accountWaitPollInterval time.Duration
	instances               *InstanceTable
	// usageWindows reads an account's full usage window (L1) - see
	// WithUsageWindows. Nil: none known.
	usageWindows UsageWindowLookup

	mu            sync.Mutex
	cooldownUntil map[string]time.Time
	// codexProvisionMu serialises provisionCodexSkills per codex account:
	// two agents sharing an account install plugins/skills into the SAME
	// CODEX_HOME and each derives its deny-list from that home's current
	// inventory, so without the lock agent A could scan, agent B install,
	// and A's profile end up without a disable for B's new resource
	// (codex review, 3a-2). See provisionCodexSkills for the window the
	// lock does not close.
	codexProvisionMu sync.Map // account ID -> *sync.Mutex
}

// New builds a Router. pool, exec, and receipts must be non-nil.
func New(pool *accounts.Table, exec Executor, receipts *receipt.Writer, opts ...Option) *Router {
	r := &Router{
		pool:                    pool,
		exec:                    exec,
		receipts:                receipts,
		isRateLimited:           DefaultRateLimitDetector,
		cooldown:                5 * time.Minute,
		accountWaitPollInterval: 30 * time.Second,
		cooldownUntil:           make(map[string]time.Time),
		instances:               NewInstanceTable(),
	}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

func (r *Router) agentForInvocation(agent *agents.Agent) (*agents.Agent, error) {
	if r.userProfile == nil {
		return agent, nil
	}
	profile, err := r.userProfile.Load()
	if err != nil {
		return nil, fmt.Errorf("router: read user profile: %w", err)
	}
	if profile.Empty() {
		return agent, nil
	}
	invocationAgent := agents.Agent{}
	if agent != nil {
		invocationAgent = *agent
	}
	invocationAgent.UserProfile = &profile
	return &invocationAgent, nil
}

func redactInvocationProfile(message string, agent *agents.Agent) string {
	if agent == nil || agent.UserProfile == nil {
		return message
	}
	values := []string{
		agent.UserProfile.FullName,
		agent.UserProfile.Nickname,
		agent.UserProfile.WorkDescription,
		agent.UserProfile.Instructions,
		agent.UserProfile.ProjectName,
		agent.UserProfile.ProjectInstructions,
	}
	// Longest first: a short field contained in a longer one must not break
	// the longer field's exact match.
	sort.SliceStable(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			message = strings.ReplaceAll(message, value, "[user profile]")
		}
	}
	return message
}

func invocationDiagnostic(message, stderr string, agent *agents.Agent) string {
	message = redactInvocationProfile(message, agent)
	return withStderrDiagMask(message, stderr, func(text string) string {
		return redactInvocationProfile(text, agent)
	})
}

// Instances returns the Router's in-memory agent instance registry (see
// InstanceTable) - read-only visibility into which identified agent runs
// (AgentID+SessionID) are currently in flight. Intended for a future
// GET /v1/agents handler (Amadeus#6, step 4).
func (r *Router) Instances() *InstanceTable {
	return r.instances
}

// Receipts returns the Router's receipt.Writer - read access for reporting
// endpoints (e.g. GET /v1/receipts/today, Amadeus#12) that need to summarize
// what Route has already written, without the Router needing its own
// reporting logic.
func (r *Router) Receipts() *receipt.Writer {
	return r.receipts
}

// LoadProjectInstructions fetches current project context from the configured
// dashboard backend. It intentionally has no cache so each turn is fresh.
func (r *Router) LoadProjectInstructions(ctx context.Context, id int) (agents.ProjectInstructions, error) {
	if r == nil || r.projectInstructions == nil {
		return agents.ProjectInstructions{}, agents.ErrProjectInstructionsUnavailable
	}
	return r.projectInstructions.Load(ctx, id)
}

// AccountStatus is one account's health as seen by the Router: whether it's
// configured active and whether it's currently in a rate-limit cooldown.
type AccountStatus struct {
	ID            string
	Brand         string
	Active        bool
	InCooldown    bool
	CooldownUntil time.Time // zero value when not in cooldown
}

// AccountStatuses returns every account in the pool (active or not) with its
// current cooldown state, in accounts.yaml order. Intended for a future
// GET /v1/accounts handler (dashboard's "Hesap Havuzu" panel).
func (r *Router) AccountStatuses() []AccountStatus {
	r.mu.Lock()
	defer r.mu.Unlock()

	all := r.pool.List()
	statuses := make([]AccountStatus, 0, len(all))
	for _, a := range all {
		until, inCooldown := r.cooldownUntil[a.ID]
		if inCooldown && !time.Now().Before(until) {
			inCooldown = false
		}
		status := AccountStatus{ID: a.ID, Brand: a.Brand, Active: a.Active, InCooldown: inCooldown}
		if inCooldown {
			status.CooldownUntil = until
		}
		statuses = append(statuses, status)
	}
	return statuses
}

// Route resolves req.Role (if set) to a brand + extra args, selects a
// candidate order for the resulting brand, then tries each candidate in
// turn until one succeeds or the list is exhausted.
func (r *Router) Route(ctx context.Context, req Request) (*Response, error) {
	brand, args, agentName, resolvedAgent, err := r.resolveBrandAndArgs(req)
	if err != nil {
		return nil, err
	}
	preferredAccountID, allowLocalFallback := candidatePreferences(req, resolvedAgent)
	if err := r.refuseNativeOnly(brand, preferredAccountID); err != nil {
		return nil, err
	}
	args, err = applyTargetArgs(brand, args, req.Model, req.Effort, req.Fast)
	if err != nil {
		return nil, err
	}
	if err := validateRequestedAccount(r.pool, brand, req.AccountID); err != nil {
		return nil, err
	}

	// Instance tracking is purely for heartbeat/liveness visibility (Amadeus#6)
	// - it never affects account selection or failover below. Only tracked
	// for identified agent runs (both AgentID and SessionID set); the entry
	// lives exactly as long as this Route call is in flight.
	trackInstance := req.AgentID != "" && req.SessionID != ""
	if trackInstance {
		r.instances.Add(Instance{SessionID: req.SessionID, AgentID: req.AgentID, AgentName: agentName})
		defer r.instances.Delete(req.SessionID)
	}

	// 1b: runWithAccountWait retries candidates() in an outer loop when
	// WaitForAccount opts in - see its own doc comment. Route has no
	// streaming callback, so its wait is invisible beyond the task simply
	// running longer (docs/specs/01b's own noted scope limit).
	var resp *Response
	err = r.runWithAccountWait(ctx, brand, preferredAccountID, allowLocalFallback, req.WaitForAccount, nil, func(candidates []accounts.Account) error {
		candidates = filterCandidatesForRequest(candidates, brand, req)
		if len(candidates) == 0 {
			return ErrNoAvailableAccount
		}
		var attemptErr error
		resp, attemptErr = r.tryCandidates(ctx, req, brand, args, resolvedAgent, candidates, trackInstance)
		return attemptErr
	})
	return resp, err
}

// ResolveCandidate returns the first currently usable account Route would
// attempt for req, without running the executor. It uses the same account
// ordering, cooldown/config-dir filters, model restriction, and explicit
// account selection as Route.
func (r *Router) ResolveCandidate(req Request) (accounts.Account, error) {
	if r == nil {
		return accounts.Account{}, errors.New("router: not configured")
	}
	brand, _, _, resolvedAgent, err := r.resolveBrandAndArgs(req)
	if err != nil {
		return accounts.Account{}, err
	}
	preferredAccountID, allowLocalFallback := candidatePreferences(req, resolvedAgent)
	if err := r.refuseNativeOnly(brand, preferredAccountID); err != nil {
		return accounts.Account{}, err
	}
	if err := validateRequestedAccount(r.pool, brand, req.AccountID); err != nil {
		return accounts.Account{}, err
	}
	candidates := r.candidates(brand, preferredAccountID, allowLocalFallback)
	candidates = filterCandidatesForRequest(candidates, brand, req)
	if len(candidates) == 0 {
		if brand == "" || brand == "any" {
			return accounts.Account{}, ErrNoAvailableAccount
		}
		return accounts.Account{}, fmt.Errorf("%w for brand %q", ErrNoAvailableAccount, brand)
	}
	return candidates[0], nil
}

// refuseNativeOnly refuses a request that names a target without a CLI: its
// brand, or the account it is pinned to (an inactive pin is ignored here as it
// is in filterCandidates). The unpinned tiers drop such accounts instead.
func (r *Router) refuseNativeOnly(brand, preferredAccountID string) error {
	if accounts.NativeOnlyBrand(brand) {
		return fmt.Errorf("%w: %s markası (ajanın motorunu native yapın)", ErrNativeOnly, brand)
	}
	if a, ok := r.pool.Resolve(preferredAccountID); ok && a.Active && accounts.NativeOnlyBrand(a.Brand) {
		return fmt.Errorf("%w: %s hesabı, %s markası (ajanın motorunu native yapın)", ErrNativeOnly, a.ID, a.Brand)
	}
	return nil
}

func candidatePreferences(req Request, resolvedAgent *agents.Agent) (string, bool) {
	var preferredAccountID string
	var allowLocalFallback bool
	if resolvedAgent != nil {
		preferredAccountID = resolvedAgent.AccountID
		allowLocalFallback = resolvedAgent.AllowLocalFallback
	}
	if req.AccountID != "" {
		preferredAccountID = req.AccountID
	}
	return preferredAccountID, allowLocalFallback
}

func filterCandidatesForRequest(candidates []accounts.Account, brand string, req Request) []accounts.Account {
	if req.Model != "" {
		// A full model id belongs to the selected provider. Falling back to
		// another brand would execute a different model and could pass that
		// provider flags it does not understand.
		matching := make([]accounts.Account, 0, len(candidates))
		for _, account := range candidates {
			if account.Brand == brand {
				matching = append(matching, account)
			}
		}
		candidates = matching
	}
	if req.AccountID != "" {
		matching := make([]accounts.Account, 0, 1)
		for _, account := range candidates {
			if account.ID == req.AccountID {
				matching = append(matching, account)
				break
			}
		}
		candidates = matching
	}
	return candidates
}

// runWithAccountWait is Route's and RouteStream's shared control flow:
// resolve candidates(), hand them to attempt, and - only when waitForAccount
// opts in (1b) - retry instead of failing when attempt reports exhaustion
// (an ErrNoAvailableAccount it returns itself, or an empty candidates list).
// notify (nil-safe) is awaitAccountRecovery's own per-wait-onset callback -
// RouteStream's caller uses it to emit a "waiting_account" event, Route
// passes nil (no streaming callback to emit one on).
//
// Any error attempt returns that is NOT ErrNoAvailableAccount - a hard exec
// error, a success (nil), or (RouteStream's AC#6) a failure after the first
// event was already sent - is final and returned immediately, waited or not.
func (r *Router) runWithAccountWait(ctx context.Context, brand, preferredAccountID string, allowLocalFallback, waitForAccount bool, notify func(time.Time), attempt func(candidates []accounts.Account) error) error {
	for {
		candidates := r.candidates(brand, preferredAccountID, allowLocalFallback)
		var err error
		if len(candidates) == 0 {
			err = ErrNoAvailableAccount
		} else {
			err = attempt(candidates)
		}
		if !errors.Is(err, ErrNoAvailableAccount) {
			return err
		}
		// err may carry why the candidates failed (noAccountError); keep it
		// rather than collapsing to the bare sentinel.
		if !waitForAccount {
			return err
		}
		if waitErr := r.awaitAccountRecovery(ctx, brand, preferredAccountID, allowLocalFallback, notify); waitErr != nil {
			// Nothing to wait for: the attempt's own reason beats the bare sentinel.
			if errors.Is(waitErr, ErrNoAvailableAccount) {
				return err
			}
			return waitErr
		}
	}
}

// tryCandidates is Route's own per-candidate attempt loop: returns
// ErrNoAvailableAccount (unwrapped, runWithAccountWait's own retry signal)
// when every candidate was rate-limited or skipped (codex provisioning) -
// anything else (a hard error, a success, or a non-rate-limited failure the
// CLI itself returned) is a final result.
func (r *Router) tryCandidates(ctx context.Context, req Request, brand string, args []string, resolvedAgent *agents.Agent, candidates []accounts.Account, trackInstance bool) (*Response, error) {
	var lastFailure string
	for _, acc := range candidates {
		candidateArgs, ffErr := failoverArgs(brand, acc.Brand, args)
		if ffErr != nil {
			return nil, ffErr
		}
		candidateArgs = withIsolation(acc.Brand, resolvedAgent, candidateArgs)
		if brand != acc.Brand && len(args) > 0 {
			log.Printf("router: %s → %s fallback salt okunur izinlerle çalışıyor", brand, acc.Brand)
		}
		if trackInstance {
			r.instances.Update(req.SessionID, acc.ID, acc.Brand)
		}

		// codex has no per-invocation --plugin-dir/--mcp-config equivalent
		// of its own config sources - unlike claude, whose skillArgs flags
		// (already merged into `args` above) are self-sufficient. So a
		// codex-brand agent's skills are provisioned onto THIS candidate
		// account just before running, not at assignment time (Amadeus#13
		// step 9): install any assigned type=prompt skills as codex
		// plugins, and (re)write the --profile config layering this
		// agent's type=mcp skills. Both operations are cheap/idempotent on
		// a re-run (verified live, 2026-08-23: codex plugin add/
		// marketplace add both succeed as no-ops when already installed).
		// Skill install failures are logged, not fatal - exec.Run below
		// surfaces a real error naturally if a skill actually needed and
		// missing breaks the CLI call. A profile failure skips the
		// candidate instead (logCodexProvisioning, 3a-2).
		if acc.Brand == "codex" && resolvedAgent != nil {
			if !r.logCodexProvisioning(*resolvedAgent, acc, r.provisionCodexSkills(ctx, *resolvedAgent, acc, req.SkipMCPSkillIDs)) {
				lastFailure = fmt.Sprintf("hesap %s codex profili hazırlanamadığı için atlandı", acc.ID)
				continue
			}
		}

		start := time.Now()
		if req.Model != "" && acc.Brand == "ollama" {
			acc.Model = req.Model
		}
		invocationAgent, profileErr := r.agentForInvocation(resolvedAgent)
		var result Result
		var execErr error
		if profileErr != nil {
			execErr = profileErr
		} else {
			result, execErr = r.exec.Run(ctx, acc, req.Prompt, candidateArgs, req.WorkDir, invocationAgent)
		}
		duration := time.Since(start)

		rec := receipt.Receipt{
			AccountID:    acc.ID,
			Brand:        acc.Brand,
			Model:        attemptModel(acc, candidateArgs),
			ExitCode:     result.ExitCode,
			DurationMs:   duration.Milliseconds(),
			InputTokens:  result.InputTokens,
			OutputTokens: result.OutputTokens,
			CostUSD:      result.CostUSD,
		}
		linkReceipt(&rec, req.ReceiptLink, req.SessionID, req.AgentID)

		switch {
		case execErr != nil:
			rec.Result = receipt.ResultError
			rec.ErrorMessage = invocationDiagnostic(execErr.Error(), result.Stderr, invocationAgent)
			r.writeReceipt(rec)
			return nil, fmt.Errorf("router: account %s: %w", acc.ID, execErr)

		case isCodexUntrustedWorkdir(acc.Brand, result):
			rec.Result = receipt.ResultError
			rec.ErrorMessage = invocationDiagnostic(ErrCodexUntrustedWorkdir.Error(), result.Stderr, invocationAgent)
			log.Printf("router: account %s: %s", acc.ID, rec.ErrorMessage)
			r.writeReceipt(rec)
			return nil, ErrCodexUntrustedWorkdir

		case r.isRateLimited(result):
			rec.Result = receipt.ResultRateLimited
			rec.ErrorMessage = "rate limit detected, failing over"
			r.writeReceipt(rec)
			r.markCooldown(acc.ID)
			continue

		default:
			// A non-zero exit that is not a rate limit still returns the
			// CLI's own output to the caller, unchanged - but it is a failed
			// run, and both the receipt and the caller have to say so. On
			// 2026-09-04 the only thing recorded for a CLI that had lost its
			// identity was "exit_code": 1, and finding the cause took several
			// rounds; until QA-2 the receipt also called that run a success,
			// which is what let a failed task be reported as done. Masked and
			// capped: stderr is where a credential is most likely to appear
			// (see stderrdiag.go).
			var diagnostic string
			rec.Result = receipt.ResultSuccess
			if result.ExitCode != 0 {
				diagnostic = invocationDiagnostic(fmt.Sprintf("exit code %d", result.ExitCode), result.Stderr, invocationAgent)
				rec.Result = receipt.ResultError
				rec.ErrorMessage = diagnostic
				log.Printf("router: account %s: %s", acc.ID, rec.ErrorMessage)
			}
			r.writeReceipt(rec)

			return &Response{
				AccountID:    acc.ID,
				Brand:        acc.Brand,
				Output:       result.Stdout,
				ExitCode:     result.ExitCode,
				Diagnostic:   diagnostic,
				DurationMs:   duration.Milliseconds(),
				InputTokens:  result.InputTokens,
				OutputTokens: result.OutputTokens,
				CostUSD:      result.CostUSD,
			}, nil
		}
	}

	return nil, noAccountError(lastFailure)
}

// attemptModel reports the model selector actually passed to this account's
// CLI. Ollama receives it through Account.Model; the bridge CLIs receive it
// through their model flags. Unknown brands are left blank rather than guessed.
func attemptModel(account accounts.Account, args []string) string {
	if account.Brand == "ollama" {
		return account.Model
	}
	if !accounts.BridgeCLIBrand(account.Brand) {
		return ""
	}

	model := ""
	for i := 0; i < len(args); i++ {
		flag, value, inline := strings.Cut(args[i], "=")
		if flag != "--model" && !(account.Brand == "codex" && flag == "-m") {
			continue
		}
		if inline {
			model = value
			continue
		}
		if i+1 < len(args) {
			i++
			model = args[i]
		} else {
			model = ""
		}
	}
	return model
}

// resolveBrandAndArgs applies req.AgentID or req.Role, if set, on top of
// req.Brand/req.Args. AgentID wins when both are set - it is resolved against
// an entirely separate table (internal/agents vs internal/roles, see
// Amadeus#6) and Role is ignored in that case. Otherwise a set Role always
// wins over Brand. It is an error to request an agent id or role that isn't
// configured, rather than silently falling back to req.Brand. agentName is
// the resolved agent's display name when AgentID was used, "" otherwise -
// only used for instance tracking (see Route), not for routing itself.
// resolvedAgent is non-nil only when AgentID was used - Route needs the full
// Agent (not just brand/args) for provisionCodexSkills's just-in-time codex
// plugin/profile provisioning (Amadeus#13), which happens per-candidate-
// account, after this function has already run once.
func (r *Router) resolveBrandAndArgs(req Request) (brand string, args []string, agentName string, resolvedAgent *agents.Agent, err error) {
	if req.AgentID != "" {
		if r.agents == nil {
			return "", nil, "", nil, fmt.Errorf("%w: %q", ErrAgentTableNotConfigured, req.AgentID)
		}
		agent, ok := r.agents.Resolve(req.AgentID)
		if !ok {
			return "", nil, "", nil, fmt.Errorf("%w: %q", ErrUnknownAgent, req.AgentID)
		}
		if agent.Disabled {
			return "", nil, "", nil, fmt.Errorf("%w: %q", ErrAgentDisabled, req.AgentID)
		}
		skillArgs, err := r.skillArgs(agent, req.SkipMCPSkillIDs)
		if err != nil {
			return "", nil, "", nil, err
		}
		// Model becomes a real CLI flag for claude/codex only - an ollama
		// agent's model comes from whichever Account serves the turn, not
		// from the agent itself (see Agent.Model's own doc comment).
		var modelArgs []string
		if agent.Model != "" && agent.Brand != "ollama" {
			modelArgs = []string{"--model", agent.Model}
		}
		merged := make([]string, 0, len(modelArgs)+len(agent.ExtraArgs)+len(skillArgs)+len(req.Args))
		merged = append(merged, modelArgs...)
		merged = append(merged, agent.ExtraArgs...)
		merged = append(merged, skillArgs...)
		merged = append(merged, req.Args...)
		return agent.Brand, merged, agent.Name, &agent, nil
	}

	if req.Role == "" {
		return req.Brand, req.Args, "", nil, nil
	}
	if r.roles == nil {
		return "", nil, "", nil, fmt.Errorf("%w: %q", ErrRoleTableNotConfigured, req.Role)
	}
	role, ok := r.roles.Resolve(req.Role)
	if !ok {
		return "", nil, "", nil, fmt.Errorf("%w: %q", ErrUnknownRole, req.Role)
	}
	merged := make([]string, 0, len(role.ExtraArgs)+len(req.Args))
	merged = append(merged, role.ExtraArgs...)
	merged = append(merged, req.Args...)
	return role.Brand, merged, "", nil, nil
}

// claudeIsolationArgs is what every agent-resolved claude turn gets ahead of
// its other flags (M3 spec 3a, docs/specs/03-kaynaklar-sag-panel-skill-create.md):
// Amadeus is the authority on an agent's skill/MCP/connector list, so
// nothing the account's own CLAUDE_CONFIG_DIR or the user's provider login
// happens to carry may reach the agent on its own.
//
//   - --strict-mcp-config: only --mcp-config servers (skillArgs' assigned
//     skills, OA-02's mediation config) load. Verified live 2026-09-16 on
//     account claude-1: without it the turn's init event listed the
//     account's claude.ai connectors (Google Drive, Calendar, Gmail) and the
//     workdir's .mcp.json next to the one assigned server; with it, only
//     the assigned server.
//   - --setting-sources project: drops the user scope (the config dir's
//     settings.json, skills/, installed plugins, CLAUDE.md) and the local
//     scope (.claude/settings.local.json). The project scope stays on
//     purpose - a repo's own CLAUDE.md, hooks and skills are that repo's
//     contract, not a personal provider resource. Same live run: the
//     project-scope probe skill stayed, `--setting-sources ""` dropped it.
//     Also verified: the config dir's own CLAUDE.md is gated by this flag
//     (a marker instruction applied without it, vanished with it).

// Applied per CANDIDATE account (withIsolation), after failoverArgs, not
// once per request from the agent's own brand: a codex/ollama agent with no
// args can still land on a claude account through the general fallback
// tier, and that claude process needs the flags just as much. Appended
// LAST, after every other arg including req.Args: claude takes the last
// occurrence of a repeated flag (verified live 2026-09-16 - `--setting-sources
// user --setting-sources project` behaved as project-only; a repeated
// --strict-mcp-config is accepted), so nothing a caller or an agent
// definition puts earlier can widen the scope back. There is deliberately
// no override hook; if one is ever needed it is an explicit agent field,
// not a flag race.
//
// Codex's ordinary router path selects the provisioned per-agent profile.
// Harness approval chats instead use --ignore-user-config and invocation-
// local -c entries for assigned stdio MCP skills, since that flag also
// suppresses the profile layer; what the profile disables is closed there by
// httpapi's codexBridgeIsolationArgs and codexBridgeSkillArgs below.
//   - --no-chrome: the Claude in Chrome browser integration is the user's
//     own browser session, not an assigned resource (codex review, third
//     pass). Same flag the chat bridge already passes for the same reason.
var claudeIsolationArgs = []string{"--strict-mcp-config", "--setting-sources", "project", "--no-chrome"}

// claudeIsolationSettings are the settings every agent-resolved claude turn
// runs with (H8.2-0). Hooks are off: --setting-sources project reads the
// repository's .claude/settings.json and --plugin-dir loads an assigned
// skill's whole plugin, and a hook in either is a shell command the CLI would
// run by itself, with no card and no audit line (seen live, CLI 2.1.353).
// Marketplace plugins a project file turns on are off as well; an assigned
// --plugin-dir skill still loads (seen live). CLAUDE.md and skills stay.
var claudeIsolationSettings = map[string]json.RawMessage{
	"disableAllHooks": json.RawMessage("true"),
	"enabledPlugins":  json.RawMessage("{}"),
}

// takeClaudeSettings removes every --settings whose value is a JSON object
// from args and returns them merged, a later one winning: the CLI takes only
// the last --settings (seen live), so the caller's (fast mode) and the
// isolation's must be one document. A --settings naming a file stays where it
// is and loses to the isolation's.
func takeClaudeSettings(args []string) ([]string, map[string]json.RawMessage) {
	merged := map[string]json.RawMessage{}
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		value, width := "", 0
		switch {
		case args[i] == "--settings" && i+1 < len(args):
			value, width = args[i+1], 2
		case strings.HasPrefix(args[i], "--settings="):
			value, width = strings.TrimPrefix(args[i], "--settings="), 1
		}
		var one map[string]json.RawMessage
		if width == 0 || json.Unmarshal([]byte(value), &one) != nil || one == nil {
			rest = append(rest, args[i])
			continue
		}
		for key, v := range one {
			merged[key] = v
		}
		i += width - 1
	}
	return rest, merged
}

// withIsolation appends the candidate account brand's mandatory isolation
// flags to args when the turn resolved an Amadeus agent. Brand/role-only
// requests (agent == nil) never get them: there is no agent definition to
// be the authority for, so the caller's own args stay exactly as given.
//
//   - claude: claudeIsolationArgs.
//   - codex: "--profile <skills.CodexProfileName(agent.ID)>" - selects the per-agent config layer
//     provisionCodexSkills regenerates for this candidate (3a-2), which
//     carries the agent's assigned servers and disables everything else
//     the account has. A second --profile from anywhere else is not a
//     race codex resolves last-wins: it rejects the invocation outright
//     ("cannot be used multiple times", measured 2026-09-16), so a
//     caller's or ExtraArgs' own --profile fails the turn loudly rather
//     than winning. On the harness bridge path (startHarnessBridge's
//     codex branch), --ignore-user-config still drops account config and
//     profiles, while invocation-local -c overrides attach only the agent's
//     assigned stdio MCP skills. Each server's env file is consumed by the
//     gateway's mcp-exec shim, so values never enter Codex's process env.
//
// Brands without an isolation spelling (ollama) return args unchanged.
func withIsolation(accountBrand string, agent *agents.Agent, args []string) []string {
	if agent == nil {
		return args
	}
	switch accountBrand {
	case "claude":
		rest, settings := takeClaudeSettings(args)
		for key, value := range claudeIsolationSettings {
			settings[key] = value
		}
		encoded, _ := json.Marshal(settings) // a map of json.RawMessage: cannot fail
		out := make([]string, 0, len(rest)+len(claudeIsolationArgs)+2)
		out = append(out, rest...)
		out = append(out, claudeIsolationArgs...)
		return append(out, "--settings", string(encoded))
	case "codex":
		out := make([]string, 0, len(args)+2)
		out = append(out, args...)
		return append(out, "--profile", skills.CodexProfileName(agent.ID))
	}
	return args
}

// skillArgs resolves agent.SkillIDs into brand-specific CLI args for the
// skills that need an invocation-time flag (Amadeus#13's "Wiring" table):
//
//   - claude + type=prompt: --plugin-dir <materialized dir>, repeatable and
//     session-only, one per assigned skill.
//   - claude + type=mcp: --mcp-config <materialized mcp-config.json>,
//     repeatable and session-only, one per assigned skill (claude's own
//     --mcp-config flag accepts multiple files - no need to merge them into
//     one generated file per agent).
//   - codex, any type: no flag here on the ordinary router path. A codex
//     candidate gets "--profile <agent-id>" from withIsolation (3a-2), and the per-agent
//     "$CODEX_HOME/<agent-id>.config.toml" that flag selects - this agent's
//     mcp_servers blocks plus enabled=false for everything else the account
//     carries - is regenerated per candidate by provisionCodexSkills right
//     before exec. GitHub marketplace plugins are installed with
//     InstallCodexPlugin; authored skills are provisioned into that
//     account's CODEX_HOME/skills by the same step. Harness approval chats
//     add assigned stdio MCP servers through invocation-local -c overrides
//     because --ignore-user-config suppresses the profile layer.
//
// A SkillIDs entry that no longer resolves (skills.Table.Resolve fails - a
// deleted skill whose agent_skills row hasn't caught up yet) is skipped
// rather than failing the whole request; a stale skill reference should
// degrade the agent's capability, not break routing entirely.
//
// skipMCP omits a claude+type=mcp skill's --mcp-config flag for exactly
// the skill ids present (nil/empty skips nothing - every caller except
// OA-02's mediation-aware chat path). Its own --plugin-dir prompt skills
// are never affected; this only ever removes a DIRECT tool-server
// connection the caller has separately arranged to mediate instead, never
// silently reduces the agent below what the caller asked for.
func (r *Router) skillArgs(agent agents.Agent, skipMCP map[string]bool) ([]string, error) {
	if r.skills == nil || len(agent.SkillIDs) == 0 {
		return nil, nil
	}

	var args []string
	for _, id := range agent.SkillIDs {
		skill, ok := r.skills.Resolve(id)
		if !ok {
			continue
		}
		switch {
		case agent.Brand == "claude" && skill.Type == "prompt":
			args = append(args, "--plugin-dir", skills.MaterializedDir(r.skillsBaseDir, skill.ID))
		case agent.Brand == "claude" && skill.Type == "mcp":
			if skipMCP[skill.ID] {
				continue
			}
			configPath := skills.MaterializedMCPConfigPath(r.skillsBaseDir, skill.ID)
			if skills.IsVaultScoped(skill) {
				var err error
				configPath, err = skills.WriteAgentMCPConfig(skill, r.skillsBaseDir, agent.ID, agent.Memory.ReadScopes)
				if err != nil {
					return nil, fmt.Errorf("router: materialize vault-scoped MCP config for skill %s: %w", skill.ID, err)
				}
			}
			args = append(args, "--mcp-config", configPath)
		}
	}
	return args, nil
}

// provisionCodexSkills makes agent's assigned skills actually usable on
// acc's account, right before Route calls exec.Run for it (Amadeus#13 step
// 9) - the just-in-time counterpart to skillArgs (which only decides WHICH
// flags to pass; codex, unlike claude, needs real state to exist on disk/in
// its own plugin cache for those flags to mean anything). Returns every
// error encountered rather than stopping at the first - one broken skill
// shouldn't prevent provisioning the agent's other skills.
//
// Runs for EVERY codex candidate of an agent turn, even one with no skills
// at all (3a-2): the profile it regenerates is what disables the account's
// unassigned servers, plugins and skills, so "nothing assigned" must still
// produce a profile that says so.
//
// Serialised per account (codexProvisionMu). What that does NOT cover, and
// is accepted for now: codex reads its config when the process starts,
// after this returns, so another agent's install landing in that gap is
// still visible to this turn. Closing it needs per-agent CODEX_HOMEs
// (plugins are account-level state in codex) - tracked on Amadeus#24 as
// the remaining 3a gap, not papered over here.
//
// skipMCP mirrors skillArgs' parameter (OA-02 phase 8): a type=mcp skill the
// caller has arranged to mediate through Amadeus's own bridge must not ALSO
// be written into the profile as a direct server - the profile is the
// codex spelling of "--mcp-config", so the same skip applies (Sonnet
// review, 3a-2). Skipped skills are simply absent from the profile: if the
// account happens to carry a same-named server it is disabled like any
// other unassigned one.
func (r *Router) provisionCodexSkills(ctx context.Context, agent agents.Agent, acc accounts.Account, skipMCP map[string]bool) []error {
	_, errs := r.provisionCodexSkillsForSession(ctx, agent, acc, skipMCP, "")
	return errs
}

// codexProvision is what provisioning left usable for the turn.
type codexProvision struct {
	// home is the CODEX_HOME it wrote to.
	home    string
	allowed skills.CodexAllowed
}

func (r *Router) provisionCodexSkillsForSession(ctx context.Context, agent agents.Agent, acc accounts.Account, skipMCP map[string]bool, sessionID string) (codexProvision, []error) {
	lock, _ := r.codexProvisionMu.LoadOrStore(acc.ID, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	defer lock.(*sync.Mutex).Unlock()

	// Provisioning writes into the account's CODEX_HOME, so it has to resolve
	// the exact directory the executor will hand the CLI (H1) - a plugin
	// installed into the record's path while the CLI reads the derived one is
	// worse than not installing it at all.
	configDir, _, err := accounts.CodexAgentHome(r.accountsConfigBaseDir, acc, agent.ID, sessionID)
	if err != nil {
		// No usable CODEX_HOME means no profile can exist there either, and
		// the executor would fall through to whatever codex config the
		// gateway's own HOME carries - a profile failure, so the candidate
		// is skipped (codex review, 3a-2).
		return codexProvision{}, []error{fmt.Errorf("%w: %w", skills.ErrCodexProfile, err)}
	}
	if configDir.Warning != "" {
		log.Print(configDir.Warning)
	}

	var errs []error
	mcpSkills := skills.AssignedCodexMCPSkills(agent.SkillIDs, r.skills, agent.Memory.ReadScopes, skipMCP)
	var allowed skills.CodexAllowed
	if r.skills != nil {
		for _, id := range agent.SkillIDs {
			skill, ok := r.skills.Resolve(id)
			if !ok {
				continue
			}
			switch skill.Type {
			case "prompt":
				if skill.Source == "authored" {
					name, err := skills.ProvisionCodexAuthoredSkill(configDir.Path, r.skillsBaseDir, skill)
					if err != nil {
						errs = append(errs, err)
						continue
					}
					allowed.SkillNames = append(allowed.SkillNames, name)
				} else {
					pluginID, err := skills.InstallCodexPlugin(ctx, acc.ConfigEnv, configDir.Path, skill)
					if err != nil {
						errs = append(errs, err)
						continue
					}
					allowed.PluginIDs = append(allowed.PluginIDs, pluginID)
				}
			}
		}
	}
	// Always regenerate, even with zero skills - an agent that HAD mcp
	// skills and lost the last one needs the stale block wiped, and the
	// disable list must track the account's CURRENT config.toml and skills
	// directory (skills.WriteCodexProfile always rebuilds from scratch). A
	// skill whose provisioning failed is deliberately NOT listed as allowed:
	// the profile then disables whatever partial state it left behind.
	if err := skills.WriteCodexProfile(agent.ID, mcpSkills, configDir.Path, allowed); err != nil {
		errs = append(errs, err)
	}
	return codexProvision{home: configDir.Path, allowed: allowed}, errs
}

// codexBridgeSkillArgs closes every skill the turn's agent was not assigned on
// a bridged Codex turn, where --ignore-user-config drops the profile that does
// it on the ordinary path. Built per candidate, after provisioning: the list
// depends on the CODEX_HOME the candidate runs on and on the assigned skills
// just written there. A brand chat (no agent) has nothing assigned.
//
// The account's own home is listed next to an agent's: a branch of an older
// session runs there (cliexec.codexForkThread) although the agent's was
// provisioned.
//
// Its errors carry no path, they are logged: accounts.ResolveConfigDir's would.
func (r *Router) codexBridgeSkillArgs(acc accounts.Account, provision codexProvision) ([]string, error) {
	var otherHomes []string
	if acc.ConfigEnv == "CODEX_HOME" {
		dir, err := accounts.ResolveConfigDir(r.accountsConfigBaseDir, acc)
		if err != nil {
			return nil, fmt.Errorf("%w: resolve CODEX_HOME for account skills", skills.ErrCodexProfile)
		}
		if dir.Path != provision.home {
			otherHomes = append(otherHomes, dir.Path)
		}
	} else {
		// Nothing points this account's CLI anywhere else.
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("%w: resolve default CODEX_HOME for account skills", skills.ErrCodexProfile)
		}
		if dir := filepath.Join(home, ".codex"); dir != provision.home {
			otherHomes = append(otherHomes, dir)
		}
	}
	return skills.CodexBridgeSkillArgs(provision.home, otherHomes, provision.allowed)
}

// logCodexProvisioning logs every provisioning error and reports whether the
// candidate may still run. Skill install failures are logged only - exec
// surfaces a real error naturally if a skill the turn actually needed is
// missing. A profile failure (skills.ErrCodexProfile) is different: since
// 3a-2 the profile is the account's isolation boundary, so the candidate
// is skipped (fail closed) rather than run on a stale or missing layer.
func (r *Router) logCodexProvisioning(agent agents.Agent, acc accounts.Account, errs []error) (runnable bool) {
	runnable = true
	for _, provErr := range errs {
		if errors.Is(provErr, skills.ErrCodexProfile) {
			runnable = false
			log.Printf("router: agent %s on account %s skipped, codex profile unavailable: %v", agent.ID, acc.ID, provErr)
			continue
		}
		log.Printf("router: provisioning skill for agent %s on account %s: %v", agent.ID, acc.ID, provErr)
	}
	return runnable
}

// candidates orders active, non-cooldown accounts: a pinned preferredAccountID
// first (Amadeus#14 - an agent's AccountID, if it resolves to an active,
// non-cooldown account), then same brand as req.Brand (if a brand was
// requested), then every other active brand. The pinned account and the
// brand tier are explicit, direct targets, so accounts.Account.Local doesn't
// gate them; the final any-brand tier is a genuinely implicit fallback, so a
// Local account only appears there when allowLocalFallback is true (the
// resolved agent's AllowLocalFallback) - "sağlam modeller hiç Ollama'ya
// düşmesin" (Amadeus#14 spec).
func (r *Router) candidates(brand, preferredAccountID string, allowLocalFallback bool) []accounts.Account {
	return r.filterCandidates(brand, preferredAccountID, allowLocalFallback, func(id string) bool { return !r.inCooldown(id) })
}

// cooldownBlockedCandidates returns exactly the accounts that WOULD be
// candidates() right now if not for their own cooldown - every other
// candidates() filter (pin, brand, Local/allowLocalFallback, 6h's config-dir
// check) still applies, only the cooldown check is inverted. This is the
// set 1b's wait exists for: real, otherwise-eligible accounts that are only
// temporarily unavailable. Empty means waiting can never produce a
// candidate here (none exist for this brand/pin at all, or none resolve on
// this environment) - callers fail fast exactly as they did before 1b.
func (r *Router) cooldownBlockedCandidates(brand, preferredAccountID string, allowLocalFallback bool) []accounts.Account {
	return r.filterCandidates(brand, preferredAccountID, allowLocalFallback, r.inCooldown)
}

// filterCandidates is candidates()'s own selection logic, parameterized on
// the one thing 1b needs to invert: which side of "in cooldown" counts as
// eligible. keep(accountID) answers that; candidates() passes "not in
// cooldown" (today's behaviour), cooldownBlockedCandidates passes "in
// cooldown" (1b's own query - see its doc comment).
func (r *Router) filterCandidates(brand, preferredAccountID string, allowLocalFallback bool, keep func(accountID string) bool) []accounts.Account {
	var ordered []accounts.Account
	seen := make(map[string]bool)

	add := func(list []accounts.Account, allowLocal bool) {
		for _, a := range list {
			if seen[a.ID] || !keep(a.ID) || accounts.NativeOnlyBrand(a.Brand) {
				continue
			}
			if a.Local && !allowLocal {
				continue
			}
			// Amadeus#27 6h: an account's row is centrally synced to every
			// environment (centersync's ReplaceAll), but its actual
			// credential - the config directory ResolveConfigDir looks for -
			// only ever exists on whichever machine someone actually logged
			// into it on. Without this, a freshly-joined environment (or one
			// that received an account it was never logged into) would
			// still offer it as a candidate, and Route()'s failover loop
			// would burn a real exec.Run attempt discovering that before
			// moving on. Mirrors 3a-2's own codex-specific check ("a codex
			// candidate without a resolvable CODEX_HOME is skipped, not
			// run") - generalized here to every brand and moved ahead of
			// selection instead of after it. Deliberately as shallow as
			// that precedent (directory resolvability, not login-file
			// content - see internal/environment's loginState for the
			// deeper check EnvironmentsPanel's display uses instead) so it
			// never disagrees with existing test fixtures that stand up a
			// real-but-empty config dir. A Local account has no login by
			// definition (Account.Local's own doc comment) and is exempt;
			// an unconfigured accountsConfigBaseDir (no caller has ever
			// passed WithAccountsConfigBaseDir) skips the check entirely,
			// preserving prior behavior.
			if !a.Local && r.accountsConfigBaseDir != "" {
				if _, err := accounts.ResolveConfigDir(r.accountsConfigBaseDir, a); err != nil {
					continue
				}
			}
			seen[a.ID] = true
			ordered = append(ordered, a)
		}
	}

	if preferredAccountID != "" {
		if a, ok := r.pool.Resolve(preferredAccountID); ok && a.Active {
			add([]accounts.Account{a}, true)
		}
	}

	// Amadeus#27 1a: failover only within the SAME provider - "aynı
	// provider'ın hesapları arasında olur, hesaplar tükenince başka
	// provider'a geçilmez" (docs/specs/01-provider-coklu-hesap.md,
	// reversing #1's own earlier "aynı marka → herhangi bir marka"
	// decision, noted there as a deliberate conflict resolution). A
	// specific brand's own candidates are ALL this yields once one is
	// requested - the old unconditional "every active account, any brand"
	// tier below now only ever runs for a genuinely brand-agnostic caller
	// (brand == "" or "any"), which is the one remaining case with no
	// single provider to stay within in the first place.
	if brand != "" && brand != "any" {
		add(r.pool.ByBrand(brand), true)
		// AllowLocalFallback (Amadeus#14) stays orthogonal to 1a's
		// same-provider rule - the owner's explicit call, 2026-09-19: it is a
		// deliberate, per-agent opt-in to local compute once its OWN
		// provider is exhausted, not the silent any-provider failover 1a
		// removes. Only Local accounts reach it here, never a real other
		// provider (e.g. codex when brand is claude).
		if allowLocalFallback {
			add(localAccounts(r.pool.Active()), true)
		}
	} else {
		add(r.pool.Active(), allowLocalFallback)
	}

	return ordered
}

// localAccounts filters to accounts.Account.Local entries only - used to
// let AllowLocalFallback reach local compute without reopening 1a's
// same-provider rule to a real other provider.
func localAccounts(list []accounts.Account) []accounts.Account {
	out := make([]accounts.Account, 0, len(list))
	for _, a := range list {
		if a.Local {
			out = append(out, a)
		}
	}
	return out
}

func (r *Router) inCooldown(accountID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	until, ok := r.cooldownUntil[accountID]
	return ok && time.Now().Before(until)
}

func (r *Router) markCooldown(accountID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cooldownUntil[accountID] = time.Now().Add(r.cooldown)
}

// AccountCooldown reports when accountID's cooldown ends, ok only while it is
// in one. The same record candidates() reads.
//
// It and MarkAccountCooldown share the Router's cooldown record with a caller
// that picks accounts itself: the gateway's native main chat (H3.2c), whose
// accounts (accounts.NativeOnlyBrand) are never this Router's candidates, so
// what it marks changes no CLI turn's choice. AccountStatuses (GET
// /v1/accounts) shows those cooldowns as it shows a CLI account's.
func (r *Router) AccountCooldown(accountID string) (time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	until, ok := r.cooldownUntil[accountID]
	if !ok || !time.Now().Before(until) {
		return time.Time{}, false
	}
	return until, true
}

// MarkAccountCooldown puts accountID in cooldown for d (d <= 0: the Router's
// own cooldown, as markCooldown) and returns when it ends. A cooldown already
// running past that is kept: a short hint never cuts a longer one short.
func (r *Router) MarkAccountCooldown(accountID string, d time.Duration) time.Time {
	if d <= 0 {
		d = r.cooldown
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	until := time.Now().Add(d)
	if prev, ok := r.cooldownUntil[accountID]; ok && prev.After(until) {
		return prev
	}
	r.cooldownUntil[accountID] = until
	return until
}

// nextRetryAt reports the earliest cooldownUntil among
// cooldownBlockedCandidates - "is waiting worth it, and until when" (1b).
// ok is false when that set is empty: no account for this brand/pin would
// ever become a candidate by waiting (none exist, or none resolve on this
// environment - 6h), so the caller should fail exactly as it did before 1b.
func (r *Router) nextRetryAt(brand, preferredAccountID string, allowLocalFallback bool) (time.Time, bool) {
	blocked := r.cooldownBlockedCandidates(brand, preferredAccountID, allowLocalFallback)
	if len(blocked) == 0 {
		return time.Time{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var earliest time.Time
	for _, a := range blocked {
		until, ok := r.cooldownUntil[a.ID]
		if !ok {
			continue
		}
		if earliest.IsZero() || until.Before(earliest) {
			earliest = until
		}
	}
	if earliest.IsZero() {
		return time.Time{}, false
	}
	return earliest, true
}

// awaitAccountRecovery blocks until a cooldown-blocked account for this
// request might have recovered, or ctx is cancelled - the 1b behaviour
// ("tüm hesaplar tükenince bekle, limit yenilenince otomatik devam et"),
// shared by Route and RouteStream since both exhaust candidates() the same
// way (see each one's own call site).
//
// Returns ErrNoAvailableAccount immediately, without blocking, when no
// account would ever help - nextRetryAt's ok=false case, identical to the
// pre-1b behaviour for that case.
//
// notify (nil-safe) fires exactly once, right before the first sleep, with
// the earliest known retry time - RouteStream's caller uses it to emit a
// single "waiting_account" StreamEvent per wait onset; Route has no
// streaming callback and passes nil (docs/specs/01b's own noted scope
// limit: a single-mode task's wait has no live reason in the UI, only its
// lease staying "running" longer than usual). It is never called again on
// this call's own internal poll ticks below - only a fresh call to
// awaitAccountRecovery (a NEW exhaustion, after candidates were actually
// retried and failed again) notifies again.
//
// The wait itself polls internally (capped at r.accountWaitPollInterval per
// tick, never the full guessed cooldown) and keeps re-evaluating
// nextRetryAt rather than sleeping the whole guessed duration in one shot -
// a cooldown guess that didn't hold (isRateLimited fires again) or a
// brand-new account the owner adds mid-wait both surface within one poll tick
// instead of the full wait.
func (r *Router) awaitAccountRecovery(ctx context.Context, brand, preferredAccountID string, allowLocalFallback bool, notify func(time.Time)) error {
	retryAt, ok := r.nextRetryAt(brand, preferredAccountID, allowLocalFallback)
	if !ok {
		return ErrNoAvailableAccount
	}
	if notify != nil {
		notify(retryAt)
	}
	for {
		wait := time.Until(retryAt)
		if wait > r.accountWaitPollInterval {
			wait = r.accountWaitPollInterval
		}
		if wait < 0 {
			wait = 0
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		next, ok := r.nextRetryAt(brand, preferredAccountID, allowLocalFallback)
		if !ok {
			// Nothing is cooling down for this request shape any more -
			// either the guessed cooldown actually elapsed, or the account
			// pool changed underneath the wait. Either way candidates() now
			// has something to offer (or the caller's own empty-candidates
			// check will loop back here fresh) - hand control back.
			return nil
		}
		retryAt = next
	}
}

// linkReceipt puts a sub-agent link on rec. The line then also names the
// session and agent: a CLI receipt carries neither, and the per-participant
// sums need them. A zero link changes nothing.
func linkReceipt(rec *receipt.Receipt, link receipt.Link, sessionID, agentID string) {
	if link.IsZero() {
		return
	}
	link.Apply(rec)
	rec.SessionID, rec.AgentID = sessionID, agentID
}

func (r *Router) writeReceipt(rec receipt.Receipt) {
	// Receipt-write failures must not break routing - the CLI response still
	// reaches the caller. Faz 3's audit/receipt work can decide whether a
	// failed write should surface as a warning upstream.
	_ = r.receipts.Write(rec)
}
