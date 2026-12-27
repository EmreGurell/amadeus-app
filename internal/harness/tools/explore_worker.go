package tools

import (
	"context"

	"amadeus/internal/harness/room"
)

// The search worker's tools (H6.3a): Read, Grep, Glob, the code graph when there
// is one, and ReturnResult. Nothing else: no room tool, no memory, no web, no
// shell, no app control, no project sources, no skills and no external MCP.
// The registry is built for this role alone, not by subtracting from another
// one, so a tool added to the others later does not reach the worker.

// exploreStepLimits is the worker's tool-call budget per depth. The native loop
// also gets it as its turn limit; on the Claude bridge the CLI has no such flag,
// so this wrapper is what enforces it there.
var exploreStepLimits = map[string]int{ExploreQuick: 10, ExploreMedium: 20, ExploreThorough: 40}

// ExploreStepLimit is the step budget of a depth (the medium one for an unknown).
func ExploreStepLimit(depth string) int {
	if n, ok := exploreStepLimits[depth]; ok {
		return n
	}
	return exploreStepLimits[ExploreMedium]
}

// ExploreWorkerConfig is what the worker's registry is built from.
type ExploreWorkerConfig struct {
	Workdir   *Workdir
	Graph     GraphQuerier // nil: no CodeGraph
	Store     *room.Store
	SessionID string
	Schema    string // the normalized result schema the search was invited with
	Gate      *ExploreGate
	// Steps is the tool-call budget; 0 means none.
	Steps int
}

// NewExploreWorkerRegistry builds the worker's registry.
func NewExploreWorkerRegistry(cfg ExploreWorkerConfig) *Registry {
	r := NewRegistry()
	r.Register(NewReadFile(cfg.Workdir))
	r.Register(NewGrep(cfg.Workdir))
	r.Register(NewGlob(cfg.Workdir))
	if cfg.Graph != nil {
		r.Register(NewGraphQuery(cfg.Workdir.Root(), cfg.Graph))
	}
	r.Register(NewReturnResult(cfg.Store, cfg.SessionID, cfg.Schema))
	installExploreGuard(r, cfg.Gate, cfg.SessionID, cfg.Steps)
	return r
}

// installExploreGuard puts a search's guard and lease on a worker's registry (no
// gate: none). The project worker and the web worker share it, so both are held
// to the same step budget and the same cut-off.
func installExploreGuard(r *Registry, gate *ExploreGate, sessionID string, steps int) {
	if gate == nil {
		return
	}
	// Counts the worker's calls and refuses the ones past its budget, telling
	// it to hand in what it has. ReturnResult is never counted or refused.
	r.SetGuard(func(call Call) (Result, bool) {
		// A search that is over (its worker could not be stopped, or the
		// gateway restarted) leaves the worker no tool at all, so a worker
		// that outlives it cannot read the project.
		if !gate.Live(sessionID) {
			return Fail(ClassDenied, "arama bitti: araç çağrısı reddedildi."), true
		}
		// The result is in: nothing more to read, nothing more to return.
		if gate.Done(sessionID) {
			return Fail(ClassDenied, "arama bitti: sonucunu verdin, yeni araç çağrısı yapma."), true
		}
		if CanonicalToolName(call.Name) == ToolReturnResult || gate.step(sessionID, steps) {
			return Result{}, false
		}
		return Fail(ClassInvalidInput, "adım sınırı doldu: aramaya devam edemezsin. Elindekilerle şimdi ReturnResult çağır; bulamadıklarını not_found'a yaz."), true
	})
	// Every call that passed the guard runs under the search's own context
	// and is counted: the cut-off cancels it, waits briefly for it and drops
	// its result, so a call the guard let through cannot keep reading.
	r.SetLease(func(ctx context.Context, call Call) (context.Context, func(Result) Result, Result, bool) {
		l, leased, ok := gate.lease(sessionID, ctx)
		if !ok {
			return nil, nil, Fail(ClassDenied, "arama bitti: araç çağrısı reddedildi."), true
		}
		return leased, l.end, Result{}, false
	})
}

// ExploreWorkerToolNames is the exact tool set of a worker (CodeGraph only when
// the gateway has a graph), for tests and for the bridge's allow-list check.
func ExploreWorkerToolNames(withGraph bool) []string {
	names := []string{ToolRead, ToolGrep, ToolGlob}
	if withGraph {
		names = append(names, ToolCodeGraph)
	}
	return append(names, ToolReturnResult)
}
