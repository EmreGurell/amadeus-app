package cliexec

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/router"
)

const codexContextThread = "01a1bfcc-4eaf-7251-9e4f-3249cac05700"

// Shaped after a real codex 0.160 rollout token_count line (numbers changed).
func codexTokenCount(at time.Time, total, window int) string {
	return fmt.Sprintf(`{"timestamp":%q,"ordinal":31,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":114495,"cached_input_tokens":73472,"output_tokens":520,"total_tokens":115015},"last_token_usage":{"input_tokens":%d,"cached_input_tokens":28544,"output_tokens":78,"reasoning_output_tokens":0,"total_tokens":%d},"model_context_window":%d},"rate_limits":{"limit_id":"codex","primary":{"used_percent":0.0}}}}`,
		at.UTC().Format(time.RFC3339Nano), total-78, total, window)
}

func codexTaskComplete(at time.Time) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"tamam"}}`, at.UTC().Format(time.RFC3339Nano))
}

func writeCodexRollout(t *testing.T, lines ...string) string {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, "sessions", "2026", "11", "09")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-11-09T13-13-20-"+codexContextThread+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestCodexContextFromRolloutUsesThisTurnsLastCall(t *testing.T) {
	since := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	home := writeCodexRollout(t,
		`{"timestamp":"2026-11-09T09:59:00Z","type":"session_meta","payload":{"id":"x"}}`,
		codexTokenCount(since.Add(-time.Minute), 20_000, 258_400), // previous turn
		codexTaskComplete(since.Add(-time.Minute)),
		`{"timestamp":"2026-11-09T10:00:01Z","type":"response_item","payload":{"type":"message"}}`,
		codexTokenCount(since.Add(2*time.Second), 30_000, 258_400),
		codexTokenCount(since.Add(5*time.Second), 32_302, 258_400),
		// A rate-limit-only update after the last call carries no usage and is skipped.
		`{"timestamp":"2026-11-09T10:00:06Z","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"limit_id":"codex"}}}`,
		codexTaskComplete(since.Add(6*time.Second)),
	)
	tokens, window, complete, ok := codexContextFromRollout(home, codexContextThread, since)
	if !ok || !complete || tokens != 32_302 || window != 258_400 {
		t.Fatalf("got %d/%d complete=%v ok=%v, want 32302/258400 complete", tokens, window, complete, ok)
	}
}

// Until codex writes task_complete, the newest record may be an earlier call of
// the same turn whose successor is still on its way.
func TestCodexContextFromRolloutMarksAnOpenTurn(t *testing.T) {
	since := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	home := writeCodexRollout(t, codexTokenCount(since.Add(2*time.Second), 30_000, 258_400))
	tokens, _, complete, ok := codexContextFromRollout(home, codexContextThread, since)
	if !ok || complete || tokens != 30_000 {
		t.Fatalf("got %d complete=%v ok=%v", tokens, complete, ok)
	}
	// A half-written last line is skipped, and the turn still reads as open.
	home = writeCodexRollout(t, codexTokenCount(since.Add(2*time.Second), 30_000, 258_400),
		`{"timestamp":"2026-11-09T10:00:05Z","type":"event_msg","payload":{"type":"token_cou`)
	if _, _, complete, ok := codexContextFromRollout(home, codexContextThread, since); !ok || complete {
		t.Fatalf("complete=%v ok=%v", complete, ok)
	}
}

func TestCodexContextFromRolloutIgnoresAnEarlierTurn(t *testing.T) {
	since := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	home := writeCodexRollout(t, codexTokenCount(since.Add(-2*time.Second), 20_000, 258_400), codexTaskComplete(since.Add(-time.Second)))
	if _, _, _, ok := codexContextFromRollout(home, codexContextThread, since); ok {
		t.Fatal("a token_count from before the turn must not count")
	}
}

func TestCodexContextFromRolloutRejectsBrokenReports(t *testing.T) {
	since := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	for name, line := range map[string]string{
		"no window":        codexTokenCount(since.Add(time.Second), 20_000, 0),
		"more than window": codexTokenCount(since.Add(time.Second), 300_000, 258_400),
		"no last usage":    `{"timestamp":"2026-11-09T10:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"model_context_window":258400}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, _, ok := codexContextFromRollout(writeCodexRollout(t, line, codexTaskComplete(since.Add(2*time.Second))), codexContextThread, since); ok {
				t.Fatal("a broken report must read as unknown")
			}
		})
	}
	if _, _, _, ok := codexContextFromRollout(t.TempDir(), codexContextThread, since); ok {
		t.Fatal("no rollout file must read as unknown")
	}
	if _, _, _, ok := codexContextFromRollout(t.TempDir(), "../escape", since); ok {
		t.Fatal("an unsafe thread id must not be globbed")
	}
}

// A tail read starts mid-file; its cut first line is never taken for a record.
func TestCodexContextFromRolloutReadsOnlyTheTail(t *testing.T) {
	since := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	huge := `{"timestamp":"2026-11-09T10:00:03Z","type":"response_item","payload":{"type":"function_call_output","output":"` + strings.Repeat("x", codexContextTailBytes) + `"}}`
	home := writeCodexRollout(t, codexTokenCount(since.Add(time.Second), 30_000, 258_400), huge,
		codexTokenCount(since.Add(4*time.Second), 41_000, 258_400), codexTaskComplete(since.Add(5*time.Second)))
	tokens, _, complete, ok := codexContextFromRollout(home, codexContextThread, since)
	if !ok || !complete || tokens != 41_000 {
		t.Fatalf("got %d complete=%v ok=%v", tokens, complete, ok)
	}
	// Only the old record is beyond the tail: nothing usable.
	home = writeCodexRollout(t, codexTokenCount(since.Add(time.Second), 30_000, 258_400), huge)
	if _, _, _, ok := codexContextFromRollout(home, codexContextThread, since); ok {
		t.Fatal("a record before the tail must not be found")
	}
}

type codexEvents struct {
	mu     sync.Mutex
	events []router.StreamEvent
}

func (c *codexEvents) add(event router.StreamEvent) {
	c.mu.Lock()
	c.events = append(c.events, event)
	c.mu.Unlock()
}
func (c *codexEvents) list() []router.StreamEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]router.StreamEvent(nil), c.events...)
}

func appendRollout(t *testing.T, home string, lines ...string) {
	t.Helper()
	path, _ := findCodexRollout(home, codexContextThread)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
}

func TestCodexContextFillerSendsACompleteTurnAtOnce(t *testing.T) {
	since := time.Now().Add(-time.Second)
	home := writeCodexRollout(t, codexTokenCount(time.Now(), 32_302, 258_400), codexTaskComplete(time.Now()))
	var got codexEvents
	filler := newCodexContextFiller(home, since, got.add)
	filler.Emit(router.StreamEvent{Type: "text", Delta: "merhaba"})
	filler.Emit(router.StreamEvent{Type: "done", CLISessionID: codexContextThread, InputTokens: 61733, OutputTokens: 560})
	events := got.list()
	if len(events) != 2 || events[0].ContextWindow != 0 {
		t.Fatalf("events = %+v", events)
	}
	if events[1].ContextTokens != 32_302 || events[1].ContextWindow != 258_400 || events[1].InputTokens != 61733 {
		t.Fatalf("done = %+v", events[1])
	}
	filler.Flush()
	if len(got.list()) != 2 {
		t.Fatalf("flush re-sent done: %+v", got.list())
	}
}

// The rollout trails stdout: done waits (off the reader) for task_complete,
// so an earlier call of the turn is not shown as the last one.
func TestCodexContextFillerWaitsForTheTurnsLastCall(t *testing.T) {
	since := time.Now().Add(-time.Second)
	home := writeCodexRollout(t, codexTokenCount(time.Now(), 30_000, 258_400))
	var got codexEvents
	filler := newCodexContextFiller(home, since, got.add)
	filler.hold, filler.poll = 10*time.Second, 5*time.Millisecond // only task_complete can release it in time
	filler.Emit(router.StreamEvent{Type: "done", CLISessionID: codexContextThread})
	if len(got.list()) != 0 {
		t.Fatalf("done went out before the turn was closed: %+v", got.list())
	}
	appendRollout(t, home, codexTokenCount(time.Now(), 40_000, 258_400), codexTaskComplete(time.Now()))
	deadline := time.Now().Add(2 * time.Second)
	for len(got.list()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	events := got.list()
	if len(events) != 1 || events[0].ContextTokens != 40_000 {
		t.Fatalf("events = %+v", events)
	}
	filler.Flush()
	if len(got.list()) != 1 {
		t.Fatal("done sent twice")
	}
}

// A process that lingers after turn.completed does not keep done back for long.
func TestCodexContextFillerReleasesDoneAfterTheHold(t *testing.T) {
	since := time.Now().Add(-time.Second)
	home := writeCodexRollout(t, codexTokenCount(time.Now(), 30_000, 258_400))
	var got codexEvents
	filler := newCodexContextFiller(home, since, got.add)
	filler.hold, filler.poll = 30*time.Millisecond, 5*time.Millisecond
	filler.Emit(router.StreamEvent{Type: "done", CLISessionID: codexContextThread})
	deadline := time.Now().Add(2 * time.Second)
	for len(got.list()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	events := got.list()
	if len(events) != 1 || events[0].ContextTokens != 30_000 {
		t.Fatalf("events = %+v", events) // best of this turn once the hold is over
	}
	filler.Flush()
	if len(got.list()) != 1 {
		t.Fatal("done sent twice")
	}
}

// When the process exits first, Flush sends the held done before RunStream returns.
func TestCodexContextFillerFlushSendsHeldDone(t *testing.T) {
	since := time.Now().Add(-time.Second)
	home := writeCodexRollout(t, `{"timestamp":"2026-11-09T09:59:00Z","type":"session_meta","payload":{"id":"x"}}`)
	var got codexEvents
	filler := newCodexContextFiller(home, since, got.add)
	filler.Emit(router.StreamEvent{Type: "done", CLISessionID: codexContextThread, InputTokens: 7})
	filler.Emit(router.StreamEvent{Type: "image_generation", CallID: "ig1"})
	appendRollout(t, home, codexTokenCount(time.Now(), 40_000, 258_400), codexTaskComplete(time.Now()))
	filler.Flush()
	events := got.list()
	if len(events) != 2 || events[0].Type != "image_generation" || events[1].Type != "done" || events[1].ContextTokens != 40_000 || events[1].InputTokens != 7 {
		t.Fatalf("events = %+v", events)
	}
}

func TestCodexContextFillerSendsDoneWithoutNumbersWhenTheRolloutHasNone(t *testing.T) {
	var got codexEvents
	filler := newCodexContextFiller(t.TempDir(), time.Now(), got.add)
	filler.Emit(router.StreamEvent{Type: "done", CLISessionID: codexContextThread, InputTokens: 7})
	filler.Flush()
	events := got.list()
	if len(events) != 1 || events[0].InputTokens != 7 || events[0].ContextTokens != 0 || events[0].ContextWindow != 0 {
		t.Fatalf("events = %+v", events)
	}
}

func TestCodexHomeOfPrefersTheAccountsHome(t *testing.T) {
	if got := codexHomeOf([]string{"PATH=/bin", "CODEX_HOME=/accounts/codex-1"}); got != "/accounts/codex-1" {
		t.Fatalf("got %q", got)
	}
	if got := codexHomeOf(nil); !strings.HasSuffix(got, string(filepath.Separator)+".codex") {
		t.Fatalf("default home = %q", got)
	}
}
