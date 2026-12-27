package harness

import (
	"encoding/json"

	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// DecisionProxyRefused is the receipt decision of a CallTool call that named
// no deferred tool it could run (tools.Registry.ResolveProxy, H2.9d): nothing
// ran and the gate was not asked.
const DecisionProxyRefused = "proxy_refused"

// loopCall is one tool call as every path of the loop runs it (H2.9d). The
// embedded ToolCall is the call as the model made it: the conversation, the
// events' Tool and Input, the history line and the pending file keep it, so
// the provider pairs the result with its call. call is what runs: for a
// CallTool call its deferred target (ResolveProxy), for every other call the
// call itself. Everything that judges or records what runs - the plan lock,
// the gate (WouldAsk, Evaluate, Apply), parallel safety, dispatch, the
// receipt - reads call.
//
// Resolution happens once per path, before anything else (resolveCall in
// execute, executeDecided, batchable and startBatchCall). CallTool itself is
// not read-only at the gate and runs nothing (tools.NewCallTool): a path that
// skipped resolution would ask for an unknown tool and then run nothing.
type loopCall struct {
	ToolCall
	call tools.Call
	// target is the events' Target; nil for a direct call.
	target *router.ToolTarget
	// refused is the result of a CallTool call that names no deferred tool,
	// or carries arguments that are not an object: finished as is.
	refused *tools.Result
	// shown is what the tool_use event and the receipt carry of a direct
	// call's arguments when its tool masks them (tools.ShownInputTool, H7.3a
	// fix round 1: NotifyUser); nil shows them as the model made them.
	shown json.RawMessage
}

// resolveCall is the loop's one resolution of a call (loopCall).
func (l *Loop) resolveCall(c ToolCall) loopCall {
	lc := loopCall{ToolCall: c, call: tools.Call{ID: c.ID, Name: c.Name, Input: c.Input}}
	resolved, proxied, fail := l.registry.ResolveProxy(lc.call)
	if !proxied {
		if t, ok := l.registry.Get(c.Name); ok {
			if _, masks := t.(tools.ShownInputTool); masks {
				lc.shown = tools.ShownInput(t, c.Input)
			}
		}
		return lc
	}
	if fail != nil {
		lc.refused = fail
		return lc
	}
	lc.call = resolved
	lc.target = &router.ToolTarget{Tool: resolved.Name}
	if t, ok := l.registry.Get(resolved.Name); ok {
		if o, ok := t.(tools.ExternalOrigin); ok {
			lc.target.Connector, lc.target.Name = o.Connector(), o.ServerToolName()
		}
	}
	return lc
}

// useEvent is the tool_use event of lc: its arguments as shown (shownInput).
func (lc loopCall) useEvent() router.StreamEvent {
	return router.StreamEvent{Type: "tool_use", Tool: lc.Name, Input: lc.shownInput(), CallID: lc.ID, Target: lc.target}
}

// shownInput is the call's arguments as its events and receipt show them.
func (lc loopCall) shownInput() json.RawMessage {
	if lc.shown != nil {
		return lc.shown
	}
	return lc.Input
}

// receiptCall is what ran, with the arguments as shown for a direct call.
func (lc loopCall) receiptCall() tools.Call {
	c := lc.call
	if lc.shown != nil {
		c.Input = lc.shown
	}
	return c
}

// asCall is the call as the model made it, in the shape a pending file keeps.
func (lc loopCall) asCall() tools.Call {
	return tools.Call{ID: lc.ID, Name: lc.Name, Input: lc.Input}
}
