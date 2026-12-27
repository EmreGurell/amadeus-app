package chatresume

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"time"
	"unicode/utf8"
)

// ScheduleWakeup's intent (H7.2c): "wake me in this chat in so long". It lives
// in the limit resume's machinery (one file per chat, one clock, fire at most
// once, never more than MaxLate late) but in a directory and a Scheduler of its
// own, so a chat's limit resume and its wakeup never take each other's place,
// and the limit resume's files and rules are left exactly as they were.

// KindWakeup is Intent.Kind of a wakeup.
const KindWakeup = "wakeup"

// A wakeup's bounds.
const (
	// WakeMinDelay and WakeMaxDelay bound how far ahead the model may ask.
	WakeMinDelay = 60 * time.Second
	WakeMaxDelay = 24 * time.Hour
	// WakeMaxChain is how many wakeups may follow one another without the
	// person writing in between.
	WakeMaxChain = 5
	// WakePromptMax and WakeReasonMax are in characters.
	WakePromptMax = 2000
	WakeReasonMax = 200
	// WakeRetryGap is how long a wakeup whose chat is busy waits before it
	// looks again; it still never runs more than MaxLate after its time.
	WakeRetryGap = 30 * time.Second
)

// WakeupPlan is a new wakeup, from a tool call the person approved (or one of
// a wakeup turn's, inside the chain).
type WakeupPlan struct {
	ChatID         string
	ConversationID string
	Delay          time.Duration
	Reason         string
	Prompt         string
	// Chain is this wakeup's place in the chain: 1 for one the person just
	// approved.
	Chain  int
	Device string
	// Recipe is the turn to send, as the limit resume keeps it.
	Recipe json.RawMessage
}

// Defer is an intent whose chat cannot take a turn right now (one is running):
// it stays armed and is tried again after WakeRetryGap, until it is too late.
func Defer(reason string) Outcome { return Outcome{Defer: true, Reason: reason} }

// ClientMessageIDForWake is the fixed client message id of a wakeup's turn.
func ClientMessageIDForWake(wakeID string) string { return "wakeup:" + wakeID }

func newWakeID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// A clock-made id is still unique enough for one chat's one pending
		// wakeup; rand does not fail on the platforms the gateway runs on.
		return hex.EncodeToString([]byte(time.Now().UTC().Format("150405.000000")))
	}
	return hex.EncodeToString(b[:])
}

// wakeupProblem is why a stored wakeup cannot be trusted, or nil: its times and
// text must be what ArmWakeup would have written.
func (in Intent) wakeupProblem() error {
	switch {
	case in.Version != FormatVersion:
		return errUnknownVersion
	case !in.Status.known(), in.ChatID == "", in.WakeID == "", in.CreatedAt.IsZero(), in.FireAt.IsZero(),
		in.ClientMessageID != ClientMessageIDForWake(in.WakeID),
		in.Chain < 1, in.Chain > WakeMaxChain,
		runeCount(in.Prompt) < 1, runeCount(in.Prompt) > WakePromptMax,
		runeCount(in.WakeReason) < 1, runeCount(in.WakeReason) > WakeReasonMax,
		len(in.Recipe) > MaxRecipeBytes, len(in.Recipe) > 0 && !json.Valid(in.Recipe):
		return errMalformed
	case in.FireAt.Sub(in.CreatedAt) < WakeMinDelay, in.FireAt.Sub(in.CreatedAt) > WakeMaxDelay:
		return errBadTime
	}
	return nil
}

func runeCount(s string) int { return utf8.RuneCountInString(s) }

// ArmWakeup makes the chat's wakeup from plan, replacing the one it had: an
// open one (armed, blocked) or one still being sent is dropped for it, and
// replaced says so. A fired, failed, stale or cancelled one is only history.
// The delay must be within WakeMinDelay..WakeMaxDelay (ErrTooSoon, ErrTooFar).
func (s *Scheduler) ArmWakeup(plan WakeupPlan) (in Intent, replaced bool, err error) {
	if s == nil {
		return Intent{}, false, ErrClosed
	}
	switch {
	case plan.ChatID == "", plan.Chain < 1, plan.Chain > WakeMaxChain,
		runeCount(plan.Prompt) < 1, runeCount(plan.Prompt) > WakePromptMax,
		runeCount(plan.Reason) < 1, runeCount(plan.Reason) > WakeReasonMax,
		len(plan.Recipe) > 0 && !json.Valid(plan.Recipe):
		return Intent{}, false, ErrInvalid
	case len(plan.Recipe) > MaxRecipeBytes:
		return Intent{}, false, ErrRecipeTooLarge
	case plan.Delay < WakeMinDelay:
		return Intent{}, false, ErrTooSoon
	case plan.Delay > WakeMaxDelay:
		return Intent{}, false, ErrTooFar
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Intent{}, false, ErrClosed
	}
	if _, broken := s.broken[fileKey(plan.ChatID)]; broken {
		return Intent{}, false, ErrUnreadableRecord
	}
	now := s.clock.Now()
	revision := uint64(0)
	if old, ok := s.intents[plan.ChatID]; ok {
		revision = old.Revision
		replaced = old.Status.Open() || old.Status == StatusFiring
	}
	wakeID := newWakeID()
	next := Intent{
		Version: FormatVersion, Revision: revision + 1, Status: StatusArmed, ChatID: plan.ChatID,
		ConversationID: plan.ConversationID, FireAt: now.Add(plan.Delay).UTC(), Device: plan.Device,
		CreatedAt: now.UTC(), ChangedAt: now.UTC(), ClientMessageID: ClientMessageIDForWake(wakeID),
		Kind: KindWakeup, WakeID: wakeID, WakeReason: plan.Reason, Prompt: plan.Prompt, Chain: plan.Chain,
	}
	if len(plan.Recipe) > 0 {
		next.Recipe = append(json.RawMessage(nil), plan.Recipe...)
	}
	if committed, err := s.store.writeCommitted(next); err != nil {
		if !committed {
			return Intent{}, false, err
		}
		// The file is in place and only the directory's sync failed: it is
		// on disk, so it counts (a restart would load it), and the failure
		// is told to the log only.
		s.logf("chatresume: a wakeup was written but the directory sync failed (%s)", ErrorClass(err))
	}
	s.intents[plan.ChatID] = next
	s.poke()
	return next.clone(), replaced, nil
}

// ResetChain counts the chat's open wakeup from one again: the person wrote in
// the chat, so the wakeups since are no longer "in a row". Nothing to reset (no
// intent, not an open wakeup, a chain already at one) is not an error.
func (s *Scheduler) ResetChain(chatID string) error {
	if s == nil {
		return ErrClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	in, ok := s.intents[chatID]
	if !ok || in.Kind != KindWakeup || !in.Status.Open() || in.Chain <= 1 {
		return nil
	}
	next := in.clone()
	next.Chain = 1
	next.Revision++
	next.ChangedAt = s.clock.Now().UTC()
	if err := s.store.write(next); err != nil {
		return err
	}
	s.intents[chatID] = next
	return nil
}

// deferLocked puts a firing wakeup back to armed, to be tried after
// WakeRetryGap. Not a transition of the state machine a limit resume follows
// (firing never goes back), so it is written here, for wakeups only.
func (s *Scheduler) deferLocked(in Intent, now time.Time) error {
	next := in.clone()
	next.Status = StatusArmed
	next.Revision++
	next.ChangedAt = now.UTC()
	next.NextTry = now.Add(WakeRetryGap).UTC()
	if err := s.store.write(next); err != nil {
		return err
	}
	s.intents[next.ChatID] = next
	return nil
}

// missedLocked remembers a wakeup that will never be sent, for OnMissed (called
// once the lock is let go).
func (s *Scheduler) missedLocked(in Intent, reason string) {
	if in.Kind == KindWakeup && s.onMissed != nil {
		s.missed = append(s.missed, missedWake{in: in.clone(), reason: reason})
	}
}

type missedWake struct {
	in     Intent
	reason string
}

// flushMissed tells OnMissed of the wakeups that were lost, outside the lock.
func (s *Scheduler) flushMissed() {
	s.mu.Lock()
	list := s.missed
	s.missed = nil
	s.mu.Unlock()
	for _, m := range list {
		func() {
			defer func() {
				if recover() != nil {
					s.logf("chatresume: the missed-wakeup callback panicked")
				}
			}()
			s.onMissed(m.in, m.reason)
		}()
	}
}

// SetOnMissed wires OnMissed on a scheduler opened without it, before Start
// (the gateway opens the intents before the chat turns that tell the person
// are set up); after Start it is refused (ErrStarted).
func (s *Scheduler) SetOnMissed(fn func(in Intent, reason string)) error {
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
	s.onMissed = fn
	return nil
}

// Now is the scheduler's clock, so what is shown to the person and what the
// intents are reckoned by agree.
func (s *Scheduler) Now() time.Time {
	if s == nil {
		return time.Now()
	}
	return s.clock.Now()
}
