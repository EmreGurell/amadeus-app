package httpapi

import (
	"context"

	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
	"amadeus/internal/taskrunner"
)

// NotifyUser on the queued turns of a loop automation's room (H7.3e-3b). Its
// notices go to the tasks backend, which keeps them in the run's result chat
// (taskrunner.RunNotices), and not to the room's log as a sub-agent's do
// (subagent_delivery.go); SendFileToUser and Artifact stay off.
//
// The room is known by the link the run itself made when it opened it, held in
// this process for as long as the run lasts, and by nothing of the room's own:
// a loop's room looks like any other owned by an agent's session, and every
// other one - a group's, a chat's sub-agents', a room of no run or of one the
// backend did not allow - is as it was. After a restart there is no run and no
// link.

// linkTaskRoom lets roomID's turns leave notices until the run is over.
func (d *HarnessDeps) linkTaskRoom(roomID string, notices *taskrunner.RunNotices) {
	if d == nil || d.NotifyUserOff || notices == nil {
		return
	}
	d.taskRoomsMu.Lock()
	if d.taskRooms == nil {
		d.taskRooms = map[string]*taskrunner.RunNotices{}
	}
	d.taskRooms[roomID] = notices
	d.taskRoomsMu.Unlock()
	context.AfterFunc(notices.Context(), func() { d.unlinkTaskRoom(roomID, notices) })
}

// unlinkTaskRoom takes the link back; nil notices, whichever it is.
func (d *HarnessDeps) unlinkTaskRoom(roomID string, notices *taskrunner.RunNotices) {
	if d == nil {
		return
	}
	d.taskRoomsMu.Lock()
	defer d.taskRoomsMu.Unlock()
	if notices == nil || d.taskRooms[roomID] == notices {
		delete(d.taskRooms, roomID)
	}
}

// taskRoomNotices is one run of a queued turn in an automation's room. Nil is
// any other turn; every method is safe on it.
type taskRoomNotices struct {
	notices *taskrunner.RunNotices
	turnID  string
	// outlet is open while the turn runs: a call that outlives it (a bridge
	// CLI's) sends nothing.
	outlet turnOutlet
	// ctx is the turn's while the outlet is open, done when it closes. Set
	// before the outlet opens and read by what the outlet let in.
	ctx context.Context
}

// taskRoomNotices is sessionID's, for its turn turnID, or nil when the session
// is in no automation's room.
func (d *HarnessDeps) taskRoomNotices(ctx context.Context, sessionID, turnID string) (*taskRoomNotices, error) {
	if d.NotifyUserOff || d.Engine == nil || d.Engine.Room == nil || turnID == "" {
		return nil, nil
	}
	d.taskRoomsMu.Lock()
	none := len(d.taskRooms) == 0
	d.taskRoomsMu.Unlock()
	if none {
		return nil, nil
	}
	roomID, found, err := d.Engine.Room.RoomForSession(ctx, sessionID)
	if err != nil || !found {
		return nil, err
	}
	d.taskRoomsMu.Lock()
	defer d.taskRoomsMu.Unlock()
	if notices := d.taskRooms[roomID]; notices != nil {
		return &taskRoomNotices{notices: notices, turnID: turnID}, nil
	}
	return nil, nil
}

// bind puts NotifyUser on req, and no card for it: nobody is there to answer.
// resumed is subagentDelivery.bind's.
func (n *taskRoomNotices) bind(req *engine.Request, resumed bool) {
	if n == nil {
		return
	}
	host := n.notices.Host(n.turnID, resumed)
	publish := host.Publish
	// The tool's own context is cut off from the turn's (NotifyUser.Execute), so
	// the request gets the turn's here.
	host.Publish = func(_ context.Context, notice tools.Notice) error {
		return n.outlet.run(func() error { return publish(n.ctx, notice) })
	}
	req.Notices = host
	req.NoCards = []string{tools.ToolNotifyUser}
}

// open lets the tool send until close is called or ctx, the turn's, is done. A
// request still under way then is cut, so that close has nothing to wait for.
func (n *taskRoomNotices) open(ctx context.Context) (close func()) {
	if n == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	n.ctx = ctx
	closeOutlet := n.outlet.open(func(router.StreamEvent) {})
	return func() {
		cancel()
		closeOutlet()
	}
}
