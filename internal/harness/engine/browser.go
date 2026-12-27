package engine

import (
	"context"
	"slices"
	"strings"

	"amadeus/internal/agents"
	"amadeus/internal/browser"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

// BrowserDeps turns the Browser tool on (H9.1a, the gateway's -browser).
type BrowserDeps struct {
	// Service is the one browser process, shared by the chats; each has a page
	// and cookies of its own.
	Service *browser.Service
	// Dir is the managed directory; no file tool or Bash write reaches it.
	Dir string
}

// registerBrowser gives the main chat its Browser tool, where LSP goes, and so a
// main chat's sub-agents (H9.1f): never a search worker, a group chat's
// participant, a task run or the raw MCP endpoint. It reads no file of the person's, so file access does not decide it.
// Plan mode keeps it: it only looks.
func (d *Deps) registerBrowser(registry *tools.Registry, req Request) {
	if !d.browserFor(req) {
		return
	}
	// It names its bot from the start: closed to that bot before
	// registerBrowserAct runs, it stays in the list and is refused.
	registry.Register(tools.NewBrowser(d.Browser.Service, req.SessionID).WithLogins(tools.BrowserLoginHost{Backend: d.Browser.Service, Agent: req.AgentID}))
}

func (d *Deps) browserFor(req Request) bool {
	return d != nil && d.Browser != nil && d.Browser.Service != nil && (req.MainChat || req.SubagentBrowser) &&
		strings.TrimSpace(req.SessionID) != "" && req.AgentID != "" && d.Browser.Service.AgentAllowed(req.AgentID)
}

// registerBrowserAct gives the same chat BrowserAct (H9.1b), but not in the
// CLI's plan mode; the native plan lock refuses it by its tier. The card is
// the gate's, bound only where a person reads the turn (UnsandboxCard says so
// for every main chat turn, SubagentBrowser for a sub-agent's): elsewhere what needs one is refused.
func (d *Deps) registerBrowserAct(b Bridge, req Request) {
	// The person may have given or taken it since the registry was built.
	if !d.browserFor(req) || !slices.Contains(b.Registry.Names(), tools.ToolBrowser) {
		return
	}
	// The remembered logins (H9.1d) need the gate, which the registry comes
	// before.
	logins := tools.BrowserLoginHost{Backend: d.Browser.Service, Agent: req.AgentID, Confirm: browserCard(b, req)}
	b.Registry.Replace(tools.ToolBrowser, tools.NewBrowser(d.Browser.Service, req.SessionID).WithLogins(logins))
	if req.PlanMode {
		return
	}
	b.Registry.Register(tools.NewBrowserAct(d.browserActHost(b, req)))
}

func (d *Deps) browserActHost(b Bridge, req Request) tools.BrowserActHost {
	host := tools.BrowserActHost{Backend: d.Browser.Service, Chat: req.SessionID, Confirm: browserCard(b, req)}
	host.Bind = func() { d.Browser.Service.Bind(req.SessionID, req.AgentID) }
	// Files of the person's (H9.1c-2): upload where SendFileToUser may read
	// them, download where Write may write.
	if req.FilesystemAccess != agents.FilesystemAccessNone {
		host.Workdir = b.workdir
		host.Save = req.FilesystemAccess != agents.FilesystemAccessReadOnly
		if req.Files != nil {
			host.Files = &tools.FileHost{Snapshot: req.Files.Snapshot}
			host.Files.CheckRead, _ = fileGateCalls(b.Gate, req.SessionID, approval.BrowserRule, false)
		}
		if gate := b.Gate; gate != nil {
			host.CheckWrite = func(call tools.Call, path string) *tools.Result { return gate.WriteRefused(req.SessionID, call, path) }
		}
	}
	return host
}

// browserCard opens the browser's once-only card; nil where nobody reads the
// turn.
func browserCard(b Bridge, req Request) func(context.Context, tools.Call, string) (bool, string) {
	gate := b.Gate
	if gate == nil || !(req.UnsandboxCard || req.SubagentBrowser) {
		return nil
	}
	return func(ctx context.Context, call tools.Call, summary string) (bool, string) {
		out := gate.ConfirmAs(ctx, req.SessionID, approval.BrowserRule, approval.RiskExternal, call, summary)
		return out.Allowed, out.Result.Output
	}
}
