package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"unicode"

	"amadeus/internal/harness/sessionlog"
	"amadeus/internal/router"
)

// afterCLIInputFeed is a test seam: it runs after every attempt to feed a
// running Claude CLI turn, outside every lock, with the number of messages
// handed to the CLI (0 when nothing could be: no reservation, nothing to take,
// delivery refused). Nil outside tests.
var afterCLIInputFeed func(turnID string, delivered int)

// cliTurnInput feeds one attempt of a queued Claude CLI or bridge turn with
// the steers written while it runs (H2.8b). Unlike the native turn (H2.8a),
// which polls at its own boundaries, a CLI turn is fed from outside: the steer
// endpoint signals the session's running turn after queueing (signal), and the
// turn signals itself once its process can take input (router.TurnInput's
// onOpen), which picks up steers queued before that. A lost signal loses
// nothing: the steer stays queued and runs as the next turn.
//
// Every feed, on the attempt's own goroutine:
//  1. reserves the running turn's input; if the turn can no longer take a
//     message, nothing is absorbed;
//  2. under eventMu, flushes the assistant text streamed so far and absorbs
//     the queued steers that may join the turn (sessionlog.AbsorbQueuedSteers,
//     same rule as H2.8a: steerJoinsRunningTurn), which records their
//     user.message events under the running turn - at the moment the turn
//     accepts them, before the CLI reads them at its next tool boundary;
//  3. delivers them (with the steers earlier attempts of this turn absorbed,
//     on the first feed), or abandons the reservation if there are none.
//
// What the CLI never acted on is settled when the attempt ends
// (settleCLITurnInput).
type cliTurnInput struct {
	d        *HarnessDeps
	ctx      context.Context
	running  harnessStreamRequest
	anchor   *sessionlog.Claim
	eventMu  *sync.Mutex
	recorder **harnessEventRecorder
	input    *router.TurnInput

	kick chan struct{}
	stop chan struct{}
	done chan struct{}

	// Owned by the loop goroutine until done is closed.
	// prior: steers earlier attempts of this turn absorbed, not handed to
	// this attempt's CLI yet.
	prior []router.TurnInputMessage
	// taken: every message this attempt is answerable for - prior and
	// freshly absorbed - in order.
	taken []router.TurnInputMessage
}

// startCLITurnInput registers the input of one Claude CLI turn attempt for
// its session and starts feeding it. stopCLITurnInput must follow.
func (d *HarnessDeps) startCLITurnInput(ctx context.Context, running harnessStreamRequest, anchor *sessionlog.Claim,
	prior []sessionlog.AbsorbedCommand, eventMu *sync.Mutex, recorder **harnessEventRecorder) *cliTurnInput {
	t := &cliTurnInput{
		d: d, ctx: ctx, running: running, anchor: anchor, eventMu: eventMu, recorder: recorder,
		kick: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}),
	}
	for _, absorbed := range prior {
		var steer harnessStreamRequest
		if err := json.Unmarshal(absorbed.Item.Command.Payload, &steer); err != nil {
			log.Printf("httpapi: emilen %s komutu çözümlenemedi: %v", absorbed.Item.Command.ID, err)
			continue
		}
		message := router.TurnInputMessage{ID: absorbed.Item.Command.ID, Text: steer.Prompt}
		t.prior = append(t.prior, message)
		t.taken = append(t.taken, message)
	}
	t.input = router.NewTurnInput(t.signal)
	d.runningMu.Lock()
	if d.cliInputs == nil {
		d.cliInputs = make(map[string]*cliTurnInput)
	}
	d.cliInputs[running.SessionID] = t
	d.runningMu.Unlock()
	go t.loop()
	return t
}

// signalTurnInput tells the session's running Claude CLI turn, if any, that
// a steer was queued for it.
func (d *HarnessDeps) signalTurnInput(sessionID string) {
	d.runningMu.Lock()
	t := d.cliInputs[sessionID]
	d.runningMu.Unlock()
	if t != nil {
		t.signal()
	}
}

// signal never blocks: signals that arrive while one is pending collapse into
// it (the feed takes everything queued by then).
func (t *cliTurnInput) signal() {
	select {
	case t.kick <- struct{}{}:
	default:
	}
}

func (t *cliTurnInput) loop() {
	defer close(t.done)
	for {
		select {
		case <-t.stop:
			return
		case <-t.kick:
			t.feed()
		}
	}
}

// stop ends feeding and unregisters the input; once it returns the loop's
// state may be read.
func (t *cliTurnInput) close() {
	t.d.runningMu.Lock()
	if t.d.cliInputs[t.running.SessionID] == t {
		delete(t.d.cliInputs, t.running.SessionID)
	}
	t.d.runningMu.Unlock()
	close(t.stop)
	<-t.done
}

func (t *cliTurnInput) feed() {
	delivered := 0
	defer func() {
		if afterCLIInputFeed != nil {
			afterCLIInputFeed(t.running.TurnID, delivered)
		}
	}()
	reservation, ok := t.input.Reserve()
	if !ok {
		return
	}
	messages := t.take()
	if len(messages) == 0 {
		reservation.Abandon()
		return
	}
	if err := reservation.Deliver(messages); err != nil {
		// Taken but not handed over: settled when the attempt ends.
		log.Printf("httpapi: %s turuna alınan mesajlar CLI'a verilemedi: %v", t.running.TurnID, err)
		return
	}
	delivered = len(messages)
}

// take absorbs what may join the turn and returns, in order, the earlier
// attempts' steers not yet handed to this attempt followed by the fresh ones.
func (t *cliTurnInput) take() []router.TurnInputMessage {
	t.eventMu.Lock()
	defer t.eventMu.Unlock()
	r := *t.recorder
	if r == nil || r.Terminal() {
		return nil
	}
	if err := r.flushAssistant(context.Background()); err != nil {
		log.Printf("httpapi: %s turunda asistan metni yazılamadı, bekleyen mesajlar alınmadı: %v", t.running.TurnID, err)
		return nil
	}
	fresh, err := t.d.Events.AbsorbQueuedSteers(t.ctx, sessionlog.AbsorbRequest{
		SessionID: t.running.SessionID, TurnID: t.running.TurnID, Anchor: t.anchor,
		Accept: func(cmd sessionlog.Command) (json.RawMessage, bool) {
			steer, ok := steerJoinsRunningTurn(t.running, cmd)
			if !ok || looksLikeSlashCommand(steer.Prompt) {
				return nil, false
			}
			return mustJSON(map[string]any{
				"content": steer.Prompt, "command_id": cmd.ID, "steer_turn_id": steer.TurnID,
			}), true
		},
	})
	if err != nil && t.ctx.Err() == nil {
		log.Printf("httpapi: %s turunda bekleyen mesajlar alınamadı: %v", t.running.TurnID, err)
	}
	messages := t.prior
	t.prior = nil
	for _, absorbed := range fresh {
		var steer harnessStreamRequest
		if err := json.Unmarshal(absorbed.Item.Command.Payload, &steer); err != nil {
			log.Printf("httpapi: emilen %s komutu çözümlenemedi: %v", absorbed.Item.Command.ID, err)
			continue
		}
		message := router.TurnInputMessage{ID: absorbed.Item.Command.ID, Text: steer.Prompt}
		messages = append(messages, message)
		t.taken = append(t.taken, message)
		// The stream sees the message join; the recorder does not write it
		// again (the absorbing transaction did).
		if err := r.Record(context.Background(), router.StreamEvent{Type: "user_message", Delta: steer.Prompt, InputID: message.ID}); err != nil {
			log.Printf("httpapi: %s turunda mesaj olayı işlenemedi: %v", t.running.TurnID, err)
		}
	}
	return messages
}

// unprocessed lists, in order, the command ids of messages this attempt took
// that the CLI never reported acting on: not delivered at all, or delivered
// and never started (the turn ended first, the process died). Call after
// close and after the driver has returned.
func (t *cliTurnInput) unprocessed() []string {
	processed := make(map[string]bool)
	for _, delivery := range t.input.Deliveries() {
		if delivery.Processed {
			processed[delivery.Message.ID] = true
		}
	}
	var ids []string
	for _, message := range t.taken {
		if !processed[message.ID] {
			ids = append(ids, message.ID)
		}
	}
	return ids
}

// settleCLITurnInput runs when a Claude CLI turn attempt has completed
// successfully, before turn.completed is recorded: messages the turn took but
// the CLI never acted on go back to the queue, in their original place, and
// run as the next turn. A turn that succeeded must not leave a message it
// accepted unanswered.
//
// A failed or interrupted attempt settles nothing here: a retried attempt
// hands every steer the turn absorbed to its CLI again together with the
// prompt (the prompt is sent again too), and a turn that fails for good or is
// interrupted keeps them, with the same fate as its prompt (H2.8a's rule).
func (d *HarnessDeps) settleCLITurnInput(ctx context.Context, t *cliTurnInput) error {
	ids := t.unprocessed()
	if len(ids) == 0 {
		return nil
	}
	requeued, err := d.Events.RequeueAbsorbedSteers(ctx, sessionlog.RequeueRequest{
		SessionID: t.running.SessionID, TurnID: t.running.TurnID, Anchor: t.anchor, CommandIDs: ids,
	})
	if err != nil {
		return err
	}
	if len(requeued) != len(ids) && t.anchor != nil {
		// The claim no longer holds (lease lost): the attempt that took
		// over read the absorbed steers when it started and owns them.
		return errors.New("httpapi: işlenmemiş mesajlar kuyruğa döndürülemedi: tur sahipliği kayboldu")
	}
	return nil
}

// looksLikeSlashCommand reports whether the Claude CLI would take text for one
// of its slash commands rather than for something to tell the model. Seen
// with the real CLI (2.1.325, 2026-11-20): a message written to a running
// turn's stdin that starts with "/" is run as a command (/cost answered from
// the CLI itself, as a turn of its own) - as a content block just as much as
// a plain string. Such a steer is never written into a running turn: it stays
// queued and runs as the next turn, exactly as before H2.8b. (What a turn's
// own prompt starting with "/" does there is an older, separate question.)
//
// What counts as "starts with" is deliberately wider than TrimSpace: format
// and control characters in front (a BOM, a zero-width space) are skipped
// too, since it is not known what the CLI itself skips. Too wide only sends
// an odd message to the next turn.
func looksLikeSlashCommand(text string) bool {
	rest := strings.TrimLeftFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	})
	return strings.HasPrefix(rest, "/")
}
