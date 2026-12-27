package engine

import (
	"context"
	"slices"
	"strings"

	"amadeus/internal/computer"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// ComputerDeps turns the Computer tools on (H9.1g, the gateway's -computer).
type ComputerDeps struct {
	Service *computer.Service
	// Dir is the managed directory; no file tool or Bash write reaches it.
	Dir string
}

// registerComputer gives a main chat of a bot the person chose the Computer
// tool, beside Browser, and so such a bot as a main chat's sub-agent (H9.1j):
// never a search worker, a group chat's
// participant, a task run or the raw MCP endpoint.
func (d *Deps) registerComputer(registry *tools.Registry, req Request) {
	if d.computerFor(req) {
		registry.Register(tools.NewComputer(tools.ComputerHost{Backend: d.Computer.Service, Chat: req.SessionID, Agent: req.AgentID, Over: req.SubagentOf}))
	}
}

func (d *Deps) computerFor(req Request) bool {
	return d != nil && d.Computer != nil && d.Computer.Service != nil && (req.MainChat || req.SubagentOf != "") &&
		strings.TrimSpace(req.SessionID) != "" && d.Computer.Service.AgentAllowed(req.AgentID)
}

// registerComputerAct binds both tools to the gate's card, which the registry
// comes before. No ComputerAct in the CLI's plan mode; the native plan lock
// refuses it by its tier.
func (d *Deps) registerComputerAct(b Bridge, req Request) {
	if !d.computerFor(req) || !slices.Contains(b.Registry.Names(), tools.ToolComputer) {
		return
	}
	host := tools.ComputerHost{Backend: d.Computer.Service, Chat: req.SessionID, Agent: req.AgentID, Over: req.SubagentOf}
	if gate := b.Gate; gate != nil && (req.UnsandboxCard || req.SubagentOf != "") { // a person reads the turn
		host.Confirm = func(ctx context.Context, call tools.Call, summary string) (bool, string) {
			out := gate.ConfirmAs(ctx, req.SessionID, approval.ComputerRule, approval.RiskExternal, call, summary)
			return out.Allowed, out.Result.Output
		}
	}
	b.Registry.Replace(tools.ToolComputer, tools.NewComputer(host))
	if !req.PlanMode {
		b.Registry.Register(tools.NewComputerAct(host))
	}
}
