package httpapi

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"amadeus/internal/agents"
	"amadeus/internal/callerenv"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/modelcaps"
	"amadeus/internal/harness/room"
	"amadeus/internal/router"
	"amadeus/internal/systemresources"
	"amadeus/internal/turnbudget"
	"amadeus/internal/turnregistry"
)

// chatTurnSource says who asked for a chat turn.
type chatTurnSource int

const (
	// chatTurnFromClient: a client's POST /v1/chat/stream.
	chatTurnFromClient chatTurnSource = iota
	// chatTurnFromGateway: the gateway itself, with no client attached (the
	// automatic resume after a usage limit, VPS-1b).
	chatTurnFromGateway
	// chatTurnFromGoal: the gateway's goal loop carrying a chat's approved
	// goal on (H7.1b, chatGoalLoop), with no client attached.
	chatTurnFromGoal
	// chatTurnFromHook: a turn a Stop hook asked for (H8.1d, chatStopHooks),
	// with no client attached.
	chatTurnFromHook
)

// chatTurnCaller is everything about the caller a turn's setup reads: on the
// HTTP path all of it comes from the request (deviceOwner), on the gateway's
// own path from what was stored when the turn was planned.
type chatTurnCaller struct {
	// deviceID is the paired device the turn runs for, empty for the owner
	// (chatStreamDeps.deviceID).
	deviceID string
	source   chatTurnSource
}

// chatTurnStartError is a chat turn that could not be started, carrying what
// the HTTP handler answers with: status set means the handler writes it with
// err's text as it is (writeError); zero status means the status comes from
// the error itself (writeChatStreamError, which may also add a Retry-After).
type chatTurnStartError struct {
	status int
	err    error
}

func (e *chatTurnStartError) Error() string { return e.err.Error() }
func (e *chatTurnStartError) Unwrap() error { return e.err }

// httpStatus is the status the HTTP handler answers this failure with.
func (e *chatTurnStartError) httpStatus() int {
	if e.status != 0 {
		return e.status
	}
	status, _ := chatStreamErrorStatus(e.err)
	return status
}

func (e *chatTurnStartError) write(w http.ResponseWriter) {
	if e.status != 0 {
		writeError(w, e.status, e.err.Error())
		return
	}
	writeChatStreamError(w, e.err)
}

func chatTurnBadRequest(message string) *chatTurnStartError {
	return &chatTurnStartError{status: http.StatusBadRequest, err: errors.New(message)}
}

// startedChatTurn is a turn the registry runs, and its first subscription:
// reserved before the turn's first event (turnregistry.Turn.InitialSubscription),
// so the caller reads it from the start. The caller must Close it.
type startedChatTurn struct {
	turn *turnregistry.Turn
	sub  *turnregistry.Subscription
}

// chatTurnStarter sets up and starts main chat turns without an HTTP request:
// the core of POST /v1/chat/stream (handleChatStream wraps it) and the one way
// the gateway starts a chat turn of its own (startDetached). Built once per
// handler (NewHandler); deps are copied for every turn.
type chatTurnStarter struct {
	router *router.Router
	deps   chatStreamDeps
}

// start runs prepare and launch: a turn from a body as it was decoded.
func (s *chatTurnStarter) start(ctx context.Context, body chatStreamRequest, caller chatTurnCaller) (startedChatTurn, *chatTurnStartError) {
	if failure := s.prepare(ctx, &body); failure != nil {
		return startedChatTurn{}, failure
	}
	return s.launch(ctx, body, caller)
}

// startDetached starts a turn nobody is reading yet and lets go of its first
// subscription without marking anything received: a client that connects
// later (GET /v1/chat/turns/{id}/events) replays it from the first event, and
// a generated image nobody took is released when the turn is retired, as for
// a client that went away (turnregistry's undelivered images). ctx bounds only
// the setup (the project instructions' read, a native turn's attachments); the
// turn runs on its own.
func (s *chatTurnStarter) startDetached(ctx context.Context, body chatStreamRequest, caller chatTurnCaller) (string, *chatTurnStartError) {
	started, failure := s.start(ctx, body, caller)
	if failure != nil {
		return "", failure
	}
	started.sub.Close()
	return started.turn.ID(), nil
}

// prepare checks a decoded body and fills in what the gateway resolves itself
// (skills, the display prompt, the folder, the project's instructions). ctx is
// the caller's: it bounds the project instructions' read.
func (s *chatTurnStarter) prepare(ctx context.Context, body *chatStreamRequest) *chatTurnStartError {
	deps := s.deps
	if strings.HasPrefix(body.CLISessionID, "routine-result:") {
		return chatTurnBadRequest("routine result is not a resumable session")
	}
	if !agents.ValidApprovalMode(body.ApprovalMode) {
		return chatTurnBadRequest("Geçersiz onay modu")
	}
	if body.AgentID != "" && body.AccountID != "" {
		return chatTurnBadRequest("account_id cannot be used with agent_id")
	}
	if body.Fast {
		if body.AgentID != "" {
			return chatTurnBadRequest("fast cannot be used with agent_id")
		}
		if body.Brand != "claude" && body.Brand != "codex" {
			return chatTurnBadRequest("bu marka fast modunu desteklemiyor")
		}
	}
	switch body.Action {
	case "":
	case chatActionCompact:
		if body.CLISessionID == "" {
			return chatTurnBadRequest("Sıkıştırmak için önce sohbette bir tur olmalı")
		}
		// Nothing the user typed or attached reaches a compaction turn: the
		// executor sends its own fixed instruction.
		body.Prompt, body.DisplayPrompt, body.SkillIDs, body.Attachments = "", "", nil, nil
		body.RoomDeliveredSeq = 0
	default:
		return chatTurnBadRequest("Geçersiz eylem")
	}
	if body.Prompt == "" && !body.compact() {
		return chatTurnBadRequest("prompt is required")
	}
	if !body.Fork.usable(*body) {
		body.Fork = nil
	}
	uniqueSkillIDs, skillInstructions, err := resolveChatSkillInstructions(body.SkillIDs, deps.resolveSkill)
	if err != nil {
		return chatTurnBadRequest(err.Error())
	}
	body.SkillIDs = uniqueSkillIDs
	if err := deps.validateChatSkillTarget(*body); err != nil {
		return chatTurnBadRequest(err.Error())
	}
	body.SkillInstructions = skillInstructions
	if body.DisplayPrompt == "" {
		body.DisplayPrompt = body.Prompt
	}
	if body.ChatProjectID != nil && *body.ChatProjectID <= 0 {
		return chatTurnBadRequest("chat_project_id must be a positive integer")
	}
	if body.Effort != "" && body.AgentID != "" {
		// Only a native target takes an agent's effort (H3.6d). The agent's
		// brand is resolved later (chatStreamDeps.turn, which refuses every
		// other agent as before) and its model's levels once the agent is
		// (nativeTurn). Here only its shape, so nothing unchecked goes on.
		if !modelcaps.EffortName(body.Effort) {
			return chatTurnBadRequest("Geçersiz efor değeri")
		}
	} else if body.Effort != "" {
		if !validChatBrand(body.Brand) {
			return chatTurnBadRequest("bu marka efor seçimini desteklemiyor")
		}
		if !validChatEffort(body.Brand, body.Effort) {
			return chatTurnBadRequest("effort must be a supported reasoning level for this brand")
		}
	}
	body.WorkDir = expandHome(body.WorkDir)
	if body.WorkDir != "" {
		info, err := os.Stat(body.WorkDir)
		if err != nil || !info.IsDir() {
			return chatTurnBadRequest("workdir does not exist or is not a directory: " + body.WorkDir)
		}
	}
	if body.ChatProjectID != nil {
		project, err := s.router.LoadProjectInstructions(ctx, *body.ChatProjectID)
		if err != nil {
			return &chatTurnStartError{err: err}
		}
		body.ProjectName = project.Name
		body.ProjectInstructions = project.Instructions
		body.ProjectSourceIndex = project.SourceIndex
	}
	return nil
}

// launch sets the turn up (chatStreamDeps.turn: the chat's record, its
// account, a native turn's loop) and hands it to the registry, which runs it
// to its end whatever happens to the caller: ctx is the caller's and is used
// only while the turn is set up (and, with its cancellation removed, for the
// values it carries to the room delivery record). body must have been through
// prepare.
func (s *chatTurnStarter) launch(setupCtx context.Context, body chatStreamRequest, caller chatTurnCaller) (startedChatTurn, *chatTurnStartError) {
	r := s.router
	deps := s.deps
	deps.deviceID = caller.deviceID
	deps.requestCtx = setupCtx
	// The turn's cancellation carries its cause (H7.1d-2 fix 1): none for the
	// person's stop and the registry's shutdown (cancel), an internal error's
	// for the gateway's own (turn.abort), which ends the turn as a failure.
	ctx, cancelCause := context.WithCancelCause(context.Background())
	cancel := func() { cancelCause(nil) }
	turn, err := deps.turn(body, cancel)
	if err != nil {
		cancel()
		if caller.source == chatTurnFromClient && body.personMessage() && !body.RoomUpdate {
			deps.stopHooks.messageRefused(body)
		}
		return startedChatTurn{}, &chatTurnStartError{err: err}
	}
	turn.abort = newChatTurnAbort(cancelCause)
	turnCtx := ctx
	registry := deps.turns
	if registry == nil {
		registry = turnregistry.New()
	}
	// turn.body's id: a stale one is the session its chat is on now (acquire).
	info := turnregistry.Info{SessionID: body.SessionID, CLISessionID: turn.body.CLISessionID, Brand: turn.brand}
	// The listing is open to paired devices: only an id shaped like a conversation id is kept.
	if journalIDPattern.MatchString(body.ConversationID) {
		info.ConversationID = body.ConversationID
	}
	// The gateway's own resume turn (VPS-2a): its opening message is in no
	// event, so the listing says what it was. Only autoResumed, never a field
	// a client's body can set.
	if body.autoResumed || body.wakeup != nil {
		info.AutoResume = chatResumeInputKind
		if body.wakeup != nil {
			info.AutoResume = chatWakeupInputKind
			if body.wakeup.subagent {
				info.AutoResume = subagentWakeInputKind
			}
		}
		if journalIDPattern.MatchString(body.ClientMessageID) {
			info.ClientMessageID = body.ClientMessageID
		}
	}
	if turn.session != nil {
		info.SessionID = turn.session.ID
	}
	if turn.native != nil {
		// Its loop is already built under this id (nativeChatTurn.turnID).
		info.TurnID = turn.native.turnID
	}
	input := newChatTurnInput(turn)
	ownerReady := make(chan systemresources.Owner, 1)
	// turnDone is the registry's end of the turn (closed once its runner has
	// returned and the chat is let go): set before ownerReady releases the
	// runner, which reads it only after.
	var turnDone <-chan struct{}
	// A goal turn's last check (H7.1b fix 1): its goal is still the one its
	// turn was reserved for, active and within its limits, checked under the
	// goal loop's admission lock, held until the registry has taken the turn,
	// so a pause, clear or cut of the person's comes either before (nothing
	// starts) or after (the turn runs, as any running goal turn does).
	var admitted func()
	if g := body.goalTurn; g != nil && g.admit != nil {
		release, err := g.admit()
		if err != nil {
			cancel()
			if turn.native != nil {
				turn.native.notRun()
			}
			turn.close()
			return startedChatTurn{}, &chatTurnStartError{err: err}
		}
		admitted = release
	}
	// A hook's continuation is dropped when the chat took another turn since
	// it was asked for (H8.1d).
	if k := body.hookTurn; k != nil && k.admit != nil {
		if err := k.admit(); err != nil {
			cancel()
			if turn.native != nil {
				turn.native.notRun()
			}
			turn.close()
			return startedChatTurn{}, &chatTurnStartError{err: err}
		}
	}
	// Stop hooks (H8.1d): only with one defined is the turn's done held.
	// Codex's bridge and compactions run none.
	var gate *stopHookGate
	if turn.session != nil && !turn.body.compact() && (turn.native != nil || turn.brand == "claude") {
		gate = deps.stopHooks.gate()
	}
	// Set, like turnDone, before ownerReady releases the runner.
	var turnGen uint64
	owned, err := registry.Start(info, cancel, func(emit func(router.StreamEvent)) error {
		// A gateway turn's kept approval mode lives as long as the turn: the
		// run exists only once the registry took the turn, which is the
		// hand-off (below), so this release covers the runner's every way
		// out, a panic included.
		defer body.resumeMode.release()
		owner := <-ownerReady
		// The turn's stop hook window closes with the turn, unless its
		// continuation takes it over.
		scheduled := false
		defer func() {
			if !scheduled {
				deps.stopHooks.release(owner.TurnID)
			}
		}()
		ctx := callerenv.WithSession(systemresources.WithOwner(ctx, owner, func() bool { return registry.Cancel(owner.TurnID) }), info.SessionID)
		// What this turn asks is asked for it: its stream attaches under the
		// same id (approval.AttachTurn), and the listing shows the turn only
		// the requests both agree on (listChatTurns).
		ctx = approval.WithTurn(ctx, owner.TurnID)
		defer turn.close()
		ctx, budget := turnbudget.New(ctx)
		defer budget.Close()
		journal := deps.beginJournal(body, owner.TurnID) // nil when the journal is off
		if turn.session != nil && deps.harness != nil && deps.harness.Broker != nil {
			detach := deps.harness.Broker.AttachBudget(turn.session.ID, budget)
			defer detach()
			if turn.brand == "codex" {
				ctx = router.WithCodexCallWatch(ctx, codexCallWatch(deps.harness.Broker, turn.session.ID))
			}
		}
		var mu sync.Mutex
		started := false
		// The outcome is watched only for a turnFinished hook or the goal
		// loop: without either the event path does nothing more than it did
		// before them.
		watchOutcome := deps.turnFinished != nil || deps.goalLoop != nil || deps.wakeupEnd != nil
		watchOutcome = watchOutcome || gate != nil
		var outcome chatTurnOutcome
		deliveryRecorded := body.RoomDeliveredSeq <= 0 || deps.sessions == nil || deps.rooms == nil || deps.rooms.Store == nil
		// deliver puts an event on the turn's stream; mu is held.
		deliver := func(ev router.StreamEvent) {
			if turn.session != nil {
				ev.SessionID = turn.session.ID
			}
			// Delivery belongs to starting provider work, independent of any subscriber.
			if !deliveryRecorded && ev.Type != "error" && ev.Type != "waiting_account" {
				deliveryRecorded = true
				deliveryCtx, stop := context.WithTimeout(context.WithoutCancel(setupCtx), 5*time.Second)
				if _, _, err := recordRoomDelivery(deliveryCtx, deps.sessions, deps.rooms, turn.body.CLISessionID, body.SessionID, body.RoomDeliveredSeq); err != nil {
					log.Printf("chat: room delivery was not recorded with the turn: %v", err)
				}
				stop()
			}
			if ev.Type == "error" {
				if cause := turnbudget.Error(ctx); errors.Is(cause, turnbudget.ErrTimeout) {
					ev.Message = cause.Error()
				}
			}
			started = true
			ev = attachGeneratedImageEvent(ev, deps.attachments)
			var keep bool
			if ev, keep = input.observe(ev); !keep {
				return
			}
			if watchOutcome {
				outcome.observe(ev)
			}
			journal.Event(ev)
			emit(ev)
		}
		onEvent := func(ev router.StreamEvent) {
			mu.Lock()
			defer mu.Unlock()
			if !gate.take(ev) {
				deliver(ev)
			}
		}
		// say passes a held done; release lets it go, on every way out (a
		// panic included), so no stream is left without its done.
		say := func(ev router.StreamEvent) {
			mu.Lock()
			defer mu.Unlock()
			deliver(ev)
		}
		release := func() {
			if gate == nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, ev := range gate.drain() {
				deliver(ev)
			}
		}
		defer release()
		var err error
		if turn.native != nil {
			err = turn.native.run(ctx, owner.TurnID, input, onEvent)
		} else {
			streamRequest := turn.request()
			streamRequest.Input = input.turnInput()
			// turn.body, not body: its source index is the one pinned to the chat
			// session, and its prompt carries the turn prefix (chatTurn.applyTurnContext).
			streamRequest.ProjectName = turn.body.ProjectName
			streamRequest.ProjectInstructions = turn.body.ProjectInstructions
			streamRequest.ProjectSourceIndex = turn.body.ProjectSourceIndex
			streamRequest.ProjectContextLoaded = turn.body.ChatProjectID != nil
			err = r.RouteStream(ctx, streamRequest, turn.goalNoticeFirst(body, onEvent))
		}
		// An internal error the gateway cancelled the turn on is the turn's
		// end, whatever the executor returned for the cancellation.
		err = chatTurnAbortCause(turnCtx, err)
		// The executor has returned: nothing more reaches the CLI.
		input.end()
		deps.inputs.remove(owner.TurnID)
		if cause := turnbudget.Error(ctx); errors.Is(cause, turnbudget.ErrTimeout) {
			if nativeErrorReported(err) {
				// The native loop's own error event already said it (onEvent
				// swapped in the timeout's text).
				err = nativeTurnError{err: cause, reported: true}
			} else {
				err = cause
			}
		}
		// Stop hooks run here, the turn still open and its done held: a stop
		// of the person's ends them and the turn as any stopped one.
		var verdict stopHookVerdict
		stoppedInHook := false
		if gate != nil {
			mu.Lock()
			done, held := gate.done()
			seen := outcome
			failed := gate.failed()
			mu.Unlock()
			if held && !failed && err == nil && deps.stopHooks.runsAt(deps, turn, body, seen, input, done) {
				end := deps.stopHooks.end(deps, turn, body, caller, gate.text.String())
				end.turnID, end.gen = owner.TurnID, turnGen
				verdict = deps.stopHooks.run(ctx, budget, gate.source, end, say)
				if ctx.Err() != nil {
					stoppedInHook = true
					err = chatTurnAbortCause(turnCtx, ctx.Err())
					verdict = stopHookVerdict{}
				}
			}
			mu.Lock()
			gate.passing = true
			mu.Unlock()
		}
		// A turn stopped in its hook says so before its done, so the client
		// reads it as the stop's own.
		if !stoppedInHook {
			release()
		}
		mu.Lock()
		wasStarted := started
		mu.Unlock()
		// An internal error the turn was aborted on (a failed bind) is said
		// here and only here, once, as the turn's terminal error with the
		// messages the CLI never started on (H7.1d-2 fix 2).
		var abort *chatTurnAbortError
		aborted := errors.As(err, &abort)
		if err != nil && (wasStarted || aborted) && !nativeErrorReported(err) {
			// A native turn's error here is its last event (a stop, or a
			// failure before the loop ran): marked so, as the loop's own last
			// error is (nativeChatTurn.run). A CLI turn's stays as it was.
			report := onEvent
			if aborted && !wasStarted && turn.native == nil {
				// Nothing was said yet: a bridge goal turn's notice comes first.
				report = turn.goalNoticeFirst(body, onEvent)
			}
			report(router.StreamEvent{Type: "error", Terminal: turn.native != nil || aborted, Message: err.Error(), UnprocessedInputs: input.unprocessed()})
		} else if err != nil && !aborted && turn.native == nil && body.openingNotice() != "" {
			// A bridge goal turn (or a hook's continuation) that ended before
			// any event (no account to run on, a bridge that could not be
			// prepared): its notice, then why, so its transcript says what the
			// turn was (H7.1d-2).
			turn.goalNoticeFirst(body, onEvent)(router.StreamEvent{Type: "error", Message: err.Error()})
		}
		release()
		var finished chatTurnOutcome
		if watchOutcome {
			mu.Lock()
			finished = outcome
			mu.Unlock()
			finished.TurnID, finished.ChatID, finished.Source, finished.Err = owner.TurnID, chatRecordID(turn), caller.source, err
			finished.body, finished.deviceID, finished.brand = body, caller.deviceID, turn.brand
			if turn.native != nil {
				finished.native, finished.compact = true, turn.body.compact()
				// turn.body: a chat's plan mark switched the turn into plan
				// mode (nativeTurn); the lock as the turn leaves it says
				// whether a plan was approved during it.
				// A lock still shut is a plan not approved, or one the model
				// entered (EnterPlanMode) during the turn.
				lock := turn.native.built.PlanLock
				finished.planAtStart = turn.body.plan()
				finished.planAtEnd = lock.Locked() || (finished.planAtStart && lock == nil)
				finished.goalID = turn.native.goalPin.goalID()
				finished.servedAccount, finished.servedModel = turn.native.servingAccount(), turn.native.built.Model
				finished.memoryAgent = turn.native.built.Agent.ID
			} else if turn.session != nil {
				// A main chat turn on the approval bridge (H7.1d-1): counted
				// toward the goal it pinned (chatBridgeEngineRequest); its
				// plan mode is the one it started in (the chat's mark, the
				// client's flag or its agent's --permission-mode plan, Claude
				// only). Its lock lives in the CLI's bridge (mcpserver.PlanLock)
				// and is not seen from here: a plan of the turn's own (the
				// client's flag, the agent's argument) counts as not approved
				// when it ends (planAtEnd, H7.1d-2); one the chat's mark opened
				// follows the mark.
				finished.bridge, finished.compact = true, turn.body.compact()
				finished.planAtStart = turn.body.plan() || turn.planByArgs
				finished.planAtEnd = body.plan() || turn.planByArgs
				finished.goalID = turn.goalPin.goalID()
				if g := body.goalTurn; g != nil && turn.goalPin == nil {
					// A goal turn that ended before its first candidate was
					// prepared (no account to run on): its goal is the one it
					// was reserved for all the same (H7.1d-2), so its end
					// blocks the goal instead of asking for another turn.
					finished.goalID = g.goalID
				}
			}
			finished.done = turnDone
			finished.hookHold = verdict.hold
			if turn.session != nil && deps.sessions != nil {
				// The chat's record as the turn leaves it: a failover or
				// rebind during the turn moved it to the session and account
				// it is bound to now (bind, setNativeRecord). The turn still
				// holds it (released after this returns).
				finished.record, finished.hasRecord = deps.sessions.snapshot(turn.session), true
			}
		}
		if deps.goalLoop != nil {
			// Before the journal's end and while the stream is open: a goal
			// change the turn's end makes (a limit, a stop) is its last
			// events (H7.1b).
			deps.goalLoop.turnEnded(finished, onEvent)
		}
		if deps.wakeupEnd != nil {
			// A wakeup chain's end is said on the last turn's own stream.
			deps.wakeupEnd(finished, onEvent)
		}
		journal.Finish(ctx, err)
		if deps.turnFinished != nil {
			deps.turnFinished(finished)
		}
		scheduled = verdict.next != nil
		deps.stopHooks.schedule(verdict.next, turnDone)
		return err
	}, undeliveredImageRelease(deps, body))
	if admitted != nil {
		admitted()
	}
	if err != nil {
		cancel()
		if turn.native != nil {
			turn.native.notRun()
		}
		turn.close()
		return startedChatTurn{}, &chatTurnStartError{status: http.StatusServiceUnavailable, err: err}
	}
	// The registry runs the turn from here on: its runner owns a gateway
	// turn's kept approval mode (the claimer no longer releases it).
	body.resumeMode.handOff()
	var roomStore *room.Store
	if deps.rooms != nil {
		roomStore = deps.rooms.Store
	}
	// Before the turn's first event: the run waits for ownerReady.
	turnDone = owned.Done()
	// The goal loop knows the chat's running turns' ends: plan mode turned
	// off while one runs decides after it (H7.1b fix 2).
	deps.goalLoop.track(info.SessionID, turnDone)
	// Before the run is released (its end reads the turn's gen) and before
	// the turn takes input (every message tried on it is heard).
	turnGen = deps.stopHooks.turnStarted(chatRecordID(turn), owned.ID(), body, caller.source, gate != nil)
	deps.inputs.add(owned.ID(), input)
	owner := resourceOwner(ctx, roomStore, info.SessionID, owned.ID())
	if deps.turnStarted != nil {
		// The one place a chat's new turn is known to have started, whoever
		// asked for it (VPS-1b: a new turn cancels the chat's resume intent).
		// Called before ownerReady releases the run, so the turn cannot have
		// produced an event, nor reached turnFinished, before this returns;
		// the deferred send releases it even if the hook panics.
		func() {
			defer func() { ownerReady <- owner }()
			deps.turnStarted(chatTurnStartedInfo{TurnID: owned.ID(), ChatID: chatRecordID(turn), Source: caller.source, Message: body.personMessage(), RoomUpdate: body.RoomUpdate})
		}()
	} else {
		ownerReady <- owner
	}
	return startedChatTurn{turn: owned, sub: owned.InitialSubscription()}, nil
}

// chatRecordID is the gateway chat record a turn runs on (the bridge's session
// id, a native chat's record), empty for a turn without one (Ollama, a
// stateless target).
func chatRecordID(turn *chatTurn) string {
	if turn.session == nil {
		return ""
	}
	return turn.session.ID
}

// chatTurnStartedInfo is what chatStreamDeps.turnStarted is told.
type chatTurnStartedInfo struct {
	TurnID string
	ChatID string
	Source chatTurnSource
	// Message is true for a turn that carries a message the person wrote
	// (text or attachments), not a compaction or a turn of the gateway's own.
	Message bool
	// RoomUpdate is true for the client's automatic room_update hand-over: not
	// the person writing, whatever Message says.
	RoomUpdate bool
}

// chatTurnOutcome is what a finished turn produced, as its subscribers saw it:
// whether it did any work a resend would repeat (a tool call, a generated
// image, text that a provider retry did not take back; the desktop's own
// measure, usage-limit.ts findActiveUsageLimit's "partial") and its last error
// event, which a usage limit's carries Code router.CodeUsageLimit with the
// reset time. chatStreamDeps.turnFinished is given it.
type chatTurnOutcome struct {
	TurnID string
	ChatID string
	Source chatTurnSource
	// Err is what the turn's run returned.
	Err error

	ToolUsed  bool
	ImageMade bool
	// TextProduced: non-blank text streamed by a request that completed, or
	// by the one in flight when the turn ended. A provider_retry (or
	// account_switch) takes back only the failed request's own text.
	TextProduced bool
	// textDone: a completed request streamed text; textAttempt: the request
	// in flight has.
	textDone, textAttempt bool
	// LastError is the turn's last error event, nil when it had none.
	LastError *router.StreamEvent
	// endError (H7.1d-2) is the turn's terminal error event the turn did not
	// go on after: set by the first terminal error, cleared by what says the
	// turn went on (a done, a retry or account switch, text, a tool call). A
	// bridge turn whose CLI failed mid-turn (the Claude CLI's is_error result,
	// a non-zero exit after its first event) ends with no run error
	// (RouteStream says it with this event and returns nil): this is how its
	// failure is seen (failed).
	endError *router.StreamEvent

	// For the goal loop (H7.1b). tokens: the turn's done event's input,
	// output and cache-write tokens (cache reads left out; zero without a
	// done or without usage in it). pendingInput: its last event handed
	// messages back unprocessed (the client sends them as the next turn).
	tokens       int64
	pendingInput bool
	// native: a native main chat turn (compact: a compaction, native or
	// bridge); planAtStart: it ran in plan mode; planAtEnd: its plan lock was
	// shut when it ended (a plan not approved, or one the model entered;
	// native only).
	native, compact, planAtStart, planAtEnd bool
	// bridge (H7.1d-1): a main chat turn on the approval bridge (Claude,
	// Codex): a chat record and no native loop. Counted toward the chat's
	// goal like a native one (goalID, planAtStart, planAtEnd, compact are set
	// for it too); carried on on Claude's bridge only (H7.1d-2).
	bridge bool
	// goalID is the goal the turn's usage is counted toward (chatTurnGoalPin,
	// H7.1b fix 1), empty for none.
	goalID string
	// hookHold (H8.1d): a Stop hook asked for the work to go on (or gave up
	// after its last try), so the chat's goal is not decided on this turn.
	hookHold bool
	// done closes when the registry is done with the turn: its runner has
	// returned and the chat is free for another turn.
	done <-chan struct{}

	// body is the turn's request as prepare left it, deviceID its caller's
	// device and brand its resolved brand; record is the chat's record as the
	// turn left it (hasRecord false: a turn without one). Read only by the
	// automatic resume (chat_resume.go), which keeps a recipe from them and
	// never the prompt, attachments or anything else of the message.
	body      chatStreamRequest
	deviceID  string
	brand     string
	record    chatMetadata
	hasRecord bool

	// servedAccount, servedModel and memoryAgent (H4.2a) are what a native
	// main chat turn ran on and the memory agent id it saw; empty on every
	// other turn. Ids only, read by the memory review's hook.
	servedAccount, servedModel, memoryAgent string
}

// UsageLimited reports whether the turn ended on a usage limit: its last error
// is the structured one (router.CodeUsageLimit).
func (o chatTurnOutcome) UsageLimited() bool {
	return o.LastError != nil && o.LastError.Code == router.CodeUsageLimit
}

// ProducedWork reports whether the turn did anything a resend would repeat.
func (o chatTurnOutcome) ProducedWork() bool { return o.ToolUsed || o.ImageMade || o.TextProduced }

// stopped reports a turn the person (or the gateway shutting down) stopped:
// its run ended on the context's cancellation, not on the turn budget. A
// cancellation the gateway made on an internal error is none: launch hands
// the outcome that error (chatTurnAbortCause), which failed reports.
func (o chatTurnOutcome) stopped() bool {
	return errors.Is(o.Err, context.Canceled) && !o.timedOut()
}

// chatTurnAbortError is an internal failure the gateway cancelled a turn on
// (H7.1d-2 fix 1): the cause of the turn's cancellation (newChatTurnAbort),
// which is no stop of the person's.
type chatTurnAbortError struct{ err error }

func (e *chatTurnAbortError) Error() string { return e.err.Error() }
func (e *chatTurnAbortError) Unwrap() error { return e.err }

// newChatTurnAbort is a turn's abort: its cancellation with the internal
// error as the cause. The first cancellation wins (context.WithCancelCause):
// an abort after the person's stop leaves it a stop, and the reverse a
// failure.
func newChatTurnAbort(cancel context.CancelCauseFunc) func(error) {
	return func(err error) {
		if err == nil {
			err = errors.New("tur iç hatayla durduruldu")
		}
		cancel(&chatTurnAbortError{err: err})
	}
}

// chatTurnAbortCause is the turn's end as its outcome sees it: the internal
// error the turn was aborted on (ctx's cause, chatTurnAbortError) in place
// of the cancellation (or nothing) its run returned; err as it is otherwise
// (the person's stop and the shutdown stay context.Canceled, a time-out or
// another error of the run's own stays that).
func chatTurnAbortCause(ctx context.Context, err error) error {
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	var abort *chatTurnAbortError
	if errors.As(context.Cause(ctx), &abort) {
		return abort
	}
	return err
}

// timedOut reports a turn the turn budget ended (turnbudget: no activity, or
// the wall clock).
func (o chatTurnOutcome) timedOut() bool { return errors.Is(o.Err, turnbudget.ErrTimeout) }

// failed reports a turn that ended on an error that is no stop, no time-out
// and no usage limit (a provider's error, a context full after a failed
// compaction). A bridge turn's also when its last state is the CLI's error
// (endError, H7.1d-2): only how the turn ended counts, never an error it went
// on after.
func (o chatTurnOutcome) failed() bool {
	if o.stopped() || o.timedOut() || o.UsageLimited() {
		return false
	}
	return o.Err != nil || (o.bridge && o.endError != nil)
}

// chatTurnOutcomeObserved, set by tests, is told of every event an outcome
// watches.
var chatTurnOutcomeObserved func()

func (o *chatTurnOutcome) observe(ev router.StreamEvent) {
	if chatTurnOutcomeObserved != nil {
		chatTurnOutcomeObserved()
	}
	switch ev.Type {
	case "error":
		if ev.Terminal && o.endError == nil {
			end := ev
			o.endError = &end
		}
	case "done", "provider_retry", "account_switch", "tool_use":
		o.endError = nil
	case "text":
		if strings.TrimSpace(ev.Delta) != "" {
			o.endError = nil
		}
	}
	switch ev.Type {
	case "tool_use":
		o.ToolUsed = true
	case "image_generation":
		if ev.Attachment != nil {
			o.ImageMade = true
		}
	case "text":
		if strings.TrimSpace(ev.Delta) != "" {
			o.textAttempt = true
		}
	case "tool_result", "compact", "user_message":
		// The request in flight completed, or a message joined the turn
		// after a completed one (the native turn's own boundaries,
		// nativeChatTurn.run): its text is kept from here on.
		o.textDone = o.textDone || o.textAttempt
		o.textAttempt = false
	case "provider_retry", "account_switch":
		// Only the failed request's text is taken back (StreamEvent's doc);
		// an earlier completed response stays.
		o.textAttempt = false
	case "error":
		last := ev
		o.LastError = &last
	case "done":
		o.tokens = int64(max(ev.InputTokens, 0)) + int64(max(ev.OutputTokens, 0)) + int64(max(ev.CacheCreationInputTokens, 0))
	}
	if len(ev.UnprocessedInputs) > 0 {
		o.pendingInput = true
	}
	o.TextProduced = o.textDone || o.textAttempt
}
