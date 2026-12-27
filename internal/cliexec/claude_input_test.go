package cliexec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amadeus/internal/router"
)

// H2.8b: a Claude turn that takes user messages while it runs. The fake CLIs
// below follow the shapes seen live (claude 2.1.325 with
// --replay-user-messages), written by hand and kept small. They wait on stdin
// for the delivered message, so no test sleeps to order anything.

// replayCapabilityFixture answers the --replay-user-messages probe (11 args,
// the flag last) like a CLI that knows the flag.
const replayCapabilityFixture = `if [ "$#" -eq 11 ] && [ "${11}" = '--replay-user-messages' ]; then exit 0; fi
`

// writeInputScript is writeScript for a CLI that knows the replay flag.
func writeInputScript(t *testing.T, body string) string {
	t.Helper()
	return writeScript(t, replayCapabilityFixture+body)
}

// inputScriptPrelude records argv, reads the prompt and defines steer_uuid,
// which reads the next stdin line into $steer (recorded) and its uuid into
// $uuid.
func inputScriptPrelude(dir string) string {
	return fmt.Sprintf(`printf '%%s\n' "$@" > %[1]s/args
IFS= read -r prompt; printf '%%s\n' "$prompt" > %[1]s/input
read_steer() {
  IFS= read -r steer || exit 7
  printf '%%s\n' "$steer" >> %[1]s/steers
  uuid=$(printf '%%s' "$steer" | sed 's/.*"uuid":"\([^"]*\)".*/\1/')
}
`, shellQuote(dir))
}

// usageReplyTail answers the context usage request and waits for stdin to
// close.
func usageReplyTail(dir string) string {
	return fmt.Sprintf(`IFS= read -r request; printf '%%s\n' "$request" > %[1]s/request
printf '%%s\n' %[2]s
cat > /dev/null
printf done > %[1]s/closed
`, shellQuote(dir), shellQuote(fixtureContextUsageResponse))
}

type lockedEvents struct {
	mu     sync.Mutex
	events []router.StreamEvent
}

func (l *lockedEvents) add(e router.StreamEvent) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

func (l *lockedEvents) all() []router.StreamEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]router.StreamEvent(nil), l.events...)
}

// deliverOnOpen returns a TurnInput that, once opened, reserves and delivers
// messages from its own goroutine, reporting the Deliver error on the channel.
func deliverOnOpen(messages ...router.TurnInputMessage) (*router.TurnInput, <-chan error) {
	opened := make(chan struct{}, 1)
	result := make(chan error, 1)
	input := router.NewTurnInput(func() {
		select {
		case opened <- struct{}{}:
		default:
		}
	})
	go func() {
		<-opened
		reservation, ok := input.Reserve()
		if !ok {
			result <- errors.New("reserve refused")
			return
		}
		result <- reservation.Deliver(messages)
	}()
	return input, result
}

func steerLine(t *testing.T, dir string, index int) (string, string) {
	t.Helper()
	lines := readLines(t, filepath.Join(dir, "steers"))
	var line struct {
		Type    string `json:"type"`
		UUID    string `json:"uuid"`
		Message struct {
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(lines[index]), &line); err != nil {
		t.Fatalf("steer line %q: %v", lines[index], err)
	}
	if line.Type != "user" || line.Message.Role != "user" || len(line.Message.Content) != 1 || line.Message.Content[0].Type != "text" || line.UUID == "" {
		t.Fatalf("steer line shape = %+v", line)
	}
	return line.UUID, line.Message.Content[0].Text
}

// (1) A message delivered while a tool runs joins the same CLI turn: one
// result, one done, and it is reported processed.
func TestRunStreamWithInput_MessageDuringAToolJoinsTheTurn(t *testing.T) {
	dir := t.TempDir()
	script := writeInputScript(t, inputScriptPrelude(dir)+`cat <<'EOF'
{"type":"system","subtype":"init","session_id":"s1"}
{"type":"user","isReplay":true,"uuid":"cli-own-1","message":{"role":"user","content":"ilk"},"session_id":"s1"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"sleep 10"}}]},"session_id":"s1"}
EOF
read_steer
cat <<EOF
{"type":"command_lifecycle","command_uuid":"$uuid","state":"queued","uuid":"x1","session_id":"s1"}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"bitti"}]},"session_id":"s1"}
{"type":"user","isReplay":true,"uuid":"$uuid","message":{"role":"user","content":[{"type":"text","text":"ek"}]},"session_id":"s1"}
{"type":"command_lifecycle","command_uuid":"$uuid","state":"started","uuid":"x2","session_id":"s1"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"ALPHA BANANA"}]},"session_id":"s1"}
{"type":"result","subtype":"success","is_error":false,"session_id":"s1","result":"ALPHA BANANA","total_cost_usd":0.002,"usage":{"input_tokens":3,"output_tokens":5},"user_message_uuids":["cli-own-1","$uuid"],"result_index":0}
EOF
`+usageReplyTail(dir))
	input, delivered := deliverOnOpen(router.TurnInputMessage{ID: "m1", Text: "sonuna BANANA ekle"})
	var got lockedEvents
	result, err := New(t.TempDir()).RunStreamWithInput(context.Background(), streamAccount("claude", script), "ilk", nil, "", "", nil, input, got.add)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("RunStreamWithInput = %+v, %v", result, err)
	}
	if err := <-delivered; err != nil {
		t.Fatalf("deliver: %v", err)
	}
	events := got.all()
	if strings.Join(eventTypes(events), ",") != "session,tool_use,tool_result,text,done" {
		t.Fatalf("events = %v", eventTypes(events))
	}
	if done := lastDone(t, events); done.InputTokens != 3 || done.OutputTokens != 5 || done.ContextBreakdown == nil {
		t.Fatalf("done = %+v", done)
	}
	if _, text := steerLine(t, dir, 0); text != "sonuna BANANA ekle" {
		t.Fatalf("steer text = %q", text)
	}
	if !containsArg(readLines(t, filepath.Join(dir, "args")), "--replay-user-messages") {
		t.Fatal("--replay-user-messages missing from a turn with input")
	}
	if deliveries := input.Deliveries(); len(deliveries) != 1 || !deliveries[0].Processed || deliveries[0].Message.ID != "m1" {
		t.Fatalf("deliveries = %+v", deliveries)
	}
}

func containsArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

// (2) A message delivered after the last tool boundary: the CLI ends its turn
// (first result), then runs the message as a second turn in the same process.
// The first result does not end the gateway turn; one done covers both, with
// the token counts summed and each result's own cost added once.
func TestRunStreamWithInput_LateMessageRunsAsASecondCLITurnUnderOneDone(t *testing.T) {
	dir := t.TempDir()
	script := writeInputScript(t, inputScriptPrelude(dir)+`cat <<'EOF'
{"type":"system","subtype":"init","session_id":"s1"}
{"type":"user","isReplay":true,"uuid":"cli-own-1","message":{"role":"user","content":"ilk"},"session_id":"s1"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"ALPHA"}]},"session_id":"s1"}
EOF
read_steer
cat <<EOF
{"type":"result","subtype":"success","is_error":false,"session_id":"s1","result":"ALPHA","total_cost_usd":0.001,"usage":{"input_tokens":2,"output_tokens":100},"model_usage_since_last_result":{"m":{"costUSD":0.001}},"user_message_uuids":["cli-own-1"],"result_index":0}
{"type":"command_lifecycle","command_uuid":"$uuid","state":"started","uuid":"x3","session_id":"s1"}
{"type":"system","subtype":"init","session_id":"s1"}
{"type":"user","isReplay":true,"uuid":"$uuid","message":{"role":"user","content":[{"type":"text","text":"ek"}]},"session_id":"s1"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"BANANA"}]},"session_id":"s1"}
{"type":"result","subtype":"success","is_error":false,"session_id":"s1","result":"BANANA","total_cost_usd":0.004,"usage":{"input_tokens":2,"output_tokens":7},"model_usage_since_last_result":{"m":{"costUSD":0.003}},"user_message_uuids":["$uuid"],"result_index":1}
EOF
`+usageReplyTail(dir))
	input, delivered := deliverOnOpen(router.TurnInputMessage{ID: "m1", Text: "BANANA de"})
	var got lockedEvents
	result, err := New(t.TempDir()).RunStreamWithInput(context.Background(), streamAccount("claude", script), "ilk", nil, "", "", nil, input, got.add)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("RunStreamWithInput = %+v, %v", result, err)
	}
	if err := <-delivered; err != nil {
		t.Fatalf("deliver: %v", err)
	}
	events := got.all()
	if strings.Join(eventTypes(events), ",") != "session,text,text,done" {
		t.Fatalf("events = %v", eventTypes(events))
	}
	done := lastDone(t, events)
	if done.InputTokens != 4 || done.OutputTokens != 107 || done.CostUSD == nil || fmt.Sprintf("%.4f", *done.CostUSD) != "0.0040" || done.CLISessionID != "s1" {
		t.Fatalf("done = %+v (cost %v)", done, done.CostUSD)
	}
	if result.InputTokens != 4 || result.OutputTokens != 107 || result.CostUSD == nil || fmt.Sprintf("%.4f", *result.CostUSD) != "0.0040" {
		t.Fatalf("result = %+v", result)
	}
	if deliveries := input.Deliveries(); len(deliveries) != 1 || !deliveries[0].Processed {
		t.Fatalf("deliveries = %+v", deliveries)
	}
}

// (6) The process dies after taking the message, before acting on it: no done,
// the exit code reaches the caller, and the message is reported unprocessed.
func TestRunStreamWithInput_ProcessDeathLeavesTheMessageUnprocessed(t *testing.T) {
	dir := t.TempDir()
	script := writeInputScript(t, inputScriptPrelude(dir)+`cat <<'EOF'
{"type":"system","subtype":"init","session_id":"s1"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"yarım"}]},"session_id":"s1"}
EOF
read_steer
exit 3
`)
	input, delivered := deliverOnOpen(router.TurnInputMessage{ID: "m1", Text: "ek"})
	var got lockedEvents
	result, err := New(t.TempDir()).RunStreamWithInput(context.Background(), streamAccount("claude", script), "ilk", nil, "", "", nil, input, got.add)
	if err != nil || result.ExitCode != 3 {
		t.Fatalf("RunStreamWithInput = %+v, %v", result, err)
	}
	if err := <-delivered; err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if types := eventTypes(got.all()); strings.Join(types, ",") != "session,text" {
		t.Fatalf("events = %v", types)
	}
	if deliveries := input.Deliveries(); len(deliveries) != 1 || deliveries[0].Processed {
		t.Fatalf("deliveries = %+v", deliveries)
	}
}

// (7) A CLI that rejects --replay-user-messages gets neither the flag nor any
// input: the turn runs as without input and every Reserve fails.
func TestRunStreamWithInput_CLIWithoutTheReplayFlagTakesNoInput(t *testing.T) {
	dir := t.TempDir()
	reject := `if [ "$#" -eq 11 ] && [ "${11}" = '--replay-user-messages' ]; then echo "error: unknown option '--replay-user-messages'" >&2; exit 1; fi
`
	script := writeScript(t, reject+fmt.Sprintf(`printf '%%s\n' "$@" > %[1]s/args
IFS= read -r input
cat <<'EOF'
%[2]s
EOF
IFS= read -r request
%[3]s
cat > /dev/null
`, shellQuote(dir), fixtureClaudeTurn, "printf '%s\\n' "+shellQuote(fixtureContextUsageResponse)))
	opened := false
	input := router.NewTurnInput(func() { opened = true })
	var got lockedEvents
	if _, err := New(t.TempDir()).RunStreamWithInput(context.Background(), streamAccount("claude", script), "hi", nil, "", "", nil, input, got.add); err != nil {
		t.Fatal(err)
	}
	if opened || containsArg(readLines(t, filepath.Join(dir, "args")), "--replay-user-messages") {
		t.Fatalf("opened=%v args=%v", opened, readLines(t, filepath.Join(dir, "args")))
	}
	if strings.Join(eventTypes(got.all()), ",") != "session,text,done" {
		t.Fatalf("events = %v", eventTypes(got.all()))
	}
	if _, ok := input.Reserve(); ok {
		t.Fatal("reserve succeeded on a turn without input")
	}
}

// (7, 9) Codex never takes input: argv is RunStream's and the input stays
// closed.
func TestRunStreamWithInput_CodexIgnoresInput(t *testing.T) {
	dir := t.TempDir()
	script := writeScript(t, fmt.Sprintf(`printf '%%s\n' "$@" > %s/args
echo '{"type":"thread.started","thread_id":"th1"}'
echo '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}'
`, shellQuote(dir)))
	opened := false
	input := router.NewTurnInput(func() { opened = true })
	exec := New(t.TempDir())
	if _, err := exec.RunStreamWithInput(context.Background(), streamAccount("codex", script), "hi", nil, "", "", nil, input, func(router.StreamEvent) {}); err != nil {
		t.Fatal(err)
	}
	withInput := readLines(t, filepath.Join(dir, "args"))
	if _, err := exec.RunStream(context.Background(), streamAccount("codex", script), "hi", nil, "", "", nil, func(router.StreamEvent) {}); err != nil {
		t.Fatal(err)
	}
	if opened || strings.Join(withInput, " ") != strings.Join(readLines(t, filepath.Join(dir, "args")), " ") {
		t.Fatalf("opened=%v argv %v vs %v", opened, withInput, readLines(t, filepath.Join(dir, "args")))
	}
}

// A turn without input never gets the replay flag.
func TestRunStream_ClaudeWithoutInputHasNoReplayFlag(t *testing.T) {
	dir := t.TempDir()
	script := claudeStdinScript(t, dir, fixtureClaudeTurn, "printf '%s\\n' "+shellQuote(fixtureContextUsageResponse))
	if _, err := New(t.TempDir()).RunStream(context.Background(), streamAccount("claude", script), "hi", nil, "", "", nil, func(router.StreamEvent) {}); err != nil {
		t.Fatal(err)
	}
	if containsArg(readLines(t, filepath.Join(dir, "args")), "--replay-user-messages") {
		t.Fatal("replay flag on a turn without input")
	}
}

// --- claudeTurnIO state machine, without a process ---

// fakeStdin records writes; it signals every write on wrote and can be told
// to fail.
type fakeStdin struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	fail   bool
	closed bool
	wrote  chan string
}

func newFakeStdin() *fakeStdin { return &fakeStdin{wrote: make(chan string, 64)} }

func (f *fakeStdin) Write(p []byte) (int, error) {
	f.mu.Lock()
	if f.fail || f.closed {
		f.mu.Unlock()
		return 0, os.ErrClosed
	}
	f.buf.Write(p)
	f.mu.Unlock()
	f.wrote <- string(p)
	return len(p), nil
}

func (f *fakeStdin) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

func (f *fakeStdin) setFail() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = true
}

// next waits for the next write.
func (f *fakeStdin) next(t *testing.T) string {
	t.Helper()
	select {
	case line := <-f.wrote:
		return line
	case <-time.After(10 * time.Second):
		t.Fatal("no stdin write")
		return ""
	}
}

func uuidOf(t *testing.T, line string) string {
	t.Helper()
	var v struct {
		UUID string `json:"uuid"`
	}
	if err := json.Unmarshal([]byte(line), &v); err != nil || v.UUID == "" {
		t.Fatalf("line %q: %v", line, err)
	}
	return v.UUID
}

// startedIO is a claudeTurnIO with input whose first message is written and
// whose input is open.
func startedIO(t *testing.T) (*claudeTurnIO, *fakeStdin, *router.TurnInput, *lockedEvents) {
	t.Helper()
	stdin := newFakeStdin()
	events := &lockedEvents{}
	opened := make(chan struct{})
	input := router.NewTurnInput(func() { close(opened) })
	c := newClaudeTurnIO(stdin, events.add)
	c.wait = time.Hour // only the usage answer or Finish releases done
	c.input = input
	c.start([]byte("prompt\n"))
	if line := stdin.next(t); line != "prompt\n" {
		t.Fatalf("first write = %q", line)
	}
	select {
	case <-opened:
	case <-time.After(10 * time.Second):
		t.Fatal("input never opened")
	}
	return c, stdin, input, events
}

func usageAnswer(c *claudeTurnIO) {
	c.controlResponse(claudeControlResponse{RequestID: claudeContextUsageRequestID, Subtype: "error"})
}

func waitUsageRequest(t *testing.T, stdin *fakeStdin) {
	t.Helper()
	if line := stdin.next(t); !strings.Contains(line, claudeContextUsageRequestID) {
		t.Fatalf("expected the usage request, got %q", line)
	}
}

func setInputWaits(t *testing.T, reserve, echo time.Duration) {
	t.Helper()
	oldReserve, oldEcho := claudeInputReserveWait, claudeInputEchoWait
	claudeInputReserveWait, claudeInputEchoWait = reserve, echo
	t.Cleanup(func() { claudeInputReserveWait, claudeInputEchoWait = oldReserve, oldEcho })
}

func done(in, out int, cost float64) router.StreamEvent {
	return router.StreamEvent{Type: "done", CLISessionID: "s1", InputTokens: in, OutputTokens: out, CostUSD: &cost}
}

// (3) A result that arrives while a reservation is open waits for it.
// Abandoning it lets the result end the turn.
func TestClaudeTurnIO_ResultWaitsForAnOpenReservationThenEndsOnAbandon(t *testing.T) {
	setInputWaits(t, time.Hour, time.Hour)
	c, stdin, input, events := startedIO(t)
	reservation, ok := input.Reserve()
	if !ok {
		t.Fatal("reserve refused")
	}
	if _, again := input.Reserve(); again {
		t.Fatal("a second reservation was granted")
	}
	c.Emit(router.StreamEvent{Type: "text", Delta: "a"})
	c.Emit(done(1, 2, 0.1))
	c.Emit(router.StreamEvent{Type: "text", Delta: "after"})
	if types := eventTypes(events.all()); strings.Join(types, ",") != "text" {
		t.Fatalf("events before the decision = %v", types)
	}
	reservation.Abandon()
	waitUsageRequest(t, stdin)
	usageAnswer(c)
	c.Finish()
	if types := eventTypes(events.all()); strings.Join(types, ",") != "text,done" {
		t.Fatalf("events = %v", types)
	}
	if err := reservation.Deliver([]router.TurnInputMessage{{ID: "late", Text: "x"}}); !errors.Is(err, router.ErrTurnInputClosed) {
		t.Fatalf("deliver after abandon = %v", err)
	}
}

// (3) Delivering instead turns the parked result into the first of two: the
// next result ends the turn with both summed.
func TestClaudeTurnIO_DeliverTurnsTheParkedResultIntoAPartialOne(t *testing.T) {
	setInputWaits(t, time.Hour, time.Hour)
	c, stdin, input, events := startedIO(t)
	reservation, _ := input.Reserve()
	c.Emit(done(1, 2, 0.1))
	if err := reservation.Deliver([]router.TurnInputMessage{{ID: "m1", Text: "ek"}}); err != nil {
		t.Fatal(err)
	}
	id := uuidOf(t, stdin.next(t))
	c.processed("someone-else")
	c.processed(id)
	c.Emit(router.StreamEvent{Type: "text", Delta: "ikinci"})
	c.Emit(done(3, 4, 0.2))
	waitUsageRequest(t, stdin)
	usageAnswer(c)
	c.Finish()
	got := events.all()
	if types := eventTypes(got); strings.Join(types, ",") != "text,done" {
		t.Fatalf("events = %v", types)
	}
	d := lastDone(t, got)
	if d.InputTokens != 4 || d.OutputTokens != 6 || d.CostUSD == nil || fmt.Sprintf("%.2f", *d.CostUSD) != "0.30" {
		t.Fatalf("done = %+v", d)
	}
	if deliveries := input.Deliveries(); len(deliveries) != 1 || !deliveries[0].Processed {
		t.Fatalf("deliveries = %+v", deliveries)
	}
	if sent, ok := c.turnDone(); !ok || sent.InputTokens != 4 {
		t.Fatalf("turnDone = %+v, %v", sent, ok)
	}
}

// N41: a turn whose input asks for it (EmitProcessed, the main chat) gets a
// user_message event at the CLI's echo, in stream order - once per message,
// never for an unknown uuid. Without it (harness turns, the test above) the
// echo stays internal.
func TestClaudeTurnIO_EmitProcessedReportsTheEchoInStreamOrder(t *testing.T) {
	setInputWaits(t, time.Hour, time.Hour)
	c, stdin, input, events := startedIO(t)
	input.EmitProcessed()
	reservation, _ := input.Reserve()
	c.Emit(router.StreamEvent{Type: "text", Delta: "birinci"})
	c.Emit(done(1, 2, 0.1))
	if err := reservation.Deliver([]router.TurnInputMessage{{ID: "m1", Text: "ek"}}); err != nil {
		t.Fatal(err)
	}
	id := uuidOf(t, stdin.next(t))
	c.processed("someone-else")
	c.processed(id)
	c.processed(id)
	c.Emit(router.StreamEvent{Type: "text", Delta: "ikinci"})
	c.Emit(done(3, 4, 0.2))
	waitUsageRequest(t, stdin)
	usageAnswer(c)
	c.Finish()
	got := events.all()
	if types := eventTypes(got); strings.Join(types, ",") != "text,user_message,text,done" {
		t.Fatalf("events = %v", types)
	}
	if got[1].Delta != "ek" || got[1].InputID != "m1" {
		t.Fatalf("user_message = %+v", got[1])
	}
}

// (3) A reservation nobody resolves runs out: it counts as abandoned, the
// parked result ends the turn, and a late Deliver fails without writing.
func TestClaudeTurnIO_ReservationTimesOut(t *testing.T) {
	setInputWaits(t, 20*time.Millisecond, time.Hour)
	c, stdin, input, events := startedIO(t)
	reservation, _ := input.Reserve()
	c.Emit(done(1, 1, 0.1))
	waitUsageRequest(t, stdin)
	if err := reservation.Deliver([]router.TurnInputMessage{{ID: "m1", Text: "ek"}}); !errors.Is(err, router.ErrTurnInputClosed) {
		t.Fatalf("deliver after timeout = %v", err)
	}
	usageAnswer(c)
	c.Finish()
	if types := eventTypes(events.all()); strings.Join(types, ",") != "done" {
		t.Fatalf("events = %v", types)
	}
	if deliveries := input.Deliveries(); len(deliveries) != 0 {
		t.Fatalf("deliveries = %+v", deliveries)
	}
}

// (4) Once the turn has begun to end - its done is held, a terminal error went
// out, stdout ended - no reservation is granted.
func TestClaudeTurnIO_NoReservationOnceTheTurnEnds(t *testing.T) {
	setInputWaits(t, time.Hour, time.Hour)
	t.Run("done held", func(t *testing.T) {
		c, stdin, input, _ := startedIO(t)
		c.Emit(done(1, 1, 0.1))
		waitUsageRequest(t, stdin)
		if _, ok := input.Reserve(); ok {
			t.Fatal("reserve after done")
		}
		usageAnswer(c)
		c.Finish()
	})
	t.Run("terminal error", func(t *testing.T) {
		c, _, input, _ := startedIO(t)
		c.Emit(router.StreamEvent{Type: "error", Terminal: true, Message: "boom"})
		if _, ok := input.Reserve(); ok {
			t.Fatal("reserve after a terminal error")
		}
		c.Finish()
	})
	t.Run("finished", func(t *testing.T) {
		c, _, input, _ := startedIO(t)
		c.Finish()
		if _, ok := input.Reserve(); ok {
			t.Fatal("reserve after Finish")
		}
	})
	t.Run("an open reservation dies with the turn", func(t *testing.T) {
		c, _, input, _ := startedIO(t)
		reservation, _ := input.Reserve()
		c.Finish()
		if err := reservation.Deliver([]router.TurnInputMessage{{ID: "m", Text: "x"}}); !errors.Is(err, router.ErrTurnInputClosed) {
			t.Fatalf("deliver after Finish = %v", err)
		}
	})
}

// countKills gives c a kill hook that only counts.
func countKills(c *claudeTurnIO) *atomic.Int32 {
	return countKillsSeeing(c, nil, nil)
}

// countKillsSeeing also notes, in seen, which events had gone downstream when
// the process was killed.
func countKillsSeeing(c *claudeTurnIO, events *lockedEvents, seen *atomic.Value) *atomic.Int32 {
	var kills atomic.Int32
	c.mu.Lock()
	c.kill = func() {
		kills.Add(1)
		if seen != nil {
			seen.Store(strings.Join(eventTypes(events.all()), ","))
		}
	}
	c.mu.Unlock()
	return &kills
}

func waitEventTypes(t *testing.T, events *lockedEvents, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := strings.Join(eventTypes(events.all()), ",")
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("events = %s, want %s", got, want)
		}
		time.Sleep(time.Millisecond)
	}
}

// (5) The echo never comes: the turn does not hang. After the echo wait the
// partial result ends it at once - no usage request, during which the CLI
// could start on the message unseen - the process is killed, and the message
// is reported unprocessed; what the CLI prints afterwards is dropped.
func TestClaudeTurnIO_MissingEchoEndsTheTurnAndKillsTheProcess(t *testing.T) {
	setInputWaits(t, time.Hour, 20*time.Millisecond)
	c, stdin, input, events := startedIO(t)
	var atKill atomic.Value
	kills := countKillsSeeing(c, events, &atKill)
	reservation, _ := input.Reserve()
	if err := reservation.Deliver([]router.TurnInputMessage{{ID: "m1", Text: "ek"}}); err != nil {
		t.Fatal(err)
	}
	id := uuidOf(t, stdin.next(t))
	c.Emit(router.StreamEvent{Type: "text", Delta: "cevap"})
	c.Emit(done(2, 3, 0.1))
	waitEventTypes(t, events, "text,done")
	// The CLI starts on the message after all: too late, and nobody hears it.
	c.processed(id)
	c.Emit(router.StreamEvent{Type: "text", Delta: "geç kalan"})
	c.Emit(done(9, 9, 0.9))
	c.Finish()
	got := events.all()
	if types := eventTypes(got); strings.Join(types, ",") != "text,done" {
		t.Fatalf("events = %v", types)
	}
	if d := lastDone(t, got); d.InputTokens != 2 || d.OutputTokens != 3 || d.ContextBreakdown != nil {
		t.Fatalf("done = %+v", d)
	}
	if deliveries := input.Deliveries(); len(deliveries) != 1 || deliveries[0].Processed || deliveries[0].Message.ID != "m1" {
		t.Fatalf("deliveries = %+v", deliveries)
	}
	if n := kills.Load(); n != 1 {
		t.Fatalf("kills = %d, want 1", n)
	}
	// Killed before done went out: the turn was never over with the CLI
	// still able to start on the message.
	if seen := atKill.Load(); seen != "text" {
		t.Fatalf("events downstream at the kill = %v, want text", seen)
	}
	if !c.killedAfterDone() {
		t.Fatal("killedAfterDone = false")
	}
	select {
	case line := <-stdin.wrote:
		t.Fatalf("stdin got %q after the echo wait ran out", line)
	default:
	}
}

// A terminal error ends the turn too. With a delivered message still
// unstarted the process is killed; with none it is left to exit on its own,
// as before. Neither counts as "killed after done".
func TestClaudeTurnIO_TerminalErrorKillsOnlyWithAnUnstartedMessage(t *testing.T) {
	setInputWaits(t, time.Hour, time.Hour)
	t.Run("unstarted message", func(t *testing.T) {
		c, stdin, input, events := startedIO(t)
		var atKill atomic.Value
		kills := countKillsSeeing(c, events, &atKill)
		reservation, _ := input.Reserve()
		if err := reservation.Deliver([]router.TurnInputMessage{{ID: "m1", Text: "ek"}}); err != nil {
			t.Fatal(err)
		}
		_ = stdin.next(t)
		c.Emit(router.StreamEvent{Type: "error", Terminal: true, Message: "boom"})
		if n := kills.Load(); n != 1 {
			t.Fatalf("kills = %d, want 1", n)
		}
		if seen := atKill.Load(); seen != "" {
			t.Fatalf("events downstream at the kill = %v, want none", seen)
		}
		if types := eventTypes(events.all()); strings.Join(types, ",") != "error" {
			t.Fatalf("events = %v", types)
		}
		c.Finish()
		if c.killedAfterDone() {
			t.Fatal("killedAfterDone = true without a done")
		}
	})
	t.Run("message already started", func(t *testing.T) {
		c, stdin, input, _ := startedIO(t)
		kills := countKills(c)
		reservation, _ := input.Reserve()
		if err := reservation.Deliver([]router.TurnInputMessage{{ID: "m1", Text: "ek"}}); err != nil {
			t.Fatal(err)
		}
		c.processed(uuidOf(t, stdin.next(t)))
		c.Emit(router.StreamEvent{Type: "error", Terminal: true, Message: "boom"})
		c.Finish()
		if n := kills.Load(); n != 0 {
			t.Fatalf("kills = %d, want 0", n)
		}
	})
	t.Run("no message", func(t *testing.T) {
		c, _, _, _ := startedIO(t)
		kills := countKills(c)
		c.Emit(router.StreamEvent{Type: "error", Terminal: true, Message: "boom"})
		c.Finish()
		if n := kills.Load(); n != 0 {
			t.Fatalf("kills = %d, want 0", n)
		}
	})
}

// Once stdout has ended the process is exiting and may be reaped: nothing is
// killed any more.
func TestClaudeTurnIO_NoKillAfterFinish(t *testing.T) {
	setInputWaits(t, time.Hour, time.Hour)
	c, _, _, _ := startedIO(t)
	kills := countKills(c)
	c.Finish()
	c.mu.Lock()
	c.cutProcessLocked()
	c.mu.Unlock()
	if n := kills.Load(); n != 0 {
		t.Fatalf("kills = %d, want 0", n)
	}
}

// The same against a process: a CLI that takes the message, never reports
// starting on it and does not exit when stdin closes. The turn ends on its
// first result, the process is killed with its group before it gets to the
// message, and the kill is not the turn's failure.
func TestRunStreamWithInput_MissingEchoKillsTheProcessBeforeItRunsTheMessage(t *testing.T) {
	setInputWaits(t, time.Hour, 200*time.Millisecond)
	dir := t.TempDir()
	script := writeInputScript(t, inputScriptPrelude(dir)+`cat <<'EOF'
{"type":"system","subtype":"init","session_id":"s1"}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"ALPHA"}]},"session_id":"s1"}
EOF
read_steer
cat <<'EOF'
{"type":"result","subtype":"success","is_error":false,"session_id":"s1","result":"ALPHA","total_cost_usd":0.001,"usage":{"input_tokens":2,"output_tokens":3},"result_index":0}
EOF
sleep 60
printf ran > `+shellQuote(dir)+`/ran-the-message
`)
	input, delivered := deliverOnOpen(router.TurnInputMessage{ID: "m1", Text: "ek"})
	var got lockedEvents
	started := time.Now()
	result, err := New(t.TempDir()).RunStreamWithInput(context.Background(), streamAccount("claude", script), "ilk", nil, "", "", nil, input, got.add)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("RunStreamWithInput = %+v, %v", result, err)
	}
	if elapsed := time.Since(started); elapsed > 30*time.Second {
		t.Fatalf("the turn took %s: the process was not killed", elapsed)
	}
	if err := <-delivered; err != nil {
		t.Fatalf("deliver: %v", err)
	}
	events := got.all()
	if strings.Join(eventTypes(events), ",") != "session,text,done" {
		t.Fatalf("events = %v", eventTypes(events))
	}
	if done := lastDone(t, events); done.InputTokens != 2 || done.OutputTokens != 3 {
		t.Fatalf("done = %+v", done)
	}
	if result.InputTokens != 2 || result.OutputTokens != 3 {
		t.Fatalf("result = %+v", result)
	}
	if deliveries := input.Deliveries(); len(deliveries) != 1 || deliveries[0].Processed {
		t.Fatalf("deliveries = %+v", deliveries)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran-the-message")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the process went on after the turn ended (stat err = %v)", err)
	}
}

// (5) Stdout ends while a partial result waits: it goes out as the turn's done
// and the message is unprocessed.
func TestClaudeTurnIO_StdoutEndWithAPartialResult(t *testing.T) {
	setInputWaits(t, time.Hour, time.Hour)
	c, stdin, input, events := startedIO(t)
	reservation, _ := input.Reserve()
	_ = reservation.Deliver([]router.TurnInputMessage{{ID: "m1", Text: "ek"}})
	_ = stdin.next(t)
	c.Emit(done(2, 3, 0.1))
	c.Finish()
	if types := eventTypes(events.all()); strings.Join(types, ",") != "done" {
		t.Fatalf("events = %v", types)
	}
	if deliveries := input.Deliveries(); len(deliveries) != 1 || deliveries[0].Processed {
		t.Fatalf("deliveries = %+v", deliveries)
	}
}

// (6) A failed write closes stdin; the message stays unprocessed, and a
// partial result is not followed by a done after a terminal error.
func TestClaudeTurnIO_WriteFailureAndTerminalError(t *testing.T) {
	setInputWaits(t, time.Hour, time.Hour)
	c, stdin, input, events := startedIO(t)
	stdin.setFail()
	reservation, _ := input.Reserve()
	if err := reservation.Deliver([]router.TurnInputMessage{{ID: "m1", Text: "ek"}}); err != nil {
		t.Fatal(err)
	}
	c.Emit(done(1, 1, 0.1))
	c.Emit(router.StreamEvent{Type: "error", Terminal: true, Message: "boom"})
	c.Finish()
	if types := eventTypes(events.all()); strings.Join(types, ",") != "error" {
		t.Fatalf("events = %v", types)
	}
	if deliveries := input.Deliveries(); len(deliveries) != 1 || deliveries[0].Processed {
		t.Fatalf("deliveries = %+v", deliveries)
	}
	if _, ok := input.Reserve(); ok {
		t.Fatal("reserve after a failed write")
	}
}

// An echo that comes while events are parked is weighed in stream order: the
// parked result still sees the message as unechoed and does not end the turn.
func TestClaudeTurnIO_EchoBehindAParkedResultKeepsStreamOrder(t *testing.T) {
	setInputWaits(t, time.Hour, time.Hour)
	c, stdin, input, events := startedIO(t)
	first, _ := input.Reserve()
	_ = first.Deliver([]router.TurnInputMessage{{ID: "m1", Text: "ek"}})
	id := uuidOf(t, stdin.next(t))
	second, _ := input.Reserve()
	c.Emit(done(1, 1, 0.1)) // parked: second is open; m1 is unechoed at this point
	c.processed(id)         // the CLI starts m1 as its next turn
	c.Emit(router.StreamEvent{Type: "text", Delta: "m1 cevabı"})
	c.Emit(done(2, 2, 0.2))
	second.Abandon()
	waitUsageRequest(t, stdin)
	usageAnswer(c)
	c.Finish()
	got := events.all()
	if types := eventTypes(got); strings.Join(types, ",") != "text,done" {
		t.Fatalf("events = %v", types)
	}
	if d := lastDone(t, got); d.InputTokens != 3 {
		t.Fatalf("done = %+v", d)
	}
}

// (8) Parser: replayed user lines, command_lifecycle and a result's
// user_message_uuids report processed messages and never become events; a
// second init of the same session is not a new session event; a later result
// of a fresh process costs only its share of the running total.
func TestClaudeStreamParser_InputLines(t *testing.T) {
	var processed []string
	p := NewClaudeStreamParser()
	p.OnInputProcessed = func(id string) { processed = append(processed, id) }
	lines := []string{
		`{"type":"system","subtype":"init","session_id":"s1"}`,
		`{"type":"command_lifecycle","command_uuid":"a","state":"queued","uuid":"l1"}`,
		`{"type":"command_lifecycle","command_uuid":"a","state":"started","uuid":"l2"}`,
		`{"type":"user","isReplay":true,"uuid":"a","message":{"role":"user","content":"ilk"}}`,
		`{"type":"user","isReplay":true,"uuid":"b","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"x"}]}}`,
		`{"type":"user","uuid":"c","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"x"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"session_id":"s1","total_cost_usd":0.001,"usage":{"input_tokens":1,"output_tokens":1},"user_message_uuids":["a"]}`,
		`{"type":"system","subtype":"init","session_id":"s1"}`,
		`{"type":"result","subtype":"success","is_error":false,"session_id":"s1","total_cost_usd":0.004,"usage":{"input_tokens":1,"output_tokens":1},"user_message_uuids":["d"]}`,
		`{"type":"system","subtype":"init","session_id":"s2"}`,
		`{"type":"command_lifecycle","command_uuid":{"odd":true},"state":["started"]}`,
	}
	var types []string
	var costs []string
	for _, line := range lines {
		for _, e := range p.Parse(line) {
			types = append(types, e.Type)
			if e.Type == "done" && e.CostUSD != nil {
				costs = append(costs, fmt.Sprintf("%.3f", *e.CostUSD))
			}
		}
	}
	if strings.Join(types, ",") != "session,tool_result,done,done,session" {
		t.Fatalf("events = %v", types)
	}
	if strings.Join(processed, ",") != "a,a,b,a,d" {
		t.Fatalf("processed = %v", processed)
	}
	if strings.Join(costs, ",") != "0.001,0.003" {
		t.Fatalf("costs = %v", costs)
	}
}
