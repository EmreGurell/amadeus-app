package router

import (
	"context"
	"errors"
	"strings"
	"unicode"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
)

// ErrStreamAttachmentTooLarge marks a streamed attachment request that exceeds its size limit.
var ErrStreamAttachmentTooLarge = errors.New("stream attachment exceeds size limit")

// StreamCandidate is resolved after failover argument translation. The event
// sink shares RouteStream's serialization and no-retry boundary.
type StreamCandidate struct {
	SourceBrand string
	Account     accounts.Account
	Agent       *agents.Agent
	Args        []string
	WorkDir     string
	OnEvent     func(StreamEvent)
	// Retry is set when this call already ran an attempt that ended before
	// any response content went out (H3.2d): this candidate is the next
	// account, or the same one after a wait. Nil on a call's first attempt.
	Retry *StreamRetry
}

// StreamRetry is the earlier attempt a StreamCandidate.Retry names: the
// account it ran on and whether it ended on a usage limit (the account is
// then cooling down). Anything it sent was only startup events (a session),
// never content: the router does not try again once content went out.
//
// AllRateLimited: every attempt this call ran before this candidate ended on
// a usage limit before content, not only the last one. A main chat takes a
// limit chain (A limit → B limit → C) as one failover; one other failure in
// it ends the leave (chatTurn.prepareSession).
type StreamRetry struct {
	AccountID      string
	RateLimited    bool
	AllRateLimited bool
}

// PreparedStream is invocation-local. OnStart runs after candidate
// preparation and provider provisioning, when the provider-specific
// pre-send validation has completed and the turn is about to start. Cleanup
// runs before another candidate can start, including on executor failure.
// Nil OnEvent keeps the shared sink.
type PreparedStream struct {
	Args               []string
	WorkDir            string
	Prompt             string
	Attachments        []StreamAttachment
	WatchCodexImageGen bool
	// Compact runs the turn as a context compaction of CLISessionID instead
	// of a prompt: Prompt and Attachments are not sent (see
	// CompactStreamExecutor).
	Compact bool
	// SkillCatalog is the catalog of this candidate's bridge Skill tool
	// (StreamRequest.SkillCatalog).
	SkillCatalog string
	// Fork, when set, asks for the turn to run on a branch of another CLI
	// session instead of a new one (H2.8c). Prompt and Attachments stay the
	// fallback: what a new session is sent when no branch can be opened.
	// Only an executor that implements ForkStreamExecutor reads it; for every
	// other one (and for a compaction) the turn runs as without it.
	Fork    *StreamFork
	OnEvent func(StreamEvent)
	OnStart func() error
	Cleanup func()
}

// StreamFork names a point in an existing CLI conversation to branch the turn
// from. The caller has checked that the conversation is one this turn may
// branch: the same brand, account and work directory (httpapi).
type StreamFork struct {
	// ParentCLISessionID is the CLI session the branch starts from; it is
	// never changed by the branch.
	ParentCLISessionID string
	// Anchor is the point in it (StreamEvent.ForkAnchor of the turn the
	// branch follows).
	Anchor string
	// Prompt is what the branch is sent: the user's own message, without the
	// rebuilt context the fallback carries.
	Prompt string
	// Attachments are the branch's own: the user's message's files only (the
	// branch already holds earlier ones; the fallback's carry them again).
	// For Codex these are images only; the executor passes them as -i flags
	// in place of the fallback's.
	Attachments []StreamAttachment
	// WatchCodexImageGen is PreparedStream.WatchCodexImageGen as the router
	// resolved it, so a Codex turn watches for generated images whichever way
	// it runs. Set by the router, not by whoever prepares the stream.
	WatchCodexImageGen bool
}

// ForkStreamExecutor runs a turn on a branch of fork.ParentCLISessionID when
// it can, and otherwise as a new conversation with prompt and attachments -
// within the same call, and only when nothing has reached the model yet: once
// the branch has started, a failure is the turn's failure. The session event
// it emits carries ForkMode, telling which of the two ran. onStart runs once,
// before the first process starts.
type ForkStreamExecutor interface {
	RunForkStream(ctx context.Context, account accounts.Account, fork StreamFork, prompt string, args []string, workDir string, agent *agents.Agent, attachments []StreamAttachment, onStart func() error, onEvent func(StreamEvent)) (Result, error)
}

type StreamAttachment struct {
	Name string
	Kind string
	MIME string
	Path string
}

// SanitizeAttachmentName keeps a supplied filename to one printable line.
func SanitizeAttachmentName(name string) string {
	var cleaned strings.Builder
	for _, r := range name {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			cleaned.WriteByte(' ')
			continue
		}
		cleaned.WriteRune(r)
	}
	name = strings.Join(strings.Fields(cleaned.String()), " ")
	if name == "" {
		return "dosya"
	}
	return name
}

type AttachmentStreamExecutor interface {
	RunStreamWithAttachments(ctx context.Context, account accounts.Account, prompt string, args []string, workDir string, cliSessionID string, agent *agents.Agent, attachments []StreamAttachment, onStart func() error, onEvent func(StreamEvent)) (Result, error)
}

// CodexImageGenerationStreamExecutor adds rollout monitoring for interactive
// one-to-one chat turns without changing durable stream execution.
type CodexImageGenerationStreamExecutor interface {
	RunStreamWithImageGeneration(ctx context.Context, account accounts.Account, prompt string, args []string, workDir string, cliSessionID string, agent *agents.Agent, onEvent func(StreamEvent)) (Result, error)
}

// CompactStreamExecutor compacts an existing CLI conversation. It takes no
// prompt on purpose: what the CLI is told to do is fixed by the executor, never
// derived from user text.
type CompactStreamExecutor interface {
	RunCompactStream(ctx context.Context, account accounts.Account, args []string, workDir string, cliSessionID string, agent *agents.Agent, onEvent func(StreamEvent)) (Result, error)
}

type PrepareStreamCandidate func(context.Context, StreamCandidate) (PreparedStream, error)
