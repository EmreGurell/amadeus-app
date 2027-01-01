package httpapi

import (
	"amadeus/internal/turnregistry"
	"context"
	"fmt"
	"log"
	"net/http"
	"sync"
	"sync/atomic"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/agyacp"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/memory"
	"amadeus/internal/router"
)

const ollamaImageArgsUnsupportedReason = "Ollama CLI seçenekleri görsel ekli HTTP sohbetinde kullanılamıyor"

type chatStreamDeps struct {
	turns *turnregistry.Registry
	// inputs are the running turns that may take messages (N41); nil
	// leaves every turn without (the input endpoint answers 404).
	inputs           *chatTurnInputs
	harness          *HarnessDeps
	sessions         *ChatStreamSessions
	agents           *agents.Table
	resolveSkill     func(string) (chatSkill, bool)
	attachments      *AttachmentStore
	ollamaHTTPClient *http.Client
	roots            []string
	rooms            *RoomsDeps
	// journal is the shadow transcript writer; nil (the default) disables it.
	journal *ChatJournal
	// planDir is where the CLI of an account keeps its plan files
	// (<config dir>/plans); nil leaves plan mode unable to write one.
	planDir func(accounts.Account) string
	// deviceID is the paired device making this request (deviceIDHeader), empty
	// for the owner. A device may attach only files it uploaded itself.
	deviceID string
	// requestCtx is the request's own context while the turn is set up
	// (nil: none). The work done before the turn registers, preparing a
	// native turn's images, ends with it; the turn itself does not (the
	// registry owns its execution).
	requestCtx context.Context
	// cooldowns is the account cooldown record a native main chat's account
	// choice reads and its failover writes (H3.2c, the Router's); nil keeps
	// none.
	cooldowns accountCooldowns
	// turnStarted and turnFinished are told of every main chat turn the
	// registry runs (chatTurnStarter.launch): once it has started, and once it
	// has ended with what it produced. Both nil today; VPS-1b's automatic
	// resume hooks in here. They run on the turn's own path and must not block.
	turnStarted  func(chatTurnStartedInfo)
	turnFinished func(chatTurnOutcome)
	// wakeupEnd (H7.2c) is given a finished wakeup turn and its event sink
	// before its journal ends.
	wakeupEnd func(chatTurnOutcome, func(router.StreamEvent))
	// goalLoop is told of every main chat turn's end before its stream
	// closes (H7.1b, chat_goal.go): it counts a native turn toward the chat's
	// goal and carries the goal on. Nil when the gateway has no session store.
	goalLoop *chatGoalLoop
	// stopHooks runs the user's Stop hooks at a main chat turn's end (H8.1d,
	// chat_stop_hook.go). Nil without a harness.
	stopHooks *chatStopHooks
}

type chatTurn struct {
	deps             chatStreamDeps
	body             chatStreamRequest
	brand            string
	session          *chatSession
	attemptedAccount string
	attachments      []Attachment
	cancel           context.CancelFunc
	// abort cancels the turn on an internal error of the gateway's own, with
	// the error as the cancellation's cause (H7.1d-2 fix 1): the turn's end
	// is then that failure, never the person's stop. Set by launch; nil
	// (a turn built outside it) falls back to cancel.
	abort func(error)
	// forkParent is the chat a branch request (body.Fork) names, once it is
	// known this turn may branch its CLI session (resolveFork); nil runs the
	// turn on the rebuilt context, as before H2.8c. forkPrompt is the user's
	// own message with the same turn prefix the rebuilt prompt gets.
	forkParent *chatMetadata
	forkPrompt string
	// native, when set, runs the turn on the native loop (chat_native_turn.go)
	// instead of RouteStream.
	native *nativeChatTurn
	// heldSession is the session id a bridge turn took from the harness's
	// single flight (HarnessDeps.startSession) when it acquired its chat, so
	// no other path runs on it meanwhile; close gives it back. A native turn
	// holds it through nativeChatTurn.started instead.
	heldSession string
	// memoryBlock is the memory block pinned to the chat's CLI session
	// (applyMemory, H4.1e), sent at the end of the identity text.
	memoryBlock string
	// memoryPolicy is the bridge agent's memory policy, read once at the
	// turn's start (engine.Deps.ResolveMemoryPolicy, H4.1e fix1): the pin,
	// and the Memory tool and gate of every candidate's bridge, use this one.
	// Nil: not read here (no session, a native turn); BuildBridge reads it.
	memoryPolicy *engine.Request
	// memoryPending is the update this turn made of the record's pin
	// (applyMemory), committed to the record once the prompt reached the CLI
	// (deliverMemory); nil: the turn changes nothing there. A new pin is not
	// pending: it is saved before the prompt goes out.
	memoryPending *pendingMemoryPin
	// goalPin is the goal a bridge turn's usage is counted toward (H7.1d-1,
	// chatTurnGoalPin): read once, when the turn's first candidate is
	// prepared (chatBridgeEngineRequest); nil until then. A native turn keeps
	// its own (nativeChatTurn.goalPin).
	goalPin *chatTurnGoalPin
	// notices is the outlet the bridge candidate being prepared publishes its
	// NotifyUser through (H7.3a fix round 1): one per candidate
	// (chatBridgeEngineRequest), open from prepareSession until the
	// candidate's cleanup.
	notices *turnOutlet
	// planByArgs: a candidate of this bridge turn ran in plan mode because
	// its agent's arguments asked for it (claudeArgsWantPlan, H7.1d-2).
	planByArgs bool
	// goalNoted: a goal turn's audit line was written (once a turn, at its
	// first candidate's bridge, H7.1d-2).
	goalNoted bool
	// connectorWarning is the last line this turn said about connectors it
	// runs without.
	connectorWarning string
}

// goalNoticeFirst is the event path of a bridge turn with no user message, a
// goal turn (H7.1d-2) or a Stop hook's continuation (openingNotice): its
// notice ("Hedef turu n/m", in place of the user message it has none of)
// goes out once, right after the CLI's session event or before the turn's
// first other event, as the native goal turn's follows its session event. It
// never goes through the router: a notice is no answer, so failover stays as
// it was. Any other turn: onEvent as it is.
func (t *chatTurn) goalNoticeFirst(body chatStreamRequest, onEvent func(router.StreamEvent)) func(router.StreamEvent) {
	line := body.openingNotice()
	if line == "" || t.native != nil {
		return onEvent
	}
	var once sync.Once
	notice := func() {
		once.Do(func() { onEvent(router.StreamEvent{Type: "notice", Message: line}) })
	}
	return func(ev router.StreamEvent) {
		if ev.Type != "session" {
			notice()
		}
		onEvent(ev)
		if ev.Type == "session" {
			notice()
		}
	}
}

// pendingMemoryPin is a turn's update of the record's pin before its prompt
// reached the CLI: base is the record's pin at the turn's start and rev its
// MemoryRev then, next what the turn sends; commit runs once, and only while
// the record still holds the pin of rev.
type pendingMemoryPin struct {
	base, next memory.CLIPin
	rev        uint64
	commit     sync.Once
}

// One-turn prompt text is available to every target. Source-only GitHub
// skills need an assigned Claude/Codex CLI agent to materialize them.
func (d chatStreamDeps) validateChatSkillTarget(body chatStreamRequest) error {
	for _, id := range body.SkillIDs {
		if d.resolveSkill == nil {
			continue
		}
		skill, ok := d.resolveSkill(id)
		if !ok {
			continue
		} // resolution supplies the existing not-found error
		if skill.Active != nil && !*skill.Active {
			return fmt.Errorf("skill kullanılamıyor: %s", skill.Name)
		}
		if hasChatSkillContent(skill) || skill.Source == "" {
			continue
		}
		if skill.Source != "github" || body.AgentID == "" || d.agents == nil {
			return fmt.Errorf("skill bu hedefte kullanılamıyor: %s", skill.Name)
		}
		agent, ok := d.agents.Resolve(body.AgentID)
		if !ok || (agent.Brand != "claude" && agent.Brand != "codex") || agent.Engine == agents.EngineNative {
			return fmt.Errorf("skill bu hedefte kullanılamıyor: %s", skill.Name)
		}
		assigned := false
		for _, assignedID := range agent.SkillIDs {
			if assignedID == id {
				assigned = true
				break
			}
		}
		if !assigned {
			return fmt.Errorf("skill bu ajana atanmamış: %s", skill.Name)
		}
	}
	return nil
}

func (d chatStreamDeps) turn(body chatStreamRequest, cancel context.CancelFunc) (*chatTurn, error) {
	brand := body.Brand
	if body.AgentID != "" && d.agents != nil {
		if a, ok := d.agents.Resolve(body.AgentID); ok {
			brand = a.Brand
		}
	}
	body.Brand = brand
	if accounts.LocalServerBrand(brand) && !body.compact() && !chatForkIDPattern.MatchString(body.CLISessionID) {
		// Not an id of a chat kept here: before H3.6o a chat with a local
		// model had none, and its clients made one up for their own rows
		// ("local-ollama-..."). As then, the message starts afresh, and the
		// chat is kept from here on.
		body.CLISessionID = ""
	}
	if body.Fork != nil && !chatForkIDPattern.MatchString(body.Fork.Anchor) && !d.nativeChatTarget(body) {
		// A native chat's anchor (H3.2b) names nothing a CLI can branch at: on
		// every other target the request is dropped, as usable dropped it
		// before native anchors existed.
		body.Fork = nil
	}
	// Plan mode is Claude's bridge's and, since H3.6g, the native main chat's
	// (nativeChatTurn.plan); a compaction ignores it.
	if body.PlanMode && brand != "claude" && !d.nativeChatTarget(body) {
		return nil, errPlanModeBrand
	}
	// An agent's chat takes an effort only on the native loop (H3.6d); a
	// bridge agent (claude/codex, whatever its engine) is refused as before.
	if body.Effort != "" && body.AgentID != "" && !d.nativeChatTarget(body) {
		return nil, errEffortAgent
	}
	// A native chat compacts on its own loop (H3.6c, nativeChatTurn.compact).
	if body.compact() && !compactChatBrand(brand) && !d.nativeChatTarget(body) {
		return nil, errCompactBrand
	}
	turn := &chatTurn{deps: d, body: body, brand: brand, cancel: cancel}
	if d.nativeChatTarget(body) {
		return d.nativeTurn(turn)
	}
	if len(body.Attachments) > maxChatAttachments {
		return nil, attachmentInputError{message: fmt.Sprintf("en fazla %d dosya eklenebilir", maxChatAttachments)}
	}
	if len(body.Attachments) > 0 {
		if d.attachments == nil {
			return nil, attachmentInputError{message: "attachment storage is not configured"}
		}
		var err error
		if d.deviceID != "" {
			turn.attachments, err = d.attachments.ResolveFor(body.Attachments, d.deviceID)
		} else {
			turn.attachments, err = d.attachments.Resolve(body.Attachments)
		}
		if err != nil {
			return nil, attachmentInputError{message: err.Error()}
		}
	}
	if !validChatBrand(brand) {
		turn.applyTurnContext()
		return turn, nil
	}
	if d.sessions == nil || d.harness == nil || d.harness.Engine == nil || d.harness.Broker == nil {
		return nil, fmt.Errorf("chat: %s approval bridge and session storage must be configured", brand)
	}
	turn.forkParent = d.sessions.forkParent(body)
	if turn.forkParent != nil && body.WorkDir == "" && d.sessions.isScratchWorkdir(turn.forkParent.WorkDir) {
		// A chat without a folder runs in a scratch folder of its own, and the
		// CLI keeps a session under the folder it ran in: a branch of such a
		// chat has to run in the same one to find it.
		body.WorkDir = turn.forkParent.WorkDir
		turn.body.WorkDir = body.WorkDir
	}
	var err error
	turn.session, err = d.sessions.acquire(body, d.roots)
	if err != nil {
		return turn, err
	}
	// The single flight a native chat turn, /v1/harness/stream and the queued
	// turns take: while this turn runs, no other run may use the chat's
	// session id - its approvals would land on this chat's card stream and in
	// its listing (PUSH-1 fix 1).
	if !d.harness.startSession(turn.session.ID) {
		d.sessions.release(turn.session)
		turn.session = nil
		return turn, errNativeChatBusy
	}
	turn.heldSession = turn.session.ID
	// The chat's own plan mark (H5.1f): a Claude chat the person put in plan
	// mode through the preset starts its turn in plan mode whatever the client
	// sent. Codex has no plan mode (errPlanModeBrand): its mark is not read.
	if brand == "claude" && !body.compact() && !turn.body.PlanMode {
		ctx := d.requestCtx
		if ctx == nil {
			ctx = context.Background()
		}
		turn.body.PlanMode = chatPlanModeOn(ctx, d.harness, turn.session.ID)
	}
	if body.CLISessionID != "" {
		// A stale id is redirected to the session its chat is bound to now
		// (acquire, H3.2d fix 3): that one is resumed, never the id sent.
		turn.body.CLISessionID = turn.session.ProviderID
	}
	if turn.forkParent != nil && turn.session.WorkDir != turn.forkParent.WorkDir {
		turn.forkParent = nil
	}
	turn.applyTurnContext()
	return turn, nil
}

// applyTurnContext swaps in the session's pinned source index and builds the
// user message the model receives. Runs once, before the turn starts and
// while acquire has the session to itself. A stateless turn (no session) has
// no CLI conversation to keep a prefix for and keeps the live index.
func (t *chatTurn) applyTurnContext() {
	sourcesChanged := false
	if t.session != nil && t.body.ChatProjectID != nil {
		pinned := t.session.ProjectSourceIndex
		sourcesChanged = pinned != t.body.ProjectSourceIndex
		t.body.ProjectSourceIndex = pinned
	}
	memoryNote := t.applyMemory()
	// A compaction turn sends its own fixed instruction and no user message:
	// nothing is added to it.
	if t.body.compact() {
		return
	}
	t.body.Prompt = chatModelPrompt(t.body.Prompt, t.body.DisplayPrompt, sourcesChanged, memoryNote, t.body.SkillInstructions)
	if t.forkParent != nil {
		t.forkPrompt = chatModelPrompt(t.body.Fork.Prompt, t.body.Fork.Prompt, sourcesChanged, memoryNote, t.body.SkillInstructions)
	}
}

// bridgeAgentID is the agent id the chat's bridge session runs as: the
// chat's agent, or the brand's reserved id (no agent layer, no agent record).
func (t *chatTurn) bridgeAgentID() string {
	if t.body.AgentID != "" {
		return t.body.AgentID
	}
	return "brand:" + t.brand
}

// applyMemory pins the memory block to the chat's CLI session, or keeps the
// pinned one, and returns the update this turn's user message carries
// (H4.1e). The block and the update are the native loop's
// (memory.AdvanceCLIPin). The agent's memory policy is read here, once for
// the turn (memoryPolicy), and every candidate's bridge is built with it: the
// block and the Memory tool and gate name the same layers even when the agent
// changes meanwhile (H4.1e fix1). The pin is kept on the chat's record, like
// the source index.
//
// It is taken again from the disk when there is none: a new CLI session (a
// chat with no session id, a first turn or a fork, is a new record), a record
// from before H4.1e, after a compaction the gateway saw (sessionEventHandler);
// and when the view changed (project, agent, isolation). Otherwise the turn
// sends the pinned bytes. A compaction turn carries no user message: it gets
// the pin and no update. A disk that cannot be read pins an empty block
// (memory.AdvanceCLIPin): the chat keeps running, and the layers come as an
// update once the disk reads again.
//
// A new pin is saved to the record here, before the prompt goes out
// (pinMemory, H4.1e fix2): whatever happens to the turn once the CLI has the
// block (a process that dies, a CLI that reports only an error, a gateway
// that stops), the CLI session's next turn sends the same bytes. A turn that
// ends before the CLI got it costs nothing: the next one sends the bytes the
// CLI never saw. When the save fails, no block the record does not hold is
// sent: the record keeps its pin, and that pin's block goes only when it is
// this view's (another turn pinned it meanwhile); otherwise this turn has no
// block and no pin, and the next one tries again.
//
// An update is not written here: it is pending until the prompt reached the
// CLI (deliverMemory). A turn that ends before (no account, a bridge that
// could not be prepared, a CLI that did not start, a cancel) leaves the
// record as it was, and the next turn computes the same update again.
//
// A stateless turn (no session) has no CLI session to pin to and no block. A
// native main chat's turn (t.native) runs this function's caller too, but its
// loop pins the block on its conversation (H4.1a): nothing is done here.
func (t *chatTurn) applyMemory() string {
	if t.session == nil || t.native != nil || t.deps.harness == nil || t.deps.harness.Engine == nil {
		return ""
	}
	eng := t.deps.harness.Engine
	projectID := 0
	if t.body.ChatProjectID != nil {
		projectID = *t.body.ChatProjectID
	}
	policy := eng.ResolveMemoryPolicy(engine.Request{AgentID: t.bridgeAgentID(), ChatProjectID: projectID})
	t.memoryPolicy = &policy
	if eng.Memory == nil {
		return ""
	}
	view := eng.MemoryView(policy)
	for attempt := 0; attempt < 2; attempt++ {
		base, rev := t.deps.sessions.memoryState(t.session)
		next, note, err := eng.Memory.AdvanceCLIPin(base, view, !t.body.compact())
		if err != nil {
			log.Printf("chat: %s: memory block not read: %v", t.session.ID, err)
		}
		if next.View == base.View {
			next, note = t.recallMemory(eng.Memory, view, next, note)
			if !memory.EqualCLIPin(next, base) {
				t.memoryPending = &pendingMemoryPin{base: base, next: next, rev: rev}
			}
			t.memoryBlock = next.Block
			return note
		}
		if attempt > 0 {
			break
		}
		// A new pin carries no update (note is empty): the block is the
		// disk as it is now.
		if rev, err := t.deps.sessions.pinMemory(t.session, rev, next); err == nil {
			t.memoryBlock = next.Block
			recalled, note := t.recallMemory(eng.Memory, view, next, "")
			if note != "" {
				t.memoryPending = &pendingMemoryPin{base: next, next: recalled, rev: rev}
			}
			return note
		} else {
			log.Printf("chat: %s: memory pin not saved, the turn goes without a block: %v", t.session.ID, err)
		}
		// The record holds what it held before: look at it once more, its
		// block is this turn's only if it is this view's.
	}
	return ""
}

// recallMemory is pin and note with the long-term lines that go with what the
// person wrote (H4.3a). They wait for the prompt's delivery like an update
// does. A turn the gateway sent on its own, or one that only carries a room's
// news, brings none.
func (t *chatTurn) recallMemory(store *memory.Store, view memory.View, pin memory.CLIPin, note string) (memory.CLIPin, string) {
	if !t.body.personMessage() || t.body.RoomUpdate {
		return pin, note
	}
	message := t.body.DisplayPrompt
	if message == "" {
		message = t.body.Prompt
	}
	next, recalled, err := store.RecallCLIPin(pin, view, message)
	if err != nil {
		log.Printf("chat: %s: long-term memory not read: %v", t.session.ID, err)
	}
	if recalled == "" {
		return pin, note
	}
	if note != "" {
		recalled = note + "\n\n" + recalled
	}
	return next, recalled
}

// deliverMemory commits the turn's pending memory pin to the chat's record:
// the turn's prompt reached the CLI. Called at the first CLI event that is
// not an error (sessionEventHandler) and at the chat's own Memory write
// (a tool call proves the CLI has the prompt), whichever comes first; once
// per turn, a later failover candidate sends the same bytes. From then on an
// update the turn carried is in the CLI session's history and is not sent
// again, even when the turn is cut short. Committed only while the record
// still holds the pin the turn read (its MemoryRev, H4.1e fix2): an old
// turn's late call (an MCP handler still running after the turn closed) does
// nothing to a newer turn's pin.
func (t *chatTurn) deliverMemory(rec *chatSession) {
	p := t.memoryPending
	if p == nil {
		return
	}
	p.commit.Do(func() {
		t.deps.sessions.commitMemory(rec, p.rev, func(current memory.CLIPin) memory.CLIPin {
			return memory.CommitCLIPin(current, p.base, p.next)
		})
	})
}

// streamFork is the branch this candidate runs on, or nil: only an account of
// the parent chat's brand that is the parent's own, in the parent's folder
// (the CLI keeps sessions per account config - Codex's CODEX_HOME is per
// account too - and Claude per folder; a chat without a folder shares its
// parent's scratch folder), on a turn that resumes nothing. The branch's
// message carries only this message's attachments (body.Fork.Attachments, a
// subset of the turn's resolved ones), in the same form the brand's chat turn
// sends them: text files inside the message, the rest as stream attachments
// (Claude) or images the executor passes as -i flags (Codex).
func (t *chatTurn) streamFork(c router.StreamCandidate) (*router.StreamFork, error) {
	parent := t.forkParent
	if parent == nil || t.session == nil || t.body.CLISessionID != "" || c.Account.Brand != parent.Brand ||
		c.Account.ID != parent.AccountID || t.session.WorkDir != parent.WorkDir {
		return nil, nil
	}
	own := make(map[string]bool, len(t.body.Fork.Attachments))
	for _, id := range t.body.Fork.Attachments {
		own[id] = true
	}
	var attachments []Attachment
	for _, attachment := range t.attachments {
		if own[attachment.ID] {
			attachments = append(attachments, attachment)
		}
	}
	fork := &router.StreamFork{ParentCLISessionID: parent.ProviderID, Anchor: t.body.Fork.Anchor, Prompt: t.forkPrompt}
	if len(attachments) == 0 {
		return fork, nil
	}
	var err error
	if fork.Prompt, _, err = appendBridgeTextAttachments(fork.Prompt, attachments); err != nil {
		return nil, err
	}
	for _, attachment := range attachments {
		if c.Account.Brand == "codex" && attachment.Kind != attachmentImage {
			// Text is in the prompt now; a Codex chat turn takes nothing
			// else (codexBridgeAttachmentInput refuses a PDF before this).
			continue
		}
		fork.Attachments = append(fork.Attachments, router.StreamAttachment{
			Name: attachment.Name, Kind: string(attachment.Kind), Path: attachment.Path, MIME: attachment.MIME,
		})
	}
	return fork, nil
}

func (t *chatTurn) prepare(ctx context.Context, c router.StreamCandidate) (router.PreparedStream, error) {
	out := router.PreparedStream{
		Args: c.Args, WorkDir: c.WorkDir, Prompt: t.body.Prompt,
		WatchCodexImageGen: t.session != nil && t.brand == "codex" && c.Account.Brand == "codex" && !t.body.compact(),
		Compact:            t.body.compact(),
	}
	if t.session != nil && c.SourceBrand != t.brand {
		return out, fmt.Errorf("chat: %s conversation cannot fall back to %s", t.brand, c.SourceBrand)
	}
	if t.session != nil && c.Account.Brand != t.brand {
		return out, fmt.Errorf("chat: %s conversation cannot fall back to %s", t.brand, c.Account.Brand)
	}
	attachmentInput, err := t.attachmentInput(ctx, c.Account)
	if err != nil {
		return out, err
	}
	if len(attachmentInput.ollamaFiles) > 0 && len(c.Args) > 0 {
		return out, attachmentInputError{message: ollamaImageArgsUnsupportedReason}
	}
	out.Prompt = attachmentInput.prompt
	out.Attachments = attachmentInput.ollamaFiles
	if c.Account.Brand == "claude" || c.Account.Brand == agyacp.Brand {
		out.Attachments = attachmentInput.streamAttachments
	}
	if t.session == nil {
		return t.prepareStateless(c, attachmentInput, out)
	}
	return t.prepareSession(ctx, c, attachmentInput, out)
}

func (t *chatTurn) prepareStateless(c router.StreamCandidate, input chatAttachmentInput, out router.PreparedStream) (router.PreparedStream, error) {
	out.Args = append(append([]string(nil), c.Args...), input.args...)
	out.OnStart = t.markAttachmentsSent
	return out, nil
}

func (t *chatTurn) prepareSession(ctx context.Context, c router.StreamCandidate, input chatAttachmentInput, out router.PreparedStream) (router.PreparedStream, error) {
	rec := t.session
	// The leave to rebind is this candidate's own, set again on every one
	// (H3.2d): a new chat whose earlier attempt hit a usage limit before any
	// content gets it, so the retry's session, on this account or (after a
	// wait) the same one again, replaces the limited attempt's once it is
	// named (bind). Until then the chat stays bound to that one, so its id
	// finds this running chat, and a retry that names no session leaves the
	// chat resumable there. Any other candidate, one after a failure that was
	// not a limit too, has it taken away: another account is refused as
	// before.
	limited := ""
	chain := false
	if c.Retry != nil && c.Retry.RateLimited && t.body.CLISessionID == "" {
		limited, chain = c.Retry.AccountID, c.Retry.AllRateLimited
	}
	t.deps.sessions.markRebind(rec, limited, chain)
	if !t.deps.sessions.accountAllowed(rec, c.Account.ID) {
		return out, errChatConflict
	}
	if t.body.CLISessionID != "" && t.attemptedAccount != "" && t.attemptedAccount != c.Account.ID {
		// The CLI session lives in its account's config: another account
		// cannot resume it. The same one can, after a wait (H3.2d).
		return out, fmt.Errorf("chat: failed %s resume cannot retry on another account", t.brand)
	}
	t.attemptedAccount = c.Account.ID
	args, err := t.sessionArgs(c.Args, input.args)
	if err != nil {
		return out, err
	}
	if hook := testHookChatBridgePrepare.Load(); hook != nil {
		if err := (*hook)(t); err != nil {
			return out, err
		}
	}
	bridgeAgentID := t.bridgeAgentID()
	projectID := 0
	if t.body.ChatProjectID != nil {
		projectID = *t.body.ChatProjectID
	}
	bridgeRequest := t.chatBridgeEngineRequest(rec, bridgeAgentID, c.Account.ID, input.readOnlyRoots,
		t.deps.sessions.grants(rec, nil), projectID)
	// A connector that could not be opened: the native chat's line
	// (openExternal), not repeated by a failover's next candidate.
	bridgeRequest.ConnectorWarning = func(line string) {
		if line != t.connectorWarning {
			t.connectorWarning = line
			c.OnEvent(router.StreamEvent{Type: "notice", Message: line})
		}
	}
	// Plan mode is read-only on Amadeus's side too: the bridge refuses every
	// tool that is not read-only until the plan is approved (mcpserver.PlanLock),
	// whatever the CLI does with its own mode.
	plan := t.planMode(c.Args)
	if plan {
		bridgeRequest.PlanMode = true
		args = withoutMCPConfig(args)
		t.planByArgs = t.planByArgs || claudeArgsWantPlan(c.Args)
	}
	planDir := ""
	if plan && t.deps.planDir != nil {
		planDir = t.deps.planDir(c.Account)
	}
	var planText *planTextTracker
	if plan {
		planText = newPlanTextTracker()
	}
	// Every turn the gateway sent on its own (the usage-limit resume, a goal
	// turn: gatewayTurn) is set up as one (H7.1d-1, inventory §4): it never
	// writes the chat's mode, and its gate is set and attached through its
	// kept mode, read again under the chat's lock.
	bridgeArgs, gate, cleanup, err := prepareChatBridgeFor(ctx, t.deps.harness, bridgeRequest, t.brand, t.body.Fast, plan, planDir, planText, c.OnEvent,
		t.body.gatewayTurn(), t.body.resumeMode)
	if err != nil {
		return out, err
	}
	// The candidate's NotifyUser outlet (H7.3a fix round 1): open on its sink
	// now, closed first in its cleanup, which waits for a notice on its way in.
	closeNotices := t.notices.open(c.OnEvent)
	bridgeCleanup := cleanup
	cleanup = func() { closeNotices(); bridgeCleanup() }
	if goal := t.body.goalTurn; goal != nil && !t.goalNoted {
		// A goal turn (H7.1d-2): the approval audit says the gateway sent
		// it, for the goal (the native turn's Gate.Note), once a turn.
		t.goalNoted = true
		gate.Note(rec.ID, chatGoalTurnAuditTool, goal.audit, chatGoalTurnAuditReason)
	}
	if out.Fork, err = t.streamFork(c); err != nil {
		cleanup()
		return out, err
	}
	out.Args = appendChatBridgeArgs(args, bridgeArgs)
	out.SkillCatalog = t.deps.harness.Engine.BridgeSkillCatalog(bridgeRequest)
	out.WorkDir = rec.WorkDir
	out.OnStart = t.markAttachmentsSent
	out.Cleanup = func() { cleanup(); t.deps.sessions.grants(rec, gate.SessionGrants()) }
	handle := t.sessionEventHandler(rec, c)
	out.OnEvent = func(e router.StreamEvent) {
		planText.observe(e)
		// Withdraw first, publish second: once the client has the result, no
		// approval of that call may still win (H2.9b-0).
		withdrawAbandonedApproval(t.deps.harness.Broker, bridgeRequest.SessionID, e)
		beforeBridgeEventPublished(e)
		// A NotifyUser call's arguments, as the CLI reports them, are masked
		// before they are published or journaled (H7.3a fix round 1).
		handle(maskBridgeNoticeUse(e))
	}
	return out, nil
}

// testHookChatBridgePrepare, when set (tests only), runs in prepareSession
// before the turn's bridge is built: after the turn's start (applyMemory) and
// before BuildBridge. An error fails the candidate there, as a bridge that
// could not be prepared does. Atomic: a turn runs on the registry's goroutine.
var testHookChatBridgePrepare atomic.Pointer[func(*chatTurn) error]

// planMode: the chat's own switch, or an agent configured with
// --permission-mode plan. Claude only.
func (t *chatTurn) planMode(args []string) bool {
	return t.brand == "claude" && (t.body.PlanMode || claudeArgsWantPlan(args))
}

func (t *chatTurn) chatBridgeEngineRequest(rec *chatSession, agentID, accountID string,
	readOnlyRoots, preApproved []string, chatProjectID int) engine.Request {
	// The turn's checkpoint record belongs to the device running it (H2.5b).
	owner := t.deps.deviceID
	req := engine.Request{
		ApprovalMode: t.body.ApprovalMode, CheckpointOwner: &owner,
		SessionID: rec.ID, MainChat: true, AgentID: agentID, AccountID: accountID, WorkDir: rec.WorkDir,
		// The id the dashboard stores this chat under (empty until the CLI
		// names its session): recall leaves that chat out (H4.1d).
		ChatCLISessionID: rec.ProviderID,
		ReadOnlyRoots:    readOnlyRoots, PreApproved: preApproved,
		ChatProjectID: chatProjectID, ProjectName: t.body.ProjectName,
		ProjectInstructions: t.body.ProjectInstructions, ProjectSourceIndex: t.body.ProjectSourceIndex,
		// The chat's own Memory write is known to its pin (H4.1e): the MCP
		// server this request builds serves this chat's CLI alone, so every
		// write through it is this chat's. The CLI wrote, so it has the
		// prompt: the turn's update is committed first (while the record
		// still holds the turn's pin), then the write is applied to the pin
		// the record holds now, within its view (H4.1e fix2).
		MemoryWritten: func(ch memory.Change) {
			t.deliverMemory(rec)
			t.deps.sessions.updateMemory(rec, func(p memory.CLIPin) memory.CLIPin { return p.OwnWrite(ch) })
		},
	}
	if t.memoryPolicy != nil {
		// The policy the turn's pin was made for (applyMemory): BuildBridge
		// applies it and does not read the agent's record again.
		req.MemoryPolicy = t.memoryPolicy.MemoryPolicy
	}
	// The goal tools (H7.1d-1) on every bridge turn of the main chat, the
	// same definitions goal or not (a compaction's too, so the CLI's tool
	// list never moves); the card only where a person reads the turn. The
	// turn's goal is pinned once, at its first candidate, as a native turn's
	// is when it is built (H7.1b fix 1): a failover's candidate keeps it.
	// Only this request sets Goals on a bridge: the queue, a room's
	// participants, the raw /v1/mcp endpoint and amadeus chat leave it nil.
	if t.goalPin == nil {
		t.goalPin = newChatTurnGoalPin(t.deps.harness, rec.ID, t.body)
	}
	person := !t.body.compact() && !t.body.gatewayTurn()
	req.Goals = t.goalPin.host(chatGoalHost(t.deps.harness, rec.ID, person))
	// NotifyUser (H7.3a) beside them, on every bridge turn of the main chat
	// (Claude and Codex): its notice reaches this turn's stream alone, through
	// the candidate's outlet (prepareSession opens it on the candidate's
	// sink, its cleanup closes it).
	t.notices = &turnOutlet{}
	// CronList, CronCreate and CronDelete (H7.2a, H7.2b) on every bridge turn
	// too, a person reading it or not, with -cron-tools only; their notices
	// go through the same outlet.
	req.Automations = chatAutomationHost(t.deps.harness, rec.ID, t.body.ConversationID, person, t.notices)
	// The card in front of one Bash command outside the cage (H5.2e), only
	// where a person reads the turn.
	req.UnsandboxCard = person
	// ScheduleWakeup (H7.2c) on every bridge turn of the main chat as well,
	// with -chat-wakeup only; the first wakeup of a chain shows a card where
	// a person reads the turn.
	req.Wakeup = chatWakeupHost(t.deps.harness, rec, t.body, t.deps.deviceID, person, t.notices)
	// RequestPluginInstall (H8.2-4) on every Claude bridge turn of the main
	// chat, with -plugin-request only; never Codex (it drops a long MCP call
	// by itself, as for AskUserQuestion). The card only where a person reads.
	if t.brand == "claude" {
		req.PluginRequest = chatPluginRequestHost(t.deps.harness, rec.ID, person)
	}
	// ReportFindings (H8.6): the list is the call itself, nothing to host.
	req.Findings = true
	req.Notices = chatNoticeHost(t.deps.harness, rec.ID, t.notices)
	// The line of a hook that could not run (H8.1b), the same way.
	req.HookNotice = hookNotice(t.notices)
	// SendFileToUser (H7.3c-1) the same way; its card, like the goal's, only
	// where a person reads the turn.
	req.Files = chatFileHost(t.deps.harness, t.deps.attachments, rec.ID, t.body.ConversationID, t.notices, person)
	// Artifact (H7.3d-1) likewise.
	req.Artifacts = chatArtifactHost(t.deps.harness, t.deps.attachments, rec.ID, t.body.ConversationID, t.notices, person)
	return req
}

func (t *chatTurn) sessionArgs(candidateArgs, attachmentArgs []string) ([]string, error) {
	args := candidateArgs
	switch t.brand {
	case "claude":
		normalized, err := normalizeChatCLIArgs(candidateArgs)
		if err != nil {
			return nil, err
		}
		args = normalized
	case "codex":
		normalized, err := router.NormalizeCodexCLIArgs(candidateArgs)
		if err != nil {
			return nil, err
		}
		args = normalized
	}
	return append(args, attachmentArgs...), nil
}

func (t *chatTurn) sessionEventHandler(rec *chatSession, c router.StreamCandidate) func(router.StreamEvent) {
	var mu sync.Mutex
	failed := false
	return func(e router.StreamEvent) {
		mu.Lock()
		defer mu.Unlock()
		// Every event here comes from the CLI's own output (the executor
		// parses it; the gateway's notices go to the sink directly): one that
		// is not an error says the process ran with the turn's prompt - the
		// Claude CLI reads it from stdin before it says anything, Codex has it
		// in argv. The turn's memory pin is committed now, before a compaction
		// below clears it (H4.1e fix1 F2).
		if e.Type != "error" {
			t.deliverMemory(rec)
		}
		if failed {
			return
		}
		// The CLI compacted its conversation (auto or a compaction turn): what
		// it read through the bridge may be gone from its context, so the
		// session's read record is dropped and Edit/Write ask for a fresh
		// Read (H2.7a, N22). rec.ID is the bridge's session id.
		if e.Type == "compact" && t.deps.harness != nil {
			t.deps.harness.Engine.ForgetSessionFiles(rec.ID)
		}
		// The prefix was rewritten by the compaction anyway: the next turn
		// pins the memory block again from the disk, and the updates the
		// summary may have dropped are in it (H4.1e; the native loop repins at
		// its compaction too).
		if e.Type == "compact" {
			t.deps.sessions.clearMemory(rec)
		}
		if e.Type == "session" && t.body.Fork != nil && e.ForkMode == "" {
			// A branch was asked for and not tried (another account or
			// folder, or the parent is not one this turn may branch).
			e.ForkMode = router.ForkModeRebuilt
		}
		if e.Type == "done" || (e.Type == "session" && e.CLISessionID != "") {
			if err := t.deps.sessions.bind(rec, e.CLISessionID, c.Account.ID); err != nil {
				failed = true
				// The turn's one terminal error is said by launch when the run
				// has returned (with the messages the CLI never started on).
				t.abortOn(err)
				if t.abort == nil {
					// A turn not started by launch has no such end: said here.
					c.OnEvent(router.StreamEvent{Type: "error", Message: err.Error()})
				}
				return
			}
		}
		c.OnEvent(e)
	}
}

// abortOn ends the turn on an internal error (abort), not as a stop.
func (t *chatTurn) abortOn(err error) {
	if t.abort != nil {
		t.abort(err)
		return
	}
	t.cancel()
}

func appendChatBridgeArgs(providerArgs, bridgeArgs []string) []string {
	args := make([]string, 0, len(providerArgs)+len(bridgeArgs))
	args = append(args, providerArgs...)
	return append(args, bridgeArgs...)
}

func (t *chatTurn) request() router.StreamRequest {
	req := router.StreamRequest{
		Brand: t.brand, AgentID: t.body.AgentID, AccountID: t.body.AccountID,
		ChatProjectID: t.body.ChatProjectID,
		MemoryBlock:   t.memoryBlock,
		SessionID:     t.body.SessionID, Prompt: t.body.Prompt, Model: t.body.Model, Effort: t.body.Effort,
		Fast: t.body.Fast, ApprovalBridge: t.session != nil && t.brand == "codex",
		WorkDir: t.body.WorkDir, CLISessionID: t.body.CLISessionID,
		PrepareCandidate: t.prepare, WaitForAccount: t.body.WaitForAccount,
		// A chat with a session record rebinds it on a retry (prepareSession).
		ChatFailover: t.session != nil,
		ReceiptLink:  t.body.receiptLink(),
	}
	if t.session != nil {
		req.WorkDir = t.session.WorkDir
		if t.session.AccountID != "" {
			req.AccountID = t.session.AccountID
		}
	}
	// OA-02 phase 8: a canary-mediated agent's assigned MCP skills must not
	// ALSO reach the CLI through their old direct --mcp-config source -
	// having both present is exactly the bypass OA-02 exists to close.
	// mediatedSkillIDs is pure (no dial) and safe to call even when this
	// turn later turns out not to use the harness engine at all (e.g. a
	// non-claude fallback candidate) - resolveBrandAndArgs only consults it
	// for a claude-brand agent's own skillArgs.
	if t.deps.harness != nil && t.deps.harness.Engine != nil {
		req.SkipMCPSkillIDs = mediatedSkillIDs(t.deps.harness.Engine, t.body.AgentID, t.brand)
	}
	return req
}
func (t *chatTurn) close() {
	if t.native != nil {
		t.native.close()
	}
	// The single flight goes first: a next turn that finds the chat released
	// finds its session id free too.
	if t.heldSession != "" {
		t.deps.harness.finishSession(t.heldSession)
		t.heldSession = ""
	}
	if t.session != nil {
		t.deps.sessions.release(t.session)
	}
}
