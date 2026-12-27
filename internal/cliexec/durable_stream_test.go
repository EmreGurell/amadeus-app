package cliexec

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"amadeus/internal/router"
	"amadeus/internal/turnbudget"
)

func TestRunStreamSessionIDDeliveredBeforeKill(t *testing.T) {
	for _, brand := range []string{"claude", "codex"} {
		t.Run(brand, func(t *testing.T) {
			init := `{"type":"thread.started","thread_id":"early-session"}`
			if brand == "claude" {
				init = `{"type":"system","subtype":"init","session_id":"early-session"}`
			}
			script := writeScript(t, "printf '%s\\n' '"+init+"'\nexec sleep 60\n")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var events []router.StreamEvent
			e := New(t.TempDir())
			e.Timeout = time.Second
			_, err := e.RunStream(ctx, streamAccount(brand, script), "test", nil, "", "", nil, func(ev router.StreamEvent) {
				events = append(events, ev)
				if ev.Type == "session" {
					cancel()
				}
			})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected kill after early identity, got %v", err)
			}
			if len(events) != 1 || events[0].Type != "session" || events[0].CLISessionID != "early-session" {
				t.Fatalf("session not delivered before kill: %+v", events)
			}
		})
	}
}
func TestRawCLIHeartbeatsResetInactivity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, b := turnbudget.New(context.Background())
		defer b.Close()
		ctx, _ = turnbudget.WithTimeout(ctx, 10*time.Minute)
		reader, writer := io.Pipe()
		defer reader.Close()
		done := make(chan struct{})
		go func() {
			defer close(done)
			streamAndParse("codex", activityReader{ctx: ctx, reader: reader}, func(router.StreamEvent) {})
		}()
		for i := 0; i < 30; i++ {
			time.Sleep(time.Minute)
			if _, err := io.WriteString(writer, "{\"type\":\"heartbeat\"}\n"); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if ctx.Err() != nil {
				t.Fatal("ignored CLI heartbeat did not reset inactivity")
			}
		}
		writer.Close()
		<-done
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if !errors.Is(turnbudget.Error(ctx), turnbudget.ErrTimeout) {
			t.Fatal("silence did not time out")
		}
	})
}
func TestClaudeInitSessionEvent(t *testing.T) {
	p := NewClaudeStreamParser()
	events := p.Parse(`{"type":"system","subtype":"init","session_id":"early"}`)
	if len(events) != 1 || events[0].Type != "session" || events[0].CLISessionID != "early" {
		t.Fatal(events)
	}
	if events := p.Parse(`{"type":"system","subtype":"status","session_id":"early"}`); len(events) != 0 {
		t.Fatal("non-init created identity event")
	}
	if result := streamAndParse("claude", strings.NewReader(`{"type":"system","subtype":"init","session_id":"early"}`), func(router.StreamEvent) {}); result.Stdout != "" {
		t.Fatal("session leaked into answer")
	}
}

func TestRunStreamIgnoredHeartbeatsSurviveInactivityWindow(t *testing.T) {
	script := writeScript(t, `printf '%s\n' '{"type":"thread.started","thread_id":"healthy"}'
for step in 1 2 3 4 5 6 7; do
 printf '%s\n' '{"type":"heartbeat"}'
 sleep 0.05
done
printf '%s\n' '{"type":"turn.completed"}'
`)
	e := New(t.TempDir())
	e.Timeout = 200 * time.Millisecond
	var events []router.StreamEvent
	_, err := e.RunStream(context.Background(), streamAccount("codex", script), "test", nil, "", "", nil, func(ev router.StreamEvent) { events = append(events, ev) })
	if err != nil {
		t.Fatalf("healthy CLI was killed despite heartbeats: %v", err)
	}
	if len(events) != 2 || events[0].Type != "session" || events[1].Type != "done" {
		t.Fatal(events)
	}
}
