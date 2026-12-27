package httpapi

import (
	"sync"
	"time"
)

// A chat's plan mode as the gateway's process knows it (H5.1f fix 1-2).
//
// The durable record (room.Store's session_plan_modes) is the one that
// outlives a restart, but it may be missing (no session store, a read-only
// database) or fail one write. So the process keeps its own mark beside it:
// written first, read with the record (either one on means on), cleared with
// it. While the gateway runs, a chat in plan mode stays in it whatever the
// store does.
//
// It also knows the plan locks of the native turns running, by chat, so the
// person turning plan mode on narrows a turn already running too: its next
// tool call meets the closed lock. Nothing here ever opens a lock; only the
// person's approval of a plan does (tools.PlanLock.Open).

// planEnterer is a running turn's plan lock as seen from here
// (tools.PlanLock): Enter only closes it.
type planEnterer interface{ Enter() bool }

// chatPlanMark is the process's own plan mark of a chat.
type chatPlanMark struct {
	source, reason string
	at             time.Time
}

func newChatPlanMark(source, reason string) chatPlanMark {
	return chatPlanMark{source: source, reason: reason, at: time.Now()}
}

// chatPlans is HarnessDeps.plans; its zero value is ready. One mutex for the
// marks and the running locks: a turn attaching its lock either sees a mark
// set before it or is closed by the set that comes after it.
type chatPlans struct {
	mu    sync.Mutex
	marks map[string]chatPlanMark
	turns map[string]map[planEnterer]struct{}
}

// set keeps sessionID in plan mode in this process and closes the plan lock
// of each of its running turns.
func (p *chatPlans) set(sessionID string, m chatPlanMark) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.marks == nil {
		p.marks = map[string]chatPlanMark{}
	}
	p.marks[sessionID] = m
	for lock := range p.turns[sessionID] {
		lock.Enter()
	}
}

// clear drops the process's mark; a running turn's lock stays as it is.
func (p *chatPlans) clear(sessionID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.marks, sessionID)
}

// mark is the process's mark of sessionID, if any.
func (p *chatPlans) mark(sessionID string) (chatPlanMark, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	m, ok := p.marks[sessionID]
	return m, ok
}

// attach registers the plan lock of a turn of sessionID that is about to run,
// closing it at once when the chat is marked (the person turned plan mode on
// after the turn read its mark); detach takes it off when the turn ends.
func (p *chatPlans) attach(sessionID string, lock planEnterer) (detach func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.turns == nil {
		p.turns = map[string]map[planEnterer]struct{}{}
	}
	if p.turns[sessionID] == nil {
		p.turns[sessionID] = map[planEnterer]struct{}{}
	}
	p.turns[sessionID][lock] = struct{}{}
	if _, ok := p.marks[sessionID]; ok {
		lock.Enter()
	}
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.turns[sessionID], lock)
		if len(p.turns[sessionID]) == 0 {
			delete(p.turns, sessionID)
		}
	}
}
