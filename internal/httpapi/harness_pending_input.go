package httpapi

import (
	"context"
	"encoding/json"
	"log"
	"path/filepath"
	"strings"
	"sync"

	"amadeus/internal/harness"
	"amadeus/internal/harness/sessionlog"
)

// afterPendingInputPoll is a test seam: it runs after every poll of a native
// turn's pending input source, outside its lock, with the number of messages
// the poll handed to the loop. Nil outside tests.
var afterPendingInputPoll func(turnID string, delivered int)

// steerJoinsRunningTurn reports whether a queued command may join the running
// native turn as a mid-turn user message (H2.8a), and returns its decoded
// body when it may.
//
// Only a client's own turn.steer addressed to this very turn qualifies (its
// origin names the turn the steer endpoint was called for; a steer queued
// before H2.8a names none and never joins), and only one that asks for
// nothing the running turn is not: same agent and working directory, no
// other account or model, no attachments, no pre-approved grants (they would
// never reach the running turn's gate), no turn cap of its own and no
// inherited approval mode. Anything else - a room delivery (turn.start from
// the server), a steer for another model or directory, one written for an
// earlier turn that a room delivery has since followed - stays queued and
// runs as a turn of its own, as before.
//
// Account and model are compared as stored. A steer that names neither asks
// for none and joins whatever the running turn runs on: that is the steer the
// desktop sends, while the room delivery it steers is pinned to its
// participant's account (seen live 2026-11-21: requiring equal fields kept
// every such steer queued). A steer that does name one joins only a turn that
// stores the same; if the running turn left it to the agent's default, the
// steer waits for its own turn rather than guessing what the default is.
// A model the steer endpoint filled in itself (origin model_filled: a brand
// participant's steer gets the first usable account's model, which need not
// be the model of the account the room pinned the running turn to) is not one
// the steer names.
func steerJoinsRunningTurn(running harnessStreamRequest, cmd sessionlog.Command) (harnessStreamRequest, bool) {
	var steer harnessStreamRequest
	if cmd.Type != "turn.steer" || cmd.ActorKind != sessionlog.ActorClient || cmd.SessionID != running.SessionID {
		return steer, false
	}
	var origin struct {
		TargetTurnID string `json:"target_turn_id"`
		ModelFilled  bool   `json:"model_filled"`
	}
	if err := json.Unmarshal(cmd.Origin, &origin); err != nil || origin.TargetTurnID == "" || origin.TargetTurnID != running.TurnID {
		return steer, false
	}
	if err := json.Unmarshal(cmd.Payload, &steer); err != nil {
		return steer, false
	}
	switch {
	case strings.TrimSpace(steer.Prompt) == "",
		steer.SessionID != running.SessionID,
		steer.AgentID != running.AgentID,
		steer.AccountID != "" && steer.AccountID != running.AccountID,
		steer.Model != "" && !origin.ModelFilled && steer.Model != running.Model,
		!sameWorkdir(steer.WorkDir, running.WorkDir),
		len(steer.Attachments) != 0,
		len(steer.PreApproved) != 0,
		steer.MaxTurns != 0 && steer.MaxTurns != running.MaxTurns,
		steer.InheritedApprovalMode != "":
		return steer, false
	}
	return steer, true
}

// sameWorkdir compares two working directories as directories: a steer's is
// resolved by validateWorkdir, a room delivery's is taken as the room stored
// it.
func sameWorkdir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

// nativePendingInput builds the PendingInput source of one native turn
// attempt: every poll absorbs the steers queued behind the turn that may join
// it (sessionlog.AbsorbQueuedSteers, which records their user.message events
// in the same transaction) and returns them in queue order.
//
// prior are the steers earlier attempts of this same turn already absorbed
// (sessionlog.AbsorbedSteers, read by the caller before the attempt starts):
// a retried attempt starts the conversation over, so they are handed to the
// model again at its first boundary, without a second user.message event.
//
// Held under eventMu, the lock every recorder access of the turn takes:
// assistant text streamed so far is flushed to the log first, so it lands
// before the user.message events, and the recorder is not written by anyone
// else in between. recorder points at the attempt's recorder variable.
//
// anchor is the inbox claim the attempt runs under (nil for a directly
// streamed turn): once that claim no longer holds - the turn finished, or the
// lease was lost and another attempt took over - nothing is absorbed. A poll
// that fails absorbs nothing: the steers stay queued and become the next
// turn, as before.
func (d *HarnessDeps) nativePendingInput(running harnessStreamRequest, anchor *sessionlog.Claim, prior []sessionlog.AbsorbedCommand,
	eventMu *sync.Mutex, recorder **harnessEventRecorder) harness.PendingInputSource {
	delivered := make(map[string]bool)
	return func(ctx context.Context) []harness.PendingInput {
		out := func() []harness.PendingInput {
			eventMu.Lock()
			defer eventMu.Unlock()
			if r := *recorder; r != nil {
				if r.Terminal() {
					return nil
				}
				if err := r.flushAssistant(context.Background()); err != nil {
					log.Printf("httpapi: %s turunda asistan metni yazılamadı, bekleyen mesajlar alınmadı: %v", running.TurnID, err)
					return nil
				}
			}
			fresh, err := d.Events.AbsorbQueuedSteers(ctx, sessionlog.AbsorbRequest{
				SessionID: running.SessionID, TurnID: running.TurnID, Anchor: anchor,
				Accept: func(cmd sessionlog.Command) (json.RawMessage, bool) {
					steer, ok := steerJoinsRunningTurn(running, cmd)
					if !ok {
						return nil, false
					}
					return mustJSON(map[string]any{
						"content": steer.Prompt, "command_id": cmd.ID, "steer_turn_id": steer.TurnID,
					}), true
				},
			})
			if err != nil && ctx.Err() == nil {
				// A cancelled turn rolls the transaction back; nothing to say.
				log.Printf("httpapi: %s turunda bekleyen mesajlar alınamadı: %v", running.TurnID, err)
			}
			var inputs []harness.PendingInput
			for _, list := range [][]sessionlog.AbsorbedCommand{prior, fresh} {
				for _, absorbed := range list {
					id := absorbed.Item.Command.ID
					if delivered[id] {
						continue
					}
					var steer harnessStreamRequest
					if err := json.Unmarshal(absorbed.Item.Command.Payload, &steer); err != nil {
						log.Printf("httpapi: emilen %s komutu çözümlenemedi: %v", id, err)
						continue
					}
					delivered[id] = true
					inputs = append(inputs, harness.PendingInput{ID: id, Text: steer.Prompt})
				}
			}
			prior = nil
			return inputs
		}()
		if afterPendingInputPoll != nil {
			afterPendingInputPoll(running.TurnID, len(out))
		}
		return out
	}
}
