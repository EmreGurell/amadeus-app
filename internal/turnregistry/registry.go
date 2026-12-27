// Package turnregistry owns chat execution independently of HTTP subscribers.
package turnregistry

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"time"

	"amadeus/internal/harness/approval"
	"amadeus/internal/router"
)

const (
	FinishedTTL  = 24 * time.Hour
	MaxTurns     = 200      // Soft total cap: evict oldest finished first; never evict running turns.
	MaxLogBytes  = 16 << 20 // Encoded event payload bytes; stale replay cursors get an explicit error.
	MaxLogEvents = 32768    // Also bound the overhead of many tiny events.
)

var (
	ErrClosed        = errors.New("turn registry is shutting down")
	ErrCursorExpired = errors.New("turn event cursor expired")
	errTurnIDTaken   = errors.New("turn registry: turn id already in use")
)

type Info struct {
	TurnID       string `json:"turn_id"`
	SessionID    string `json:"session_id"`
	CLISessionID string `json:"cli_session_id"`
	// ConversationID is the id the client names the chat by (its saved chat's id), so another
	// client can tell a chat still has a running turn before deleting it. Empty when not given.
	ConversationID string `json:"conversation_id,omitempty"`
	// AutoResume and ClientMessageID are set only on a turn the gateway itself
	// started to resume a chat after a usage limit ("continue", and the user
	// message's fixed id resume:<limit turn>): its opening message is in no
	// event, so a client that recovers the turn writes it from these. Empty,
	// and left out of the listing, on every other turn.
	AutoResume      string    `json:"auto_resume,omitempty"`
	ClientMessageID string    `json:"client_message_id,omitempty"`
	Brand           string    `json:"brand"`
	State           string    `json:"state"`
	LastSeq         uint64    `json:"last_seq"`
	StartedAt       time.Time `json:"started_at"`
	// LastNotice is the turn's last user_notice (H7.3a: NotifyUser), its id
	// and time only - the listing is open to paired devices, the text stays in
	// the event and the journal. Absent while the turn has sent none.
	LastNotice *NoticeRef `json:"last_notice,omitempty"`
}

// NoticeRef names a notice without its text.
type NoticeRef struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

// EventUserNotice is the stream event of a notice to the person (H7.3a).
const EventUserNotice = "user_notice"

// EventUserFile is the stream event of files handed to the person (H7.3c-1).
// Its files are not tracked as generated images are: they were stored for the
// chat and stay, whether or not a client was reading when the event came.
const EventUserFile = "user_file"

// EventUserArtifact is the stream event of a page shown to the person
// (H7.3d-1), stored for the chat as EventUserFile's files are.
const EventUserArtifact = "user_artifact"

type Event struct {
	router.StreamEvent
	Seq uint64 `json:"seq"`
}

type entry struct {
	Event
	size int
}
type image struct {
	event     router.StreamEvent
	delivered bool
}
type Turn struct {
	initial     *Subscription
	failed      bool
	r           *Registry
	info        Info
	cancel      context.CancelFunc
	log         []entry
	bytes       int
	changed     chan struct{}
	done        chan struct{}
	err         error
	finishedAt  time.Time
	subscribers int
	retired     bool
	images      map[uint64]*image
	release     func(router.StreamEvent)
	// sealed is set the moment the run returns: no event is taken after it.
	sealed bool
}

type Registry struct {
	mu                            sync.Mutex
	turns                         map[string]*Turn
	closed                        bool
	now                           func() time.Time
	maxTurns, maxBytes, maxEvents int
	ttl                           time.Duration
}

func New() *Registry {
	return &Registry{turns: make(map[string]*Turn), now: time.Now, maxTurns: MaxTurns, maxBytes: MaxLogBytes, maxEvents: MaxLogEvents, ttl: FinishedTTL}
}

// Start transfers the prepared turn's cancellation and cleanup to the registry.
// run must return only after the executor has reaped its process group.
func (r *Registry) Start(info Info, cancel context.CancelFunc, run func(func(router.StreamEvent)) error, release func(router.StreamEvent)) (*Turn, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked()
	if r.closed {
		return nil, ErrClosed
	}
	// A caller that had to name the turn before it starts (a native main chat
	// builds its loop, which files checkpoints under the turn, before the
	// stream opens) passes the id it got from NewTurnID; every other caller
	// leaves it empty and gets a fresh one here.
	if info.TurnID == "" {
		info.TurnID = NewTurnID()
	} else if _, taken := r.turns[info.TurnID]; taken {
		return nil, errTurnIDTaken
	}
	info.State, info.StartedAt = "running", r.now()
	t := &Turn{r: r, info: info, cancel: cancel, changed: make(chan struct{}), done: make(chan struct{}), subscribers: 1, images: make(map[uint64]*image), release: release}
	t.initial = &Subscription{turn: t}
	r.turns[info.TurnID] = t
	r.pruneLocked()
	go func() {
		err := run(t.append)
		// The run has returned: from here the turn takes no event (fix
		// round 3, finding 2), before its cancel runs and its state changes.
		// Its own last events (done, a terminal error, usage) are all said
		// inside run, through the sink, so none is shut out.
		r.mu.Lock()
		t.sealed = true
		r.mu.Unlock()
		cancel()
		r.mu.Lock()
		defer r.mu.Unlock()
		t.err = err
		t.info.State = "completed"
		if err != nil {
			t.info.State = "failed"
		}
		if errors.Is(err, context.Canceled) {
			t.info.State = "cancelled"
		}
		// Preserve terminal failure even if its event ages out of the log window.
		if t.failed && t.info.State == "completed" {
			t.info.State = "failed"
		}

		t.finishedAt = r.now()
		close(t.done)
		t.signalLocked()
		r.pruneLocked()
	}()
	return t, nil
}

// NewTurnID is a fresh turn id, the kind Start gives a turn.
func NewTurnID() string { return "turn-" + approval.NewID() }

func (t *Turn) ID() string            { return t.info.TurnID }
func (t *Turn) Done() <-chan struct{} { return t.done }
func (t *Turn) signalLocked()         { close(t.changed); t.changed = make(chan struct{}) }
func (t *Turn) append(ev router.StreamEvent) {
	data, err := json.Marshal(ev)
	if err != nil {
		ev = router.StreamEvent{Type: "error", Message: "invalid stream event"}
		data, _ = json.Marshal(ev)
	}
	// Own a deep copy: executor buffers and pointer fields must not mutate replay.
	var retained router.StreamEvent
	_ = json.Unmarshal(data, &retained)
	ev = retained
	r := t.r
	r.mu.Lock()
	defer r.mu.Unlock()
	if t.sealed || t.info.State != "running" {
		// The run has returned (H7.3a fix round 1, finding 3): an event that
		// comes after it - a sink called late from another goroutine - is not
		// the turn's; its log, last_seq and last_notice stay as the turn
		// ended.
		return
	}
	if ev.Type == "error" {
		t.failed = true
	}
	t.info.LastSeq++
	if ev.CLISessionID != "" {
		t.info.CLISessionID = ev.CLISessionID
	}
	if ev.SessionID != "" {
		t.info.SessionID = ev.SessionID
	}
	if ev.Type == EventUserNotice && ev.NoticeID != "" && ev.At != nil {
		t.info.LastNotice = &NoticeRef{ID: ev.NoticeID, At: ev.At.UTC()}
	}
	if ev.Attachment != nil {
		t.images[t.info.LastSeq] = &image{event: ev}
	}
	// A single event exceeding the whole window cannot be retained safely.
	if len(data) > r.maxBytes {
		t.failed = true
		ev = router.StreamEvent{Type: "error", Message: "turn event exceeds log size limit"}
		data, _ = json.Marshal(ev)
	}
	for len(t.log) > 0 && (t.bytes+len(data) > r.maxBytes || len(t.log) >= r.maxEvents) {
		t.bytes -= t.log[0].size
		t.log[0] = entry{}
		t.log = t.log[1:]
	}
	t.log = append(t.log, entry{Event: Event{StreamEvent: ev, Seq: t.info.LastSeq}, size: len(data)})
	t.bytes += len(data)
	t.signalLocked()
}

// Subscription pins cleanup across concurrent ack/expiry and an in-flight write.
type Subscription struct {
	turn *Turn
	once sync.Once
}

// InitialSubscription is reserved before execution starts, so fast completion
// and eviction cannot release images before the first subscriber writes them.
func (t *Turn) InitialSubscription() *Subscription { return t.initial }
func (r *Registry) Subscribe(id string) (*Subscription, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked()
	t, ok := r.turns[id]
	if !ok {
		return nil, false
	}
	t.subscribers++
	return &Subscription{turn: t}, true
}
func (s *Subscription) Close() {
	s.once.Do(func() { t := s.turn; t.r.mu.Lock(); defer t.r.mu.Unlock(); t.subscribers--; t.cleanupLocked() })
}
func (s *Subscription) Received(seq uint64) {
	t := s.turn
	t.r.mu.Lock()
	defer t.r.mu.Unlock()
	if im := t.images[seq]; im != nil {
		im.delivered = true
	}
}
func (s *Subscription) Read(after uint64) ([]Event, bool, error, <-chan struct{}) {
	t := s.turn
	t.r.mu.Lock()
	defer t.r.mu.Unlock()
	if len(t.log) > 0 && after < t.log[0].Seq-1 {
		return nil, false, ErrCursorExpired, t.changed
	}
	events := make([]Event, 0)
	for _, e := range t.log {
		if e.Seq > after {
			events = append(events, e.Event)
			if len(events) == 64 {
				break
			}
		}
	}
	return events, t.info.State != "running", t.err, t.changed
}
func (r *Registry) List() []Info {
	watched := r.ListWatched()
	out := make([]Info, len(watched))
	for i, w := range watched {
		out[i] = w.Info
	}
	return out
}

// Watched is a listed turn with how many subscriptions are reading its events
// at the moment it was listed.
type Watched struct {
	Info
	// Watchers counts the turn's open subscriptions: the request that started
	// it while that request still streams (none on a turn the gateway started
	// itself, whose first subscription is let go at once), and every client
	// that has since attached to its event stream and not left.
	Watchers int
}

// ListWatched is List with each turn's subscriber count, both read under the
// same lock.
func (r *Registry) ListWatched() []Watched {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked()
	out := make([]Watched, 0, len(r.turns))
	for _, t := range r.turns {
		out = append(out, Watched{Info: t.info, Watchers: t.subscribers})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.Before(out[j].StartedAt) })
	return out
}
func (r *Registry) Cancel(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked()
	t, ok := r.turns[id]
	if ok {
		t.cancel()
	}
	return ok
}
func (r *Registry) Ack(id string) (found, finished bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked()
	t, ok := r.turns[id]
	if !ok {
		return false, false
	}
	if t.info.State == "running" {
		return true, false
	}
	r.retireLocked(t)
	return true, true
}
func (r *Registry) retireLocked(t *Turn) {
	delete(r.turns, t.ID())
	t.retired = true
	t.cleanupLocked()
}
func (t *Turn) cleanupLocked() {
	if !t.retired || t.subscribers != 0 {
		return
	}
	for seq, im := range t.images {
		if !im.delivered && t.release != nil {
			t.release(im.event)
		}
		delete(t.images, seq)
	}
}
func (r *Registry) pruneLocked() {
	var finished []*Turn
	for _, t := range r.turns {
		if t.info.State == "running" {
			continue
		}
		if r.now().Sub(t.finishedAt) >= r.ttl {
			r.retireLocked(t)
		} else {
			finished = append(finished, t)
		}
	}
	sort.Slice(finished, func(i, j int) bool { return finished[i].finishedAt.Before(finished[j].finishedAt) })
	for _, t := range finished {
		if len(r.turns) <= r.maxTurns {
			break
		}
		r.retireLocked(t)
	}
}

// RunCleanup reclaims expired logs/images even when no requests arrive.
func (r *Registry) RunCleanup(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.mu.Lock()
			r.pruneLocked()
			r.mu.Unlock()
		}
	}
}
func (r *Registry) Shutdown() {
	r.mu.Lock()
	r.closed = true
	turns := make([]*Turn, 0, len(r.turns))
	for _, t := range r.turns {
		t.cancel()
		turns = append(turns, t)
	}
	r.mu.Unlock()
	for _, t := range turns {
		<-t.done
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// Executors can produce images while cancellation is unwinding. Retire
	// only after they finish; attached subscribers still pin image cleanup.
	for _, t := range r.turns {
		r.retireLocked(t)
	}
}
