package cliexec

import (
	"context"
	"log"
	"strings"
	"sync"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/router"
)

// A chat can branch from any turn of another chat (H2.8c). For Claude the
// branch is the CLI's own: `--resume <parent> --fork-session
// --resume-session-at <anchor>` starts a new session whose context is the
// parent's up to that message, tool calls, results and thinking included, and
// leaves the parent as it was. Seen live on claude 2.1.325
// (.context/h2-8c-probe*.md): the branch gets its own session id and file (it
// goes on even with the parent's file gone), and the anchor must be an
// assistant line's uuid - a result line's uuid is refused.
//
// When the CLI cannot open the branch (an anchor or session it does not know)
// it says so before the conversation starts: exit 1, one error result line,
// and no init line. No init means nothing reached the model, so the turn can
// still run the old way - a new session fed the client's rebuilt context - in
// the same call. Once init has been seen the branch is the turn: a failure
// after it is reported, never run a second time.

type claudeForkKey struct{}

// withClaudeFork marks a turn that resumes a session as a branch of it at
// anchor: claudeStreamArgs then adds --fork-session --resume-session-at.
// Private to this package; RunForkStream is the only caller.
func withClaudeFork(ctx context.Context, anchor string) context.Context {
	return context.WithValue(ctx, claudeForkKey{}, anchor)
}

func claudeForkAnchor(ctx context.Context) string {
	anchor, _ := ctx.Value(claudeForkKey{}).(string)
	return anchor
}

// claudeForkArgs are the arguments a branch adds after --resume <parent>.
// Nothing else differs from a turn that resumes the parent, so the branch's
// first request reuses the parent's cached prompt prefix (tool schemas,
// system prompt and identity are the same).
func claudeForkArgs(anchor string) []string {
	return []string{"--fork-session", "--resume-session-at", anchor}
}

// RunForkStream implements router.ForkStreamExecutor.
func (e *Executor) RunForkStream(ctx context.Context, account accounts.Account, fork router.StreamFork, prompt string, args []string, workDir string, agent *agents.Agent, attachments []router.StreamAttachment, onStart func() error, onEvent func(router.StreamEvent)) (router.Result, error) {
	if account.Brand == "codex" {
		// Codex takes images as flags (args), never as stream attachments.
		return e.runCodexFork(ctx, account, fork, prompt, args, workDir, agent, onStart, onEvent)
	}
	if account.Brand == "claude" && fork.ParentCLISessionID != "" && fork.Anchor != "" && fork.Prompt != "" &&
		claudeResumeAtSupported(ctx, account.Command) {
		gate := &claudeForkGate{onEvent: onEvent}
		result, err := e.RunStreamWithAttachments(withClaudeFork(ctx, fork.Anchor), account, fork.Prompt, args, workDir,
			fork.ParentCLISessionID, agent, fork.Attachments, onStart, gate.emit)
		if !gate.fallBack(result, err) {
			return result, err
		}
		// onStart ran for the branch attempt; it marks this turn's attachments
		// as sent, which the fallback sends again within the same turn.
		onStart = nil
		log.Printf("cliexec: claude (account %s): branch could not be opened (exit %d: %s), running the turn on a new session",
			account.ID, result.ExitCode, forkFailureReason(result.Stderr))
	}
	return e.RunStreamWithAttachments(ctx, account, prompt, args, workDir, "", agent, attachments, onStart, func(event router.StreamEvent) {
		if event.Type == "session" {
			event.ForkMode = router.ForkModeRebuilt
		}
		onEvent(event)
	})
}

// forkFailureReason is the CLI's own word on why the branch did not open, for
// the log: the first line of its stderr, capped (seen: "No message found with
// message.uuid of: <uuid>", "No conversation found with session ID: <uuid>").
// The attempt's held events are dropped with it; this line is what is left.
func forkFailureReason(stderr string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(stderr), "\n")
	if line == "" {
		return "no stderr"
	}
	const max = 200
	if len(line) > max {
		line = line[:max] + "…"
	}
	return line
}

// claudeForkGate holds a branch attempt's events until the CLI shows it opened
// the branch (its init, the session event). Only error events can come before
// that; they are held, since a branch that cannot open is answered by the
// fallback, not reported. Any other event commits the attempt too.
//
// The parser turns init into a session event only when the line names its
// session, which the CLI always does. An init without one, followed by a
// death without any other event, would not commit the attempt; that shape has
// not been seen and would be the CLI failing to start a conversation at all.
type claudeForkGate struct {
	mu        sync.Mutex
	onEvent   func(router.StreamEvent)
	committed bool
	held      []router.StreamEvent
}

func (g *claudeForkGate) emit(event router.StreamEvent) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.committed {
		if event.Type == "error" {
			g.held = append(g.held, event)
			return
		}
		g.committed = true
		for _, held := range g.held {
			g.onEvent(held)
		}
		g.held = nil
	}
	if event.Type == "session" {
		event.ForkMode = router.ForkModeSession
	}
	g.onEvent(event)
}

// fallBack decides, once the attempt's process has ended, whether the turn
// runs again on a new session: only when the CLI exited with an error before
// opening the branch. A Go-level error (the process could not start, the turn
// was cancelled or timed out, onStart failed) is the turn's own failure. When
// the attempt stands, the events it held go out.
func (g *claudeForkGate) fallBack(result router.Result, err error) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.committed && err == nil && result.ExitCode != 0 {
		g.held = nil
		return true
	}
	if !g.committed {
		g.committed = true
		for _, held := range g.held {
			g.onEvent(held)
		}
		g.held = nil
	}
	return false
}
