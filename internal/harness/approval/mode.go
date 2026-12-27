package approval

import (
	"errors"
	"strings"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
)

func WithApprovalMode(mode agents.ApprovalMode) Option {
	return func(g *Gate) {
		if agents.ValidApprovalMode(mode) {
			g.mode.Store(string(mode))
		}
	}
}

// WithInheritedFullAuto runs the gate in full_auto because the conversation
// that invited this agent into its room is in full_auto (docs/agent/
// room-approval-inheritance.md). base is what the agent would run under
// without that inheritance: RevokeInherited returns to it, never to anything
// wider. The decision rules are exactly full_auto's - RiskBlocked and
// app-control writes stay manual - and the audit reason says "inherited".
func WithInheritedFullAuto(base agents.ApprovalMode) Option {
	return func(g *Gate) {
		if base == "" || !agents.ValidApprovalMode(base) {
			base = agents.ApprovalModeAsk
		}
		g.inheritedBase = base
		g.mode.Store(string(agents.ApprovalModeFullAuto))
		g.inherited.Store(true)
	}
}

// RevokeInherited drops an inherited full_auto back to the gate's own base
// mode and reports whether it did anything. It is the only way down; a gate
// with its own mode is untouched, and nothing here can raise a mode.
//
// The mode drops before the flag, and automaticMode reads the flag before the
// mode, so a decision racing a revoke never logs an inherited full_auto
// without its ":inherited" audit label (at worst a base-mode decision carries
// a stale label, which over-reports rather than hides the inheritance).
func (g *Gate) RevokeInherited() bool {
	if !g.inherited.Load() {
		return false
	}
	g.mode.Store(string(g.inheritedBase))
	return g.inherited.CompareAndSwap(true, false)
}

func WithWorkdir(root string) Option {
	return func(g *Gate) { g.workdir = root }
}

// Root is the session root the Gate judges Bash cd and workdir scope from
// (WithWorkdir), "" when none was given or g is nil. The plan lock reads it
// for CallTier.
func (g *Gate) Root() string {
	if g == nil {
		return ""
	}
	return g.workdir
}

func (g *Gate) modeAllows(req Request) bool {
	return g.modeAllowsAt(req, g.currentMode())
}

func (g *Gate) modeAllowsAt(req Request, mode string) bool {
	if req.Risk == RiskBlocked {
		return false
	}
	// App-control writes are never automatic, whatever the mode: the user's
	// own app state changes only on a fresh human decision (D11).
	if tools.IsAppControlWrite(req.Tool) {
		return false
	}
	tool := tools.CanonicalToolName(req.Tool)
	if mode == string(agents.ApprovalModeFullAuto) {
		return true
	}
	if mode != string(agents.ApprovalModeAutoRisky) {
		return false
	}
	if req.External {
		return req.Risk == RiskNone
	}
	if req.Tool == "fs_access" {
		return req.Risk == RiskPathRead
	}
	switch tool {
	case tools.ToolWrite, tools.ToolEdit:
		return true
	case tools.ToolBash:
		return !RiskyIn(bashCommand(req), g.workdir, req.CommandWorkdir)
	default:
		return false
	}
}

// SetMode changes subsequent calls without widening any standing permission.
func (g *Gate) SetMode(mode agents.ApprovalMode) error {
	if mode == "" || !agents.ValidApprovalMode(mode) {
		return errors.New("geçersiz onay modu: ask, auto_risky veya full_auto olmalı")
	}
	g.mode.Store(string(mode))
	return nil
}

func (g *Gate) currentMode() string {
	if mode := g.mode.Load(); mode != nil {
		return mode.(string)
	}
	return string(agents.ApprovalModeAsk)
}

// AcceptEdits lets this Gate's file edits (Write, Edit) through
// without asking, for the rest of the Gate's life. It is what an approved plan
// continued in "acceptEdits" asks for; shell commands, paths outside the
// workdir and anything blocked are decided as before.
func (g *Gate) AcceptEdits() { g.acceptEdits.Store(true) }

// acceptEditsMode is the audit reason of an edit let through by AcceptEdits.
const acceptEditsMode = "accept_edits"

func (g *Gate) automaticMode(req Request) string {
	if req.Rule != "" {
		// An ask rule's card is answered by a person in every mode (H5.1c),
		// also when the mode changes while it waits (Broker.SetChatMode).
		return ""
	}
	inherited := g.inherited.Load() // before the mode; see RevokeInherited
	mode := g.currentMode()
	if g.modeAllowsAt(req, mode) {
		if mode == string(agents.ApprovalModeFullAuto) && inherited {
			return mode + ":inherited"
		}
		return mode
	}
	if g.acceptEdits.Load() && req.Risk != RiskBlocked && !req.External && isFileEdit(req.Tool) {
		return acceptEditsMode
	}
	return ""
}

// markAutomatic runs only after the broker claims a live waiter. Keeping the
// deciding mode by ID preserves its audit reason if the user changes it again.
func (g *Gate) markAutomatic(req Request) bool {
	mode := g.automaticMode(req)
	if mode == "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.automatic == nil {
		g.automatic = make(map[string]string)
	}
	g.automatic[req.ID] = mode
	return true
}

func (g *Gate) takeAutomatic(id string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	mode := g.automatic[id]
	delete(g.automatic, id)
	return mode
}

func (g *Gate) allowByMode(req Request, mode string) Outcome {
	g.record(Record{
		Time: time.Now(), SessionID: req.SessionID, Tool: req.Tool, Via: req.Via,
		Signature: strings.Join(req.Signatures, ","), Decision: DecisionAuto,
		Risk: req.Risk, Reason: "mode:" + mode, Summary: req.Summary,
	})
	return g.allowOutcome(req, DecisionAuto)
}

// isFileEdit reports whether tool is Write or Edit, in either spelling.
func isFileEdit(tool string) bool {
	tool = tools.CanonicalToolName(tool)
	return tool == tools.ToolWrite || tool == tools.ToolEdit
}
