package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"

	"amadeus/internal/harness/room"
	"amadeus/internal/harness/sessionlog"
)

// A chat's sub-agent room deleted while its turns run (H7.3e-1a fix 1). What
// the participants handed to the person goes with the room, so nothing may be
// stored for it behind the clean up's back:
//
//  1. the room takes no delivery any more (begin);
//  2. its participants' turns are stopped and waited for, roomDeleteWait at most;
//  3. what is being stored or published that moment is waited for (settle), and
//     the room and its files go while nothing is (until end).
//
// A turn that outlives the wait changes nothing: its deliveries are refused at
// the first step, and later by the room being gone.

// roomDeleteWait bounds how long a deletion waits for the room's turns to end.
const roomDeleteWait = 10 * time.Second

var errRoomDeleted = errors.New("oda silindi")

// roomDeletes orders a room's deletion and its participants' deliveries: a
// delivery is stored and published under mu's read side, a room removed under
// its write side.
type roomDeletes struct {
	mu sync.RWMutex

	markMu sync.Mutex
	// deleting counts the deletions under way of each room.
	deleting map[string]int

	// Set by tests: writing runs once a delivery was let through and before it
	// is written, what it returns once it is; removing runs when nothing is
	// being written any more and the room is about to go.
	writing  func() (written func())
	removing func()
}

func (r *roomDeletes) mark(roomID string, by int) {
	r.markMu.Lock()
	defer r.markMu.Unlock()
	if r.deleting == nil {
		r.deleting = map[string]int{}
	}
	if r.deleting[roomID] += by; r.deleting[roomID] <= 0 {
		delete(r.deleting, roomID)
	}
}

func (r *roomDeletes) marked(roomID string) bool {
	r.markMu.Lock()
	defer r.markMu.Unlock()
	return r.deleting[roomID] > 0
}

// deliver runs write, one step of a delivery from roomID, unless the room is
// deleted or about to be. write waits for nothing a deletion does.
func (r *roomDeletes) deliver(rooms *room.Store, roomID string, write func() error) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.marked(roomID) {
		return errRoomDeleted
	}
	if _, err := rooms.Get(context.Background(), roomID); errors.Is(err, room.ErrRoomNotFound) {
		return errRoomDeleted
	} else if err != nil {
		return err
	}
	if r.writing != nil {
		defer r.writing()()
	}
	return write()
}

// roomRemoval is one deletion under way. Nil where there is no harness, and so
// no turn to deliver anything.
type roomRemoval struct {
	deletes *roomDeletes
	roomID  string
	settled bool
	once    sync.Once
}

func (d *HarnessDeps) beginRoomRemoval(roomID string) *roomRemoval {
	if d == nil {
		return nil
	}
	d.roomDeletes.mark(roomID, 1)
	return &roomRemoval{deletes: &d.roomDeletes, roomID: roomID}
}

// settle waits for the deliveries being written; none starts until end.
func (r *roomRemoval) settle() {
	if r == nil {
		return
	}
	r.deletes.mu.Lock()
	r.settled = true
	if r.deletes.removing != nil {
		r.deletes.removing()
	}
}

// end lets the other rooms' deliveries go on. A room that was not deleted after
// all takes deliveries again.
func (r *roomRemoval) end() {
	if r == nil {
		return
	}
	r.once.Do(func() {
		if r.settled {
			r.deletes.mu.Unlock()
		}
		r.deletes.mark(r.roomID, -1)
	})
}

// stopRoomTurns interrupts what runs in the participants' own sessions of the
// room, whoever started it, the way the interrupt endpoint does, and waits for
// it to end, roomDeleteWait at most. The owning chat's turn goes on. What
// cannot be stopped is logged: the deletion does not depend on it.
func (d *HarnessDeps) stopRoomTurns(ctx context.Context, roomID string, participants []room.Participant) {
	if d == nil || d.Events == nil {
		return
	}
	var sessions []string
	for _, p := range participants {
		if p.SessionID != room.SessionIDFor(roomID, p.AgentID) {
			continue
		}
		sessions = append(sessions, p.SessionID)
		if err := d.interruptSessionTurns(ctx, p.SessionID); err != nil {
			log.Printf("httpapi: silinen %s odasının %s turu durdurulamadı: %v", roomID, p.AgentID, err)
		}
	}
	if !d.waitSessionsIdle(ctx, sessions, roomDeleteWait) {
		log.Printf("httpapi: silinen %s odasının turları %s içinde bitmedi; oda yine de siliniyor", roomID, roomDeleteWait)
	}
}

// interruptSessionTurns interrupts the session's running turn: the one its
// running command names, and the one the log says is active, which after a
// resume has no command (interruptTaskRoomTurns).
func (d *HarnessDeps) interruptSessionTurns(ctx context.Context, sessionID string) error {
	_, err := d.stopSessionRunning(ctx, sessionID)
	return err
}

// stopSessionRunning is interruptSessionTurns that also says whether a turn
// was there to stop.
func (d *HarnessDeps) stopSessionRunning(ctx context.Context, sessionID string) (bool, error) {
	return d.stopSessionRunningBecause(ctx, sessionID, "")
}

// stopSessionRunningBecause is stopSessionRunning that notes the reason with each
// turn it interrupts, for the log of that turn.
func (d *HarnessDeps) stopSessionRunningBecause(ctx context.Context, sessionID, reason string) (bool, error) {
	var turns []string
	items, err := d.Events.RunningTurnCommands(ctx, sessionID)
	if err != nil {
		return false, err
	}
	for _, item := range items {
		var payload struct {
			TurnID string `json:"turn_id"`
		}
		if err := json.Unmarshal(item.Command.Payload, &payload); err != nil {
			return false, err
		}
		turns = append(turns, payload.TurnID)
	}
	projection, err := d.Events.ReadProjection(ctx, sessionID)
	if err != nil && !errors.Is(err, sessionlog.ErrNotFound) {
		return false, err
	}
	if err == nil {
		turns = append(turns, projection.ActiveTurnID)
	}
	seen := map[string]bool{"": true}
	var failed error
	stopped := false
	for _, turnID := range turns {
		if seen[turnID] {
			continue
		}
		seen[turnID] = true
		d.noteInterruptReason(turnID, reason)
		interrupted, err := d.interruptOrDeferTurn(ctx, turnID)
		if err != nil {
			failed = errors.Join(failed, err)
		}
		if !interrupted {
			d.takeInterruptReason(turnID) // nothing was running to write it
		}
		stopped = stopped || interrupted
	}
	return stopped, failed
}

// waitSessionsIdle waits until none of the sessions runs a turn; false when max
// or ctx was over first.
func (d *HarnessDeps) waitSessionsIdle(ctx context.Context, sessions []string, max time.Duration) bool {
	var over <-chan time.Time
	for {
		d.runningMu.Lock()
		busy := false
		for _, id := range sessions {
			if _, running := d.running[id]; running {
				busy = true
			}
		}
		if !busy {
			d.runningMu.Unlock()
			return true
		}
		if d.sessionEnded == nil {
			d.sessionEnded = make(chan struct{})
		}
		ended := d.sessionEnded
		d.runningMu.Unlock()
		if over == nil {
			fired, stop := d.deliveryClock.timer(max)
			defer stop()
			over = fired
		}
		select {
		case <-ended:
		case <-over:
			return false
		case <-ctx.Done():
			return false
		}
	}
}
