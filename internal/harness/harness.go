package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/history"
	"amadeus/internal/harness/memory"
	"amadeus/internal/harness/modelcaps"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/tools"
	"amadeus/internal/receipt"
	"amadeus/internal/redact"
	"amadeus/internal/router"
)

// defaultMaxTurns caps a single Run. A loop that cannot terminate is worse
// than one that stops early: it burns quota, holds a worktree and produces
// nothing. 100 is far above any real task observed in this project (the
// winning Faz 4 run was ~98 tool uses over a whole session) while still being
// a hard stop.
const defaultMaxTurns = 100

// Loop is the harness's tool-execution loop.
//
// Everything it needs beyond the provider is optional. A Loop with only a
// provider and a registry still works - it just has no memory, no receipts and
// no approval, which is exactly what a unit test wants. Wiring is additive, so
// a missing collaborator degrades one capability instead of failing the run.
type Loop struct {
	provider Provider
	registry *tools.Registry
	gate     *approval.Gate
	history  *history.Store
	memory   *memory.Store
	// memoryView is which layers of memory the session's block is made of
	// (WithMemoryView, H4.1a); the zero value is the shared layer alone.
	memoryView memory.View
	receipts   *receipt.Writer
	pending    *pending.Store
	recorder   RequestRecorder
	// providerInfo is Describe(provider), taken once: the adapter does not
	// change during a Loop's life.
	providerInfo ProviderInfo

	maxTurns  int
	system    string
	model     string
	maxTokens int
	retry     RetryPolicy

	// Compaction (H2.7a, compact*.go). contextWindow is the explicit override
	// (WithContextWindow), contextWindowFn the late one
	// (WithContextWindowFunc); ledger the process-wide measurement store
	// (WithContextLedger), ownLedger the Loop's private one used when there
	// is none or the session has no id; hooks what the engine wires.
	contextWindow   int
	contextWindowFn func() int
	// shortTools decides on the tools' short descriptions (WithShortTools).
	shortTools func(window int) bool
	ledger     *ContextLedger
	ownLedger  *ContextLedger
	hooks      CompactHooks
	// summarizer is the separate model that writes compaction summaries
	// (WithSummarizer, H3.2a); nil: the session's own model does.
	summarizer *summarizerState

	// Images (H2.9a-2, media.go). media keeps the bytes of images tool
	// results show the model; imageInputFn says whether the session's model
	// takes image input, asked at most once per Loop and only when an image
	// is actually involved (imageInputOnce). Both default to off: an
	// unknown model is treated as not seeing.
	media          MediaStore
	imageInputFn   func() ImageInputSupport
	imageInputOnce sync.Once
	imageInput     ImageInputSupport

	// failover moves a Run to another account at a request boundary
	// (WithAccountFailover, H3.2c, failover.go); nil: never.
	failover AccountFailover

	// planLock is a native plan-mode turn's lock (WithPlanLock, H3.6g); nil on
	// every other Loop.
	planLock *tools.PlanLock

	// compactNotes are what a compaction's summary carries after the summary
	// itself, in order (WithCompactNote, H7.1a); none: nothing.
	compactNotes []func(context.Context) string
	// emptyRetry: WithEmptyAnswerRetry.
	emptyRetry bool
}

// WithCompactNote gives a compaction's summary block one more part, right
// after the summary: what note returns when the summary is built (H7.1a: the
// chat's unfinished goal, tools.GoalHost.CompactBlock; H2.9f: the open tasks,
// tools.TaskHost.CompactBlock). Each use adds one, in the order given. An
// empty note adds nothing, so the block reads exactly as without the option.
// The note stays in the conversation with the summary; it should hold nothing
// that changes every turn.
func WithCompactNote(note func(context.Context) string) Option {
	return func(l *Loop) {
		if note != nil {
			l.compactNotes = append(l.compactNotes, note)
		}
	}
}

// Option configures a Loop.
type Option func(*Loop)

// WithGate makes every tool call pass the approval gate. Without it, tools run
// unchecked - acceptable in tests, never in a real session, which is why the
// constructor logs when it is absent.
func WithGate(g *approval.Gate) Option { return func(l *Loop) { l.gate = g } }

// WithHistory records the conversation for later recall (Katman 1).
func WithHistory(s *history.Store) Option { return func(l *Loop) { l.history = s } }

// WithMemory puts the Katman 0 block at the end of the system prompt, pinned
// to the session on its first turn (memory_pin.go).
func WithMemory(s *memory.Store) Option { return func(l *Loop) { l.memory = s } }

// WithReceipts writes a tool-level audit line per call.
func WithReceipts(w *receipt.Writer) Option { return func(l *Loop) { l.receipts = w } }

// WithPending makes a run survive being interrupted while it waits for a
// human.
//
// Whenever a tool call is about to block on approval, the conversation up to
// that point is written to disk; the file is retired once a decision is
// actually made. Without it the loop still works and still waits - it just
// cannot be resumed if the process (or the dashboard) goes away mid-wait.
func WithPending(s *pending.Store) Option { return func(l *Loop) { l.pending = s } }

// WithMediaStore keeps the images tool results show the model (H2.9a-2).
// Without one an image result reaches the model as its text summary only.
func WithMediaStore(s MediaStore) Option { return func(l *Loop) { l.media = s } }

// ImageInputSupport is what is known about a model's image input. The zero
// value is unknown, treated as not seeing; it differs from ImageInputNo only
// in what the model (and through it the user) is told.
type ImageInputSupport = modelcaps.Support

const (
	ImageInputUnknown = modelcaps.Unknown
	ImageInputNo      = modelcaps.No
	ImageInputYes     = modelcaps.Yes
)

// WithImageInput says whether the session's model takes image input. Off by
// default: a model not known to see is never sent an image.
func WithImageInput(on bool) Option {
	s := ImageInputNo
	if on {
		s = ImageInputYes
	}
	return func(l *Loop) { l.imageInputFn = func() ImageInputSupport { return s } }
}

// WithImageInputFunc is WithImageInput decided lazily: f is called at most
// once, the first time a tool result carries an image or a request has image
// references to send. A turn that never meets an image never calls it (the
// engine's answer for an Ollama model is a request to the server).
func WithImageInputFunc(f func() bool) Option {
	return WithImageInputSupport(func() ImageInputSupport {
		if f() {
			return ImageInputYes
		}
		return ImageInputNo
	})
}

// WithImageInputSupport is WithImageInputFunc with "unknown" kept apart from
// "no", so the note the model gets says which it is.
func WithImageInputSupport(f func() ImageInputSupport) Option {
	return func(l *Loop) { l.imageInputFn = f }
}

// WithShortTools gives a model with a small context window the tools' short
// descriptions (tools.ShortSchema, H3.3): f is asked when a Run or a
// compaction starts, with the window the Loop resolved (0: unknown).
func WithShortTools(f func(window int) bool) Option { return func(l *Loop) { l.shortTools = f } }

// WithSystemPrompt sets the base system prompt. The memory block, when
// configured, is appended to it.
func WithSystemPrompt(s string) Option { return func(l *Loop) { l.system = s } }

// WithModel sets the model passed to the provider.
func WithModel(m string) Option { return func(l *Loop) { l.model = m } }

// WithMaxTokens caps each turn's output.
func WithMaxTokens(n int) Option { return func(l *Loop) { l.maxTokens = n } }

// WithMaxTurns overrides defaultMaxTurns.
func WithMaxTurns(n int) Option {
	return func(l *Loop) {
		if n > 0 {
			l.maxTurns = n
		}
	}
}

// WithRetryPolicy replaces DefaultRetryPolicy - tests inject a Sleep that
// does not sleep; MaxRetries 0 disables retrying.
func WithRetryPolicy(p RetryPolicy) Option { return func(l *Loop) { l.retry = p } }

// WithPlanLock runs the Loop in plan mode (H3.6g): while lock is locked,
// every call whose tier is not read (approval.CallTier, H5.1d: a read-only
// tool, or a read-only Bash command; an unknown tool is exec) is refused
// before the approval gate, so no card is raised for it and no approval mode,
// session grant, stored permission or allow rule lets it through. A read call
// goes on to the gate like any other: plan mode only narrows. The
// ExitPlanMode tool opens the lock once the person approves the plan; from
// then on the Loop is an ordinary one. A lock that starts off
// (tools.NewPlanLockOff, H5.1f) refuses nothing until EnterPlanMode closes it;
// EnterPlanMode itself is never refused by the lock. The tool list does not
// change either way.
func WithPlanLock(lock *tools.PlanLock) Option { return func(l *Loop) { l.planLock = lock } }

// DecisionPlanLocked is the receipt decision of a call the plan lock refused
// (WithPlanLock): nobody was asked, and it is not a person's "deny".
const DecisionPlanLocked = "plan_locked"

// planRefusal is the plan lock's one decision (WithPlanLock): the result a
// call refused by it gets, and whether it is refused. Every path that runs a
// call asks it before the gate (execute, startBatchCall, executeDecided),
// batchable keeps a refused call out of a batch, and dispatch asks it again
// right before the tool runs: a path that forgot the first check still
// cannot run a refused call.
//
// The tier is the call's (approval.CallTier), judged from the gate's session
// root; with no gate (tests) there is no root and no Bash call is read.
func (l *Loop) planRefusal(call tools.Call) (tools.Result, bool) {
	if !l.planLock.Locked() {
		return tools.Result{}, false
	}
	// EnterPlanMode (H5.1f) is the lock's own exception, by name rather than
	// tier: entering again changes nothing, and the tool says so.
	if call.Name == tools.ToolEnterPlanMode {
		return tools.Result{}, false
	}
	// The goal tools that write (H7.1a) get their own pointer: the goal
	// waits for the plan's approval; reading it goes on.
	if tools.IsGoalWriteTool(call.Name) {
		return tools.Fail(tools.ClassDenied, "%s", tools.GoalPlanLockedTR), true
	}
	// The same for the cron tools that write (H7.2b).
	if tools.IsCronWriteTool(call.Name) {
		return tools.Fail(tools.ClassDenied, "%s", tools.CronPlanLockedTR), true
	}
	// And ScheduleWakeup (H7.2c).
	if tools.IsWakeupWriteTool(call.Name) {
		return tools.Fail(tools.ClassDenied, "%s", tools.WakeupPlanLockedTR), true
	}
	t, _ := l.registry.Get(call.Name)
	tier, why := approval.CallTier(t, call, l.gate.Root())
	if tier == tools.TierRead {
		return tools.Result{}, false
	}
	return tools.Fail(tools.ClassDenied, "%s", tools.PlanLockedMessage(why)), true
}

// dispatch runs call on the registry: the one place every path hands a call
// to its tool, and the plan lock's second wall (planRefusal). A call the lock
// lets through runs without the timeout handoff (tools.WithoutJobHandoff): a
// background job could not be stopped before the plan is approved.
func (l *Loop) dispatch(ctx context.Context, call tools.Call) tools.Result {
	if res, refused := l.planRefusal(call); refused {
		return res
	}
	if l.planLock.Locked() {
		ctx = tools.WithoutJobHandoff(ctx)
	}
	return l.registry.Dispatch(ctx, call)
}

// New builds a Loop. provider and registry are required.
func New(provider Provider, registry *tools.Registry, opts ...Option) (*Loop, error) {
	if provider == nil {
		return nil, fmt.Errorf("harness: provider is required")
	}
	if registry == nil {
		return nil, fmt.Errorf("harness: tool registry is required")
	}
	l := &Loop{
		provider: provider, registry: registry, providerInfo: Describe(provider),
		maxTurns: defaultMaxTurns, retry: DefaultRetryPolicy(),
		ownLedger: newContextLedger(ContextLedgerMaxSessions),
	}
	for _, opt := range opts {
		opt(l)
	}
	return l, nil
}

// RunRequest is one call into the loop.
type RunRequest struct {
	SessionID string
	AgentID   string
	AccountID string
	Brand     string
	// Prompt is the new user message. Empty is allowed when Messages already
	// ends with something the model should answer - that is how a paused
	// session resumes after an approval finally arrives.
	Prompt string
	// PromptMedia are the images attached to the new user message (H3.6b):
	// references to bytes already in the media store (WithMediaStore), put on
	// the user message the Run adds (Message.Media) and read back by the
	// adapter on every request like a tool result's. A user message is added
	// when Prompt or PromptMedia is set. Whether the model gets them is
	// decided per request (requestMessages), as for every other image; a
	// caller that must not send images to a model that cannot see them asks
	// PromptImageSupport first.
	PromptMedia []MediaRef
	// Messages is the conversation so far. Empty starts a fresh one.
	Messages []Message
	// WorkDir is the root the tool registry confines this run to. The loop
	// does not enforce it (the registry already does) - it carries it so a
	// session persisted mid-approval can be rebuilt against the same root it
	// was approved under.
	WorkDir string
	// PendingInput, when set, is asked for user messages that arrived while
	// this Run is in progress (H2.8a). Optional; nil or an empty answer
	// changes nothing. See PendingInputSource for when it is asked.
	PendingInput PendingInputSource
	// TurnID, when set, is stamped on every message this Run (or Resume)
	// adds to the conversation (Message.TurnID). Optional.
	TurnID string
	// Receipt ties this run's receipt lines (turn, tool, summarizer) to the
	// sub-agent room and main chat they belong to (H6.1e). Set by the gateway
	// from its own ids; the zero value leaves the lines as they always were.
	Receipt receipt.Link
}

// PendingInput is one user message that arrived while a Run was in progress.
type PendingInput struct {
	// ID is the source's own identifier for the message (the gateway uses the
	// queued command's id), carried on the user_message event. May be empty.
	ID string
	// Text is what the user wrote; it reaches the model unchanged.
	Text string
}

// PendingInputSource returns the user messages waiting for the running Run,
// in the order they were written, and consumes them: a message it returned is
// the loop's from then on and must not be returned again in the same Run.
//
// The loop asks it only at points where a user message can safely join the
// conversation:
//
//   - tool boundary: after every result of one assistant message has been
//     appended (a whole parallel batch included), before the next request
//     and before the compaction check. Never between a tool_use and its
//     result.
//   - turn end: when the model stops without asking for tools (end_turn,
//     max_tokens, anything), before the done event. Messages returned there
//     keep the Run going with another request: same Run, same counters, one
//     done, one turn receipt.
//
// It is not asked while the loop waits for an approval, after the context is
// cancelled, or when the turn limit leaves no request to answer with: what it
// still holds then stays with it (the gateway's stays in the queue and
// becomes the next turn). Each returned message becomes its own user message
// (Message.MidTurn), is recorded to history and is announced with a
// user_message event. Messages with empty Text are skipped.
type PendingInputSource func(ctx context.Context) []PendingInput

// RunResult is what a completed Run produced.
type RunResult struct {
	// Messages is the full conversation including this run, ready to be
	// persisted and passed back in to resume.
	Messages     []Message
	StopReason   string
	Turns        int
	ToolCalls    int
	InputTokens  int
	OutputTokens int
	// Cache counters summed over turns; see ProviderResult.
	CacheReadInputTokens     int
	CacheCreationInputTokens int
	CostUSD                  *float64
	// ProviderRetries counts requests resent after a transient provider
	// failure, over the whole run. Failed attempts contribute nothing else:
	// their tokens, text and tool calls are discarded.
	ProviderRetries int
}

// Run drives the conversation until the model stops asking for tools.
//
// Events are emitted in router.StreamEvent shape - the schema Amadeus#18
// already established and the dashboard's transcript reducer already
// understands. Reusing it means the native engine renders in the existing
// chat UI with no frontend change at all.
func (l *Loop) Run(ctx context.Context, req RunRequest, onEvent func(router.StreamEvent)) (result RunResult, err error) {
	if onEvent == nil {
		onEvent = func(router.StreamEvent) {}
	}
	// One turn-level receipt per Run, whichever way it ends (H2.2a). A Resume
	// continues as exactly one Run, so it gets exactly one line too.
	start := time.Now()
	// seg is the serving account's share of the Run: the whole Run unless a
	// failover moved it (completeMain), and then the line is the last
	// account's. req.AccountID follows the switch.
	seg := receiptSegment{start: start}
	defer func() { l.writeTurnReceipt(req, seg.since(result), err, time.Since(seg.start)) }()

	messages := append([]Message(nil), req.Messages...)
	prompt := -1
	if req.Prompt != "" || len(req.PromptMedia) > 0 {
		user := Message{Role: RoleUser, Content: req.Prompt, Media: cloneMedia(req.PromptMedia), TurnID: req.TurnID}
		messages = append(messages, user)
		prompt = len(messages) - 1
		// History is text: an image is its text line there, as in a
		// compaction transcript.
		l.record(ctx, req, history.Message{Role: history.RoleUser, Content: textOnlyMedia([]Message{user})[0].Content})
	}

	// The memory block is the session's pinned one (memory_pin.go): read
	// from disk only to pin it, or to tell the session what another one
	// changed. It moves only with a compaction, which re-reads system below.
	messages, runBlock := l.prepareMemory(messages, prompt)
	system := l.systemPrompt(currentBlock(messages, runBlock))
	result = RunResult{StopReason: StopEndTurn}
	cs := l.newContextState(req.SessionID, messages)
	schemas := l.schemas(ctx, cs.window)

	// askedAgain: the model's last answer was empty and this request is the one
	// more it gets for the whole Run (WithEmptyAnswerRetry).
	askedAgain, emptyRetried := false, false

	for turn := 0; turn < l.maxTurns; turn++ {
		result.Turns = turn + 1

		// A stopped Run asks the provider nothing more: after a denied or
		// withdrawn call the next request would only fail on the dead
		// context and read as the provider's error.
		if ctx.Err() != nil {
			return l.cancelRun(ctx, result, messages)
		}

		// Room check before every request, the first one included: that is
		// what reopens a session whose stored conversation no longer fits
		// (H2.7a). Below the threshold it changes nothing.
		var err error
		messages, err = l.maybeCompact(ctx, req, cs, system, schemas, messages, &result, onEvent)
		if err != nil {
			return l.stopRun(ctx, req, result, messages, turn+1, err, onEvent)
		}
		// A compaction pinned the block again (repinMemory); otherwise
		// this is the same string.
		system = l.systemPrompt(currentBlock(messages, runBlock))

		// Capability consumption point: l.providerInfo.Capabilities says what
		// the adapter does with each field below. Images are gated on it
		// (requestMessages, imagesOn); the rest is not.
		// TodoWrite reminders (todo.go) are added here, to the request only:
		// derived from the conversation each time, never stored in it; and
		// only where TodoWrite is offered (not with the Task tools, H2.9f).
		request := func() ProviderRequest {
			sent := withMemoryNotes(l.requestMessages(messages))
			if l.todoWriteOffered() {
				sent = withTodoReminders(sent)
			}
			if askedAgain {
				sent = withEmptyAnswerNote(sent)
			}
			return ProviderRequest{
				System:    system,
				Messages:  sent,
				Tools:     schemas,
				Model:     l.model,
				MaxTokens: l.maxTokens,
				Media:     l.media,
			}
		}
		turnResult, retries, err := l.completeMain(ctx, &req, &seg, &result, turn+1, request(), onEvent)
		result.ProviderRetries += retries
		if err != nil && IsContextOverflow(err) && ctx.Err() == nil {
			// Reactive path: the provider says the request does not fit.
			// Compact (even with an unknown window) and resend once - unless
			// a compaction just happened, which then evidently did not make
			// enough room. Separate from the transient-error retries.
			if cs.justCompacted {
				err = &contextFullError{reason: "sıkıştırmanın hemen ardından gelen istek de bağlam penceresine sığmadı"}
			} else if messages, err = l.runCompaction(ctx, req, cs, system, schemas, messages, CompactTriggerAuto, true, &result, onEvent); err == nil {
				system = l.systemPrompt(currentBlock(messages, runBlock))
				turnResult, retries, err = l.completeMain(ctx, &req, &seg, &result, turn+1, request(), onEvent)
				result.ProviderRetries += retries
				if IsContextOverflow(err) {
					err = &contextFullError{reason: "sıkıştırmanın hemen ardından gelen istek de bağlam penceresine sığmadı"}
				}
			}
		}
		if err != nil {
			return l.stopRun(ctx, req, result, messages, turn+1, err, onEvent)
		}

		addUsage(&result, turnResult)
		askedAgain = false
		empty := l.emptyRetry && emptyAnswer(turnResult)
		if empty && !emptyRetried && turnResult.StopReason != StopMaxTokens && turn+1 < l.maxTurns {
			// Not kept in the conversation: an empty assistant message says
			// nothing, and some providers refuse one.
			askedAgain, emptyRetried = true, true
			log.Printf("harness: turn %d: model boş yanıt verdi, bir kez daha soruluyor", turn+1)
			onEvent(router.StreamEvent{Type: "provider_retry", Message: emptyRetryTR, Attempt: 2, MaxAttempts: 2, RetryAt: time.Now()})
			continue
		}

		assistant := Message{Role: RoleAssistant, Content: turnResult.Content, ToolCalls: turnResult.ToolCalls, Reasoning: turnResult.Reasoning, TurnID: req.TurnID}
		messages = append(messages, assistant)
		cs.observe(turnResult, messages)
		if turnResult.Content != "" {
			l.record(ctx, req, history.Message{Role: history.RoleAssistant, Content: turnResult.Content})
		}

		if turnResult.StopReason != StopToolUse || len(turnResult.ToolCalls) == 0 {
			// Turn-end boundary (H2.8a): a message that arrived while the
			// model was answering keeps the Run going instead of waiting
			// for a turn of its own.
			if turn+1 < l.maxTurns {
				var took bool
				if messages, took = l.takePendingInput(ctx, req, messages, onEvent); took {
					continue
				}
			}
			if empty {
				onEvent(router.StreamEvent{Type: "notice", Message: emptyAnswerNotice(turnResult.StopReason)})
			}
			result.StopReason = turnResult.StopReason
			result.Messages = messages
			done := router.StreamEvent{
				Type:                     "done",
				InputTokens:              result.InputTokens,
				OutputTokens:             result.OutputTokens,
				CacheReadInputTokens:     result.CacheReadInputTokens,
				CacheCreationInputTokens: result.CacheCreationInputTokens,
				CostUSD:                  result.CostUSD,
			}
			// Both or neither (stream_event.go): only with a known window
			// and a measured last request.
			if cs.window > 0 && cs.lastInput > 0 {
				done.ContextTokens, done.ContextWindow = cs.lastInput, cs.window
			}
			// Saved with the conversation, so a retry that finds the turn
			// saved ends it with this same event (N39).
			markTurnEnd(messages, req.TurnID, turnEndOf(done))
			onEvent(done)
			return result, nil
		}

		var ran int
		messages, ran, err = l.runCalls(ctx, req, messages, turnResult.ToolCalls, onEvent)
		result.ToolCalls += ran
		if err != nil {
			result.Messages = messages
			return result, err
		}
		// Tool boundary (H2.8a): every result of this assistant message is
		// in, the next request has not been built and compaction has not
		// looked yet. With no request left in the turn limit the messages
		// stay with the source.
		if turn+1 < l.maxTurns {
			messages, _ = l.takePendingInput(ctx, req, messages, onEvent)
		}
	}

	// Turn limit reached. Reported as an error event rather than silently
	// returning a half-finished conversation, so the caller can see why it
	// stopped.
	msg := fmt.Sprintf("tur sınırına ulaşıldı (%d) - görev tamamlanmadı", l.maxTurns)
	onEvent(router.StreamEvent{Type: "error", Message: msg})
	// The conversation is still saved; the mark keeps this end with it, so a
	// retry that finds the turn saved reports it too, and counts its cost
	// (N39).
	end := &TurnEnd{Stop: msg}
	if result.CostUSD != nil {
		cost := *result.CostUSD
		end.CostUSD = &cost
	}
	markTurnEnd(messages, req.TurnID, end)
	result.StopReason = "max_turns"
	result.Messages = messages
	return result, nil
}

// stopRun ends a Run on a failed request or a compaction stop: an error event,
// the conversation as far as it got (always one a provider accepts), and for
// a context_full stop the distinguishable StopReason. A request that failed
// because the Run's context ended is that end, not a provider failure
// (cancelRun).
func (l *Loop) stopRun(ctx context.Context, req RunRequest, result RunResult, messages []Message, turn int, err error, onEvent func(router.StreamEvent)) (RunResult, error) {
	if ctx.Err() != nil {
		return l.cancelRun(ctx, result, messages)
	}
	onEvent(l.failoverErrorEvent(req, err))
	result.Messages = messages
	if errors.Is(err, ErrContextFull) {
		result.StopReason = StopContextFull
	}
	return result, fmt.Errorf("harness: turn %d: %w", turn, err)
}

// cancelRun ends a Run whose context ended (a stop, a caller's deadline):
// ctx.Err() and the conversation as far as it got, with no error event -
// nothing failed, and the caller says how its own stop reads. The same end
// a stop between tool calls already has (runCalls).
func (l *Loop) cancelRun(ctx context.Context, result RunResult, messages []Message) (RunResult, error) {
	result.Messages = messages
	return result, ctx.Err()
}

// send sends one turn's request, resending it after a transient failure.
// complete (request_record.go) wraps it with request recording.
//
// Only the successful attempt's ProviderResult leaves this function: a failed
// attempt's partial text, thinking, tool calls and token counts never reach
// the conversation, history, counters or tool execution, because all of those
// read the returned result and tools only run after it is returned.
//
// What a failed attempt already streamed to the client cannot be taken back.
// A provider_retry event is emitted before each resend so a consumer can mark
// or drop what it received since the previous request (the terminal renderer
// prints a separating line; clients that do not know the type ignore it).
//
// The returned count is the number of resends actually made.
func (l *Loop) send(ctx context.Context, turn int, req ProviderRequest, onEvent func(router.StreamEvent)) (ProviderResult, int, error) {
	return l.sendVia(ctx, l.mainTarget(""), turn, req, onEvent)
}

// sendVia is send against target t: its provider, its retry policy, and its
// giveUp rule (a summarizer stops at once on a refused connection).
func (l *Loop) sendVia(ctx context.Context, t requestTarget, turn int, req ProviderRequest, onEvent func(router.StreamEvent)) (ProviderResult, int, error) {
	forward := func(e ProviderEvent) {
		if ev, ok := toStreamEvent(e); ok {
			onEvent(ev)
		}
	}
	total := t.retry.MaxRetries + 1
	for attempt := 1; ; attempt++ {
		res, err := t.provider.Complete(ctx, req, forward)
		if err == nil {
			return res, attempt - 1, nil
		}
		if ctx.Err() != nil || !IsRetryable(err) || t.retry.TooLongToWait(err) || (t.giveUp != nil && t.giveUp(err)) {
			return ProviderResult{}, attempt - 1, err
		}
		if attempt >= total {
			return ProviderResult{}, attempt - 1, fmt.Errorf("%d denemeden sonra: %w", attempt, err)
		}
		wait := t.retry.Delay(attempt, err)
		if t.side {
			// The summarizer's provider text stays out of the log (sideErrorText).
			log.Printf("harness: turn %d: geçici sağlayıcı hatası, deneme %d/%d başarısız (sınıf %s), %s sonra yeniden: %s",
				turn, attempt, total, errorClass(err), wait.Round(time.Millisecond), sideErrorText(err))
		} else {
			log.Printf("harness: turn %d: geçici sağlayıcı hatası, deneme %d/%d başarısız (sınıf %s), %s sonra yeniden: %v",
				turn, attempt, total, errorClass(err), wait.Round(time.Millisecond), err)
		}
		onEvent(router.StreamEvent{
			Type:        "provider_retry",
			Message:     retryNotice(attempt+1, total, err),
			Attempt:     attempt + 1,
			MaxAttempts: total,
			RetryAt:     time.Now().Add(wait),
		})
		if err := t.retry.sleep(ctx, wait); err != nil {
			return ProviderResult{}, attempt - 1, err
		}
	}
}

// ResumeRequest continues a run that was paused waiting for a human.
type ResumeRequest struct {
	RunRequest
	// Call is the tool call the run stopped on, and Decision is what the human
	// eventually answered about it. The gate is not asked again: the answer
	// already exists, it just arrived at a process that was never blocked.
	Call     ToolCall
	Decision approval.Decision
	// Remaining are the calls the model asked for after Call in the same turn.
	// They still go through the gate normally - only the one that was parked
	// carries an answer.
	Remaining []ToolCall
	// Request is the classified approval the decision answers, used to record
	// the audit line and to widen the gate to the decision's scope.
	Request approval.Request
}

// Resume finishes the turn a paused run stopped inside, then carries the
// conversation on as an ordinary Run.
//
// This is the second half of restart durability. Run cannot do it: the stored
// conversation ends with an assistant message asking for tools, so handing it
// straight back to a provider would either be rejected (Anthropic requires a
// result for every tool_use) or make the model re-ask. The parked call has to
// actually execute, with the decision the human gave, before the loop can move
// on.
func (l *Loop) Resume(ctx context.Context, req ResumeRequest, onEvent func(router.StreamEvent)) (RunResult, error) {
	if onEvent == nil {
		onEvent = func(router.StreamEvent) {}
	}

	messages := append([]Message(nil), req.Messages...)
	toolCalls := 0

	messages = append(messages, l.executeDecided(ctx, req, onEvent))
	toolCalls++

	// The rest of the turn goes through the same scheduling as a live turn,
	// parallel batches included: Remaining is exactly what the live loop
	// would still have had in front of it.
	messages, ran, err := l.runCalls(ctx, req.RunRequest, messages, req.Remaining, onEvent)
	toolCalls += ran
	if err != nil {
		return RunResult{Messages: messages, ToolCalls: toolCalls, StopReason: StopToolUse}, err
	}
	// The parked turn's results are all in: a tool boundary like any other
	// (H2.8a). The caller hands the source in again with the RunRequest; the
	// Run below keeps asking it.
	messages, _ = l.takePendingInput(ctx, req.RunRequest, messages, onEvent)

	// Prompt is deliberately empty: the conversation already carries
	// everything, and adding a synthetic user turn would put words in the
	// user's mouth in a transcript they will read later.
	cont := req.RunRequest
	cont.Prompt = ""
	cont.Messages = messages

	result, err := l.Run(ctx, cont, onEvent)
	result.ToolCalls += toolCalls
	return result, err
}

// takePendingInput asks req's PendingInput source (if any) and appends each
// returned message as its own user message, reporting whether it appended
// any. Only called at a boundary (PendingInputSource's doc).
func (l *Loop) takePendingInput(ctx context.Context, req RunRequest, messages []Message, onEvent func(router.StreamEvent)) ([]Message, bool) {
	if req.PendingInput == nil || ctx.Err() != nil {
		return messages, false
	}
	took := false
	for _, in := range req.PendingInput(ctx) {
		if strings.TrimSpace(in.Text) == "" {
			continue
		}
		messages = append(messages, Message{Role: RoleUser, Content: in.Text, MidTurn: true, TurnID: req.TurnID})
		l.record(ctx, req, history.Message{Role: history.RoleUser, Content: in.Text})
		onEvent(router.StreamEvent{Type: "user_message", Delta: in.Text, InputID: in.ID})
		took = true
	}
	return messages, took
}

// executeDecided runs the call that was parked, applying the answer the human
// gave rather than asking again.
func (l *Loop) executeDecided(ctx context.Context, req ResumeRequest, onEvent func(router.StreamEvent)) Message {
	// The parked call is stored as the model made it; a CallTool call is
	// resolved again, to the same target the card was raised for (H2.9d).
	call := l.resolveCall(req.Call)
	onEvent(call.useEvent())
	start := time.Now()
	if call.refused != nil {
		return l.finishCall(ctx, req.RunRequest, call, *call.refused, DecisionProxyRefused, time.Since(start), onEvent)
	}
	toolCall := call.call

	allowed := req.Decision != approval.DecisionDeny
	res := tools.Fail(tools.ClassDenied,
		"kullanıcı bu çağrıyı reddetti; başka bir yol dene veya nedenini sor")

	// The plan lock before the decision (WithPlanLock): an answer given to a
	// parked call does not let it past a plan that is not approved.
	if planRes, refused := l.planRefusal(toolCall); refused {
		return l.finishCall(ctx, req.RunRequest, call, planRes, DecisionPlanLocked, time.Since(start), onEvent)
	}
	if l.gate != nil {
		// Routed through the gate so the decision means the same thing it
		// would have meant live: one audit line, and session/always actually
		// widening the gate instead of quietly degrading to once.
		askReq := req.Request
		if askReq.Tool == "" {
			askReq = approval.Classify(toolCall)
			askReq.ID, askReq.SessionID = req.Request.ID, req.SessionID
		}
		if askReq.Via == "" {
			askReq.Via = toolCall.Via
		}
		allowed, res = l.gate.Apply(req.SessionID, askReq, req.Decision)
		if allowed {
			var cleanup func()
			ctx, cleanup = l.gate.CallContext(ctx, askReq.ID)
			defer cleanup()
			// A parked request does not keep its External flag on disk
			// (json:"-"): the gate classifies the call again to say it.
			classified, _ := l.gate.WouldAsk(toolCall)
			ctx = tools.WithCallApproval(ctx, tools.CallApproval{ID: askReq.ID, Decision: string(req.Decision), External: classified.External})
		}
	}
	if allowed {
		res = l.dispatch(ctx, toolCall)
	}
	return l.finishCall(ctx, req.RunRequest, call, res, string(req.Decision), time.Since(start), onEvent)
}

// finishCall is the one place a finished call is reported, whichever path ran
// it (execute, executeDecided, a parallel batch): output masked, tool_result
// event, receipt, history line, and the message fed back to the model.
//
// Masked once, here, before the same output reaches the live dashboard event,
// the receipt, persisted history and the model's own next turn - a tool as
// unrestricted as bash can print anything the process environment or
// filesystem holds, `env` among them (TASKS.md item 7).
//
// A Memory write's own digests travel on res (tools.Result.Memory) and become
// the message's mark here (ownMemoryWrite).
//
// The message, the event's Tool and the history line keep the call as the
// model made it (a CallTool call stays one, so the provider pairs it); the
// receipt names what ran, and the events add it as Target (loopCall, H2.9d).
func (l *Loop) finishCall(ctx context.Context, req RunRequest, lc loopCall, res tools.Result, decision string, elapsed time.Duration, onEvent func(router.StreamEvent)) Message {
	call := lc.ToolCall
	res.Output = redact.Text(res.Output)
	// An image goes into the media store and the message keeps a reference
	// (media.go); everything below - events, receipt, history - sees only
	// the text. When the model does not get the image the text says so.
	media, note := l.toolResultMedia(call, res)
	if note != "" {
		res.Output += "\n" + note
	}

	onEvent(router.StreamEvent{
		Type:        "tool_result",
		Tool:        call.Name,
		Output:      res.Output,
		IsError:     res.IsError,
		CallID:      call.ID,
		Code:        res.Code,
		FileChanges: res.FileChanges,
		Target:      lc.target,
	})

	l.writeToolReceipt(req, lc.receiptCall(), res, decision, elapsed)
	l.record(ctx, req, history.Message{
		Role: history.RoleTool, Content: res.Output, ToolName: call.Name,
	})

	return Message{
		Role:       RoleTool,
		Content:    res.Output,
		ToolCallID: call.ID,
		ToolName:   call.Name,
		IsError:    res.IsError,
		TurnID:     req.TurnID,
		Media:      media,
		Memory:     l.ownMemoryWrite(call, res),
	}
}

// execute runs one tool call through the gate and the registry, emits its
// events, writes its receipt, and returns the message to feed back to the model.
//
// A refused or failed call is NEVER an error return: it becomes a tool result
// the model can read and react to. That is the difference between a gate and a
// crash, and it is what lets an agent try another approach after being told no.
func (l *Loop) execute(ctx context.Context, req RunRequest, prior []Message, model ToolCall, rest []ToolCall, onEvent func(router.StreamEvent)) Message {
	// Resolved first: from here on everything judges what runs (loopCall).
	call := l.resolveCall(model)
	onEvent(call.useEvent())
	start := time.Now()
	if call.refused != nil {
		return l.finishCall(ctx, req, call, *call.refused, DecisionProxyRefused, time.Since(start), onEvent)
	}
	toolCall := call.call

	// An explicit flag rather than inferring from the result: a tool that
	// legitimately returns empty output would otherwise be indistinguishable
	// from "the gate said nothing", and the loop would run a refused call.
	var (
		res      tools.Result
		refused  bool
		decision = string(approval.DecisionAuto)
	)
	// The plan lock comes before the gate (WithPlanLock): a call it refuses
	// raises no card, is parked nowhere, and no mode or grant answers for it.
	if planRes, locked := l.planRefusal(toolCall); locked {
		res, refused, decision = planRes, true, DecisionPlanLocked
	} else if l.gate != nil {
		// The id is minted here, before the gate can block, because the same
		// value has to appear in three places at once: the persisted file, the
		// approval_request event the user sees, and the endpoint their answer
		// is addressed to.
		approvalID := approval.NewID()
		paused := false
		if askReq, willAsk := l.gate.WouldAsk(toolCall); willAsk {
			askReq.ID, askReq.SessionID = approvalID, req.SessionID
			// The file keeps the call as the model made it (a resume
			// resolves it again) and the request the card was raised for.
			paused = l.savePending(req, prior, call.asCall(), rest, askReq)
		}

		outcome := l.gate.Evaluate(ctx, req.SessionID, approvalID, toolCall)
		if outcome.Allowed {
			var cleanup func()
			ctx, cleanup = l.gate.CallContext(ctx, approvalID)
			defer cleanup()
			// The gate's id and decision travel with the call (H3.6h): an
			// external MCP call's audit record carries both.
			ctx = tools.WithCallApproval(ctx, tools.CallApproval{ID: approvalID, Decision: string(outcome.Decision), External: outcome.Request.External})
		}

		// Retire the paused state only when a human actually answered. A wait
		// that ended because the context died is the case this file exists
		// for: a killed gateway and a closed dashboard look identical from
		// disk, and both should still be resumable.
		if paused && ctx.Err() == nil {
			l.clearPending(req.SessionID)
		}

		// The gate's own answer is recorded verbatim - "auto" for a call
		// nobody had to be asked about, the human's actual once/session/always
		// when there was one. Flattening those to "allowed" would make a
		// pre-approved night-task call indistinguishable from one a person
		// deliberately permitted, which is the distinction an audit is for.
		decision = string(outcome.Decision)
		if !outcome.Allowed {
			res, refused = outcome.Result, true
		}
	}
	if !refused {
		res = l.dispatch(ctx, toolCall)
	}
	return l.finishCall(ctx, req, call, res, decision, time.Since(start), onEvent)
}

// savePending records the conversation just before the loop blocks on a
// human, and reports whether anything was written.
//
// Failures are logged rather than returned: not being able to persist the
// pause degrades resumability, it does not invalidate the approval the user is
// about to give. The run still waits and still works in this process.
func (l *Loop) savePending(req RunRequest, prior []Message, call tools.Call, rest []ToolCall, askReq approval.Request) bool {
	if l.pending == nil || req.SessionID == "" {
		return false
	}
	messages, err := MarshalMessages(prior)
	if err != nil {
		log.Printf("harness: duraklatılan oturum serileştirilemedi: %v", err)
		return false
	}
	remaining := make([]tools.Call, 0, len(rest))
	for _, c := range rest {
		remaining = append(remaining, tools.Call{ID: c.ID, Name: c.Name, Input: c.Input})
	}
	err = l.pending.Save(pending.Session{
		SessionID:      req.SessionID,
		ApprovalID:     askReq.ID,
		AgentID:        req.AgentID,
		AccountID:      req.AccountID,
		Brand:          req.Brand,
		Model:          l.model,
		WorkDir:        req.WorkDir,
		Messages:       messages,
		PendingCall:    call,
		RemainingCalls: remaining,
		Request:        askReq,
		CreatedAt:      time.Now(),
	})
	if err != nil {
		log.Printf("harness: duraklatılan oturum kaydedilemedi: %v", err)
		return false
	}
	return true
}

func (l *Loop) clearPending(sessionID string) {
	if l.pending == nil || sessionID == "" {
		return
	}
	if err := l.pending.Delete(sessionID); err != nil {
		log.Printf("harness: duraklatılan oturum silinemedi: %v", err)
	}
}

// schemas are the tools as a model with that context window is told of them;
// none for a model that refuses them (ToolRefuser).
func (l *Loop) schemas(ctx context.Context, window int) []ToolSchema {
	if r, ok := l.provider.(ToolRefuser); ok && r.RefusesTools(ctx, l.model) {
		return nil
	}
	short := l.shortTools != nil && l.shortTools(window)
	out := make([]ToolSchema, 0, l.registry.Len())
	for _, s := range l.registry.Schemas() {
		if short {
			s = tools.ShortSchema(s)
		}
		out = append(out, ToolSchema{Name: s.Name, Description: s.Description, Parameters: s.Parameters})
	}
	return out
}

// recordTimeout bounds one history write; record does not wait on the Run's
// context, so a stuck store would otherwise hold the Run.
const recordTimeout = 5 * time.Second

// record appends to the conversation store. Failures are logged, never
// returned: losing a history line must not fail the user's actual work.
//
// The write outlives a stopped Run: what was said before the stop is still
// what was said (Recall finds it), as the request log keeps a request the
// user aborted (complete).
func (l *Loop) record(ctx context.Context, req RunRequest, m history.Message) {
	if l.history == nil || req.SessionID == "" {
		return
	}
	m.SessionID = req.SessionID
	m.AgentID = req.AgentID
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	if _, err := l.history.Append(ctx, m); err != nil {
		log.Printf("harness: konuşma kaydedilemedi: %v", err)
	}
}

// writeTurnReceipt writes the one turn-level line for a Run: account, brand,
// model, duration, token and cache counters summed over its model requests,
// and how it ended. Before H2.2a a native turn left only tool_call lines, so
// the daily rollups (receipt.Writer.TodaySummary/TodayAttempts/
// TodayByAccount) never saw native usage. No other path writes a line for a
// native turn: the router only receipts the CLI engines it executes.
//
// A turn-cap stop is recorded as an error (the task did not finish), an HTTP
// 429 that survived the retries as rate_limited.
//
// A canceled Run (stop button, or the client leaving while the turn waits for
// an approval) is not an account failure: it is recorded as canceled when it
// already spent tokens, and not at all when it spent none. A turn that was
// parked on an approval and later resumed therefore leaves two lines, one
// per Run, each with only its own requests' tokens.
func (l *Loop) writeTurnReceipt(req RunRequest, result RunResult, err error, elapsed time.Duration) {
	if l.receipts == nil {
		return
	}
	canceled := errors.Is(err, context.Canceled)
	if canceled && result.InputTokens+result.OutputTokens+
		result.CacheReadInputTokens+result.CacheCreationInputTokens == 0 {
		return
	}
	rec := receipt.Receipt{
		Timestamp:                time.Now(),
		AccountID:                req.AccountID,
		Brand:                    req.Brand,
		Model:                    l.model,
		Result:                   receipt.ResultSuccess,
		DurationMs:               elapsed.Milliseconds(),
		InputTokens:              result.InputTokens,
		OutputTokens:             result.OutputTokens,
		CacheReadInputTokens:     result.CacheReadInputTokens,
		CacheCreationInputTokens: result.CacheCreationInputTokens,
		CostUSD:                  result.CostUSD,
		SessionID:                req.SessionID,
		AgentID:                  req.AgentID,
	}
	req.Receipt.Apply(&rec)
	var pe *ProviderError
	switch {
	case canceled:
		rec.Result, rec.ErrorMessage = receipt.ResultCanceled, "iptal edildi"
	case err != nil && errors.As(err, &pe) && pe.Status == http.StatusTooManyRequests:
		rec.Result, rec.ErrorMessage = receipt.ResultRateLimited, err.Error()
	case err != nil:
		rec.Result, rec.ErrorMessage = receipt.ResultError, err.Error()
	case result.StopReason == "max_turns":
		rec.Result, rec.ErrorMessage = receipt.ResultError, fmt.Sprintf("tur sınırına ulaşıldı (%d)", l.maxTurns)
	}
	_ = l.receipts.Write(rec)
}

// writeToolReceipt writes the line of call, what ran: a proxied call's target,
// by its own name and input, with ToolVia naming the proxy (H2.9d).
func (l *Loop) writeToolReceipt(req RunRequest, call tools.Call, res tools.Result, decision string, elapsed time.Duration) {
	if l.receipts == nil {
		return
	}
	rec := receipt.Receipt{
		Timestamp:    time.Now(),
		AccountID:    req.AccountID,
		Brand:        req.Brand,
		Result:       receipt.ResultToolCall,
		DurationMs:   elapsed.Milliseconds(),
		ToolName:     call.Name,
		ToolInput:    receipt.TruncateToolInput(string(call.Input)),
		ToolDecision: decision,
		ToolIsError:  res.IsError,
		ToolVia:      call.Via,
		SessionID:    req.SessionID,
		AgentID:      req.AgentID,
	}
	req.Receipt.Apply(&rec)
	_ = l.receipts.Write(rec)
}

// toStreamEvent maps a provider event onto the wire schema the dashboard
// already renders (router.StreamEvent, Amadeus#18), reporting whether it
// should be forwarded at all.
//
// A provider's tool_use is deliberately DROPPED. Every adapter announces a
// call as it streams, and execute emits its own tool_use just before running
// it - so forwarding both put two cards on screen for one call, in the
// dashboard and on the terminal alike (found live on 2026-09-02 running
// `amadeus chat` against qwen3:8b). The loop's event is the one that survives:
// it is the one paired with a tool_result, and the one the approval request
// sits between. The provider's is a duplicate announcement, and the few
// milliseconds it arrives earlier do not buy back a doubled transcript.
func toStreamEvent(e ProviderEvent) (router.StreamEvent, bool) {
	switch e.Type {
	case EventThinking:
		return router.StreamEvent{Type: "thinking", Delta: e.Delta}, true
	case EventNotice:
		return router.StreamEvent{Type: "notice", Message: e.Delta}, true
	case EventToolUse:
		return router.StreamEvent{}, false
	default:
		return router.StreamEvent{Type: "text", Delta: e.Delta}, true
	}
}

// MarshalMessages serializes a conversation for persistence - the shape a
// paused session is stored in and resumed from.
func MarshalMessages(messages []Message) ([]byte, error) {
	return json.Marshal(messages)
}

// UnmarshalMessages restores a conversation.
func UnmarshalMessages(data []byte) ([]Message, error) {
	var out []Message
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("harness: konuşma çözümlenemedi: %w", err)
	}
	return out, nil
}

// Describe renders a short human-readable summary of a run, for CLI output
// and logs.
func (r RunResult) Describe() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d tur, %d araç çağrısı", r.Turns, r.ToolCalls)
	if r.InputTokens > 0 || r.OutputTokens > 0 {
		fmt.Fprintf(&b, ", %d/%d token", r.InputTokens, r.OutputTokens)
	}
	if r.CostUSD != nil {
		fmt.Fprintf(&b, ", $%.4f", *r.CostUSD)
	}
	if r.StopReason != StopEndTurn {
		fmt.Fprintf(&b, " (%s)", r.StopReason)
	}
	return b.String()
}
