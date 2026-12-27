package driver

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"amadeus/internal/router"
)

// routeStreamer is the existing CLI routing boundary. Keeping the adapter on
// this narrow surface lets the durable control plane reuse account selection,
// rate-limit handling, receipts and CLI event normalization without depending
// on the concrete router implementation.
type routeStreamer interface {
	RouteStream(context.Context, router.StreamRequest, func(router.StreamEvent)) error
}

// CLI adapts one provider CLI to the durable driver contract.
type CLI struct {
	kind   Kind
	brand  string
	router routeStreamer
	args   []string
}

func NewClaudeCode(streamer routeStreamer, args ...string) (*CLI, error) {
	return newCLI(KindClaudeCode, "claude", streamer, args)
}

func NewCodex(streamer routeStreamer, args ...string) (*CLI, error) {
	return newCLI(KindCodex, "codex", streamer, args)
}

// NewAntigravity runs a queued turn on agy. Its args are cliexec's own (the
// bridge's configuration file); it takes no message while a turn runs.
func NewAntigravity(streamer routeStreamer, args ...string) (*CLI, error) {
	return newCLI(KindAntigravity, "antigravity", streamer, args)
}

func newCLI(kind Kind, brand string, streamer routeStreamer, args []string) (*CLI, error) {
	if streamer == nil {
		return nil, errors.New("driver: CLI router is required")
	}
	return &CLI{kind: kind, brand: brand, router: streamer, args: append([]string(nil), args...)}, nil
}

func (d *CLI) Kind() Kind { return d.kind }

func (d *CLI) Run(ctx context.Context, turn Turn, onEvent func(router.StreamEvent)) (Result, error) {
	if strings.TrimSpace(turn.WorkDir) == "" {
		return Result{}, errors.New("driver: CLI workdir is required")
	}
	if onEvent == nil {
		return Result{}, errors.New("driver: event callback is required")
	}

	providerSessionID := turn.ProviderSessionID
	completed := false
	var costUSD *float64
	streamRequest := router.StreamRequest{
		Brand:           d.brand,
		AgentID:         turn.AgentID,
		AccountID:       turn.AccountID,
		SessionID:       turn.SessionID,
		Prompt:          turn.Prompt,
		Model:           turn.Model,
		WorkDir:         turn.WorkDir,
		CLISessionID:    turn.ProviderSessionID,
		SkipMCPSkillIDs: turn.SkipMCPSkillIDs,
		SkillCatalog:    turn.SkillCatalog,
		ReceiptLink:     turn.ReceiptLink,
		// Amadeus#27 1b: every caller of this driver (executeQueuedTurn's
		// sessionworker, both native and CLI-brand turns) already runs
		// detached from any client connection, with its own lease/heartbeat
		// - it tolerates RouteStream waiting out an exhausted account. See
		// router.StreamRequest.WaitForAccount's own doc comment; direct callers
		// like handleChatStream fail fast by default, unless their UI opts in
		// to display the waiting_account event.
		WaitForAccount: true,
	}
	switch d.kind {
	case KindCodex:
		streamRequest.ApprovalBridge = true
		streamRequest.BridgeArgs = append([]string(nil), d.args...)
	case KindAntigravity:
		streamRequest.Args = append([]string(nil), d.args...)
	default:
		streamRequest.Args = claudeTurnArgs(d.args)
		streamRequest.Input = turn.Input
	}
	err := d.router.RouteStream(ctx, streamRequest, func(ev router.StreamEvent) {
		if ev.Type == "done" {
			completed = true
			if ev.CLISessionID != "" {
				providerSessionID = ev.CLISessionID
			}
			costUSD = ev.CostUSD
		}
		onEvent(ev)
	})
	if err != nil {
		return Result{ProviderSessionID: providerSessionID, CostUSD: costUSD}, err
	}
	if !completed {
		return Result{ProviderSessionID: providerSessionID}, fmt.Errorf("driver: %s stream ended without done event", d.kind)
	}
	return Result{ProviderSessionID: providerSessionID, CostUSD: costUSD}, nil
}

// claudeDisableSlashCommands keeps the CLI from running a turn's text as one
// of its slash commands: a room message or a steer that became its own turn
// may start with "/", and both the prompt and later stdin messages are read
// as commands otherwise (N41). The desktop chat passes the same flag. No
// queued harness turn relies on a slash command (compaction is a chat-only
// action, which drops this flag in cliexec.claudeCompactArgs).
const claudeDisableSlashCommands = "--disable-slash-commands"

// claudeDisableHooks turns the CLI's own hooks off for a queued turn. The
// router gives an agent's turn `--setting-sources project`, so a repository's
// .claude/settings.json is read, and a hook defined there is a shell command
// the CLI would run by itself: outside the Amadeus approval gate, with no
// card and no audit line (H8.1 inventory). A queued turn runs on Amadeus's
// MCP tools only (--tools ""), so nothing in it relies on a CLI hook; the
// desktop chat passes the same setting (httpapi chatBridgeSettings). The
// project's CLAUDE.md and skills are not affected. No queued turn carries
// another --settings (the driver does not set Fast), so this is the only one.
const claudeDisableHooks = `{"disableAllHooks":true}`

// claudeTurnArgs is a queued Claude turn's own argv: the bridge's args plus
// claudeDisableSlashCommands and claudeDisableHooks.
func claudeTurnArgs(args []string) []string {
	out := append(make([]string, 0, len(args)+3), args...)
	return append(out, claudeDisableSlashCommands, "--settings", claudeDisableHooks)
}
