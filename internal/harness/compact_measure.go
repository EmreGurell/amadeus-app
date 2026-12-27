package harness

import (
	"container/list"
	"encoding/binary"
	"hash"
	"hash/fnv"
	"sync"
)

// Context measurement (H2.7a). How full the window is rests on the provider's
// own counters of the last successful request; only what was appended after
// that request is estimated from its size.
const (
	// estimateBytesPerToken converts bytes to tokens for everything that has
	// not been measured yet. Deliberately pessimistic (more tokens than real):
	// English prose runs ~4 bytes/token, code and JSON ~3-3.5, and Turkish
	// text more tokens per byte still (two-byte letters, agglutinated words).
	// 3 overestimates the first two and is close for the third, so an estimate
	// errs towards compacting a little early, never towards overflowing.
	estimateBytesPerToken = 3
	// estimateMessageOverheadTokens is added per message for the role and
	// framing tokens every wire format spends on it.
	estimateMessageOverheadTokens = 4
	// ContextLedgerMaxSessions bounds how many sessions the process remembers a
	// measurement for; the least recently used is dropped first. A dropped
	// session only means its next Run starts from an estimate.
	ContextLedgerMaxSessions = 512
)

// estimateTokens is the pessimistic token estimate of n bytes.
func estimateTokens(n int) int {
	if n <= 0 {
		return 0
	}
	return (n + estimateBytesPerToken - 1) / estimateBytesPerToken
}

func messageBytes(m Message) int {
	n := len(m.Role) + len(m.Content) + len(m.Reasoning) + len(m.ToolCallID) + len(m.ToolName)
	for _, c := range m.ToolCalls {
		n += len(c.ID) + len(c.Name) + len(c.Input)
	}
	return n
}

// estimateMessage estimates m, its images at the model's cost (mc).
func estimateMessage(m Message, mc mediaCost) int {
	n := estimateTokens(messageBytes(m)) + estimateMessageOverheadTokens
	for _, r := range m.Media {
		n += mc.tokens(r)
	}
	return n
}

func estimateMessages(msgs []Message, mc mediaCost) int {
	total := 0
	for _, m := range msgs {
		total += estimateMessage(m, mc)
	}
	return total
}

// estimatePrefix estimates the fixed part of every request: system prompt and
// tool schemas.
func estimatePrefix(system string, schemas []ToolSchema) int {
	n := len(system)
	for _, s := range schemas {
		n += len(s.Name) + len(s.Description) + len(s.Parameters)
	}
	return estimateTokens(n)
}

// contextMark is one measurement: Tokens were in the context after the
// response that made the conversation Count messages long, and Sum is the
// fingerprint of those Count messages. A later Run trusts Tokens only when its
// own conversation still starts with exactly those messages.
type contextMark struct {
	Tokens int
	Count  int
	Sum    uint64
}

// ContextLedger keeps the last measurement of each session across Runs: a
// Loop is rebuilt for every turn, and without this the next Run would start
// from an estimate of the whole conversation. One per process (gateway,
// `amadeus chat`), like tools.FileStateManager; safe for concurrent use;
// bounded by ContextLedgerMaxSessions. Memory only - after a restart the first
// Run estimates.
type ContextLedger struct {
	max int

	mu      sync.Mutex
	entries map[string]*list.Element // value: *ledgerEntry
	order   *list.List               // front = most recently used
}

type ledgerEntry struct {
	session string
	mark    contextMark
}

// NewContextLedger returns a ledger with the default bound.
func NewContextLedger() *ContextLedger { return newContextLedger(ContextLedgerMaxSessions) }

func newContextLedger(max int) *ContextLedger {
	if max <= 0 {
		max = ContextLedgerMaxSessions
	}
	return &ContextLedger{max: max, entries: make(map[string]*list.Element), order: list.New()}
}

// WithContextLedger shares a process-wide ledger with the Loop. Without one
// the Loop keeps its own, which still carries a measurement from one Run to
// the next on the same Loop (`amadeus chat`).
func WithContextLedger(c *ContextLedger) Option {
	return func(l *Loop) {
		if c != nil {
			l.ledger = c
		}
	}
}

func (c *ContextLedger) get(session string) (contextMark, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.entries[session]
	if !ok {
		return contextMark{}, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*ledgerEntry).mark, true
}

func (c *ContextLedger) put(session string, mark contextMark) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[session]; ok {
		el.Value.(*ledgerEntry).mark = mark
		c.order.MoveToFront(el)
		return
	}
	c.entries[session] = c.order.PushFront(&ledgerEntry{session: session, mark: mark})
	for c.order.Len() > c.max {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.entries, oldest.Value.(*ledgerEntry).session)
	}
}

// Forget drops the session's measurement.
func (c *ContextLedger) Forget(session string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[session]; ok {
		c.order.Remove(el)
		delete(c.entries, session)
	}
}

// fingerprint is a running FNV-64a over a conversation, fed one message at a
// time so the loop never re-hashes what it already hashed. Not a security
// boundary: a collision would only make the loop trust a stale count, which
// the overflow path still catches.
type fingerprint struct {
	h     hash.Hash64
	count int
}

func newFingerprint() *fingerprint { return &fingerprint{h: fnv.New64a()} }

// advance feeds msgs[f.count:] and returns the sum over msgs. msgs must start
// with the messages already fed.
func (f *fingerprint) advance(msgs []Message) uint64 {
	for ; f.count < len(msgs); f.count++ {
		writeMessage(f.h, msgs[f.count])
	}
	return f.h.Sum64()
}

func writeMessage(h hash.Hash64, m Message) {
	number := func(v int) {
		var n [8]byte
		binary.LittleEndian.PutUint64(n[:], uint64(v))
		h.Write(n[:])
	}
	// Length-prefixed, so no two different messages feed the same bytes.
	field := func(s string) {
		number(len(s))
		h.Write([]byte(s))
	}
	field(m.Role)
	field(m.Content)
	field(m.ToolCallID)
	field(m.ToolName)
	if m.IsError {
		number(1)
	} else {
		number(0)
	}
	number(len(m.ToolCalls))
	for _, c := range m.ToolCalls {
		field(c.ID)
		field(c.Name)
		field(string(c.Input))
	}
	// Only when present, so a conversation without it hashes as before.
	if m.Reasoning != "" {
		field("reasoning")
		field(m.Reasoning)
	}
	// Only when present, so a conversation without images hashes as before.
	if len(m.Media) > 0 {
		number(len(m.Media))
		for _, r := range m.Media {
			field(r.SHA256)
		}
	}
}

// contextState is one Run's view of how full the window is.
type contextState struct {
	session string
	ledger  *ContextLedger
	window  int
	// media is the model's image cost (mediaCost), for every estimate.
	media mediaCost
	// measured tokens were in the context after the response that left the
	// conversation measuredCount messages long; 0 means nothing measured
	// (fresh Run without a ledger mark, or right after a compaction).
	measured      int
	measuredCount int
	// lastInput is the input size of the last successful request (input +
	// cache read + cache write), what done reports as ContextTokens.
	lastInput int
	// justCompacted is set by a compaction and cleared by the next successful
	// model request: two compactions in a row, or an overflow right after one,
	// means compaction cannot make room.
	justCompacted bool
	fp            *fingerprint
}

// newContextState picks up the session's last measurement when the
// conversation still starts with the messages it was taken over.
func (l *Loop) newContextState(sessionID string, messages []Message) *contextState {
	cs := &contextState{session: sessionID, ledger: l.ledgerFor(sessionID), window: l.window(), media: l.mediaCost(), fp: newFingerprint()}
	if mark, ok := cs.ledger.get(cs.ledgerKey()); ok && mark.Tokens > 0 && mark.Count <= len(messages) {
		if cs.fp.advance(messages[:mark.Count]) == mark.Sum {
			cs.measured, cs.measuredCount = mark.Tokens, mark.Count
		} else {
			cs.fp = newFingerprint()
		}
	}
	return cs
}

// ledgerFor is the shared ledger for a session with an id; a session without
// one uses the Loop's private ledger, so two id-less callers sharing a
// process ledger never read each other's numbers.
func (l *Loop) ledgerFor(sessionID string) *ContextLedger {
	if sessionID == "" || l.ledger == nil {
		return l.ownLedger
	}
	return l.ledger
}

func (cs *contextState) ledgerKey() string { return cs.session }

// observe records a successful response: messages already ends with the
// assistant message it produced.
func (cs *contextState) observe(res ProviderResult, messages []Message) {
	input := res.InputTokens + res.CacheReadInputTokens + res.CacheCreationInputTokens
	cs.justCompacted = false
	cs.lastInput = input
	total := input + res.OutputTokens
	if total <= 0 {
		// An adapter (or fake) that reports no usage measures nothing.
		cs.measured, cs.measuredCount = 0, 0
		return
	}
	cs.measured, cs.measuredCount = total, len(messages)
	cs.ledger.put(cs.ledgerKey(), contextMark{Tokens: total, Count: len(messages), Sum: cs.fp.advance(messages)})
}

// reset forgets the measurement after the conversation was rewritten.
func (cs *contextState) reset() {
	cs.measured, cs.measuredCount = 0, 0
	cs.fp = newFingerprint()
	cs.justCompacted = true
}

// estimate is the context size a request with messages would have: the last
// measurement plus an estimate of what came after it, or an estimate of the
// whole request when nothing is measured.
//
// The messages are estimated as the request carries them, TodoWrite reminder
// notes included (withTodoReminders, H2.9e): the threshold is about what the
// provider gets. Notes inside the measured part were in the measured request.
func (cs *contextState) estimate(system string, schemas []ToolSchema, messages []Message) int {
	sent := withTodoReminders(withMemoryNotes(messages))
	if cs.measured > 0 && cs.measuredCount <= len(sent) {
		return cs.measured + estimateMessages(sent[cs.measuredCount:], cs.media)
	}
	return estimatePrefix(system, schemas) + estimateMessages(sent, cs.media)
}

// measuredWhole reports the measurement when it covers the whole of messages,
// the only case a "before" size is a real count and not an estimate.
func (cs *contextState) measuredWhole(messages []Message) int {
	if cs.measured > 0 && cs.measuredCount == len(messages) {
		return cs.measured
	}
	return 0
}
