package engine

import (
	"context"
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
}

// registerWorkflow gives the main chat its Workflow tool, where Explore goes:
// never a sub-agent, a search worker, a room participant or a task run. Plan
// mode keeps it: it only reads.
func (d *Deps) registerWorkflow(registry *tools.Registry, wd *tools.Workdir, req Request) {
	if d == nil || d.Workflow == nil || d.Workflow.Host == nil || !req.MainChat || strings.TrimSpace(req.SessionID) == "" ||
		req.AgentID == "" || req.FilesystemAccess == agents.FilesystemAccessNone {
		return
	}
	root := wd.Root()
	// The chat's own Explore, registered just before: what a script's explore()
	// runs. Nil when this chat has none.
	explore, _ := registry.Get(tools.ToolExplore)
	registry.Register(tools.NewWorkflow(tools.WorkflowConfig{
		Host: d.Workflow.Host, SessionID: req.SessionID, Explore: explore,
		Inner: func() (*tools.Registry, tools.WorkflowCheck, error) { return d.workflowRegistry(req, root) },
	}))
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
