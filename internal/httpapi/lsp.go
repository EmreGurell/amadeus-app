package httpapi

import (
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
	"amadeus/internal/lsp"
)

// EnableLSP turns the LSP tool on (the gateway's -lsp, H8.4a). dir is the
// managed directory with the language servers; every server runs in the
// cage whatever -bash-sandbox says. Called once at start, before any turn is
// built.
func (d *HarnessDeps) EnableLSP(dir string) {
	if d == nil || d.Engine == nil {
		return
	}
	launcher := &lsp.Launcher{Cage: tools.LSPCagePolicy}
	pool := lsp.NewPool(lsp.Config{Dir: dir, Start: launcher.Start})
	d.Engine.LSP = &engine.LSPDeps{Pool: pool, Dir: dir}
}

// EnableLSPAfterEdit turns on the note of a file's errors after Edit and Write
// (the gateway's -lsp-after-edit, H8.4b). It needs EnableLSP first; without it
// nothing happens. Called once at start, before any turn is built.
func (d *HarnessDeps) EnableLSPAfterEdit() {
	if d == nil || d.Engine == nil || d.Engine.LSP == nil || d.Engine.LSP.Pool == nil {
		return
	}
	d.Engine.LSP.AfterEdit = tools.NewLSPEditState()
}

// StopLSP closes every language server, process groups included (the
// gateway's shutdown). A no-op when it is off.
func StopLSP(d *HarnessDeps) {
	if d != nil && d.Engine != nil && d.Engine.LSP != nil && d.Engine.LSP.Pool != nil {
		d.Engine.LSP.Pool.Close()
	}
}
