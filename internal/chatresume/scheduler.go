package chatresume

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

var (
	ErrClosed           = errors.New("chatresume: closed")
	ErrNotFound         = errors.New("chatresume: no intent for this chat")
	ErrRevision         = errors.New("chatresume: intent changed since it was read")
	ErrFinal            = errors.New("chatresume: intent is final")
	ErrFiring           = errors.New("chatresume: intent is being sent")
	ErrUntrustedSource  = errors.New("chatresume: reset time is not from a trusted source")
	ErrTooSoon          = errors.New("chatresume: reset is too close or already past")
	ErrTooFar           = errors.New("chatresume: reset is beyond the horizon")
	ErrRecipeTooLarge   = errors.New("chatresume: turn recipe is too large")
	ErrInvalid          = errors.New("chatresume: invalid intent")
	ErrUnreadableRecord = errors.New("chatresume: this chat's stored intent cannot be read; it is left as it is")
	ErrAlreadyUsed      = errors.New("chatresume: this limit's resume was already used")
	ErrObsolete         = errors.New("chatresume: a newer turn of this chat replaced this limit")
	ErrStarted          = errors.New("chatresume: already started")

	errTransition = errors.New("chatresume: transition not allowed")
)

// Outcome is what a fire callback reports: the turn it started, or that the
// chat cannot be sent to unattended now (blocked, waiting for the person), or
// why it could not start a turn (failed).
type Outcome struct {
	TurnID  string
	Blocked bool
	Reason  string
	// Defer (wakeups only, see Defer): the chat is busy; try again shortly.
	Defer bool
}

// Fired is a turn that started; the callback need not wait for it to end.
func Fired(turnID string) Outcome { return Outcome{TurnID: turnID} }

// Blocked is an intent whose time came but that may not be sent unattended.
func Blocked(reason string) Outcome { return Outcome{Blocked: true, Reason: reason} }

// Failed is a turn that could not be started.
func Failed(reason string) Outcome { return Outcome{Reason: reason} }

// FireFunc starts the turn an intent describes. It gets a copy of the intent
// (status firing, already on disk) and must not block for long: it returns as
// soon as the turn has started. ctx ends when the scheduler is closed.
type FireFunc func(ctx context.Context, in Intent) Outcome

// Clock is wall time and timers, swapped in tests.
type Clock interface {
	Now() time.Time
	NewTimer(d time.Duration) Timer
}

type Timer interface {
	C() <-chan time.Time
	Stop() bool
}

type realClock struct{}

// Now drops the monotonic reading: every decision is on wall time, which a
// sleeping machine or a paused container does not stop.
func (realClock) Now() time.Time                 { return time.Now().Round(0) }
func (realClock) NewTimer(d time.Duration) Timer { return realTimer{time.NewTimer(d)} }

type realTimer struct{ t *time.Timer }

func (t realTimer) C() <-chan time.Time { return t.t.C }
func (t realTimer) Stop() bool          { return t.t.Stop() }

// Options configure a Scheduler.
type Options struct {
	// Fire starts a due intent's turn. Nil: nothing is wired to send turns
	// yet, and the scheduler is passive: it reads the directory for its
	// listing and changes nothing on disk, ever (no firing, no stale or
	// interrupted marking, no pruning).
	Fire  FireFunc
	Clock Clock
	Logf  func(string, ...any)
	// OnMissed (wakeups only) is told of a wakeup that will never be sent
	// because its time went by (ReasonLate) or the process died while it was
	// being sent (ReasonInterrupted), so the person can be told. Called off the
	// scheduler's lock, once per intent.
	OnMissed func(in Intent, reason string)
}

// Plan is a new intent, from what the gateway itself saw when a turn ended on
// a usage limit. The reset time is never a client's.
type Plan struct {
	ChatID         string
	LimitTurnID    string
	ConversationID string
	RetryAt        time.Time
	RetrySource    string
	Account        string
	Brand          string
	Device         string
	Recipe         json.RawMessage
	// Off keeps the intent without arming it: written cancelled
	// (ReasonNotRequested), under every rule an armed one meets, so the
	// person can still turn it on later (Rearm) and the gateway then has its
	// recipe. It never fires as it is.
	Off bool
}

// Scheduler is the intents' store and their clock: one goroutine (Start) wakes
// at the nearest fire time, and at least every PollInterval, and fires what is
// due, one at a time. Every change is written to disk before it is taken as
// done; the disk, under mu, is the one truth.
// firedNote is a reason noted for a fired turn.
type firedNote struct {
	turnID string
	reason string
}

type Scheduler struct {
	store *store
	fire  FireFunc
	clock Clock
	logf  func(string, ...any)

	mu      sync.Mutex
	intents map[string]Intent // by chat id; mirrors the disk
	broken  map[string]string // file keys left alone (store.load)
	// early: a reason noted (NoteFiredTurn) for the turn of a chat's firing
	// intent before its fire reported it; written with fired when the turn
	// matches, dropped otherwise.
	early   map[string]firedNote
	closed  bool
	started bool

	onMissed func(Intent, string)
	missed   []missedWake

	kick    chan struct{}
	stop    chan struct{}
	done    chan struct{}
	ctx     context.Context
	cancel  context.CancelFunc
	waiting func() // tests: the loop is about to wait
}

// Open reads the intents in dir (made 0700 if missing). Nothing fires until
// Start.
func Open(dir string, opts Options) (*Scheduler, error) {
	st, err := openStore(dir)
	if err != nil {
		return nil, err
	}
	s := &Scheduler{store: st, fire: opts.Fire, clock: opts.Clock, logf: opts.Logf, onMissed: opts.OnMissed,
		kick: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
	if s.clock == nil {
		s.clock = realClock{}
	}
	if s.logf == nil {
		s.logf = func(string, ...any) {}
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	l, err := st.load()
	if err != nil {
		return nil, err
	}
	s.intents, s.broken = l.intents, l.broken
	for key, why := range l.broken {
		s.logf("chatresume: intent file %s… left alone (%s)", key[:12], why)
	}
	return s, nil
}

// Passive reports whether nothing is wired to fire (Options.Fire nil and no
// SetFire before Start).
func (s *Scheduler) Passive() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fire == nil
}

// SetFire wires the fire callback of a scheduler opened without one, before
// Start: the gateway opens the intents before the chat turns that send them
// are set up. After Start it is refused (ErrStarted).
func (s *Scheduler) SetFire(fire FireFunc) error {
	if s == nil {
		return ErrClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closed:
		return ErrClosed
	case s.started:
		return ErrStarted
	}
	s.fire = fire
	return nil
}

// Running reports whether the clock was started and not closed.
func (s *Scheduler) Running() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started && !s.closed
}

// Start recovers what a previous process left and starts the clock. An intent
// found firing was cut off mid-send: it may have gone out, so it is never sent
// again (failed, interrupted). Final intents older than KeepFinished are
// removed. A passive scheduler does neither; its clock only idles.
func (s *Scheduler) Start() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrClosed
	}
	if s.started {
		s.mu.Unlock()
		return nil
	}
	s.started = true
	if s.fire != nil {
		now := s.clock.Now()
		for _, in := range s.sortedLocked() {
			switch {
			case in.Status == StatusFiring:
				if _, err := s.setLocked(in, StatusFailed, now, func(next *Intent) { next.Reason = ReasonInterrupted }); err != nil {
					s.logf("chatresume: an interrupted intent could not be marked failed (%s)", ErrorClass(err))
				} else {
					s.missedLocked(in, ReasonInterrupted)
				}
			case in.Status.Final() && now.Sub(in.ChangedAt) > KeepFinished:
				if err := s.store.remove(in.ChatID); err != nil {
					s.logf("chatresume: an old intent could not be removed (%s)", ErrorClass(err))
				} else {
					delete(s.intents, in.ChatID)
				}
			}
		}
	}
	s.mu.Unlock()
	s.flushMissed()
	go s.loop()
	return nil
}

// Close stops the clock. A fire callback already running is waited for, at
// most CloseWait; its result is still written. Every call after Close fails
// with ErrClosed. Safe on nil and more than once.
func (s *Scheduler) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	started := s.started
	s.mu.Unlock()
	close(s.stop)
	if !started {
		s.cancel()
		return nil
	}
	timer := s.clock.NewTimer(CloseWait)
	defer timer.Stop()
	select {
	case <-s.done:
	case <-timer.C():
		s.logf("chatresume: a resume still starting after %s; closing without it", CloseWait)
	}
	s.cancel()
	return nil
}

func (s *Scheduler) loop() {
	defer close(s.done)
	for {
		next := s.wake()
		now := s.clock.Now()
		wait := PollInterval
		if !next.IsZero() {
			if d := next.Sub(now); d < wait {
				wait = max(d, 0)
			}
		}
		timer := s.clock.NewTimer(wait)
		if s.waiting != nil {
			s.waiting()
		}
		select {
		case <-s.stop:
			timer.Stop()
			return
		case <-s.kick:
			timer.Stop()
		case <-timer.C():
		}
	}
}

func (s *Scheduler) poke() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// wake handles everything due now, one at a time, and returns when to look
// again (zero: nothing waits but the poll).
func (s *Scheduler) wake() time.Time {
	if s.fire == nil {
		return time.Time{}
	}
	var next time.Time
	later := func(at time.Time) {
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	// failedAt: an account whose resume failed to start in this pass, and when.
	failedAt := make(map[string]time.Time)
	for {
		in, at, ok := s.claimNext(failedAt, later)
		s.flushMissed()
		if !ok {
			return next
		}
		outcome := s.callFire(in)
		key := in.accountKey()
		s.mu.Lock()
		now := s.clock.Now()
		current, exists := s.intents[in.ChatID]
		if !exists || current.Status != StatusFiring || current.Revision != in.Revision {
			// Nothing else may change a firing intent (cancel loses to it):
			// only a broken invariant gets here.
			s.mu.Unlock()
			s.logf("chatresume: a firing intent changed under its fire; result dropped")
			continue
		}
		note, noted := s.early[in.ChatID]
		delete(s.early, in.ChatID)
		var err error
		switch {
		case outcome.Defer && in.Kind == KindWakeup:
			err = s.deferLocked(current, now)
		case outcome.TurnID != "":
			reason := ""
			if noted && note.turnID == outcome.TurnID {
				// The turn ended (and was noted) before its fire returned.
				reason = note.reason
			}
			_, err = s.setLocked(current, StatusFired, now, func(next *Intent) { next.FiredTurnID, next.Reason = outcome.TurnID, reason })
		case outcome.Blocked:
			_, err = s.setLocked(current, StatusBlocked, now, func(next *Intent) { next.Reason = outcome.Reason })
		default:
			reason := outcome.Reason
			if reason == "" {
				reason = ReasonNoTurn
			}
			_, err = s.setLocked(current, StatusFailed, now, func(next *Intent) { next.Reason = reason })
			if key != "" {
				failedAt[key] = at
			}
		}
		s.mu.Unlock()
		if err != nil {
			// The disk still says firing: on the next start it is failed as
			// interrupted, never sent again.
			s.logf("chatresume: a resume's result could not be written (%s)", ErrorClass(err))
		}
	}
}

// claimNext picks the next due intent, marks it firing on disk and returns it
// with the time it was claimed. On the way it marks late intents stale and
// drops (failed) the due intents of an account whose resume failed in this
// pass; one that must wait for its account's gap, or its time, is reported to
// later.
func (s *Scheduler) claimNext(failedAt map[string]time.Time, later func(time.Time)) (Intent, time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Intent{}, time.Time{}, false
	}
	now := s.clock.Now()
	lastFired := s.lastFiredLocked()
	for _, in := range s.sortedLocked() {
		if in.Status != StatusArmed {
			continue
		}
		if in.FireAt.After(now) {
			later(in.FireAt)
			continue
		}
		if now.Sub(in.FireAt) > MaxLate {
			if _, err := s.setLocked(in, StatusStale, now, func(next *Intent) { next.Reason = ReasonLate }); err != nil {
				s.logf("chatresume: a late intent could not be marked stale (%s)", ErrorClass(err))
			} else {
				s.missedLocked(in, ReasonLate)
			}
			continue
		}
		if in.NextTry.After(now) {
			// A wakeup whose chat was busy: looked at again at its retry time.
			later(in.NextTry)
			continue
		}
		key := in.accountKey()
		if key != "" {
			if failed, ok := failedAt[key]; ok && !in.FireAt.After(failed) {
				if _, err := s.setLocked(in, StatusFailed, now, func(next *Intent) { next.Reason = ReasonAccountWaveDrop }); err != nil {
					s.logf("chatresume: an intent could not be dropped after its account failed (%s)", ErrorClass(err))
				}
				continue
			}
			if last, ok := lastFired[key]; ok {
				// A clock set back leaves last in the future: wait one gap
				// from now, never longer.
				ready := last.Add(AccountGap)
				if ready.After(now.Add(AccountGap)) {
					ready = now.Add(AccountGap)
				}
				if now.Before(ready) {
					later(ready)
					continue
				}
			}
		}
		firing, err := s.setLocked(in, StatusFiring, now, nil)
		if err != nil {
			// Not on disk as firing: not sent. Tried again on a later wake.
			s.logf("chatresume: an intent could not be marked firing; not sent (%s)", ErrorClass(err))
			later(now.Add(PollInterval))
			continue
		}
		return firing.clone(), now, true
	}
	return Intent{}, time.Time{}, false
}

// lastFiredLocked is, per account, the latest time one of its intents was
// claimed (firing) or sent.
func (s *Scheduler) lastFiredLocked() map[string]time.Time {
	out := make(map[string]time.Time)
	for _, in := range s.intents {
		key := in.accountKey()
		if key == "" {
			continue
		}
		if in.Status == StatusFired || in.Status == StatusFiring {
			if in.ChangedAt.After(out[key]) {
				out[key] = in.ChangedAt
			}
		}
	}
	return out
}

func (s *Scheduler) callFire(in Intent) (out Outcome) {
	defer func() {
		if recovered := recover(); recovered != nil {
			s.logf("chatresume: the fire callback panicked")
			out = Failed(ReasonPanic)
		}
	}()
	return s.fire(s.ctx, in)
}

// sortedLocked is the intents by fire time, then chat id.
func (s *Scheduler) sortedLocked() []Intent {
	out := make([]Intent, 0, len(s.intents))
	for _, in := range s.intents {
		out = append(out, in)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].FireAt.Equal(out[j].FireAt) {
			return out[i].FireAt.Before(out[j].FireAt)
		}
		return out[i].ChatID < out[j].ChatID
	})
	return out
}

// setLocked moves in to status, writes it and, once it is on disk, takes it as
// the intent. A move the state machine does not allow is refused.
func (s *Scheduler) setLocked(in Intent, status Status, now time.Time, change func(*Intent)) (Intent, error) {
	if !transitionAllowed(in.Status, status) {
		return in, fmt.Errorf("%w: %s cannot become %s", errTransition, in.Status, status)
	}
	next := in.clone()
	next.Status = status
	next.Revision++
	next.ChangedAt = now.UTC()
	if change != nil {
		change(&next)
	}
	if err := s.store.write(next); err != nil {
		return in, err
	}
	s.intents[next.ChatID] = next
	return next, nil
}

// Arm makes the chat's intent from plan. The reset time must be trusted, at
// least MinLead ahead and within MaxHorizon. The chat's earlier intent:
//   - for the same limit and still open (armed, blocked) or firing: returned
//     as it is (arming twice is one intent);
//   - for the same limit and fired, failed or stale: refused (ErrAlreadyUsed),
//     so a limit's resume is sent at most once; cancelled: armed again;
//   - for another limit: replaced, an open one is cancelled (superseded) by
//     it; a firing one refuses (ErrFiring).
func (s *Scheduler) Arm(plan Plan) (Intent, error) {
	if s == nil {
		return Intent{}, ErrClosed
	}
	if plan.ChatID == "" || plan.LimitTurnID == "" || plan.RetryAt.IsZero() {
		return Intent{}, ErrInvalid
	}
	if !TrustedSource(plan.RetrySource) {
		return Intent{}, ErrUntrustedSource
	}
	if len(plan.Recipe) > MaxRecipeBytes {
		return Intent{}, ErrRecipeTooLarge
	}
	if len(plan.Recipe) > 0 && !json.Valid(plan.Recipe) {
		return Intent{}, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Intent{}, ErrClosed
	}
	if _, broken := s.broken[fileKey(plan.ChatID)]; broken {
		return Intent{}, ErrUnreadableRecord
	}
	now := s.clock.Now()
	retryAt := plan.RetryAt.UTC()
	if retryAt.Sub(now) < MinLead {
		return Intent{}, ErrTooSoon
	}
	fireAt := retryAt.Add(Grace)
	if fireAt.Sub(now) > MaxHorizon {
		return Intent{}, ErrTooFar
	}
	revision := uint64(0)
	if old, ok := s.intents[plan.ChatID]; ok {
		revision = old.Revision
		switch {
		case old.Status == StatusFiring:
			if old.LimitTurnID == plan.LimitTurnID {
				return old.clone(), nil
			}
			return old.clone(), ErrFiring
		case old.LimitTurnID == plan.LimitTurnID && old.Status.Open():
			return old.clone(), nil
		case old.LimitTurnID == plan.LimitTurnID && old.Status != StatusCancelled:
			return old.clone(), ErrAlreadyUsed
		case old.Status.Open():
			s.logf("chatresume: a newer limit replaces a chat's open intent (%s)", ReasonSuperseded)
		}
	}
	in := Intent{
		Version: FormatVersion, Revision: revision + 1, Status: StatusArmed,
		ChatID: plan.ChatID, LimitTurnID: plan.LimitTurnID, ConversationID: plan.ConversationID,
		RetryAt: retryAt, RetrySource: plan.RetrySource, Account: plan.Account, Brand: plan.Brand,
		FireAt: fireAt, Device: plan.Device, CreatedAt: now.UTC(), ChangedAt: now.UTC(),
		ClientMessageID: ClientMessageIDFor(plan.LimitTurnID),
	}
	if plan.Off {
		in.Status, in.Reason = StatusCancelled, ReasonNotRequested
	}
	if len(plan.Recipe) > 0 {
		in.Recipe = append(json.RawMessage(nil), plan.Recipe...)
	}
	if err := s.store.write(in); err != nil {
		return Intent{}, err
	}
	s.intents[in.ChatID] = in
	if !plan.Off {
		s.poke()
	}
	return in.clone(), nil
}

// Rearm is a person's "turn it on" for the chat's intent they read at
// revision, from what is stored (the reset time is never theirs):
//   - armed: returned as it is;
//   - blocked: armed again (the caller decided it may now be sent); it still
//     never fires more than MaxLate after its time;
//   - cancelled by the person, or kept off (ReasonNotRequested): armed again
//     under Arm's rules, from now (the reset must still be MinLead ahead,
//     ErrTooSoon), without the unattended permission it may have had;
//   - cancelled because a newer turn started (or a newer limit replaced it):
//     refused, ErrObsolete;
//   - fired, failed, stale: refused, ErrAlreadyUsed; firing: ErrFiring.
func (s *Scheduler) Rearm(chatID string, revision uint64) (Intent, error) {
	if s == nil {
		return Intent{}, ErrClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Intent{}, ErrClosed
	}
	in, ok := s.intents[chatID]
	switch {
	case !ok:
		return Intent{}, ErrNotFound
	case in.Revision != revision:
		return in.clone(), ErrRevision
	}
	now := s.clock.Now()
	switch in.Status {
	case StatusArmed:
		return in.clone(), nil
	case StatusFiring:
		return in.clone(), ErrFiring
	case StatusBlocked:
		next, err := s.setLocked(in, StatusArmed, now, func(next *Intent) { next.Reason = "" })
		if err == nil {
			s.poke()
		}
		return next.clone(), err
	case StatusCancelled:
		if obsoleteReason(in.Reason) {
			return in.clone(), ErrObsolete
		}
		if in.RetryAt.Sub(now) < MinLead {
			return in.clone(), ErrTooSoon
		}
		if in.FireAt.Sub(now) > MaxHorizon {
			return in.clone(), ErrTooFar
		}
		next := in.clone()
		next.Status, next.Reason, next.Unattended = StatusArmed, "", false
		next.Revision++
		next.CreatedAt, next.ChangedAt = now.UTC(), now.UTC()
		if err := s.store.write(next); err != nil {
			return in.clone(), err
		}
		s.intents[chatID] = next
		s.poke()
		return next.clone(), nil
	}
	return in.clone(), ErrAlreadyUsed
}

// NoteFiredTurn writes reason on the chat's fired intent whose turn is turnID
// (its status and times stay): what became of the turn it sent, for the card
// (ReasonResumeLimited). The turn may end before its fire reports it: on an
// intent still firing the reason is kept and written with fired when the fire
// names turnID (dropped when it does not). Anything else is left alone
// (ErrNotFound).
func (s *Scheduler) NoteFiredTurn(chatID, turnID, reason string) (Intent, error) {
	if s == nil {
		return Intent{}, ErrClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Intent{}, ErrClosed
	}
	in, ok := s.intents[chatID]
	if ok && in.Status == StatusFiring && turnID != "" {
		if s.early == nil {
			s.early = make(map[string]firedNote)
		}
		s.early[chatID] = firedNote{turnID: turnID, reason: reason}
		return in.clone(), nil
	}
	if !ok || in.Status != StatusFired || turnID == "" || in.FiredTurnID != turnID {
		return Intent{}, ErrNotFound
	}
	if in.Reason == reason {
		return in.clone(), nil
	}
	next := in.clone()
	next.Reason = reason
	next.Revision++
	next.ChangedAt = s.clock.Now().UTC()
	if err := s.store.write(next); err != nil {
		return in.clone(), err
	}
	s.intents[chatID] = next
	return next.clone(), nil
}

// CancelForChat cancels the chat's open intent: a new turn started in it, or
// the chat is going away. Idempotent: no intent, or one already final, is
// left as it is (returned with a nil error; ErrNotFound when there is none).
// An intent being sent is not cancelled (ErrFiring): the send won the race.
//
// With ReasonNewTurn a cancelled intent that could still be turned on (kept
// off, or cancelled by the person) is marked obsolete for good: its reason
// becomes ReasonNewTurn, on disk, so Rearm refuses it, also after a restart.
func (s *Scheduler) CancelForChat(chatID, reason string) (Intent, error) {
	if s == nil {
		return Intent{}, ErrClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Intent{}, ErrClosed
	}
	in, ok := s.intents[chatID]
	if !ok {
		return Intent{}, ErrNotFound
	}
	switch {
	case in.Status == StatusFiring:
		return in.clone(), ErrFiring
	case in.Status == StatusCancelled && reason == ReasonNewTurn && !obsoleteReason(in.Reason):
		next := in.clone()
		next.Reason = ReasonNewTurn
		next.Revision++
		next.ChangedAt = s.clock.Now().UTC()
		if err := s.store.write(next); err != nil {
			return in.clone(), err
		}
		s.intents[chatID] = next
		return next.clone(), nil
	case !in.Status.Open():
		return in.clone(), nil
	}
	next, err := s.setLocked(in, StatusCancelled, s.clock.Now(), func(next *Intent) { next.Reason = reason })
	return next.clone(), err
}

// obsoleteReason: a cancelled intent with this reason was replaced by a newer
// turn or limit of its chat and is never turned on again.
func obsoleteReason(reason string) bool {
	return reason == ReasonNewTurn || reason == ReasonSuperseded
}

// Cancel is a person's cancel of the intent they read at revision.
func (s *Scheduler) Cancel(chatID string, revision uint64, reason string) (Intent, error) {
	return s.change(chatID, revision, func(in Intent, now time.Time) (Intent, error) {
		return s.setLocked(in, StatusCancelled, now, func(next *Intent) { next.Reason = reason })
	})
}

// SetUnattended records the owner's choice to let this chat's intent be sent
// with nobody watching (only the owner may; the caller checks). Allowing it on
// a blocked intent arms it again; it still never fires more than MaxLate after
// its time.
func (s *Scheduler) SetUnattended(chatID string, revision uint64, allowed bool) (Intent, error) {
	return s.change(chatID, revision, func(in Intent, now time.Time) (Intent, error) {
		if in.Status == StatusBlocked && allowed {
			next, err := s.setLocked(in, StatusArmed, now, func(next *Intent) { next.Unattended, next.Reason = true, "" })
			if err == nil {
				s.poke()
			}
			return next, err
		}
		next := in.clone()
		next.Unattended = allowed
		next.Revision++
		next.ChangedAt = now.UTC()
		if err := s.store.write(next); err != nil {
			return in, err
		}
		s.intents[chatID] = next
		return next, nil
	})
}

func (s *Scheduler) change(chatID string, revision uint64, apply func(Intent, time.Time) (Intent, error)) (Intent, error) {
	if s == nil {
		return Intent{}, ErrClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Intent{}, ErrClosed
	}
	in, ok := s.intents[chatID]
	switch {
	case !ok:
		return Intent{}, ErrNotFound
	case in.Revision != revision:
		return in.clone(), ErrRevision
	case in.Status == StatusFiring:
		return in.clone(), ErrFiring
	case in.Status.Final():
		return in.clone(), ErrFinal
	}
	next, err := apply(in, s.clock.Now())
	return next.clone(), err
}

// Get is the chat's intent, final ones included.
func (s *Scheduler) Get(chatID string) (Intent, bool, error) {
	if s == nil {
		return Intent{}, false, ErrClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Intent{}, false, ErrClosed
	}
	in, ok := s.intents[chatID]
	return in.clone(), ok, nil
}

// List is every intent, final ones included, by fire time.
func (s *Scheduler) List() ([]Intent, error) {
	if s == nil {
		return nil, ErrClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrClosed
	}
	out := s.sortedLocked()
	for i := range out {
		out[i] = out[i].clone()
	}
	return out, nil
}
