package router

import (
	"sync"
	"time"
)

// Instance is one currently-running, identified agent invocation (AgentID +
// SessionID both set on the Request), tracked purely for heartbeat/liveness
// visibility ("which agent is doing what right now", Amadeus#6) - never
// consulted for account selection or failover. Nothing here survives a
// gateway restart: the CLI subprocesses it describes are the gateway's own
// children and are already gone by then.
type Instance struct {
	SessionID string
	AgentID   string
	AgentName string
	AccountID string
	Brand     string
	StartedAt time.Time
	UpdatedAt time.Time
}

// InstanceTable is an in-memory, concurrency-safe registry of Instances,
// keyed by SessionID. The zero value is not usable - construct with
// NewInstanceTable.
type InstanceTable struct {
	mu   sync.Mutex
	byID map[string]Instance
}

// NewInstanceTable builds an empty InstanceTable.
func NewInstanceTable() *InstanceTable {
	return &InstanceTable{byID: make(map[string]Instance)}
}

// Add registers a new running instance, stamping StartedAt/UpdatedAt to now.
// A caller reusing a SessionID that's already tracked overwrites it - treated
// as starting fresh, not an error.
func (t *InstanceTable) Add(inst Instance) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	inst.StartedAt = now
	inst.UpdatedAt = now
	t.byID[inst.SessionID] = inst
}

// Update refreshes the account/brand a tracked instance is currently
// attempting (e.g. on router failover) and bumps UpdatedAt. Returns false and
// does nothing if sessionID isn't tracked (Add wasn't called yet, or the
// instance was already deleted).
func (t *InstanceTable) Update(sessionID, accountID, brand string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	inst, ok := t.byID[sessionID]
	if !ok {
		return false
	}
	inst.AccountID = accountID
	inst.Brand = brand
	inst.UpdatedAt = time.Now()
	t.byID[sessionID] = inst
	return true
}

// Delete removes a tracked instance. A no-op if sessionID isn't tracked.
func (t *InstanceTable) Delete(sessionID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.byID, sessionID)
}

// Get returns the tracked instance for sessionID, if any.
func (t *InstanceTable) Get(sessionID string) (Instance, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	inst, ok := t.byID[sessionID]
	return inst, ok
}

// List returns all currently tracked instances, in no particular order.
func (t *InstanceTable) List() []Instance {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Instance, 0, len(t.byID))
	for _, inst := range t.byID {
		out = append(out, inst)
	}
	return out
}
