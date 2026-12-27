package engine

import (
	"errors"
	"fmt"
	"strings"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/tools"
)

// ExploreDeps turns the Explore tool on (H6.3a, the gateway's -explore). Nil on
// Deps: no session's tool list, schema or prompt changes by a byte.
type ExploreDeps struct {
	// Gate holds the searches in flight; shared by every turn's registry.
	Gate *tools.ExploreGate
	// Dispatcher queues a worker's turn.
	Dispatcher tools.ExploreDispatcher
	// Cooling says whether an account is cooling down (nil: none is).
	Cooling func(accountID string) bool
	// AccountFailed hears which account failed a search for a reason that is the
	// account's, and the class of the failure, so the next search starts
	// elsewhere (nil: nobody listens).
	AccountFailed func(accountID string, f tools.ExploreFailure)
	// Web turns on where=web, the internet search (the gateway's -explore-web,
	// H3.5a). False: Explore's schema, description and behavior are exactly as
	// they were.
	Web bool
}

// ErrExploreAccount is a search worker's account refusal: the account the
// dispatch chose is gone, inactive or no longer one a search may run on. The
// gateway reads it as a failure of the account, so the next model may try.
var ErrExploreAccount = errors.New("engine: arama hesabı kullanılamıyor")

func (e *ExploreDeps) ready() bool {
	return e != nil && e.Gate != nil && e.Dispatcher != nil
}

// exploreWorker says whether req is a search worker's turn: explore is on and the
// request carries the gateway's own mark (Request.ExploreWorker, read from the
// queued command's server-written origin; an HTTP request cannot write it). The
// id's shape is only a sanity check. Neither the agent table nor the room is
// read, so the answer is the same at every point of building the turn.
func (d *Deps) exploreWorker(req Request) bool {
	return d != nil && d.Explore.ready() && req.ExploreWorker &&
		strings.HasPrefix(req.AgentID, tools.ExploreIDPrefix) && strings.TrimSpace(req.SessionID) != ""
}

// ExploreWebWorker says whether req is an internet search worker's turn: a search
// worker (see exploreWorker) that carries the gateway's own where=web mark, on a
// gateway that has -explore-web on. Like the worker mark it is read from the
// queued command's server-written origin, never from a caller's body.
func (d *Deps) ExploreWebWorker(req Request) bool {
	return d.exploreWorker(req) && req.ExploreWeb && d.Explore.Web
}

// resolveExplore is Resolve for a search worker. The account is the one the
// dispatch chose (Request.AccountID): active, never Codex, and either a Claude
// account (served over the CLI bridge, like a brand participant) or a local one
// on the native engine. The agent is made up here and written nowhere.
func (d *Deps) resolveExplore(req Request) (agents.Agent, accounts.Account, agents.EngineMode, error) {
	id := strings.TrimSpace(req.AccountID)
	if id == "" {
		return agents.Agent{}, accounts.Account{}, "", fmt.Errorf("engine: arama işçisi için hesap seçilmemiş")
	}
	// A web search's turn on a gateway that no longer has -explore-web on does not
	// run as a project search in an empty directory: it does not run.
	if req.ExploreWeb && !d.Explore.Web {
		return agents.Agent{}, accounts.Account{}, "", fmt.Errorf("engine: internet araması bu gateway'de kapalı")
	}
	account, ok := d.Accounts.Resolve(id)
	if !ok {
		return agents.Agent{}, accounts.Account{}, "", ErrExploreAccount
	}
	// The same test the candidate list used (tools.ExploreEligibility): whatever
	// it lists resolves here, and a Claude API-key, remote or Codex account never.
	kind := tools.ExploreEligibility(account)
	if kind == tools.ExploreKindLocal && d.ExploreWebWorker(req) {
		// An internet search runs on the Claude CLI's own WebSearch: a local
		// model has none, so it is no account for it.
		return agents.Agent{}, accounts.Account{}, "", ErrExploreAccount
	}
	switch kind {
	case tools.ExploreKindLocal:
		agent := agents.Agent{
			ID: req.AgentID, Name: "Arama", Brand: account.Brand, AccountID: account.ID, Model: req.Model,
			FilesystemAccess: agents.FilesystemAccessReadOnly, Engine: agents.EngineNative,
			Memory: agents.Memory{Isolated: true, WritePolicy: agents.MemoryWritePolicyNone},
		}
		return agent, account, agents.EngineNative, nil
	case tools.ExploreKindClaude:
		// The zero agent, as a brand participant's: the CLI route takes the account
		// and the model the dispatch carries.
		return agents.Agent{}, account, agents.EngineCLI, nil
	}
	return agents.Agent{}, accounts.Account{}, "", ErrExploreAccount
}

// exploreWorkerRegistry is the worker's own registry (tools.ExploreWorkerToolNames).
func (d *Deps) exploreWorkerRegistry(wd *tools.Workdir, req Request) *tools.Registry {
	if d.ExploreWebWorker(req) {
		// WebFetch and ReturnResult only; the directory it runs in is empty and
		// no project tool is registered (tools.ExploreWebWorkerToolNames).
		schema, _ := tools.ExploreWebResultSchema()
		cfg := tools.ExploreWebWorkerConfig{Store: d.Room, SessionID: req.SessionID, Schema: schema, Gate: d.Explore.Gate,
			Steps: tools.ExploreStepLimit(tools.ExploreMedium)}
		if req.MaxTurns > 0 {
			cfg.Steps = req.MaxTurns
		}
		return tools.NewExploreWebWorkerRegistry(cfg)
	}
	schema, _ := tools.ExploreResultSchema()
	cfg := tools.ExploreWorkerConfig{
		Workdir: wd, Store: d.Room, SessionID: req.SessionID, Schema: schema, Gate: d.Explore.Gate,
		Steps: tools.ExploreStepLimit(tools.ExploreMedium),
	}
	if req.MaxTurns > 0 {
		cfg.Steps = req.MaxTurns
	}
	if d.KnowledgeGraph != nil {
		cfg.Graph = d.KnowledgeGraph
	}
	return tools.NewExploreWorkerRegistry(cfg)
}

// registerExplore gives the main chat its Explore tool. Plan mode keeps it: the
// tool only reads the project, through a worker that cannot write it.
func (d *Deps) registerExplore(registry *tools.Registry, wd *tools.Workdir, req Request) {
	if d == nil || !d.Explore.ready() || !req.MainChat || d.Room == nil || strings.TrimSpace(req.SessionID) == "" || req.AgentID == "" {
		return
	}
	maxTurns, maxCostUSD := d.RoomMaxTurns, d.RoomMaxCostUSD
	if maxTurns <= 0 {
		maxTurns = room.DefaultMaxTurns
	}
	if maxCostUSD <= 0 {
		maxCostUSD = room.DefaultMaxCostUSD
	}
	cfg := tools.ExploreConfig{
		Store: d.Room, Dispatcher: d.Explore.Dispatcher, Control: d.AgentControl, Accounts: d.Accounts, Agents: d.Agents,
		Cooling: d.Explore.Cooling, AccountFailed: d.Explore.AccountFailed, Gate: d.Explore.Gate, Workdir: wd, Web: d.Explore.Web,
		AgentID: req.AgentID, SessionID: req.SessionID, TurnID: req.TurnID,
		MaxTurns: maxTurns, MaxCostUSD: maxCostUSD, Settle: d.SettleResult,
	}
	if d.LaneYield != nil {
		sessionID := req.SessionID
		cfg.LaneYield = func() func() { return d.LaneYield(sessionID) }
	}
	registry.Register(tools.NewExplore(cfg))
}

// stripExploreRequest takes from a worker's request everything that would give
// it a tool or a prompt part beyond the worker set: hosts, questioner, plan
// switches, external tools, project text and sources. The instruction file is
// skipped and the memory block is left out by the callers.
func stripExploreRequest(req Request) Request {
	req.Findings = false
	req.Tasks, req.Goals, req.Notices, req.Artifacts, req.Wakeup, req.Automations, req.Files = nil, nil, nil, nil, nil, nil, nil
	req.Questioner, req.PlanApprover, req.PlanEntered, req.ExternalTools, req.ExternalClassifier = nil, nil, nil, nil, nil
	req.HookNotice = nil
	req.PluginRequest = nil
	req.PlanSwitch, req.PlanOff, req.MainChat, req.SubagentBrowser, req.SubagentOf = false, false, false, false, ""
	req.ProjectName, req.ProjectInstructions, req.ProjectSourceIndex, req.ChatProjectID = "", "", "", 0
	req.SkipInstructionFiles = true
	// The main chat's approval mode and standing permissions are not the
	// worker's: its gate has no ask at all (buildExploreGate).
	req.ApprovalMode, req.InheritedApprovalMode, req.PreApproved, req.NoCards, req.AskExpiry = "", "", nil, nil, nil
	req.MemoryIsolated, req.MemoryReadOnly = true, true
	req.FilesystemAccess = agents.FilesystemAccessReadOnly
	return req
}

// ExploreWorker says whether the request is a search worker's turn, for the
// gateway layer's own guards.
func (d *Deps) ExploreWorker(req Request) bool { return d.exploreWorker(req) }

// buildExploreGate is the worker's gate: no allowlist, no pre-approval, no
// inherited mode, no path grants, and no ask (approval.WithNeverAsk), so what
// would open a card is refused on the spot, in every mode. The person's deny
// rules and the audit still apply. The agent's own policy is not read: the
// worker has no record.
func (d *Deps) buildExploreGate(req Request, wd *tools.Workdir) *approval.Gate {
	opts := []approval.Option{
		approval.WithPathAccess(wd), approval.WithAgentID(req.AgentID), approval.WithWorkdir(req.WorkDir),
		approval.WithMemoryView(memoryView(req)), approval.WithApprovalMode(agents.ApprovalModeAsk), approval.WithNeverAsk(),
	}
	if d.Rules != nil {
		opts = append(opts, approval.WithRules(d.Rules))
	}
	if d.Hooks != nil {
		opts = append(opts, approval.WithHooks(d.Hooks))
	}
	if d.AuditPath != "" {
		opts = append(opts, approval.WithAudit(d.AuditPath))
	}
	return approval.NewGate(approval.DenyAll, opts...)
}
