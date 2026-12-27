package router

import "context"

// CodexCallWatch hears what Codex's own session file says about the bridged
// tool calls of one turn. `codex exec --json` hides the call's real id and
// says nothing at all when the model ends a code-mode cell that is still
// waiting on a call; the session file has both. Only a bridged turn carries
// one; an executor that cannot read the file ignores it and the turn runs as
// it does without.
//
// CallEnded and CellEnded run on the executor's watcher goroutine, before
// RunStream returns, and never at the same time as each other. Ids are Codex's
// own (the ones its tools/call request carries), already checked for shape.
type CodexCallWatch struct {
	// Awaiting reports whether a call of this turn is still waiting on a
	// person, so there is something an ended call could withdraw.
	Awaiting func() bool
	// CallEnded: the call has finished in Codex, with a result or an error.
	CallEnded func(threadID, callID string)
	// CellEnded: the code-mode cell that item started was terminated or ran
	// out, and every call of it still running was dropped with it.
	CellEnded func(threadID, itemID string)
	// Unordered: a call's result is about to be published although the file
	// has not told which call that was. From here on any call now waiting may
	// be the one, so a later callback must not withdraw it; calls asked after
	// this are not affected.
	Unordered func()
}

type codexCallWatchKey struct{}

// WithCodexCallWatch attaches watch to the turn running under ctx.
func WithCodexCallWatch(ctx context.Context, watch *CodexCallWatch) context.Context {
	if watch == nil {
		return ctx
	}
	return context.WithValue(ctx, codexCallWatchKey{}, watch)
}

// CodexCallWatchFrom is ctx's watch, or nil.
func CodexCallWatchFrom(ctx context.Context) *CodexCallWatch {
	watch, _ := ctx.Value(codexCallWatchKey{}).(*CodexCallWatch)
	return watch
}
