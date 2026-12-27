package httpapi

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"amadeus/internal/chatjournal"
	"amadeus/internal/router"
)

// H7.1d-2 fix 2, finding 1: a turn aborted on an internal error (the bind
// failed) ends its journal in an error, never in "stopped"; the person's stop
// stays a stop.
func TestJournalFinishAbortIsAnErrorNotAStop(t *testing.T) {
	bind := errors.New("bağlama başarısız")
	abort := func(err error) (context.Context, error) {
		ctx, cancel := context.WithCancelCause(context.Background())
		newChatTurnAbort(cancel)(err)
		return ctx, chatTurnAbortCause(ctx, context.Canceled)
	}
	t.Run("abort-is-an-error", func(t *testing.T) {
		ctx, err := abort(bind)
		rows := goldenTurn(t, goldenBody(), []router.StreamEvent{{Type: "text", Delta: "x"}}, ctx, err)
		td := decodeRow[chatjournal.TerminalData](t, rows[len(rows)-1])
		if td.Reason != chatjournal.TermError || !strings.Contains(td.Message, bind.Error()) {
			t.Fatalf("terminal = %+v, want error naming the bind failure", td)
		}
	})
	t.Run("abort-with-the-error-event", func(t *testing.T) {
		ctx, err := abort(bind)
		rows := goldenTurn(t, goldenBody(), []router.StreamEvent{{Type: "error", Terminal: true, Message: bind.Error()}}, ctx, err)
		td := decodeRow[chatjournal.TerminalData](t, rows[len(rows)-1])
		if td.Reason != chatjournal.TermError || td.Message != bind.Error() {
			t.Fatalf("terminal = %+v", td)
		}
	})
	t.Run("person-stop-stays-a-stop", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(nil)
		rows := goldenTurn(t, goldenBody(), []router.StreamEvent{{Type: "text", Delta: "x"}}, ctx, chatTurnAbortCause(ctx, context.Canceled))
		if r := decodeRow[chatjournal.TerminalData](t, rows[len(rows)-1]).Reason; r != chatjournal.TermStopped {
			t.Fatalf("reason = %s, want stopped", r)
		}
	})
	t.Run("stop-before-abort-stays-a-stop", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(nil)
		newChatTurnAbort(cancel)(bind)
		rows := goldenTurn(t, goldenBody(), nil, ctx, chatTurnAbortCause(ctx, context.Canceled))
		if r := decodeRow[chatjournal.TerminalData](t, rows[len(rows)-1]).Reason; r != chatjournal.TermStopped {
			t.Fatalf("reason = %s, want stopped", r)
		}
	})
}

// H7.1d-2 fix 2, finding 2: a bind failure is said once, as the turn's one
// terminal error; with a message the CLI never started on it lists it; the
// stream closes.
func TestChatBindFailureIsOneTerminalError(t *testing.T) {
	failing := func(extra goalBridgeTurn) goalBridgeTurn {
		extra.session = "another-session"
		return extra
	}
	t.Run("without-input", func(t *testing.T) {
		f, _ := newGoalBridgeLoop(t, false)
		sessionID := f.chat(t, "claude", map[string]any{"approval_mode": "full_auto"})
		f.seed(t, sessionID, 8)
		f.cli.queue(failing(goalBridgeTurn{}))
		events := f.turn(t, claudeResume("full_auto"))
		errs := eventsOf(events, "error")
		if len(errs) != 1 || !errs[0].Terminal || errs[0].Message != errChatConflict.Error() || len(errs[0].UnprocessedInputs) != 0 ||
			len(eventsOf(events, "done")) != 0 {
			t.Fatalf("events %v, errors %+v", streamTypes(events), errs)
		}
	})
	t.Run("with-unprocessed-input", func(t *testing.T) {
		f, _ := newGoalBridgeLoop(t, false)
		sessionID := f.chat(t, "claude", map[string]any{"approval_mode": "full_auto"})
		f.seed(t, sessionID, 8)
		gate := make(chan struct{})
		f.cli.queue(failing(goalBridgeTurn{acceptInput: true, gate: gate}))
		s := f.start(t, claudeResume("full_auto"))
		rec := doRequest(t, f.h, http.MethodPost, "/v1/chat/turns/"+s.turnID+"/input", `{"client_message_id":"q1","prompt":"ek"}`, nil)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("input %d %s", rec.Code, rec.Body.String())
		}
		close(gate)
		events := s.rest(t)
		errs := eventsOf(events, "error")
		if len(errs) != 1 || !errs[0].Terminal || errs[0].Message != errChatConflict.Error() ||
			!reflect.DeepEqual(errs[0].UnprocessedInputs, []string{"q1"}) || len(eventsOf(events, "done")) != 0 {
			t.Fatalf("events %v, errors %+v", streamTypes(events), errs)
		}
	})
}
