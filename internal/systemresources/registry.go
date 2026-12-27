// Package systemresources exposes resource metrics without command lines,
// environments, account identities or arbitrary process termination.
package systemresources

import (
	"context"
	"sort"
	"sync"
)

type Owner struct {
	SessionID string `json:"session_id,omitempty"`
	RoomID    string `json:"room_id,omitempty"`
	TurnID    string `json:"turn_id,omitempty"`
}
type owned struct {
	PID int
	Owner
	stop func() bool
}
type Registry struct {
	mu        sync.Mutex
	processes map[int]*owned
}

func NewRegistry() *Registry { return &Registry{processes: make(map[int]*owned)} }

// Register is called only after a successful CLI Start, and released after Wait.
// Cancellation always targets the captured execution, never a signal to a PID.
func (r *Registry) Register(pid int, owner Owner, stop func() bool) func() {
	if r == nil || pid <= 0 || stop == nil {
		return func() {}
	}
	entry := &owned{PID: pid, Owner: owner, stop: stop}
	r.mu.Lock()
	r.processes[pid] = entry
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.processes[pid] == entry {
			delete(r.processes, pid)
		}
	}
}
func (r *Registry) List() []owned {
	out := []owned{}
	if r == nil {
		return out
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.processes {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out
}
func (r *Registry) Stop(pid int) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	p := r.processes[pid]
	r.mu.Unlock()
	// Even if the entry is reaped concurrently, this callback can only cancel
	// its original context. A reused OS PID never becomes a signal target.
	return p != nil && p.stop()
}

type executionKey struct{}
type execution struct {
	Owner
	stop func() bool
}

func WithOwner(ctx context.Context, owner Owner, stop func() bool) context.Context {
	return context.WithValue(ctx, executionKey{}, execution{owner, stop})
}
func (r *Registry) Track(ctx context.Context, pid int, cancel context.CancelFunc) func() {
	e, _ := ctx.Value(executionKey{}).(execution)
	stop := e.stop
	if stop == nil {
		stop = func() bool { cancel(); return true }
	}
	return r.Register(pid, e.Owner, stop)
}
