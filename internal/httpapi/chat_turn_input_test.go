package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/chatjournal"
	"amadeus/internal/cliexec"
	"amadeus/internal/receipt"
	"amadeus/internal/router"
	"amadeus/internal/turnregistry"
)

// N41: a main chat turn takes a message while it runs. The criterion tests
// run the real cliexec executor against a fake claude that waits on stdin for
// the message; the refusal tests use a programmable executor.

// writeChatInputClaude writes a fake claude for one chat turn: flag probes
// succeed; the turn prints head, waits for the next stdin line (the message
// given to the turn), records it, waits for the file "go" when gate is set,
// prints tail with $uuid set to the message's uuid, then does what end says:
// "usage" answers the context usage request (recording the line it read as
// "next") and waits for stdin to close; anything else is run as shell.
func writeChatInputClaude(t *testing.T, dir, head, tail string, gate bool, end string) string {
	t.Helper()
	wait := ""
	if gate {
		wait = `while [ ! -e "$d/go" ]; do sleep 0.02; done`
	}
	if end == "usage" {
		end = `IFS= read -r request; printf '%s\n' "$request" > "$d/next"
printf '%s\n' '{"type":"control_response","response":{"subtype":"error","request_id":"amadeus_context_usage","error":"yok"}}'
cat > /dev/null`
	}
	body := fmt.Sprintf(`#!/bin/sh
if [ "$7" = '--setting-sources' ]; then exit 0; fi
d=%[1]s
printf '%%s\n' "$@" > "$d/args"
IFS= read -r prompt; printf '%%s\n' "$prompt" > "$d/prompt"
cat <<'EOF'
%[2]s
EOF
IFS= read -r steer || exit 7
printf '%%s\n' "$steer" > "$d/steer"
uuid=$(printf '%%s' "$steer" | sed 's/.*"uuid":"\([^"]*\)".*/\1/')
%[4]s
cat <<EOF
%[3]s
EOF
%[5]s
`, shellQuoteTest(dir), head, tail, wait, end)
	path := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

type chatInputFixture struct {
	t        *testing.T
	dir      string
	receipts string
	srv      *httptest.Server
	journal  *ChatJournal
}

func newChatInputFixture(t *testing.T, script string, withJournal bool) *chatInputFixture {
	t.Helper()
	pool := accounts.New()
	if err := pool.Add(accounts.Account{ID: "claude-1", Brand: "claude", Command: script, Active: true}); err != nil {
		t.Fatal(err)
	}
	receipts := t.TempDir()
	r := router.New(pool, cliexec.New(t.TempDir()), receipt.NewWriter(receipts))
	f := &chatInputFixture{t: t, receipts: receipts}
	if withJournal {
		f.journal, _ = openTestChatJournal(t, chatjournal.Options{})
	}
	f.srv = httptest.NewServer(testChatJournalHandler(t, r, f.journal))
	t.Cleanup(f.srv.Close)
	return f
}

// chatStreamRun is one running chat request read event by event.
type chatStreamRun struct {
	t      *testing.T
	turnID string
	events chan router.StreamEvent
	mu     sync.Mutex
	all    []router.StreamEvent
	ended  chan struct{}
}

func (f *chatInputFixture) start(body string) *chatStreamRun {
	f.t.Helper()
	resp, err := http.Post(f.srv.URL+"/v1/chat/stream", "application/json", strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		f.t.Fatalf("chat stream status = %d body = %s", resp.StatusCode, data)
	}
	run := &chatStreamRun{t: f.t, turnID: resp.Header.Get("X-Amadeus-Turn-Id"),
		events: make(chan router.StreamEvent, 256), ended: make(chan struct{})}
	// A failing test must not leave the fake CLI waiting on stdin: the
	// server's Close would wait for it forever. Runs before srv.Close.
	f.t.Cleanup(func() {
		if cancel, err := http.Post(f.srv.URL+"/v1/chat/turns/"+run.turnID+"/cancel", "application/json", nil); err == nil {
			cancel.Body.Close()
		}
	})
	go func() {
		defer close(run.ended)
		defer close(run.events)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			var e router.StreamEvent
			if json.Unmarshal(sc.Bytes(), &e) == nil && e.Type != "" {
				run.mu.Lock()
				run.all = append(run.all, e)
				run.mu.Unlock()
				run.events <- e
			}
		}
	}()
	return run
}

// waitFor reads events until one of type typ.
func (r *chatStreamRun) waitFor(typ string) router.StreamEvent {
	r.t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		select {
		case e, ok := <-r.events:
			if !ok {
				r.t.Fatalf("stream ended before a %s event", typ)
			}
			if e.Type == typ {
				return e
			}
		case <-timeout:
			r.t.Fatalf("no %s event", typ)
		}
	}
}

// finish waits for the stream to end and returns every event.
func (r *chatStreamRun) finish() []router.StreamEvent {
	r.t.Helper()
	go func() {
		for range r.events {
		}
	}()
	select {
	case <-r.ended:
	case <-time.After(20 * time.Second):
		r.t.Fatal("stream did not end")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]router.StreamEvent(nil), r.all...)
}

type inputAnswer struct {
	status int
	body   map[string]string
}

func postInput(t *testing.T, base, turnID, body string) inputAnswer {
	t.Helper()
	resp, err := http.Post(base+"/v1/chat/turns/"+turnID+"/input", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out := inputAnswer{status: resp.StatusCode, body: map[string]string{}}
	_ = json.NewDecoder(resp.Body).Decode(&out.body)
	return out
}

// give posts a message, trying again while the turn's input has not opened
// yet (the process is only written to once its first message is in; the
// answer is not remembered then, precisely so that this works).
func (f *chatInputFixture) give(turnID, id, prompt string) inputAnswer {
	f.t.Helper()
	body := fmt.Sprintf(`{"client_message_id":%q,"prompt":%q}`, id, prompt)
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := postInput(f.t, f.srv.URL, turnID, body)
		if got.status != http.StatusConflict || got.body["reason"] != chatInputUnavailable || time.Now().After(deadline) {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (f *chatInputFixture) open(name string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), nil, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *chatInputFixture) read(name string) string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, name))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

func (f *chatInputFixture) receiptCount() int {
	f.t.Helper()
	n := 0
	entries, _ := os.ReadDir(f.receipts)
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(f.receipts, e.Name()))
		if err != nil {
			f.t.Fatal(err)
		}
		n += bytes.Count(data, []byte("\n"))
	}
	return n
}

func chatEventTypes(events []router.StreamEvent) []string {
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, e.Type)
	}
	return out
}

func indexOfType(events []router.StreamEvent, typ string) int {
	for i, e := range events {
		if e.Type == typ {
			return i
		}
	}
	return -1
}

const chatInputTurnBody = `{"brand":"claude","account_id":"claude-1","prompt":"ilk iş","conversation_id":"c1","client_message_id":"m1"}`

// The message arrives while a tool runs: it is written once (a repeated post
// gets the same answer), the CLI reads it at the tool boundary, and the stream
// says so where the CLI echoed it - after the tool, before the answer - and
// in one done without unprocessed_inputs. The journal has it as a mid-turn
// user row of the same turn, and a replay of the turn's log carries the event
// exactly as the live stream did.
func TestChatTurnInputJoinsTheRunningTurnAtTheToolBoundary(t *testing.T) {
	dir := t.TempDir()
	script := writeChatInputClaude(t, dir, fakeClaudeToolHead, fakeClaudeToolTail, true, "usage")
	f := newChatInputFixture(t, script, true)
	f.dir = dir
	run := f.start(chatInputTurnBody)
	run.waitFor("tool_use")

	first := f.give(run.turnID, "q1", "ek")
	if first.status != http.StatusAccepted || first.body["status"] != "accepted" || first.body["input_id"] != "q1" {
		t.Fatalf("first answer = %+v", first)
	}
	again := f.give(run.turnID, "q1", "ek")
	if !reflect.DeepEqual(again, first) {
		t.Fatalf("repeated answer = %+v, want %+v", again, first)
	}
	f.open("go")
	events := run.finish()

	userAt, toolAt, textAt, doneAt := indexOfType(events, "user_message"), indexOfType(events, "tool_result"), indexOfType(events, "text"), indexOfType(events, "done")
	if userAt < 0 || !(toolAt < userAt && userAt < textAt && textAt < doneAt) {
		t.Fatalf("event order = %v", chatEventTypes(events))
	}
	user := events[userAt]
	if user.Delta != "ek" || user.InputID != "q1" {
		t.Fatalf("user_message = %+v", user)
	}
	done := events[doneAt]
	if len(done.UnprocessedInputs) != 0 {
		t.Fatalf("done.unprocessed_inputs = %v", done.UnprocessedInputs)
	}
	if n := strings.Count(strings.Join(chatEventTypes(events), ","), "user_message"); n != 1 {
		t.Fatalf("%d user_message events", n)
	}
	if got := f.read("steer"); !strings.Contains(got, `"text":"ek"`) {
		t.Fatalf("stdin message = %s", got)
	}
	// The line after the message is the usage request: the repeat was not
	// written to the CLI.
	if got := f.read("next"); !strings.Contains(got, "control_request") {
		t.Fatalf("line after the message = %s", got)
	}

	// Replay from the start: the same user_message, with its sequence.
	resp, err := http.Get(f.srv.URL + "/v1/chat/turns/" + run.turnID + "/events?after=0")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var replayed []turnregistry.Event
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		var e turnregistry.Event
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			replayed = append(replayed, e)
		}
	}
	var replayedUser *turnregistry.Event
	for i := range replayed {
		if replayed[i].Type == "user_message" {
			replayedUser = &replayed[i]
		}
	}
	if replayedUser == nil || replayedUser.Seq == 0 || replayedUser.Delta != "ek" || replayedUser.InputID != "q1" {
		t.Fatalf("replayed user_message = %+v", replayedUser)
	}
	if len(replayed) != len(events) {
		t.Fatalf("replay has %d events, live stream %d", len(replayed), len(events))
	}

	// After the turn: unknown.
	if got := postInput(t, f.srv.URL, run.turnID, `{"client_message_id":"q2","prompt":"geç"}`); got.status != http.StatusNotFound {
		t.Fatalf("input after the turn = %+v", got)
	}

	flushJournal(t, f.journal)
	itemsResp, err := http.Get(f.srv.URL + "/v1/chat/conversations/c1/items")
	if err != nil {
		t.Fatal(err)
	}
	var rows journalItemsResponse
	err = json.NewDecoder(itemsResp.Body).Decode(&rows)
	itemsResp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	var users []chatjournal.UserMessageData
	var turnIDs []string
	for _, row := range rows.Rows {
		if row.Kind != chatjournal.KindUserMessage {
			continue
		}
		var d chatjournal.UserMessageData
		_ = json.Unmarshal(row.Data, &d)
		users = append(users, d)
		turnIDs = append(turnIDs, row.TurnID)
	}
	if len(users) != 2 || users[0].MidTurn || !users[1].MidTurn || users[1].Text != "ek" || users[1].InputID != "q1" {
		t.Fatalf("journal user rows = %+v", users)
	}
	if turnIDs[0] != run.turnID || turnIDs[1] != run.turnID {
		t.Fatalf("journal user rows belong to turns %v, want %s", turnIDs, run.turnID)
	}
	var terminal int
	for _, row := range rows.Rows {
		if row.Kind == chatjournal.KindTerminal {
			terminal++
		}
	}
	if terminal != 1 {
		t.Fatalf("journal terminal rows = %d (kinds %v)", terminal, kinds(rows.Rows))
	}
}

// The message arrives after the last tool boundary: the CLI runs it as a
// second CLI turn in the same process. The chat still sees one done, with
// both results summed, and the router writes one receipt.
func TestChatTurnInputSecondCLITurnEndsInOneDoneAndOneReceipt(t *testing.T) {
	dir := t.TempDir()
	script := writeChatInputClaude(t, dir, fakeClaudeLateHead, fakeClaudeLateTail, false, "usage")
	f := newChatInputFixture(t, script, false)
	f.dir = dir
	run := f.start(chatInputTurnBody)
	run.waitFor("text")
	if got := f.give(run.turnID, "q1", "ek"); got.status != http.StatusAccepted {
		t.Fatalf("answer = %+v", got)
	}
	events := run.finish()
	if n := strings.Count(strings.Join(chatEventTypes(events), ","), "done"); n != 1 {
		t.Fatalf("%d done events: %v", n, chatEventTypes(events))
	}
	userAt, doneAt := indexOfType(events, "user_message"), indexOfType(events, "done")
	if userAt < 0 || events[userAt+1].Type != "text" || events[userAt+1].Delta != "BANANA" || userAt > doneAt {
		t.Fatalf("event order = %v", chatEventTypes(events))
	}
	done := events[doneAt]
	if done.InputTokens != 4 || done.OutputTokens != 107 || done.CostUSD == nil || *done.CostUSD < 0.0039 || *done.CostUSD > 0.0041 {
		t.Fatalf("done = %+v", done)
	}
	if len(done.UnprocessedInputs) != 0 {
		t.Fatalf("done.unprocessed_inputs = %v", done.UnprocessedInputs)
	}
	if n := f.receiptCount(); n != 1 {
		t.Fatalf("%d receipts, want 1", n)
	}
}

// The process ends without starting on the message: no user_message event,
// and the done lists it as unprocessed.
func TestChatTurnInputNeverProcessedIsListedOnDone(t *testing.T) {
	dir := t.TempDir()
	tail := `{"type":"result","subtype":"success","is_error":false,"session_id":"cli-s1","result":"ALPHA","usage":{"input_tokens":2,"output_tokens":3}}`
	script := writeChatInputClaude(t, dir, fakeClaudeLateHead, tail, false, "exit 0")
	f := newChatInputFixture(t, script, false)
	f.dir = dir
	run := f.start(chatInputTurnBody)
	run.waitFor("text")
	if got := f.give(run.turnID, "q1", "ek"); got.status != http.StatusAccepted {
		t.Fatalf("answer = %+v", got)
	}
	events := run.finish()
	if indexOfType(events, "user_message") >= 0 {
		t.Fatalf("user_message for a message never processed: %v", chatEventTypes(events))
	}
	doneAt := indexOfType(events, "done")
	if doneAt < 0 || !reflect.DeepEqual(events[doneAt].UnprocessedInputs, []string{"q1"}) {
		t.Fatalf("events = %+v", events)
	}
}

// The process fails after taking the message: the terminal error lists it.
func TestChatTurnInputNeverProcessedIsListedOnTerminalError(t *testing.T) {
	dir := t.TempDir()
	script := writeChatInputClaude(t, dir, fakeClaudeLateHead, "", false, "exit 1")
	f := newChatInputFixture(t, script, false)
	f.dir = dir
	run := f.start(chatInputTurnBody)
	run.waitFor("text")
	if got := f.give(run.turnID, "q1", "ek"); got.status != http.StatusAccepted {
		t.Fatalf("answer = %+v", got)
	}
	events := run.finish()
	if indexOfType(events, "user_message") >= 0 || indexOfType(events, "done") >= 0 {
		t.Fatalf("events = %v", chatEventTypes(events))
	}
	var terminal *router.StreamEvent
	for i := range events {
		if events[i].Type == "error" {
			terminal = &events[i]
		}
	}
	if terminal == nil || !reflect.DeepEqual(terminal.UnprocessedInputs, []string{"q1"}) {
		t.Fatalf("terminal error = %+v (events %v)", terminal, chatEventTypes(events))
	}
}

// inputGateExecutor holds a streamed turn open until release is closed. With
// port set it takes input (RunStreamWithInput) through that port.
type inputGateExecutor struct {
	fakeExecutor
	release chan struct{}
	started chan struct{}
	port    router.TurnInputPort
}

func newInputGateExecutor(port router.TurnInputPort) *inputGateExecutor {
	return &inputGateExecutor{release: make(chan struct{}), started: make(chan struct{}, 4), port: port}
}

func (e *inputGateExecutor) RunStream(ctx context.Context, _ accounts.Account, _ string, _ []string, _ string, _ string, _ *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	onEvent(router.StreamEvent{Type: "text", Delta: "çalışıyor"})
	e.started <- struct{}{}
	select {
	case <-e.release:
	case <-ctx.Done():
		return router.Result{}, ctx.Err()
	}
	onEvent(router.StreamEvent{Type: "done"})
	return router.Result{}, nil
}

func (e *inputGateExecutor) RunStreamWithInput(ctx context.Context, account accounts.Account, prompt string, args []string, workDir string, cliSessionID string, agent *agents.Agent, input *router.TurnInput, onEvent func(router.StreamEvent)) (router.Result, error) {
	if e.port != nil {
		input.Open(e.port)
	}
	return e.RunStream(ctx, account, prompt, args, workDir, cliSessionID, agent, onEvent)
}

// refusingPort is an open input whose turn will not take anything more.
type refusingPort struct{}

func (refusingPort) Reserve() (router.TurnInputReservation, bool) { return nil, false }

// streamOnlyExecutor hides RunStreamWithInput: an executor that cannot take
// input never opens the turn's.
type streamOnlyExecutor struct{ inner *inputGateExecutor }

func (e streamOnlyExecutor) Run(ctx context.Context, account accounts.Account, prompt string, args []string, workDir string, agent *agents.Agent) (router.Result, error) {
	return e.inner.Run(ctx, account, prompt, args, workDir, agent)
}

func (e streamOnlyExecutor) RunStream(ctx context.Context, account accounts.Account, prompt string, args []string, workDir string, cliSessionID string, agent *agents.Agent, onEvent func(router.StreamEvent)) (router.Result, error) {
	return e.inner.RunStream(ctx, account, prompt, args, workDir, cliSessionID, agent, onEvent)
}

func startGatedTurn(t *testing.T, exec router.Executor, gate *inputGateExecutor, body string) (*httptest.Server, *chatStreamRun) {
	t.Helper()
	srv := httptest.NewServer(testChatJournalHandler(t, testRouterWithOllama(t, exec), nil))
	t.Cleanup(srv.Close)
	f := &chatInputFixture{t: t, srv: srv}
	run := f.start(body)
	select {
	case <-gate.started:
	case <-time.After(10 * time.Second):
		t.Fatal("turn did not start")
	}
	t.Cleanup(func() {
		select {
		case <-gate.release:
		default:
			close(gate.release)
		}
		run.finish()
	})
	return srv, run
}

func testRouterWithOllama(t *testing.T, exec router.Executor) *router.Router {
	t.Helper()
	pool := accounts.New()
	for _, a := range []accounts.Account{
		{ID: "claude-1", Brand: "claude", Command: "claude", Active: true},
		{ID: "ollama-remote", Brand: "ollama", Command: "ollama", Active: true},
	} {
		if err := pool.Add(a); err != nil {
			t.Fatal(err)
		}
	}
	return router.New(pool, exec, receipt.NewWriter(t.TempDir()))
}

func TestChatTurnInputRefusals(t *testing.T) {
	t.Run("slash command", func(t *testing.T) {
		gate := newInputGateExecutor(refusingPort{})
		srv, run := startGatedTurn(t, gate, gate, `{"brand":"claude","prompt":"ilk"}`)
		got := postInput(t, srv.URL, run.turnID, `{"client_message_id":"q1","prompt":" ​/cost"}`)
		if got.status != http.StatusConflict || got.body["status"] != "refused" || got.body["reason"] != chatInputSlashCommand {
			t.Fatalf("answer = %+v", got)
		}
	})
	t.Run("turn ending", func(t *testing.T) {
		gate := newInputGateExecutor(refusingPort{})
		srv, run := startGatedTurn(t, gate, gate, `{"brand":"claude","prompt":"ilk"}`)
		got := postInput(t, srv.URL, run.turnID, `{"client_message_id":"q1","prompt":"ek"}`)
		if got.status != http.StatusConflict || got.body["reason"] != chatInputTurnEnding {
			t.Fatalf("answer = %+v", got)
		}
	})
	t.Run("input unavailable", func(t *testing.T) {
		gate := newInputGateExecutor(nil)
		srv, run := startGatedTurn(t, streamOnlyExecutor{gate}, gate, `{"brand":"claude","prompt":"ilk"}`)
		got := postInput(t, srv.URL, run.turnID, `{"client_message_id":"q1","prompt":"ek"}`)
		if got.status != http.StatusConflict || got.body["reason"] != chatInputUnavailable {
			t.Fatalf("answer = %+v", got)
		}
	})
	t.Run("not claude", func(t *testing.T) {
		gate := newInputGateExecutor(refusingPort{})
		srv, run := startGatedTurn(t, gate, gate, `{"brand":"ollama","account_id":"ollama-remote","prompt":"ilk"}`)
		got := postInput(t, srv.URL, run.turnID, `{"client_message_id":"q1","prompt":"ek"}`)
		if got.status != http.StatusConflict || got.body["reason"] != chatInputNotClaude {
			t.Fatalf("answer = %+v", got)
		}
	})
	t.Run("bad requests and unknown turn", func(t *testing.T) {
		gate := newInputGateExecutor(refusingPort{})
		srv, run := startGatedTurn(t, gate, gate, `{"brand":"claude","prompt":"ilk"}`)
		for _, body := range []string{`{"client_message_id":"q1","prompt":"  "}`, `{"prompt":"ek"}`, `{"client_message_id":"a b","prompt":"ek"}`, `nope`} {
			if got := postInput(t, srv.URL, run.turnID, body); got.status != http.StatusBadRequest {
				t.Fatalf("%s: answer = %+v", body, got)
			}
		}
		if got := postInput(t, srv.URL, "turn-unknown", `{"client_message_id":"q1","prompt":"ek"}`); got.status != http.StatusNotFound {
			t.Fatalf("unknown turn: answer = %+v", got)
		}
		resp, err := http.Get(srv.URL + "/v1/chat/turns/" + run.turnID + "/input")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("GET input = %d", resp.StatusCode)
		}
	})
}

// Which turns take input at all is decided from the request before it runs.
func TestChatTurnInputEligibility(t *testing.T) {
	cases := []struct {
		name string
		turn chatTurn
		want string
	}{
		{"plain claude", chatTurn{brand: "claude"}, ""},
		{"codex", chatTurn{brand: "codex"}, chatInputNotClaude},
		{"ollama", chatTurn{brand: "ollama"}, chatInputNotClaude},
		{"compaction", chatTurn{brand: "claude", body: chatStreamRequest{Action: chatActionCompact}}, chatInputCompact},
		{"branch first turn", chatTurn{brand: "claude", body: chatStreamRequest{Fork: &chatStreamFork{}}}, chatInputBranchFirstTurn},
		{"attachments", chatTurn{brand: "claude", body: chatStreamRequest{Attachments: []string{"a"}}}, chatInputAttachments},
	}
	for _, c := range cases {
		in := newChatTurnInput(&c.turn)
		if in.refusal != c.want || (c.want == "") != (in.turnInput() != nil) {
			t.Fatalf("%s: refusal = %q, input = %v", c.name, in.refusal, in.turnInput())
		}
		if c.want != "" {
			if answer, ok := in.give("q1", "ek"); !ok || answer.status != http.StatusConflict || answer.reason != c.want {
				t.Fatalf("%s: answer = %+v", c.name, answer)
			}
		}
	}
}
