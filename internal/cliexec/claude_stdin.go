package cliexec

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"sync"
	"time"

	"amadeus/internal/router"
)

// Every streamed Claude turn sends its user message as stream-json on stdin
// (--input-format stream-json) and keeps stdin open until the turn's result.
// An open stdin is what lets the gateway ask the same process, after the
// result, for its own count of the context (get_context_usage): a separate
// process would not see this turn's MCP bridge, identity prompt or model, and
// the request costs no model call. The CLI exits once stdin closes.
//
// The open stdin also lets a turn take more user messages while it runs
// (H2.8b, router.TurnInput). Seen live (claude 2.1.325, two runs; not a
// documented contract): a message written while a tool runs joins the same
// CLI turn at the next tool boundary (one result); one written after the last
// boundary runs as a second CLI turn in the same process (a second init, a
// second result). With --replay-user-messages the CLI echoes each stdin user
// message, with the uuid we gave it, when it starts on it. So a result that
// arrives while a delivered message has not been echoed yet does not end the
// gateway's turn: the next result does. Should the echo never come, the turn
// ends claudeInputEchoWait after that result and the message is reported as
// not processed - a turn never hangs and a message is never silently dropped.
//
// A turn the gateway ends while a delivered message is still unstarted (that
// echo wait ran out, or a terminal error) must not leave the CLI to run the
// message on its own afterwards: nobody would see that turn, and the message
// runs again once it is back in the queue. Closing stdin does not promise
// that (what the CLI does with a queued message at end of input was never
// observed), so the process is killed (cutProcessLocked).

const claudeContextUsageRequestID = "amadeus_context_usage"

// claudeContextUsageWait bounds how long done is held for the answer (a
// variable only so tests can shorten it).
var claudeContextUsageWait = 2 * time.Second

// claudeInputReserveWait bounds an open input reservation: the caller takes
// its messages out of its own queue in between, which is a local database
// write. A reservation that outlives it counts as abandoned. A variable only
// so tests can shorten it.
var claudeInputReserveWait = 2 * time.Second

// claudeInputEchoWait bounds how long a result that did not end the turn (a
// delivered message was still unechoed) waits for that echo. The CLI starts a
// queued message right after a result (command_lifecycle "started" follows the
// result at once in the live capture), so this only runs out when the CLI
// will not act on it. Well under any turn's inactivity timeout. When it runs
// out the turn ends without the context usage request and the process is
// killed (see the note on top). A variable only so tests can shorten it.
var claudeInputEchoWait = 15 * time.Second

var claudeContextUsageRequest = []byte(`{"type":"control_request","request_id":"` + claudeContextUsageRequestID +
	`","request":{"subtype":"get_context_usage","detail":"summary"}}` + "\n")

// claudeProcessedMarker is an internal event type: "the CLI started on the
// stdin message InputID". It travels the same ordered path as the parser's
// events (so it is weighed against a result in stream order, also while
// events are parked) and never goes downstream.
const claudeProcessedMarker = "\x00claude_input_processed"

// encodeClaudeTextInput is the stdin form of a plain prompt: the same user
// message `-p <prompt>` makes, with string content as the SDK sends it (slash
// commands such as the gateway's own /compact are recognized in this form).
func encodeClaudeTextInput(prompt string) ([]byte, error) {
	encoded, err := json.Marshal(struct {
		Type    string `json:"type"`
		Message struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"message"`
	}{Type: "user", Message: struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}{Role: "user", Content: prompt}})
	if err != nil {
		return nil, fmt.Errorf("cliexec: encode Claude input: %w", err)
	}
	return append(encoded, '\n'), nil
}

type claudeTextBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// encodeClaudeTurnInput is the stdin form of a message given to a running
// turn: a fresh uuid the CLI echoes back, and the text as a content block.
// The block form does NOT keep the CLI from reading a leading "/" as a slash
// command (seen with CLI 2.1.325: a block holding "/cost" ran the command);
// callers that must not run commands from user text refuse such a message
// before it gets here (httpapi: looksLikeSlashCommand).
func encodeClaudeTurnInput(text string) (string, []byte, error) {
	id, err := newClaudeInputUUID()
	if err != nil {
		return "", nil, err
	}
	encoded, err := json.Marshal(struct {
		Type    string `json:"type"`
		UUID    string `json:"uuid"`
		Message struct {
			Role    string            `json:"role"`
			Content []claudeTextBlock `json:"content"`
		} `json:"message"`
	}{Type: "user", UUID: id, Message: struct {
		Role    string            `json:"role"`
		Content []claudeTextBlock `json:"content"`
	}{Role: "user", Content: []claudeTextBlock{{Type: "text", Text: text}}}})
	if err != nil {
		return "", nil, fmt.Errorf("cliexec: encode Claude turn input: %w", err)
	}
	return id, append(encoded, '\n'), nil
}

func newClaudeInputUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("cliexec: input uuid: %w", err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// claudeTurnIO owns one Claude process's stdin. It never blocks the stdout
// reader (a blocked reader would trip the inactivity timeout): writes happen
// on their own goroutines, and done is held - with anything that follows it
// queued behind - until the usage answer arrives, the wait runs out, the
// request cannot be written, or stdout ends.
//
// With input (H2.8b) it is also the turn's router.TurnInputPort. On top of
// the above:
//   - Reserve succeeds while the turn can still take a message: the first
//     message is written, stdin is open, no done is held or sent, no terminal
//     error went out, stdout has not ended, and no other reservation or
//     parked decision is open.
//   - While a reservation is open a done is parked (with everything after
//     it) instead of handled: Deliver or Abandon decide it. Parking never
//     blocks the reader.
//   - A done that arrives while a delivered message is unechoed is merged
//     into the partial done and does not go downstream; the next done carries
//     the sum. claudeInputEchoWait after it, without an echo, the partial goes
//     out as the turn's done, the process killed just before.
//   - A terminal error that goes out while a delivered message is unstarted
//     kills the process too.
type claudeTurnIO struct {
	stdin   io.WriteCloser
	onEvent func(router.StreamEvent)
	wait    time.Duration
	// input is set before start and only read afterwards. Nil: the turn
	// takes no input and behaves exactly as before H2.8b.
	input *router.TurnInput
	// kill ends the CLI process (and its process group) at once. Set before
	// start, with input; called at most once, under mu, and never after
	// Finish has begun (the caller reaps the process only after Finish).
	kill func()

	writeMu   sync.Mutex // one stdin write at a time, in order
	writers   sync.WaitGroup
	closeOnce sync.Once
	emitMu    sync.Mutex // downstream sees one event at a time
	drainMu   sync.Mutex // one drain of parked events at a time

	mu          sync.Mutex
	requested   bool
	held        *router.StreamEvent
	queued      []router.StreamEvent
	timer       *time.Timer
	resultTimer *time.Timer
	resultGen   int
	// doneSent: done has gone downstream; nothing may follow it (a turn the
	// CLI starts on its own while stdin is still open is not this turn's).
	doneSent  bool
	dropped   int
	firstDrop string
	// sentDone is the done that went downstream.
	sentDone *router.StreamEvent

	// Input state (H2.8b).
	open        bool // the first message is written: Reserve may succeed
	stdinClosed bool
	terminal    bool // a terminal error went downstream
	finished    bool // stdout has ended (Finish)
	reservation *claudeInputReservation
	parking     bool
	parked      []router.StreamEvent
	deliveries  []claudeDelivery
	pending     int                 // deliveries not processed yet
	partial     *router.StreamEvent // results that did not end the turn, summed
	merged      bool                // the turn's done sums more than one result
	echoTimer   *time.Timer
	echoGen     int
	writeQueue  [][]byte
	writing     bool
	killed      bool // cutProcessLocked killed the process
}

type claudeDelivery struct {
	uuid      string
	message   router.TurnInputMessage
	processed bool
}

type claudeInputReservation struct {
	io    *claudeTurnIO
	timer *time.Timer
}

func (r *claudeInputReservation) Deliver(messages []router.TurnInputMessage) error {
	return r.io.resolve(r, messages, true)
}

func (r *claudeInputReservation) Abandon() { _ = r.io.resolve(r, nil, false) }

func newClaudeTurnIO(stdin io.WriteCloser, onEvent func(router.StreamEvent)) *claudeTurnIO {
	return &claudeTurnIO{stdin: stdin, onEvent: onEvent, wait: claudeContextUsageWait}
}

// start writes the user message. stdin stays open afterwards. A turn with
// input opens it once the first message is written, so nothing given to the
// turn can reach the CLI before the message the turn is about.
func (c *claudeTurnIO) start(input []byte) {
	c.writers.Add(1)
	go func() {
		defer c.writers.Done()
		if c.write(input) != nil {
			// The process is gone or not reading; it will end on its own.
			c.closeStdin()
			return
		}
		if c.input == nil {
			return
		}
		c.mu.Lock()
		c.open = c.writableLocked()
		open := c.open
		c.mu.Unlock()
		if open {
			c.input.Open(c)
		}
	}()
}

func (c *claudeTurnIO) write(data []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err := c.stdin.Write(data)
	return err
}

func (c *claudeTurnIO) closeStdin() {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.stdinClosed = true
		c.mu.Unlock()
		_ = c.stdin.Close()
	})
}

func (c *claudeTurnIO) emit(events ...router.StreamEvent) {
	c.emitMu.Lock()
	defer c.emitMu.Unlock()
	for _, event := range events {
		c.onEvent(event)
	}
}

// writableLocked: the turn may still take a message. c.mu must be held.
func (c *claudeTurnIO) writableLocked() bool {
	return !c.stdinClosed && !c.terminal && !c.finished && c.held == nil && !c.requested && !c.doneSent
}

// Reserve implements router.TurnInputPort.
func (c *claudeTurnIO) Reserve() (router.TurnInputReservation, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.open || !c.writableLocked() || c.parking || c.reservation != nil {
		return nil, false
	}
	r := &claudeInputReservation{io: c}
	c.reservation = r
	r.timer = time.AfterFunc(claudeInputReserveWait, func() { _ = c.resolve(r, nil, false) })
	return r, true
}

// resolve closes reservation r: with deliver and messages, they are recorded
// as awaiting their echo and queued for stdin; otherwise it is abandoned. A
// done parked meanwhile is then decided, off the caller's goroutine (the
// caller may hold its own locks; the decision emits downstream).
func (c *claudeTurnIO) resolve(r *claudeInputReservation, messages []router.TurnInputMessage, deliver bool) error {
	c.mu.Lock()
	if c.reservation != r {
		c.mu.Unlock()
		if deliver && len(messages) > 0 {
			return router.ErrTurnInputClosed
		}
		return nil
	}
	c.reservation = nil
	r.timer.Stop()
	var err error
	if deliver && len(messages) > 0 {
		if !c.writableLocked() {
			err = router.ErrTurnInputClosed
		} else {
			lines := make([][]byte, 0, len(messages))
			deliveries := make([]claudeDelivery, 0, len(messages))
			for _, message := range messages {
				id, line, encodeErr := encodeClaudeTurnInput(message.Text)
				if encodeErr != nil {
					err = encodeErr
					break
				}
				lines = append(lines, line)
				deliveries = append(deliveries, claudeDelivery{uuid: id, message: message})
			}
			if err == nil {
				c.deliveries = append(c.deliveries, deliveries...)
				c.pending += len(deliveries)
				c.writeQueue = append(c.writeQueue, lines...)
				if !c.writing {
					c.writing = true
					c.writers.Add(1)
					go c.writeLoop()
				}
			}
		}
	}
	drain := c.parking && !c.finished
	if drain {
		c.writers.Add(1)
	}
	c.mu.Unlock()
	if drain {
		go func() {
			defer c.writers.Done()
			c.drainParked()
		}()
	}
	return err
}

// writeLoop writes delivered messages in delivery order. A failed write means
// the process is going away: stdin closes and what is left is not written
// (those messages stay unprocessed).
func (c *claudeTurnIO) writeLoop() {
	defer c.writers.Done()
	for {
		c.mu.Lock()
		if len(c.writeQueue) == 0 {
			c.writing = false
			c.mu.Unlock()
			return
		}
		line := c.writeQueue[0]
		c.writeQueue = c.writeQueue[1:]
		c.mu.Unlock()
		if c.write(line) != nil {
			c.mu.Lock()
			c.writeQueue, c.writing = nil, false
			c.mu.Unlock()
			c.closeStdin()
			return
		}
	}
}

// drainParked handles parked events in order. Events the reader sends
// meanwhile keep parking behind them until the list is empty.
func (c *claudeTurnIO) drainParked() {
	c.drainMu.Lock()
	defer c.drainMu.Unlock()
	for {
		c.mu.Lock()
		if len(c.parked) == 0 {
			c.parking = false
			c.mu.Unlock()
			return
		}
		event := c.parked[0]
		c.parked = c.parked[1:]
		c.mu.Unlock()
		c.dispatch(event)
	}
}

// processed is the parser's OnInputProcessed.
func (c *claudeTurnIO) processed(uuid string) {
	c.Emit(router.StreamEvent{Type: claudeProcessedMarker, InputID: uuid})
}

// applyProcessedLocked marks a delivered message as started on and returns
// it (ok false: unknown or already started). c.mu must be held.
func (c *claudeTurnIO) applyProcessedLocked(uuid string) (router.TurnInputMessage, bool) {
	for i := range c.deliveries {
		if c.deliveries[i].uuid != uuid || c.deliveries[i].processed {
			continue
		}
		c.deliveries[i].processed = true
		c.pending--
		if c.partial != nil {
			// The CLI is running the turn the partial result waited for;
			// its own result ends it now, not the echo wait.
			c.echoGen++
			if c.echoTimer != nil {
				c.echoTimer.Stop()
			}
		}
		return c.deliveries[i].message, true
	}
	return router.TurnInputMessage{}, false
}

// resultSeen is the parser's OnResult: it runs for every result line, before
// that line's events. A result that becomes done or a terminal error closes
// stdin through Emit; one the parser cannot turn into either (a shape it does
// not read) would leave the CLI waiting on stdin for a next message until the
// inactivity timeout, so stdin also closes once the usual wait runs out -
// unless the turn is still running on purpose: a done is parked or partial,
// or a delivered message is still to be started on.
func (c *claudeTurnIO) resultSeen() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.resultTimer != nil {
		if c.input == nil {
			return
		}
		c.resultTimer.Stop()
	}
	c.resultGen++
	gen := c.resultGen
	c.resultTimer = time.AfterFunc(c.wait, func() {
		c.mu.Lock()
		closeIt := gen == c.resultGen && !c.requested && c.partial == nil && !c.parking && c.reservation == nil && c.pending == 0
		c.mu.Unlock()
		if closeIt {
			// A done that did arrive owns stdin (it closes after the usage
			// answer); only a result without one is closed here.
			c.closeStdin()
		}
	})
}

// dropLocked counts an event that arrived after done. c.mu must be held.
func (c *claudeTurnIO) dropLocked(event router.StreamEvent) {
	if c.dropped == 0 {
		c.firstDrop = event.Type
	}
	c.dropped++
}

// Emit is the parser's event sink.
func (c *claudeTurnIO) Emit(event router.StreamEvent) {
	c.mu.Lock()
	if c.parking {
		c.parked = append(c.parked, event)
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	c.dispatch(event)
}

// dispatch handles one event in stream order: from the reader, or from the
// drain of parked events.
func (c *claudeTurnIO) dispatch(event router.StreamEvent) {
	c.mu.Lock()
	if c.doneSent {
		if event.Type != claudeProcessedMarker {
			c.dropLocked(event)
		}
		c.mu.Unlock()
		return
	}
	if c.held != nil {
		if event.Type != claudeProcessedMarker {
			c.queued = append(c.queued, event)
		}
		c.mu.Unlock()
		return
	}
	if event.Type == claudeProcessedMarker {
		message, ok := c.applyProcessedLocked(event.InputID)
		c.mu.Unlock()
		if ok && c.input.EmitsProcessed() {
			// In stream order, where the echo was: before whatever the CLI
			// says in answer to the message. No done can overtake it - one
			// is only sent while no delivered message waits for its echo.
			c.emit(router.StreamEvent{Type: "user_message", Delta: message.Text, InputID: message.ID})
		}
		return
	}
	if event.Type == "done" {
		if c.reservation != nil {
			// Whether this result ends the turn depends on what the open
			// reservation does: decided in resolve.
			c.parking = true
			c.parked = append(c.parked, event)
			c.mu.Unlock()
			return
		}
		if c.pending > 0 && !c.finished {
			// The CLI has a delivered message still to run: it will run it
			// as another turn, whose result ends this one.
			c.addPartialLocked(event)
			c.mu.Unlock()
			return
		}
		event = c.withPartialLocked(event)
		if !c.requested {
			c.holdLocked(event)
			c.mu.Unlock()
			c.requestUsage()
			return
		}
		sent := event
		c.sentDone = &sent
	}
	if event.Type == "error" && event.Terminal {
		c.terminal = true
		if c.pending > 0 {
			// The CLI still holds a message nobody will wait for; it ends
			// before the failure goes out.
			c.cutProcessLocked()
		}
	}
	c.mu.Unlock()
	c.emit(event)
	if event.Type == "error" && event.Terminal {
		// No result will follow a terminal failure; let the process end.
		c.closeStdin()
	}
}

// holdLocked holds the turn's done for the usage answer. c.mu must be held;
// requestUsage follows once it is released.
func (c *claudeTurnIO) holdLocked(event router.StreamEvent) {
	c.requested = true
	c.held = &event
	c.timer = time.AfterFunc(c.wait, func() { c.release(nil) })
}

func (c *claudeTurnIO) requestUsage() {
	c.writers.Add(1)
	go func() {
		defer c.writers.Done()
		if c.write(claudeContextUsageRequest) != nil {
			c.release(nil)
		}
	}()
}

// addPartialLocked folds a result that did not end the turn into the partial
// done and starts the echo wait. c.mu must be held.
func (c *claudeTurnIO) addPartialLocked(event router.StreamEvent) {
	if c.partial != nil {
		event = mergeClaudeDone(*c.partial, event)
		c.merged = true
	}
	c.partial = &event
	c.echoGen++
	gen := c.echoGen
	if c.echoTimer != nil {
		c.echoTimer.Stop()
	}
	c.echoTimer = time.AfterFunc(claudeInputEchoWait, func() { c.echoWaitExpired(gen) })
}

// withPartialLocked returns the turn's done: event plus the partial results
// before it. c.mu must be held.
func (c *claudeTurnIO) withPartialLocked(event router.StreamEvent) router.StreamEvent {
	if c.partial == nil {
		return event
	}
	event = mergeClaudeDone(*c.partial, event)
	c.partial, c.merged = nil, true
	c.echoGen++
	if c.echoTimer != nil {
		c.echoTimer.Stop()
	}
	return event
}

// echoWaitExpired ends a turn whose partial result waited in vain: the
// partial goes out as the turn's done and the unechoed messages stay
// unprocessed. An open reservation is dropped (its Deliver will fail). A
// parked done is left alone: it is decided when its reservation resolves,
// against the messages then still unechoed.
func (c *claudeTurnIO) echoWaitExpired(gen int) {
	c.mu.Lock()
	if gen != c.echoGen || c.partial == nil || c.parking || c.finished || c.held != nil || c.doneSent || c.terminal {
		c.mu.Unlock()
		return
	}
	done := *c.partial
	c.partial = nil
	if r := c.reservation; r != nil {
		c.reservation = nil
		r.timer.Stop()
	}
	// No usage request: while done was held for its answer the CLI could
	// start on the message unseen. The process ends now, before done goes
	// out, so there is no moment in which the turn is over and the CLI can
	// still start; done then goes out as it is (no breakdown, as when the
	// answer does not come).
	c.requested = true
	c.held = &done
	c.cutProcessLocked()
	c.mu.Unlock()
	c.release(nil)
}

// cutProcessLocked kills the CLI process: the gateway is ending the turn
// while a message it delivered is still unstarted, and the CLI must not go on
// to run it. Nothing happens once stdout has ended (the process is exiting,
// and the caller may reap it any moment after Finish). c.mu must be held.
func (c *claudeTurnIO) cutProcessLocked() {
	if c.kill == nil || c.killed || c.finished {
		return
	}
	c.killed = true
	c.kill()
}

// killedAfterDone reports that the process was killed by cutProcessLocked after the
// turn's done had gone downstream: its exit status is the gateway's doing and
// says nothing about the turn.
func (c *claudeTurnIO) killedAfterDone() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.killed && c.sentDone != nil
}

// mergeClaudeDone sums two results of one gateway turn. Token counts (cache
// writes too, H7.1d-1) add up;
// the costs are each result's own (claudeTurnCost), so they add up too, and
// stay unknown if either is. The session, context and fast-mode fields are
// the later result's (the context fields fall back to the earlier result's
// when the later one has none). So is the fork anchor, with no fallback: the
// later CLI turn took a user message the earlier anchor does not hold, and a
// branch from it would silently drop that message (H2.8c).
func mergeClaudeDone(earlier, later router.StreamEvent) router.StreamEvent {
	later.InputTokens += earlier.InputTokens
	later.OutputTokens += earlier.OutputTokens
	later.CacheCreationInputTokens += earlier.CacheCreationInputTokens
	if earlier.CostUSD == nil || later.CostUSD == nil {
		later.CostUSD = nil
	} else {
		sum := *earlier.CostUSD + *later.CostUSD
		later.CostUSD = &sum
	}
	if later.CLISessionID == "" {
		later.CLISessionID = earlier.CLISessionID
	}
	if later.ContextTokens == 0 && later.ContextWindow == 0 {
		later.ContextTokens, later.ContextWindow = earlier.ContextTokens, earlier.ContextWindow
	}
	return later
}

// controlResponse is the parser's control_response sink.
func (c *claudeTurnIO) controlResponse(response claudeControlResponse) {
	if response.RequestID != claudeContextUsageRequestID {
		return
	}
	var breakdown *router.ContextBreakdown
	if response.Subtype == "success" {
		breakdown = claudeContextBreakdown(response.Response)
	}
	c.release(breakdown)
}

// release sends the held done (once), then closes stdin so the process exits.
// What queued behind done came after the turn ended and is dropped.
func (c *claudeTurnIO) release(breakdown *router.ContextBreakdown) {
	c.mu.Lock()
	held, queued, requested := c.held, c.queued, c.requested
	c.held, c.queued = nil, nil
	if c.timer != nil {
		c.timer.Stop()
	}
	if held != nil {
		c.doneSent = true
		for _, event := range queued {
			c.dropLocked(event)
		}
		held.ContextBreakdown = breakdown
		sent := *held
		c.sentDone = &sent
	}
	// Take the emit lock before letting Emit run again, so an event the
	// reader sends next cannot overtake the released done.
	c.emitMu.Lock()
	c.mu.Unlock()
	if held != nil {
		c.onEvent(*held)
	}
	c.emitMu.Unlock()
	if requested {
		c.closeStdin()
	}
}

// Finish runs once stdout has ended: parked events are decided (an open
// reservation is dropped), a partial done nothing completed goes out as the
// turn's done, a still-held done goes out without a breakdown, stdin is closed
// and the writers are waited for. The turn's input then closes with every
// message it was delivered.
func (c *claudeTurnIO) Finish() {
	c.mu.Lock()
	c.finished = true
	c.requested = true
	if c.resultTimer != nil {
		c.resultTimer.Stop()
	}
	c.echoGen++
	if c.echoTimer != nil {
		c.echoTimer.Stop()
	}
	if r := c.reservation; r != nil {
		c.reservation = nil
		r.timer.Stop()
	}
	c.mu.Unlock()
	c.drainParked()
	c.mu.Lock()
	var partial *router.StreamEvent
	if c.partial != nil && c.held == nil && c.sentDone == nil && !c.terminal {
		partial = c.partial
		c.sentDone = partial
	}
	c.partial = nil
	c.mu.Unlock()
	if partial != nil {
		c.emit(*partial)
	}
	c.release(nil)
	c.closeStdin()
	c.writers.Wait()
	c.mu.Lock()
	dropped, first := c.dropped, c.firstDrop
	report := make([]router.TurnInputDelivery, 0, len(c.deliveries))
	for _, d := range c.deliveries {
		report = append(report, router.TurnInputDelivery{Message: d.message, Processed: d.processed})
	}
	c.mu.Unlock()
	if dropped > 0 {
		log.Printf("cliexec: claude: dropped %d event(s) that followed done (first: %s)", dropped, first)
	}
	if c.input != nil {
		c.input.Close(c, report)
	}
}

// turnDone is the done that went downstream, for a turn with input: it may
// sum several CLI results, and the call's Result must carry the same sum.
func (c *claudeTurnIO) turnDone() (router.StreamEvent, bool) {
	if c.input == nil {
		return router.StreamEvent{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sentDone == nil {
		return router.StreamEvent{}, false
	}
	return *c.sentDone, true
}
