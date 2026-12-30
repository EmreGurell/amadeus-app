package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/harness"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpapproval"
	"amadeus/internal/mcpbridge"
	"amadeus/internal/mcpserver"
	"amadeus/internal/redact"
	"amadeus/internal/router"
	"amadeus/internal/turnbudget"
	"amadeus/internal/turnregistry"
)

// A main chat turn (/v1/chat/stream) of an agent whose brand has no CLI
// (accounts.NativeOnlyBrand: the OpenAI compatible providers) runs on the
// native loop (H3.1f) instead of RouteStream, which refuses such a target
// (router.ErrNativeOnly). Everything around the run is the chat's own and is
// shared with CLI turns: the turn registry (reconnect, stop), the turn budget,
// the journal and the chat record store. What differs is inside the run:
//
//   - The record is a native one (acquireNative): the gateway names the
//     conversation and the session event carries that name.
//   - The loop is built per turn (engine.Build) with an Asker bound to the
//     turn, and without Pending: a waiting approval ends with the turn and is
//     never resumed from disk, as on a CLI chat.
//   - The conversation is saved however the turn ends; a stopped or failed
//     turn's calls that never ran get a result saying so
//     (harness.CloseUnansweredToolCalls). The chat's record is marked before
//     the turn runs and cleared once it is saved (markNativeTurn): a chat
//     whose last turn may be missing from its conversation is not resumed.
//   - The endpoint is fixed for the chat's life. The account may change to a
//     compatible one (same brand, endpoint and model) when the chat's own
//     cannot be used, at a turn's start or at a request boundary inside it
//     (H3.2c, chat_native_failover.go); a chat no compatible account can
//     serve is errNativeChatAccountChanged.
//   - Messages given to the running turn (POST /v1/chat/turns/{id}/input)
//     join it at the loop's boundaries (chatTurnInput, H3.6c).
//   - A compaction (action "compact", H3.6c) is a turn of its own with the
//     same setup and no mark: nativeChatTurn.compact.
//
// claude/codex agents never take this path, whatever their engine field says.

// nativeChatTurn is the native half of a chatTurn.
type nativeChatTurn struct {
	turn    *chatTurn
	resumed bool
	// turnID is the registry id the turn will run under, chosen before it
	// starts: the loop is built (and files its checkpoints) under it before
	// the stream opens.
	turnID string
	// messages is the conversation the turn starts from.
	messages []harness.Message
	// started: harness.startSession took the chat's session id.
	started bool
	// built is the turn's loop, assembled before the stream opens so a turn
	// that cannot be built is an HTTP error, not an empty stream.
	built engine.Built
	// asker is the turn's asker, given to Build; run binds it to the running
	// turn (bindAsker) before the loop can ask.
	asker *nativeChatAsker
	// questioner is the turn's AskUserQuestion, given to Build and bound by
	// run the same way.
	questioner *nativeChatQuestioner
	// pluginAsker is the turn's plugin install card (H8.2-4), given to Build
	// and bound by run the same way; nil without -plugin-request.
	pluginAsker *nativePluginAsker
	// planner is a plan-mode turn's plan approver (H3.6g, plan), given to
	// Build and bound by run the same way; nil on every other turn.
	planner *nativeChatPlanner
	// planEntry is EnterPlanMode's hook on a turn a person reads (H5.1f),
	// bound by run; nil on a compaction and on the gateway's own turns.
	planEntry *nativeChatPlanEntry
	// goalPin is the goal the turn's usage is counted toward (H7.1b fix 1,
	// chatTurnGoalPin), set when the turn is built.
	goalPin *chatTurnGoalPin
	// turnLimit: the run ended on its turn limit, with a done of its own
	// making; no Stop hook runs on that end (H8.1d).
	turnLimit bool
	// notices is the turn's outlet its NotifyUser publishes through (H7.3a
	// fix round 1): open while run runs, closed before it returns.
	notices *turnOutlet
	// prompt is what the model gets as the user's message: the chat's prompt
	// (chatTurn.applyTurnContext) with the text attachments embedded
	// (nativeAttachmentInput). The journal and the client keep the visible text
	// and the attachment ids, as on a bridge turn.
	prompt string
	// media are the message's images (H3.6b), already in the media store:
	// the user message's Media, however the turn ends.
	media []harness.MediaRef
	// fork is the real branch this new chat starts as (H3.2b,
	// chat_native_fork.go); nil on every other turn.
	fork *nativeFork
	// account is the account the turn is built on (H3.2c): the chat's own,
	// or the compatible one that replaced it when the turn started; rule is
	// the rule it was chosen by, which the built turn must still meet.
	account accounts.Account
	rule    nativeAccountRule
	// failover moves the turn to another compatible account at a request
	// boundary, and knows the account that served it last; nil on a
	// compaction.
	failover *nativeFailover
	// reads are the chat's read attachments as this turn hands them out
	// (H3.6e, nativeReadRoots): the loop's read-only roots, the list the mark
	// writes, the notes of the message's own. priorReads is the list the
	// record had before, put back when a resumed chat's turn never runs.
	reads      nativeReadSetup
	priorReads []nativeReadAttachment
	// external is the session's external tool slot (H3.6h) when the agent
	// has an external MCP server assigned: Build is given it empty, run
	// opens the servers and installs their tools before the loop runs. Nil
	// on a compaction and for every other agent.
	external *engine.ExternalTools
}

// nativeChatAsker is the Asker Build is given before the turn runs: run
// binds it to the turn's context and its event sink. The loop asks only
// inside Run, which starts after the binding.
type nativeChatAsker struct {
	broker *approval.Broker
	ctx    context.Context
	sink   func(router.StreamEvent)
}

func (a *nativeChatAsker) Ask(callCtx context.Context, r approval.Request) (approval.Decision, error) {
	if a.ctx == nil {
		return approval.DecisionDeny, errors.New("chat: onay turdan önce soruldu")
	}
	if err := a.ctx.Err(); err != nil {
		return approval.DecisionDeny, err
	}
	// Asked for the turn the asker is bound to (approval.WithTurn), whatever
	// context the loop hands the call.
	d, err := a.broker.Ask(approval.WithTurn(callCtx, approval.TurnFrom(a.ctx)), r)
	if a.ctx.Err() != nil {
		return approval.DecisionDeny, a.ctx.Err()
	}
	if err == nil {
		a.sink(router.StreamEvent{Type: string(sessionlog.ApprovalDecided), ApprovalID: r.ID, Decision: string(d)})
	}
	return d, err
}

// nativeChatQuestioner is the AskUserQuestion of a native main chat turn
// (H3.1f-2): Build is given it before the turn runs, run binds it to the turn
// (chatQuestioner, as on the Claude main chat's bridge: the same card, the
// same answer endpoint, withdrawn when the turn ends). The loop asks only
// inside Run, which starts after the binding.
type nativeChatQuestioner struct {
	bound tools.Questioner
}

func (q *nativeChatQuestioner) AskQuestions(ctx context.Context, callID string, questions []tools.Question) (tools.QuestionAnswers, error) {
	if q.bound == nil {
		return tools.QuestionAnswers{}, errors.New("chat: soru turdan önce soruldu")
	}
	return q.bound.AskQuestions(ctx, callID, questions)
}

// pluginHost is the turn's RequestPluginInstall host, its card bound to the
// turn by run; nil (no tool) without -plugin-request.
func (n *nativeChatTurn) pluginHost(deps *HarnessDeps, sessionID string, person bool) *tools.PluginRequestHost {
	host := chatPluginRequestHost(deps, sessionID, person)
	if host == nil {
		return nil
	}
	n.pluginAsker = &nativePluginAsker{}
	host.Ask = n.pluginAsker.ask
	return host
}

// nativeChatPlanner is the plan approver of a native main chat turn in plan
// mode (H3.6g): Build is given it before the turn runs, run binds it to the
// turn. It asks through the Claude bridge's own chatPlanApprover (the same
// card, the same decision endpoint, withdrawn when the turn ends, never
// answered by an approval mode), and on an approval in acceptEdits it turns
// the turn's gate to accept edits (Gate.AcceptEdits), as the bridge does.
type nativeChatPlanner struct {
	bound mcpserver.PlanApprover
	gate  *approval.Gate
}

func (p *nativeChatPlanner) ApprovePlan(ctx context.Context, callID string, input json.RawMessage) (tools.PlanVerdict, error) {
	if p.bound == nil {
		return tools.PlanVerdict{}, errors.New("chat: plan turdan önce soruldu")
	}
	d, err := p.bound(ctx, callID, input)
	if err != nil {
		return tools.PlanVerdict{}, err
	}
	if !d.Approved {
		return tools.PlanVerdict{Note: d.Message}, nil
	}
	accept := d.Mode == approval.PlanModeAcceptEdits
	if accept && p.gate != nil {
		p.gate.AcceptEdits()
	}
	return tools.PlanVerdict{Approved: true, AcceptEdits: accept}, nil
}

// nativeChatPlanEntry is EnterPlanMode's hook on a native main chat turn a
// person reads (H5.1f): the chat is kept in plan mode past the turn
// (markChatPlanMode, source model, with the reason) and the client is told
// with a plan_mode event, so the plan switch shows on. run binds sink before
// the loop runs. A durable record that cannot be written leaves this turn
// locked all the same (the tool closed its lock first), and the process's own
// mark keeps the next turns locked while the gateway runs; the error goes back
// to the tool, which tells the model the mark may not outlive a restart, and
// the log warns.
type nativeChatPlanEntry struct {
	deps      *HarnessDeps
	sessionID string
	sink      func(router.StreamEvent)
}

// chatEventPlanMode is the stream event of a chat entering plan mode.
const chatEventPlanMode = "plan_mode"

// planModeNotice is the journal's notice line for a plan_mode event.
func planModeNotice(ev router.StreamEvent) string {
	if reason := strings.TrimSpace(ev.Message); reason != "" {
		return "Model plan moduna geçti: " + reason
	}
	return "Model plan moduna geçti."
}

func (e *nativeChatPlanEntry) enter(ctx context.Context, reason string) error {
	err := markChatPlanMode(context.WithoutCancel(ctx), e.deps, e.sessionID, chatPlanSourceModel, reason)
	if err != nil {
		log.Printf("chat: UYARI: modelin girdiği plan modu kalıcı kaydedilemedi (%s); bu süreçte sürer, gateway yeniden başlarsa sürmeyebilir: %v", e.sessionID, err)
	}
	if e.sink != nil {
		on := true
		e.sink(router.StreamEvent{Type: chatEventPlanMode, PlanMode: &on, PlanSource: chatPlanSourceModel, Message: reason})
	}
	return err
}

// plan reports whether the turn runs in plan mode (H3.6g): the chat's switch,
// sent with every turn, or the chat's own plan mark (H5.1f, read when the turn
// is set up); a compaction has no plan.
func (b chatStreamRequest) plan() bool { return b.PlanMode && !b.compact() }

// nativePlanDirective is what a plan-mode turn adds to the model's user
// message (never the system prompt, whose bytes stay the chat's cache prefix;
// never the visible message, which the journal and the client keep). It stays
// in the conversation, so it says it is for this turn only: a later turn in
// plan mode carries its own. The body is EnterPlanMode's too
// (tools.PlanDirectiveTR).
const nativePlanDirective = "\n\n[Plan modu - yalnız bu tur için] " + tools.PlanDirectiveTR + " " +
	"Bu not yalnız bu tur içindir: sonraki turlarda plan modu kendiliğinden geçerli değildir."

// withPlanDirective is prompt with the plan-mode directive when plan is on.
func withPlanDirective(prompt string, plan bool) string {
	if !plan {
		return prompt
	}
	return prompt + nativePlanDirective
}

// nativeBuildError is a turn that could not be assembled: an agent, account
// or key the caller can fix. Answered 400 before any event, as
// /v1/harness/stream answers it.
type nativeBuildError struct{ err error }

func (e nativeBuildError) Error() string { return redact.Text(e.err.Error()) }
func (e nativeBuildError) Unwrap() error { return e.err }

// nativeTurnError is how a native run ends with an error: its text masked,
// and whether the run already put an error event on the stream (the loop
// reports a failed request itself), so handleChatStream adds no second one.
type nativeTurnError struct {
	err      error
	reported bool
}

func (e nativeTurnError) Error() string { return redact.Text(e.err.Error()) }
func (e nativeTurnError) Unwrap() error { return e.err }

// nativeErrorReported: err is a native run's error already on the stream.
func nativeErrorReported(err error) bool {
	var native nativeTurnError
	return errors.As(err, &native) && native.reported
}

// nativeChatTarget reports whether body's turn runs natively: an agent of a
// brand without a CLI, or a local server's model (H3.6o, an agent on it or
// the model itself), on a gateway with the harness and the chat store. A
// gateway without them keeps the router's refusal, or its answer without
// tools.
func (d chatStreamDeps) nativeChatTarget(body chatStreamRequest) bool {
	if d.sessions == nil || d.harness == nil || d.harness.Engine == nil || d.harness.Broker == nil {
		return false
	}
	if accounts.LocalServerBrand(body.Brand) {
		// A chat of this store goes on here or is refused here: the router
		// would answer its next message without what was said before.
		if chatForkIDPattern.MatchString(body.CLISessionID) {
			return true
		}
		// An agent set to the CLI engine, an account the native engine cannot
		// serve, and a target that does not resolve stay the router's.
		_, _, mode, err := d.harness.Engine.Resolve(engineRequest(body))
		return err == nil && mode == agents.EngineNative
	}
	return body.AgentID != "" && accounts.NativeOnlyBrand(body.Brand)
}

// nativeAgentID is the agent id the turn's loop is built with: the chat's
// agent, or a chat with a model itself, the brand's reserved id.
func (b chatStreamRequest) nativeAgentID() string {
	if b.AgentID != "" {
		return b.AgentID
	}
	return engine.BrandAgentID(b.Brand)
}

// turnEffort is the reasoning effort a native turn's loop is built with: the
// request's, except on a compaction, whose one request (the summary) never
// carries one (harness.IsCompactionRequest) and so has nothing to check it
// against. The gateway keeps no effort of its own: the client sends the
// chat's with every turn.
func (b chatStreamRequest) turnEffort() string {
	if b.compact() {
		return ""
	}
	return b.Effort
}

// nativeTurn sets up turn as a native one, before the turn is registered: the
// refusals, the record, the session's single flight, the conversation and the
// loop itself all answer here with an HTTP status rather than a stream event.
// A new chat that fails here leaves nothing behind (abandon).
func (d chatStreamDeps) nativeTurn(turn *chatTurn) (*chatTurn, error) {
	body := turn.body
	// The account the turn runs on (H3.2c, chat_native_failover.go): a
	// resumed chat's own when it is usable, else a compatible one; a new
	// chat's the one that serves the agent now, or a compatible one; a real
	// branch's its parent's, or one compatible with it (resolveNativeFork).
	var fork *nativeFork
	if body.Fork != nil && nativeForkAnchorPattern.MatchString(body.Fork.Anchor) {
		fork = d.resolveNativeFork(body)
	}
	if fork != nil {
		// A real branch (H3.2b): the conversation already holds the earlier
		// messages and their attachments' text and image references, so only
		// this message's own attachments are taken (body.Fork.Attachments,
		// all among the request's: usable), as on a CLI chat's branch
		// (chatTurn.streamFork). It runs in the parent's folder.
		turn.body.Attachments = append([]string(nil), body.Fork.Attachments...)
		turn.body.WorkDir = fork.parent.WorkDir
		turn.forkParent = &fork.parent
		body = turn.body
	}
	// Attachments first: a refused one (a kind this turn does not take, a
	// text over the limit, a file that is not the caller's) leaves no
	// record, no conversation and no mark. Images are only resolved here;
	// they are read and prepared once the loop is built (storeNativeImages).
	attachments, err := d.nativeAttachmentInput(body)
	if err != nil {
		return nil, err
	}
	// A new chat's account is resolved before anything is made, as before
	// H3.2c: an agent with no usable account is refused here.
	var (
		newAccount accounts.Account
		rule       nativeAccountRule
	)
	if body.CLISessionID == "" {
		if fork != nil {
			newAccount, rule = fork.account, fork.rule
		} else if newAccount, rule, err = d.newChatAccount(body); err != nil {
			return nil, err
		}
	}
	// The chat's effort (H3.6d), sent with every turn as on a bridge chat:
	// refused before anything is made or marked when the model is not known
	// to take it. Build checks it again for the same answer. Checked on the
	// account the turn runs on; a resumed chat's is known once its record is
	// read, so its check comes right after acquireNative.
	checkEffort := func(account accounts.Account) error {
		effort := body.turnEffort()
		if effort == "" {
			return nil
		}
		ctx := d.requestCtx
		if ctx == nil {
			ctx = context.Background()
		}
		if err := d.harness.Engine.CheckEffort(ctx, engine.Request{AgentID: body.nativeAgentID(), AccountID: account.ID, Model: body.Model, Effort: effort}); err != nil {
			return nativeBuildError{err: err}
		}
		return nil
	}
	if body.CLISessionID == "" {
		if err := checkEffort(newAccount); err != nil {
			return nil, err
		}
	}
	native, err := d.sessions.acquireNative(body, d.roots, func(rec *chatMetadata) (accounts.Account, error) {
		if rec == nil {
			return newAccount, nil
		}
		account, resumedRule, err := d.resumedChatAccount(body, *rec)
		rule = resumedRule
		return account, err
	})
	if err != nil {
		return nil, err
	}
	turn.session = native.rec
	n := &nativeChatTurn{turn: turn, resumed: native.resumed, turnID: turnregistry.NewTurnID(), fork: fork, account: native.account, rule: rule}
	turn.native = n
	if native.resumed {
		if err := checkEffort(native.account); err != nil {
			n.abandon()
			return nil, err
		}
	}
	if fork != nil && (native.rec.WorkDir != fork.parent.WorkDir || native.rec.AccountID != fork.account.ID ||
		native.rec.Endpoint != fork.parent.Endpoint) {
		// resolveNativeFork checked the same folder and account: only a
		// folder that changed on disk in between gets here.
		n.abandon()
		return nil, errNativeChatOtherFolder
	}
	// The same single flight /v1/harness/stream and the queued turns take: a
	// session id is busy for every path while this turn runs.
	if !d.harness.startSession(native.rec.ID) {
		n.abandon()
		return nil, errNativeChatBusy
	}
	n.started = true
	if native.resumed {
		if n.messages, err = d.sessions.loadNativeConversation(native.rec); err != nil {
			n.abandon()
			return nil, err
		}
	}
	if fork != nil {
		n.messages = fork.messages
	}
	if !body.compact() {
		// The chat's read attachments (H3.6e): the record's, or a branch's
		// from its parent, then the message's own. An earlier one that cannot
		// be handed out any more is dropped and the turn runs; one of this
		// message's that cannot be is refused here, before anything is marked.
		switch {
		case native.resumed:
			n.priorReads = d.sessions.readAttachmentsOf(native.rec)
		case fork != nil:
			n.priorReads = fork.reads
		}
		if n.reads, err = d.nativeReadRoots(n.priorReads, attachments.reads, native.rec.WorkDir, n.turnID); err != nil {
			n.abandon()
			return nil, err
		}
	}
	// The chat's own plan mark (H5.1f): a chat the model put in plan mode, or
	// the person through the preset, starts its turn locked whatever the
	// client sent. Only a chat that exists can have one.
	if native.resumed && !body.compact() && !body.PlanMode {
		ctx := d.requestCtx
		if ctx == nil {
			ctx = context.Background()
		}
		if chatPlanModeOn(ctx, d.harness, native.rec.ID) {
			turn.body.PlanMode, body.PlanMode = true, true
		}
	}
	turn.applyTurnContext()
	n.prompt = withReadNotes(turn.body.Prompt+attachments.text, n.reads.notes)
	if fork != nil {
		// The user's own message with the turn prefix (applyTurnContext):
		// the rebuilt context in Prompt would repeat the copied history.
		n.prompt = withReadNotes(turn.forkPrompt+attachments.text, n.reads.notes)
	}
	n.prompt = withPlanDirective(n.prompt, body.plan())
	if err := n.build(); err != nil {
		n.abandon()
		return nil, err
	}
	if len(attachments.images) > 0 {
		// The built loop's own decision, the one its requests will read: a
		// model that does not see, or is not known to, gets no image sent
		// (the chat's earlier images become placeholders for it instead).
		if err := nativeImageSupportError(n.built.Loop.PromptImageSupport()); err != nil {
			n.abandon()
			return nil, err
		}
		if n.media, err = d.storeNativeImages(d.harness.Engine.Media, attachments.images); err != nil {
			n.abandon()
			return nil, err
		}
	}
	if body.compact() {
		// A compaction (H3.6c) puts no mark on the chat: it changes the
		// conversation only by saving the compacted one in place of it, and
		// the save is atomic (conversation.Store), so whatever happens to the
		// turn the chat goes on from one of the two. A compaction always
		// names a chat (handleChatStream), so there is no new one to create.
		if !native.resumed {
			n.abandon()
			return nil, errNativeChatNotFound
		}
		return turn, nil
	}
	// The last step before the turn may run: with the mark on disk, nothing
	// that happens to the turn from here (a failed save, a gateway that
	// stops) lets the chat go on from a conversation without it. The mark
	// does not carry the account the turn was built on: the record takes it
	// only when the turn succeeds (H3.2c, run).
	if err := d.sessions.markNativeTurn(native.rec, n.reads.list); err != nil {
		log.Printf("chat: native sohbet kaydı tur öncesi işaretlenemedi: %v", redact.Text(err.Error()))
		n.abandon()
		return nil, errNativeChatNotMarked
	}
	if !native.resumed {
		// Only a chat that will run gets its conversation (empty, or a
		// branch's copy): from here on a resume finds it, whatever happens to
		// the turn.
		if err := d.sessions.createNativeConversation(native.rec, n.messages); err != nil {
			n.abandon()
			return nil, err
		}
	}
	return turn, nil
}

// build assembles the turn's loop (engine.Build) with an Asker the turn binds
// when it runs, and checks it still serves the chat's own account.
func (n *nativeChatTurn) build() error {
	t := n.turn
	deps := t.deps.harness
	rec := t.session
	// Approvals as on a CLI chat (prepareChatBridge), with an asker bound to
	// this turn and no Pending: nothing outlives the turn.
	deps.Engine.InitializePathSessions()
	local := *deps.Engine
	local.Pending = nil
	n.asker = &nativeChatAsker{broker: deps.Broker}
	local.Asker = n.asker
	// A person reads this chat: the model may ask them, as on the Claude
	// main chat.
	n.questioner = &nativeChatQuestioner{}
	n.pluginAsker = nil
	// Plan mode (H3.6g): the plan lock comes with a plan approver. Since
	// H5.1f a turn out of plan mode that a person reads has them too, with
	// the lock off (PlanOff) until the model enters plan mode itself
	// (EnterPlanMode, planEntry). The gateway's own resume (nobody reads it)
	// and a compaction have neither out of plan mode: ExitPlanMode and
	// EnterPlanMode stay in the list as refusing tools (PlanSwitch below,
	// H5.1d).
	var (
		planner tools.PlanApprover
		entered tools.PlanEntered
	)
	// A goal turn (H7.1b) is the gateway's too: no person. It has the plan
	// approver and the lock all the same (fix 1), off until the person turns
	// plan mode on while it runs (deps.plans.attach, run): the same live lock
	// a person's turn has, so the switch narrows a goal turn already running.
	// The model cannot enter plan mode on it (no planEntry: nobody would see
	// the card).
	person := !t.body.compact() && !t.body.gatewayTurn()
	goalTurn := t.body.goalTurn != nil && !t.body.compact()
	// A Stop hook's continuation (H8.1d) has the same live lock.
	n.planEntry = nil
	if t.body.plan() || person || goalTurn || t.body.hookTurn != nil {
		n.planner = &nativeChatPlanner{}
		planner = n.planner
	}
	if person {
		n.planEntry = &nativeChatPlanEntry{deps: deps, sessionID: rec.ID}
		entered = n.planEntry.enter
	}
	owner := t.deps.deviceID
	projectID := 0
	if t.body.ChatProjectID != nil {
		projectID = *t.body.ChatProjectID
	}
	var failover harness.AccountFailover
	if !t.body.compact() {
		// The accounts this turn may move to: those of the rule the turn's
		// account was chosen by (the same brand, endpoint and model), that
		// account first, then the chat's order.
		n.failover = newNativeFailover(t.deps, n.rule.withFirst(n.account.ID), n.account.ID, t.body.turnEffort(), rec.ID)
		failover = n.failover.next
	}
	// The agent's external MCP servers (H3.6h): a slot only when it has one,
	// so every other agent's tool list and gate are what they were. Not on a
	// compaction: opening servers is a side effect a summary does not need.
	n.external = nil
	if !t.body.compact() && local.Agents != nil && local.Skills != nil {
		if agent, ok := nativeConnectionAgent(&local, t.body); ok && mcpbridge.HasServers(agent, local.Skills) {
			// Deferred behind ToolSearch and CallTool or not (H2.9d):
			// Install decides from the tool set and the gateway's mode.
			n.external = &engine.ExternalTools{ToolSearch: deps.ToolSearch}
		}
	}
	if hook := t.deps.sessions.beforeNativeBuild; hook != nil {
		hook()
	}
	if n.goalPin == nil {
		// The goal this turn's usage belongs to (H7.1b fix 1): read once, as
		// the turn starts.
		n.goalPin = newChatTurnGoalPin(deps, rec.ID, t.body)
	}
	if n.notices == nil {
		n.notices = &turnOutlet{}
	}
	built, err := local.Build(engine.Request{
		ApprovalMode: t.body.ApprovalMode, CheckpointOwner: &owner,
		SessionID: rec.ID, MainChat: true, TurnID: n.turnID, AgentID: t.body.nativeAgentID(), AccountID: n.account.ID,
		// The id the dashboard stores this chat under: recall leaves it out.
		ChatCLISessionID: rec.ProviderID,
		WorkDir:          rec.WorkDir, ReadOnlyRoots: n.reads.roots,
		Model: t.body.Model, Effort: t.body.turnEffort(), PreApproved: t.deps.sessions.grants(rec, nil),
		ChatProjectID: projectID, ProjectName: t.body.ProjectName,
		ProjectInstructions: t.body.ProjectInstructions, ProjectSourceIndex: t.body.ProjectSourceIndex,
		Questioner: n.questioner, AccountFailover: failover, PlanApprover: planner,
		PlanOff: planner != nil && !t.body.plan(), PlanEntered: entered,
		// The goal tools (H7.1a) on every turn of this chat, the same
		// definitions goal or not; the card only where a person reads.
		Goals: n.goalPin.host(chatGoalHost(deps, rec.ID, person)),
		// CronList, CronCreate and CronDelete (H7.2a, H7.2b) on every turn of
		// this chat, a person reading it or not; with -cron-tools only. Their
		// notices reach this turn alone, through its outlet.
		Automations: chatAutomationHost(deps, rec.ID, t.body.ConversationID, person, n.notices),
		// The card in front of one Bash command outside the cage (H5.2e): only
		// where a person reads the turn.
		UnsandboxCard: person,
		// ScheduleWakeup (H7.2c) the same way, with -chat-wakeup only.
		Wakeup: chatWakeupHost(deps, rec, t.body, t.deps.deviceID, person, n.notices),
		// RequestPluginInstall (H8.2-4) the same way, with -plugin-request only.
		PluginRequest: n.pluginHost(deps, rec.ID, person),
		// NotifyUser (H7.3a) on every turn of this chat, a person reading it
		// or not (a goal turn is where it is for); nil with -notify-user=false.
		// Its notices reach this turn alone, through its outlet (run).
		Findings: true,
		Notices:  chatNoticeHost(deps, rec.ID, n.notices),
		// The line of a hook that could not run (H8.1b), the same way.
		HookNotice: hookNotice(n.notices),
		// SendFileToUser (H7.3c-1) beside it, through the same outlet; the
		// card only where a person reads. Nil with -send-file=false.
		Files: chatFileHost(deps, t.deps.attachments, rec.ID, t.body.ConversationID, n.notices, person),
		// Artifact (H7.3d-1) the same way. Nil with -artifact=false.
		Artifacts: chatArtifactHost(deps, t.deps.attachments, rec.ID, t.body.ConversationID, n.notices, person),
		// The Task tools (H2.9f) instead of TodoWrite on every turn of this
		// chat, compactions included (their summary carries the open tasks),
		// when the gateway runs with -task-tools; nil otherwise.
		Tasks: chatTaskHost(deps, rec.ID),
		// Every turn of this chat has EnterPlanMode and ExitPlanMode, refusing
		// where they cannot work, so the plan switch does not change the tool
		// list (H5.1d, H5.1f, N4).
		PlanSwitch:    true,
		ExternalTools: n.external,
	})
	if err != nil {
		return nativeBuildError{err: err}
	}
	// The account as Build read it, against the rule it was chosen by
	// (H3.2c): one disabled, moved to another endpoint or given another
	// model since the choice is refused before anything is written.
	if built.Account.EndpointDigest() != rec.Endpoint || !n.rule.serves(built, n.account.ID) {
		return errNativeChatAccountChanged
	}
	warnNativeChatSkills(local, built)
	n.built = built
	return nil
}

// abandon ends a native turn that never started: the session is released,
// and a new chat's record, alias and scratch folder are taken back, so a
// refused first message leaves no chat the client never heard of.
func (n *nativeChatTurn) abandon() {
	t := n.turn
	t.close()
	// The read views this turn handed out (H3.6e) stay: another chat's turn
	// may share them (nativeReadSetup).
	if !n.resumed {
		t.deps.sessions.discardNative(t.session)
	}
}

// notRun is a turn set up by nativeTurn that the registry never started
// (shutting down). A new chat is taken back whole, as when it cannot be built
// (abandon), with the empty conversation made for it: the client never got its
// id. A resumed chat keeps everything: its conversation is unchanged, so its
// mark comes off. If that fails it stays marked, the safe side.
func (n *nativeChatTurn) notRun() {
	if !n.resumed {
		if err := n.turn.deps.sessions.removeNativeConversation(n.turn.session); err != nil {
			log.Printf("chat: başlamayan native sohbetin boş konuşması silinemedi: %v", redact.Text(err.Error()))
		}
		n.abandon()
		return
	}
	if n.turn.body.compact() {
		// A compaction put no mark on the chat (nativeTurn).
		return
	}
	// The record goes back to the read attachments it had (H3.6e); the views
	// stay (nativeReadSetup).
	if err := n.turn.deps.sessions.unmarkNativeTurn(n.turn.session, n.priorReads); err != nil {
		log.Printf("chat: başlamayan native turun işareti kaldırılamadı: %v", redact.Text(err.Error()))
	}
}

// servingAccount is the account that served the turn last (H3.2c).
func (n *nativeChatTurn) servingAccount() string {
	if n.failover != nil {
		return n.failover.account()
	}
	return n.account.ID
}

func (n *nativeChatTurn) close() {
	if n.started {
		n.started = false
		n.turn.deps.harness.finishSession(n.turn.session.ID)
	}
}

// errNativeChatHistoryNotSaved is what the client is told when a turn's
// conversation could not be saved: the chat cannot go on from a history that
// is not what the model did (errNativeChatUnsaved on the next turn).
const errNativeChatHistoryNotSaved = "Sohbet geçmişi kaydedilemedi; bu sohbet sürdürülemez. Yeni bir sohbet açın."

// errNativeChatRecordNotUpdated: the conversation was saved but the chat's
// record still says the turn may be missing from it (clearNativeTurn), so
// the chat is not resumed either.
const errNativeChatRecordNotUpdated = "Sohbet kaydı güncellenemedi; bu sohbet sürdürülemez. Yeni bir sohbet açın."

// run is the native turn: what RouteStream is for a CLI turn. emit is
// handleChatStream's event sink, which stamps the session id and keeps the
// journal and the registry. ctx carries the turn budget. input is the turn's
// side of the input endpoint (H3.6c): the loop takes its messages at its
// boundaries, and it is closed as soon as the loop returns, before the save.
func (n *nativeChatTurn) run(ctx context.Context, turnID string, input *chatTurnInput, emit func(router.StreamEvent)) error {
	if n.turn.body.compact() {
		// A compaction takes no messages (newChatTurnInput refuses them).
		input.closeNative()
		return n.compact(ctx, turnID, emit)
	}
	t := n.turn
	deps := t.deps.harness
	rec := t.session
	built := n.built
	sink := func(ev router.StreamEvent) {
		if ev.Type == "error" {
			ev.Message = redact.Text(ev.Message)
		}
		emit(ev)
	}
	turnCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// The card, the decision and a withdrawal when the turn ends with the
	// card open, as on a CLI chat.
	n.asker.ctx, n.asker.sink = turnCtx, sink
	n.questioner.bound = chatQuestioner(turnCtx, deps.Broker, rec.ID, sink)
	if n.pluginAsker != nil {
		n.pluginAsker.bound = chatPluginAsker(turnCtx, deps, rec.ID, t.body.AgentID, sink)
	}
	if n.planner != nil {
		n.planner.bound, n.planner.gate = chatPlanApprover(turnCtx, deps, rec.ID, sink), built.Gate
	}
	if n.planEntry != nil {
		n.planEntry.sink = sink
	}
	// The person turning plan mode on while this turn runs closes its lock
	// too (H5.1f fix 2), and one who did so after the turn read the chat's
	// mark closes it here; nothing opens it but an approved plan.
	if built.PlanLock != nil {
		defer deps.plans.attach(rec.ID, built.PlanLock)()
	}
	// A goal change while this turn runs - its own goal tools' or the
	// person's (H7.1a) - reaches its stream and journal.
	defer deps.goals.attach(rec.ID, sink)()
	// The turn's NotifyUser publishes here (H7.3a fix round 1): closed before
	// run returns, after a notice on its way in is in.
	defer n.notices.open(sink)()
	detach := deps.Broker.AttachTurn(rec.ID, approval.TurnFrom(turnCtx), func(r approval.Request) { sink(approvalEvent(r)) },
		func(r approval.Request) { sink(approvalWithdrawnEvent(r)) })
	defer detach()
	if hook := t.deps.sessions.beforeNativeRun; hook != nil {
		hook(turnID)
	}
	// A turn stopped (or failed) before its first event ends like one
	// stopped during its first request: the session event, the conversation
	// saved with the prompt and its note, the mark off, one error event. The
	// loop does not run, so nothing reaches the provider.
	var early error
	// The turn runs from here: its attachments are part of the chat (its
	// conversation keeps their text and image references however the turn
	// ends) and are kept past
	// the cleanup of unsent files, as the bridge's OnStart keeps them. A turn
	// that cannot mark them does not reach the provider.
	if err := t.markAttachmentsSent(); err != nil {
		log.Printf("chat: native turun ekleri gönderildi olarak işaretlenemedi: %v", redact.Text(err.Error()))
		early = errNativeAttachmentsNotMarked
	}
	// A turn the gateway sent on its own carries no picker: it never writes
	// the chat's choice.
	if !t.body.gatewayTurn() {
		if err := syncSessionApprovalMode(turnCtx, deps, rec.ID, t.body.ApprovalMode); err != nil && !withdrawalTookEffect(err) && early == nil {
			early = err
		}
	}
	if cause := turnCtx.Err(); cause != nil {
		early = cause
	}
	// The live approval mode (POST /v1/chat/approval-mode) reaches this gate.
	// A gateway turn's gate is set to the narrower of its kept mode and the
	// chat's choice, read again under the chat's mode lock, before it is
	// attached (chat_mode_sync.go); one that cannot be does not run.
	if t.body.gatewayTurn() {
		detachGate, err := t.body.resumeMode.attach(turnCtx, deps, rec.ID, built.Gate)
		if err != nil {
			if early == nil {
				early = err
			}
		} else {
			defer detachGate()
		}
	} else {
		defer deps.Broker.AttachChatGate(rec.ID, built.Gate)()
	}
	defer func() { t.deps.sessions.grants(rec, built.Gate.SessionGrants()) }()

	// The chat exists from here on: the client opens its row with this id.
	session := router.StreamEvent{Type: "session", CLISessionID: rec.ProviderID}
	if t.body.Fork != nil {
		// A branch the turn could not open runs on the rebuilt context in the
		// prompt, as on a CLI turn that could not branch (H3.2b).
		session.ForkMode = router.ForkModeRebuilt
		if n.fork != nil {
			session.ForkMode = router.ForkModeSession
		}
	}
	sink(session)
	if goal := t.body.goalTurn; goal != nil {
		// A goal turn (H7.1b) opens with its one-line notice, in place of
		// the user message it has none of; the approval audit says the
		// gateway sent it, for the goal (reason goal:continue).
		sink(router.StreamEvent{Type: "notice", Message: goal.notice})
		built.Gate.Note(rec.ID, chatGoalTurnAuditTool, goal.audit, chatGoalTurnAuditReason)
	} else if hook := t.body.hookTurn; hook != nil {
		sink(router.StreamEvent{Type: "notice", Message: hook.notice})
	}

	// The agent's external MCP servers (H3.6h), opened now that the turn runs
	// and can be stopped, before the loop's first request; closed when the
	// turn ends, however it ends.
	if early == nil && n.external != nil {
		external, err := n.openExternal(turnCtx, sink)
		defer external.Close()
		if err != nil {
			// Only a stop ends the preparation with an error: the turn ends as
			// one stopped before its first request, with the context's own
			// error (the client shows it as stopped).
			early = err
			if cause := turnCtx.Err(); cause != nil {
				early = cause
			}
		}
	}

	// Held back until the conversation is saved: done, since once the client
	// has it the next turn may already ask for what this one wrote; and the
	// loop's own error event, so a failed save is said in the same one.
	// partial is the text of the response in flight, which the loop drops
	// when it never completes.
	var (
		mu      sync.Mutex
		done    *router.StreamEvent
		loopErr *router.StreamEvent
		partial strings.Builder
		result  harness.RunResult
		runErr  = early
	)
	if early == nil {
		result, runErr = built.Loop.Run(turnCtx, harness.RunRequest{
			SessionID: rec.ID, AgentID: built.Agent.ID, AccountID: built.Account.ID, Brand: built.Account.Brand,
			WorkDir: built.WorkDir, Prompt: n.prompt, PromptMedia: n.media, Messages: n.messages, TurnID: turnID,
			PendingInput: input.pendingInput(), Receipt: t.body.receiptLink(),
		}, func(ev router.StreamEvent) {
			mu.Lock()
			switch ev.Type {
			case "done":
				ev.CLISessionID = rec.ProviderID
				ev.Account = n.servingAccount()
				// The point a later chat can branch at (H3.2b): this turn,
				// whose messages carry its id and whose last one its TurnEnd.
				// Only a completed Run emits done; the turn limit's
				// synthesized done below carries none.
				ev.ForkAnchor = turnID
				done = &ev
				mu.Unlock()
				return
			case "error":
				if ev.ErrorClass != "" && n.failover != nil {
					// No account left (H3.2c): when one is expected back,
					// and, for a rate or quota limit, the usage limit
					// contract (L1).
					ev.RetryAt, ev.RetrySource = n.failover.exhausted()
					nativeUsageLimit(&ev, built.Account.Brand)
				}
				if loopErr == nil {
					loopErr = &ev
				}
				mu.Unlock()
				return
			case "text":
				partial.WriteString(ev.Delta)
			case "tool_result", "provider_retry", "compact", "user_message":
				// A response completed or was thrown away, or a message
				// joined the turn after a completed one: what streamed before
				// is not the response in flight.
				partial.Reset()
			}
			mu.Unlock()
			sink(ev)
		})
	}
	// The loop takes no more messages: from here one is refused, and those
	// it never took are listed on the turn's last event, which comes only
	// after the save below.
	if hook := t.deps.sessions.nativeRunReturned; hook != nil {
		hook(turnID)
	}
	input.closeNative()
	if hook := t.deps.sessions.nativeInputClosed; hook != nil {
		hook(turnID)
	}
	mu.Lock()
	held, partialText := loopErr, partial.String()
	mu.Unlock()

	messages := result.Messages
	if messages == nil {
		// Every Run return carries the conversation; this only keeps the
		// prompt if one ever does not.
		messages = append(append([]harness.Message(nil), n.messages...), harness.Message{Role: harness.RoleUser, Content: n.prompt, Media: n.media, TurnID: turnID})
	}
	stopped := runErr != nil && held == nil && errors.Is(runErr, context.Canceled) &&
		!errors.Is(turnbudget.Error(ctx), turnbudget.ErrTimeout)
	if runErr != nil {
		note := harness.InterruptedByErrorNote
		if stopped {
			note = harness.InterruptedByUserNote
		}
		messages = harness.CloseInterruptedTurn(messages, turnID, partialText, note)
	}

	// The mark nativeTurn wrote comes off only once the conversation is
	// saved; if either write fails it stays, and the chat is not resumed.
	message := errNativeChatHistoryNotSaved
	saveErr := t.deps.sessions.saveNativeConversation(rec, messages)
	if saveErr == nil {
		// A turn that succeeded leaves the chat on the account that served
		// it last (H3.2c), written with the mark's removal; one that failed
		// or was stopped leaves the record's account as it was.
		account := ""
		if runErr == nil {
			account = n.servingAccount()
		}
		if err := t.deps.sessions.clearNativeTurn(rec, account); err != nil {
			saveErr = fmt.Errorf("chat: native sohbet kaydının işareti kaldırılamadı: %w", err)
			message = errNativeChatRecordNotUpdated
		}
	}
	if saveErr != nil {
		log.Printf("chat: native sohbet konuşması kaydedilemedi: %v", redact.Text(saveErr.Error()))
		// One error event says both: what ended the turn, if anything did
		// besides the stop, and that the chat cannot go on.
		switch {
		case held != nil:
			message = redact.Text(held.Message) + " - " + message
		case runErr != nil && !stopped:
			message = redact.Text(runErr.Error()) + " - " + message
		}
		// The turn's last event, marked so as a CLI turn's last error is
		// (router.StreamEvent.Terminal): the mobile client ends the turn on it.
		sink(router.StreamEvent{Type: "error", Terminal: true, Message: message})
		return nativeTurnError{err: errors.Join(runErr, fmt.Errorf("chat: native sohbet kaydedilemedi: %w", saveErr)), reported: true}
	}
	if held != nil {
		// Terminal when it ends the turn; the turn limit's error is followed
		// by done below and is not.
		held.Terminal = runErr != nil
		sink(*held)
	}
	if runErr != nil {
		// A stop reads as on a CLI chat: handleChatStream says it with the
		// context's own error, which the client shows as stopped.
		return nativeTurnError{err: runErr, reported: held != nil}
	}
	if done == nil {
		// The turn limit: the loop reported it as an error event and ends
		// without a done; the chat's stream ends with one, like any finished
		// turn.
		n.turnLimit = true
		done = &router.StreamEvent{
			Type: "done", CLISessionID: rec.ProviderID, Account: n.servingAccount(),
			InputTokens: result.InputTokens, OutputTokens: result.OutputTokens,
			CacheReadInputTokens: result.CacheReadInputTokens, CacheCreationInputTokens: result.CacheCreationInputTokens,
			CostUSD: result.CostUSD,
		}
	}
	sink(*done)
	return nil
}

// errNativeCompactNotSaved: the compacted conversation could not be saved.
// The save is atomic, so the chat goes on from the conversation it had.
const errNativeCompactNotSaved = "Sıkıştırılan konuşma kaydedilemedi; sohbet önceki haliyle sürüyor."

// compact is a compaction turn of a native chat (action "compact", H3.6c):
// the loop's manual compaction (harness.Loop.Compact) of the saved
// conversation, with the bridge's events: session, compacting, compact and
// done, or a terminal error. No user message reaches the model or the
// journal; the chat carries no mark (nativeTurn). The conversation is
// replaced only by a compacted one that was saved: the compact event is held
// until then, and a stop that comes after the summary does not interrupt the
// save. A conversation that could not be made smaller stays as it was, and
// the client is told why.
func (n *nativeChatTurn) compact(ctx context.Context, turnID string, emit func(router.StreamEvent)) error {
	t := n.turn
	rec := t.session
	built := n.built
	sink := func(ev router.StreamEvent) {
		if ev.Type == "error" {
			ev.Message = redact.Text(ev.Message)
		}
		emit(ev)
	}
	if hook := t.deps.sessions.beforeNativeRun; hook != nil {
		hook(turnID)
	}
	sink(router.StreamEvent{Type: "session", CLISessionID: rec.ProviderID})
	if err := ctx.Err(); err != nil {
		// Stopped before it began: handleChatStream says it, as for a turn.
		return nativeTurnError{err: err}
	}
	var held *router.StreamEvent
	res, err := built.Loop.Compact(ctx, harness.CompactRequest{
		SessionID: rec.ID, AgentID: built.Agent.ID, AccountID: built.Account.ID, Brand: built.Account.Brand,
		Messages: n.messages,
	}, func(ev router.StreamEvent) {
		if ev.Type == "compact" {
			held = &ev
			return
		}
		sink(ev)
	})
	if err != nil {
		// Only the context ends Compact with an error, and nothing changed.
		return nativeTurnError{err: err}
	}
	if !res.Compacted {
		// The Note says why ("sıkıştırılamadı: özet alınamadı (...)",
		// "sıkıştırılmadı: özet konuşmadan kısa değil", ...); a provider's
		// error in it is masked by sink.
		message := "Sohbet sıkıştırılamadı"
		if note := strings.TrimSpace(res.Note); note != "" {
			r, size := utf8.DecodeRuneInString(note)
			message = string(unicode.ToUpper(r)) + note[size:]
		}
		sink(router.StreamEvent{Type: "error", Terminal: true, Message: message})
		return nativeTurnError{err: errors.New(message), reported: true}
	}
	if err := t.deps.sessions.saveNativeConversation(rec, res.Messages); err != nil {
		log.Printf("chat: sıkıştırılan native sohbet konuşması kaydedilemedi: %v", redact.Text(err.Error()))
		sink(router.StreamEvent{Type: "error", Terminal: true, Message: errNativeCompactNotSaved})
		return nativeTurnError{err: fmt.Errorf("chat: sıkıştırılan konuşma kaydedilemedi: %w", err), reported: true}
	}
	if n.account.ID != rec.AccountID {
		// Compacted on another account (H3.2c): once saved, the chat goes on
		// with it. The compacted conversation stands either way.
		if err := t.deps.sessions.setNativeAccount(rec, n.account.ID); err != nil {
			log.Printf("chat: native sohbet kaydına yeni hesap yazılamadı: %v", redact.Text(err.Error()))
		}
	}
	if held == nil {
		held = &router.StreamEvent{Type: "compact", CompactTrigger: harness.CompactTriggerManual}
	}
	sink(*held)
	// No context fields: no request has measured the compacted conversation
	// yet (PostTokens is never estimated); the next turn's done has them.
	sink(router.StreamEvent{
		Type: "done", CLISessionID: rec.ProviderID,
		InputTokens: res.InputTokens, OutputTokens: res.OutputTokens,
		CacheReadInputTokens: res.CacheReadInputTokens, CacheCreationInputTokens: res.CacheCreationInputTokens,
		CostUSD: res.CostUSD,
	})
	return nil
}

// nativeConnectionAgent is whose connections the chat uses: its bot's, or with
// no bot those given to such chats (engine.BotlessAgent).
func nativeConnectionAgent(deps *engine.Deps, body chatStreamRequest) (agents.Agent, bool) {
	if body.AgentID == "" {
		return deps.BotlessAgent(body.nativeAgentID())
	}
	return deps.Agents.Resolve(body.AgentID)
}

// openExternal opens the agent's external MCP servers for this turn and
// installs their tools in the session's slot (H3.6h). A server that cannot be
// opened, and a tool the native list cannot take, are left out and said in
// one notice line; the turn goes on. Only a stop (ctx) ends it, with nothing
// left open. The returned Native is closed by the caller (nil-safe).
func (n *nativeChatTurn) openExternal(ctx context.Context, sink func(router.StreamEvent)) (*mcpbridge.Native, error) {
	deps := n.turn.deps.harness.Engine
	built := n.built
	// The chat's recorded ToolSearch decision (chat_toolsearch.go): the shape
	// of its tool list is decided once, not by each turn's tool set.
	sessionID := n.turn.session.ID
	n.external.Prior, n.external.NoRecord = chatToolSearchPrior(ctx, n.turn.deps.harness, sessionID)
	if strings.TrimSpace(deps.MediationAuditPath) == "" {
		// No audit trail, no external call (mcpapproval.AuditedCall would
		// refuse each one): said once, the turn runs without them.
		_, _ = n.external.Install(nil, nil)
		sink(router.StreamEvent{Type: "notice", Message: nativeExternalNoAudit})
		return nil, nil
	}
	agent := built.Agent
	if botless, ok := nativeConnectionAgent(deps, n.turn.body); ok && n.turn.body.AgentID == "" {
		agent = botless
	}
	native, err := mcpbridge.PrepareNative(ctx, mcpbridge.NativeRequest{
		Agent: agent, Skills: deps.Skills, Workdir: built.WorkDir, SessionID: n.turn.session.ID,
		Recorder: mcpapproval.NewFileRecorder(deps.MediationAuditPath),
		Reserved: func(name string) bool { _, taken := built.Registry.Get(name); return taken },
		Spill:    n.external.Spill,
		// Not in plan mode: an external tool's reads cannot be told apart there.
		Resources: deps.MCPResources && !n.turn.body.plan(),
	})
	if err != nil {
		return nil, err
	}
	skipped, err := n.external.Install(native.Classifier(), native.Tools())
	if err != nil {
		native.Close()
		return nil, err
	}
	native.LeftOut(skipped)
	if deferred, fresh := n.external.Decision(); fresh {
		recordChatToolSearch(ctx, n.turn.deps.harness, sessionID, deferred)
	}
	if text := mcpbridge.WarningText(native.Warnings()); text != "" {
		sink(router.StreamEvent{Type: "notice", Message: text})
	}
	return native, nil
}

// nativeExternalNoAudit is the notice of a gateway with no external MCP
// audit path: no external call could be forwarded.
const nativeExternalNoAudit = "Bağlayıcı uyarısı - dış bağlayıcılar kullanılamıyor: denetim kaydı yapılandırılmamış"

// warnNativeChatSkills logs the agent's assigned skills the native loop does
// not use (GitHub sources without content): the turn runs without them.
// External MCP servers are used (H3.6h, openExternal) and not counted here.
func warnNativeChatSkills(deps engine.Deps, built engine.Built) {
	if deps.Skills == nil {
		return
	}
	skipped := 0
	for _, id := range built.Agent.SkillIDs {
		skill, ok := deps.Skills.Resolve(id)
		if !ok || (skill.Active != nil && !*skill.Active) || skill.Type == "mcp" || (skill.Type == "prompt" && strings.TrimSpace(skill.Content) != "") {
			continue
		}
		skipped++
	}
	if skipped > 0 {
		log.Printf("chat: %s ajanına atanmış %d skill native sohbette kullanılmıyor (içeriği olmayan GitHub kaynağı)", built.Agent.ID, skipped)
	}
}
