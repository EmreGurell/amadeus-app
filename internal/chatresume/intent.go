// Package chatresume keeps the gateway's automatic resume intents: one per
// chat, the promise to send that chat a turn once its account's usage limit
// resets, and the clock that keeps it (Scheduler). It knows nothing of HTTP or
// of how a turn is sent: the caller hands it the reset time it saw itself and
// an opaque turn recipe, and a fire callback that starts the turn.
//
// The rules are the desktop's (apps/dashboard-v2/src/lib/usage-limit-resume.ts,
// L1), restated here for a gateway that may be the only one awake: an intent is
// made only from a reset time the provider or the usage service stated; it
// fires at most once, after its state was written to disk; it never fires more
// than an hour late; intents of one account wake at least ten seconds apart,
// and when one of them fails to start the rest of that wave are dropped.
package chatresume

import (
	"encoding/json"
	"errors"
	"time"
)

// Status is where an intent is in its life.
//
//	armed → firing → fired | failed | blocked
//	armed → cancelled | stale | blocked | failed
//	blocked → armed | cancelled
//
// fired, cancelled, stale and failed are final: nothing changes them again,
// with three narrow exceptions: a fired intent may get a reason noted after its
// turn (NoteFiredTurn); a cancelled one the person cancelled (or that was
// never asked for) may be armed again for the same limit (Rearm, Arm); and
// such a one is marked obsolete for good (ReasonNewTurn) when a newer turn of
// its chat starts (CancelForChat).
// blocked is not final, but the clock never fires it on its own: its time came
// and it could not be sent unattended, so it waits for the person.
type Status string

const (
	StatusArmed     Status = "armed"
	StatusFiring    Status = "firing"
	StatusFired     Status = "fired"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
	StatusStale     Status = "stale"
	StatusBlocked   Status = "blocked"
)

// Final reports whether s never changes again.
func (s Status) Final() bool {
	switch s {
	case StatusFired, StatusFailed, StatusCancelled, StatusStale:
		return true
	}
	return false
}

// Open reports whether an intent in s still waits to be sent.
func (s Status) Open() bool { return s == StatusArmed || s == StatusBlocked }

func (s Status) known() bool {
	switch s {
	case StatusArmed, StatusFiring, StatusFired, StatusFailed, StatusCancelled, StatusStale, StatusBlocked:
		return true
	}
	return false
}

// transitionAllowed is the state machine above.
func transitionAllowed(from, to Status) bool {
	switch from {
	case StatusArmed:
		return to == StatusFiring || to == StatusCancelled || to == StatusStale || to == StatusBlocked || to == StatusFailed
	case StatusFiring:
		return to == StatusFired || to == StatusFailed || to == StatusBlocked
	case StatusBlocked:
		return to == StatusArmed || to == StatusCancelled
	}
	return false
}

// Retry sources (router.RetrySource*): where a usage limit's reset time came
// from. Only the first three are trusted to schedule anything.
const (
	SourceProvider    = "provider"
	SourceUsageWindow = "usage_window"
	SourceRetryAfter  = "retry_after"
	SourceEstimate    = "estimate"
)

// TrustedSource reports whether a reset time from source may schedule a resume:
// the provider or CLI said it, the usage service's full window resets then, or
// the server sent Retry-After. Amadeus's own estimate, or no source, never.
func TrustedSource(source string) bool {
	switch source {
	case SourceProvider, SourceUsageWindow, SourceRetryAfter:
		return true
	}
	return false
}

// The desktop's values (usage-limit-resume.ts).
const (
	// Grace is waited past the stated reset, so a clock a few seconds off
	// cannot cause a second limit error.
	Grace = 15 * time.Second
	// MinLead: a reset closer than this (or already past) is not scheduled.
	MinLead = 30 * time.Second
	// MaxLate: an intent woken later than this after its time is never sent on
	// its own (stale).
	MaxLate = time.Hour
	// AccountGap: intents of one account wake at least this far apart.
	AccountGap = 10 * time.Second
	// MaxHorizon: no reset is further off than a weekly window.
	MaxHorizon = 8 * 24 * time.Hour
)

// The gateway's own values.
const (
	// FormatVersion is the intent file's version; a file of any other is
	// left alone.
	FormatVersion = 1
	// MaxRecipeBytes bounds the stored turn recipe.
	MaxRecipeBytes = 64 << 10
	// PollInterval: the clock looks at the intents at least this often,
	// whatever its timer says (a sleeping machine, a paused container).
	PollInterval = time.Minute
	// KeepFinished: a final intent's file is removed when the clock starts
	// this long after its last change. An open one is never removed.
	KeepFinished = 30 * 24 * time.Hour
	// CloseWait bounds how long Close waits for a running fire callback.
	CloseWait = 30 * time.Second
)

// Reasons the package itself writes.
const (
	ReasonInterrupted     = "interrupted"      // found firing at start: may or may not have gone out
	ReasonAccountWaveDrop = "account_failed"   // an earlier intent of the same account failed to start
	ReasonPanic           = "fire_panic"       // the fire callback panicked
	ReasonNoTurn          = "not_started"      // the callback named neither a turn nor a reason
	ReasonSuperseded      = "superseded"       // a newer limit of the same chat took its place
	ReasonLate            = "late"             // woken more than MaxLate after its time
	ReasonNewTurn         = "new_turn_started" // CancelForChat's usual reason
	// ReasonNotRequested: the limit's turn did not ask for a resume (Plan.Off):
	// the intent is kept, cancelled, so the person can still turn it on (Rearm).
	ReasonNotRequested = "not_requested"
	// ReasonResumeLimited is noted on a fired intent whose turn ended on a
	// usage limit again (NoteFiredTurn): no new intent follows it.
	ReasonResumeLimited = "resume_hit_limit"
)

// Intent is one chat's resume promise, as it is stored.
type Intent struct {
	Version  int    `json:"version"`
	Revision uint64 `json:"revision"`
	Status   Status `json:"status"`
	// ChatID is the gateway's chat record id (the bridge's session id, a
	// native chat's record). Never part of a path.
	ChatID string `json:"chat_id"`
	// LimitTurnID is the registry id of the turn that ended on the limit.
	LimitTurnID    string `json:"limit_turn_id"`
	ConversationID string `json:"conversation_id,omitempty"`

	RetryAt     time.Time `json:"retry_at"`
	RetrySource string    `json:"retry_source"`
	Account     string    `json:"account,omitempty"`
	Brand       string    `json:"brand,omitempty"`
	FireAt      time.Time `json:"fire_at"`

	// Device is the paired device the intent was made for; empty: the owner.
	Device    string    `json:"device,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	ChangedAt time.Time `json:"changed_at"`

	// Recipe is the turn to send, opaque here (VPS-1b fills it), at most
	// MaxRecipeBytes.
	Recipe json.RawMessage `json:"recipe,omitempty"`
	// Unattended is set when the owner allowed this chat, on its own, to be
	// resumed with nobody watching although its approval mode asks nothing.
	Unattended bool `json:"unattended,omitempty"`

	FiredTurnID     string `json:"fired_turn_id,omitempty"`
	ClientMessageID string `json:"client_message_id"`
	Reason          string `json:"reason,omitempty"`

	// Kind is empty for a limit resume (every file written before wakeups
	// has none, and a limit resume is still written without it) and KindWakeup
	// for ScheduleWakeup's intent. The fields below are a wakeup's alone.
	Kind string `json:"kind,omitempty"`
	// WakeID names one wakeup: its client message id is made from it.
	WakeID string `json:"wake_id,omitempty"`
	// WakeReason is the short reason the person was shown (never Reason,
	// which is the intent's status reason).
	WakeReason string `json:"wake_reason,omitempty"`
	// Prompt is the model's note to itself, delivered when it wakes.
	Prompt string `json:"prompt,omitempty"`
	// Chain counts the wakeups in a row without the person writing: 1 for
	// the first wakeup the person approved, up to WakeMaxChain.
	Chain int `json:"chain,omitempty"`
	// NextTry holds back a wakeup whose chat was busy when its time came.
	NextTry time.Time `json:"next_try,omitzero"`
}

// ClientMessageIDFor is the fixed client message id of a resume of limitTurnID:
// the turn it sends carries it, so a client that later rebuilds the transcript
// writes the message once.
func ClientMessageIDFor(limitTurnID string) string { return "resume:" + limitTurnID }

func (in Intent) clone() Intent {
	if in.Recipe != nil {
		in.Recipe = append(json.RawMessage(nil), in.Recipe...)
	}
	return in
}

// accountKey groups the intents that must wake one at a time: one account's,
// or without an account one brand's.
func (in Intent) accountKey() string {
	if in.Account != "" {
		return "account:" + in.Account
	}
	if in.Brand != "" {
		return "brand:" + in.Brand
	}
	return ""
}

// problem is why a stored intent cannot be trusted, or nil. Its times must be
// the ones Arm would have written: fire_at exactly Grace past retry_at,
// retry_at at least MinLead after created_at, fire_at within MaxHorizon of
// created_at, and retry_at from a trusted source. Nothing after Arm changes
// those fields (setLocked, SetUnattended keep them), so an intent that breaks
// them was not written by this package and is never fired.
func (in Intent) problem() error {
	switch in.Kind {
	case "":
	case KindWakeup:
		return in.wakeupProblem()
	default:
		if in.Version != FormatVersion {
			return errUnknownVersion
		}
		return errMalformed
	}
	switch {
	case in.Version != FormatVersion:
		return errUnknownVersion
	case !in.Status.known(), in.ChatID == "", in.LimitTurnID == "",
		in.ClientMessageID != ClientMessageIDFor(in.LimitTurnID),
		in.RetryAt.IsZero(), in.FireAt.IsZero(), in.CreatedAt.IsZero(),
		len(in.Recipe) > MaxRecipeBytes, len(in.Recipe) > 0 && !json.Valid(in.Recipe):
		return errMalformed
	case !TrustedSource(in.RetrySource):
		return errBadSource
	case !in.FireAt.Equal(in.RetryAt.Add(Grace)),
		in.RetryAt.Sub(in.CreatedAt) < MinLead,
		in.FireAt.Sub(in.CreatedAt) > MaxHorizon:
		return errBadTime
	}
	return nil
}

var (
	errUnknownVersion = errors.New("unknown version")
	errMalformed      = errors.New("malformed")
	errBadSource      = errors.New("reset source not trusted")
	errBadTime        = errors.New("times inconsistent")
)
