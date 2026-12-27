// Package driver defines the execution boundary between Amadeus's durable
// control plane and the harness that performs one turn.
package driver

import (
	"context"
	"errors"

	"amadeus/internal/harness"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
)

// Kind identifies the harness behind a driver without leaking its native
// session vocabulary into the control plane.
type Kind string

const (
	KindNative     Kind = "native"
	KindClaudeCode Kind = "claude-code"
	KindCodex      Kind = "codex"
	// KindAntigravity: agy, over its Agent Client Protocol server.
	KindAntigravity Kind = "antigravity"
)

// Turn is the provider-neutral input shared by every driver.
type Turn struct {
	SessionID string
	TurnID    string
	AgentID   string
	AccountID string
	Brand     string
	WorkDir   string
	Prompt    string
	Model     string
	// ProviderSessionID resumes the provider-owned conversation used by CLI
	// drivers. Native sessions reconstruct context from Messages instead.
	ProviderSessionID string
	Messages          []harness.Message
	// Mediated servers must not be installed again as direct CLI servers.
	SkipMCPSkillIDs map[string]bool
	// PendingInput hands user messages written while the turn runs to the
	// native driver (H2.8a), which polls it at its boundaries. Nil: none.
	PendingInput harness.PendingInputSource
	// SkillCatalog is the catalog of the CLI drivers' bridge Skill tool
	// (H8.2-1b). The native driver ignores it.
	SkillCatalog string
	// Input is the CLI drivers' counterpart (H2.8b): the caller pushes user
	// messages into the running CLI process through it. Only the Claude Code
	// driver passes it on; the Codex driver ignores it (its CLI's behaviour
	// with mid-turn input is unknown) and such messages run as later turns.
	// Nil: none.
	Input *router.TurnInput
	// ReceiptLink ties the turn's receipt lines to a sub-agent room (H6.1e).
	// Zero: an ordinary turn.
	ReceiptLink receipt.Link
}

// Result carries state that must survive after the driver process returns.
// ProviderSessionID will hold a Claude session or Codex thread id for the CLI
// drivers; the native driver reconstructs its context from Messages instead.
// CostUSD (OA-10, 2026-09-13 audit) is whatever the turn is known to have
// cost by the time Run returns - populated even on a partial/failed native
// run (harness.Loop accumulates it turn-by-turn before any error), nil for
// a CLI run that never reached its own "done" event. Room budget accounting
// is this field's only reader; every other caller already ignored it before
// this field existed.
type Result struct {
	Messages          []harness.Message
	ProviderSessionID string
	CostUSD           *float64
}

// Driver executes one durable turn and emits normalized events. A completed
// driver run is still only an execution result; acceptance remains a separate
// Amadeus review decision.
type Driver interface {
	Kind() Kind
	Run(context.Context, Turn, func(router.StreamEvent)) (Result, error)
}

type nativeLoop interface {
	Run(context.Context, harness.RunRequest, func(router.StreamEvent)) (harness.RunResult, error)
}

// Native adapts Amadeus's own model/tool loop to the common driver boundary.
type Native struct {
	loop nativeLoop
}

func NewNative(loop nativeLoop) (*Native, error) {
	if loop == nil {
		return nil, errors.New("driver: native loop is required")
	}
	return &Native{loop: loop}, nil
}

func (*Native) Kind() Kind { return KindNative }

func (d *Native) Run(ctx context.Context, turn Turn, onEvent func(router.StreamEvent)) (Result, error) {
	result, err := d.loop.Run(ctx, harness.RunRequest{
		SessionID:    turn.SessionID,
		AgentID:      turn.AgentID,
		AccountID:    turn.AccountID,
		Brand:        turn.Brand,
		WorkDir:      turn.WorkDir,
		Prompt:       turn.Prompt,
		Messages:     turn.Messages,
		PendingInput: turn.PendingInput,
		TurnID:       turn.TurnID,
		Receipt:      turn.ReceiptLink,
	}, onEvent)
	return Result{Messages: result.Messages, CostUSD: result.CostUSD}, err
}
