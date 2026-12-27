package approval

import (
	"errors"
	"slices"
	"time"
)

// ErrAskExpired ends an Ask nobody answered in its gate's time (AskExpiry).
var ErrAskExpired = errors.New("onay zaman aşımı")

// AskExpiry gives a gate's cards of some tools an end (H7.3e-1a fix 1): one
// nobody answers in After is a refusal, and the turn goes on without the call.
// An Ask has none otherwise, on purpose (Broker.Ask); this is for a tool whose
// call a turn can do without - a sub-agent's notice, file or page - whose card
// would hold the turn, and what waits for it, for as long as nobody looks.
type AskExpiry struct {
	// Tools are the tools whose cards end: an ask rule's and the one the tool
	// opens itself (ConfirmAs). Any other card of the gate waits as ever.
	Tools []string
	After time.Duration
	// Timer gives what fires once d is over and what lets go of it; nil is the
	// wall clock's.
	Timer func(d time.Duration) (fired <-chan time.Time, stop func())
}

func (e *AskExpiry) start() (fired <-chan time.Time, stop func()) {
	if e.Timer != nil {
		return e.Timer(e.After)
	}
	t := time.NewTimer(e.After)
	return t.C, func() { t.Stop() }
}

// WithAskExpiry ends e's cards (AskExpiry).
func WithAskExpiry(e AskExpiry) Option { return func(g *Gate) { g.askExpiry = &e } }

// expiryOf is the end of tool's cards, nil when they have none.
func (g *Gate) expiryOf(tool string) *AskExpiry {
	if g.askExpiry == nil || g.askExpiry.After <= 0 || !slices.Contains(g.askExpiry.Tools, tool) {
		return nil
	}
	return g.askExpiry
}

// Expired reports whether r was withdrawn because its time was over
// (AttachWithWithdrawals): its turn goes on and no answer is of use, also
// where a request abandoned otherwise stays answerable (a native turn's).
func (r Request) Expired() bool { return r.expired }
