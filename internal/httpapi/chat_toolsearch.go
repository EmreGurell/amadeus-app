package httpapi

import (
	"context"
	"log"
	"sync"
)

// A chat's ToolSearch decision (H2.9d fix 1): whether its external MCP tools
// are deferred behind ToolSearch and CallTool is made once, by the first turn
// of the chat that has external tools (engine.ExternalTools, the auto rule),
// and every later turn takes the same shape, however the agent's tool set has
// changed: a history that names tools the list no longer has breaks
// providers and the prompt cache. The durable record is room.Store's
// session_tool_search; the process keeps its own copy beside it (like the plan
// marks), so a chat keeps its shape while the gateway runs whatever the store
// does. The gateway's -tool-search on|off overrides the record and is not
// recorded.

// toolSearchRecords is the durable record: room.Store, or a test's.
type toolSearchRecords interface {
	SetSessionToolSearch(ctx context.Context, sessionID string, deferred bool) error
	SessionToolSearch(ctx context.Context, sessionID string) (deferred, recorded bool, err error)
}

// maxRememberedToolSearch bounds the process's copy; a chat that falls out of
// it is read from the durable record again.
const maxRememberedToolSearch = 4096

// chatToolSearchMemory is HarnessDeps.toolSearchMemory; its zero value is
// ready.
type chatToolSearchMemory struct {
	mu sync.Mutex
	m  map[string]bool
}

func (c *chatToolSearchMemory) get(id string) (deferred, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	deferred, ok = c.m[id]
	return deferred, ok
}

// setOnce keeps the first decision of id; added is false when there was one.
func (c *chatToolSearchMemory) setOnce(id string, deferred bool) (added bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]bool{}
	}
	if _, ok := c.m[id]; ok {
		return false
	}
	if len(c.m) >= maxRememberedToolSearch {
		for old := range c.m {
			delete(c.m, old)
			break
		}
	}
	c.m[id] = deferred
	return true
}

// reset forgets every decision (the process's copy only); tests use it to
// stand for a restart.
func (c *chatToolSearchMemory) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m = nil
}

// toolSearchStore is the durable record; nil (an untyped nil) without one.
func toolSearchStore(deps *HarnessDeps) toolSearchRecords {
	if deps == nil {
		return nil
	}
	if deps.toolSearchRecords != nil {
		return deps.toolSearchRecords
	}
	if deps.Engine == nil || deps.Engine.Room == nil {
		return nil
	}
	return deps.Engine.Room
}

// chatToolSearchPrior is the chat's recorded decision: the process's copy
// first, then the durable record. prior is nil when there is none yet.
// noRecord is true when the record could not be read: the turn then decides
// by the auto rule and must not record that decision (it might contradict one
// already on disk).
func chatToolSearchPrior(ctx context.Context, deps *HarnessDeps, sessionID string) (prior *bool, noRecord bool) {
	if deps == nil {
		return nil, false
	}
	if deferred, ok := deps.toolSearchMemory.get(sessionID); ok {
		return &deferred, false
	}
	store := toolSearchStore(deps)
	if store == nil {
		return nil, false
	}
	deferred, recorded, err := store.SessionToolSearch(ctx, sessionID)
	if err != nil {
		log.Printf("chat: sohbetin ToolSearch kararı okunamadı (%s), bu tur kayıtsız karar veriyor: %v", sessionID, err)
		return nil, true
	}
	if !recorded {
		return nil, false
	}
	deps.toolSearchMemory.setOnce(sessionID, deferred)
	return &deferred, false
}

// recordChatToolSearch keeps a fresh decision: the process's copy first, then
// the durable record. A record that cannot be written leaves the chat's shape
// fixed while the gateway runs; after a restart the next turn with external
// tools decides again.
func recordChatToolSearch(ctx context.Context, deps *HarnessDeps, sessionID string, deferred bool) {
	if deps == nil {
		return
	}
	if !deps.toolSearchMemory.setOnce(sessionID, deferred) {
		return // decided already: the first one holds
	}
	store := toolSearchStore(deps)
	if store == nil {
		return
	}
	if err := store.SetSessionToolSearch(ctx, sessionID, deferred); err != nil {
		log.Printf("chat: sohbetin ToolSearch kararı kaydedilemedi (%s): %v", sessionID, err)
	}
}
