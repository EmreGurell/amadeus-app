package engine

import (
	"strings"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
	"amadeus/internal/lsp"
)

// LSPDeps turns the LSP tool on (H8.4a, the gateway's -lsp).
type LSPDeps struct {
	// Pool is the language servers, shared by every turn.
	Pool *lsp.Pool
	// Dir is the managed directory; no file tool or Bash write reaches it.
	Dir string
	// AfterEdit turns on the note of a file's errors after Edit and Write
	// (H8.4b, -lsp-after-edit): what each session was last shown. Nil: off.
	AfterEdit *tools.LSPEditState
	// editBackend replaces Pool for the note (tests).
	editBackend tools.LSPEditBackend
}

// registerLSP gives the main chat its LSP tool, where Workflow goes: never a
// sub-agent, a search worker, a room participant, a task run or the raw MCP
// endpoint. Plan mode keeps it: it only reads.
func (d *Deps) registerLSP(registry *tools.Registry, wd *tools.Workdir, req Request) {
	if d == nil || d.LSP == nil || d.LSP.Pool == nil || !req.MainChat || strings.TrimSpace(req.SessionID) == "" ||
		req.AgentID == "" || req.FilesystemAccess == agents.FilesystemAccessNone {
		return
	}
	tool := tools.NewLSP(wd, d.LSP.Pool).WithScopeNote()
	if d.LSP.AfterEdit != nil {
		// The note goes where the tool goes: the main chat, native and bridge.
		var backend tools.LSPEditBackend = d.LSP.Pool
		if d.LSP.editBackend != nil {
			backend = d.LSP.editBackend
		}
		registry.SetAfterEdit(tools.NewLSPAfterEdit(wd, backend, d.LSP.AfterEdit, req.SessionID))
	}
	registry.Register(tool)
}
