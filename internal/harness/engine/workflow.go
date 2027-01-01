package engine

import (
	"context"
	"errors"
	"slices"
	"strings"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
	"amadeus/internal/harness/workflow"
)

// WorkflowDeps turns the Workflow tool on (H7.4a).
type WorkflowDeps struct {
	// Host runs the scripts; shared by every turn's registry.
	Host *workflow.Host
	// Runs are the scripts that go on after their turn (H7.4d; nil: none do).
	Runs *tools.WorkflowRuns
}

// registerWorkflow gives the main chat its Workflow tool, where Explore goes:
// never a sub-agent, a search worker, a room participant or a task run. Plan
// mode keeps it: it only reads.
func (d *Deps) registerWorkflow(registry *tools.Registry, wd *tools.Workdir, req Request, chatGate func() *approval.Gate, runGate func(context.Context) *approval.Gate) {
	if d == nil || d.Workflow == nil || d.Workflow.Host == nil || !req.MainChat || strings.TrimSpace(req.SessionID) == "" ||
		req.AgentID == "" || req.FilesystemAccess == agents.FilesystemAccessNone {
		return
	}
	root := wd.Root()
	// The chat's own Explore, registered just before: what a script's explore()
	// runs. Nil when this chat has none.
	explore, _ := registry.Get(tools.ToolExplore)
	helpers := func(gateOf func(context.Context) *approval.Gate, refused string) *tools.WorkflowAgents {
		return &tools.WorkflowAgents{
			Chat: registry, Store: d.Room, Agents: d.Agents, Control: d.AgentControl,
			Check: func(ctx context.Context, call tools.Call) (tools.Result, bool) {
				gate := gateOf(ctx)
				if gate == nil {
					return tools.Fail(tools.ClassDenied, "bu oturumda yardımcı bot çağrılamaz"), false
				}
				outcome := gate.Evaluate(ctx, req.SessionID, approval.NewID(), call)
				if !outcome.Allowed {
					outcome.Result.Output += refused
				}
				return outcome.Result, outcome.Allowed
			},
		}
	}
	cfg := tools.WorkflowConfig{
		Host: d.Workflow.Host, SessionID: req.SessionID, Explore: explore,
		Agents: helpers(func(context.Context) *approval.Gate { return chatGate() }, ""),
		Inner:  func() (*tools.Registry, tools.WorkflowCheck, error) { return d.workflowRegistry(req, root) },
	}
	// Not in plan mode: its wake turn could not read the answer.
	if !req.PlanMode && tools.WorkflowRunTools(registry, d.Workflow.Runs, req.SessionID) {
		cfg.Background = d.Workflow.Runs
		cfg.BackgroundAgents = helpers(runGate, " (arka planda kullanıcıya sorulamaz; gerekirse betiği run_in_background vermeden çalıştır)")
	}
	registry.Register(tools.NewWorkflow(cfg))
}

var noAsker = approval.AskerFunc(func(context.Context, approval.Request) (approval.Decision, error) {
	return approval.DecisionDeny, errors.New("soracak kimse yok")
})

// backgroundGate is the chat's gate for a script that may outlive its turn: the
// approval mode the person has chosen by now, what they allowed for the session
// in the turn that started it, and a refusal wherever a card would open.
func (d *Deps) backgroundGate(ctx context.Context, req Request, wd *tools.Workdir, turn *approval.Gate) *approval.Gate {
	if d.Room == nil || turn == nil {
		return nil
	}
	mode, err := d.Room.SessionApprovalMode(ctx, req.SessionID)
	if err != nil {
		return nil
	}
	if mode != "" {
		req.ApprovalMode = agents.ApprovalMode(mode)
	}
	req.AskExpiry, req.noAsker = nil, true
	req.NoCards = append(slices.Clone(req.NoCards), tools.ToolInviteAgent, tools.ToolWaitAgent)
	req.PreApproved = append(slices.Clone(req.PreApproved), turn.SessionGrants()...)
	return d.buildGate(req, wd)
}

// workflowRegistry is one run's own registry and gate. Its working directory is
// built anew from the chat's root, with the gateway's protected directories and
// without a read record, extra roots, jobs or checkpoints.
func (d *Deps) workflowRegistry(req Request, root string) (*tools.Registry, tools.WorkflowCheck, error) {
	inner := req
	inner.WorkDir = root
	inner.FilesystemAccess = agents.FilesystemAccessReadOnly // no jobs, no checkpoint recorder
	wd, err := d.sessionWorkdir(inner)
	if err != nil {
		return nil, nil, err
	}
	wd.ConfigureFiles(tools.FileScope{}) // a script's read is not the model's
	wd.ConfigurePathAccess(nil)

	// No allowlist, no pre-approval, no inherited mode and no ask: what would
	// open a card is refused. The person's deny rules and the audit apply.
	opts := []approval.Option{
		approval.WithPathAccess(wd), approval.WithAgentID(req.AgentID), approval.WithWorkdir(wd.Root()),
		approval.WithMemoryView(memoryView(req)), approval.WithApprovalMode(agents.ApprovalModeAsk),
		approval.WithNeverAsk(), approval.WithNeverAskFor("iş akışı"),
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
	gate := approval.NewGate(approval.DenyAll, opts...)

	var graph tools.GraphQuerier
	if d.KnowledgeGraph != nil {
		graph = d.KnowledgeGraph
	}
	check := func(ctx context.Context, callID string, call tools.Call) (tools.Result, bool) {
		outcome := gate.Evaluate(ctx, req.SessionID, callID, call)
		return outcome.Result, outcome.Allowed
	}
	registry := tools.NewWorkflowRegistry(wd, graph)
	d.hookPost(registry, req, wd.Root())
	return registry, check, nil
}
