package harness

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/harness/tools"
	"amadeus/internal/router"
)

// brokenRecorder fails whichever half it is told to and counts calls.
type brokenRecorder struct {
	mu                  sync.Mutex
	failRequest         bool
	failResponse        bool
	requests, responses int
}

func (r *brokenRecorder) RecordRequest(context.Context, RequestRecord) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests++
	if r.failRequest {
		return "", errors.New("disk dolu")
	}
	return "id", nil
}

func (r *brokenRecorder) RecordResponse(context.Context, string, ResponseRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.responses++
	if r.failResponse {
		return errors.New("disk dolu")
	}
	return nil
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	return &buf
}

// A recorder that cannot write must not cost the user the turn: the run ends
// exactly as it would without a recorder, and each failure is logged once.
func TestRecorderFailureDoesNotFailTheTurn(t *testing.T) {
	for _, tc := range []struct {
		name          string
		rec           *brokenRecorder
		wantResponses int
		wantLogLines  int
	}{
		// No id, so no response is attempted: 2 requests -> 2 log lines.
		{"request", &brokenRecorder{failRequest: true}, 0, 2},
		{"response", &brokenRecorder{failResponse: true}, 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			buf := captureLog(t)
			reg := tools.NewRegistry()
			reg.Register(&echoTool{name: "Read"})
			script := func() *scriptedProvider {
				return &scriptedProvider{turns: []ProviderResult{
					{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("1", "Read", `{}`)}, InputTokens: 3},
					{StopReason: StopEndTurn, Content: "bitti", OutputTokens: 4},
				}}
			}

			var plainEvents, recEvents []router.StreamEvent
			plain, err := newLoop(t, script(), reg).Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "oku"}, collect(&plainEvents))
			if err != nil {
				t.Fatal(err)
			}
			got, err := newLoop(t, script(), reg, WithRequestRecorder(tc.rec)).Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "oku"}, collect(&recEvents))
			if err != nil {
				t.Fatalf("kayıt hatası turu düşürdü: %v", err)
			}
			if got.StopReason != plain.StopReason || got.Turns != plain.Turns || got.ToolCalls != plain.ToolCalls ||
				got.InputTokens != plain.InputTokens || got.OutputTokens != plain.OutputTokens || len(got.Messages) != len(plain.Messages) {
				t.Fatalf("sonuç değişti:\n got %+v\nwant %+v", got, plain)
			}
			if len(recEvents) != len(plainEvents) {
				t.Fatalf("olaylar değişti: %d vs %d", len(recEvents), len(plainEvents))
			}
			if tc.rec.requests != 2 || tc.rec.responses != tc.wantResponses {
				t.Fatalf("requests=%d responses=%d", tc.rec.requests, tc.rec.responses)
			}
			if n := strings.Count(buf.String(), "günlüğe yazılamadı"); n != tc.wantLogLines {
				t.Fatalf("log satırı = %d, want %d:\n%s", n, tc.wantLogLines, buf.String())
			}
		})
	}
}

// panickyRecorder panics in whichever half it is told to.
type panickyRecorder struct{ onRequest, onResponse bool }

func (r panickyRecorder) RecordRequest(context.Context, RequestRecord) (string, error) {
	if r.onRequest {
		panic("kaydedici hatası")
	}
	return "id", nil
}

func (r panickyRecorder) RecordResponse(context.Context, string, ResponseRecord) error {
	if r.onResponse {
		panic("kaydedici hatası")
	}
	return nil
}

// The log is an observer: a recorder that panics must cost its record, not
// the turn.
func TestRecorderPanicDoesNotFailTheTurn(t *testing.T) {
	for name, rec := range map[string]panickyRecorder{"request": {onRequest: true}, "response": {onResponse: true}} {
		t.Run(name, func(t *testing.T) {
			buf := captureLog(t)
			p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopEndTurn, Content: "bitti"}}}
			res, err := newLoop(t, p, tools.NewRegistry(), WithRequestRecorder(rec)).
				Run(context.Background(), RunRequest{SessionID: "s1", Prompt: "x"}, nil)
			if err != nil || res.StopReason != StopEndTurn {
				t.Fatalf("panik turu düşürdü: res=%+v err=%v", res, err)
			}
			if !strings.Contains(buf.String(), "kaydedici panikledi") {
				t.Fatalf("panik loglanmadı:\n%s", buf.String())
			}
		})
	}
}
