package httpapi

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
)

// A chat's approval mode against a turn the gateway sends on its own (the
// automatic resume, VPS-1b). The person's choice is recorded per chat
// (room.Store.SessionApprovalMode) and reaches a running turn's gate
// (Broker.SetChatMode); a gateway turn must never run wider than that choice,
// and never writes it.
//
// Both sides take the chat's mode lock (chatModes):
//   - POST /v1/chat/approval-mode holds it while it records the choice and
//     narrows the live gate, and narrows every gateway turn of the chat that
//     is set up but has no gate attached yet (its gatewayTurnMode).
//   - A gateway turn takes it before it starts (claimGatewayTurnMode): the
//     recorded choice is read again, the narrower of it and the turn's own
//     mode is kept on the turn's gatewayTurnMode, and a turn whose mode would
//     ask nothing without the owner's permission (unattended), or whose chat's
//     choice cannot be read, does not start.
//   - It takes it again every time it attaches a gate (gatewayTurnMode.attach,
//     a bridge turn once per account it tries): the recorded choice is read
//     again and the gate set to the narrower of it and the kept mode before it
//     is attached, so any change after that reaches the live gate.
//
// Lock order: the chat's mode lock, then the room store and the broker; the
// lock is never held by a turn past its gate's attachment.

var (
	// errGatewayModeUnknown: the chat's recorded choice could not be read.
	errGatewayModeUnknown = errors.New("chat: the chat's approval mode could not be read")
	// errGatewayModeUnattended: the turn would ask nothing, and the owner did
	// not allow it to run unattended.
	errGatewayModeUnattended = errors.New("chat: the chat's approval mode asks nothing and running unattended was not allowed")
	// errGatewayModeInvalid: the chat's recorded choice is no approval mode a
	// goal turn knows (H7.1b fix 1): it is not guessed.
	errGatewayModeInvalid = errors.New("chat: the chat's recorded approval mode is not a known mode")
)

// chatModeLocks are the per-chat mode locks. A chat's entry lives while
// someone holds or waits for its lock, or a gateway turn of it keeps a mode.
type chatModeLocks struct {
	mu    sync.Mutex
	chats map[string]*chatModeLock
}

type chatModeLock struct {
	mu sync.Mutex
	// refs: holders and waiters of mu, and live gatewayTurnModes (under
	// chatModeLocks.mu).
	refs int
	// turns: the chat's gateway turns' kept modes (under mu).
	turns map[*gatewayTurnMode]struct{}
}

var chatModes chatModeLocks

// lock takes chatID's mode lock; extra more references are kept with it (a
// gatewayTurnMode's own).
func (l *chatModeLocks) lock(chatID string, extra int) *chatModeLock {
	l.mu.Lock()
	if l.chats == nil {
		l.chats = make(map[string]*chatModeLock)
	}
	c := l.chats[chatID]
	if c == nil {
		c = &chatModeLock{turns: make(map[*gatewayTurnMode]struct{})}
		l.chats[chatID] = c
	}
	c.refs += 1 + extra
	l.mu.Unlock()
	c.mu.Lock()
	return c
}

// unlock lets chatID's mode lock go and drops release references with it.
func (l *chatModeLocks) unlock(chatID string, c *chatModeLock, release int) {
	c.mu.Unlock()
	l.mu.Lock()
	c.refs -= release
	if c.refs <= 0 && l.chats[chatID] == c {
		delete(l.chats, chatID)
	}
	l.mu.Unlock()
}

// narrowLocked narrows the kept mode of every gateway turn of the chat to
// mode (never widens it). The caller holds the chat's lock.
func (c *chatModeLock) narrowLocked(mode agents.ApprovalMode) {
	for m := range c.turns {
		m.mode = narrowerApprovalMode(m.mode, mode)
	}
}

// gatewayTurnMode is the approval mode a gateway turn of a chat keeps from
// before it starts to its end. mode is read and written under the chat's lock.
type gatewayTurnMode struct {
	chatID     string
	unattended bool
	// strict (a goal turn's, claimGoalTurnMode): a recorded choice that is no
	// known mode refuses the gate instead of leaving the kept mode as it is.
	strict bool
	mode   agents.ApprovalMode
	once   sync.Once
	// handedOff: the turn's runner owns the kept mode and releases it when
	// it ends (handOff). Before that the claimer releases it on every way
	// out, a panic included (releaseUnlessHandedOff).
	handedOff atomic.Bool
}

// recordedChatModeFault, set by tests, stands in for the store's read of a
// chat's recorded mode (a read that fails, a value that is no mode).
var recordedChatModeFault func(chatID string) (string, error)

// knownApprovalMode reports one of the three modes a chat runs on.
func knownApprovalMode(m agents.ApprovalMode) bool {
	switch m {
	case agents.ApprovalModeAsk, agents.ApprovalModeAutoRisky, agents.ApprovalModeFullAuto:
		return true
	}
	return false
}

// recordedChatMode is the chat's recorded approval mode choice; empty when
// there is none (or no store records any: syncSessionApprovalMode records
// nothing then either).
func recordedChatMode(ctx context.Context, deps *HarnessDeps, chatID string) (agents.ApprovalMode, error) {
	if fault := recordedChatModeFault; fault != nil {
		mode, err := fault(chatID)
		if err != nil {
			return "", errGatewayModeUnknown
		}
		return agents.ApprovalMode(mode), nil
	}
	if deps == nil || deps.Engine == nil || deps.Engine.Room == nil {
		return "", nil
	}
	mode, err := deps.Engine.Room.SessionApprovalMode(ctx, chatID)
	if err != nil {
		return "", errGatewayModeUnknown
	}
	return agents.ApprovalMode(mode), nil
}

// claimGatewayTurnMode is a gateway turn's mode before it starts: the
// narrower of own (valid, not empty) and the chat's recorded choice, kept
// until release, and returned as it was read (the kept one may only narrow
// after). It refuses (nil) a chat whose choice cannot be read, and a
// mode other than ask without unattended.
func claimGatewayTurnMode(ctx context.Context, deps *HarnessDeps, chatID string, own agents.ApprovalMode, unattended bool) (*gatewayTurnMode, agents.ApprovalMode, error) {
	return claimGatewayTurnModeFor(ctx, deps, chatID, own, unattended, false)
}

// claimWakeupTurnMode is a wakeup turn's mode (H7.2c): claimGatewayTurnMode
// with the person's card as the consent to run unattended, and a recorded
// choice that is no known mode narrowing the turn to ask (the limit resume's
// claim leaves the recipe's mode then, as it always did).
func claimWakeupTurnMode(ctx context.Context, deps *HarnessDeps, chatID string, own agents.ApprovalMode) (*gatewayTurnMode, agents.ApprovalMode, error) {
	return claimGatewayTurnModeFor(ctx, deps, chatID, own, true, true)
}

func claimGatewayTurnModeFor(ctx context.Context, deps *HarnessDeps, chatID string, own agents.ApprovalMode, unattended, unknownIsAsk bool) (*gatewayTurnMode, agents.ApprovalMode, error) {
	c := chatModes.lock(chatID, 0)
	current, err := recordedChatMode(ctx, deps, chatID)
	if err != nil {
		chatModes.unlock(chatID, c, 1)
		return nil, "", err
	}
	if unknownIsAsk && current != "" && !knownApprovalMode(current) {
		current = agents.ApprovalModeAsk
	}
	mode := narrowerApprovalMode(own, current)
	if mode != agents.ApprovalModeAsk && !unattended {
		chatModes.unlock(chatID, c, 1)
		return nil, "", errGatewayModeUnattended
	}
	m := &gatewayTurnMode{chatID: chatID, unattended: unattended, mode: mode}
	c.turns[m] = struct{}{}
	// The lock's reference stays with m until release.
	chatModes.unlock(chatID, c, 0)
	return m, mode, nil
}

// claimGoalTurnMode is a goal turn's mode before it starts (H7.1b): the
// chat's recorded choice as it is now, read once under the chat's mode lock
// and kept to the turn's end like any gateway turn's. Nothing is guessed
// (fix 1): a choice that cannot be read, or that is no known mode, refuses
// the turn (errGatewayModeUnknown, errGatewayModeInvalid). Only a chat with
// no choice recorded at all (none written yet, or no store to write one)
// runs on last, the mode the chat's last turn ran on, when that is a known
// mode; else on ask. The kept mode is strict: a record that turns into no
// mode later refuses the gate too (attach).
//
// It is the one place a gateway turn runs a mode other than ask without the
// owner's unattended permission: the person approved the goal on its card,
// and that approval is their consent to its turns running on the chat's mode
// as it is (owner's decision). Nothing widens it: a chat in ask keeps its cards
// (the turn waits on them), a narrower choice made later narrows the turn
// (gatewayTurnMode.attach), and a choice that cannot be read refuses it.
func claimGoalTurnMode(ctx context.Context, deps *HarnessDeps, chatID string, last agents.ApprovalMode) (*gatewayTurnMode, agents.ApprovalMode, error) {
	c := chatModes.lock(chatID, 0)
	current, err := recordedChatMode(ctx, deps, chatID)
	if err != nil {
		chatModes.unlock(chatID, c, 1)
		return nil, "", err
	}
	var mode agents.ApprovalMode
	switch {
	case current == "":
		mode = agents.ApprovalModeAsk
		if knownApprovalMode(last) {
			mode = last
		}
	case knownApprovalMode(current):
		mode = current
	default:
		chatModes.unlock(chatID, c, 1)
		return nil, "", errGatewayModeInvalid
	}
	m := &gatewayTurnMode{chatID: chatID, unattended: true, strict: true, mode: mode}
	c.turns[m] = struct{}{}
	// The lock's reference stays with m until release.
	chatModes.unlock(chatID, c, 0)
	return m, mode, nil
}

// agentsMode is a recorded mode string (a resume recipe's) as a mode.
func agentsMode(s string) agents.ApprovalMode { return agents.ApprovalMode(s) }

// handOff marks the kept mode as the turn runner's from here on: set where
// the runner is known to run (the turn registry took it), the runner's own
// deferred release is then the one that counts. Safe on nil.
func (m *gatewayTurnMode) handOff() {
	if m != nil {
		m.handedOff.Store(true)
	}
}

// releaseUnlessHandedOff is the claimer's cleanup, deferred right after the
// claim: it releases the kept mode unless the runner took it, so an error, an
// early return or a panic before the hand-off leaves neither the mode nor the
// chat's lock entry behind. Safe on nil and more than once.
func (m *gatewayTurnMode) releaseUnlessHandedOff() {
	if m != nil && !m.handedOff.Load() {
		m.release()
	}
}

// release forgets the kept mode (the turn ended, or never started). Safe on
// nil and more than once.
func (m *gatewayTurnMode) release() {
	if m == nil {
		return
	}
	m.once.Do(func() {
		c := chatModes.lock(m.chatID, 0)
		delete(c.turns, m)
		chatModes.unlock(m.chatID, c, 2)
	})
}

// chatGatewayGateAttached, set by tests, is told of every gateway turn's gate
// attached, with its mode, right after the chat's lock is let go.
var chatGatewayGateAttached func(chatID string, mode agents.ApprovalMode)

// attach sets gate to the narrower of the kept mode and the chat's recorded
// choice, read again now, and attaches it as the chat's live gate, all under
// the chat's lock: a change of the chat's mode is either seen here or reaches
// the attached gate. A nil m (a gateway turn without a kept mode), another
// chat's session or a choice that cannot be read refuses.
func (m *gatewayTurnMode) attach(ctx context.Context, deps *HarnessDeps, sessionID string, gate *approval.Gate) (func(), error) {
	if m == nil || m.chatID != sessionID || deps == nil || deps.Broker == nil || gate == nil {
		return nil, errGatewayModeUnknown
	}
	c := chatModes.lock(m.chatID, 0)
	current, err := recordedChatMode(ctx, deps, m.chatID)
	if err != nil {
		chatModes.unlock(m.chatID, c, 1)
		return nil, err
	}
	if m.strict && current != "" && !knownApprovalMode(current) {
		chatModes.unlock(m.chatID, c, 1)
		return nil, errGatewayModeInvalid
	}
	mode := narrowerApprovalMode(m.mode, current)
	if mode != agents.ApprovalModeAsk && !m.unattended {
		chatModes.unlock(m.chatID, c, 1)
		return nil, errGatewayModeUnattended
	}
	if err := gate.SetMode(mode); err != nil {
		chatModes.unlock(m.chatID, c, 1)
		return nil, err
	}
	m.mode = mode
	detach := deps.Broker.AttachChatGate(m.chatID, gate)
	chatModes.unlock(m.chatID, c, 1)
	if chatGatewayGateAttached != nil {
		chatGatewayGateAttached(m.chatID, mode)
	}
	return detach, nil
}
