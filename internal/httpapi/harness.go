package httpapi

import (
	"amadeus/internal/boundedmap"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/agyacp"
	"amadeus/internal/callerenv"
	"amadeus/internal/harness"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/conversation"
	"amadeus/internal/harness/driver"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/pending"
	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/harness/sessionworker"
	"amadeus/internal/harness/tools"
	"amadeus/internal/knowledgegraph"
	"amadeus/internal/router"
	"amadeus/internal/taskrunner"
	"amadeus/internal/turnbudget"
)

// HarnessDeps bundles what the native-engine endpoints need beyond the shared
// Router (Amadeus#20 Adım 11): the session assembler, the broker a decision is
// delivered through, and the on-disk store paused sessions survive in.
//
// May be nil - the endpoints then answer 503 rather than 404, because "the
// gateway was started without the harness wired" is a configuration state, not
// a missing route.
type HarnessDeps struct {
	// maintCtx is the context the worker worktree cleanup runs on (set by
	// StartWorkerWorktreeMaintenance); workspaceViews caches what git says about
	// the worktrees GET /v1/chat/subagents shows.
	maintCtx context.Context
	// startupGates are held from StartWorkerWorktreeMaintenance until the start
	// recovery has settled the workers a stop left unsettled.
	startupGates   *tools.StartupGates
	workspaceViews workspaceViewCache
	Engine         *engine.Deps
	// Router owns CLI account selection, failover, receipts and normalized
	// Claude/Codex streaming for durable non-native turns.
	Router  *router.Router
	Broker  *approval.Broker
	Pending *pending.Store
	// Conversations is the full-fidelity source used to continue completed
	// native turns. History remains a lossy recall/search projection.
	Conversations *conversation.Store
	// Events is the canonical ordered session record used by reconnecting
	// desktop and mobile clients.
	Events *sessionlog.Store
	// Bridges holds the per-session MCP servers /v1/mcp serves (Amadeus#20).
	// Built lazily and kept while the session is in use, so a session grant
	// survives from one JSON-RPC message to the next; idle sessions expire
	// (bridgeSessions).
	Bridges *bridgeSessions

	// laneCtx is the worker context of each queued turn that is running, by
	// session: how a tool call that did not come through that context (a bridge
	// CLI's MCP request) can still hand the turn's lane back (YieldLane).
	laneCtx sync.Map
	// resultSettleMu serializes settleOwedResult: the recovery paths (restart,
	// replay, WaitAgent) may run it for one result at the same moment.
	resultSettleMu sync.Mutex
	// afterReminderQueued lets a test stop the settle right after the reminder
	// reached the queue, the way a crash would.
	afterReminderQueued func() error
	runningMu           sync.Mutex
	running             map[string]struct{}
	runningTurns        map[string]context.CancelFunc
	interrupted         map[string]struct{}
	// interruptReasons is why a turn was stopped, where the stopper gave one (the
	// Explore tool does): the turn's log says it in place of "stopped by the user".
	interruptReasons  map[string]string
	pendingInterrupts map[string]struct{}
	// beforeQueuedTurnCancel makes the claim-versus-cancel ordering deterministic in tests.
	beforeQueuedTurnCancel func()
	// sessionGrants follows the lifetime contract approval.Gate already has,
	// bounded to the most recently used sessions in this process.
	sessionGrants           map[string]map[string]struct{}
	sessionGrantLastTouched map[string]time.Time
	// revokedGrants are signatures whose standing permission was revoked in
	// this process. A turn that was already running keeps its own copy of its
	// session grants and hands them back when it ends; without this set that
	// would quietly bring a revoked permission back.
	revokedGrants map[string]struct{}
	// cliInputs is the input of the Claude CLI turn attempt running in each
	// session (H2.8b), which the steer endpoint signals. Under runningMu.
	cliInputs map[string]*cliTurnInput
	// plans is the chats' plan mode as this process knows it (H5.1f): the
	// marks kept beside the durable record, and the plan locks of the native
	// turns running (chat_plan_marks.go).
	plans chatPlans
	// planRecords replaces the durable plan record (Engine.Room) in tests.
	planRecords chatPlanRecords
	// GoalLimits are the chats' goal limits (H7.1a, the gateway's -goal-*
	// flags); the zero value is room.DefaultGoalLimits.
	GoalLimits room.GoalLimits
	// TaskTools (H2.9f, the gateway's -task-tools flag) gives the native main
	// chat the Task tools instead of TodoWrite (chat_task.go). Read when a
	// turn is built; the gateway sets it once at start, so a chat's tool list
	// does not change between its turns.
	TaskTools bool
	// Automations (H7.2a, H7.2b, the gateway's -cron-tools flag, with the
	// dashboard client) gives every turn of the main chat CronList, CronCreate
	// and CronDelete (chat_cron.go). Nil is off: no turn has them. Set once at start, like TaskTools, so a
	// chat's tool list does not change between its turns.
	Automations tools.AutomationBackend
	// PluginRequests (H8.2-4, the gateway's -plugin-request flag, off by
	// default): the backend's plugin store, read only. Non-nil gives the main
	// chat's Claude bridge and native turns RequestPluginInstall; nil keeps
	// every tool list, argument line and request body as it was.
	PluginRequests tools.PluginBackend
	// pluginCards is what verifies an install answer, by approval id, while the
	// card waits (chat_plugin_request.go); pluginDenied is the sources a chat's
	// person turned down, bounded, until the gateway restarts.
	pluginCards  sync.Map
	pluginDenied *boundedmap.Map[string, struct{}]
	// AutomationRunner (the gateway's -tasks-runner-kind: "desktop" or
	// "server") is where a rule CronCreate sets up will run, and says so on
	// its card (H7.2b); AutomationTimezone is the zone a rule gets when the
	// call names none, empty when the gateway does not know the user's.
	AutomationRunner   string
	AutomationTimezone string
	// wakeup (H7.2c, the gateway's -chat-wakeup flag) gives every turn of
	// the main chat ScheduleWakeup (chat_wakeup.go). Nil is off. Set once at
	// start (NewHandler), so a chat's tool list does not change between its
	// turns.
	wakeup *chatWakeup
	// subagentWake (H6.1d) wakes the main chat when a sub-agent's result is
	// ready. Nil is off. Set once at handler construction.
	subagentWake *chatSubagentWake
	// memoryReview (H4.2a) learns durable facts from quiet chats; nil when
	// the gateway runs with -memory-review=false.
	memoryReview *chatMemoryReview
	// ToolSearch (H2.9d, the gateway's -tool-search flag) is when the native
	// main chat defers its external MCP tools behind ToolSearch and CallTool
	// (engine.ExternalTools); the zero value is auto. Read when a turn opens
	// its servers; the gateway sets it once at start, and the decision comes
	// from the chat's tool set alone, so the list stays the same between turns.
	ToolSearch engine.ToolSearchMode
	// toolSearchMemory is the chats' ToolSearch decisions as this process
	// knows them, beside the durable record (chat_toolsearch.go);
	// toolSearchRecords replaces that record (Engine.Room) in tests.
	toolSearchMemory  chatToolSearchMemory
	toolSearchRecords toolSearchRecords
	// NotifyUserOff (H7.3a, the gateway's -notify-user=false) takes NotifyUser
	// off every main chat turn, native and bridge (chat_notice.go), and off
	// its sub-agents' and group chats' (subagent_delivery.go), as the two below
	// do, and off an
	// automation's room (taskrunner_notices.go); the zero
	// value is on. Read when a turn is built; the gateway sets it once at
	// start, so a chat's tool list does not change between its turns.
	NotifyUserOff bool
	// notices are the chats' recent notices (the gap between two, the hour's
	// count), shared by every turn of this process (chat_notice.go).
	notices tools.NoticeLimiter
	// SendFileOff (H7.3c-1, the gateway's -send-file=false) takes
	// SendFileToUser off every main chat turn (chat_send_file.go); the zero
	// value is on. Set once at start, like NotifyUserOff.
	SendFileOff bool
	// files are the chats' files sent in the last hour (their number and
	// bytes), shared by every turn of this process (chat_send_file.go).
	files tools.FileLimiter
	// ArtifactOff (H7.3d-1, the gateway's -artifact=false) takes Artifact off
	// every main chat turn (chat_artifact.go); the zero value is on. Set once
	// at start, like NotifyUserOff.
	ArtifactOff bool
	// artifacts are the chats' artifact versions published in the last hour,
	// shared by every turn of this process.
	artifacts tools.ArtifactLimiter
	// artifactOrder is each chat's order of storing and publishing a version.
	artifactOrder artifactOrder
	// attachments is where a sub-agent's files and pages are kept
	// (subagent_delivery.go); NewHandler sets it, before the queue's worker
	// runs. Nil: the two tools are off there.
	attachments *AttachmentStore
	// chats are the main chats this gateway knows; NewHandler sets it with
	// attachments. Nil: no sub-agent turn has the three tools.
	chats *ChatStreamSessions
	// deliveryClock is the sub-agents' deliveries' clock (subagent_delivery.go);
	// the zero value is the wall clock.
	deliveryClock deliveryClock
	// roomDeletes orders a room's deletion and its participants' deliveries
	// (subagent_room_delete.go).
	roomDeletes roomDeletes
	// taskRooms are the rooms of the automation runs under way that may leave a
	// notice, by room id (taskrunner_notices.go). Under taskRoomsMu.
	taskRoomsMu sync.Mutex
	taskRooms   map[string]*taskrunner.RunNotices
	// sessionEnded, under runningMu, is closed when a running session ends
	// (waitSessionsIdle); nil while nobody waits.
	sessionEnded chan struct{}
	// goals are the event sinks of the native turns running, by chat, that a
	// goal change reaches (chat_goal.go); a task list change (chat_task.go)
	// and a notice to the person (chat_notice.go) travel the same way.
	goals chatGoalWatch
	// goalLoop carries the chats' active goals on (H7.1b, chat_goal.go); nil
	// without a chat starter.
	goalLoop *chatGoalLoop
	// stopHooks runs the user's Stop hooks at main chat turns' ends (H8.1d);
	// nil without a chat starter.
	stopHooks *chatStopHooks
}

const maxRememberedSessionGrants = 256 // Bounds caller-controlled IDs while comfortably covering recent interactive sessions.

const (
	harnessWorkerLeaseTTL       = 30 * time.Second
	harnessWorkerPollInterval   = 100 * time.Millisecond
	harnessWorkerRetryDelay     = time.Second
	harnessWorkerMaxAttempts    = 3
	harnessInterruptMaxAttempts = 3
	// harnessStreamLiveEventBuffer only smooths a burst of fast events
	// (several tool_use/tool_result pairs landing before the client's next
	// read) so the run does not synchronize on every single one - the send
	// to it still blocks once full (handleHarnessStream), so this is not a
	// loss-tolerance number, just a pipelining depth.
	harnessStreamLiveEventBuffer = 16
)

var errSessionRunning = errors.New("httpapi: oturum zaten çalışıyor")

func retryInboxBusy[T any](operation func() (T, error)) (T, error) {
	var zero T
	var lastErr error
	for attempt := 0; attempt < harnessInterruptMaxAttempts; attempt++ {
		result, err := operation()
		if !errors.Is(err, sessionlog.ErrInboxBusy) {
			return result, err
		}
		lastErr = err
	}
	return zero, lastErr
}

// NewHarnessDeps wires the native and bridge engines over one engine.Deps.
//
// The broker is taken from deps.Asker rather than passed separately: they have
// to be the same object, or a decision would be delivered to a broker nobody
// is waiting on.
func NewHarnessDeps(deps *engine.Deps, broker *approval.Broker, pendingStore *pending.Store, conversations *conversation.Store) *HarnessDeps {
	deps.InitializePathSessions()
	h := &HarnessDeps{
		Engine:        deps,
		Broker:        broker,
		Pending:       pendingStore,
		Conversations: conversations,
		Bridges:       newBridgeSessions(),
		// A chat's declined plugin sources (H8.2-4); bounded.
		pluginDenied: boundedmap.New[string, struct{}](512),
	}
	h.Bridges.busy = h.sessionBusy
	return h
}

// sessionBusy reports a turn running under sessionID or an approval parked
// on the broker for it - work an idle bridge session must not be dropped
// under.
func (d *HarnessDeps) sessionBusy(sessionID string) bool {
	d.runningMu.Lock()
	_, running := d.running[sessionID]
	d.runningMu.Unlock()
	if running {
		return true
	}
	if d.Broker == nil {
		return false
	}
	for _, p := range d.Broker.Pending() {
		if p.SessionID == sessionID {
			return true
		}
	}
	return false
}

func (d *HarnessDeps) ready() bool {
	return d != nil && d.Engine != nil && d.Broker != nil && d.Conversations != nil && d.Events != nil
}

// trackLane remembers the worker context of sessionID's queued turn until the
// returned func is called.
func (d *HarnessDeps) trackLane(sessionID string, ctx context.Context) func() {
	d.laneCtx.Store(sessionID, ctx)
	return func() { d.laneCtx.Delete(sessionID) }
}

// YieldLane frees the worker lane sessionID's queued turn holds while it only
// waits (WaitAgent); a session that is not on a lane (the streamed chat turn,
// a turn that already ended) gets a no-op.
func (d *HarnessDeps) YieldLane(sessionID string) (resume func()) {
	ctx, ok := d.laneCtx.Load(sessionID)
	if !ok {
		return func() {}
	}
	return sessionworker.Yield(ctx.(context.Context))
}

func (d *HarnessDeps) startSession(sessionID string) bool {
	d.runningMu.Lock()
	defer d.runningMu.Unlock()
	if _, exists := d.running[sessionID]; exists {
		return false
	}
	if d.running == nil {
		d.running = make(map[string]struct{})
	}
	d.running[sessionID] = struct{}{}
	return true
}

func (d *HarnessDeps) finishSession(sessionID string) {
	d.runningMu.Lock()
	defer d.runningMu.Unlock()
	delete(d.running, sessionID)
	if d.sessionEnded != nil {
		close(d.sessionEnded)
		d.sessionEnded = nil
	}
}

func (d *HarnessDeps) registerTurn(turnID string, cancel context.CancelFunc) {
	d.runningMu.Lock()
	defer d.runningMu.Unlock()
	if d.runningTurns == nil {
		d.runningTurns = make(map[string]context.CancelFunc)
	}
	d.runningTurns[turnID] = cancel
	if _, pending := d.pendingInterrupts[turnID]; pending {
		delete(d.pendingInterrupts, turnID)
		d.markTurnInterruptedLocked(turnID)
		cancel()
	}
}

func (d *HarnessDeps) unregisterTurn(turnID string) {
	d.runningMu.Lock()
	defer d.runningMu.Unlock()
	delete(d.runningTurns, turnID)
	delete(d.pendingInterrupts, turnID)
	delete(d.interrupted, turnID)
	delete(d.interruptReasons, turnID)
}

func (d *HarnessDeps) clearPendingInterrupt(turnID string) {
	d.runningMu.Lock()
	defer d.runningMu.Unlock()
	delete(d.pendingInterrupts, turnID)
}

// checkQueuedTurnOwner asks the session log whether a queued command owns
// the turn its payload names. A turn another command owns is a permanent
// failure; a read error is retried.
func (d *HarnessDeps) checkQueuedTurnOwner(ctx context.Context, cmd sessionlog.Command) error {
	err := d.Events.CheckTurnOwner(ctx, cmd)
	if errors.Is(err, sessionlog.ErrTurnConflict) {
		return sessionworker.Permanent(err)
	}
	return err
}

func (d *HarnessDeps) clearFinishedTurnInterrupt(command sessionlog.Command) {
	if command.Type != "turn.start" && command.Type != "turn.steer" {
		return
	}
	var payload struct {
		TurnID string `json:"turn_id"`
	}
	if err := json.Unmarshal(command.Payload, &payload); err != nil {
		log.Printf("httpapi: tamamlanan inbox turunun turn_id alanı okunamadı: %v", err)
		return
	}
	// A command that does not own its turn ended without touching it; an
	// interrupt waiting for that turn is its owner's.
	if err := d.checkQueuedTurnOwner(context.Background(), command); err != nil {
		if !sessionworker.IsPermanent(err) {
			log.Printf("httpapi: tamamlanan inbox turunun sahibi okunamadı: %v", err)
		}
		return
	}
	d.clearPendingInterrupt(payload.TurnID)
}

func (d *HarnessDeps) interruptTurn(turnID string) bool {
	d.runningMu.Lock()
	defer d.runningMu.Unlock()
	cancel, ok := d.runningTurns[turnID]
	if !ok {
		return false
	}
	d.markTurnInterruptedLocked(turnID)
	cancel()
	return true
}

func (d *HarnessDeps) markTurnInterruptedLocked(turnID string) {
	if d.interrupted == nil {
		d.interrupted = make(map[string]struct{})
	}
	d.interrupted[turnID] = struct{}{}
}

func (d *HarnessDeps) interruptOrDeferTurn(ctx context.Context, turnID string) (bool, error) {
	type cancelResult struct {
		cancelled   bool
		interrupted bool
	}
	result, err := retryInboxBusy(func() (cancelResult, error) {
		if d.interruptTurn(turnID) {
			return cancelResult{interrupted: true}, nil
		}
		if d.beforeQueuedTurnCancel != nil {
			d.beforeQueuedTurnCancel()
		}
		_, cancelled, err := d.Events.CancelQueuedTurn(ctx, turnID)
		if err != nil {
			return cancelResult{}, err
		}
		return cancelResult{cancelled: cancelled}, nil
	})
	if errors.Is(err, sessionlog.ErrInboxBusy) {
		// A resumed turn can be waiting on a persisted approval without an inbox
		// command or a live worker context. Preserve its existing interrupt path.
		interrupted, err := d.interruptPendingTurn(ctx, turnID)
		return interrupted, err
	}
	if err != nil {
		return false, err
	}
	if result.interrupted {
		return true, nil
	}
	if result.cancelled {
		d.clearPendingInterrupt(turnID)
		return true, nil
	}

	d.runningMu.Lock()
	if cancel, registered := d.runningTurns[turnID]; registered {
		d.markTurnInterruptedLocked(turnID)
		cancel()
		d.runningMu.Unlock()
		return true, nil
	}
	command, running, err := d.Events.RunningTurnCommand(ctx, turnID)
	if err != nil {
		d.runningMu.Unlock()
		return false, err
	}
	if running {
		projection, projectionErr := d.Events.ReadProjection(ctx, command.SessionID)
		if projectionErr != nil && !errors.Is(projectionErr, sessionlog.ErrNotFound) {
			d.runningMu.Unlock()
			return false, projectionErr
		}
		if projectionErr == nil && projection.ActiveTurnID != turnID {
			finished, err := d.Events.HasTerminalTurnEvent(ctx, command.SessionID, turnID)
			if err != nil {
				d.runningMu.Unlock()
				return false, err
			}
			if finished {
				d.runningMu.Unlock()
				return false, nil
			}
		}
		interrupted, hasPendingApproval, err := d.interruptPendingTurnForSession(ctx, command.SessionID, turnID)
		if err != nil {
			d.runningMu.Unlock()
			return false, err
		}
		if interrupted {
			d.runningMu.Unlock()
			return true, nil
		}
		if hasPendingApproval {
			d.runningMu.Unlock()
			return false, nil
		}
		if d.pendingInterrupts == nil {
			d.pendingInterrupts = make(map[string]struct{})
		}
		d.pendingInterrupts[turnID] = struct{}{}
		d.runningMu.Unlock()
		return true, nil
	}
	d.runningMu.Unlock()

	// A resumed turn can be waiting on a persisted approval without an inbox
	// command or a live worker context. Preserve its existing interrupt path.
	interrupted, err := d.interruptPendingTurn(ctx, turnID)
	return interrupted, err
}

// RecoverOrphanTurns runs once at startup, before the worker polls. A turn the
// log still calls active, with no worker, no resumable pending approval and no
// running inbox command, can never finish: its approval cards stay "pending"
// and answering them fails. Closing it as interrupted also cancels those cards.
func (d *HarnessDeps) RecoverOrphanTurns(ctx context.Context) (int, error) {
	if d == nil || d.Events == nil {
		return 0, nil
	}
	refs, err := d.Events.UnfinishedTurns(ctx)
	if err != nil {
		return 0, err
	}
	closed := 0
	for _, ref := range refs {
		if d.Pending != nil {
			waiting, err := d.queuedTurnWaitingApproval(ctx, ref.SessionID, ref.TurnID)
			if err != nil {
				return closed, err
			}
			if _, err := d.Pending.Load(ref.SessionID); err == nil && waiting {
				continue
			} else if err != nil && !errors.Is(err, pending.ErrNotFound) {
				return closed, err
			}
		}
		if _, running, err := d.Events.RunningTurnCommand(ctx, ref.TurnID); err != nil {
			return closed, err
		} else if running {
			continue
		}
		if err := newHarnessEventRecorder(d.Events, ref.SessionID, ref.TurnID, "").Interrupt(ctx); err != nil {
			return closed, err
		}
		closed++
	}
	return closed, nil
}

// noteInterruptReason remembers why turnID is about to be stopped.
func (d *HarnessDeps) noteInterruptReason(turnID, reason string) {
	if reason == "" || turnID == "" {
		return
	}
	d.runningMu.Lock()
	defer d.runningMu.Unlock()
	if d.interruptReasons == nil {
		d.interruptReasons = make(map[string]string)
	}
	d.interruptReasons[turnID] = reason
}

// takeInterruptReason is the reason noted for turnID ("": none), forgotten.
func (d *HarnessDeps) takeInterruptReason(turnID string) string {
	d.runningMu.Lock()
	defer d.runningMu.Unlock()
	reason := d.interruptReasons[turnID]
	delete(d.interruptReasons, turnID)
	return reason
}

func (d *HarnessDeps) takeInterrupted(turnID string) bool {
	d.runningMu.Lock()
	defer d.runningMu.Unlock()
	_, ok := d.interrupted[turnID]
	delete(d.interrupted, turnID)
	return ok
}

func (d *HarnessDeps) carriedSessionGrants(sessionID string) []string {
	d.runningMu.Lock()
	defer d.runningMu.Unlock()
	grants, exists := d.sessionGrants[sessionID]
	if exists {
		if d.sessionGrantLastTouched == nil {
			d.sessionGrantLastTouched = make(map[string]time.Time)
		}
		d.sessionGrantLastTouched[sessionID] = time.Now()
	}
	out := make([]string, 0, len(grants))
	for signature := range grants {
		out = append(out, signature)
	}
	return out
}

// forgetSessionGrant drops signature from every carried session grant and keeps
// it from being carried again. Used when a standing permission is revoked, so
// "asks again next time" is true for sessions that already had it.
func (d *HarnessDeps) forgetSessionGrant(signature string) {
	d.Engine.ForgetSessionGrant(signature)
	d.runningMu.Lock()
	defer d.runningMu.Unlock()
	if d.revokedGrants == nil {
		d.revokedGrants = make(map[string]struct{})
	}
	d.revokedGrants[signature] = struct{}{}
	for _, grants := range d.sessionGrants {
		delete(grants, signature)
	}
}

func (d *HarnessDeps) rememberSessionGrants(sessionID string, grants []string) {
	d.runningMu.Lock()
	defer d.runningMu.Unlock()
	if d.sessionGrants == nil {
		d.sessionGrants = make(map[string]map[string]struct{})
	}
	if d.sessionGrantLastTouched == nil {
		d.sessionGrantLastTouched = make(map[string]time.Time)
	}
	if d.sessionGrants[sessionID] == nil {
		d.sessionGrants[sessionID] = make(map[string]struct{})
	}
	d.sessionGrantLastTouched[sessionID] = time.Now()
	for _, signature := range grants {
		// Bash signatures are not safe to carry between turns until Faz 8
		// madde 1e teaches the signature builder shell grammar. For example,
		// command substitution can hide extra execution behind an allowed
		// prefix. This exception can be removed once 1e is solved.
		if tools.IsBashSignature(signature) {
			continue
		}
		if _, revoked := d.revokedGrants[signature]; revoked {
			continue
		}
		d.sessionGrants[sessionID][signature] = struct{}{}
	}
	for len(d.sessionGrants) > maxRememberedSessionGrants {
		var oldestSession string
		var oldestTouch time.Time
		found := false
		for candidate := range d.sessionGrants {
			touched := d.sessionGrantLastTouched[candidate]
			if !found || touched.Before(oldestTouch) {
				oldestSession = candidate
				oldestTouch = touched
				found = true
			}
		}
		// Eviction fails safe: losing a grant only asks the user for approval again.
		delete(d.sessionGrants, oldestSession)
		delete(d.sessionGrantLastTouched, oldestSession)
	}
}

// recordRoomTurnUsage attributes one terminal turn to its room's running
// totals, if sessionID belongs to one at all (OA-10, 2026-09-13 audit:
// room.Store.RecordTurnUsage existed, correctly, but nothing in production
// code ever called it - a room's dashboard total stayed "0 tur / $0" no
// matter how many real, billed turns ran in it). Most sessions are not
// rooms at all, which is not an error - only Amadeus#21's four room tools
// ever create the RoomForSession mapping this checks. Best-effort: a
// failure to record usage does not fail the turn that already completed or
// failed on its own terms - it only means this room's budget undercounts
// by one entry, logged so it is at least visible.
func (d *HarnessDeps) recordRoomTurnUsage(ctx context.Context, sessionID, turnID string, costUSD *float64) {
	if d.Engine == nil || d.Engine.Room == nil {
		return
	}
	roomID, found, err := d.Engine.Room.RoomForSession(ctx, sessionID)
	if err != nil {
		log.Printf("httpapi: %s odanın kullanım kaydı için oda aranamadı: %v", turnID, err)
		return
	}
	if !found {
		return
	}
	if _, err := d.Engine.Room.RecordTurnUsage(ctx, roomID, costUSD); err != nil {
		log.Printf("httpapi: %s odanın kullanım kaydı yazılamadı (room=%s): %v", turnID, roomID, err)
	}
}

// harnessStreamRequest is POST /v1/harness/stream's body.
type harnessStreamRequest struct {
	AgentID   string `json:"agent_id"`
	AccountID string `json:"account_id"`
	SessionID string `json:"session_id"`
	CommandID string `json:"command_id"`
	TurnID    string `json:"turn_id"`
	Prompt    string `json:"prompt"`
	Model     string `json:"model"`
	WorkDir   string `json:"workdir"`
	// PreApproved grants signatures up front so a task that is expected to
	// need them never stops. Same vocabulary the approval card shows and the
	// allowlist stores.
	PreApproved []string        `json:"pre_approved"`
	MaxTurns    int             `json:"max_turns"`
	Attachments json.RawMessage `json:"attachments,omitempty"`
	// InheritedApprovalMode is full_auto when the room dispatcher found the
	// room's owner in full_auto. A snapshot, not authority: the worker
	// re-checks the owner (liveInheritedMode) before using it.
	InheritedApprovalMode agents.ApprovalMode `json:"inherited_approval_mode,omitempty"`
}

// afterInheritedGateAttach is a test seam: it runs between registering an
// inherited gate and re-checking the owner's mode, the window a withdrawal
// can only reach through that re-check. Nil outside tests.
var afterInheritedGateAttach func(sessionID string)

// afterNativeConversationSave is a test seam: it runs once a queued native
// turn's conversation is saved and before turn.completed is written. An error
// ends the attempt there, as a process dying in that window would. Nil
// outside tests.
var afterNativeConversationSave func(turnID string) error

type harnessTurnResponse struct {
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id"`
	CommandID string `json:"command_id"`
	Status    string `json:"status"`
	Replayed  bool   `json:"replayed"`
}

// harnessTurnConflictMessage answers a turn command whose turn_id another
// command of the session already holds (sessionlog.ErrTurnConflict). A replay
// of the same command_id is not one; it is accepted as before.
const harnessTurnConflictMessage = "bu turn_id bu oturumda başka bir komuta ait"

func rejectHarnessAttachments(w http.ResponseWriter, body harnessStreamRequest) bool {
	if body.Attachments == nil {
		return false
	}
	writeError(w, http.StatusBadRequest, "harness/group chat attachments are not supported")
	return true
}

func handleHarnessTurn(w http.ResponseWriter, req *http.Request, deps *HarnessDeps, allowedWorkdirRoots []string) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	var body harnessStreamRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if rejectHarnessAttachments(w, body) {
		return
	}
	if !deps.ready() {
		writeError(w, http.StatusServiceUnavailable, "harness yapılandırılmamış")
		return
	}
	if err := prepareHarnessTurn(&body, deps, allowedWorkdirRoots); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	payload, err := json.Marshal(body)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	queued, err := deps.Events.Enqueue(req.Context(), sessionlog.Command{
		ID: body.CommandID, SessionID: body.SessionID, Type: "turn.start",
		ActorKind: sessionlog.ActorClient, ActorID: body.AgentID,
		Origin: mustJSON(map[string]any{"transport": "http"}), Payload: payload,
	}, time.Time{})
	if errors.Is(err, sessionlog.ErrTurnConflict) {
		writeError(w, http.StatusConflict, harnessTurnConflictMessage)
		return
	}
	if errors.Is(err, sessionlog.ErrCommandConflict) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, harnessTurnResponse{
		SessionID: body.SessionID, TurnID: body.TurnID, CommandID: body.CommandID,
		Status: queued.Item.Status, Replayed: queued.Replayed,
	})
}

func prepareHarnessTurn(body *harnessStreamRequest, deps *HarnessDeps, allowedWorkdirRoots []string) error {
	if body.Prompt == "" {
		return errors.New("prompt is required")
	}
	if body.SessionID == "" {
		return errors.New("session_id is required")
	}
	if body.WorkDir == "" {
		return errors.New("workdir is required")
	}
	// H6.3a: only the gateway's own Explore dispatch opens a search worker's
	// turn; an id of that shape with no agent record behind it is refused here.
	if err := rejectExploreAgentID(deps, body.AgentID); err != nil {
		return err
	}
	// A turn or a steer for an isolated worker runs in its worktree, not in the
	// directory the caller named.
	workerDir, err := deps.workerWorkDir(context.Background(), body.SessionID, body.WorkDir)
	if err != nil {
		return err
	}
	workdir, err := validateWorkdir(workerDir, allowedWorkdirRoots)
	if err != nil {
		return err
	}
	body.WorkDir = workdir
	if body.CommandID == "" {
		body.CommandID = sessionlog.NewID()
	}
	if body.TurnID == "" {
		body.TurnID = sessionlog.NewID()
	}
	req := engine.Request{
		SessionID: body.SessionID, TurnID: body.TurnID, AgentID: body.AgentID, AccountID: body.AccountID,
		WorkDir: body.WorkDir, Model: body.Model, PreApproved: body.PreApproved,
		MaxTurns: body.MaxTurns,
	}
	agent, account, mode, err := deps.Engine.Resolve(req)
	if err != nil {
		return err
	}
	if _, isBrand := roomParticipantBrandID(body.AgentID); isBrand && body.Model == "" {
		body.Model = account.Model
		req.Model = body.Model
	}
	if mode == agents.EngineNative {
		_, err = deps.Engine.Build(req)
		return err
	}
	if deps.Router == nil {
		return errors.New("CLI driver router yapılandırılmamış")
	}
	brand := strings.ToLower(account.Brand)
	if !accounts.BridgeCLIBrand(brand) {
		return fmt.Errorf("%q markası için kalıcı CLI driver yok", account.Brand)
	}
	req.FilesystemAccess = agent.FilesystemAccess
	_, err = deps.Engine.BuildBridge(req)
	return err
}

func (d *HarnessDeps) RunWorker(ctx context.Context, ownerID string) error {
	// Results whose turn ended while the gateway was down get settled before
	// the lanes start claiming.
	d.ReconcileOwedResults(ctx)
	worker, err := sessionworker.New(sessionworker.Config{
		Store: d.Events, OwnerID: ownerID, Execute: d.executeQueuedTurn, OnFinish: d.clearFinishedTurnInterrupt, OnLeaseLost: d.closeLeaseLostTurn, KeepForResume: d.leaseLostTurnResumes,
		LeaseTTL: harnessWorkerLeaseTTL, PollInterval: harnessWorkerPollInterval,
		RetryDelay: harnessWorkerRetryDelay, MaxAttempts: harnessWorkerMaxAttempts,
	})
	if err != nil {
		return err
	}
	return worker.Run(ctx)
}

// leaseLostTurnResumes says the command's turn is waiting on a saved approval:
// the same test RecoverOrphanTurns leaves a turn alone by. Running such a
// command again picks the wait up instead of repeating the turn, so after a
// lost lease it is kept, not closed.
func (d *HarnessDeps) leaseLostTurnResumes(cmd sessionlog.Command) bool {
	if d == nil || d.Events == nil || d.Pending == nil || (cmd.Type != "turn.start" && cmd.Type != "turn.steer") {
		return false
	}
	var payload struct {
		TurnID string `json:"turn_id"`
	}
	if json.Unmarshal(cmd.Payload, &payload) != nil || payload.TurnID == "" {
		return false
	}
	if _, err := d.Pending.Load(cmd.SessionID); err != nil {
		return false
	}
	waiting, err := d.queuedTurnWaitingApproval(context.Background(), cmd.SessionID, payload.TurnID)
	return err == nil && waiting
}

// closeLeaseLostTurn ends the turn of a command the worker gave up because its
// lease was lost (the machine slept under it): the command will not run again,
// so a turn the log still calls active would stay open with its cards pending.
// A turn that already has its terminal event is left as it is.
func (d *HarnessDeps) closeLeaseLostTurn(cmd sessionlog.Command) {
	if d == nil || d.Events == nil || (cmd.Type != "turn.start" && cmd.Type != "turn.steer") {
		return
	}
	var payload struct {
		TurnID string `json:"turn_id"`
	}
	if json.Unmarshal(cmd.Payload, &payload) != nil || payload.TurnID == "" {
		return
	}
	ctx := context.Background()
	refs, err := d.Events.UnfinishedTurns(ctx)
	if err != nil {
		log.Printf("httpapi: kirası düşen turun durumu okunamadı (session %s): %v", cmd.SessionID, err)
		return
	}
	for _, ref := range refs {
		if ref.SessionID != cmd.SessionID || ref.TurnID != payload.TurnID {
			continue
		}
		if err := newHarnessEventRecorder(d.Events, ref.SessionID, ref.TurnID, "").InterruptBecause(ctx, "tur yarıda kesildi (bilgisayar uykuya geçmiş olabilir); yeniden çalıştırılmadı"); err != nil {
			log.Printf("httpapi: kirası düşen tur kapatılamadı (session %s): %v", cmd.SessionID, err)
		}
		return
	}
}

func (d *HarnessDeps) executeQueuedTurn(ctx context.Context, cmd sessionlog.Command, attempt sessionworker.Attempt) (runErr error) {
	if cmd.Type != "turn.start" && cmd.Type != "turn.steer" {
		return fmt.Errorf("httpapi: unsupported harness command %q", cmd.Type)
	}
	var body harnessStreamRequest
	if err := json.Unmarshal(cmd.Payload, &body); err != nil {
		return fmt.Errorf("httpapi: queued turn payload: %w", err)
	}
	// Before anything below writes under body.TurnID or decides from that
	// turn's state (the pending interrupt, the closed room's turn.failed, the
	// approval wait, the terminal write on the way out), this command must
	// own the turn. Only a command queued before turn ids were held per
	// command can fail here: the turn is another command's, so nothing is
	// written under it and the command is not retried.
	if err := d.checkQueuedTurnOwner(ctx, cmd); err != nil {
		return err
	}
	owner := true
	registered := false
	defer func() {
		if owner && !registered && (runErr == nil || attempt.Final()) {
			d.clearPendingInterrupt(body.TurnID)
		}
	}()
	if !d.startSession(body.SessionID) {
		return errSessionRunning
	}
	defer d.finishSession(body.SessionID)
	defer d.trackLane(body.SessionID, ctx)()
	defer func() {
		// H6.1a: a sub-agent turn that failed for good must not leave the
		// result it owes pending. A cancelled worker (shutdown, lost lease) is
		// not a failure: the command runs again.
		if runErr != nil && ctx.Err() == nil {
			// H6.3a: how a search worker's turn failed (a typed provider failure or
			// the account refusal), for the Explore call that waits on it.
			d.noteExploreError(body.SessionID, runErr)
		}
		if runErr != nil && ctx.Err() == nil && (attempt.Final() || sessionworker.IsPermanent(runErr)) {
			// Taken first: what this gives back is the turn's own, not a later invite's.
			endedAt := time.Now()
			d.closeOwedResultAt(context.Background(), body.SessionID, body.TurnID, room.ResultFailed, runErr, endedAt)
		}
	}()
	// Again under the session lock: the owner may have started the turn
	// between the check above and this lock.
	if err := d.checkQueuedTurnOwner(ctx, cmd); err != nil {
		owner = false
		return err
	}
	// H6.3a: a search worker's turn that no live search owns (the gateway died
	// mid-search) is closed, never re-run.
	if stale, err := d.abandonStaleExplore(context.Background(), cmd, body.SessionID); stale {
		return err
	}
	runCtx, cancelRun := context.WithCancel(ctx)
	defer func() {
		cancelRun()
	}()

	var recorder *harnessEventRecorder
	var eventMu sync.Mutex
	preserveTurn := false
	// An isolated worker's turn takes its worktree's gate before it can write
	// (waiting for a commit that runs) and, when the turn is over (not parked on
	// an approval, not about to be retried), commits its changes to its branch. A
	// turn that was interrupted counts: its partial work is recorded too (the
	// commit does not run on the turn's cancelled context).
	// It is taken below, once the turn's terminal defer exists: a gate that
	// cannot be taken then fails the turn like any other error (retried while
	// attempts remain, closed with a terminal event on the last).
	var workerTurn *workerTurn
	defer func() {
		workerTurn.done(!(preserveTurn || (runErr != nil && !attempt.Final() && !sessionworker.IsPermanent(runErr))))
	}()
	defer func() {
		if preserveTurn || (runErr != nil && !attempt.Final() && !sessionworker.IsPermanent(runErr)) {
			return
		}
		eventMu.Lock()
		defer eventMu.Unlock()
		if recorder == nil {
			recorder = newHarnessEventRecorder(d.Events, body.SessionID, body.TurnID, "")
		}
		if err := d.ensureQueuedTurnTerminal(body, recorder); err != nil {
			runErr = errors.Join(runErr, err)
		}
	}()
	// An isolated worker's turn runs in its worktree: resolved again here, so a
	// command queued before the worktree existed or with a stale directory still
	// does. A worktree that is gone fails the turn, it does not fall back.
	workerDir, err := d.workerWorkDir(ctx, body.SessionID, body.WorkDir)
	if err != nil {
		return sessionworker.Permanent(err)
	}
	body.WorkDir = workerDir
	if workerTurn, err = d.beginWorkerTurn(body.SessionID); err != nil {
		return err
	}
	// Room deliveries may outlive close/delete or a budget transition. The
	// main chat also belongs to the room, so membership alone must never
	// reject a user's own turn (which may invite an agent to reopen it).
	if isRoomCommand(cmd) && d.Engine != nil && d.Engine.Room != nil {
		id, found, err := d.Engine.Room.RoomForSession(ctx, body.SessionID)
		if err != nil {
			return sessionworker.Permanent(err)
		}
		if found {
			rm, err := d.Engine.Room.Get(ctx, id)
			if err != nil || rm.Status != room.StatusOpen {
				if err == nil {
					err = fmt.Errorf("%w: %s (status=%s)", room.ErrRoomClosed, id, rm.Status)
				}
				recorder = newHarnessEventRecorder(d.Events, body.SessionID, body.TurnID, "")
				if terminal, readErr := d.Events.HasTerminalTurnEvent(ctx, body.SessionID, body.TurnID); readErr != nil {
					return readErr
				} else if !terminal {
					if writeErr := recorder.Fail(context.Background(), err); writeErr != nil {
						return writeErr
					}
				}
				return sessionworker.Permanent(err)
			}
		}
	}

	if d.Pending != nil {
		if _, err := d.Pending.Load(body.SessionID); err == nil {
			waiting, err := d.queuedTurnWaitingApproval(ctx, body.SessionID, body.TurnID)
			if err != nil {
				return err
			}
			if waiting {
				preserveTurn = true
				return nil
			}
		} else if !errors.Is(err, pending.ErrNotFound) {
			return err
		}
	}

	preApproved := append([]string(nil), body.PreApproved...)
	preApproved = append(preApproved, d.carriedSessionGrants(body.SessionID)...)
	req := engine.Request{
		SessionID: body.SessionID, TurnID: body.TurnID, AgentID: body.AgentID, AccountID: body.AccountID,
		WorkDir: body.WorkDir, Model: body.Model, PreApproved: preApproved,
		MaxTurns:              body.MaxTurns,
		InheritedApprovalMode: d.liveInheritedMode(ctx, cmd, body),
		// H6.3a: the gateway's own mark on the queued command, read once here and
		// carried by the request through Resolve, Build and the bridge.
		ExploreWorker: isExploreCommand(cmd),
		// H3.5a: and whether it is an internet search's, from the same origin.
		ExploreWeb: isExploreWebCommand(cmd),
	}
	agent, account, mode, err := d.Engine.Resolve(req)
	if err != nil {
		return err
	}
	// H6.3a: only a search worker's Claude process is told not to load CLAUDE.md
	// files (next to --setting-sources "" in the bridge's arguments).
	if d.Engine.ExploreWorker(req) && strings.EqualFold(account.Brand, "claude") {
		runCtx = callerenv.WithExtra(runCtx, exploreClaudeEnv()...)
	}
	if _, isBrand := roomParticipantBrandID(body.AgentID); isBrand && body.Model == "" {
		body.Model = account.Model
		req.Model = body.Model
	}
	// A main chat's sub-agent hands notices, files and pages to the person
	// through its own session log (H7.3e-1a), a group chat's participant
	// through the room (H7.3e-2a).
	delivery, err := d.subagentDelivery(ctx, body.SessionID, body.TurnID)
	if err != nil {
		return err
	}
	delivery.bind(&req, false)
	// An automation's room leaves notices with the tasks backend (H7.3e-3b).
	runNotices, err := d.taskRoomNotices(ctx, body.SessionID, body.TurnID)
	if err != nil {
		return err
	}
	runNotices.bind(&req, false)
	var graphRefresher interface {
		Refresh(context.Context, string) (knowledgegraph.Freshness, error)
	}
	// An internet search worker runs in an empty directory of its own and has no
	// project tool: there is no graph to refresh there.
	if candidate, ok := d.Engine.KnowledgeGraph.(interface {
		Refresh(context.Context, string) (knowledgegraph.Freshness, error)
	}); ok && !d.Engine.ExploreWebWorker(req) {
		graphRefresher = candidate
		if _, err := graphRefresher.Refresh(runCtx, body.WorkDir); err != nil {
			return fmt.Errorf("httpapi: pre-turn knowledge graph refresh: %w", err)
		}
	}

	var (
		turnDriver driver.Driver
		gate       *approval.Gate
		messages   []harness.Message
		workdir    = body.WorkDir
		closeTurn  = func() {}
		catalog    string
		// connectorWarning names the connectors the bridge starts without; it
		// is told once the turn's deliveries are open.
		connectorWarning string
	)
	switch mode {
	case agents.EngineNative:
		built, buildErr := d.Engine.Build(req)
		if buildErr != nil {
			return buildErr
		}
		turnDriver, err = driver.NewNative(built.Loop)
		gate, workdir = built.Gate, built.WorkDir
		messages, err = d.Conversations.Load(body.SessionID)
		if errors.Is(err, conversation.ErrNotFound) {
			messages, err = nil, nil
		}
	case agents.EngineCLI, agents.EngineBridge:
		if d.Router == nil {
			return errors.New("httpapi: CLI driver router yapılandırılmamış")
		}
		// EngineCLI queued turns are bridged as well, so the built-in tool
		// allow-list (--tools "") covers them on purpose: they run on Amadeus
		// MCP tools and nothing in them relies on a CLI built-in (H2.9b-0).
		var args []string
		req.ConnectorWarning = func(line string) { connectorWarning = line }
		args, gate, closeTurn, err = startHarnessBridge(runCtx, d.Engine, req, account.Brand)
		catalog = d.Engine.BridgeSkillCatalog(req)
		if err == nil {
			switch strings.ToLower(account.Brand) {
			case "claude":
				turnDriver, err = driver.NewClaudeCode(d.Router, args...)
			case "codex":
				turnDriver, err = driver.NewCodex(d.Router, args...)
			case agyacp.Brand:
				turnDriver, err = driver.NewAntigravity(d.Router, args...)
			default:
				err = fmt.Errorf("httpapi: %q markası için CLI driver yok", account.Brand)
			}
		}
	default:
		err = fmt.Errorf("httpapi: bilinmeyen engine %q", mode)
	}
	if err != nil {
		return err
	}
	defer closeTurn()
	if req.InheritedApprovalMode != "" && gate != nil {
		detachInherited := d.Broker.AttachInheritedGate(body.SessionID, gate)
		defer detachInherited()
		if afterInheritedGateAttach != nil {
			afterInheritedGateAttach(body.SessionID)
		}
		// A withdrawal between the check above and the attach reached nobody.
		if d.liveInheritedMode(ctx, cmd, body) == "" {
			gate.RevokeInherited()
		}
	}
	if mode == agents.EngineCLI || mode == agents.EngineBridge {
		var budget *turnbudget.Budget
		runCtx, budget = turnbudget.New(runCtx)
		defer budget.Close()
		detachBudget := d.Broker.AttachBudget(body.SessionID, budget)
		defer detachBudget()
	}
	providerSessionID, providerAccountID, err := d.Events.LatestProviderSession(ctx, body.SessionID)
	if err != nil {
		return err
	}
	providerSessionID = roomProviderSessionForAccount(providerSessionID, providerAccountID, account.ID)
	dispatched, err := dispatchHarnessTurn(runCtx, d.Events, cmd.Type, body)
	if errors.Is(err, sessionlog.ErrTurnConflict) {
		// Only a command queued before turn ids were held per command gets
		// here (enqueue now rejects it). The turn is another command's: write
		// nothing under it, and do not retry.
		preserveTurn = true
		return sessionworker.Permanent(err)
	}
	if err != nil {
		return err
	}
	if dispatched.Replayed {
		terminal, err := d.Events.HasTerminalTurnEvent(ctx, body.SessionID, body.TurnID)
		if err != nil {
			return err
		}
		waiting, err := d.queuedTurnWaitingApproval(ctx, body.SessionID, body.TurnID)
		if err != nil {
			return err
		}
		if terminal || waiting {
			preserveTurn = true
			if terminal {
				// The first run may have died before it settled the result it owed.
				d.settleCompletedReplay(ctx, body.SessionID, body.TurnID)
			}
			return nil
		}
	}
	recorder = newHarnessEventRecorder(d.Events, body.SessionID, body.TurnID, account.ID)
	recorder.deferFailure = !attempt.Final()
	// N39: the saved conversation already holds this turn. An earlier attempt
	// saved it and never wrote turn.completed (the process died in between,
	// or that write failed). Its prompt, absorbed steers and answer are all
	// in, and their events are in the log; running again would hand the
	// model the prompt a second time and redo finished work. Only the
	// missing end is written. A native conversation is saved only after its
	// Run returned without an error, so what is saved is a whole Run, never
	// half of one. Steers still queued stay queued and become the next turn.
	//
	// Only for a replay of this same command (its turn.started is already
	// in the log). The turn and its saved messages are this command's alone:
	// no other command of the session can hold its turn id
	// (sessionlog.ErrTurnConflict at enqueue and dispatch).
	if mode == agents.EngineNative && dispatched.Replayed && harness.HasTurn(messages, body.TurnID) {
		// The saved conversation keeps how the Run ended (harness.TurnEnd):
		// its done event, or the error a Run that stopped at the turn limit
		// reported, and its cost. The same event goes through the recorder
		// and the same cost to the room as they would have, so this attempt
		// ends the turn the way an uninterrupted one with the same retry
		// budget would. A conversation saved without it (before it existed,
		// or a compaction that dropped it) ends with an empty done, at no
		// cost.
		var cost *float64
		switch end := harness.TurnEndOf(messages, body.TurnID); {
		case end == nil:
			recorder.doneEvent = router.StreamEvent{Type: "done"}
		case end.Stop != "":
			if err := recorder.Record(ctx, router.StreamEvent{Type: "error", Message: end.Stop}); err != nil {
				return err
			}
			cost = end.CostUSD
		default:
			if err := recorder.Record(ctx, end.DoneEvent()); err != nil {
				return err
			}
			cost = end.CostUSD
		}
		if err := recorder.Complete(ctx); err != nil {
			return err
		}
		d.recordRoomTurnUsage(ctx, body.SessionID, body.TurnID, cost)
		d.rememberSessionGrants(body.SessionID, gate.SessionGrants())
		return nil
	}
	d.registerTurn(body.TurnID, cancelRun)
	runCtx = d.resourceContext(runCtx, body.SessionID, body.TurnID)
	registered = true
	defer d.unregisterTurn(body.TurnID)
	// onEvent has two genuinely concurrent callers, not one sequential
	// stream: turnDriver.Run's own stdout-reading goroutine, and the
	// Broker's attached callback below, invoked from whatever goroutine is
	// handling the CLI's own tools/call HTTP request to the loopback MCP
	// bridge (internal/mcpserver's own request goroutine) at the moment
	// Gate.Evaluate needs to ask a human. Nothing orders those two relative
	// to each other - the CLI can still be emitting stdout events (or the
	// gateway still parsing them) at the exact moment its own subprocess's
	// separate outbound HTTP call reaches the approval broker. Found as a
	// real, reproducible data race (not just on eventErr - recorder itself
	// has unsynchronized mutable state, e.g. its strings.Builder) via `go
	// test -race` on TestQueuedCLIDriversApprovalInterruptAndReplay.
	// serializing every call through this mutex is what makes both eventErr
	// and recorder.Record safe to use from either caller.
	var eventErr error
	onEvent := func(ev router.StreamEvent) {
		// A search worker's turn that ends on a limit or a refused credential is
		// told to the Explore call that waits on it (H6.3a).
		d.noteExploreEvent(body.SessionID, ev)
		// A bridge CLI that compacted its own conversation may no longer
		// remember what it read through the bridge (H2.7a, N22): the read
		// record of this session is dropped, so Edit/Write ask for a Read.
		// The native loop does the same itself through its compaction hook.
		if ev.Type == "compact" && mode != agents.EngineNative {
			d.Engine.ForgetSessionFiles(body.SessionID)
		}
		// Withdraw before the result is recorded (outside eventMu: the
		// withdrawal notice comes back through onEvent and lands first).
		if mode != agents.EngineNative {
			withdrawAbandonedApproval(d.Broker, body.SessionID, ev)
			beforeBridgeEventPublished(ev)
			ev = maskBridgeNoticeUse(ev)
		}
		eventMu.Lock()
		defer eventMu.Unlock()
		if eventErr == nil {
			eventErr = recorder.Record(ctx, ev)
			// A failed journal cannot leave a worker parked on an unrecorded card.
			if eventErr != nil {
				cancelRun()
			}
		}
	}
	readEventErr := func() error {
		eventMu.Lock()
		defer eventMu.Unlock()
		return eventErr
	}
	// recordUnderLock runs fn (always a recorder.* call) holding the same
	// eventMu onEvent does. Needed for every recorder access after
	// turnDriver.Run returns, not just the eventErr read above - recorder
	// itself (assistant strings.Builder, completed/failed bools, toolID)
	// is exactly as unsynchronized as eventErr was, and a lingering broker
	// callback (interrupted mid-onEvent when the run's context was
	// cancelled) can still be touching it at this exact moment.
	recordUnderLock := func(fn func() error) error {
		eventMu.Lock()
		defer eventMu.Unlock()
		return fn()
	}
	// Steers written while a native turn runs join it at its next boundary
	// (H2.8a). A Claude CLI or bridge turn is fed through its running
	// process instead (H2.8b, cliTurnInput). A Codex turn gets neither: its
	// steers stay queued and run as the next turn, as before.
	var pendingInput harness.PendingInputSource
	var cliInput *cliTurnInput
	var turnInput *router.TurnInput
	switch {
	case mode == agents.EngineNative:
		prior, err := d.Events.AbsorbedSteers(ctx, body.SessionID, body.TurnID)
		if err != nil {
			return err
		}
		anchor := attempt.Claim
		pendingInput = d.nativePendingInput(body, &anchor, prior, &eventMu, &recorder)
	case strings.EqualFold(account.Brand, "claude"):
		prior, err := d.Events.AbsorbedSteers(ctx, body.SessionID, body.TurnID)
		if err != nil {
			return err
		}
		anchor := attempt.Claim
		cliInput = d.startCLITurnInput(runCtx, body, &anchor, prior, &eventMu, &recorder)
		turnInput = cliInput.input
		defer func() {
			if cliInput != nil {
				cliInput.close()
			}
		}()
	}
	// A bridge approval lives only as long as the CLI's tool call; when the
	// CLI drops the call the card is closed in the log. A native one is on
	// disk and stays answerable, so it is left alone, unless its own time was
	// over (a delivery's, deliveryAskTimeout).
	withdrawn := func(request approval.Request) {
		if mode != agents.EngineNative || request.Expired() {
			onEvent(approvalWithdrawnEvent(request))
		}
	}
	detach := d.Broker.AttachWithWithdrawals(body.SessionID, func(request approval.Request) {
		onEvent(approvalEvent(request))
	}, withdrawn)
	defer detach()
	turnCtx := runCtx
	if mode != agents.EngineNative && strings.EqualFold(account.Brand, "codex") {
		turnCtx = router.WithCodexCallWatch(runCtx, codexCallWatch(d.Broker, body.SessionID))
	}
	// The turn's deliveries go into its log while it runs, and only then: the
	// outlet is closed before anything ends the turn below. One that cannot be
	// kept fails its call, not the turn.
	closeDeliveries := delivery.open(func(ev router.StreamEvent) error {
		eventMu.Lock()
		defer eventMu.Unlock()
		if eventErr != nil {
			return eventErr
		}
		return recorder.Record(ctx, ev)
	})
	defer closeDeliveries()
	closeNotices := runNotices.open(turnCtx)
	defer closeNotices()
	if connectorWarning != "" {
		tellConnectorWarning(turnCtx, req, delivery, connectorWarning)
	}
	result, runErr := turnDriver.Run(turnCtx, driver.Turn{
		SessionID: body.SessionID, TurnID: body.TurnID, AgentID: agent.ID,
		AccountID: account.ID, Brand: account.Brand,
		WorkDir: workdir, Prompt: body.Prompt, Model: body.Model,
		ProviderSessionID: providerSessionID, Messages: messages,
		SkipMCPSkillIDs: mediatedSkillIDs(d.Engine, agent.ID, account.Brand),
		SkillCatalog:    catalog,
		PendingInput:    pendingInput,
		Input:           turnInput,
		ReceiptLink:     d.subagentReceiptLink(ctx, body.SessionID, body.TurnID),
	}, onEvent)
	closeDeliveries()
	closeNotices()
	turnEndedAt := time.Now()
	settleInput := cliInput
	if cliInput != nil {
		// The process is gone: nothing more can be handed to it.
		cliInput.close()
		cliInput = nil
	}
	if graphRefresher != nil && runCtx.Err() == nil {
		if _, refreshErr := graphRefresher.Refresh(runCtx, body.WorkDir); refreshErr != nil {
			log.Printf("httpapi: %s tur sonrası bilgi grafiği yenilenemedi: %v", body.TurnID, refreshErr)
		}
	}
	// detach() hasn't run yet (still deferred) - a slow/lingering broker
	// callback could in principle still be inside onEvent right now, so this
	// reads through the same mutex as every write, into a fresh local
	// (never assigned back into the shared eventErr - writing the snapshot
	// back would itself be an unguarded write racing the very callback this
	// is guarding against).
	finalEventErr := readEventErr()
	if finalEventErr != nil {
		runErr = finalEventErr
	}
	runErr = queuedTurnError(runCtx, runErr)
	if errors.Is(runErr, turnbudget.ErrTimeout) {
		_ = recordUnderLock(func() error { recorder.deferFailure = false; return nil })
	}
	if runErr != nil {
		if errors.Is(runErr, context.Canceled) && d.takeInterrupted(body.TurnID) {
			_ = d.Pending.Delete(body.SessionID)
			d.closeOwedResultAt(context.Background(), body.SessionID, body.TurnID, room.ResultInterrupted, nil, turnEndedAt)
			reason := d.takeInterruptReason(body.TurnID)
			return recordUnderLock(func() error { return recorder.InterruptBecause(context.Background(), reason) })
		}
		if _, pendingErr := d.Pending.Load(body.SessionID); pendingErr == nil && errors.Is(runErr, context.Canceled) {
			return nil
		}
		_ = recordUnderLock(func() error {
			if !recorder.Terminal() && finalEventErr == nil {
				return recorder.Fail(context.Background(), runErr)
			}
			return nil
		})
		// OA-10 (2026-09-13 audit): only a FINAL attempt is genuinely
		// terminal - sessionworker retries a non-final one, and counting it
		// here too would charge the room for an attempt that is about to
		// run again. Deliberately not recorded on the Interrupt path above:
		// an interrupted turn is paused pending a human, not done - it
		// resumes as the SAME logical turn, and counting it now would
		// double-count once it eventually completes.
		if attempt.Final() || sessionworker.IsPermanent(runErr) {
			d.recordRoomTurnUsage(ctx, body.SessionID, body.TurnID, result.CostUSD)
		}
		return runErr
	}
	if mode == agents.EngineNative {
		if err := d.Conversations.Save(body.SessionID, result.Messages); err != nil {
			_ = recordUnderLock(func() error { return recorder.Fail(context.Background(), err) })
			return err
		}
		if afterNativeConversationSave != nil {
			if err := afterNativeConversationSave(body.TurnID); err != nil {
				return err
			}
		}
	}
	if settleInput != nil {
		// Before turn.completed: a message the CLI never acted on goes back
		// to the queue and runs as the next turn, which the worker claims
		// only after this one is done.
		if err := d.settleCLITurnInput(ctx, settleInput); err != nil {
			_ = recordUnderLock(func() error { return recorder.Fail(context.Background(), err) })
			return err
		}
	}
	if err := recordUnderLock(func() error { return recorder.Complete(ctx) }); err != nil {
		return err
	}
	// OA-10: this session's own room, if any, gets this turn attributed to
	// its running totals - AFTER recorder.Complete durably marks the turn
	// completed, so a replay of this exact command is already caught by the
	// dispatchHarnessTurn/projection-status guard above and never reaches
	// here a second time.
	d.recordRoomTurnUsage(ctx, body.SessionID, body.TurnID, result.CostUSD)
	// H6.1a: an agent that owes a structured result and ended its turn
	// without returning it is asked once more, then closed as failed.
	d.settleOwedResult(ctx, body.SessionID, body.TurnID)
	d.rememberSessionGrants(body.SessionID, gate.SessionGrants())
	return nil
}

// queuedTurnError preserves the cancellation cause even if a transport wraps it.
func queuedTurnError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if cause := turnbudget.Error(ctx); errors.Is(cause, turnbudget.ErrTimeout) {
		return sessionworker.Permanent(cause)
	}
	if errors.Is(err, turnbudget.ErrTimeout) {
		return sessionworker.Permanent(err)
	}
	return err
}

// ensureQueuedTurnTerminal only closes commands that will not be retried.
// Durable history, rather than this attempt's recorder, also covers replays.
func (d *HarnessDeps) ensureQueuedTurnTerminal(body harnessStreamRequest, recorder *harnessEventRecorder) error {
	if recorder.Terminal() {
		return nil
	}
	ctx := context.Background()

	_, started, err := d.Events.TurnStartedAt(ctx, body.SessionID, body.TurnID)
	if err != nil || !started {
		return err
	}
	terminal, err := d.Events.HasTerminalTurnEvent(ctx, body.SessionID, body.TurnID)
	if err != nil || terminal {
		return err
	}
	waiting, err := d.queuedTurnWaitingApproval(ctx, body.SessionID, body.TurnID)
	if err != nil || waiting {
		return err
	}
	recorder.deferFailure = false
	return recorder.Fail(ctx, errors.New("tur sonuçsuz kapandı"))
}

// Only this turn's durable approval events may preserve a replay. A session-wide
// counter includes older cards and cannot establish ownership.
func (d *HarnessDeps) queuedTurnWaitingApproval(ctx context.Context, sessionID, turnID string) (bool, error) {
	approvals, err := d.Events.PendingApprovalEvents(ctx, sessionID)
	if err != nil {
		return false, err
	}
	for _, ev := range approvals {
		if ev.TurnID == turnID {
			return true, nil
		}
	}
	if d.Pending != nil {
		paused, err := d.Pending.Load(sessionID)
		if err == nil {
			for _, ev := range approvals {
				if ev.ItemID == paused.ApprovalID {
					return ev.TurnID == turnID, nil
				}
			}
			// Legacy files predate turn ids. A single durable start establishes
			// ownership; after any later turn starts the file is ambiguous.
			p, err := d.Events.ReadProjection(ctx, sessionID)
			return len(approvals) == 0 && p.Turns == 1 && p.ActiveTurnID == turnID, err
		}
		if !errors.Is(err, pending.ErrNotFound) {
			return false, err
		}
	}
	return false, nil
}

func dispatchHarnessTurn(ctx context.Context, store *sessionlog.Store, commandType string, body harnessStreamRequest) (sessionlog.DispatchResult, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return sessionlog.DispatchResult{}, err
	}
	planned := []sessionlog.Event{
		{SessionID: body.SessionID, Type: sessionlog.TurnStarted, TurnID: body.TurnID},
		{SessionID: body.SessionID, Type: sessionlog.UserMessage, TurnID: body.TurnID,
			ActorKind: sessionlog.ActorClient, ActorID: body.AgentID,
			Payload: mustJSON(map[string]any{"content": body.Prompt})},
	}
	if _, projectionErr := store.ReadProjection(ctx, body.SessionID); errors.Is(projectionErr, sessionlog.ErrNotFound) {
		planned = append([]sessionlog.Event{{SessionID: body.SessionID, Type: sessionlog.SessionCreated}}, planned...)
	} else if projectionErr != nil {
		return sessionlog.DispatchResult{}, projectionErr
	}
	return store.Dispatch(ctx, sessionlog.Command{
		ID: body.CommandID, SessionID: body.SessionID, Type: commandType,
		ActorKind: sessionlog.ActorClient, ActorID: body.AgentID,
		Origin: mustJSON(map[string]any{"transport": "http"}), Payload: payload,
	}, planned)
}

// handleHarnessStream runs one turn of the native engine, streaming
// router.StreamEvent as NDJSON - the same wire shape POST /v1/chat/stream
// already produces, so the dashboard's transcript reducer renders a native
// session with no change (the one new event type, approval_request, is
// additive).
func handleHarnessStream(w http.ResponseWriter, req *http.Request, deps *HarnessDeps, allowedWorkdirRoots []string) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	if !deps.ready() {
		writeError(w, http.StatusServiceUnavailable, "harness yapılandırılmamış")
		return
	}

	var body harnessStreamRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if rejectHarnessAttachments(w, body) {
		return
	}
	if body.Prompt == "" {
		writeError(w, http.StatusBadRequest, "prompt is required")
		return
	}
	if body.SessionID == "" {
		// Required rather than generated: the session id is what an approval
		// decision and a resumed run are addressed to, so the caller has to
		// know it before the first event arrives.
		writeError(w, http.StatusBadRequest, "session_id is required")
		return
	}
	if body.WorkDir == "" {
		writeError(w, http.StatusBadRequest, "workdir is required")
		return
	}
	workerDir, err := deps.workerWorkDir(req.Context(), body.SessionID, body.WorkDir)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	validatedWorkDir, err := validateWorkdir(workerDir, allowedWorkdirRoots)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	body.WorkDir = validatedWorkDir
	if body.CommandID == "" {
		body.CommandID = sessionlog.NewID()
	}
	if body.TurnID == "" {
		body.TurnID = sessionlog.NewID()
	}
	if !deps.startSession(body.SessionID) {
		writeError(w, http.StatusConflict, "bu session_id zaten çalışıyor: "+body.SessionID)
		return
	}
	// finishSession is this function's responsibility on every early-return
	// path below. Once the run is actually launched as a detached goroutine
	// (Amadeus#27 6a-5b), that goroutine's own defer takes over releasing the
	// single-flight lock - it must not fire here AND there, since the
	// goroutine can still be running long after this function returns (a
	// client disconnect no longer stops it, which is the entire point).
	handedOff := false
	defer func() {
		if !handedOff {
			deps.finishSession(body.SessionID)
		}
	}()

	messages, err := deps.Conversations.Load(body.SessionID)
	if errors.Is(err, conversation.ErrNotFound) {
		messages = nil
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	preApproved := append([]string(nil), body.PreApproved...)
	preApproved = append(preApproved, deps.carriedSessionGrants(body.SessionID)...)

	built, err := deps.Engine.Build(engine.Request{
		SessionID:   body.SessionID,
		TurnID:      body.TurnID,
		AgentID:     body.AgentID,
		AccountID:   body.AccountID,
		WorkDir:     body.WorkDir,
		Model:       body.Model,
		PreApproved: preApproved,
		MaxTurns:    body.MaxTurns,
	})
	if err != nil {
		// Assembly failures are all caller-fixable: an unknown agent, an
		// inactive account, an agent on the wrong engine, a missing secret.
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported by this response writer")
		return
	}

	dispatched, err := dispatchHarnessTurn(req.Context(), deps.Events, "turn.start", body)
	if errors.Is(err, sessionlog.ErrTurnConflict) {
		writeError(w, http.StatusConflict, harnessTurnConflictMessage)
		return
	}
	if errors.Is(err, sessionlog.ErrCommandConflict) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("X-Amadeus-Command-ID", body.CommandID)
	w.Header().Set("X-Amadeus-Turn-ID", body.TurnID)
	if dispatched.Replayed {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("X-Amadeus-Command-Replayed", "true")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(router.StreamEvent{Type: "done"})
		flusher.Flush()
		return
	}

	// Headers are written on the first event, exactly like handleChatStream:
	// until then a failure is still a real HTTP status, after it the only
	// place left to report one is an NDJSON error line.
	headerWritten := false
	enc := json.NewEncoder(w)

	// The run itself is detached from req.Context() on purpose (Amadeus#27
	// 6a-5b): a client that closes its tab or loses its connection must not
	// kill a turn already in progress - the same guarantee the approval-resume
	// path (resumeSession, below) already has, and the literal complaint
	// TASKS.md Faz 8 #4 names ("laptop kapanınca tur ölür, telefondan devam
	// ettirilemez"). liveEvents carries events to THIS request's writer only
	// as long as it is still attached; the durable record (recorder.Record,
	// Conversations.Save, recorder.Complete/Fail) happens in the goroutine
	// unconditionally, the same way it always has for a connected client.
	// registerTurn/unregisterTurn replaces "close the tab" as this path's own
	// way to stop a turn early - handleHarnessInterrupt is now this path's
	// interrupt mechanism too, not just the queued-worker and resume paths'.
	liveEvents := make(chan router.StreamEvent, harnessStreamLiveEventBuffer)
	outcome := make(chan error, 1)
	handedOff = true
	go func() {
		// Declared first so it runs LAST (defers unwind LIFO): the reader
		// below must only see the turn as "over" once every cleanup step -
		// finishSession included - has actually happened. Getting this order
		// backwards would let a client's very next request for this same
		// session_id race the old turn's own cleanup (409 "already running"
		// on a session that, from the client's side, just finished).
		//
		// It also recovers a panic. Before 6a-5b the run happened directly on
		// the request's own goroutine, so net/http's per-connection recover
		// (http: panic serving) contained a panic to that one request. A bare
		// `go func(){}()` has no such safety net - an unrecovered panic here
		// would crash the whole gateway process, taking every OTHER session
		// down with it, which is a strictly worse failure than the one this
		// change fixes. Recovering here still lets every deferred cleanup
		// below (detach, unregisterTurn, cancelRun, finishSession) run first,
		// since defers unwind regardless of a panic in flight - recover()
		// only has to happen before THIS defer's own body reads finalErr.
		var finalErr error
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("httpapi: handleHarnessStream turu panikledi (session=%s turn=%s): %v\n%s",
					body.SessionID, body.TurnID, rec, debug.Stack())
				finalErr = fmt.Errorf("internal error: %v", rec)
			}
			close(liveEvents)
			outcome <- finalErr
		}()
		defer deps.finishSession(body.SessionID)
		// An isolated worker's streamed turn holds its worktree's gate and ends
		// with a commit, whether it succeeded, failed or was interrupted.
		runCtx, cancelRun := context.WithCancel(context.Background())
		defer cancelRun()
		deps.registerTurn(body.TurnID, cancelRun)
		runCtx = deps.resourceContext(runCtx, body.SessionID, body.TurnID)
		defer deps.unregisterTurn(body.TurnID)

		recorder := newHarnessEventRecorder(deps.Events, body.SessionID, body.TurnID, built.Account.ID)
		workerTurn, gateErr := deps.beginWorkerTurn(body.SessionID)
		if gateErr != nil {
			// The turn is already on record: close it, or the session would
			// stay on an active turn that never ran.
			if failErr := recorder.Fail(context.Background(), gateErr); failErr != nil {
				gateErr = errors.Join(gateErr, failErr)
			}
			finalErr = gateErr
			return
		}
		defer workerTurn.done(true)
		// onEvent has two concurrent callers (the loop's own goroutine and the
		// Broker's attached callback), so eventErr and every recorder access go
		// through eventMu - same pattern as executeQueuedTurn. The lock covers
		// only the record step: the blocking liveEvents send below must never
		// run under it, or a slow client would stall the other caller and the
		// post-Run reads.
		var eventMu sync.Mutex
		var eventErr error
		recordEvent := func(ev router.StreamEvent) bool {
			eventMu.Lock()
			defer eventMu.Unlock()
			if eventErr != nil {
				return false
			}
			// context.Background(), not runCtx: an interrupt (registerTurn's
			// cancel) or a recorder.Record failure both cancel runCtx as the
			// signal to stop the RUN - recording the resulting event (an
			// interrupted turn still gets an event) must not itself fail
			// just because that same cancellation already fired.
			eventErr = recorder.Record(context.Background(), ev)
			if eventErr != nil {
				cancelRun()
				return false
			}
			return true
		}
		onEvent := func(ev router.StreamEvent) {
			if !recordEvent(ev) {
				return
			}
			// Blocking send, not drop-if-full: a connected-but-slow client
			// must get the same backpressure the old synchronous encode+
			// flush gave it for free (no event, notably the final "done",
			// may be silently lost just because the client took a moment to
			// read). req.Context().Done() is the one thing that lets this
			// stop waiting - a gone client must not stall the run itself,
			// which is the entire point of 6a-5b. Reading req.Context() here
			// is read-only status, never used to cancel runCtx.
			select {
			case liveEvents <- ev:
			case <-req.Context().Done():
			}
		}

		// Attaching before the run starts is what makes an approval appear in
		// this transcript instead of only in the pending listing.
		detach := deps.Broker.Attach(body.SessionID, func(r approval.Request) {
			onEvent(approvalEvent(r))
		})
		defer detach()

		// Same mid-turn steers as a queued native turn (H2.8a). This turn has
		// no inbox command to anchor to and is never retried, so there is
		// nothing earlier to hand back.
		recorderRef := recorder
		result, err := built.Loop.Run(runCtx, harness.RunRequest{
			SessionID:    body.SessionID,
			AgentID:      built.Agent.ID,
			AccountID:    built.Account.ID,
			Brand:        built.Account.Brand,
			WorkDir:      built.WorkDir,
			Prompt:       body.Prompt,
			Messages:     messages,
			PendingInput: deps.nativePendingInput(body, nil, nil, &eventMu, &recorderRef),
			TurnID:       body.TurnID,
		}, onEvent)
		// A lingering broker callback may still be inside recordEvent, so
		// the eventErr read and every recorder call below take eventMu.
		eventMu.Lock()
		finalEventErr := eventErr
		eventMu.Unlock()
		if finalEventErr != nil {
			err = finalEventErr
		}
		if err == nil {
			err = deps.Conversations.Save(body.SessionID, result.Messages)
		}
		eventMu.Lock()
		if err == nil {
			err = recorder.Complete(context.Background())
		} else if !recorder.Terminal() && finalEventErr == nil {
			_ = recorder.Fail(context.Background(), err)
		}
		eventMu.Unlock()
		if err == nil {
			deps.rememberSessionGrants(body.SessionID, built.Gate.SessionGrants())
		}
		finalErr = err
	}()

	for {
		select {
		case ev, ok := <-liveEvents:
			if !ok {
				err := <-outcome
				if err == nil {
					return
				}
				if !headerWritten && !errors.Is(err, context.Canceled) {
					writeError(w, http.StatusInternalServerError, err.Error())
					return
				}
				// A turn stopped before its first event is still a stream
				// that ends on its error event: the loop says nothing of
				// its own on a stop, as it said nothing between calls.
				if !headerWritten {
					w.Header().Set("Content-Type", "application/x-ndjson")
					w.WriteHeader(http.StatusOK)
					headerWritten = true
				}
				_ = enc.Encode(router.StreamEvent{Type: "error", Message: err.Error()})
				flusher.Flush()
				return
			}
			if !headerWritten {
				w.Header().Set("Content-Type", "application/x-ndjson")
				w.WriteHeader(http.StatusOK)
				headerWritten = true
			}
			_ = enc.Encode(ev)
			flusher.Flush()
		case <-req.Context().Done():
			// The client is gone. The goroutine above keeps running to
			// completion regardless - there is nothing left to write to.
			return
		}
	}
}

type harnessEventRecorder struct {
	store             *sessionlog.Store
	sessionID, turnID string
	providerID        string
	// pendingToolItems maps one tool call's own CallID (router.StreamEvent.
	// CallID - Claude's tool_use id / Codex's item id / the native loop's
	// ToolCall.ID) to the sessionlog item id its ToolCalled event was
	// recorded under. OA-09 (2026-09-13 audit): a single mutable toolID
	// field here used to cross-wire a tool_result onto whichever tool_use
	// happened to be recorded most recently, the instant two calls were ever
	// in flight at once - live evidence was a Bash timeout's result landing
	// on a concurrent Penpot call's item. Keyed by CallID, a result is
	// matched to the exact call it answers no matter how many are
	// outstanding. The "" key is the fallback bucket for a tool_use whose
	// CallID is empty (should not happen post-fix, but a stream that omits
	// it is no worse off than this recorder's old single-slot behavior).
	pendingToolItems map[string]string
	assistant        strings.Builder
	skipNextToolUse  bool
	doneEvent        router.StreamEvent
	// deferFailure suppresses a terminal event while the durable worker still
	// has retry budget. The final attempt records the one canonical failure.
	deferFailure      bool
	completed, failed bool
}

func newHarnessEventRecorder(store *sessionlog.Store, sessionID, turnID, providerID string) *harnessEventRecorder {
	return &harnessEventRecorder{store: store, sessionID: sessionID, turnID: turnID, providerID: providerID}
}

func (r *harnessEventRecorder) Record(ctx context.Context, ev router.StreamEvent) error {
	// What the model hands to the person (H7.3e-1a): its call succeeds only if
	// the event is kept, so one that is not is an error, never dropped.
	switch typ := sessionlog.Type(ev.Type); typ {
	case sessionlog.UserNotice, sessionlog.UserFile, sessionlog.UserArtifact:
		if r.Terminal() {
			return errNoticeNoTurn
		}
		if err := r.flushAssistant(ctx); err != nil {
			return err
		}
		return r.append(ctx, typ, ev.NoticeID, ev)
	}
	if r.completed || r.failed {
		return nil
	}
	switch ev.Type {
	case "text":
		r.assistant.WriteString(ev.Delta)
		return nil
	case "provider_retry":
		// The native loop is resending a request that failed transiently;
		// text buffered since it began belongs to the discarded attempt and
		// is not in the conversation the loop keeps. Not flushed, dropped.
		r.assistant.Reset()
		return nil
	case "tool_use":
		if r.skipNextToolUse {
			r.skipNextToolUse = false
			return nil
		}
		if err := r.flushAssistant(ctx); err != nil {
			return err
		}
		itemID := sessionlog.NewID()
		if r.pendingToolItems == nil {
			r.pendingToolItems = make(map[string]string)
		}
		r.pendingToolItems[ev.CallID] = itemID
		return r.append(ctx, sessionlog.ToolCalled, itemID, ev)
	case "approval_request":
		return r.append(ctx, sessionlog.ApprovalAsked, ev.ApprovalID, ev)
	case string(sessionlog.ApprovalDecided):
		// Only the withdrawal notice reaches the recorder; a human decision is
		// written by the decision handler itself.
		if ev.Decision != approvalCanceledDecision || ev.ApprovalID == "" {
			return nil
		}
		reason := approvalWithdrawnReason
		if ev.Code == approvalExpiredReason {
			reason = approvalExpiredReason
		}
		return r.append(ctx, sessionlog.ApprovalDecided, ev.ApprovalID, map[string]string{
			"decision": approvalCanceledDecision, "reason": reason,
		})
	case "waiting_account":
		// Amadeus#27 1b: no itemID (not a tool call/approval) and no
		// flushAssistant first - runWithAccountWait only ever waits before
		// any candidate has sent a single event for this turn (see
		// router.awaitAccountRecovery's own doc comment), so r.assistant is
		// still empty here regardless.
		return r.append(ctx, sessionlog.TurnWaiting, "", ev)
	case "compact":
		// The native loop compacted the conversation (H2.7a). Text streamed
		// so far is a finished block; the marker follows it in order.
		// "compacting" is transient and not kept, like the journal does.
		if err := r.flushAssistant(ctx); err != nil {
			return err
		}
		return r.append(ctx, sessionlog.ContextCompacted, "", ev)
	case "user_message":
		// A steer joined the running turn (H2.8a). Its user.message event
		// was written by the transaction that absorbed it
		// (sessionlog.AbsorbQueuedSteers), after the text streamed so far
		// had been flushed; recording it here would write it twice.
		return r.flushAssistant(ctx)
	case "tool_result":
		itemID := r.pendingToolItems[ev.CallID]
		delete(r.pendingToolItems, ev.CallID)
		return r.append(ctx, sessionlog.ToolCompleted, itemID, ev)
	case "done":
		r.doneEvent = ev
		return r.flushAssistant(ctx)
	case "error":
		if err := r.flushAssistant(ctx); err != nil {
			return err
		}
		if r.deferFailure {
			return nil
		}
		if err := r.append(ctx, sessionlog.TurnFailed, "", ev); err != nil {
			return err
		}
		r.failed = true
		return nil
	default:
		return nil
	}
}

func (r *harnessEventRecorder) Complete(ctx context.Context) error {
	if r.completed || r.failed {
		return nil
	}
	if err := r.append(ctx, sessionlog.TurnCompleted, "", r.doneEvent); err != nil {
		return err
	}
	r.completed = true
	return nil
}

func (r *harnessEventRecorder) Interrupt(ctx context.Context) error {
	return r.InterruptBecause(ctx, "")
}

// InterruptBecause is Interrupt with the stopper's own reason in the log; ""
// says what a person's stop always said.
func (r *harnessEventRecorder) InterruptBecause(ctx context.Context, reason string) error {
	if r.completed || r.failed {
		return nil
	}
	if err := r.flushAssistant(ctx); err != nil {
		return err
	}
	if reason == "" {
		reason = "tur kullanıcı tarafından durduruldu"
	}
	if err := r.append(ctx, sessionlog.TurnInterrupted, "", map[string]any{"message": reason}); err != nil {
		return err
	}
	r.failed = true
	return nil
}

func handleHarnessInterrupt(w http.ResponseWriter, req *http.Request, deps *HarnessDeps) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	if deps == nil || deps.Events == nil {
		writeError(w, http.StatusServiceUnavailable, "harness yapılandırılmamış")
		return
	}
	turnID := req.PathValue("turn_id")
	if turnID == "" {
		writeError(w, http.StatusBadRequest, "turn_id is required")
		return
	}
	cancelQueued := req.URL.Query().Get("cancel_queued") == "1"
	interrupted, cancelledQueued, err := interruptHarnessTurn(req.Context(), deps, turnID, cancelQueued)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !interrupted && cancelledQueued == 0 {
		writeError(w, http.StatusConflict, "tur çalışmıyor: "+turnID)
		return
	}
	response := map[string]any{"turn_id": turnID, "status": "interrupt_requested"}
	if cancelQueued {
		response["cancelled_queued"] = cancelledQueued
	}
	writeJSON(w, http.StatusAccepted, response)
}

func interruptHarnessTurn(ctx context.Context, deps *HarnessDeps, turnID string, cancelQueued bool) (bool, int, error) {
	if !cancelQueued {
		interrupted, err := deps.interruptOrDeferTurn(ctx, turnID)
		return interrupted, 0, err
	}
	sessionID, found, err := deps.Events.SessionForTurn(ctx, turnID)
	if err != nil {
		return false, 0, err
	}
	if !found {
		interrupted, interruptErr := deps.interruptOrDeferTurn(ctx, turnID)
		return interrupted, 0, interruptErr
	}
	interruptible, err := harnessTurnCanBeInterrupted(ctx, deps.Events, sessionID, turnID)
	if err != nil {
		return false, 0, err
	}
	if !interruptible {
		return false, 0, nil
	}
	cancelled, err := retryInboxBusy(func() ([]sessionlog.Command, error) {
		return deps.Events.CancelQueuedTurns(ctx, sessionID)
	})
	if err != nil {
		return false, 0, err
	}
	for _, queued := range cancelled {
		deps.clearFinishedTurnInterrupt(queued)
	}
	if len(cancelled) > 0 {
		deps.closeResultOfCancelledQueue(ctx, sessionID)
	}
	for _, queued := range cancelled {
		var payload struct {
			TurnID string `json:"turn_id"`
		}
		if err := json.Unmarshal(queued.Payload, &payload); err != nil {
			return false, len(cancelled), fmt.Errorf("queued turn payload: %w", err)
		}
		if payload.TurnID == turnID {
			return true, len(cancelled), nil
		}
	}
	interrupted, err := deps.interruptOrDeferTurn(ctx, turnID)
	if err == nil && !interrupted {
		interrupted, err = deps.closeOrphanTurn(ctx, sessionID, turnID)
	}
	return interrupted, len(cancelled), err
}

// closeOrphanTurn ends a turn the event log still shows as active although no
// worker owns it any more (gateway restarted while it waited for an approval,
// for example). Without this the turn stays "working" forever and the stop
// button answers 409. It only acts when nothing live can still finish the turn.
func (d *HarnessDeps) closeOrphanTurn(ctx context.Context, sessionID, turnID string) (bool, error) {
	d.runningMu.Lock()
	_, live := d.runningTurns[turnID]
	d.runningMu.Unlock()
	if live {
		return false, nil
	}
	if _, running, err := d.Events.RunningTurnCommand(ctx, turnID); err != nil || running {
		return false, err
	}
	projection, err := d.Events.ReadProjection(ctx, sessionID)
	if errors.Is(err, sessionlog.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, started, err := d.Events.TurnStartedAt(ctx, sessionID, turnID); err != nil || !started {
		return false, err
	}
	finished, err := d.Events.HasTerminalTurnEvent(ctx, sessionID, turnID)
	if err != nil || finished {
		return false, err
	}
	if d.Pending != nil && projection.ActiveTurnID == turnID {
		if err := d.Pending.Delete(sessionID); err != nil {
			return false, err
		}
	}
	if err := newHarnessEventRecorder(d.Events, sessionID, turnID, "").Interrupt(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func harnessTurnCanBeInterrupted(ctx context.Context, events *sessionlog.Store, sessionID, turnID string) (bool, error) {
	projection, err := events.ReadProjection(ctx, sessionID)
	if err != nil && !errors.Is(err, sessionlog.ErrNotFound) {
		return false, err
	}
	if err == nil && projection.ActiveTurnID == turnID {
		return true, nil
	}

	command, running, err := events.RunningTurnCommand(ctx, turnID)
	if err != nil {
		return false, err
	}
	if running && command.SessionID == sessionID {
		return true, nil
	}

	queued, err := events.QueuedTurnCommands(ctx, sessionID)
	if err != nil {
		return false, err
	}
	for _, item := range queued {
		var payload struct {
			TurnID string `json:"turn_id"`
		}
		if err := json.Unmarshal(item.Command.Payload, &payload); err != nil {
			return false, fmt.Errorf("queued turn payload: %w", err)
		}
		if payload.TurnID == turnID {
			return true, nil
		}
	}
	return false, nil
}

func handleHarnessQueueCancel(w http.ResponseWriter, req *http.Request, deps *HarnessDeps) {
	if req.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "only DELETE is supported")
		return
	}
	if deps == nil || deps.Events == nil {
		writeError(w, http.StatusServiceUnavailable, "harness yapılandırılmamış")
		return
	}
	sessionID, commandID := req.PathValue("session_id"), req.PathValue("command_id")
	if sessionID == "" || commandID == "" {
		writeError(w, http.StatusBadRequest, "session_id and command_id are required")
		return
	}
	command, cancelled, err := deps.Events.CancelQueuedCommand(req.Context(), sessionID, commandID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !cancelled {
		writeError(w, http.StatusConflict, "komut artık kuyrukta değil: "+commandID)
		return
	}
	deps.clearFinishedTurnInterrupt(command)
	deps.closeResultOfCancelledQueue(req.Context(), sessionID)
	writeJSON(w, http.StatusOK, map[string]string{"command_id": command.ID, "status": "cancelled"})
}

func (d *HarnessDeps) interruptPendingTurn(ctx context.Context, turnID string) (bool, error) {
	interrupted, _, err := d.interruptPendingTurnForSession(ctx, "", turnID)
	return interrupted, err
}

func (d *HarnessDeps) interruptPendingTurnForSession(ctx context.Context, sessionID, turnID string) (bool, bool, error) {
	if d.Pending == nil || d.Events == nil {
		return false, false, nil
	}
	sessions, listErr := d.Pending.List()
	hasPendingApproval := false
	for _, sess := range sessions {
		if sessionID != "" && sess.SessionID != sessionID {
			continue
		}
		hasPendingApproval = true
		projection, err := d.Events.ReadProjection(ctx, sess.SessionID)
		if errors.Is(err, sessionlog.ErrNotFound) {
			continue
		}
		if err != nil {
			return false, hasPendingApproval, err
		}
		if projection.ActiveTurnID != turnID {
			continue
		}
		if err := d.Pending.Delete(sess.SessionID); err != nil {
			return false, hasPendingApproval, err
		}
		recorder := newHarnessEventRecorder(d.Events, sess.SessionID, turnID, sess.AccountID)
		if err := recorder.Interrupt(ctx); err != nil {
			return false, hasPendingApproval, err
		}
		return true, hasPendingApproval, nil
	}
	return false, hasPendingApproval, listErr
}

// handleHarnessSteer queues a message for the session's running turn. It is
// always enqueued as a turn.steer command and answered 202 the same way. A
// native turn takes it at its next safe boundary (H2.8a: after a whole set of
// tool results, or when the model would end the turn) if it qualifies
// (steerJoinsRunningTurn); the command is then marked absorbed and its turn
// never starts. A Claude CLI or bridge turn is signalled and takes it into
// its running process under the same rule (H2.8b, cliTurnInput). Otherwise -
// a Codex turn, a steer that differs from the running turn, one that arrives
// after the turn can no longer take input - it runs as the next turn of the
// same durable session, as before.
func handleHarnessSteer(w http.ResponseWriter, req *http.Request, deps *HarnessDeps, allowedWorkdirRoots []string) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	if !deps.ready() {
		writeError(w, http.StatusServiceUnavailable, "harness yapılandırılmamış")
		return
	}
	var body harnessStreamRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if rejectHarnessAttachments(w, body) {
		return
	}
	activeTurnID := req.PathValue("turn_id")
	if err := validateSteerTarget(req.Context(), deps.Events, body.SessionID, activeTurnID); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	// prepareHarnessTurn fills in a model for a brand participant that
	// named none (the first usable account's). That is what the steer runs
	// with as a turn of its own, not something its author asked for.
	modelFilled := body.Model == ""
	if err := prepareHarnessTurn(&body, deps, allowedWorkdirRoots); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	modelFilled = modelFilled && body.Model != ""
	queued, err := enqueueHarnessSteer(req.Context(), deps.Events, body, activeTurnID, modelFilled)
	if errors.Is(err, sessionlog.ErrTurnConflict) {
		writeError(w, http.StatusConflict, harnessTurnConflictMessage)
		return
	}
	if errors.Is(err, sessionlog.ErrCommandConflict) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// A running Claude CLI turn takes the steer now (H2.8b); a native turn
	// polls on its own, and for anything else the signal finds no one.
	deps.signalTurnInput(body.SessionID)
	writeJSON(w, http.StatusAccepted, queued)
}

// enqueueHarnessSteer queues a steer. The turn it was addressed to travels in
// the command's origin (steerTargetTurnID): only that turn may take it in
// (H2.8a). modelFilled says the payload's model was not the client's: the
// endpoint resolved it (see handleHarnessSteer), and it does not keep the
// steer out of a turn that runs on another model. Origin is not part of the
// command fingerprint, so a replay of the same command id stays a replay.
func enqueueHarnessSteer(ctx context.Context, store *sessionlog.Store, body harnessStreamRequest, targetTurnID string, modelFilled bool) (harnessTurnResponse, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return harnessTurnResponse{}, err
	}
	origin := map[string]any{"transport": "http", "target_turn_id": targetTurnID}
	if modelFilled {
		origin["model_filled"] = true
	}
	queued, err := store.Enqueue(ctx, sessionlog.Command{
		ID: body.CommandID, SessionID: body.SessionID, Type: "turn.steer",
		ActorKind: sessionlog.ActorClient, ActorID: body.AgentID,
		Origin: mustJSON(origin), Payload: payload,
	}, time.Time{})
	if err != nil {
		return harnessTurnResponse{}, err
	}
	return harnessTurnResponse{
		SessionID: body.SessionID, TurnID: body.TurnID, CommandID: body.CommandID,
		Status: queued.Item.Status, Replayed: queued.Replayed,
	}, nil
}

func validateSteerTarget(ctx context.Context, store *sessionlog.Store, sessionID, activeTurnID string) error {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(activeTurnID) == "" {
		return errors.New("session_id ve çalışan turn_id gereklidir")
	}
	projection, err := store.ReadProjection(ctx, sessionID)
	if errors.Is(err, sessionlog.ErrNotFound) {
		return errors.New("çalışan tur bulunamadı")
	}
	if err != nil {
		return err
	}
	if projection.ActiveTurnID != activeTurnID {
		return errors.New("tur artık bu oturumun aktif turu değil")
	}
	return nil
}

func (r *harnessEventRecorder) Fail(ctx context.Context, cause error) error {
	if r.completed || r.failed {
		return nil
	}
	if r.deferFailure {
		return nil
	}
	if err := r.append(ctx, sessionlog.TurnFailed, "", map[string]any{"message": cause.Error()}); err != nil {
		return err
	}
	r.failed = true
	return nil
}

func (r *harnessEventRecorder) Terminal() bool { return r.completed || r.failed }

func (r *harnessEventRecorder) flushAssistant(ctx context.Context) error {
	if r.assistant.Len() == 0 {
		return nil
	}
	content := r.assistant.String()
	r.assistant.Reset()
	return r.append(ctx, sessionlog.AssistantMessage, "", map[string]any{"content": content})
}

func (r *harnessEventRecorder) append(ctx context.Context, typ sessionlog.Type, itemID string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	actorKind, actorID := sessionlog.ActorServer, ""
	if typ == sessionlog.AssistantMessage || typ == sessionlog.TurnCompleted {
		actorKind, actorID = sessionlog.ActorProvider, r.providerID
	}
	_, err = r.store.Append(ctx, sessionlog.Event{
		SessionID: r.sessionID, TurnID: r.turnID, ItemID: itemID, Type: typ,
		ActorKind: actorKind, ActorID: actorID, Payload: b,
	})
	return err
}

func mustJSON(value any) json.RawMessage {
	b, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return b
}

func handleHarnessEvents(w http.ResponseWriter, req *http.Request, deps *HarnessDeps) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	if deps == nil || deps.Events == nil {
		writeError(w, http.StatusServiceUnavailable, "harness yapılandırılmamış")
		return
	}
	query := req.URL.Query()
	afterSeq, err := parseReplayCursor(query.Get("after_seq"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	afterGlobal, err := parseReplayCursor(query.Get("after_global_seq"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	limit, err := parseReplayLimit(query.Get("limit"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if query.Get("after_seq") != "" && query.Get("after_global_seq") != "" {
		writeError(w, http.StatusBadRequest, "after_seq ve after_global_seq birlikte kullanılamaz")
		return
	}
	var events []sessionlog.Event
	if sessionID := query.Get("session_id"); sessionID != "" {
		events, err = deps.Events.After(req.Context(), sessionID, afterSeq, limit)
	} else {
		if query.Get("after_seq") != "" {
			writeError(w, http.StatusBadRequest, "after_seq için session_id gereklidir")
			return
		}
		events, err = deps.Events.AfterGlobal(req.Context(), afterGlobal, limit)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if events == nil {
		events = []sessionlog.Event{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func parseReplayCursor(raw string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return 0, errors.New("replay cursor negatif olmayan bir sayı olmalı")
	}
	return n, nil
}

func parseReplayLimit(raw string) (int, error) {
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, errors.New("limit pozitif bir sayı olmalı")
	}
	return n, nil
}

const (
	// approvalCanceledDecision is the decision the clients already show as a
	// closed card (sessionlog writes it for a turn's open approvals at its end).
	approvalCanceledDecision = "canceled"
	// approvalWithdrawnReason says why: the tool call that asked was dropped by
	// the CLI before anyone answered.
	approvalWithdrawnReason = "tool_call_abandoned"
	// approvalExpiredReason: nobody answered in the card's time
	// (approval.AskExpiry) and the turn went on without the call.
	approvalExpiredReason = "approval_timeout"
)

// approvalWithdrawnEvent closes the card of a request nobody waits on any more.
// Code is set when its time was over, the log's reason then.
func approvalWithdrawnEvent(r approval.Request) router.StreamEvent {
	ev := router.StreamEvent{Type: string(sessionlog.ApprovalDecided), ApprovalID: r.ID, Decision: approvalCanceledDecision}
	if r.Expired() {
		ev.Code = approvalExpiredReason
	}
	return ev
}

// testHookBridgeEventPublish, when set (tests only), runs for every bridge CLI
// event after the abandoned-approval withdrawal and before the event is
// published (chat stream) or recorded (queued turn). Atomic: it is read on
// the CLI's event goroutine.
var testHookBridgeEventPublish atomic.Pointer[func(router.StreamEvent)]

func beforeBridgeEventPublished(ev router.StreamEvent) {
	if hook := testHookBridgeEventPublish.Load(); hook != nil {
		(*hook)(ev)
	}
}

// testHookBeforeApprovalDecide and testHookApprovalDecisionRecord, when set
// (tests only), run in handleHarnessApproval right before the broker is asked
// to take the decision, and once it has taken it, before it is recorded.
var testHookBeforeApprovalDecide, testHookApprovalDecisionRecord func()

// withdrawAbandonedApproval reads a bridge CLI's tool_result as the end of
// that call: if an approval of the call is still waiting, the CLI has given up
// on it (its MCP tool timeout) and the approval is withdrawn, so a late answer
// cannot run the tool behind the model's back (H2.9b-0). Bridge turns only; a
// native loop reports a result only after its gate has returned.
func withdrawAbandonedApproval(broker *approval.Broker, sessionID string, ev router.StreamEvent) {
	if broker != nil && ev.Type == "tool_result" && ev.CallID != "" {
		broker.WithdrawCall(sessionID, ev.CallID)
	}
}

// codexCallWatch is withdrawAbandonedApproval for what a bridged Codex turn's
// event stream cannot tell: which call a tool_result belongs to, and a call
// the model dropped without one. The withdrawals follow the same rules.
func codexCallWatch(broker *approval.Broker, sessionID string) *router.CodexCallWatch {
	if broker == nil || sessionID == "" {
		return nil
	}
	return &router.CodexCallWatch{
		Awaiting:  func() bool { return broker.AwaitingClientCall(sessionID) },
		CallEnded: func(threadID, callID string) { broker.WithdrawClientCall(sessionID, threadID, callID) },
		CellEnded: func(threadID, itemID string) { broker.WithdrawClientItem(sessionID, threadID, itemID) },
		Unordered: func() { broker.ForgetClientCalls(sessionID) },
	}
}

// approvalEvent renders an approval request as the wire event the dashboard
// draws a decision card from.
func approvalEvent(r approval.Request) router.StreamEvent {
	// A question grants nothing; a client that does not know questions offers
	// no wider scope (and its "once" is refused, see handleHarnessApproval).
	onceOnly := approval.OnceOnly(r) || approval.IsAnswerable(r)
	ev := router.StreamEvent{
		Type:       "approval_request",
		ApprovalID: r.ID,
		Tool:       r.Tool,
		Input:      r.Input,
		Risk:       string(r.Risk),
		Signatures: r.Signatures,
		Summary:    r.Summary,
		OnceOnly:   &onceOnly,
		CallID:     r.CallID,
	}
	if approval.IsQuestion(r) {
		ev.Kind = approvalKindQuestion
	}
	if approval.IsPluginInstall(r) {
		ev.Kind = approvalKindPluginInstall
	}
	// K2: a chain's card names each part's state; the summary says it in
	// words for a client that does not read parts. A single command's event
	// is untouched.
	if parts, why := approval.CardParts(r); len(parts) > 0 {
		for _, p := range parts {
			ev.Parts = append(ev.Parts, router.ApprovalPart{Command: p.Command, Status: string(p.Status), Reason: p.Reason})
		}
		ev.AlwaysUnavailableReason = why
		ev.Summary = r.Summary + " — " + approval.PartsLine(parts, why)
	}
	return ev
}

type harnessSessionResponse struct {
	SessionID  string `json:"session_id"`
	ApprovalID string `json:"approval_id"`
	// Engine says which side is blocked, and it changes what the answer means.
	// A "native" pause is on disk and survives a gateway restart; a "bridge"
	// pause is an HTTP request a CLI is holding open, so a restart ends it and
	// the CLI has to be re-run.
	Engine     string          `json:"engine"`
	AgentID    string          `json:"agent_id,omitempty"`
	AccountID  string          `json:"account_id,omitempty"`
	Brand      string          `json:"brand,omitempty"`
	WorkDir    string          `json:"workdir,omitempty"`
	Tool       string          `json:"tool"`
	Input      json.RawMessage `json:"input,omitempty"`
	Risk       string          `json:"risk,omitempty"`
	Signatures []string        `json:"signatures,omitempty"`
	Summary    string          `json:"summary,omitempty"`
	CreatedAt  string          `json:"created_at"`
}

// handleHarnessSessions lists everything parked on a decision, from BOTH
// engines.
//
// Two sources, because a pause lands in a different place depending on which
// engine raised it:
//
//   - The on-disk store holds native runs. Reading it is what makes a pause
//     visible after a restart, when the waiting goroutines are gone but the
//     work is not.
//   - The broker holds whatever this process is blocked on right now, which is
//     the ONLY record of a bridge call: a bridge session has no loop, so it
//     writes no pending file, and no stream is attached to it, so no
//     approval_request event is raised either.
//
// Listing only the store (as this endpoint first did) left a bridge call
// invisible and therefore unanswerable - measured live 2026-09-03: a
// Write through /v1/mcp blocked forever while this endpoint reported an
// empty list. That broke the promise that both engines ask the same question.
// pendingCallInput is the input a pending card shows for call: a CallTool
// call (H2.9d) is stored as the model made it, while its card (Request.Tool)
// is the target's, so the target's own arguments go with it. The file keeps the
// arguments as the model wrote them, for the resume to run; the card shows what
// the tool shows of them (tools.ShownCallInput).
func pendingCallInput(call tools.Call) json.RawMessage {
	if call.Name == tools.ToolCallTool {
		if _, args, ok := tools.ProxyArguments(call.Input); ok {
			return args
		}
	}
	return tools.ShownCallInput(call.Name, call.Input)
}

func handleHarnessSessions(w http.ResponseWriter, req *http.Request, deps *HarnessDeps) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	if deps == nil || deps.Pending == nil {
		writeError(w, http.StatusServiceUnavailable, "harness yapılandırılmamış")
		return
	}
	// "pending" is the only state this endpoint has; anything else is a typo
	// worth reporting rather than silently answering with pending sessions.
	if state := req.URL.Query().Get("state"); state != "" && state != "pending" {
		writeError(w, http.StatusBadRequest, "bilinmeyen state: "+state)
		return
	}

	sessions, err := deps.Pending.List()
	if err != nil {
		// A broken file names itself in the error but must not hide the
		// healthy sessions returned alongside it.
		log.Printf("httpapi: bekleyen oturumlar: %v", err)
	}

	out := make([]harnessSessionResponse, 0, len(sessions))
	durable := make(map[string]bool, len(sessions))
	for _, s := range sessions {
		durable[s.ApprovalID] = true
		out = append(out, harnessSessionResponse{
			SessionID:  s.SessionID,
			ApprovalID: s.ApprovalID,
			Engine:     "native",
			AgentID:    s.AgentID,
			AccountID:  s.AccountID,
			Brand:      s.Brand,
			WorkDir:    s.WorkDir,
			Tool:       s.Request.Tool,
			// From the stored call, not from Request: the file keeps the
			// input in exactly one place.
			Input:      pendingCallInput(s.PendingCall),
			Risk:       string(s.Request.Risk),
			Signatures: s.Request.Signatures,
			Summary:    s.Request.Summary,
			CreatedAt:  s.CreatedAt.UTC().Format(time.RFC3339),
		})
	}

	if deps.Broker != nil {
		for _, r := range deps.Broker.Pending() {
			// A native pause appears in both places - the loop wrote the file,
			// then the gate asked the broker. The file is the richer record, so
			// it wins and the duplicate is dropped.
			if durable[r.ID] {
				continue
			}
			out = append(out, harnessSessionResponse{
				SessionID:  r.SessionID,
				ApprovalID: r.ID,
				Engine:     "bridge",
				Tool:       r.Tool,
				Input:      r.Input,
				Risk:       string(r.Risk),
				Signatures: r.Signatures,
				Summary:    r.Summary,
				CreatedAt:  r.Since.UTC().Format(time.RFC3339),
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

type harnessDecisionRequest struct {
	Decision string `json:"decision"`
	// Mode and Message belong to a plan approval only. Mode is the mode the
	// turn goes on in after "once" ("default", the default, or "acceptEdits");
	// Message is the note on a "deny", for the model to revise the plan by.
	Mode    string `json:"mode,omitempty"`
	Message string `json:"message,omitempty"`
}

// maxPlanNoteRunes bounds the note on a rejected plan.
const maxPlanNoteRunes = 2000

type harnessDecisionResponse struct {
	ApprovalID string `json:"approval_id"`
	Decision   string `json:"decision"`
	Mode       string `json:"mode,omitempty"`
	// Resumed says whether this decision restarted the run itself (the process
	// that asked is gone) or merely unblocked a loop that is still streaming
	// on its own connection.
	Resumed bool `json:"resumed"`
}

// handleHarnessApproval delivers a human decision.
//
// Two paths, tried in order, and the second one is the acceptance criterion:
//
//  1. A loop in THIS process is still parked on the id - the broker hands the
//     decision over and the run continues on its own open stream.
//  2. Nobody is parked, but the session is on disk - the gateway was restarted
//     (or the dashboard's stream died) while the question was open. The run is
//     rebuilt from the file and continues in the background.
func handleHarnessApproval(w http.ResponseWriter, req *http.Request, deps *HarnessDeps) {
	if req.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}
	if !deps.ready() {
		writeError(w, http.StatusServiceUnavailable, "harness yapılandırılmamış")
		return
	}

	approvalID := req.PathValue("approval_id")
	if approvalID == "" {
		writeError(w, http.StatusBadRequest, "approval_id is required")
		return
	}

	var body harnessDecisionRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	decision := approval.Decision(body.Decision)
	if !approval.ValidDecision(decision) {
		writeError(w, http.StatusBadRequest,
			"geçersiz karar: once, session, always veya deny olmalı")
		return
	}

	body.Message = strings.TrimSpace(body.Message)
	if msg := validatePlanDecision(deps.Broker, approvalID, decision, body); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}

	sessionID, turnID, native, err := nativeApprovalContext(req.Context(), deps, approvalID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The decision is written to the session log only once the broker has
	// given this request the approval (a withdrawal can no longer take it)
	// and before the waiting call acts on it: a decision that loses to a
	// withdrawal leaves only the cancel record, and a decision that cannot be
	// recorded is not delivered (approval.DecideRecorded). The write happens
	// outside the broker's lock.
	var record func(approval.Request) error
	if native {
		record = func(approval.Request) error {
			if testHookApprovalDecisionRecord != nil {
				testHookApprovalDecisionRecord()
			}
			return recordApprovalDecision(req.Context(), deps.Events, sessionID, turnID, approvalID, body.Decision)
		}
	}
	if testHookBeforeApprovalDecide != nil {
		testHookBeforeApprovalDecide()
	}
	err = deps.Broker.DecideRecorded(approvalID, decision, approval.PlanReply{Mode: body.Mode, Message: body.Message}, record)
	if errors.Is(err, approval.ErrDecisionNotRecorded) {
		writeApprovalDecisionError(w, err)
		return
	}
	if errors.Is(err, approval.ErrQuestionNeedsAnswer) {
		writeError(w, http.StatusBadRequest, "bu bir soru ya da eklenti isteği; cevap /v1/harness/approvals/{id}/answer ucundan verilir")
		return
	}
	if err == nil {
		writeJSON(w, http.StatusOK, harnessDecisionResponse{
			ApprovalID: approvalID, Decision: body.Decision, Mode: body.Mode, Resumed: false,
		})
		return
	}
	if !errors.Is(err, approval.ErrUnknownApproval) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Nobody is waiting in memory. Either this decision is late (already
	// answered) or the process that asked is gone - only the store can tell
	// them apart.
	var beforeResume func() error
	if native {
		beforeResume = func() error {
			return recordApprovalDecision(context.Background(), deps.Events, sessionID, turnID, approvalID, body.Decision)
		}
	}
	resumed, err := resumeFromDisk(deps, approvalID, decision, beforeResume)
	switch {
	case errors.Is(err, pending.ErrNotFound):
		writeError(w, http.StatusNotFound, "bekleyen böyle bir onay yok: "+approvalID)
	case errors.Is(err, errSessionRunning):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, sessionlog.ErrCommandConflict):
		writeApprovalDecisionError(w, err)
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
	default:
		writeJSON(w, http.StatusAccepted, harnessDecisionResponse{
			ApprovalID: approvalID, Decision: body.Decision, Resumed: resumed,
		})
	}
}

// validatePlanDecision returns what is wrong with a decision's plan fields, or
// "". A plan approval answers only once or deny, takes a mode only with once and
// a note only with deny; any other approval takes neither. An approval nobody is
// waiting on is left to the not-found path.
func validatePlanDecision(broker *approval.Broker, approvalID string, decision approval.Decision, body harnessDecisionRequest) string {
	plan := false
	for _, r := range broker.Pending() {
		if r.ID == approvalID {
			plan = r.Tool == approval.ToolExitPlanMode
			break
		}
	}
	if !plan {
		if body.Mode != "" || body.Message != "" {
			return "mode ve message yalnız plan onayında kullanılır"
		}
		return ""
	}
	switch {
	case decision != approval.DecisionOnce && decision != approval.DecisionDeny:
		return "plan onayı yalnız once veya deny ile yanıtlanır"
	case !approval.ValidPlanMode(body.Mode):
		return "geçersiz mode: default veya acceptEdits olmalı"
	case body.Mode != "" && decision != approval.DecisionOnce:
		return "mode yalnız onayda (once) verilir"
	case body.Message != "" && decision != approval.DecisionDeny:
		return "message yalnız ret kararında (deny) verilir"
	case utf8.RuneCountInString(body.Message) > maxPlanNoteRunes:
		return fmt.Sprintf("message en fazla %d karakter olabilir", maxPlanNoteRunes)
	}
	return ""
}

func recordApprovalDecision(ctx context.Context, store *sessionlog.Store, sessionID, turnID, approvalID, decision string) error {
	_, err := store.Dispatch(ctx, sessionlog.Command{
		ID: "approval-decision:" + approvalID, SessionID: sessionID, Type: "approval.decide",
		ActorKind: sessionlog.ActorClient, Origin: mustJSON(map[string]any{"transport": "http"}),
		Payload: mustJSON(map[string]any{"decision": decision}),
	}, []sessionlog.Event{{
		SessionID: sessionID, TurnID: turnID, ItemID: approvalID,
		Type: sessionlog.ApprovalDecided, ActorKind: sessionlog.ActorClient,
		Payload: mustJSON(map[string]any{"decision": decision}),
	}})
	return err
}

func writeApprovalDecisionError(w http.ResponseWriter, err error) {
	if errors.Is(err, sessionlog.ErrCommandConflict) {
		writeError(w, http.StatusConflict, "bu onay için farklı bir karar daha önce kaydedildi")
		return
	}
	writeError(w, http.StatusInternalServerError, err.Error())
}

func nativeApprovalContext(ctx context.Context, deps *HarnessDeps, approvalID string) (string, string, bool, error) {
	for _, request := range deps.Broker.Pending() {
		if request.ID == approvalID {
			projection, err := deps.Events.ReadProjection(ctx, request.SessionID)
			if err == nil {
				return request.SessionID, projection.ActiveTurnID, true, nil
			}
			if errors.Is(err, sessionlog.ErrNotFound) {
				return "", "", false, nil
			}
			return "", "", false, err
		}
	}
	if deps.Pending == nil {
		return "", "", false, nil
	}
	sess, err := deps.Pending.ByApproval(approvalID)
	if errors.Is(err, pending.ErrNotFound) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	projection, err := deps.Events.ReadProjection(ctx, sess.SessionID)
	if errors.Is(err, sessionlog.ErrNotFound) {
		// Pending files from before the event log was introduced remain
		// resumable; they simply have no turn to attach this decision to.
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return sess.SessionID, projection.ActiveTurnID, true, nil
}

// resumeFromDisk rebuilds a paused run and continues it in the background.
//
// Background rather than inline: the resumed run can take minutes, and the
// caller is a decision card waiting for an acknowledgement, not for the whole
// task. New-format sessions also continue writing to the canonical event log,
// so a reconnecting client sees the decision, tool result and terminal state.
func resumeFromDisk(deps *HarnessDeps, approvalID string, decision approval.Decision, beforeResume func() error) (bool, error) {
	if deps.Pending == nil {
		return false, pending.ErrNotFound
	}
	found, err := deps.Pending.ByApproval(approvalID)
	if err != nil {
		return false, err
	}
	sess, err := deps.Pending.Claim(found.SessionID)
	if err != nil {
		return false, err
	}
	claimHandedOff := false
	defer func() {
		if !claimHandedOff {
			if restoreErr := deps.Pending.RestoreClaim(sess); restoreErr != nil {
				log.Printf("httpapi: %s oturumunun claim dosyası geri yüklenemedi: %v", sess.SessionID, restoreErr)
			}
		}
	}()

	if !deps.startSession(sess.SessionID) {
		return false, fmt.Errorf("%w: %s", errSessionRunning, sess.SessionID)
	}
	runHandedOff := false
	defer func() {
		if !runHandedOff {
			deps.finishSession(sess.SessionID)
		}
	}()

	messages, err := harness.UnmarshalMessages(sess.Messages)
	if err != nil {
		return false, err
	}

	projection, err := deps.Events.ReadProjection(context.Background(), sess.SessionID)
	if errors.Is(err, sessionlog.ErrNotFound) {
		// Older pending sessions can predate the event projection. The turn id
		// only enriches the file card, so its absence must not block approval.
		projection = sessionlog.Projection{}
	} else if err != nil {
		return false, err
	}
	// The continuation after an approval runs where the worker is, too.
	resumeDir, err := deps.workerWorkDir(context.Background(), sess.SessionID, sess.WorkDir)
	if err != nil {
		return false, err
	}
	request := engine.Request{
		SessionID:   sess.SessionID,
		TurnID:      projection.ActiveTurnID,
		AgentID:     sess.AgentID,
		AccountID:   sess.AccountID,
		WorkDir:     resumeDir,
		Model:       sess.Model,
		PreApproved: deps.carriedSessionGrants(sess.SessionID),
	}
	// The turn goes on with the tools it had (H7.3e-1a, executeQueuedTurn).
	delivery, err := deps.subagentDelivery(context.Background(), sess.SessionID, projection.ActiveTurnID)
	if err != nil {
		return false, err
	}
	delivery.bind(&request, true)
	runNotices, err := deps.taskRoomNotices(context.Background(), sess.SessionID, projection.ActiveTurnID)
	if err != nil {
		return false, err
	}
	runNotices.bind(&request, true)
	built, err := deps.Engine.Build(request)
	if err != nil {
		return false, err
	}
	recorder, err := resumeEventRecorder(context.Background(), deps.Events, sess.SessionID, built.Account.ID)
	if err != nil {
		return false, err
	}
	// Taken before anything is consumed: a gate that cannot be taken leaves the
	// approval as it was. From here every return ends it.
	workerTurn, err := deps.beginWorkerTurn(sess.SessionID)
	if err != nil {
		return false, err
	}
	if beforeResume != nil {
		if err := beforeResume(); err != nil {
			workerTurn.done(false)
			return false, err
		}
	}

	resume := harness.ResumeRequest{
		RunRequest: harness.RunRequest{
			SessionID: sess.SessionID,
			AgentID:   built.Agent.ID,
			AccountID: built.Account.ID,
			Brand:     built.Account.Brand,
			WorkDir:   built.WorkDir,
			Messages:  messages,
			TurnID:    projection.ActiveTurnID,
			Receipt:   deps.subagentReceiptLink(context.Background(), sess.SessionID, projection.ActiveTurnID),
		},
		Call:      toolCallOf(sess.PendingCall.ID, sess.PendingCall.Name, sess.PendingCall.Input),
		Decision:  decision,
		Request:   sess.Request,
		Remaining: remainingCalls(sess),
	}

	go func() {
		defer deps.finishSession(sess.SessionID)
		defer func() {
			if err := deps.Pending.ReleaseClaim(sess); err != nil {
				log.Printf("httpapi: %s oturumunun claim dosyası silinemedi: %v", sess.SessionID, err)
			}
		}()
		// The continuation of an isolated worker's turn holds the worktree's gate
		// and ends with a commit (a further approval parks inside Resume, so
		// nothing is committed while one waits).
		defer workerTurn.done(true)
		// Detached from the HTTP request's context on purpose: the decision
		// card gets its acknowledgement immediately, and cancelling the run
		// when that response is written would defeat the entire point of
		// resuming it.
		runCtx, cancelRun := context.WithCancel(context.Background())
		defer cancelRun()
		// Loop.Resume's goroutine and the Broker callback both call onEvent;
		// eventMu serializes eventErr and all recorder access (see
		// executeQueuedTurn). No blocking send here, so holding it is safe.
		var eventMu sync.Mutex
		var eventErr error
		onEvent := func(ev router.StreamEvent) {
			eventMu.Lock()
			defer eventMu.Unlock()
			if recorder == nil || eventErr != nil {
				return
			}
			eventErr = recorder.Record(runCtx, ev)
			if eventErr != nil {
				cancelRun()
			}
		}
		detach := deps.Broker.AttachWithWithdrawals(sess.SessionID, func(request approval.Request) {
			onEvent(approvalEvent(request))
		}, func(request approval.Request) {
			// As a queued native turn's (executeQueuedTurn).
			if request.Expired() {
				onEvent(approvalWithdrawnEvent(request))
			}
		})
		defer detach()
		turnID := ""
		if recorder != nil {
			turnID = recorder.turnID
			deps.registerTurn(turnID, cancelRun)
			// onEvent reads runCtx under eventMu, so the reassignment
			// takes it too.
			eventMu.Lock()
			runCtx = deps.resourceContext(runCtx, sess.SessionID, turnID)
			eventMu.Unlock()
			defer deps.unregisterTurn(turnID)
		}
		closeDeliveries := delivery.open(func(ev router.StreamEvent) error {
			eventMu.Lock()
			defer eventMu.Unlock()
			if recorder == nil {
				return errNoticeNoTurn
			}
			if eventErr != nil {
				return eventErr
			}
			return recorder.Record(runCtx, ev)
		})
		defer closeDeliveries()
		closeNotices := runNotices.open(runCtx)
		defer closeNotices()
		result, err := built.Loop.Resume(runCtx, resume, onEvent)
		closeDeliveries()
		closeNotices()
		turnEndedAt := time.Now()
		eventMu.Lock()
		finalEventErr := eventErr
		eventMu.Unlock()
		if finalEventErr != nil {
			err = finalEventErr
		}
		if err != nil {
			if errors.Is(err, context.Canceled) && turnID != "" && deps.takeInterrupted(turnID) {
				_ = deps.Pending.Delete(sess.SessionID)
				deps.closeOwedResultAt(context.Background(), sess.SessionID, turnID, room.ResultInterrupted, nil, turnEndedAt)
				reason := deps.takeInterruptReason(turnID)
				eventMu.Lock()
				_ = recorder.InterruptBecause(context.Background(), reason)
				eventMu.Unlock()
				return
			}
			deps.closeOwedResultAt(context.Background(), sess.SessionID, turnID, room.ResultFailed, err, turnEndedAt)
			if recorder != nil && finalEventErr == nil {
				eventMu.Lock()
				_ = recorder.Fail(context.Background(), err)
				eventMu.Unlock()
			}
			log.Printf("httpapi: %s oturumu sürdürülemedi: %v", sess.SessionID, err)
			return
		}
		// A paused run temporarily exists in both stores. Keeping pending's
		// restart record unchanged avoids redesigning it here; once Resume has
		// produced a complete conversation, this write becomes canonical and
		// the deferred claim release removes the pending copy.
		if err := deps.Conversations.Save(sess.SessionID, result.Messages); err != nil {
			if recorder != nil {
				eventMu.Lock()
				_ = recorder.Fail(context.Background(), err)
				eventMu.Unlock()
			}
			log.Printf("httpapi: %s oturum konuşması kaydedilemedi: %v", sess.SessionID, err)
			return
		}
		if recorder != nil {
			eventMu.Lock()
			err := recorder.Complete(context.Background())
			eventMu.Unlock()
			if err != nil {
				log.Printf("httpapi: %s oturum tamamlanma olayı yazılamadı: %v", sess.SessionID, err)
				return
			}
		}
		deps.rememberSessionGrants(sess.SessionID, built.Gate.SessionGrants())
	}()
	claimHandedOff = true
	runHandedOff = true
	return true, nil
}

func resumeEventRecorder(ctx context.Context, store *sessionlog.Store, sessionID, providerID string) (*harnessEventRecorder, error) {
	projection, err := store.ReadProjection(ctx, sessionID)
	if errors.Is(err, sessionlog.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	start := projection.LastSeq - 5000
	if start < 0 {
		start = 0
	}
	events, err := store.After(ctx, sessionID, start, 5000)
	if err != nil {
		return nil, err
	}
	recorder := newHarnessEventRecorder(store, sessionID, projection.ActiveTurnID, providerID)
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].TurnID == projection.ActiveTurnID && events[i].Type == sessionlog.ToolCalled {
			// The persisted ToolCalled payload is the original router.
			// StreamEvent - its CallID (empty for an event recorded before
			// OA-09 shipped, same single-slot fallback as before) keys the
			// one pending item this resume expects to see completed next.
			var payload struct {
				CallID string `json:"call_id"`
			}
			_ = json.Unmarshal(events[i].Payload, &payload)
			recorder.pendingToolItems = map[string]string{payload.CallID: events[i].ItemID}
			recorder.skipNextToolUse = true
			break
		}
	}
	return recorder, nil
}

func toolCallOf(id, name string, input json.RawMessage) harness.ToolCall {
	return harness.ToolCall{ID: id, Name: name, Input: input}
}

func remainingCalls(sess pending.Session) []harness.ToolCall {
	out := make([]harness.ToolCall, 0, len(sess.RemainingCalls))
	for _, c := range sess.RemainingCalls {
		out = append(out, toolCallOf(c.ID, c.Name, c.Input))
	}
	return out
}
