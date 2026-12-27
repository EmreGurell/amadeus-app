package router

import (
	"context"
	"errors"
	"sync"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
)

// A streamed turn can take more user messages while it runs (H2.8b): the
// caller hands RouteStream a TurnInput, the executor opens it once the running
// process can be written to, and the caller gives messages to the turn in two
// steps - Reserve, then Deliver or Abandon - so that a message is only taken
// out of wherever the caller keeps it once the turn has promised not to end
// before the message reaches it. Nothing here knows about sessions, steers or
// harness turns; a turn whose executor cannot take input simply never opens
// the TurnInput, and every Reserve fails.

// ErrTurnInputClosed is returned by Deliver when the turn stopped taking input
// before the messages could be written (the reservation ran out, the turn
// ended or failed). Nothing was sent; the caller still owns the messages.
var ErrTurnInputClosed = errors.New("router: turn no longer takes input")

// TurnInputMessage is one user message handed to a running turn. ID is the
// caller's own and only comes back in TurnInputDelivery.
type TurnInputMessage struct {
	ID   string
	Text string
}

// TurnInputDelivery is the fate of one delivered message, reported when the
// turn's input closes. Processed: the CLI reported it started working on the
// message within this process. A delivered message that is not processed was
// written to the CLI but never acted on (the turn ended first, the process
// died, the CLI dropped it): the caller decides what becomes of it.
type TurnInputDelivery struct {
	Message   TurnInputMessage
	Processed bool
}

// TurnInputPort is the executor side of one running turn.
type TurnInputPort interface {
	// Reserve succeeds only while the turn can still take a message. While a
	// reservation is open the turn does not end; it lasts until Deliver or
	// Abandon, or until a short, fixed wait of the executor runs out (then it
	// counts as abandoned and Deliver returns ErrTurnInputClosed).
	Reserve() (TurnInputReservation, bool)
}

// TurnInputReservation is one open promise of a running turn to take input.
// Exactly one of Deliver or Abandon should be called; later calls are no-ops
// (Deliver then returns ErrTurnInputClosed).
type TurnInputReservation interface {
	Deliver([]TurnInputMessage) error
	Abandon()
}

// InputStreamExecutor is implemented by executors that can feed a running
// streamed turn (cliexec: Claude only). RouteStream uses it for a plain
// streamed turn that carries a TurnInput; compaction, attachment and image
// generation turns never take input.
type InputStreamExecutor interface {
	RunStreamWithInput(ctx context.Context, account accounts.Account, prompt string, args []string, workDir string, cliSessionID string, agent *agents.Agent, input *TurnInput, onEvent func(StreamEvent)) (Result, error)
}

// TurnInput connects a caller to whichever process of its turn currently takes
// input. One TurnInput may be opened and closed more than once (a rate-limit
// failover starts another process); deliveries accumulate across them.
type TurnInput struct {
	onOpen func()
	// processedEvents: see EmitProcessed. Set before the turn starts, only
	// read afterwards.
	processedEvents bool

	mu         sync.Mutex
	port       TurnInputPort
	deliveries []TurnInputDelivery
}

// NewTurnInput returns a TurnInput. onOpen, when set, runs every time a
// process opens it, on the executor's goroutine: it must not block (a
// non-blocking signal is what it is for: look for messages that were waiting
// before the turn could take them).
func NewTurnInput(onOpen func()) *TurnInput {
	return &TurnInput{onOpen: onOpen}
}

// EmitProcessed asks the executor to report, in stream order, the moment the
// CLI starts on a delivered message: a user_message event (Delta: the text,
// InputID: the message's ID) at the point of the CLI's own echo, never at
// acceptance. The main chat asks for it (N41): its transcript must only show
// what the model read. Harness turns do not - they record and emit the
// message when they absorb it. Call before the turn starts; returns t.
func (t *TurnInput) EmitProcessed() *TurnInput {
	if t != nil {
		t.processedEvents = true
	}
	return t
}

// EmitsProcessed reports whether EmitProcessed was asked for.
func (t *TurnInput) EmitsProcessed() bool {
	return t != nil && t.processedEvents
}

// Open is called by the executor once its process can be written to.
func (t *TurnInput) Open(port TurnInputPort) {
	if t == nil || port == nil {
		return
	}
	t.mu.Lock()
	t.port = port
	t.mu.Unlock()
	if t.onOpen != nil {
		t.onOpen()
	}
}

// Close is called by the executor once its process takes no more input, with
// every message it was delivered.
func (t *TurnInput) Close(port TurnInputPort, deliveries []TurnInputDelivery) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.port == port {
		t.port = nil
	}
	t.deliveries = append(t.deliveries, deliveries...)
}

// Reserve asks the open process, if any, for a reservation.
func (t *TurnInput) Reserve() (TurnInputReservation, bool) {
	if t == nil {
		return nil, false
	}
	t.mu.Lock()
	port := t.port
	t.mu.Unlock()
	if port == nil {
		return nil, false
	}
	return port.Reserve()
}

// Deliveries lists, in delivery order, every message the turn's processes
// reported when they closed. Read it after RouteStream has returned.
func (t *TurnInput) Deliveries() []TurnInputDelivery {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]TurnInputDelivery(nil), t.deliveries...)
}
