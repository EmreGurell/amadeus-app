package httpapi

import (
	"context"
	"errors"
	"strings"
	"sync"

	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpserver"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

// The model's short notice to the person (H7.3a, NotifyUser) in the gateway's
// main chat: native turns (the ones the gateway starts itself, a goal turn or
// an automatic resume, included: they are what the tool is for) and the
// Claude / Codex bridge turns, as mcp__amadeus__NotifyUser. The chat's
// sub-agents have it too, in their own log (subagent_delivery.go), a group
// chat's participants, in the room (group_delivery.go), and an automation's
// run, through the tasks backend (taskrunner_notices.go); other queued turns
// do not.
//
// The notice goes to the turn that called the tool, and only to it (fix
// round 1, finding 3): its host publishes through the turn's own outlet
// (turnOutlet), which the turn opens on its event sink - the one that stamps
// the event and puts it on the turn's stream, its journal (journalTurn.Event:
// an item of its own) and the turn listing's last_notice (turnregistry) -
// and closes before its run returns. Closing waits for a notice already on
// its way in, so a notice is in all of them or in none; one that comes after
// is refused and the tool says so. A bridge turn's MCP call runs in this
// process, so it reaches the turn the same way. Nothing here reaches a phone
// or the desktop's notification centre: that is the clients' slice.

// errNoticeNoTurn: the turn the notice is for is not running (not yet, or no
// longer): nothing took it.
var errNoticeNoTurn = errors.New("tur bitti ya da akışı açık değil")

// chatNoticeHost is NotifyUser's host for a turn of sessionID, publishing
// through outlet, the turn's own; nil (no tool) when the gateway runs with
// -notify-user=false.
func chatNoticeHost(deps *HarnessDeps, sessionID string, outlet *turnOutlet) *tools.NoticeHost {
	if deps == nil || deps.NotifyUserOff {
		return nil
	}
	return &tools.NoticeHost{
		SessionID: sessionID,
		Limiter:   &deps.notices,
		Publish: func(_ context.Context, n tools.Notice) error {
			return outlet.publish(userNoticeEvent(n))
		},
	}
}

// hookNotice is where a turn of outlet says that a hook could not run (H8.1b):
// the same event as NotifyUser's, with none of its bounds or its switch.
func hookNotice(outlet *turnOutlet) func(context.Context, tools.Notice) error {
	return func(_ context.Context, n tools.Notice) error { return outlet.publish(userNoticeEvent(n)) }
}

// userNoticeEvent is the stream event of n.
func userNoticeEvent(n tools.Notice) router.StreamEvent {
	at := n.At.UTC()
	return router.StreamEvent{Type: turnregistry.EventUserNotice, NoticeID: n.ID, Title: n.Title, Message: n.Message, At: &at}
}

// turnOutlet is one running turn's event sink as callers off the turn's own
// path reach it (a notice; a goal or task change, chatGoalWatch): open from
// open until its close, which waits for a send already under way. No lock is
// held while sending, so a sink may take its time. Safe on nil (it takes
// nothing).
type turnOutlet struct {
	mu      sync.Mutex
	emit    func(router.StreamEvent) error
	closed  bool
	sending sync.WaitGroup
	// closing, set by tests, runs in close once the outlet takes nothing
	// more, right before it waits for the sends under way.
	closing func()
}

// open makes emit the outlet's sink until close is called. An outlet is
// opened once.
func (o *turnOutlet) open(emit func(router.StreamEvent)) (close func()) {
	return o.openChecked(func(ev router.StreamEvent) error { emit(ev); return nil })
}

// openChecked is open for a sink that can fail (a sub-agent's session log): an
// event it did not take was not sent.
func (o *turnOutlet) openChecked(emit func(router.StreamEvent) error) (close func()) {
	if o == nil {
		return func() {}
	}
	o.mu.Lock()
	o.emit = emit
	o.mu.Unlock()
	return o.close
}

// send gives ev to the turn's sink, reporting whether it took it: false
// before the outlet is open, once it is closed and when the sink failed.
func (o *turnOutlet) send(ev router.StreamEvent) bool {
	return o.publish(ev) == nil
}

// publish is send for a delivery tool, which tells the model why it failed: a
// group that did not take it says so itself (keepInRoom); everything else is
// errNoticeNoTurn.
func (o *turnOutlet) publish(ev router.StreamEvent) error {
	emit := o.enter()
	if emit == nil {
		return errNoticeNoTurn
	}
	defer o.sending.Done()
	err := emit(ev)
	if err == nil || errors.Is(err, errGroupClosed) || errors.Is(err, errGroupNotKept) {
		return err
	}
	return errNoticeNoTurn
}

// run is send for what goes elsewhere than the turn's sink (an automation's
// notice, taskrunner_notices.go): step runs while the outlet is open, and its
// error is run's.
func (o *turnOutlet) run(step func() error) error {
	if o.enter() == nil {
		return errNoticeNoTurn
	}
	defer o.sending.Done()
	return step()
}

// enter is the open outlet's sink, with a send under way the caller ends
// (sending.Done); nil when the outlet takes nothing.
func (o *turnOutlet) enter() func(router.StreamEvent) error {
	if o == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed || o.emit == nil {
		return nil
	}
	// Added under the lock that close sets closed under: every Add comes
	// before close's Wait.
	o.sending.Add(1)
	return o.emit
}

// close takes nothing more and returns once the sends under way are done.
// More than once is fine.
func (o *turnOutlet) close() {
	o.mu.Lock()
	o.closed = true
	o.mu.Unlock()
	if o.closing != nil {
		o.closing()
	}
	o.sending.Wait()
}

// maskBridgeNoticeUse is a bridge turn's event as the gateway publishes and
// journals it, a queued turn's as its session log keeps it (fix round 1,
// finding 1): the CLI's own tool_use of a NotifyUser
// or (H7.3c-1) SendFileToUser or (H7.3d-1) Artifact call carries its arguments
// as the model wrote them, so they are replaced by what the tool shows of them
// (tools.ShownCallInput), masked; every other event is as it came. Claude and
// Codex name an MCP tool mcp__<server>__<tool>.
func maskBridgeNoticeUse(ev router.StreamEvent) router.StreamEvent {
	if ev.Type == "tool_use" {
		ev.Input = tools.ShownCallInput(strings.TrimPrefix(ev.Tool, mcpserver.MCPToolName("")), ev.Input)
	}
	return ev
}
