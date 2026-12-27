package approval

// The user's own hooks (H8.1a). They only narrow: a hook refuses a call or has
// no say.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"amadeus/internal/harness/tools"
)

// hooksFileName is internal/harness/hooks.FileName, repeated so the gate sees
// only HookSource. It is one of the gate's own files: no tool writes it.
const hooksFileName = "hooks.json"

// HookSource runs the user's PreToolUse hooks (internal/harness/hooks). by is
// the hook that blocked, "" for none; ran says whether any hook matched.
type HookSource interface {
	PreToolUse(ctx context.Context, tool string, input json.RawMessage, sessionID, dir string) (ran bool, by, reason string)
}

// WithHooks asks h before any mode, grant or card may let a call through.
func WithHooks(h HookSource) Option {
	return func(g *Gate) { g.hooks = h }
}

// WithHookWarn gives this gate's hooks a way to the chat for saying that one
// could not run.
func WithHookWarn(warn tools.HookWarn) Option {
	return func(g *Gate) { g.hookWarn = warn }
}

// runHooks reports the refusal of a call a hook blocked, or that was cancelled
// while its hooks ran.
func (g *Gate) runHooks(ctx context.Context, sessionID string, req Request, call tools.Call) (Outcome, bool) {
	if g.hooks == nil {
		return Outcome{}, false
	}
	// The call's own tool name: req.Tool is fs_access for a folder outside the
	// root, which must not take a call past a hook on Read.
	tool := tools.CanonicalToolName(call.Name)
	if req.External {
		tool = req.Tool
	}
	hookCtx := ctx
	if g.hookWarn != nil {
		hookCtx = tools.WithHookWarn(ctx, g.hookWarn)
	}
	ran, by, reason := g.hooks.PreToolUse(hookCtx, tool, call.Input, sessionID, g.workdir)
	record := Record{
		Time: time.Now(), SessionID: sessionID, Tool: tool, Via: req.Via,
		Signature: strings.Join(req.Signatures, ","),
		Decision:  DecisionDeny, Risk: req.Risk, Summary: req.Summary,
	}
	var text string
	switch {
	case by != "":
		record.Rule, record.Reason = "hook:"+by, reason
		text = fmt.Sprintf("Hook %q bu çağrıyı engelledi.", by)
		if reason != "" {
			text = fmt.Sprintf("Hook %q bu çağrıyı engelledi: %s", by, reason)
		}
	case ran && ctx.Err() != nil:
		// The hooks did not finish: nothing may pass on their silence.
		record.Reason = ctx.Err().Error()
		text = fmt.Sprintf("onay alınamadı: %v", ctx.Err())
	default:
		return Outcome{}, false
	}
	g.record(record)
	return Outcome{Decision: DecisionDeny, Request: req,
		Result: tools.FailWithCode(tools.CodeApprovalDenied, tools.ClassDenied, "%s", text)}, true
}
